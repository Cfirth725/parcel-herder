package parser

import (
	"log"
	"regexp"
	"strings"
)

// LogisticsPayload holds the extracted carrier telemetry and locker status tokens.
type LogisticsPayload struct {
	TrackingNumber string
	Carrier        string
	LockerCode     string
	IsLockerToken  bool
	IsDelivered    bool
}

var (
	// HTML & MIME cleanup helpers
	softBreakRegex = regexp.MustCompile(`=\r?\n`)
	htmlTagRegex   = regexp.MustCompile(`<[^>]+>`)
	whitespaceRe   = regexp.MustCompile(`\s+`)

	// Hyphenated retail order IDs (e.g., Amazon 112-7654321-1234567) to ignore during digit scans
	retailOrderIDRegex = regexp.MustCompile(`\b\d{3}-\d{7}-\d{7}\b`)

	// Standard Logistics Carriers Regex (strict word boundaries)
	usps22DigitRegex = regexp.MustCompile(`\b(9[2345]\d{20})\b`)
	upsRegex         = regexp.MustCompile(`(?i)\b(1Z[A-Z0-9]{16})\b`)
	osmRegex         = regexp.MustCompile(`(?i)\b(OSM\d{10})\b`)

	// FedEx requires explicit URL parameter or carrier-anchored label to prevent order-ID collisions
	fedexURLRegex   = regexp.MustCompile(`(?i)fedex\.com[^"'<>\s]*?(?:trknbr=|tracknumbers?=)(\d{12}|\d{15})\b`)
	fedexLabelRegex = regexp.MustCompile(`(?i)(?:fedex|tracking(?:\s+(?:number|#|id|no\.?))?)\s*[:#]?\s*(\d{12}|\d{15})\b`)

	// DHL requires explicit URL parameter or DHL-anchored label
	dhlURLRegex   = regexp.MustCompile(`(?i)dhl\.com[^"'<>\s]*?(?:tracking-id=|AWB=)(\d{10})\b`)
	dhlLabelRegex = regexp.MustCompile(`(?i)dhl[^\n\r]{0,40}?\b(\d{10})\b`)

	// Resilient Amazon Hub Locker 6-Digit Pickup Token Regex
	amazonLockerRegex = regexp.MustCompile(`(?i)Pickup code\s+(\d{6})`)

	// Etsy Link Extraction Regex
	etsyRegex = regexp.MustCompile(`(?i)etsy\.com/shipping/track/([^?\s"'<>]+)`)
)

// sanitizeEmailBody decodes common MIME quoted-printable artifacts and strips HTML tags
// while preserving raw URLs so deep-link parameters remain inspectable.
func sanitizeEmailBody(raw string) string {
	unfolded := softBreakRegex.ReplaceAllString(raw, "")
	unfolded = strings.ReplaceAll(unfolded, "=3D", "=")
	unfolded = strings.ReplaceAll(unfolded, "&nbsp;", " ")

	// Strip hyphenated order IDs so their 7-digit middle segments are never confused with tracking numbers
	noOrderIDs := retailOrderIDRegex.ReplaceAllString(unfolded, " ")
	stripped := htmlTagRegex.ReplaceAllString(noOrderIDs, " ")
	return whitespaceRe.ReplaceAllString(stripped, " ")
}

