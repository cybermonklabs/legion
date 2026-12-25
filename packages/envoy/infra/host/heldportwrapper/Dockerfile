ARG BASE

FROM ${BASE} AS base

FROM docker.io/library/golang:1.27.3-alpine@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS wrapper

WORKDIR /src/packages/envoy/infra

ENV GOPROXY=https://proxy.golang.org|direct

RUN apk add --no-cache git

COPY packages/envoy /src/packages/envoy
RUN CGO_ENABLED=0 go build -o /out/envoy-listener-heldport ./host/heldportwrapper

FROM ${BASE}

COPY --from=base /usr/local/bin/envoy-listener /usr/local/libexec/envoy-listener
COPY --from=wrapper --chmod=0755 /out/envoy-listener-heldport /usr/local/bin/envoy-listener
