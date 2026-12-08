# =========================================================================
# STAGE 1: THE BUILD FACTORY
# =========================================================================
FROM golang:1.27-alpine AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -ldflags "-s -w" -o parcel-herder ./cmd/main.go

# =========================================================================
# STAGE 2: THE PRODUCTION WORKER RUNTIME
# =========================================================================
FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata

WORKDIR /app

COPY --from=builder /app/parcel-herder .
COPY --from=builder /app/web ./web

RUN mkdir -p /app/data

CMD ["./parcel-herder"]