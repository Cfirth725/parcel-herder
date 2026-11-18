package scraper

import (
	"crypto/tls"
	"database/sql"
	"log"
	"time"

	"github.com/Cfirth725/parcel-herder/internal/db"
	"github.com/Cfirth725/parcel-herder/internal/notifier"
	"github.com/Cfirth725/parcel-herder/internal/parser"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// StartRealtimeLogisticsListener manages the continuous socket connection to the target
// IMAP mail server, executing persistent IDLE routines to extract ingress tracking signals.
func StartRealtimeLogisticsListener(server, email, password string, database *sql.DB, discord *notifier.DiscordNotifier) error {
	options := &imapclient.Options{
		TLSConfig: &tls.Config{
			InsecureSkipVerify: false, // Enforce strict certificate authority verification
		},
	}

	log.Printf("[IDLE] Opening persistent TCP stream for: %s...", email)
	client, err := imapclient.DialTLS(server, options)
	if err != nil {
		return err
	}
	defer client.Close()

	if err := client.Login(email, password).Wait(); err != nil {
		return err
	}
	log.Printf("[IDLE] Stream authenticated successfully for: %s", email)

	// Explicitly target isolated Logistics label mailbox folder
	_, err = client.Select("Logistics", nil).Wait()
	if err != nil {
		return err
	}

	// Execution Catch-Up Pass: Sync any unread logs that arrived while app was offline
	if err := catchUpUnreadMail(client, email, database, discord); err != nil {
		log.Printf("[WARNING] Catch-up sweep phase encountered an error: %v", err)
	}

	for {
		log.Printf("[IDLE] Sending IDLE command token. Awaiting real-time mail stream events...")

		idleCmd, err := client.Idle()
		if err != nil {
			return err
		}

		// Keep-Alive Isolation Guardrail: Block execution thread until server throws an update
		// event notifications or a defensive 29-minute safety limit window drops.
		select {
		case <-time.After(29 * time.Minute):
			log.Printf("[IDLE] Refreshing session socket connection for %s to prevent upstream connection timeouts.", email)
		}

		// Gracefully close active IDLE status to safely execute mailbox queries on the active stream
		if err := idleCmd.Close(); err != nil {
			log.Printf("[ERROR] Encountered a connection failure while closing client idle state: %v", err)
			return err
		}

		// Evaluate and process the unread mail data payload drops that broke the IDLE cycle
		if err := catchUpUnreadMail(client, email, database, discord); err != nil {
			log.Printf("[ERROR] Real-time loop execution pass failed: %v", err)
		}
	}
}

// catchUpUnreadMail isolates core extraction, token identification, and local database routing routines.
func catchUpUnreadMail(client *imapclient.Client, email string, database *sql.DB, discord *notifier.DiscordNotifier) error {
	criteria := &imap.SearchCriteria{
		Not: []imap.SearchCriteria{{Flag: []imap.Flag{imap.FlagSeen}}},
	}

	searchCmd := client.Search(criteria, nil)
	searchRes, err := searchCmd.Wait()
	if err != nil {
		return err
	}

	seqNums := searchRes.AllSeqNums()
	if len(seqNums) == 0 {
		return nil
	}

	log.Printf("[REALTIME] Stream event triggered! Ingesting %d unread logistics payload drops...", len(seqNums))

	bodySection := &imap.FetchItemBodySection{Specifier: imap.PartSpecifierText}
	fetchOptions := &imap.FetchOptions{
		BodySection: []*imap.FetchItemBodySection{bodySection},
	}

	fetchCmd := client.Fetch(searchRes.All, fetchOptions)
	defer fetchCmd.Close()

	for {
		msg := fetchCmd.Next()
		if msg == nil {
			break
		}

		msgData, err := msg.Collect()
		if err != nil {
			log.Printf("[ERROR] Failed to collect message sections: %v", err)
			continue
		}

		if rawBody := msgData.FindBodySection(bodySection); rawBody != nil {
			bodyStr := string(rawBody)

			payload := parser.ParseEmailBody(bodyStr)

			if payload.TrackingNumber != "" || payload.IsLockerToken {
				accountID, err := db.GetAccountID(database, email)
				if err != nil {
					log.Printf("[ERROR] Database lookup failed for email hash: %v", err)
					continue
				}

				isLockerInt := 0
				if payload.IsLockerToken {
					isLockerInt = 1
				}

				shouldAlert, err := db.InsertOrUpdatePackage(
					database,
					accountID,
					payload.TrackingNumber,
					payload.Carrier,
					payload.LockerCode,
					isLockerInt,
					payload.IsDelivered,
				)
				if err != nil {
					log.Printf("[ERROR] Failed to persist package telemetry to DB: %v", err)
				} else {
					log.Printf("[OK] Routed %s telemetry data to Account ID %d", payload.Carrier, accountID)
					if shouldAlert && discord != nil {
						statusLabel := "Delivered"
						if payload.IsLockerToken {
							statusLabel = "Locker Code Ready"
						}
						discord.SendArrivalAlert(notifier.PackageAlert{
							Carrier:        payload.Carrier,
							TrackingNumber: payload.TrackingNumber,
							LockerCode:     payload.LockerCode,
							IsLocker:       payload.IsLockerToken,
							Status:         statusLabel,
						})
					}
				}
			}
		}
	}

	return nil
}
