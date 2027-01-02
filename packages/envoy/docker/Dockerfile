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
COPY packages/dispatch-client/package.json packages/dispatch-client/package.json
COPY packages/pi-envoy/package.json packages/pi-envoy/package.json
COPY packages/pi-legion/package.json packages/pi-legion/package.json
COPY packages/pi-shared/package.json packages/pi-shared/package.json
COPY packages/claude-envoy/package.json packages/claude-envoy/package.json
COPY plugins/claude-code-cipher/package.json plugins/claude-code-cipher/package.json
COPY plugins/codex-cipher/package.json plugins/codex-cipher/package.json
COPY plugins/pi-cipher/package.json plugins/pi-cipher/package.json
COPY plugins/pi-dispatch/package.json plugins/pi-dispatch/package.json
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
COPY packages/design/src packages/design/src
COPY packages/envoy/internal/dispatch/pmdoc/schema/blocks.json packages/envoy/internal/dispatch/pmdoc/schema/blocks.json
COPY scripts/third-party-notices.ts scripts/third-party-notices.ts
WORKDIR /repo/packages/contracts
RUN bun run gen:go:envoy-web
WORKDIR /repo/packages/dispatch
ARG DISPATCH_TEST_HOOKS=
RUN DISPATCH_TEST_HOOKS="$DISPATCH_TEST_HOOKS" bun run build:web
WORKDIR /repo/packages/proof-editor
RUN bun scripts/build-engine-bundle.ts --out /engine/engine.js \
    && bun scripts/engine-answers.ts --engine /engine/engine.js --out /engine/start.json

FROM docker.io/library/golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build

WORKDIR /src

ENV GOPROXY=https://proxy.golang.org|direct

RUN apk add --no-cache bash git

ARG ZIG_VERSION=0.17.1
RUN set -eu; \
    machine="$(uname -m)"; \
    case "$machine" in \
      x86_64) sum=3581863e3cbcfd0fce0efc682ce7e9e93da96668a977791d356a26d2a7e9b17a ;; \
      aarch64) sum=a1546d5646eb184437918d6635ca6b762a0e889eac09cef720ee7a1ed3fe7795 ;; \
      *) echo "no Zig archive is pinned for $machine" >&2; exit 1 ;; \
    esac; \
    archive="zig-$machine-linux-$ZIG_VERSION.tar.xz"; \
    for from in https://ziglang.org/download/$ZIG_VERSION https://pkg.hexops.org/zig; do \
      if wget -q -T 60 -O /tmp/zig.tar.xz "$from/$archive" && echo "$sum  /tmp/zig.tar.xz" | sha256sum -c -; then break; fi; \
    done; \
    echo "$sum  /tmp/zig.tar.xz" | sha256sum -c -; \
    mkdir /opt/zig; \
    tar -xJf /tmp/zig.tar.xz -C /opt/zig --strip-components=1; \
    rm /tmp/zig.tar.xz; \
    for tool in cc c++; do \
      printf '#!/bin/sh\nexec /opt/zig/zig %s -target %s-linux-gnu.2.36 "$@"\n' "$tool" "$machine" > "/usr/local/bin/zig-$tool"; \
      chmod +x "/usr/local/bin/zig-$tool"; \
    done

COPY scripts/go-third-party-notices.sh scripts/assemble-third-party-notices.sh /usr/local/bin/
COPY tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum /usr/local/tools/pinned/go-licenses/
RUN go-third-party-notices.sh --install
COPY packages/envoy/go.mod packages/envoy/go.sum ./
COPY dispatch/internal/go.mod dispatch/internal/go.sum /dispatch/internal/
RUN go mod download
COPY bazel/go/nats_server_stamp.bzl /bazel/go/
COPY packages/envoy ./
COPY dispatch /dispatch/
RUN cd infra && go work init . ..
COPY --from=web /repo/packages/envoy/internal/contracts/generated.go ./internal/contracts/generated.go
COPY --from=web /repo/packages/envoy/listenerwire/envelope_generated.go ./listenerwire/envelope_generated.go
COPY --from=web /engine/ ./internal/dispatch/editorengine/bundle/

COPY --from=web /repo/packages/dispatch/web/dist/THIRD_PARTY_NOTICES.txt /tmp/dispatch-web-notices
RUN mkdir -p /out \
    && CGO_ENABLED=1 CC=zig-cc CXX=zig-c++ CGO_CXXFLAGS='-O2 -g -nostdinc++' GOFLAGS=-tags=editorengine,netgo,osusergo go-third-party-notices.sh /tmp/go-notices \
      ./cmd/listener ./cmd/envoy-probe ./cmd/envoy-follow ./cmd/envoy-admin ./cmd/dispatch ./cmd/cipherd ./cmd/cipher ./cmd/event-jobs ./cmd/role-service ./cmd/audit-reader ./cmd/catchup ./cmd/fanout ./cmd/merge-bot-fault-proxy \
    && (cd infra && CGO_ENABLED=0 go-third-party-notices.sh /tmp/infra-notices ./cmd/envoy-infra) \
    && assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion Envoy image, with the license of each piece. Legion's own code is under the Apache License 2.0. The Debian packages the image installs carry their terms in /usr/share/doc/<package>/copyright." \
      "Go modules compiled into /usr/local/bin/envoy-listener, envoy-probe, envoy-follow, envoy-admin, envoy-dispatch, envoy-broker, agent-secrets, event-jobs, envoy-role-service, envoy-audit-reader, envoy-catchup, envoy-fanout and envoy-merge-bot-fault-proxy" /tmp/go-notices \
      "Go modules compiled into /usr/local/bin/envoy-infra" /tmp/infra-notices \
      "npm packages inlined into, and the typeface shipped with, the Dispatch web app, /srv/dispatch-web (served as /THIRD_PARTY_NOTICES.txt)" /tmp/dispatch-web-notices \
      "The plain-words rules embedded in envoy-dispatch: Legion's plain-words skill, adapted from ce-noslop (EveryInc/compound-engineering-plugin)" ./internal/dispatch/writingcheck/plainwords/skill/LICENSE

