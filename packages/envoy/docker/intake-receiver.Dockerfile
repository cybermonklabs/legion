# Build context: repository root. Copy only the receiver's transitive Go packages.
# .dockerignore excludes tests and testdata; no processor or web build is included.

# The Go modules the build reads, in the form a GOPROXY serves: go-licenses-modules, those
# go-licenses links (tools/pinned/go-licenses), and go-modules, those of the Envoy module the
# receiver compiles in. This file leaves both stages empty, so a build that names no context of
# either name reads every module from GOPROXY's sources, as the release's build does. The image
# targets (//packages/envoy:intake_receiver_image_amd64 and _arm64) name the declared trees
# (@go_module_proxy_go_licenses and @go_module_proxy, MODULE.bazel) and pass GOPROXY=off and
# GOSUMDB=off, so their build reads no module proxy and no checksum database, as the test Docker
# they build in reaches neither. Each go command here runs in readonly mode, and the go.sum of the
# module it builds holds every module it reads, so go checks each module against go.sum.
FROM scratch AS go-licenses-modules
FROM scratch AS go-modules

FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build
WORKDIR /src
# As merge-window.Dockerfile's build stage: a `|` falls through to the next source after any error,
# and go.sum holds each module's hash either way. Build arguments, which the image targets set to
# off; GOSUMDB has no default here, so the release's build keeps Go's.
ARG GOPROXY=https://proxy.golang.org|direct
ARG GOSUMDB
# The direct fallback uses Git, which the Alpine Go image does not include. A build whose GOPROXY
# names no direct source fetches nothing with Git, so it installs none.
RUN case "$GOPROXY" in *direct*) apk add --no-cache git ;; esac
# go-licenses (built from tools/pinned/go-licenses, whose go.mod and go.sum
# go-third-party-notices.sh finds at /usr/local/tools/pinned/go-licenses) in a layer of its own,
# before any source. A `,` after a module tree falls through to GOPROXY only for a file the tree
# lacks.
COPY scripts/go-third-party-notices.sh scripts/assemble-third-party-notices.sh /usr/local/bin/
COPY tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum /usr/local/tools/pinned/go-licenses/
RUN --mount=type=bind,from=go-licenses-modules,target=/go-licenses-modules \
    GOPROXY="file:///go-licenses-modules,$GOPROXY" go-third-party-notices.sh --install
COPY packages/envoy/go.mod packages/envoy/go.sum ./
COPY packages/envoy/cmd/intake-receiver/*.go ./cmd/intake-receiver/
COPY packages/envoy/cievidence/*.go ./cievidence/
COPY packages/envoy/consumernames/*.go ./consumernames/
COPY packages/envoy/internal/buildversion/*.go ./internal/buildversion/
COPY packages/envoy/internal/clock/*.go ./internal/clock/
COPY packages/envoy/internal/id/*.go ./internal/id/
COPY packages/envoy/httpoutage/*.go ./httpoutage/
COPY packages/envoy/listenerwire/*.go ./listenerwire/
COPY packages/envoy/internal/contracts/*.go ./internal/contracts/
COPY packages/envoy/internal/nettimeout/*.go ./internal/nettimeout/
COPY packages/envoy/tlsalert/*.go ./tlsalert/
COPY packages/envoy/internal/redact/*.go ./internal/redact/
COPY packages/envoy/natsconn/*.go ./natsconn/
COPY packages/envoy/cipheraddr/*.go ./cipheraddr/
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
RUN --mount=type=bind,from=go-modules,target=/go-modules \
    mkdir -p /out \
    && GOPROXY="file:///go-modules,$GOPROXY" CGO_ENABLED=0 go-third-party-notices.sh /tmp/go-notices ./cmd/intake-receiver \
    && assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion intake receiver image. Legion is Apache License 2.0. Debian package terms are in /usr/share/doc/<package>/copyright." \
      "Go modules compiled into /usr/local/bin/envoy-intake-receiver" /tmp/go-notices
# The receiver's NATS connection names the commit it is built from (internal/buildversion), as
# docker/Dockerfile's binaries do: legacy-subjects-gate.sh reads a connection that names no build
# as unknown. Empty is a local build; anything else must be a full commit sha.
ARG LEGION_COMMIT=
RUN --mount=type=bind,from=go-modules,target=/go-modules \
    if [ -n "$LEGION_COMMIT" ] && ! printf '%s' "$LEGION_COMMIT" | grep -Eqx '[0-9a-f]{40}'; then \
      echo "LEGION_COMMIT must be a full 40-character commit sha or empty, got '$LEGION_COMMIT'" >&2; exit 1; \
    fi \
    && GOPROXY="file:///go-modules,$GOPROXY" CGO_ENABLED=0 go build -trimpath -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_COMMIT}" \
      -o /out/envoy-intake-receiver ./cmd/intake-receiver

# The runtime base is bookworm-slim with ca-certificates installed
# (.github/debian-bookworm-certs/debian-bookworm-certs.Dockerfile, a `built:` row of
# .github/ci-images.yaml), so this stage installs no package and reads no Debian mirror: its
# packages move only with that row's digest.
# ghcr.io/cybermonklabs/legion/ci, the debian-bookworm-certs image (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:1d1bf80f5b623df5f1fd400f20ef0bf9b1463a40442ea681ea3802e0e69f2685
LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion
RUN groupadd --gid 10001 intake-receiver \
    && useradd --uid 10001 --gid 10001 --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin intake-receiver
COPY --from=build /out/envoy-intake-receiver /usr/local/bin/envoy-intake-receiver
COPY --from=build /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES
ARG LEGION_COMMIT=
LABEL org.opencontainers.image.revision=${LEGION_COMMIT}
USER 10001:10001
EXPOSE 8080 9090
ENTRYPOINT ["/usr/local/bin/envoy-intake-receiver"]
