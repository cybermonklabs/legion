# The workflow builds the static fixture binary with the module's pinned Go first.
# The runtime base is the copy of debian:bookworm-slim in .github/ci-images.yaml.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3 AS runtime

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/*

COPY fixture /usr/local/bin/envoy-listener
RUN ln /usr/local/bin/envoy-listener /usr/local/bin/envoy-dispatch \
    && ln /usr/local/bin/envoy-listener /usr/local/bin/cloud-sql-proxy

USER 65532:65532
ENTRYPOINT ["/usr/local/bin/envoy-listener"]

FROM runtime AS healthy
ENV AWAIT_FIXTURE_READY=true

FROM runtime AS never-ready
ENV AWAIT_FIXTURE_READY=false

FROM runtime AS proxy
ENV AWAIT_FIXTURE_READY=true
ENTRYPOINT ["/usr/local/bin/cloud-sql-proxy"]
