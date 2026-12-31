FROM docker.io/library/golang:1.27.3-alpine@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build
WORKDIR /src/packages/envoy
ENV GOPROXY=https://proxy.golang.org|direct
ARG BUILDARCH
ARG TARGETARCH
RUN case "$BUILDARCH:$TARGETARCH" in \
      amd64:amd64|arm64:arm64) apk add --no-cache bash git ;; \
      *) echo "loadtest requires a native linux/amd64 or linux/arm64 builder (builder: $BUILDARCH, target: $TARGETARCH)" >&2; exit 1 ;; \
    esac
COPY packages/envoy/go.mod packages/envoy/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY bazel/go/nats_server_stamp.bzl /src/bazel/go/
COPY packages/envoy/ ./
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    mkdir -p /out \
    && CGO_ENABLED=0 go build -trimpath -o /out/loadgen ./loadtest \
    && CGO_ENABLED=0 go build -trimpath $(scripts/nats-server-stamp.sh) -o /out/fixturebuckets ./internal/testnats/cmd/fixturebuckets \
    && CGO_ENABLED=0 go build -trimpath -o /out/dev-oidc-issuer ./cmd/dev-oidc-issuer

FROM docker.io/library/debian:bookworm-slim@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3 AS loadtest
LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion
ARG TARGETARCH
RUN set -eu; \
    kubectl_version=1.35.9; jq_version=1.7.1; \
    case "$TARGETARCH" in \
      amd64) kubectl_sha=3cfeaf80be482b435b0aa214aff6e0b2c312ee23c0ff20810c75517b6004c6eb; jq_sha=5942c9b0934e510ee61eb3e30273f1b3fe2590df93933a93d7c58b81d19c8ff5 ;; \
      arm64) kubectl_sha=39c98bca82875d9a9ddfb6f3c5ab17c3f78ea0801230683e538a67d5c053308d; jq_sha=4dd2d8a0661df0b22f1bb9a1f9830f06b6f3b8f7d91211a1ef5d7c4f06a8b4a5 ;; \
      *) echo "loadtest: unsupported architecture '$TARGETARCH'" >&2; exit 1 ;; \
    esac; \
    apt-get update; \
    apt-get install -y --no-install-recommends bash ca-certificates curl postgresql-client; \
    rm -rf /var/lib/apt/lists/*; \
    t="$(mktemp -d)"; \
    curl -fsSLo "$t/kubectl" "https://dl.k8s.io/release/v${kubectl_version}/bin/linux/${TARGETARCH}/kubectl"; \
    curl -fsSLo "$t/jq" "https://github.com/jqlang/jq/releases/download/jq-${jq_version}/jq-linux-${TARGETARCH}"; \
    printf '%s  %s\n' "$kubectl_sha" "$t/kubectl" "$jq_sha" "$t/jq" > "$t/SHA256SUMS"; \
    sha256sum --check --strict "$t/SHA256SUMS"; \
    install -m 0755 "$t/kubectl" "$t/jq" /usr/local/bin/; \
    rm -rf "$t"; \
    groupadd --gid 10001 loadtest; \
    useradd --uid 10001 --gid 10001 --create-home loadtest

COPY --from=build /out/loadgen /out/fixturebuckets /out/dev-oidc-issuer /usr/local/bin/
COPY packages/envoy/loadtest/cluster/*.sh /usr/local/bin/
COPY packages/envoy/loadtest/cluster/*.sql /usr/local/bin/
COPY packages/envoy/loadtest/cluster/manifests /usr/local/bin/manifests
COPY packages/envoy/loadtest/common.sh /usr/local/common.sh
COPY packages/envoy/loadtest/onesource/*.sh /usr/local/share/onesource/

ARG LEGION_COMMIT=
LABEL org.opencontainers.image.revision=${LEGION_COMMIT}
ENV LOADTEST_CLUSTER_COMMIT=${LEGION_COMMIT}
USER 10001:10001
