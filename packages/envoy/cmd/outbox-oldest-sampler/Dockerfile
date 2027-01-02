FROM docker.io/library/golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
ENV GOPROXY=https://proxy.golang.org|direct
ARG BUILDARCH
ARG TARGETARCH
ARG LEGION_COMMIT
RUN case "$BUILDARCH:$TARGETARCH" in \
      amd64:amd64|arm64:arm64) apk add --no-cache git ca-certificates ;; \
      *) echo "outbox-oldest-sampler requires a native linux/amd64 or linux/arm64 builder" >&2; exit 1 ;; \
    esac
COPY packages/envoy/go.mod packages/envoy/go.sum ./
COPY dispatch/internal/go.mod dispatch/internal/go.sum /dispatch/internal/
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY packages/envoy/ ./
COPY dispatch /dispatch/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    test "${#LEGION_COMMIT}" -eq 40 \
    && test -z "$(printf '%s' "$LEGION_COMMIT" | tr -d '0-9a-f')" \
    && CGO_ENABLED=0 go build -trimpath -ldflags "-X main.sourceCommit=$LEGION_COMMIT" \
      -o /out/outbox-oldest-sampler ./cmd/outbox-oldest-sampler

FROM scratch
ARG LEGION_COMMIT
LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion
LABEL org.opencontainers.image.revision=${LEGION_COMMIT}
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/outbox-oldest-sampler /usr/local/bin/outbox-oldest-sampler
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/outbox-oldest-sampler"]
