# The merge window worker's runtime packages, published before packages/envoy/docker/merge-window.Dockerfile
# pins the resulting digest, so that build installs nothing: it reads no Debian mirror, and
# //packages/envoy:merge_window_image builds it in a Docker that cannot reach one. The worker's
# user, its git probe and its binary stay in that Dockerfile. This is the same Debian 13 base as
# that Dockerfile's runtime stage had (.github/ci-images.yaml's debian:trixie-slim row).
FROM ghcr.io/cybermonklabs/legion/ci@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4

# hadolint ignore=DL3008
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates git \
    && rm -rf /var/lib/apt/lists/*
