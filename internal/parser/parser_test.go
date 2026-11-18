package parser

import "testing"

func TestParseEmailBody_DeliveryAndLockerDetection(t *testing.T) {
	tests := []struct {
		name           string
		body           string
		wantCarrier    string
		wantTracking   string
		wantLockerCode string
		wantIsLocker   bool
		wantDelivered  bool
	}{
		{
			name:          "USPS In Transit - Should Not Trigger Delivery",
			body:          "Your USPS package 9400111899223344556677 is out for delivery today.",
			wantCarrier:   "USPS",
			wantTracking:  "9400111899223344556677",
			wantDelivered: false,
		},
		{
			name:          "USPS Delivered Confirmation",
			body:          "Your item was delivered in or at the mailbox at 2:14 pm. Tracking: 9400111899223344556677",
			wantCarrier:   "USPS",
			wantTracking:  "9400111899223344556677",
			wantDelivered: true,
		},
		{
			name:          "UPS Delivered at Front Door",
			body:          "Your UPS package 1Z9999999999999993 has been delivered and left at front door.",
			wantCarrier:   "UPS",
			wantTracking:  "1Z9999999999999993",
			wantDelivered: true,
		},
		{
			name:          "FedEx Shipment Delivered",
			body:          "FedEx Notification: Shipment delivered for tracking number 123456789012.",
			wantCarrier:   "FedEx",
			wantTracking:  "123456789012",
			wantDelivered: true,
		},
		{
			name:          "Closed Ecosystem Amazon Delivered",
			body:          "From: shipment-tracking@amazon.com - Your order has arrived! Left with individual.",
			wantCarrier:   "Amazon",
			wantTracking:  "MANUAL_ACTION_REQUIRED",
			wantDelivered: true,
		},
		{
			name:           "Amazon Hub Locker Pickup Token",
			body:           "Your Amazon package is ready! Pickup code 482910 at Whole Foods Locker.",
			wantCarrier:    "Amazon Hub",
			wantLockerCode: "482910",
			wantIsLocker:   true,
			wantDelivered:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseEmailBody(tc.body)

			if got.Carrier != tc.wantCarrier {
				t.Errorf("Carrier = %q, want %q", got.Carrier, tc.wantCarrier)
			}
			if got.TrackingNumber != tc.wantTracking {
				t.Errorf("TrackingNumber = %q, want %q", got.TrackingNumber, tc.wantTracking)
			}
			if got.LockerCode != tc.wantLockerCode {
				t.Errorf("LockerCode = %q, want %q", got.LockerCode, tc.wantLockerCode)
			}
			if got.IsLockerToken != tc.wantIsLocker {
				t.Errorf("IsLockerToken = %v, want %v", got.IsLockerToken, tc.wantIsLocker)
			}
			if got.IsDelivered != tc.wantDelivered {
				t.Errorf("IsDelivered = %v, want %v", got.IsDelivered, tc.wantDelivered)
			}
		})
	}
}