ARG LEGION_COMMIT=
RUN if [ -n "$LEGION_COMMIT" ] && ! printf '%s' "$LEGION_COMMIT" | grep -Eqx '[0-9a-f]{40}'; then \
      echo "LEGION_COMMIT must be a full 40-character commit sha or empty, got '$LEGION_COMMIT'" >&2; exit 1; \
    fi \
    && build="-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_COMMIT}" \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/envoy-listener ./cmd/listener \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/envoy-probe ./cmd/envoy-probe \
    && go version -m /out/envoy-probe | grep -F -- "buildversion.commit=${LEGION_COMMIT}" >/dev/null \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/envoy-follow ./cmd/envoy-follow \
    && go version -m /out/envoy-follow | grep -F -- "buildversion.commit=${LEGION_COMMIT}" >/dev/null \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/envoy-admin ./cmd/envoy-admin \
    && CGO_ENABLED=1 CC=zig-cc CXX=zig-c++ CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -nostdlib++ -lunwind' GOOS=linux GOARCH=$(go env GOARCH) \
    go build -tags editorengine,netgo,osusergo -ldflags "-X main.buildCommit=${LEGION_COMMIT} $build" -o /out/envoy-dispatch ./cmd/dispatch \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "-X main.buildCommit=${LEGION_COMMIT} $build" -o /out/envoy-broker ./cmd/cipherd \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/agent-secrets ./cmd/cipher \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/event-jobs ./cmd/event-jobs \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/envoy-role-service ./cmd/role-service \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/envoy-audit-reader ./cmd/audit-reader \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/envoy-catchup ./cmd/catchup \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/envoy-fanout ./cmd/fanout \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/envoy-merge-bot-fault-proxy ./cmd/merge-bot-fault-proxy \
    && cd infra && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    bash -c 'mapfile -t flags < <(../scripts/nats-server-stamp.sh "$1") && go build "${flags[@]}" -o /out/envoy-infra ./cmd/envoy-infra' _ "$build"

FROM build AS dispatchd-test
ARG LEGION_COMMIT=
RUN build="-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_COMMIT}" \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -tags testhooks -ldflags "-X main.buildCommit=${LEGION_COMMIT} $build" -o /out/dispatchd-test ./cmd/dispatch \
    && mkdir -p /home/envoy/.local/share/dispatch
COPY --from=web /repo/packages/dispatch/web/dist /srv/dispatch-web
ENV DISPATCH_WEB_DIST=/srv/dispatch-web
ENTRYPOINT ["/out/dispatchd-test"]

FROM docker.io/library/debian:bookworm-slim@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3

LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion
LABEL org.cybermonklabs.envoy.role-rules=1
LABEL org.cybermonklabs.envoy.login-levels='{"levels":[{"level":0,"settings":{}},{"level":1,"settings":{}},{"level":2,"settings":{}},{"level":3,"settings":{}},{"level":4,"settings":{}},{"level":5,"settings":{}},{"level":6,"settings":{}},{"level":7,"settings":{}},{"level":8,"settings":{}}]}'

RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl git && rm -rf /var/lib/apt/lists/* \
    && groupadd -r envoy && useradd -r -g envoy envoy \
    && mkdir -p /home/envoy/.local/share/dispatch \
    && chown -R envoy:envoy /home/envoy

COPY --from=build /out/envoy-listener /usr/local/bin/envoy-listener
COPY --from=build /out/envoy-probe /usr/local/bin/envoy-probe
COPY --from=build /out/envoy-follow /usr/local/bin/envoy-follow
COPY --from=build /out/envoy-admin /usr/local/bin/envoy-admin
COPY --from=build /out/envoy-dispatch /usr/local/bin/envoy-dispatch
COPY --from=build /out/envoy-broker /usr/local/bin/envoy-broker
COPY --from=build /out/agent-secrets /usr/local/bin/agent-secrets
COPY --from=build /out/envoy-infra /usr/local/bin/envoy-infra
COPY --from=build /out/event-jobs /usr/local/bin/event-jobs
COPY --from=build /out/envoy-role-service /usr/local/bin/envoy-role-service
COPY --from=build /out/envoy-audit-reader /usr/local/bin/envoy-audit-reader
COPY --from=build /out/envoy-catchup /usr/local/bin/envoy-catchup
COPY --from=build /out/envoy-fanout /usr/local/bin/envoy-fanout
COPY --from=build /out/envoy-merge-bot-fault-proxy /usr/local/bin/envoy-merge-bot-fault-proxy
COPY --from=build /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES
COPY --from=web --chown=envoy:envoy /repo/packages/dispatch/web/dist /srv/dispatch-web
COPY packages/envoy/docker/rds-global-bundle.pem /etc/ssl/rds/global-bundle.pem
COPY packages/envoy/eventstoreaccess/redpanda-connect.yaml /usr/local/share/legion/telemetry/redpanda-connect.yaml

ARG LEGION_COMMIT=
LABEL org.opencontainers.image.revision=${LEGION_COMMIT}

ENV DISPATCH_WEB_DIST=/srv/dispatch-web

USER envoy

EXPOSE 9020

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD curl -sf http://localhost:9020/healthz || exit 1

ENTRYPOINT ["envoy-listener"]
