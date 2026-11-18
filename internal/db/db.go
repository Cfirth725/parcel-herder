package db

import (
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

//go:embed schema.sql
var schemaFS embed.FS

// InitDB initializes the database file connection and configures performance pragmas.
func InitDB(dbFilepath string) *sql.DB {
	// Ensure the parent directory exists (e.g., ./data) before opening SQLite
	if dir := filepath.Dir(dbFilepath); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0755); err != nil {
			log.Fatalf("[ERROR] Failed to create database directory %s: %v", dir, err)
		}
	}

	db, err := sql.Open("sqlite3", dbFilepath)
	if err != nil {
		log.Fatalf("[ERROR] Failed to connect to database: %v", err)
	}

	_, err = db.Exec(`PRAGMA foreign_keys = ON; PRAGMA journal_mode = WAL;`)
	if err != nil {
		log.Fatalf("[ERROR] Failed to set SQLite pragmas: %v", err)
	}

	executeSchema(db)
	return db
}

// executeSchema reads the embedded schema DDL script and applies it to the database instance.
func executeSchema(db *sql.DB) {
	statements, err := schemaFS.ReadFile("schema.sql")
	if err != nil {
		log.Fatalf("[ERROR] Failed to read embedded database schema file: %v", err)
	}

	_, err = db.Exec(string(statements))
	if err != nil {
		log.Fatalf("[ERROR] Failed to execute schema initialization script: %v", err)
	}

	log.Println("[INIT] Database architecture initialized smoothly via embedded schema.")
}

// hashEmail normalizes an email address string and returns its SHA-256 hex digest.
func hashEmail(email string) string {
	cleanEmail := strings.TrimSpace(strings.ToLower(email))
	hasher := sha256.New()
	hasher.Write([]byte(cleanEmail))
	return hex.EncodeToString(hasher.Sum(nil))
}

// CreateAccount inserts a blind cryptographic hash of an email into the accounts mapping.
func CreateAccount(db *sql.DB, email string) (int64, error) {
	hashedEmail := hashEmail(email)

	query := `INSERT INTO accounts (email) VALUES (?) ON CONFLICT(email) DO UPDATE SET email=email;`

	result, err := db.Exec(query, hashedEmail)
	if err != nil {
		return 0, err
	}

	id, err := result.LastInsertId()
	if err != nil || id == 0 {
		return GetAccountID(db, email)
	}

	return id, nil
}

// GetAccountID fetches the unique internal row ID corresponding to a given email address string.
func GetAccountID(db *sql.DB, email string) (int64, error) {
	hashedEmail := hashEmail(email)
	var id int64
	query := `SELECT id FROM accounts WHERE email = ?;`

	err := db.QueryRow(query, hashedEmail).Scan(&id)
	if err != nil {
		return 0, err
	}

	return id, nil
}

