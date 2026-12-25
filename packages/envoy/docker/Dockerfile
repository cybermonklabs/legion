FROM docker.io/oven/bun:1.4.4@sha256:1d22548f177f4ff38e0c15baa3c2c46c6c2060ba2d1bc573bb4720b407548f1d AS web

WORKDIR /repo

COPY .bun-version .bun-version
RUN set -eu; \
    pinned="$(tr -d '[:space:]' < .bun-version)"; \
    running="$(bun --version)"; \
    if [ "$running" != "$pinned" ]; then \
      echo "The web stage runs Bun $running, but .bun-version requires $pinned. Update the oven/bun reference to the required version and digest." >&2; \
      exit 1; \
    fi

COPY package.json bun.lock ./
COPY patches patches
COPY packages/contracts/package.json packages/contracts/package.json
COPY packages/cipher-client/package.json packages/cipher-client/package.json
COPY packages/envoy-client/package.json packages/envoy-client/package.json
COPY packages/pi-envoy/package.json packages/pi-envoy/package.json
COPY packages/pi-legion/package.json packages/pi-legion/package.json
COPY packages/pi-shared/package.json packages/pi-shared/package.json
COPY packages/claude-envoy/package.json packages/claude-envoy/package.json
COPY packages/design/package.json packages/design/package.json
COPY packages/dispatch/package.json packages/dispatch/package.json
COPY packages/dispatch/e2e/package.json packages/dispatch/e2e/package.json
COPY packages/proof-editor/package.json packages/proof-editor/package.json
COPY packages/proof-editor/proof-sdk-*.tgz packages/proof-editor/
COPY packages/test-fixtures/package.json packages/test-fixtures/package.json
COPY packages/envoy/internal/dispatch/pmdoc/gen/package.json packages/envoy/internal/dispatch/pmdoc/gen/package.json
COPY docs/site/package.json docs/site/package.json
COPY scripts/package.json scripts/package.json
RUN bun install --frozen-lockfile --ignore-scripts \
    --filter './' \
    --filter './packages/dispatch' \
    --filter './packages/contracts' \
    --filter './packages/proof-editor' \
    --filter './scripts'

COPY packages/contracts packages/contracts
COPY packages/dispatch packages/dispatch
COPY packages/proof-editor packages/proof-editor
COPY packages/design/src/theme.css packages/design/src/theme.css
COPY packages/design/src/ui packages/design/src/ui
COPY packages/envoy/internal/dispatch/pmdoc/schema/blocks.json packages/envoy/internal/dispatch/pmdoc/schema/blocks.json
COPY scripts/third-party-notices.ts scripts/third-party-notices.ts
WORKDIR /repo/packages/contracts
RUN bun run gen:go
WORKDIR /repo/packages/dispatch
ARG DISPATCH_TEST_HOOKS=
RUN DISPATCH_TEST_HOOKS="$DISPATCH_TEST_HOOKS" bun run build:web

# gosrc: the Go module source with the freshly generated contracts, shared by the build stage (the
# listener binaries and the image notices) and loadgen-build (the loadtest image's loadgen), so
# neither stage compiles what only the other ships.
FROM docker.io/library/golang:1.27.3-alpine@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS gosrc

WORKDIR /src

ENV GOPROXY=https://proxy.golang.org|direct

RUN apk add --no-cache git

COPY scripts/go-third-party-notices.sh scripts/assemble-third-party-notices.sh /usr/local/bin/
COPY tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum /usr/local/tools/pinned/go-licenses/
RUN go-third-party-notices.sh --install
COPY packages/envoy/go.mod packages/envoy/go.sum ./
RUN go mod download
COPY packages/envoy ./
RUN cd infra && go work init . ..
COPY --from=web /repo/packages/envoy/internal/contracts/generated.go ./internal/contracts/generated.go
COPY --from=web /repo/packages/envoy/listenerwire/envelope_generated.go ./listenerwire/envelope_generated.go

# loadgen-build: the loadtest image's static load generator and the fixturebuckets command cluster.sh
# up provisions the copy's NATS with, alone, on gosrc, so the envoy image's build stage never
# compiles them and this stage never compiles the listener binaries. loadgen imports
# internal/contracts and listenerwire, generated in gosrc.
FROM gosrc AS loadgen-build
RUN mkdir -p /out \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) go build -o /out/loadgen ./loadtest \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) go build -o /out/fixturebuckets ./internal/testnats/cmd/fixturebuckets

FROM gosrc AS build

