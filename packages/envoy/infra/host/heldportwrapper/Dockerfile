# The image the envoy-infra live tests run (host/live_test.go, pulumitest.HeldPortImage): the smoke
# image BASE names, with this directory's wrapper as its envoy-listener and the real listener moved
# to /usr/local/libexec/envoy-listener, where the wrapper executes it on the socket the test holds.
# The user, entrypoint, healthcheck and curl stay the smoke image's. Build context is the repository
# root, read through Dockerfile.dockerignore beside this file. The native archive action extracts
# the smoke archive as an OCI layout and passes its manifest digest with:
#
#   --build-context smoke_base=oci-layout:///path/to/layout@sha256:<manifest> --build-arg BASE=smoke_base
#
# Both FROM instructions and COPY --from=base therefore read the same pinned smoke output.
# A manual build can still supply BASE as an explicitly built local image.
ARG BASE

FROM ${BASE} AS base

# Go version must match packages/envoy/infra/go.mod. The smoke recipe uses the same pinned image.
# ghcr.io/cybermonklabs/legion/ci, the copy of golang:1.27.3-alpine (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS wrapper

WORKDIR /src/packages/envoy/infra

# A `|` between proxy entries makes a go command fall through to the next source after any error,
# where a `,` falls through only after a 404 or a 410 (Go's module reference, "GOPROXY protocol").
# go.sum holds each module's hash either way, so this is a second path, not a weaker check
# (sjawhar/legion#2512).
ENV GOPROXY=https://proxy.golang.org|direct

# The direct fallback uses Git, which the Alpine Go image does not include.
RUN apk add --no-cache git

# The module builds in module mode, from its go.mod and go.sum and the Envoy and image archive
# modules its replacements name: the root go.work, which binds them in CI, is outside this
# context, and `go work sync` keeps each module's go.mod at the versions that workspace resolves,
# so both builds take the same ones. All three modules are copied whole, so a new import of the
# wrapper builds with no edit to this file; Dockerfile.dockerignore leaves out what no build compiles.
COPY packages/envoy /src/packages/envoy
RUN CGO_ENABLED=0 go build -o /out/envoy-listener-heldport ./host/heldportwrapper

FROM ${BASE}

COPY --from=base /usr/local/bin/envoy-listener /usr/local/libexec/envoy-listener
COPY --from=wrapper --chmod=0755 /out/envoy-listener-heldport /usr/local/bin/envoy-listener
