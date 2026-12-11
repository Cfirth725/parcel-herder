package db

import (
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"fmt"
	"html"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaFS embed.FS

// InitDB initializes the database file connection and configures performance pragmas.
func InitDB(dbFilepath string) *sql.DB {
	if dir := filepath.Dir(dbFilepath); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0755); err != nil {
			log.Fatalf("[ERROR] Failed to create database directory %s: %v", dir, err)
		}
	}

	dsn := dbFilepath + "?_pragma=foreign_keys(ON)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	database, err := sql.Open("sqlite", dsn)
	if err != nil {
		log.Fatalf("[ERROR] Failed to connect to database: %v", err)
	}

	executeSchema(database)
	runMigrations(database)
	return database
}

// executeSchema reads the embedded schema DDL script and applies it to the database instance.
func executeSchema(database *sql.DB) {
	statements, err := schemaFS.ReadFile("schema.sql")
	if err != nil {
		log.Fatalf("[ERROR] Failed to read embedded database schema file: %v", err)
	}

	if _, err := database.Exec(string(statements)); err != nil {
		log.Fatalf("[ERROR] Failed to execute schema initialization script: %v", err)
	}

	log.Println("[INIT] Database architecture initialized smoothly via embedded schema.")
}

// runMigrations safely applies non-destructive column additions to existing SQLite files.
func runMigrations(database *sql.DB) {
	var count int
	err := database.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('packages') WHERE name = 'item_label'`).Scan(&count)
	if err == nil && count == 0 {
		if _, err := database.Exec(`ALTER TABLE packages ADD COLUMN item_label TEXT DEFAULT ''`); err != nil {
			log.Printf("[WARN] Migration check for item_label: %v", err)
		} else {
			log.Println("[INIT] Migrated packages table: added optional item_label column.")
		}
	}
}

// hashEmail normalizes an email address string and returns its SHA-256 hex digest.
func hashEmail(email string) string {
	cleanEmail := strings.TrimSpace(strings.ToLower(email))
	hasher := sha256.New()
	hasher.Write([]byte(cleanEmail))
	return hex.EncodeToString(hasher.Sum(nil))
}

// CreateAccount inserts a blind cryptographic hash of an email into the accounts mapping.
func CreateAccount(database *sql.DB, email string) (int64, error) {
	hashedEmail := hashEmail(email)
	query := `INSERT INTO accounts (email) VALUES (?) ON CONFLICT(email) DO UPDATE SET email=email;`

	result, err := database.Exec(query, hashedEmail)
	if err != nil {
		return 0, err
	}

	id, err := result.LastInsertId()
	if err != nil || id == 0 {
		return GetAccountID(database, email)
	}

	return id, nil
}

// GetAccountID fetches the unique internal row ID corresponding to a given email address string.
func GetAccountID(database *sql.DB, email string) (int64, error) {
	hashedEmail := hashEmail(email)
	var id int64
	err := database.QueryRow(`SELECT id FROM accounts WHERE email = ?;`, hashedEmail).Scan(&id)
	if err != nil {
		return 0, err
	}
	return id, nil
}

// InsertOrUpdatePackage writes parsed tracking telemetry and smart locker pins into the data layer defensively.
// Returns shouldAlert = true when a new delivery confirmation or a new locker pickup code is recorded.
func InsertOrUpdatePackage(database *sql.DB, accountID int64, trackingNum, carrier, lockerCode string, isLockerInt int, isDelivered bool) (bool, error) {
	tx, err := database.Begin()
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
				INSERT INTO packages (account_id, tracking_number, box_sequence, carrier, item_label, last_status, location_state, is_active, alert_sent, updated_at)
				VALUES (?, ?, ?, ?, '', ?, ?, 1, ?, CURRENT_TIMESTAMP);
			`
			if _, err := tx.Exec(insertQuery, accountID, trackingNum, nextSeq, carrier, statusStr, locationStr, alertFlag); err != nil {
				return false, err
			}
		} else {
			var existingAlertSent int
			err := tx.QueryRow(`SELECT alert_sent FROM packages WHERE tracking_number = ? AND box_sequence = 1`, trackingNum).Scan(&existingAlertSent)
			isNewRow := (err == sql.ErrNoRows)

			alertFlag := existingAlertSent
			if isDelivered && (isNewRow || existingAlertSent == 0) {
				alertFlag = 1
				shouldAlert = true
			}

			upsertQuery := `
				INSERT INTO packages (account_id, tracking_number, box_sequence, carrier, item_label, last_status, location_state, is_active, alert_sent, updated_at)
				VALUES (?, ?, 1, ?, '', ?, ?, 1, ?, CURRENT_TIMESTAMP)
				ON CONFLICT(tracking_number, box_sequence) DO UPDATE SET
					carrier = CASE WHEN packages.carrier = '' THEN excluded.carrier ELSE packages.carrier END,
					last_status = CASE WHEN excluded.last_status = 'Delivered' THEN 'Delivered' ELSE packages.last_status END,
					location_state = CASE WHEN excluded.last_status = 'Delivered' THEN 'Delivered' ELSE packages.location_state END,
					package_state = CASE WHEN excluded.last_status = 'Delivered' AND packages.alert_sent = 0 THEN 1 ELSE packages.package_state END,
					is_active = CASE WHEN excluded.last_status = 'Delivered' AND packages.alert_sent = 0 THEN 1 ELSE packages.is_active END,
					alert_sent = excluded.alert_sent,
					updated_at = CURRENT_TIMESTAMP;
			`
			if _, err := tx.Exec(upsertQuery, accountID, trackingNum, carrier, statusStr, locationStr, alertFlag); err != nil {
				return false, err
			}
		}
	}

	if lockerCode != "" {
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
		if _, err := tx.Exec(lockerQuery, accountID, lockerCode, isLockerInt, lockerCode, isLockerInt); err != nil {
			return false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return false, err
	}

	return shouldAlert, nil
}