COPY --from=web /repo/packages/dispatch/web/dist/THIRD_PARTY_NOTICES.txt /tmp/dispatch-web-notices
RUN mkdir -p /out \
    && CGO_ENABLED=0 go-third-party-notices.sh /tmp/go-notices \
      ./cmd/listener ./cmd/envoy-probe ./cmd/dispatch ./cmd/cipherd ./cmd/cipher ./cmd/event-jobs \
    && (cd infra && CGO_ENABLED=0 go-third-party-notices.sh /tmp/infra-notices ./cmd/envoy-infra) \
    && assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion Envoy image, with the license of each piece. Legion's own code is under the Apache License 2.0. The Debian packages the image installs carry their terms in /usr/share/doc/<package>/copyright." \
      "Go modules compiled into /usr/local/bin/envoy-listener, envoy-probe, envoy-dispatch, envoy-broker, agent-secrets and event-jobs" /tmp/go-notices \
      "Go modules compiled into /usr/local/bin/envoy-infra" /tmp/infra-notices \
      "npm packages inlined into, and the typeface shipped with, the Dispatch web app, /srv/dispatch-web (served as /THIRD_PARTY_NOTICES.txt)" /tmp/dispatch-web-notices \
      "The plain-words rules embedded in envoy-dispatch: ce-noslop (EveryInc/compound-engineering-plugin, skills/ce-noslop at ee46dde75a40)" ./internal/dispatch/writingcheck/plainwords/skill/LICENSE

ARG LEGION_COMMIT=
RUN if [ -n "$LEGION_COMMIT" ] && ! printf '%s' "$LEGION_COMMIT" | grep -Eqx '[0-9a-f]{40}'; then \
      echo "LEGION_COMMIT must be a full 40-character commit sha or empty, got '$LEGION_COMMIT'" >&2; exit 1; \
    fi \
    && build="-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_COMMIT}" \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/envoy-listener ./cmd/listener \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/envoy-probe ./cmd/envoy-probe \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "-X main.buildCommit=${LEGION_COMMIT} $build" -o /out/envoy-dispatch ./cmd/dispatch \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "-X main.buildCommit=${LEGION_COMMIT} $build" -o /out/envoy-broker ./cmd/cipherd \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/agent-secrets ./cmd/cipher \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/event-jobs ./cmd/event-jobs \
    && cd infra && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/envoy-infra ./cmd/envoy-infra

FROM build AS dispatchd-test
ARG LEGION_COMMIT=
RUN build="-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_COMMIT}" \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -tags testhooks -ldflags "-X main.buildCommit=${LEGION_COMMIT} $build" -o /out/dispatchd-test ./cmd/dispatch \
    && mkdir -p /home/envoy/.local/share/dispatch
COPY --from=web /repo/packages/dispatch/web/dist /srv/dispatch-web
ENV DISPATCH_WEB_DIST=/srv/dispatch-web
ENTRYPOINT ["/out/dispatchd-test"]

# The loadtest image, a stage of its own on the same runtime base as the listener image below: the
# Dispatch load test's own image, which the run's Job in dispatch-scratch
# runs. packages/envoy/loadtest/cluster/cluster.sh's run-job prints that Job, which runs
# /usr/local/bin/cluster.sh in in-cluster mode from this image. It carries cluster.sh and its
# manifests, kubectl, jq, psql (postgresql-client, which the recall check's psql reference runs in
# recall's own Job), and the static loadgen and fixturebuckets loadgen-build built, and nothing of
# the listener.
# On each push to main, release.yaml calls loadtest-image.yaml, which builds and smoke-tests it one
# leg per platform (loadtest_docker) and publishes it as loadtest:<sha>; image-candidate-build.yaml
# builds a branch's, which image-candidate.yaml publishes as loadtest:test-<sha>.
FROM docker.io/library/debian:bookworm-slim@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3 AS loadtest

LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion

