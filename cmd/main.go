package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Cfirth725/parcel-herder/internal/db"
	"github.com/Cfirth725/parcel-herder/internal/notifier"
	"github.com/Cfirth725/parcel-herder/internal/scraper"
	"github.com/Cfirth725/parcel-herder/internal/server"
	"github.com/joho/godotenv"
)

// TargetAccount encapsulates user authentication credentials for dynamic stream mapping.
type TargetAccount struct {
	Email    string
	Password string
}

// main initializes application components, schedules background tickers,
// provisions configured accounts, and mounts real-time IMAP stream workers.
func main() {
	healthcheck := flag.Bool("healthcheck", false, "Run local HTTP health probe and exit")
	flag.Parse()
	if *healthcheck {
		port := os.Getenv("PORT")
		if port == "" {
			port = "8080"
		}
		client := &http.Client{Timeout: 3 * time.Second}
		resp, err := client.Get("http://127.0.0.1:" + port + "/health")
		if err != nil || resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		os.Exit(0)
	}

	if err := godotenv.Load(); err != nil {
		log.Println("[WARN] No .env file found, defaulting to system environment variables")
	}

	dbPath := os.Getenv("DB_PATH")
	if dbPath == "" {
		dbPath = "data/parcel_herder.db"
	}

	database := db.InitDB(dbPath)
	discordNotifier := notifier.NewDiscordNotifier()

	imapServer := os.Getenv("YAHOO_IMAP_SERVER")
	if imapServer == "" {
		log.Fatalf("[CRITICAL] Configuration Failure: YAHOO_IMAP_SERVER variable is missing or blank")
	}

	// Pipeline infrastructure array dynamically allocated based on runtime environment state
	var targets []TargetAccount

	// Conditionally validate and append User 1 stream configurations
	email1 := os.Getenv("USER_1_EMAIL")
	pass1 := os.Getenv("YAHOO_PASSWORD_1")
	if email1 != "" && pass1 != "" {
		id1, err := db.CreateAccount(database, email1)
		if err != nil {
			log.Fatalf("[ERROR] Failed to provision User 1: %v", err)
		}
		log.Printf("[SECURE] Secure Blind Index Account mapped successfully [Internal ID: %d]", id1)
		targets = append(targets, TargetAccount{Email: email1, Password: pass1})
	}

	// Conditionally validate and append User 2 stream configurations
	email2 := os.Getenv("USER_2_EMAIL")
	pass2 := os.Getenv("YAHOO_PASSWORD_2")
	if email2 != "" && pass2 != "" {
		id2, err := db.CreateAccount(database, email2)
		if err != nil {
			log.Fatalf("[ERROR] Failed to provision User 2: %v", err)
		}
		log.Printf("[SECURE] Secure Blind Index Account mapped successfully [Internal ID: %d]", id2)
		targets = append(targets, TargetAccount{Email: email2, Password: pass2})
	}

	// Defensive Guardrail: Terminate runtime early if zero valid profiles are active
	if len(targets) == 0 {
		log.Fatalf("[ERROR] Core Execution Stalled: No active user accounts were configured in the environment")
	}

	log.Printf("[INIT] Database architecture mounted. %d active real-time profiles active.", len(targets))

	// --- Real-Time Logistics Event Backend Streaming Daemon (IMAP IDLE) ---
	log.Println("[SYNC] Initializing real-time persistent streaming loops...")
	for _, target := range targets {
		t := target // Explicit local re-allocation ensures closure isolation safety across concurrent boundaries
		go func() {
			for {
				err := scraper.StartRealtimeLogisticsListener(imapServer, t.Email, t.Password, database, discordNotifier)
				if err != nil {
					log.Printf("[FATAL FAILURE] Real-time IMAP stream disconnected for %s: %v", t.Email, err)
					log.Printf("[RECOVERY] Attempting socket stream reconnection for %s in 10 seconds...", t.Email)
					time.Sleep(10 * time.Second)
				}
			}
		}()
	}

	appPort := os.Getenv("PORT")
	if appPort == "" {
		log.Fatalf("[CRITICAL] Configuration Failure: PORT variable is missing or blank in your local environment")
	}

	srv := server.NewServer(database)
	srv.StartArchivingCron(12 * time.Hour)
	srv.StartShortfallTicker(10 * time.Minute)

	// --- Graceful Shutdown Management System ---
	shutdownChan := make(chan os.Signal, 1)
	signal.Notify(shutdownChan, os.Interrupt, syscall.SIGTERM)

	go func() {
		srv.Start(appPort)
	}()

	<-shutdownChan
	log.Println("\n[SHUTDOWN] Intercepted termination signal. Initiating graceful fallback...")

	// Force an SQLite checkpoint to flush WAL and SHM memory caches cleanly to physical disk storage
	log.Println("[SHUTDOWN] Executing structural checkpoint to flush WAL log layers...")
	_, err := database.Exec("PRAGMA wal_checkpoint(TRUNCATE);")
	if err != nil {
		log.Printf("[ERROR] Failed to checkpoint WAL log layers: %v", err)
	}

	log.Println("[SHUTDOWN] Severing thread-safe connection pools...")
	if err := database.Close(); err != nil {
		log.Printf("[ERROR] Database closure failed: %v", err)
	}

	log.Println("[OK] Parcel Herder shut down gracefully. Disk state is immaculate. Goodbye!")
}
