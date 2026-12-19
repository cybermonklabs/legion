# Webhook intake's private processor, envoy-intake-processor (packages/envoy/cmd/intake-processor),
# an image of its own. Build context is the repo root, as for docker/Dockerfile.
#
# A Dockerfile of its own rather than a stage of docker/Dockerfile: the image holds the processor's
# binary and no other Envoy binary, so it needs none of the Envoy image's web stage or other
# commands, and .github/scripts/check-image-trigger-paths.sh reads every COPY of a Dockerfile
# whatever stage a build stops at. Each COPY below names the Go files of one package the processor
# builds from (`go list -deps ./cmd/intake-processor`, this module's packages alone), as
# docker/intake-receiver.Dockerfile does, so its image targets
# (//packages/envoy:intake_processor_image_{arm64,amd64}) read exactly the non-test Go sources
# their data hold (:intake_processor_go_srcs; .dockerignore leaves tests out).

# Go version must match go.mod.
# ghcr.io/cybermonklabs/legion/ci, the copy of golang:1.27.3-alpine (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build

WORKDIR /src

# As docker/Dockerfile's build stage: a `|` falls through to the next source after any error, and
# go.sum holds each module's hash either way.
ENV GOPROXY=https://proxy.golang.org|direct

# The direct fallback uses Git, which the Alpine Go image does not include.
RUN apk add --no-cache git

# go-licenses (built from tools/pinned/go-licenses, whose go.mod and go.sum
# go-third-party-notices.sh finds at /usr/local/tools/pinned/go-licenses) in a layer of its own,
# before any source.
COPY scripts/go-third-party-notices.sh scripts/assemble-third-party-notices.sh /usr/local/bin/
COPY tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum /usr/local/tools/pinned/go-licenses/
RUN go-third-party-notices.sh --install

