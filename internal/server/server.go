package server

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Cfirth725/parcel-herder/internal/db"
)

// Server holds the application dependencies, primarily the SQL database connection pool.
type Server struct {
	DB *sql.DB
}

// PackageView represents the flattened structure of a shipment for UI rendering.
type PackageView struct {
	ID                   int
	TrackingNumber       string
	Carrier              string
	ItemLabel            string
	Status               string
	CreatedAt            string
	TrackingURL          string
	ExpectedDeliveryDate string
	PackageState         int
	UrgencyClass         string
}

// DashboardData consolidates package streams and active master locker PINs into a single template payload.
type DashboardData struct {
	Packages   []PackageView
	LockerCode string
}

// HouseholdPackageDTO represents a single active delivery item for the Waypoint kiosk API.
type HouseholdPackageDTO struct {
	ID                   int    `json:"id"`
	TrackingNumber       string `json:"tracking_number"`
	Carrier              string `json:"carrier"`
	ItemLabel            string `json:"item_label"`
	Status               string `json:"status"`
	LocationState        string `json:"location_state"`
	ExpectedDeliveryDate string `json:"expected_delivery_date"`
	Urgency              string `json:"urgency"`
	TrackingURL          string `json:"tracking_url"`
	UpdatedAt            string `json:"updated_at"`
}

// HouseholdPackagesResponse is the JSON contract served to Waypoint.
type HouseholdPackagesResponse struct {
	Status     string                `json:"status"`
	Timestamp  string                `json:"timestamp"`
	LockerCode string                `json:"locker_code"`
	Count      int                   `json:"count"`
	Packages   []HouseholdPackageDTO `json:"packages"`
}

// NewServer initializes and returns a pointer to a new Server instance.
func NewServer(database *sql.DB) *Server {
	return &Server{DB: database}
}

// HealthHandler provides an unauthenticated liveness endpoint for Docker and Waypoint probes.
func (s *Server) HealthHandler(w http.ResponseWriter, r *http.Request) {
	if err := s.DB.Ping(); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":"error","db":"unreachable"}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// apiKeyAuth guards /api/v1/* endpoints using PARCEL_HERDER_API_KEY (or API_KEY).
func apiKeyAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		expectedKey := strings.TrimSpace(os.Getenv("PARCEL_HERDER_API_KEY"))
		if expectedKey == "" {
			expectedKey = strings.TrimSpace(os.Getenv("API_KEY"))
		}

		providedKey := strings.TrimSpace(r.Header.Get("X-API-Key"))
		if expectedKey == "" || subtle.ConstantTimeCompare([]byte(providedKey), []byte(expectedKey)) != 1 {
			log.Printf("[SECURE] Blocked unauthorized API request to %s from %s", r.URL.Path, r.RemoteAddr)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"status":"error","message":"unauthorized"}`))
			return
		}

		next(w, r)
	}
}

// HouseholdPackagesAPIHandler returns active packages and any active locker PIN for Waypoint.
func (s *Server) HouseholdPackagesAPIHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	var lockerCode string
	_ = s.DB.QueryRow(`SELECT latest_code FROM locker_status WHERE is_active = 1 ORDER BY updated_at DESC LIMIT 1`).Scan(&lockerCode)

	query := `
		SELECT 
			id, 
			tracking_number, 
			carrier, 
			COALESCE(item_label, ''),
			last_status,
			location_state,
			COALESCE(expected_delivery_date, ''), 
			updated_at
		FROM packages 
		WHERE package_state != 3 
		ORDER BY 
			CASE 
				WHEN expected_delivery_date = date('now', 'localtime') THEN 0 
				WHEN expected_delivery_date < date('now', 'localtime') AND expected_delivery_date != '' THEN 1 
				ELSE 2 
			END, 
			id DESC`

	rows, err := s.DB.Query(query)
	if err != nil {
		log.Printf("[ERROR] Household API query failed: %v", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	nowStr := time.Now().Format("2006-01-02")
	items := make([]HouseholdPackageDTO, 0)

	for rows.Next() {
		var pkg HouseholdPackageDTO
		if err := rows.Scan(
			&pkg.ID,
			&pkg.TrackingNumber,
			&pkg.Carrier,
			&pkg.ItemLabel,
			&pkg.Status,
			&pkg.LocationState,
			&pkg.ExpectedDeliveryDate,
			&pkg.UpdatedAt,
		); err != nil {
			continue
		}

		pkg.TrackingURL = resolveSmartLink(pkg.Carrier, pkg.TrackingNumber)
		pkg.Urgency = "normal"
		if pkg.ExpectedDeliveryDate != "" {
			if pkg.ExpectedDeliveryDate == nowStr {
				pkg.Urgency = "today"
			} else if pkg.ExpectedDeliveryDate < nowStr {
				pkg.Urgency = "stale"
			}
		}

		items = append(items, pkg)
	}

	resp := HouseholdPackagesResponse{
		Status:     "ok",
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
		LockerCode: lockerCode,
		Count:      len(items),
		Packages:   items,
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// clearMasterLocker runs the atomic transaction to deactivate active locker PINs
// and cascade-archive any unverified building-locker shortfall packages.
func (s *Server) clearMasterLocker() (int64, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	if _, err := tx.Exec("UPDATE locker_status SET is_active = 0, updated_at = CURRENT_TIMESTAMP WHERE is_active = 1"); err != nil {
		return 0, err
	}

	res, err := tx.Exec("UPDATE packages SET package_state = 3, updated_at = CURRENT_TIMESTAMP WHERE package_state = 2")
	if err != nil {
		return 0, err
	}

	rowsAffected, _ := res.RowsAffected()

	if err := tx.Commit(); err != nil {
		return 0, err
	}

	return rowsAffected, nil
}

// ClearLockerAPIHandler handles authenticated POST /api/v1/locker/clear requests from Waypoint.
func (s *Server) ClearLockerAPIHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	rowsAffected, err := s.clearMasterLocker()
	if err != nil {
		log.Printf("[ERROR] API failed to clear locker code: %v", err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"status":"error","message":"failed to clear locker code"}`))
		return
	}

	log.Printf("[API] Master locker code cleared via Waypoint kiosk. Cascade-archived %d unverified locker packages.", rowsAffected)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok","locker_code":""}`))
}

