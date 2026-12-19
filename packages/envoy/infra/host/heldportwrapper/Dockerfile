# The image the envoy-infra live tests run (host/live_test.go, pulumitest.HeldPortImage): the smoke
# image BASE names, with this directory's wrapper as its envoy-listener and the real listener moved
# to /usr/local/libexec/envoy-listener, where the wrapper executes it on the socket the test holds.
# The user, entrypoint, healthcheck and curl stay the smoke image's. Build context is the repository
# root, read through Dockerfile.dockerignore beside this file:
#
#   docker buildx build --load --build-arg BASE=legion-envoy-smoke:local \
#     -t legion-envoy-smoke-heldport:local -f packages/envoy/infra/host/heldportwrapper/Dockerfile .
ARG BASE

FROM ${BASE} AS base

# The modules the wrapper's build reads (packages/envoy/infra built alone, with the envoy module
# its replace names), in the form a GOPROXY serves. This file leaves the stage empty, so a build that
# names no context of this name reads them from GOPROXY's sources. The image target names the
# declared tree (@go_module_proxy_envoy_infra, MODULE.bazel) and GOPROXY=off, so its build reads no
# module proxy. go.sum keeps every build off the checksum database: the build runs in readonly mode
# with go.sum files that hold every module it reads, and the image target also passes GOSUMDB=off.
FROM scratch AS go-modules

# Go version must match packages/envoy/infra/go.mod. The smoke image builds on the same image, so
# the leg that builds this image, after //packages/envoy:smoke_image (.github/scripts/ci-leg.sh
# prepare), has pulled it already.
# ghcr.io/cybermonklabs/legion/ci, the copy of golang:1.27.3-alpine (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS wrapper

WORKDIR /src/packages/envoy/infra

# A `|` between proxy entries makes a go command fall through to the next source after any error,
# where a `,` falls through only after a 404 or a 410 (Go's module reference, "GOPROXY protocol").
# go.sum holds each module's hash either way, so this is a second path, not a weaker check
# (sjawhar/legion#2512). Build arguments, which the image target sets to off; GOSUMDB has no
# default here, so another build keeps Go's.
ARG GOPROXY=https://proxy.golang.org|direct
ARG GOSUMDB

# The direct fallback uses Git, which the Alpine Go image does not include. A build whose GOPROXY
# names no direct source fetches nothing with Git, so it installs none.
RUN case "$GOPROXY" in *direct*) apk add --no-cache git ;; esac

# The module builds in module mode, from its go.mod and go.sum and the Envoy module its replace
# names: the root go.work, which binds the two in CI, is outside this context, and `go work sync`
# keeps each module's go.mod at the versions that workspace resolves, so both builds take the same
# ones. Both modules are copied whole, so a new import of the wrapper builds with no edit to this
# file; Dockerfile.dockerignore beside this file leaves out what no build compiles. The build reads
# the go-modules tree first: a `,` falls through to GOPROXY only for a file the tree lacks.
COPY packages/envoy /src/packages/envoy
RUN --mount=type=bind,from=go-modules,target=/go-modules \
    GOPROXY="file:///go-modules,$GOPROXY" CGO_ENABLED=0 go build -o /out/envoy-listener-heldport ./host/heldportwrapper

FROM ${BASE}

COPY --from=base /usr/local/bin/envoy-listener /usr/local/libexec/envoy-listener
COPY --from=wrapper --chmod=0755 /out/envoy-listener-heldport /usr/local/bin/envoy-listener