# The packages the processor compiles, and nothing else of the module.
COPY packages/envoy/go.mod packages/envoy/go.sum ./
COPY packages/envoy/cmd/intake-processor/*.go ./cmd/intake-processor/
COPY packages/envoy/cievidence/*.go ./cievidence/
COPY packages/envoy/cipheraddr/*.go ./cipheraddr/
COPY packages/envoy/cipherclient/*.go ./cipherclient/
COPY packages/envoy/consumernames/*.go ./consumernames/
COPY packages/envoy/githubrate/*.go ./githubrate/
COPY packages/envoy/httpoutage/*.go ./httpoutage/
COPY packages/envoy/internal/buildversion/*.go ./internal/buildversion/
COPY packages/envoy/internal/bus/*.go ./internal/bus/
COPY packages/envoy/internal/cipher/githubname/*.go ./internal/cipher/githubname/
COPY packages/envoy/internal/cipher/oauthwire/*.go ./internal/cipher/oauthwire/
COPY packages/envoy/internal/cipher/proof/*.go ./internal/cipher/proof/
COPY packages/envoy/internal/cipher/record/*.go ./internal/cipher/record/
COPY packages/envoy/internal/cipherclient/*.go ./internal/cipherclient/
COPY packages/envoy/internal/cipherclient/brokercall/*.go ./internal/cipherclient/brokercall/
COPY packages/envoy/internal/cistore/*.go ./internal/cistore/
COPY packages/envoy/internal/clock/*.go ./internal/clock/
COPY packages/envoy/internal/contracts/*.go ./internal/contracts/
COPY packages/envoy/internal/ctxlock/*.go ./internal/ctxlock/
COPY packages/envoy/internal/dpopproof/*.go ./internal/dpopproof/
COPY packages/envoy/internal/fold/*.go ./internal/fold/
COPY packages/envoy/internal/ghrename/*.go ./internal/ghrename/
COPY packages/envoy/internal/googleidentity/*.go ./internal/googleidentity/
COPY packages/envoy/internal/id/*.go ./internal/id/
COPY packages/envoy/internal/intake/admin/*.go ./internal/intake/admin/
COPY packages/envoy/internal/intake/admission/*.go ./internal/intake/admission/
COPY packages/envoy/internal/intake/bodies/*.go ./internal/intake/bodies/
COPY packages/envoy/internal/intake/cilane/*.go ./internal/intake/cilane/
COPY packages/envoy/internal/intake/delivery/*.go ./internal/intake/delivery/
COPY packages/envoy/internal/intake/github/*.go ./internal/intake/github/
COPY packages/envoy/internal/intake/handover/*.go ./internal/intake/handover/
COPY packages/envoy/internal/intake/held/*.go ./internal/intake/held/
COPY packages/envoy/internal/intake/hooks/*.go ./internal/intake/hooks/
COPY packages/envoy/internal/intake/lease/*.go ./internal/intake/lease/
COPY packages/envoy/internal/intake/pending/*.go ./internal/intake/pending/
COPY packages/envoy/internal/intake/processor/*.go ./internal/intake/processor/
COPY packages/envoy/internal/intake/reads/*.go ./internal/intake/reads/
COPY packages/envoy/internal/intake/reconcile/*.go ./internal/intake/reconcile/
COPY packages/envoy/internal/intake/selective/*.go ./internal/intake/selective/
COPY packages/envoy/internal/intake/stores/*.go ./internal/intake/stores/
COPY packages/envoy/internal/intake/sweep/*.go ./internal/intake/sweep/
COPY packages/envoy/internal/kvwatch/*.go ./internal/kvwatch/
COPY packages/envoy/internal/logging/*.go ./internal/logging/
COPY packages/envoy/internal/metrics/*.go ./internal/metrics/
COPY packages/envoy/internal/nettimeout/*.go ./internal/nettimeout/
COPY packages/envoy/internal/oauthrefusal/*.go ./internal/oauthrefusal/
COPY packages/envoy/internal/oidc/*.go ./internal/oidc/
COPY packages/envoy/internal/redact/*.go ./internal/redact/
COPY packages/envoy/internal/redirects/*.go ./internal/redirects/
COPY packages/envoy/internal/serverwait/*.go ./internal/serverwait/
COPY packages/envoy/internal/serviceboot/*.go ./internal/serviceboot/
COPY packages/envoy/legiontasks/*.go ./legiontasks/
COPY packages/envoy/listenerwire/*.go ./listenerwire/
COPY packages/envoy/natsconn/*.go ./natsconn/
COPY packages/envoy/natscred/*.go ./natscred/
COPY packages/envoy/natsurl/*.go ./natsurl/
COPY packages/envoy/natsversion/*.go ./natsversion/
COPY packages/envoy/servicedurables/*.go ./servicedurables/
COPY packages/envoy/tlsalert/*.go ./tlsalert/
COPY packages/envoy/topology/*.go ./topology/

# /out/THIRD_PARTY_NOTICES: the licenses of what envoy-intake-processor compiles in, the Go standard
# library and runtime among them. Fails the build when a license cannot be determined.
RUN mkdir -p /out \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) go build -trimpath -o /out/envoy-intake-processor ./cmd/intake-processor \
    && CGO_ENABLED=0 go-third-party-notices.sh /tmp/go-notices ./cmd/intake-processor \
    && assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion webhook intake processor image, with the license of each piece. Legion's own code is under the Apache License 2.0. The Debian packages the image installs carry their terms in /usr/share/doc/<package>/copyright." \
      "Go modules compiled into /usr/local/bin/envoy-intake-processor" /tmp/go-notices

# The processor's runtime: it reaches GitHub, Dispatch, the secrets broker and NATS over TLS, so
# the image holds the CA certificates and no other package.
# ghcr.io/cybermonklabs/legion/ci, the copy of debian:trixie-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4

LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion

RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 intake-processor \
    && useradd --uid 10001 --gid 10001 --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin intake-processor

COPY --from=build /out/envoy-intake-processor /usr/local/bin/envoy-intake-processor
COPY --from=build /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES

# The legion commit the image is built from, as the Envoy image's label: the release passes its
# github.sha; a pull request's build passes none.
ARG LEGION_COMMIT=
LABEL org.opencontainers.image.revision=${LEGION_COMMIT}

USER 10001:10001

# ENVOY_INTAKE_METRICS_LISTEN's default; the admin port listens on the loopback address alone.
EXPOSE 9090

ENTRYPOINT ["/usr/local/bin/envoy-intake-processor"]