# kubectl and jq by a pinned version and a sha256 checked before either is installed, one pair per
# platform the image is built for (TARGETARCH), as the worker image pins its downloaded tools
# (packages/daemon/docker/worker.Dockerfile). kubectl is pinned to the version that image is — the
# minor of the production cluster's API server the load test runs against — and its sha256 is the one
# Kubernetes publishes beside the binary (https://dl.k8s.io/release/v<version>/bin/linux/<arch>/kubectl.sha256);
# jq's are the jqlang release's own sha256sum.txt. A bump moves a version with its two digests.
ARG TARGETARCH
ARG KUBECTL_VERSION=1.35.9
ARG KUBECTL_SHA256_amd64=3cfeaf80be482b435b0aa214aff6e0b2c312ee23c0ff20810c75517b6004c6eb
ARG KUBECTL_SHA256_arm64=39c98bca82875d9a9ddfb6f3c5ab17c3f78ea0801230683e538a67d5c053308d
ARG JQ_VERSION=1.7.1
ARG JQ_SHA256_amd64=5942c9b0934e510ee61eb3e30273f1b3fe2590df93933a93d7c58b81d19c8ff5
ARG JQ_SHA256_arm64=4dd2d8a0661df0b22f1bb9a1f9830f06b6f3b8f7d91211a1ef5d7c4f06a8b4a5
RUN set -eu; \
    apt-get update && apt-get install -y --no-install-recommends bash ca-certificates curl postgresql-client \
    && rm -rf /var/lib/apt/lists/*; \
    case "$TARGETARCH" in \
      amd64) kubectl_sha="$KUBECTL_SHA256_amd64"; jq_sha="$JQ_SHA256_amd64" ;; \
      arm64) kubectl_sha="$KUBECTL_SHA256_arm64"; jq_sha="$JQ_SHA256_arm64" ;; \
      *) echo "loadtest stage: unsupported TARGETARCH '$TARGETARCH'" >&2; exit 1 ;; \
    esac; \
    t="$(mktemp -d)"; \
    curl -fsSLo "$t/kubectl" "https://dl.k8s.io/release/v${KUBECTL_VERSION}/bin/linux/${TARGETARCH}/kubectl"; \
    curl -fsSLo "$t/jq" "https://github.com/jqlang/jq/releases/download/jq-${JQ_VERSION}/jq-linux-${TARGETARCH}"; \
    printf '%s  %s\n' "$kubectl_sha" "$t/kubectl" "$jq_sha" "$t/jq" > "$t/SHA256SUMS"; \
    sha256sum --check --strict "$t/SHA256SUMS"; \
    install -m 0755 "$t/kubectl" /usr/local/bin/kubectl; \
    install -m 0755 "$t/jq" /usr/local/bin/jq; \
    rm -rf "$t"; \
    groupadd -r loadtest && useradd -r -g loadtest -m -d /home/loadtest loadtest

# The static loadgen and fixturebuckets loadgen-build built, which cluster.sh runs in-cluster
# (INCLUSTER_LOADGEN, INCLUSTER_FIXTUREBUCKETS).
COPY --from=loadgen-build /out/loadgen /usr/local/bin/loadgen
COPY --from=loadgen-build /out/fixturebuckets /usr/local/bin/fixturebuckets
# cluster.sh at the path run-job names (RUNJOB_CLUSTER_SH), the manifests beside it where cluster.sh
# reads them (MANIFESTS=$here/manifests), and common.sh at the parent cluster.sh sources
# (source "$here/../common.sh"): /usr/local/bin/cluster.sh finds manifests at /usr/local/bin/manifests
# and common.sh at /usr/local/common.sh, as it finds them beside its checkout copy.
COPY packages/envoy/loadtest/cluster/cluster.sh /usr/local/bin/cluster.sh
COPY packages/envoy/loadtest/cluster/standins.sh packages/envoy/loadtest/cluster/prewindow.sh packages/envoy/loadtest/cluster/cilane.sh /usr/local/bin/
COPY packages/envoy/loadtest/cluster/manifests /usr/local/bin/manifests
COPY packages/envoy/loadtest/common.sh /usr/local/common.sh

ARG LEGION_COMMIT=
LABEL org.opencontainers.image.revision=${LEGION_COMMIT}
ENV LOADTEST_CLUSTER_COMMIT=${LEGION_COMMIT}

USER loadtest

FROM docker.io/library/debian:bookworm-slim@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3

LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion

RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl git && rm -rf /var/lib/apt/lists/* \
    && groupadd -r envoy && useradd -r -g envoy envoy \
    && mkdir -p /home/envoy/.local/share/dispatch \
    && chown -R envoy:envoy /home/envoy

COPY --from=build /out/envoy-listener /usr/local/bin/envoy-listener
COPY --from=build /out/envoy-probe /usr/local/bin/envoy-probe
COPY --from=build /out/envoy-dispatch /usr/local/bin/envoy-dispatch
COPY --from=build /out/envoy-broker /usr/local/bin/envoy-broker
COPY --from=build /out/agent-secrets /usr/local/bin/agent-secrets
COPY --from=build /out/envoy-infra /usr/local/bin/envoy-infra
COPY --from=build /out/event-jobs /usr/local/bin/event-jobs
COPY --from=build /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES
COPY --from=web --chown=envoy:envoy /repo/packages/dispatch/web/dist /srv/dispatch-web
COPY packages/envoy/docker/rds-global-bundle.pem /etc/ssl/rds/global-bundle.pem
COPY packages/envoy/internal/dispatch/telemetry/reader/redpanda-connect.yaml /usr/local/share/legion/telemetry/redpanda-connect.yaml

ARG LEGION_COMMIT=
LABEL org.opencontainers.image.revision=${LEGION_COMMIT}

ENV DISPATCH_WEB_DIST=/srv/dispatch-web

USER envoy

EXPOSE 9020

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD curl -sf http://localhost:9020/healthz || exit 1

ENTRYPOINT ["envoy-listener"]
