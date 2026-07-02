# =========================================================================
# STAGE 1: THE BUILD FACTORY (Heavy Toolchain)
# =========================================================================
FROM golang:1.24-alpine AS builder

# Install build dependencies required for compiling native C code extensions (SQLite3)
RUN apk add --no-cache gcc musl-dev sqlite-dev

WORKDIR /app

# Leverage layer caching by evaluating dependency changes first
COPY go.mod go.sum ./
RUN go mod download

# Copy the rest of your system source trees
COPY . .

# Build the execution engine binary with deep optimization flags:
# - CGO_ENABLED=1: Mandatory because the SQLite driver wraps native C source lines
# - ldflags "-s -w": Strips symbol tables and tracking maps to shrink binary footprints
RUN CGO_ENABLED=1 GOOS=linux go build -ldflags "-s -w" -o parcel-herder ./cmd/main.go

# =========================================================================
# STAGE 2: THE PRODUCTION WORKER RUNTIME (Ultra Slim & Secure)
# =========================================================================
FROM alpine:3.19

# Mount critical system layers:
# - ca-certificates: Absolute must so Go can verify secure TLS channels with Yahoo IMAP
# - tzdata: Matches your container's clock tickers to local timezones
RUN apk add --no-cache ca-certificates tzdata

WORKDIR /root/

# Pull only the compiled execution binary down from the isolated builder stage
COPY --from=builder /app/parcel-herder .

# Copy your web assets (HTML templates, CSS, etc.) into the container
COPY --from=builder /app/web ./web

# Create an isolated target directory path to map your persistent storage volume blocks
RUN mkdir -p /root/data

# Execute the background daemon
CMD ["./parcel-herder"]