// ArchivePackageAPIHandler handles authenticated POST /api/v1/packages/{id}/archive requests from Waypoint.
func (s *Server) ArchivePackageAPIHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	id, err := strconv.Atoi(strings.TrimSpace(r.PathValue("id")))
	if err != nil || id <= 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"status":"error","message":"invalid package id"}`))
		return
	}

	res, err := s.DB.Exec(`
		UPDATE packages
		SET package_state = 3, is_active = 0, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND package_state != 3`, id)
	if err != nil {
		log.Printf("[ERROR] API failed to archive package %d: %v", id, err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"status":"error","message":"failed to archive package"}`))
		return
	}

	rowsAffected, _ := res.RowsAffected()
	if rowsAffected == 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"status":"error","message":"package not found or already archived"}`))
		return
	}

	log.Printf("[API] Package ID %d archived (package_state = 3) via Waypoint kiosk.", id)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, `{"status":"ok","id":%d}`, id)
}

// DashboardHandler pulls active logistics telemetry and executes the high-contrast dashboard layout.
func (s *Server) DashboardHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	var data DashboardData

	err := s.DB.QueryRow("SELECT latest_code FROM locker_status WHERE account_id = 1 AND is_active = 1").Scan(&data.LockerCode)
	if err != nil && err != sql.ErrNoRows {
		log.Printf("[ERROR] Failed to query locker status: %v", err)
	}

	query := `
		SELECT 
			id, 
			tracking_number, 
			carrier, 
			COALESCE(item_label, ''),
			COALESCE(last_status, 'In Transit'),
			datetime(updated_at, 'localtime'), 
			COALESCE(expected_delivery_date, ''), 
			package_state 
		FROM packages 
		WHERE package_state != 3 
		ORDER BY 
			CASE 
				WHEN expected_delivery_date = date('now', 'localtime') THEN 0 
				WHEN expected_delivery_date < date('now', 'localtime') AND expected_delivery_date != '' THEN 1 
				ELSE 2 
			END, 
			id DESC`

	rows, err := s.DB.Query(query)
	if err != nil {
		log.Printf("[ERROR] Failed to query packages: %v", err)
		http.Error(w, "Internal Server Database Error", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	nowStr := time.Now().Format("2006-01-02")

	for rows.Next() {
		var p PackageView
		err := rows.Scan(&p.ID, &p.TrackingNumber, &p.Carrier, &p.ItemLabel, &p.Status, &p.CreatedAt, &p.ExpectedDeliveryDate, &p.PackageState)
		if err != nil {
			log.Printf("[ERROR] Row scanning failure: %v", err)
			continue
		}

		p.TrackingURL = resolveSmartLink(p.Carrier, p.TrackingNumber)
		p.UrgencyClass = "urgency-normal"

		if p.ExpectedDeliveryDate != "" {
			if p.ExpectedDeliveryDate == nowStr {
				p.UrgencyClass = "urgency-today"
			} else if p.ExpectedDeliveryDate < nowStr {
				p.UrgencyClass = "urgency-stale"
			}
		}

		data.Packages = append(data.Packages, p)
	}

	tmpl, err := template.ParseFiles("web/templates/dashboard.html")
	if err != nil {
		log.Printf("[ERROR] Template parsing failure: %v", err)
		http.Error(w, "UI Template Render Error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.Execute(w, data); err != nil {
		log.Printf("[ERROR] Template execution failure: %v", err)
	}
}

// Start registers the routes, mounts the flat static assets directory, and serves the HTTP core.
func (s *Server) Start(port string) {
	http.HandleFunc("/health", s.HealthHandler)
	http.HandleFunc("/api/v1/packages/household", apiKeyAuth(s.HouseholdPackagesAPIHandler))
	http.HandleFunc("POST /api/v1/packages/{id}/archive", apiKeyAuth(s.ArchivePackageAPIHandler))
	http.HandleFunc("/api/v1/locker/clear", apiKeyAuth(s.ClearLockerAPIHandler))

	http.HandleFunc("/", s.DashboardHandler)
	http.HandleFunc("/locker/clear", s.LockerClearHandler)
	http.HandleFunc("/package/archive", s.ArchivePackageHandler)
	http.HandleFunc("/package/to-locker", s.MoveToLockerHandler)
	http.HandleFunc("/package/delay", s.DelayPackageHandler)
	http.HandleFunc("/package/speedup", s.SpeedUpPackageHandler)
	http.HandleFunc("/package/convert-usps", s.ConvertToUSPSHandler)
	http.HandleFunc("/package/label", s.UpdatePackageLabelHandler)
	http.HandleFunc("/package/manual", s.ManualAddPackageHandler)

	fs := http.FileServer(http.Dir("web/static"))
	http.Handle("/static/", http.StripPrefix("/static/", fs))

	log.Printf("[SERVER] High-Contrast Delivery Dashboard launching on http://localhost:%s", port)
	if err := http.ListenAndServe(":"+port, nil); err != nil {
		log.Fatalf("[CRITICAL] Dashboard server crashed: %v", err)
	}
}

// resolveSmartLink pairs a tracking number with a carrier's native deep-link syntax.
func resolveSmartLink(carrier, trackingNum string) string {
	switch carrier {
	case "USPS", "USPS (via Etsy)":
		return "https://tools.usps.com/go/TrackConfirmAction?tLabels=" + trackingNum
	case "FedEx":
		return "https://www.fedex.com/fedextrack/?trknbr=" + trackingNum
	case "UPS", "UPS (via Etsy)":
		return "https://www.ups.com/track?tracknum=" + trackingNum
	case "DHL":
		return "https://www.dhl.com/en/express/tracking.html?AWB=" + trackingNum
	case "OSM":
		if len(trackingNum) >= 20 {
			return "https://tools.usps.com/go/TrackConfirmAction?tLabels=" + trackingNum
		}
		return "https://www.osmworldwide.com/tracking/?trackingNumbers=" + trackingNum
	default:
		return ""
	}
}

// UpdatePackageLabelHandler saves an optional human-readable note describing what is inside the shipment.
func (s *Server) UpdatePackageLabelHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	id := r.FormValue("id")
	label := r.FormValue("item_label")
	if err := db.UpdatePackageLabel(s.DB, id, label); err != nil {
		log.Printf("[ERROR] Failed to update label for package %s: %v", id, err)
		http.Error(w, "Database Error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusSeeOther)
}

// LockerClearHandler handles POST requests to clear the active master locker PIN
// and cascade-archives any unverified building locker packages.
func (s *Server) LockerClearHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	rowsAffected, err := s.clearMasterLocker()
	if err != nil {
		log.Printf("[ERROR] Failed to clear locker code: %v", err)
		http.Error(w, "Database Update Failure", http.StatusInternalServerError)
		return
	}

	log.Printf("[OK] Master locker code manually deactivated. Cascade-archived %d unverified locker packages.", rowsAffected)

	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusSeeOther)
}

// ArchivePackageHandler handles POST requests to transition packages into the historical archive state.
func (s *Server) ArchivePackageHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	id := r.FormValue("id")
	if _, err := s.DB.Exec("UPDATE packages SET package_state = 3, updated_at = CURRENT_TIMESTAMP WHERE id = ?", id); err != nil {
		log.Printf("[ERROR] Failed to archive package %s: %v", id, err)
		http.Error(w, "Database Error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusSeeOther)
}

// MoveToLockerHandler processes fallback actions for carrier package locker delivery shortfalls.
func (s *Server) MoveToLockerHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	id := r.FormValue("id")
	if _, err := s.DB.Exec("UPDATE packages SET package_state = 2, updated_at = CURRENT_TIMESTAMP WHERE id = ?", id); err != nil {
		log.Printf("[ERROR] Failed to shift package %s to locker state: %v", id, err)
		http.Error(w, "Database Error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusSeeOther)
}

// DelayPackageHandler appends a +1 day increment to the dynamic expected arrival trajectory row.
func (s *Server) DelayPackageHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	id := r.FormValue("id")
	if err := db.IncrementPackageDelivery(s.DB, id); err != nil {
		log.Printf("[ERROR] Failed to delay package %s: %v", id, err)
		http.Error(w, "Database Error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusSeeOther)
}

// SpeedUpPackageHandler pulls the delivery date back 1 day with boundary safeguards.
func (s *Server) SpeedUpPackageHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	id := r.FormValue("id")
	if err := db.DecrementPackageDelivery(s.DB, id); err != nil {
		log.Printf("[ERROR] Failed to advance package timeline %s: %v", id, err)
		http.Error(w, "Database Error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusSeeOther)
}

// ConvertToUSPSHandler upgrades a shipping partner package card directly to standard USPS tracking.
func (s *Server) ConvertToUSPSHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	id := r.FormValue("id")
	if _, err := s.DB.Exec(`UPDATE packages SET carrier = 'USPS', updated_at = CURRENT_TIMESTAMP WHERE id = ?`, id); err != nil {
		log.Printf("[ERROR] Failed to convert package %s to USPS: %v", id, err)
		http.Error(w, "Database Modification Error", http.StatusInternalServerError)
		return
	}

	log.Printf("[OK] Package ID %s carrier manually converted to USPS.", id)

	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusSeeOther)
}

// ManualAddPackageHandler processes POST requests from the UI sidebar
// to manually inject a package tracking target into the local database plane.
func (s *Server) ManualAddPackageHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	trackingNum := strings.TrimSpace(r.FormValue("tracking_number"))
	carrier := strings.TrimSpace(r.FormValue("carrier"))
	itemLabel := html.EscapeString(strings.TrimSpace(r.FormValue("item_label")))

	if trackingNum == "" || carrier == "" {
		http.Error(w, "Bad Request: Missing Tracking Number or Carrier", http.StatusBadRequest)
		return
	}

	expectedDate := time.Now().Format("2006-01-02")

	query := `
		INSERT INTO packages (account_id, tracking_number, carrier, item_label, expected_delivery_date, package_state, last_status, location_state, updated_at)
		VALUES (1, ?, ?, ?, ?, 0, 'In Transit', 'In Transit', CURRENT_TIMESTAMP)
		ON CONFLICT(tracking_number, box_sequence) DO UPDATE SET
			item_label = CASE WHEN EXCLUDED.item_label != '' THEN EXCLUDED.item_label ELSE packages.item_label END,
			expected_delivery_date = COALESCE(NULLIF(EXCLUDED.expected_delivery_date, ''), expected_delivery_date),
			updated_at = CURRENT_TIMESTAMP;
	`

	if _, err := s.DB.Exec(query, trackingNum, carrier, itemLabel, expectedDate); err != nil {
		log.Printf("[ERROR] Failed to manually inject package %s: %v", trackingNum, err)
		http.Error(w, "Database Modification Failure", http.StatusInternalServerError)
		return
	}

	log.Printf("[OK] Package %s (%s) manually registered to Master Profile.", trackingNum, carrier)

	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusSeeOther)
}

// StartArchivingCron boots an asynchronous background ticker that periodically
// sweeps historical archived shipments out of the active packages table layer.
func (s *Server) StartArchivingCron(interval time.Duration) {
	ticker := time.NewTicker(interval)

	autoArchiveHours := 36
	if raw := strings.TrimSpace(os.Getenv("DELIVERED_AUTO_ARCHIVE_HOURS")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			autoArchiveHours = parsed
		}
	}
	cutoff := fmt.Sprintf("-%d hours", autoArchiveHours)

	go func() {
		log.Printf("[INIT] Automated Package Archiving Cron activated (Interval: %v, Delivered TTL: %dh)", interval, autoArchiveHours)
		for range ticker.C {
			if autoRes, err := s.DB.Exec(`
				UPDATE packages
				SET package_state = 3, is_active = 0, updated_at = CURRENT_TIMESTAMP
				WHERE package_state != 3
				  AND LOWER(last_status) = 'delivered'
				  AND updated_at < datetime('now', ?)`, cutoff); err != nil {
				log.Printf("[ERROR] Auto-archive delivered sweep failed: %v", err)
			} else if n, _ := autoRes.RowsAffected(); n > 0 {
				log.Printf("[OK] Auto-archived %d Delivered packages older than %dh.", n, autoArchiveHours)
			}

			res, err := s.DB.Exec(`
				DELETE FROM packages 
				WHERE package_state = 3 
				  AND updated_at < datetime('now', '-7 days')`)
			if err != nil {
				log.Printf("[ERROR] Archiving cron failed during database purge sweep: %v", err)
				continue
			}

			rowsDeleted, _ := res.RowsAffected()
			if rowsDeleted > 0 {
				log.Printf("[OK] Archiving Cron Sweep Complete: Vacuumed %d stale historical records from disk.", rowsDeleted)
			}
		}
	}()
}

// StartShortfallTicker boots an asynchronous background worker that periodically
// audits the local data plane for carrier locker delivery shortfalls.
func (s *Server) StartShortfallTicker(interval time.Duration) {
	ticker := time.NewTicker(interval)

	go func() {
		log.Printf("[INIT] Driver-Shortfall Ticker Loop activated (Interval: %v)", interval)
		for range ticker.C {
			hasShortfall, err := s.CheckDriverShortfallsLocal()
			if err != nil {
				log.Printf("[ERROR] Shortfall ticker failed to audit database: %v", err)
				continue
			}

			if hasShortfall {
				log.Println("[WARN] ALERT: Driver Shortfall Detected! Packages are marked delivered to a building locker, but your Master Locker PIN is currently blank or inactive.")
			}
		}
	}()
}

// CheckDriverShortfallsLocal inspects the local data plane for carrier locker delivery shortfalls,
// strictly targeting packages whose expected delivery trajectory is set for today.
func (s *Server) CheckDriverShortfallsLocal() (bool, error) {
	var count int
	query := `
		SELECT COUNT(*) 
		FROM packages p
		LEFT JOIN locker_status l ON p.account_id = l.account_id AND l.is_active = 1
		WHERE p.account_id = 1 
		  AND p.expected_delivery_date = date('now', 'localtime')
		  AND p.last_status = 'Delivered' 
		  AND (p.location_state LIKE '%Locker%' OR p.location_state LIKE '%Hub%')
		  AND (l.latest_code IS NULL OR l.latest_code = '');
	`

	if err := s.DB.QueryRow(query).Scan(&count); err != nil {
		return false, err
	}

	return count > 0, nil
}
