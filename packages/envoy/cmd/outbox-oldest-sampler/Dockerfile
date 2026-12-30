FROM docker.io/library/golang:1.27.3-alpine@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build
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
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY packages/envoy/ ./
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