// UpdatePackageLabel sanitizes and saves an optional human-readable item note on a package row.
func UpdatePackageLabel(database *sql.DB, id, rawLabel string) error {
	clean := html.EscapeString(strings.TrimSpace(rawLabel))
	if len(clean) > 120 {
		clean = clean[:120]
	}
	_, err := database.Exec(`UPDATE packages SET item_label = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, clean, id)
	return err
}

// ArchivePackage transitions a single shipment to package_state = 3 (Archived)
// so it is hidden from both the main dashboard and Waypoint's household API feed.
func ArchivePackage(db *sql.DB, id int) (int64, error) {
	res, err := db.Exec(`
		UPDATE packages
		SET package_state = 3, is_active = 0, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND package_state != 3`, id)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// AutoArchiveStaleDelivered transitions Delivered packages older than maxAge
// into package_state = 3 so forgotten doorstep deliveries eventually clear.
func AutoArchiveStaleDelivered(db *sql.DB, maxAge time.Duration) (int64, error) {
	cutoff := fmt.Sprintf("-%d seconds", int(maxAge.Seconds()))
	res, err := db.Exec(`
		UPDATE packages
		SET package_state = 3, is_active = 0, updated_at = CURRENT_TIMESTAMP
		WHERE package_state != 3
		  AND LOWER(last_status) = 'delivered'
		  AND updated_at < datetime('now', ?)`, cutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CheckDriverShortfalls verifies if an account holds packages marked delivered to a locker station
// that lack a corresponding active collection PIN inside locker_status.
func CheckDriverShortfalls(database *sql.DB, accountID int64) (bool, error) {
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

	if err := database.QueryRow(query, accountID).Scan(&count); err != nil {
		return false, err
	}

	return count > 0, nil
}

// IncrementPackageDelivery pushes the delivery target forward by 1 day cleanly.
func IncrementPackageDelivery(database *sql.DB, id string) error {
	query := `
		UPDATE packages 
		SET expected_delivery_date = date(COALESCE(NULLIF(expected_delivery_date, ''), 'now', 'localtime'), '+1 day'), 
		    updated_at = CURRENT_TIMESTAMP 
		WHERE id = ?;`
	_, err := database.Exec(query, id)
	return err
}

// DecrementPackageDelivery pulls the delivery date back by 1 day, enforcing a strict floor constraint at "today".
func DecrementPackageDelivery(database *sql.DB, id string) error {
	tx, err := database.Begin()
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
		return nil
	}

	newExpected := currentExpected.AddDate(0, 0, -1)
	if _, err := tx.Exec(`UPDATE packages SET expected_delivery_date = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?;`, newExpected.Format("2006-01-02"), id); err != nil {
		return err
	}

	return tx.Commit()
}
