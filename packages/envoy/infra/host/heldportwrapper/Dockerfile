# The image the envoy-infra live tests run (host/live_test.go, pulumitest.HeldPortImage): the smoke
# image BASE names, with this directory's wrapper as its envoy-listener and the real listener moved
# to /usr/local/libexec/envoy-listener, where the wrapper executes it on the socket the test holds.
# The user, entrypoint, healthcheck and curl stay the smoke image's. Build context is the repository
# root, read through Dockerfile.dockerignore beside this file. Its build is the OCI archive of
# //packages/envoy/infra/host/heldportwrapper:heldport_image_archive, which passes the archive of
# //packages/envoy:smoke_image_archive as the local build context BASE names:
#
#   bazel build //packages/envoy/infra/host/heldportwrapper:heldport_image_archive
#
# with the --repo_env values that pulumitest.HeldPortImage's message gives.
ARG BASE

FROM ${BASE} AS base

# Go version must match packages/envoy/infra/go.mod. The smoke image builds on the same image, so
# the envoy-smoke job has pulled it already.
# ghcr.io/cybermonklabs/legion/ci, the copy of golang:1.27.3-alpine (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS wrapper

WORKDIR /src/packages/envoy/infra

# Module bytes must come from the checksum-bound proxy, with retries at acquisition.
ENV GOPROXY=https://proxy.golang.org

# The module builds in module mode, from its go.mod and go.sum and the Envoy module its replace
# names: the root go.work, which binds the two in CI, is outside this context, and `go work sync`
# keeps each module's go.mod at the versions that workspace resolves, so both builds take the same
# ones. Both modules are copied whole, so a new import of the wrapper builds with no edit to this
# file; Dockerfile.dockerignore beside this file leaves out what no build compiles.
COPY packages/envoy /src/packages/envoy
RUN getent ahosts proxy.golang.org || exit 1; \
    for attempt in 1 2 3; do \
      if CGO_ENABLED=0 go list -deps ./host/heldportwrapper > /dev/null; then break; fi; \
      [ "$attempt" -lt 3 ] || exit 1; \
      sleep "$attempt"; \
    done
RUN --network=none --mount=type=bind,source=packages/envoy/docker/netprobe.sh,target=/tmp/netprobe.sh \
    sh /tmp/netprobe.sh proxy.golang.org 443 \
    && CGO_ENABLED=0 go build -o /out/envoy-listener-heldport ./host/heldportwrapper

FROM ${BASE}

COPY --from=base /usr/local/bin/envoy-listener /usr/local/libexec/envoy-listener
COPY --from=wrapper --chmod=0755 /out/envoy-listener-heldport /usr/local/bin/envoy-listener
