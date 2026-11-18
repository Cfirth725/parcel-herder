package notifier

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// DiscordNotifier manages outbound webhook alerts with rate-limit resilience.
type DiscordNotifier struct {
	webhookURL string
	userID     string
	enabled    bool
	client     *http.Client
}

// PackageAlert holds the payload details for a Discord notification.
type PackageAlert struct {
	Carrier        string
	TrackingNumber string
	LockerCode     string
	IsLocker       bool
	Status         string
}

type discordPayload struct {
	Content string         `json:"content,omitempty"`
	Embeds  []discordEmbed `json:"embeds"`
}

type discordEmbed struct {
	Title       string              `json:"title"`
	Description string              `json:"description,omitempty"`
	Color       int                 `json:"color"`
	Fields      []discordEmbedField `json:"fields"`
	Footer      *discordEmbedFooter `json:"footer,omitempty"`
	Timestamp   string              `json:"timestamp"`
}

type discordEmbedField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline"`
}

type discordEmbedFooter struct {
	Text string `json:"text"`
}

// NewDiscordNotifier initializes an optional Discord webhook client from environment variables.
func NewDiscordNotifier() *DiscordNotifier {
	url := strings.TrimSpace(os.Getenv("DISCORD_WEBHOOK_URL"))
	userID := strings.TrimSpace(os.Getenv("DISCORD_USER_ID"))

	if url == "" {
		log.Println("[WEBHOOK] Disabled — DISCORD_WEBHOOK_URL not configured in environment.")
		return &DiscordNotifier{enabled: false}
	}

	log.Println("[WEBHOOK] Discord webhook integration initialized and active.")
	return &DiscordNotifier{
		webhookURL: url,
		userID:     userID,
		enabled:    true,
		client: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// IsEnabled reports whether outbound Discord alerts are configured.
func (d *DiscordNotifier) IsEnabled() bool {
	return d != nil && d.enabled
}

// SendArrivalAlert dispatches a formatted Discord embed asynchronously.
func (d *DiscordNotifier) SendArrivalAlert(alert PackageAlert) {
	if !d.IsEnabled() {
		return
	}

	go func() {
		payload := d.buildPayload(alert)
		bodyBytes, err := json.Marshal(payload)
		if err != nil {
			log.Printf("[ERROR] [WEBHOOK] Failed to serialize Discord payload: %v", err)
			return
		}

		d.postWithBackoff(bodyBytes, alert)
	}()
}

func (d *DiscordNotifier) buildPayload(alert PackageAlert) discordPayload {
	var mention string
	if d.userID != "" {
		mention = fmt.Sprintf("<@%s> ", d.userID)
	}

	// Locker PIN arrival vs. Standard Delivery arrival
	if alert.IsLocker && alert.LockerCode != "" {
		return discordPayload{
			Content: fmt.Sprintf("%s🔐 **New Smart Locker Pickup Code Ready!**", mention),
			Embeds: []discordEmbed{
				{
					Title: "Amazon Hub Locker Token Received",
					Color: 0xF59E0B, // Amber highlight
					Fields: []discordEmbedField{
						{Name: "Carrier", Value: alert.Carrier, Inline: true},
						{Name: "Pickup PIN", Value: fmt.Sprintf("`%s`", alert.LockerCode), Inline: true},
						{Name: "Status", Value: "Ready for Pickup", Inline: true},
					},
					Footer:    &discordEmbedFooter{Text: "Parcel Herder Telemetry"},
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				},
			},
		}
	}

	trackingDisplay := fmt.Sprintf("`%s`", alert.TrackingNumber)
	if alert.TrackingNumber == "MANUAL_ACTION_REQUIRED" {
		trackingDisplay = "*Closed-Platform Shipment (Check Dashboard)*"
	} else if trackURL := buildCarrierURL(alert.Carrier, alert.TrackingNumber); trackURL != "" {
		trackingDisplay = fmt.Sprintf("[`%s`](%s)", alert.TrackingNumber, trackURL)
	}

	return discordPayload{
		Content: fmt.Sprintf("%s📦 **Package Arrived!**", mention),
		Embeds: []discordEmbed{
			{
				Title: fmt.Sprintf("Delivery Confirmed — %s", alert.Carrier),
				Color: 0x10B981, // Emerald green
				Fields: []discordEmbedField{
					{Name: "Carrier", Value: alert.Carrier, Inline: true},
					{Name: "Status", Value: alert.Status, Inline: true},
					{Name: "Tracking", Value: trackingDisplay, Inline: false},
				},
				Footer:    &discordEmbedFooter{Text: "Parcel Herder Telemetry"},
				Timestamp: time.Now().UTC().Format(time.RFC3339),
			},
		},
	}
}

func (d *DiscordNotifier) postWithBackoff(body []byte, alert PackageAlert) {
	maxAttempts := 3
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		req, err := http.NewRequest(http.MethodPost, d.webhookURL, bytes.NewBuffer(body))
		if err != nil {
			log.Printf("[ERROR] [WEBHOOK] Failed to build HTTP request: %v", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := d.client.Do(req)
		if err != nil {
			log.Printf("[ERROR] [WEBHOOK] HTTP dispatch failed (attempt %d/%d): %v", attempt, maxAttempts, err)
			time.Sleep(time.Duration(attempt*2) * time.Second)
			continue
		}
		resp.Body.Close()

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			log.Printf("[WEBHOOK] Dispatched %s arrival alert to Discord successfully.", alert.Carrier)
			return
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			retryAfter := 2 * time.Second
			if retryHeader := resp.Header.Get("Retry-After"); retryHeader != "" {
				if secs, err := strconv.ParseFloat(retryHeader, 64); err == nil {
					retryAfter = time.Duration(secs*1000) * time.Millisecond
				}
			}
			log.Printf("[WARN] [WEBHOOK] Rate limited by Discord (429). Backing off for %v...", retryAfter)
			time.Sleep(retryAfter)
			continue
		}

		log.Printf("[ERROR] [WEBHOOK] Unexpected HTTP status from Discord: %d", resp.StatusCode)
		return
	}
}

func buildCarrierURL(carrier, tracking string) string {
	c := strings.ToLower(carrier)
	switch {
	case strings.Contains(c, "usps"):
		return "https://tools.usps.com/go/TrackConfirmAction?tLabels=" + tracking
	case strings.Contains(c, "ups"):
		return "https://www.ups.com/track?tracknum=" + tracking
	case strings.Contains(c, "fedex"):
		return "https://www.fedex.com/fedextrack/?trknbr=" + tracking
	case strings.Contains(c, "dhl"):
		return "https://www.dhl.com/us-en/home/tracking.html?tracking-id=" + tracking
	case strings.Contains(c, "osm"):
		return "https://www.osmworldwide.com/tracking/?trackingNumber=" + tracking
	default:
		return ""
	}
}