// InsertOrUpdatePackage writes parsed tracking telemetry and smart locker pins into the data layer defensively.
// Returns shouldAlert = true when a new delivery confirmation or a new locker pickup code is recorded.
func InsertOrUpdatePackage(db *sql.DB, accountID int64, trackingNum, carrier, lockerCode string, isLockerInt int, isDelivered bool) (bool, error) {
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	shouldAlert := false
	statusStr := "In Transit"
	locationStr := "Sorting Facility"
	if isDelivered {
		statusStr = "Delivered"
		locationStr = "Delivered"
	}

	if trackingNum != "" {
		if trackingNum == "MANUAL_ACTION_REQUIRED" {
			var maxSeq int
			err := tx.QueryRow(`SELECT COALESCE(MAX(box_sequence), 0) FROM packages WHERE tracking_number = 'MANUAL_ACTION_REQUIRED'`).Scan(&maxSeq)
			if err != nil {
				return false, err
			}
			nextSeq := maxSeq + 1

			alertFlag := 0
			if isDelivered {
				alertFlag = 1
				shouldAlert = true
			} else {
				locationStr = "Action Required"
			}

			insertQuery := `
				INSERT INTO packages (account_id, tracking_number, box_sequence, carrier, last_status, location_state, is_active, alert_sent, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, 1, ?, CURRENT_TIMESTAMP);
			`
			_, err = tx.Exec(insertQuery, accountID, trackingNum, nextSeq, carrier, statusStr, locationStr, alertFlag)
			if err != nil {
				return false, err
			}
		} else {
			// Check existing alert_sent state before upserting so we never duplicate delivery pings
			var existingAlertSent int
			err := tx.QueryRow(`SELECT alert_sent FROM packages WHERE tracking_number = ? AND box_sequence = 1`, trackingNum).Scan(&existingAlertSent)
			isNewRow := (err == sql.ErrNoRows)

			alertFlag := existingAlertSent
			if isDelivered && (isNewRow || existingAlertSent == 0) {
				alertFlag = 1
				shouldAlert = true
			}

			upsertQuery := `
				INSERT INTO packages (account_id, tracking_number, box_sequence, carrier, last_status, location_state, is_active, alert_sent, updated_at)
				VALUES (?, ?, 1, ?, ?, ?, 1, ?, CURRENT_TIMESTAMP)
				ON CONFLICT(tracking_number, box_sequence) DO UPDATE SET
					last_status = CASE WHEN excluded.last_status = 'Delivered' THEN 'Delivered' ELSE packages.last_status END,
					location_state = CASE WHEN excluded.last_status = 'Delivered' THEN 'Delivered' ELSE packages.location_state END,
					alert_sent = excluded.alert_sent,
					updated_at = CURRENT_TIMESTAMP;
			`
			_, err = tx.Exec(upsertQuery, accountID, trackingNum, carrier, statusStr, locationStr, alertFlag)
			if err != nil {
				return false, err
			}
		}
	}

	if lockerCode != "" {
		// Only alert if this is a brand-new code or the locker wasn't already active with this exact PIN
		var prevCode string
		var prevActive int
		err := tx.QueryRow(`SELECT latest_code, is_active FROM locker_status WHERE account_id = ?`, accountID).Scan(&prevCode, &prevActive)
		if err == sql.ErrNoRows || prevCode != lockerCode || prevActive == 0 {
			shouldAlert = true
		}

		lockerQuery := `
			INSERT INTO locker_status (account_id, latest_code, is_active, updated_at)
			VALUES (?, ?, ?, CURRENT_TIMESTAMP)
			ON CONFLICT(account_id) DO UPDATE SET
				latest_code = ?,
				is_active = ?,
				updated_at = CURRENT_TIMESTAMP;
		`
		_, err = tx.Exec(lockerQuery, accountID, lockerCode, isLockerInt, lockerCode, isLockerInt)
		if err != nil {
			return false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return false, err
	}

	return shouldAlert, nil
}

// CheckDriverShortfalls verifies if an account holds packages marked delivered to a locker station
// that lack a corresponding active collection PIN inside locker_status.
func CheckDriverShortfalls(db *sql.DB, accountID int64) (bool, error) {
	var count int
	query := `
		SELECT COUNT(*) 
		FROM packages p
		LEFT JOIN locker_status l ON p.account_id = l.account_id AND l.is_active = 1
		WHERE p.account_id = ? 
		  AND p.last_status = 'Delivered' 
		  AND (p.location_state LIKE '%Locker%' OR p.location_state LIKE '%Hub%')
		  AND (l.latest_code IS NULL OR l.latest_code = '');
	`

	err := db.QueryRow(query, accountID).Scan(&count)
	if err != nil {
		return false, err
	}

	return count > 0, nil
}

// IncrementPackageDelivery pushes the delivery target forward by 1 day cleanly.
func IncrementPackageDelivery(db *sql.DB, id string) error {
	query := `
		UPDATE packages 
		SET expected_delivery_date = date(COALESCE(NULLIF(expected_delivery_date, ''), 'now', 'localtime'), '+1 day'), 
		    updated_at = CURRENT_TIMESTAMP 
		WHERE id = ?;`
	_, err := db.Exec(query, id)
	return err
}

// DecrementPackageDelivery pulls the delivery date back by 1 day, enforcing a strict floor constraint at "today".
func DecrementPackageDelivery(db *sql.DB, id string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var dateStr string
	if err := tx.QueryRow("SELECT expected_delivery_date FROM packages WHERE id = ?", id).Scan(&dateStr); err != nil {
		return err
	}

	if dateStr == "" {
		return nil
	}

	currentExpected, err := time.Parse("2006-01-02", dateStr)
	if err != nil {
		return err
	}

	now := time.Now().Local()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	if !currentExpected.After(today) {
		return nil // Floor boundary hit, return cleanly
	}

	newExpected := currentExpected.AddDate(0, 0, -1)
	query := `UPDATE packages SET expected_delivery_date = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?;`
	if _, err := tx.Exec(query, newExpected.Format("2006-01-02"), id); err != nil {
		return err
	}

	return tx.Commit()
}
