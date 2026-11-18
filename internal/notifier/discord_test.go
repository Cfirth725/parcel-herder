package notifier

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewDiscordNotifier_OptionalEnv(t *testing.T) {
	t.Setenv("DISCORD_WEBHOOK_URL", "")
	t.Setenv("DISCORD_USER_ID", "")

	d := NewDiscordNotifier()
	if d.IsEnabled() {
		t.Fatal("expected DiscordNotifier to be disabled when DISCORD_WEBHOOK_URL is empty")
	}

	// Ensure calling SendArrivalAlert when disabled is a safe no-op
	d.SendArrivalAlert(PackageAlert{Carrier: "USPS", TrackingNumber: "9400111899223344556677"})
}

func TestDiscordNotifier_DeliveryEmbedAndMention(t *testing.T) {
	received := make(chan discordPayload, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST request, got %s", r.Method)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("expected Content-Type application/json, got %s", ct)
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("failed reading request body: %v", err)
		}

		var payload discordPayload
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("invalid JSON payload: %v", err)
		}

		received <- payload
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	t.Setenv("DISCORD_WEBHOOK_URL", srv.URL)
	t.Setenv("DISCORD_USER_ID", "123456789012345678")

	d := NewDiscordNotifier()
	if !d.IsEnabled() {
		t.Fatal("expected DiscordNotifier to be enabled")
	}

	d.SendArrivalAlert(PackageAlert{
		Carrier:        "USPS",
		TrackingNumber: "9400111899223344556677",
		Status:         "Delivered",
	})

	select {
	case got := <-received:
		if !strings.Contains(got.Content, "<@123456789012345678>") {
			t.Errorf("expected user mention ping in Content, got %q", got.Content)
		}
		if len(got.Embeds) != 1 {
			t.Fatalf("expected 1 embed, got %d", len(got.Embeds))
		}
		embed := got.Embeds[0]
		if embed.Title != "Delivery Confirmed — USPS" {
			t.Errorf("unexpected embed title: %q", embed.Title)
		}

		// Verify native USPS deep-link was generated inside the Tracking field
		foundTrackingLink := false
		for _, f := range embed.Fields {
			if f.Name == "Tracking" && strings.Contains(f.Value, "https://tools.usps.com/go/TrackConfirmAction?tLabels=9400111899223344556677") {
				foundTrackingLink = true
			}
		}
		if !foundTrackingLink {
			t.Errorf("expected USPS deep-link in Tracking field, got fields: %+v", embed.Fields)
		}

	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Discord webhook HTTP POST")
	}
}

func TestDiscordNotifier_LockerEmbed(t *testing.T) {
	received := make(chan discordPayload, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload discordPayload
		_ = json.NewDecoder(r.Body).Decode(&payload)
		received <- payload
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	t.Setenv("DISCORD_WEBHOOK_URL", srv.URL)
	t.Setenv("DISCORD_USER_ID", "")

	d := NewDiscordNotifier()
	d.SendArrivalAlert(PackageAlert{
		Carrier:    "Amazon Hub",
		LockerCode: "482910",
		IsLocker:   true,
		Status:     "Locker Code Ready",
	})

	select {
	case got := <-received:
		if len(got.Embeds) != 1 {
			t.Fatalf("expected 1 embed, got %d", len(got.Embeds))
		}
		if got.Embeds[0].Title != "Amazon Hub Locker Token Received" {
			t.Errorf("unexpected locker embed title: %q", got.Embeds[0].Title)
		}

		foundPIN := false
		for _, f := range got.Embeds[0].Fields {
			if f.Name == "Pickup PIN" && f.Value == "`482910`" {
				foundPIN = true
			}
		}
		if !foundPIN {
			t.Errorf("expected Pickup PIN field `482910`, got fields: %+v", got.Embeds[0].Fields)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for locker webhook HTTP POST")
	}
}

func TestDiscordNotifier_RateLimitBackoff(t *testing.T) {
	var attempts atomic.Int32
	done := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := attempts.Add(1)
		if count == 1 {
			// Simulate Discord 429 with short 0.05s Retry-After so test stays fast
			w.Header().Set("Retry-After", "0.05")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		select {
		case done <- struct{}{}:
		default:
		}
	}))
	defer srv.Close()

	t.Setenv("DISCORD_WEBHOOK_URL", srv.URL)
	d := NewDiscordNotifier()
	d.SendArrivalAlert(PackageAlert{
		Carrier:        "UPS",
		TrackingNumber: "1Z9999999999999999",
		Status:         "Delivered",
	})

	select {
	case <-done:
		if got := attempts.Load(); got != 2 {
			t.Errorf("expected 2 attempts (1 rate-limited + 1 retry), got %d", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Discord retry after 429 rate limit")
	}
}
