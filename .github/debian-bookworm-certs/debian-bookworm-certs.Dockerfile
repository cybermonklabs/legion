# The intake receiver's runtime package, published before packages/envoy/docker/intake-receiver.Dockerfile
# pins the resulting digest, so that build installs nothing: it reads no Debian mirror, and
# //packages/envoy:intake_receiver_image_amd64 and _arm64 build it in a Docker that cannot reach
# one. The receiver's user and its binary stay in that Dockerfile. This is the same Debian 12 base
# as that Dockerfile's runtime stage had (.github/ci-images.yaml's debian:bookworm-slim row).
FROM ghcr.io/cybermonklabs/legion/ci@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3

# hadolint ignore=DL3008
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*
