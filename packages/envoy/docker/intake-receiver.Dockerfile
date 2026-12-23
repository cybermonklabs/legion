# Build context: repository root. Copy only the receiver's transitive Go packages.
# .dockerignore excludes tests and testdata; no processor or web build is included.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build
WORKDIR /src
ENV GOPROXY=https://proxy.golang.org|direct
RUN apk add --no-cache git
# go-licenses (built from tools/pinned/go-licenses, whose go.mod and go.sum
# go-third-party-notices.sh finds at /usr/local/tools/pinned/go-licenses) in a layer of its own,
# before any source.
COPY scripts/go-third-party-notices.sh scripts/assemble-third-party-notices.sh /usr/local/bin/
COPY tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum /usr/local/tools/pinned/go-licenses/
RUN go-third-party-notices.sh --install
COPY packages/envoy/go.mod packages/envoy/go.sum ./
COPY packages/envoy/cmd/intake-receiver/*.go ./cmd/intake-receiver/
COPY packages/envoy/checknames/*.go ./checknames/
COPY packages/envoy/cievidence/*.go ./cievidence/
COPY packages/envoy/consumernames/*.go ./consumernames/
COPY packages/envoy/internal/buildversion/*.go ./internal/buildversion/
COPY packages/envoy/internal/clock/*.go ./internal/clock/
COPY packages/envoy/internal/id/*.go ./internal/id/
COPY packages/envoy/httpoutage/*.go ./httpoutage/
COPY packages/envoy/listenerwire/*.go ./listenerwire/
COPY packages/envoy/listenerwire/native/*.go ./listenerwire/native/
COPY packages/envoy/internal/contracts/*.go ./internal/contracts/
COPY packages/envoy/internal/nettimeout/*.go ./internal/nettimeout/
COPY packages/envoy/tlsalert/*.go ./tlsalert/
COPY packages/envoy/internal/redact/*.go ./internal/redact/
COPY packages/envoy/natsconn/*.go ./natsconn/
COPY packages/envoy/cipheraddr/*.go ./cipheraddr/
COPY packages/envoy/commitid/*.go ./commitid/
COPY packages/envoy/internal/cipher/oauthwire/*.go ./internal/cipher/oauthwire/
COPY packages/envoy/internal/ctxlock/*.go ./internal/ctxlock/
COPY packages/envoy/internal/dpopproof/*.go ./internal/dpopproof/
COPY packages/envoy/internal/googleidentity/*.go ./internal/googleidentity/
COPY packages/envoy/internal/oauthrefusal/*.go ./internal/oauthrefusal/
COPY packages/envoy/internal/fold/*.go ./internal/fold/
COPY packages/envoy/internal/cipher/githubname/*.go ./internal/cipher/githubname/
COPY packages/envoy/internal/cipher/proof/*.go ./internal/cipher/proof/
COPY packages/envoy/internal/cipher/record/*.go ./internal/cipher/record/
COPY packages/envoy/natsurl/*.go ./natsurl/
COPY packages/envoy/internal/oidc/*.go ./internal/oidc/
COPY packages/envoy/internal/redirects/*.go ./internal/redirects/
COPY packages/envoy/internal/serverwait/*.go ./internal/serverwait/
COPY packages/envoy/internal/cipher/jws/*.go ./internal/cipher/jws/
COPY packages/envoy/internal/cipherclient/*.go ./internal/cipherclient/
COPY packages/envoy/natscred/*.go ./natscred/
COPY packages/envoy/natsversion/*.go ./natsversion/
COPY packages/envoy/legiontasks/*.go ./legiontasks/
COPY packages/envoy/topology/*.go ./topology/
COPY packages/envoy/internal/bus/*.go ./internal/bus/
COPY packages/envoy/internal/metrics/*.go ./internal/metrics/
COPY packages/envoy/internal/bodybudget/*.go ./internal/bodybudget/
COPY packages/envoy/internal/intake/bodies/*.go ./internal/intake/bodies/
COPY packages/envoy/internal/intake/delivery/*.go ./internal/intake/delivery/
COPY packages/envoy/internal/intake/stores/*.go ./internal/intake/stores/
COPY packages/envoy/internal/serviceboot/*.go ./internal/serviceboot/
COPY packages/envoy/internal/verify/*.go ./internal/verify/
COPY packages/envoy/internal/intake/receiver/*.go ./internal/intake/receiver/
RUN mkdir -p /out \
    && CGO_ENABLED=0 go-third-party-notices.sh /tmp/go-notices ./cmd/intake-receiver \
    && assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion intake receiver image. Legion is Apache License 2.0. Debian package terms are in /usr/share/doc/<package>/copyright." \
      "Go modules compiled into /usr/local/bin/envoy-intake-receiver" /tmp/go-notices
# The receiver's NATS connection names the commit it is built from (internal/buildversion), as
# docker/Dockerfile's binaries do: legacy-subjects-gate.sh reads a connection that names no build
# as unknown. Empty is a local build; anything else must be a full commit sha.
ARG LEGION_COMMIT=
RUN if [ -n "$LEGION_COMMIT" ] && ! printf '%s' "$LEGION_COMMIT" | grep -Eqx '[0-9a-f]{40}'; then \
      echo "LEGION_COMMIT must be a full 40-character commit sha or empty, got '$LEGION_COMMIT'" >&2; exit 1; \
    fi \
    && CGO_ENABLED=0 go build -trimpath -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_COMMIT}" \
      -o /out/envoy-intake-receiver ./cmd/intake-receiver

FROM ghcr.io/cybermonklabs/legion/ci@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3
LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 intake-receiver \
    && useradd --uid 10001 --gid 10001 --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin intake-receiver
COPY --from=build /out/envoy-intake-receiver /usr/local/bin/envoy-intake-receiver
COPY --from=build /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES
ARG LEGION_COMMIT=
LABEL org.opencontainers.image.revision=${LEGION_COMMIT}
USER 10001:10001
EXPOSE 8080 9090
ENTRYPOINT ["/usr/local/bin/envoy-intake-receiver"]
