FROM docker.io/library/golang:1.27.3-alpine@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build
WORKDIR /src
ENV GOPROXY=https://proxy.golang.org|direct
RUN apk add --no-cache git
COPY scripts/go-third-party-notices.sh scripts/assemble-third-party-notices.sh /usr/local/bin/
COPY tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum /usr/local/tools/pinned/go-licenses/
RUN go-third-party-notices.sh --install
COPY packages/envoy ./
RUN mkdir -p /out \
    && CGO_ENABLED=0 go-third-party-notices.sh /tmp/go-notices ./cmd/intake-backlog \
    && assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion intake backlog image. Legion is Apache License 2.0. Debian package terms are in /usr/share/doc/<package>/copyright." \
      "Go modules compiled into /usr/local/bin/envoy-intake-backlog" /tmp/go-notices
ARG LEGION_COMMIT=
RUN if [ -n "$LEGION_COMMIT" ] && ! printf '%s' "$LEGION_COMMIT" | grep -Eqx '[0-9a-f]{40}'; then \
      echo "LEGION_COMMIT must be a full 40-character commit sha or empty, got '$LEGION_COMMIT'" >&2; exit 1; \
    fi \
    && CGO_ENABLED=0 go build -trimpath -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_COMMIT}" \
      -o /out/envoy-intake-backlog ./cmd/intake-backlog

FROM docker.io/library/debian:bookworm-slim@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3
LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 intake-backlog \
    && useradd --uid 10001 --gid 10001 --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin intake-backlog
COPY --from=build /out/envoy-intake-backlog /usr/local/bin/envoy-intake-backlog
COPY --from=build /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES
ARG LEGION_COMMIT=
LABEL org.opencontainers.image.revision=${LEGION_COMMIT}
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/envoy-intake-backlog"]