// ParseEmailBody scans raw email data for active package tracking numbers or smart locker pickup codes.
func ParseEmailBody(body string) *LogisticsPayload {
	payload := &LogisticsPayload{}
	cleanText := sanitizeEmailBody(body)
	normalized := strings.ToLower(cleanText)
	rawLower := strings.ToLower(body)

	// Detect explicit delivery confirmation signals across carrier templates
	deliveryKeywords := []string{
		"has been delivered",
		"was delivered",
		"package delivered",
		"shipment delivered",
		"delivered to",
		"left at front door",
		"left in parcel locker",
		"left with individual",
		"your order has arrived",
	}
	for _, kw := range deliveryKeywords {
		if strings.Contains(normalized, kw) {
			payload.IsDelivered = true
			break
		}
	}

	// =========================================================================
	// 1. SCAN FOR SMART LOCKER PIN TOKENS
	// =========================================================================
	if matches := amazonLockerRegex.FindStringSubmatch(cleanText); len(matches) > 1 {
		payload.LockerCode = matches[1]
		payload.IsLockerToken = true
		payload.Carrier = "Amazon Hub"
		return payload
	}

	// =========================================================================
	// 2. EXTRACT EXPLICIT CARRIER TELEMETRY FIRST (BEFORE CLOSED-ECOSYSTEM FALLBACKS)
	// =========================================================================

	// Clean Etsy Link footprints (non-ablink style)
	if matches := etsyRegex.FindStringSubmatch(body); len(matches) > 1 {
		extractedNum := matches[1]
		payload.TrackingNumber = extractedNum

		if usps22DigitRegex.MatchString(extractedNum) {
			payload.Carrier = "USPS (via Etsy)"
		} else if upsRegex.MatchString(extractedNum) {
			payload.Carrier = "UPS (via Etsy)"
		} else {
			payload.Carrier = "Etsy Shipping"
		}
		return payload
	}

	// Standard UPS 18-character tracking sequence with Mod-10 checksum verification
	for _, candidate := range upsRegex.FindAllString(cleanText, -1) {
		upper := strings.ToUpper(candidate)
		if IsValidUPSChecksum(upper) {
			payload.TrackingNumber = upper
			payload.Carrier = "UPS"
			return payload
		}
		log.Printf("[SECURE] Intercepted false-positive UPS ad signature token: %s", upper)
	}

	// High-certainty 22-digit sequence (USPS / OSM Final Mile)
	if match := usps22DigitRegex.FindString(cleanText); match != "" {
		payload.TrackingNumber = match
		if strings.Contains(normalized, "wizmo") || strings.Contains(normalized, "osm worldwide") {
			payload.Carrier = "OSM"
		} else {
			payload.Carrier = "USPS"
		}
		return payload
	}

	// Standard OSM standalone routing sequence
	if match := osmRegex.FindString(cleanText); match != "" {
		payload.TrackingNumber = strings.ToUpper(match)
		payload.Carrier = "OSM"
		return payload
	}

	// FedEx tracking via explicit FedEx tracking link or labeled tracking number
	if matches := fedexURLRegex.FindStringSubmatch(body); len(matches) > 1 {
		payload.TrackingNumber = matches[1]
		payload.Carrier = "FedEx"
		return payload
	}
	if strings.Contains(normalized, "fedex") {
		if matches := fedexLabelRegex.FindStringSubmatch(cleanText); len(matches) > 1 {
			payload.TrackingNumber = matches[1]
			payload.Carrier = "FedEx"
			return payload
		}
	}

	// DHL Express via explicit DHL tracking link or DHL-anchored 10-digit AWB
	if matches := dhlURLRegex.FindStringSubmatch(body); len(matches) > 1 {
		payload.TrackingNumber = matches[1]
		payload.Carrier = "DHL"
		return payload
	}
	if strings.Contains(normalized, "dhl") {
		if matches := dhlLabelRegex.FindStringSubmatch(cleanText); len(matches) > 1 {
			payload.TrackingNumber = matches[1]
			payload.Carrier = "DHL"
			return payload
		}
	}

	// =========================================================================
	// 3. INTERCEPT CLOSED-ECOSYSTEM PLATFORM SIGNATURES (NO EXPLICIT TRACKING #)
	// =========================================================================
	if strings.Contains(rawLower, "ablink.account.etsy.com") || (strings.Contains(normalized, "etsy") && strings.Contains(normalized, "track package")) {
		payload.TrackingNumber = "MANUAL_ACTION_REQUIRED"
		payload.Carrier = "Etsy (Action Required)"
		return payload
	}

	if strings.Contains(rawLower, "no-reply@shop.app") || strings.Contains(normalized, "track with the shop app") || (strings.Contains(normalized, "shop pay") && strings.Contains(normalized, "shipped")) {
		payload.TrackingNumber = "MANUAL_ACTION_REQUIRED"
		payload.Carrier = "Shop App (Action Required)"
		return payload
	}

	if strings.Contains(rawLower, "shipment-tracking@amazon.com") ||
		strings.Contains(normalized, "your amazon.com shipment") ||
		(strings.Contains(normalized, "amazon") && (strings.Contains(normalized, "shipped") || payload.IsDelivered) && !strings.Contains(normalized, "locker")) {
		payload.TrackingNumber = "MANUAL_ACTION_REQUIRED"
		payload.Carrier = "Amazon"
		return payload
	}

	return payload
}

// IsValidUPSChecksum implements the standard Modulus 10 validation algorithm
// for 18-character UPS tracking numbers (format: 1Z ... 16 characters).
func IsValidUPSChecksum(tracking string) bool {
	if len(tracking) != 18 {
		return false
	}

	tracking = strings.ToUpper(tracking)
	if tracking[:2] != "1Z" {
		return false
	}

	checkDigitChar := tracking[17]
	sum := 0

	for i := 2; i < 17; i++ {
		r := tracking[i]
		var val int

		if r >= '0' && r <= '9' {
			val = int(r - '0')
		} else if r >= 'A' && r <= 'Z' {
			val = int(r-'A'+3) % 10
		} else {
			return false
		}

		if i%2 == 0 {
			sum += val * 2
		} else {
			sum += val
		}
	}

	remainder := sum % 10
	calculatedCheck := 0
	if remainder != 0 {
		calculatedCheck = 10 - remainder
	}

	expectedCheckDigitChar := byte(calculatedCheck + '0')
	return checkDigitChar == expectedCheckDigitChar
}
