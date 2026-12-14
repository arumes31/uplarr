# syntax=docker/dockerfile:1@sha256:ecfaec9ed6d810b56388c508f4121597bfbba70d41a6dfeee4d8cad5f295fc32

FROM golang:1.27.5-alpine@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go test ./...

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /uplarr ./cmd/uplarr

FROM alpine:3.24.4@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

# The minimum versions fail the build instead of shipping a stale cached upgrade
# layer (CVE-2026-140044 busybox, CVE-2026-107494 and CVE-2026-124709 openssl).
RUN apk --no-cache upgrade \
    && apk --no-cache add ca-certificates tzdata \
        'busybox>=1.37.0-r32' 'busybox-binsh>=1.37.0-r32' 'ssl_client>=1.37.0-r32' \
        'libssl3>=3.5.10-r0' 'libcrypto3>=3.5.10-r0' \
    && mkdir -p /app /config /data \
    && chown -R 10001:10001 /app /config /data

WORKDIR /app

COPY --from=builder --chown=10001:10001 /uplarr /app/uplarr

# Inside the container the app must listen on all interfaces for the published
# port to work; the binary itself defaults to 127.0.0.1.
ENV BIND_ADDR=0.0.0.0

EXPOSE 8080

USER 10001:10001

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -q -T 3 -O /dev/null http://127.0.0.1:8080/api/health || exit 1

ENTRYPOINT ["/app/uplarr"]
