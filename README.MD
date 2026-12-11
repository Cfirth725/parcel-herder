# 📦 Parcel Herder

A lightweight, concurrent logistics background daemon and dashboard built in Go 1.27. `parcel-herder` runs locally on a home lab node, scraping inbound shipping notifications via secure real-time IMAP IDLE streams, managing carrier telemetry with a pure-Go SQLite engine, providing a single-pane-of-glass dashboard view for pending deliveries and smart locker pickup tokens, and serving a JSON kiosk feed for Waypoint.

## ✨ Key Architectural Features
- **Real-Time IMAP IDLE Streaming:** Rejects resource-heavy periodic polling in favor of persistent, event-driven socket listening on the isolated `Logistics` mailbox folder.
- **Multi-Tenant State Management:** Spins up independent background worker goroutines per configured email account, dynamically skipping unconfigured slots to ensure clean logs.
- **Cryptographic Blind Indexing:** Enforces a DevSecOps-first approach by storing SHA-256 hashes of incoming emails, keeping raw personal identities completely off disk.
- **Pure-Go SQLite & Auto-Migrations:** Built on `modernc.org/sqlite` (`CGO_ENABLED=0`) with WAL mode, busy timeouts, graceful shutdown checkpoints, and non-destructive schema migrations.
- **MIME & HTML-Safe Carrier Extraction:** Unfolds quoted-printable soft breaks, strips HTML tags and retail order IDs (`111-1234567-1234567`), verifies UPS Mod-10 checksums, and requires carrier-anchored context before matching FedEx or DHL tracking numbers.
- **Optional Shipment Labeling:** Lets you tag any tracked or manual package with a custom note (e.g., gifts or mystery boxes) directly from the dashboard and surfaces those labels in the Waypoint kiosk feed.
- **Locker Token Consolidation & Atomic Cascades:** Pins a unified master locker key console at the top of the viewport. Deactivating the master code triggers an atomic database transaction that automatically archive-sweeps all unverified locker shortfall packages simultaneously.
- **Smart Link Resolver:** Computes dynamic, native deep-links client-side for **USPS, FedEx, UPS, DHL, and OSM Worldwide**, leapfrogging commercial email marketing redirect servers.
- **Outbound Webhook Alerting:** Dispatches rich Discord embed notifications via non-blocking HTTP workers upon package arrival or new locker PINs, with database-backed alert deduplication and 429 rate-limit backoff.
- **Headless Kiosk API (`Waypoint` Integration):** Exposes an unauthenticated `/health` probe alongside `X-API-Key`-guarded endpoints (`GET /api/v1/packages/household`, `POST /api/v1/locker/clear`, and `POST /api/v1/packages/{id}/archive`) for two-way Fire HD 10 kiosk state syncing.
- **Persistent Delivery Visibility:** Keeps `Delivered` shipments highlighted on both the web dashboard and Waypoint kiosk feed until manually archived (`package_state = 3`) from either interface, before a 12-hour cron sweep purges archived records older than 7 days.

## 🛠️ Project File Layout
```text
├── cmd/
│   └── main.go                 # App entry point, native -healthcheck flag, IMAP IDLE workers, & server init
├── internal/
│   ├── db/
│   │   ├── db.go               # Pure-Go SQLite atomic transactions, migrations, & WAL configuration
│   │   └── schema.sql          # Normalized multi-table schemas (accounts, packages, locker_status)
│   ├── notifier/
│   │   ├── discord.go          # Non-blocking Discord webhook client, rich embed builder, & rate-limit backoff
│   │   └── discord_test.go     # Table-driven webhook & 429 retry unit tests
│   ├── parser/
│   │   ├── parser.go           # MIME/HTML-sanitized regex logistics engine & closed-system bypass filters
│   │   └── parser_test.go      # Table-driven carrier, locker PIN, and false-positive regression tests
│   ├── scraper/
│   │   └── scraper.go          # Secure TLS IMAP client & continuous IDLE streaming socket loops
│   └── server/
│       └── server.go           # HTTP routing engine, item label handlers, REST API, & background tickers
├── web/
│   ├── static/
│   │   └── style.css           # High-contrast palette variables & grid layout rules
│   └── templates/
│       └── dashboard.html      # Responsive template with master locker console, item notes, & package streams
├── .dockerignore               # Shields local test DBs and environment secrets from image layers
├── .env.example                # Sanitized environment template
├── docker-compose.yml          # Production Compose wrapper with volumes, dynamic port mapping, and healthchecks
├── Dockerfile                  # Multi-stage Go 1.27 CGO-free Alpine image build blueprint
└── go.mod
```

## 🗺️ Engineering Roadmap

### Phase 1: Local Foundation & Data Isolation
- [x] Establish secure `.env` runtime injection.
- [x] Implement multi-tenant schema DDL via external `schema.sql`.
- [x] Construct the dynamic `db.go` API layer supporting multi-user account allocation.
- [x] Secure the database layer using SHA-256 blind indices to anonymize target user mailboxes.

