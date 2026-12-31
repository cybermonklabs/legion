
FROM docker.io/library/golang:1.27.3-alpine@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build

ENV GOPROXY=https://proxy.golang.org|direct

RUN apk add --no-cache bash

WORKDIR /src/packages/envoy/infra
COPY bazel/go/nats_server_stamp.bzl /src/bazel/go/
COPY packages/envoy /src/packages/envoy
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath $(../scripts/nats-server-stamp.sh) -o /out/envoy-infra ./cmd/envoy-infra

FROM docker.io/library/debian:bookworm-slim@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3

LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion

COPY --from=build /out/envoy-infra /usr/local/bin/envoy-infra

USER 65534:65534

ENTRYPOINT ["envoy-infra"]
