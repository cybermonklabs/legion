# The tar builder's Alpine packages, published before the worker pins the resulting digest.
# Source compilation and every tar assertion stay in packages/daemon/docker/worker.Dockerfile.
# This is the same Alpine 3.24.4 base as that Dockerfile's tar stage.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

# hadolint ignore=DL3018
RUN apk add --no-cache \
      acl acl-dev acl-doc acl-static attr autoconf automake binutils bison build-base \
      ca-certificates coreutils curl diffutils file findutils fortify-headers gettext-dev linux-headers \
      lzip patch xz zstd