### Phase 2: Telemetry Ingestion Engine
- [x] Establish regex boundary constraints to parse standard carriers (USPS, FedEx, UPS).
- [x] Extend regex engine footprints to support international DHL Express and unified OSM Worldwide tracking.
- [x] Build strict pattern arrays to isolate anonymous 6-digit Amazon Hub Locker pickup tokens.
- [x] Construct a secure TLS IMAP connection layer utilizing `go-imap/v2` streaming mechanics.
- [x] Connect the scraper's parsing matches directly to database write-routines (`InsertOrUpdatePackage`).
- [x] Establish isolated native test coverage using built-in `go test` mechanics.

### Phase 3: Lightweight Delivery Interface & Routing
- [x] Craft a high-contrast, vanilla CSS Grid dashboard layout with full semantic dark mode integration.
- [x] Refactor database querying into distinct parallel tracks to isolate global locker state metrics from individual item collections.
- [x] Implement explicit port checking and fail-fast environment guardrails on application boot.
- [x] Integrate a functional manual management sidebar module for off-stream package registry overrides.

### Phase 4: State Machine Refinement & Human-in-the-Loop Controls
- [x] Implement an explicit state-toggle mechanism (HTTP POST route) to manually clear or deactivate active locker codes.
- [x] Engineer an atomic SQL transaction block to cascade-archive unverified building locker packages when the master PIN is cleared.
- [x] Build multi-option client-side sync controls directly onto package cards (`✓ Arrived`, `📍 Locker`, and `+1 Day Delay`).
- [x] Integrate a conditional carrier-conversion toggle shortcut to instantly upgrade shipping partner handoffs over to native USPS tracking.
- [x] Integrate defensive edge-case interceptors for encrypted, closed-ecosystem notifications (**Etsy**, **Shop App**, and **Amazon Logistics**).

### Phase 5: Automation Loops & Performance Tuning
- [x] Map same-day driver-shortfall detection logic (`CheckDriverShortfallsLocal` to audit missing locker codes against active trajectories).
- [x] Build automated background cron loops for a 12-hour database vacuuming and archiving purge cycle.
- [x] Implement a signal-trapping graceful shutdown sequence to ensure clean disk states on close.
- [x] Upgrade the polling engine to use IMAP IDLE connection sockets for near-zero-latency ingestion.

### Phase 6: Home Lab Containerization
- [x] Architect a multi-stage `Dockerfile` pinning Go 1.27 on Alpine Linux with `CGO_ENABLED=0`.
- [x] Leverage aggressive caching layers to bypass module downloads on rebuild.
- [x] Strip debug vectors and tracking tables using link-editor optimization flags (`-ldflags "-s -w"`).
- [x] Draft a production `docker-compose.yml` blueprint allowing single-file deployment via `.env`.
- [x] Implement native `-healthcheck` binary probes for zero-dependency container health checks.

### Phase 7: Outbound Event Alerting & Discord Integration
- [x] Extend `.env` initialization to ingest optional `DISCORD_WEBHOOK_URL` and `DISCORD_USER_ID` ping targets while degrading gracefully when unconfigured.
- [x] Add an `alert_sent` state column in `schema.sql` and atomic change-detection in `db.go` to guarantee idempotent notifications without duplicate pings.
- [x] Architect `internal/notifier/discord.go` with structured embed payloads (carrier badge, native tracking deep-link, locker PIN highlight, and arrival status).
- [x] Wire non-blocking webhook dispatch into inbound IMAP delivery confirmations and new locker pickup PIN events in `scraper.go`.
- [x] Implement HTTP 429 `Retry-After` rate-limit backoff handling and `[WEBHOOK]` structured telemetry logging.

### Phase 8: Pure-Go SQLite, Parser Hardening & Waypoint Kiosk API
- [x] Migrate database layer from CGO `mattn/go-sqlite3` to pure-Go `modernc.org/sqlite` with automated schema migrations.
- [x] Harden `parser.go` against HTML/MIME artifacts, retail order IDs, and false-positive FedEx/DHL digit collisions with table-driven regression tests.
- [x] Add optional `item_label` notes to package cards and the manual add sidebar (`POST /package/label`).
- [x] Expose unauthenticated `GET /health` and `X-API-Key`-protected `GET /api/v1/packages/household` endpoints for Waypoint integration.

### Phase 9: Rich Notifications, Kiosk Actions & SQLite Compaction
- [ ] **Item-Label Enriched Discord Embeds:** Surface custom `item_label` notes inside Discord delivery notifications when a labeled shipment transitions to `Delivered`.
- [x] **Two-Way Waypoint Kiosk Actions:** Add `X-API-Key`-protected `POST /api/v1/packages/{id}/archive` and `POST /api/v1/locker/clear` endpoints so packages and locker PINs can be cleared directly from the Fire HD 10 kiosk.
- [ ] **Post-Purge SQLite Compaction (`VACUUM`):** Run `VACUUM;` and `PRAGMA optimize;` inside the 12-hour archiving sweep whenever stale rows are deleted so SQLite reclaims freed pages on disk automatically.
