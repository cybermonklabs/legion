# Webhook intake's private processor, envoy-intake-processor (packages/envoy/cmd/intake-processor),
# an image of its own. Build context is the repo root, as for docker/Dockerfile.
#
# A Dockerfile of its own rather than a stage of docker/Dockerfile: the image holds the processor's
# binary and no other Envoy binary, so it needs none of the Envoy image's web stage or other
# commands, and .github/scripts/check-image-trigger-paths.sh reads every COPY of a Dockerfile
# whatever stage a build stops at. Each COPY below names a package directory the processor builds
# from (`go list -deps ./cmd/intake-processor`, this module's packages alone), so the jobs that
# build this file on a pull request (ci.yaml's intake-images, whose steps are in
# .github/workflows/ci-job-merge-window-image.yaml) and its image target
# (//packages/envoy:intake_processor_image) read exactly those files.

# Go version must match go.mod.
# ghcr.io/cybermonklabs/legion/ci, the copy of golang:1.27.3-alpine (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build

WORKDIR /src

# As docker/Dockerfile's build stage: a `|` falls through to the next source after any error, and
# go.sum holds each module's hash either way.
ENV GOPROXY=https://proxy.golang.org|direct

# The direct fallback uses Git, which the Alpine Go image does not include.
RUN apk add --no-cache git

# go-licenses (pinned in go-third-party-notices.sh) in a layer of its own, before any source.
COPY scripts/go-third-party-notices.sh scripts/assemble-third-party-notices.sh /usr/local/bin/
RUN go-third-party-notices.sh --install

# The packages the processor compiles, and nothing else of the module.
COPY packages/envoy/go.mod packages/envoy/go.sum ./
COPY packages/envoy/cmd/intake-processor ./cmd/intake-processor
COPY packages/envoy/cievidence/*.go ./cievidence/
COPY packages/envoy/cipheraddr ./cipheraddr
COPY packages/envoy/cipherclient ./cipherclient
COPY packages/envoy/consumernames ./consumernames
COPY packages/envoy/githubrate ./githubrate
COPY packages/envoy/httpoutage ./httpoutage
COPY packages/envoy/internal/buildversion ./internal/buildversion
COPY packages/envoy/internal/bus ./internal/bus
COPY packages/envoy/internal/cipher/githubname ./internal/cipher/githubname
COPY packages/envoy/internal/cipher/oauthwire ./internal/cipher/oauthwire
COPY packages/envoy/internal/cipher/proof ./internal/cipher/proof
COPY packages/envoy/internal/cipher/record ./internal/cipher/record
COPY packages/envoy/internal/cipherclient ./internal/cipherclient
COPY packages/envoy/internal/cipherclient/brokercall ./internal/cipherclient/brokercall
COPY packages/envoy/internal/cistore ./internal/cistore
COPY packages/envoy/internal/clock ./internal/clock
COPY packages/envoy/internal/contracts ./internal/contracts
COPY packages/envoy/internal/ctxlock ./internal/ctxlock
COPY packages/envoy/internal/dpopproof ./internal/dpopproof
COPY packages/envoy/internal/fold ./internal/fold
COPY packages/envoy/internal/ghrename ./internal/ghrename
COPY packages/envoy/internal/googleidentity ./internal/googleidentity
COPY packages/envoy/internal/id ./internal/id
COPY packages/envoy/internal/intake/admin ./internal/intake/admin
COPY packages/envoy/internal/intake/admission ./internal/intake/admission
COPY packages/envoy/internal/intake/bodies ./internal/intake/bodies
COPY packages/envoy/internal/intake/cilane ./internal/intake/cilane
COPY packages/envoy/internal/intake/delivery ./internal/intake/delivery
COPY packages/envoy/internal/intake/github ./internal/intake/github
COPY packages/envoy/internal/intake/handover ./internal/intake/handover
COPY packages/envoy/internal/intake/held ./internal/intake/held
COPY packages/envoy/internal/intake/hooks ./internal/intake/hooks
COPY packages/envoy/internal/intake/lease ./internal/intake/lease
COPY packages/envoy/internal/intake/pending ./internal/intake/pending
COPY packages/envoy/internal/intake/processor ./internal/intake/processor
COPY packages/envoy/internal/intake/reads ./internal/intake/reads
COPY packages/envoy/internal/intake/reconcile ./internal/intake/reconcile
COPY packages/envoy/internal/intake/selective ./internal/intake/selective
COPY packages/envoy/internal/intake/stores ./internal/intake/stores
COPY packages/envoy/internal/intake/sweep ./internal/intake/sweep
COPY packages/envoy/internal/kvwatch ./internal/kvwatch
COPY packages/envoy/internal/logging ./internal/logging
COPY packages/envoy/internal/metrics ./internal/metrics
COPY packages/envoy/internal/nettimeout ./internal/nettimeout
COPY packages/envoy/internal/oauthrefusal ./internal/oauthrefusal
COPY packages/envoy/internal/oidc ./internal/oidc
COPY packages/envoy/internal/redact ./internal/redact
COPY packages/envoy/internal/redirects ./internal/redirects
COPY packages/envoy/internal/serverwait ./internal/serverwait
COPY packages/envoy/internal/serviceboot ./internal/serviceboot
COPY packages/envoy/internal/tlsalert ./internal/tlsalert
COPY packages/envoy/legiontasks ./legiontasks
COPY packages/envoy/listenerwire ./listenerwire
COPY packages/envoy/natsconn ./natsconn
COPY packages/envoy/natscred ./natscred
COPY packages/envoy/natsurl ./natsurl
COPY packages/envoy/natsversion ./natsversion
COPY packages/envoy/servicedurables/*.go ./servicedurables/
COPY packages/envoy/topology ./topology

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
