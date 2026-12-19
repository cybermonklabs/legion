# Build context is the repo root (bun workspace + Go module in packages/envoy).
#
# BuildKit runs each instruction once what it reads has been built: the instruction before it in
# its stage and, for a `COPY --from`, the stage it copies from. Instructions that do not wait for
# each other run at the same time.
# So the compile waits only for the module download and gen: the SPA build and the go-licenses
# install are not on its path, and the notices are assembled at the same time as the compile.

# bun-deps: the install that gen and web both read, so it runs once for the two.
# Bun is pinned to the version the repo locks, like packages/daemon/docker/worker.Dockerfile:
# bundler output differs across Bun releases, so a published SPA must not be built by whatever
# 1.x is newest that day. This stage, and gen and web on it, run the copy of that Bun, named by
# digest; .github/scripts/check-bun-version.sh holds that row's upstream tag to .bun-version.
# ghcr.io/cybermonklabs/legion/ci, the copy of oven/bun:1.4.4 (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:1d22548f177f4ff38e0c15baa3c2c46c6c2060ba2d1bc573bb4720b407548f1d AS bun-deps

WORKDIR /repo

# The row above names a Bun in its text, and an oven/bun image declares its version in no part
# of its config, so no registry read can hold that label to the bytes it points at
# (.github/scripts/mirror-ci-images.sh says so where it holds a library/golang row to its own
# GOLANG_VERSION). This build is where the two meet: it refuses any Bun but the one
# .bun-version pins, before it installs or builds anything, as the plugin stage of
# packages/daemon/docker/worker.Dockerfile does through its build script.
COPY .bun-version .bun-version
RUN set -eu; \
    pinned="$(tr -d '[:space:]' < .bun-version)"; \
    running="$(bun --version)"; \
    if [ "$running" != "$pinned" ]; then \
      echo "This stage runs Bun $running, and .bun-version pins $pinned. The row this stage's FROM names is labelled with one Bun and carries another, so that row's label and its bytes disagree. Read the oven/bun row of .github/ci-images.yaml, then write the digest of the Bun the pin names." >&2; \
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
# proof-sdk-upstream is file:./proof-sdk-<commit>.tgz, a dependency of that manifest rather than a
# registry fetch: the upstream editor sources, which the install below reads from the context.
COPY packages/proof-editor/proof-sdk-*.tgz packages/proof-editor/
COPY packages/test-fixtures/package.json packages/test-fixtures/package.json
COPY packages/envoy/internal/dispatch/pmdoc/gen/package.json packages/envoy/internal/dispatch/pmdoc/gen/package.json
COPY docs/site/package.json docs/site/package.json
# What this stage installs, because the contract codegen and the SPA build of the gen and web
# stages read no more: packages/dispatch, packages/contracts, packages/proof-editor, and the root
# workspace, which supplies what scripts/third-party-notices.ts imports (that script is imported
# by packages/dispatch/web/vite.config.ts). Every manifest is still copied above: the lockfile
# resolves against all of them. packages/design, a workspace dependency of packages/dispatch, is
# linked with no filter of its own: the SPA reads only its theme stylesheet, which imports
# nothing. Each pattern begins with ./ because Bun reads a pattern without one as a package name,
# and the three packages are named @legion/dispatch-web, @legion/contracts and
# @legion/proof-editor. Remove `--filter './'` and `bun run build:web` below fails with
# `Cannot find package 'spdx-expression-parse'`.
# --frozen-lockfile stays immediately after install:
# .github/scripts/check-bun-workspace-manifests.sh matches `bun install --frozen-lockfile`, and a
# flag written between the two takes this install out of that check's sight, silently. That check
# also reads each stage alone, so every manifest and this install stay in this one stage.
# --ignore-scripts skips the lifecycle script of every package installed here. better-sqlite3 is
# the reason for it: under Bun that package's install script ends in node-gyp compiling it from
# source (oven-sh/bun#4290), and the stage would then need python3, make and g++ for a module
# the image never ships: packages/proof-editor reaches it through proof-sdk, and the image takes
# from the stages on this one only the SPA and gen's generated files.
RUN bun install --frozen-lockfile --ignore-scripts \
    --filter './' \
    --filter './packages/dispatch' \
    --filter './packages/contracts' \
    --filter './packages/proof-editor'

# gen: the contracts' code generator. It writes the Go contracts the compile reads and the
# TypeScript block schema the SPA reads (the `outputs` of packages/contracts/scripts/gen-go.ts),
# and it reads only packages/contracts: the schemas and the pages file it opens, and the TypeScript
# it imports. So it waits for no SPA source, and the compile waits for no SPA build.
# Each stage that runs a Bun build copies its own sources right above its RUN:
# .github/scripts/check-image-build-inputs.sh holds a build to the COPY lines of its own stage and
# reads none of the stage it is built on.
FROM bun-deps AS gen
COPY packages/contracts packages/contracts
WORKDIR /repo/packages/contracts
RUN bun run gen:go

# web: the Dispatch SPA. Vite resolves `@legion/contracts` and the proof editor to their sources
# through each package's own `exports` (`packages/contracts/package.json#browser` for the first),
# so the stage copies the three packages.
FROM bun-deps AS web
COPY packages/contracts packages/contracts
COPY packages/dispatch packages/dispatch
COPY packages/proof-editor packages/proof-editor
# The SPA's stylesheet imports the design language's theme (packages/dispatch/web/src/styles.css,
# `@import "@legion/design/theme.css"`).
COPY packages/design packages/design
# The SPA compiles in the document schema manifest the server embeds (web/src/features/doc/schema.ts).
COPY packages/envoy/internal/dispatch/pmdoc/schema/blocks.json packages/envoy/internal/dispatch/pmdoc/schema/blocks.json
# The SPA build writes dist/THIRD_PARTY_NOTICES.txt with this (packages/dispatch/web/vite.config.ts).
COPY scripts/third-party-notices.ts scripts/third-party-notices.ts
# The one file of gen's output the SPA reads (packages/contracts/src/index.ts exports it), put over
# the copy checked into the tree: never trust that copy over a fresh regeneration, as src does for
# the Go files.
COPY --from=gen /repo/packages/contracts/src/block-schema.generated.ts /repo/packages/contracts/src/block-schema.generated.ts
# The stage ends with its working directory at /repo/packages/dispatch, which reaches nothing:
# every later stage copies out of it by absolute path (`COPY --from=web /repo/…`).
WORKDIR /repo/packages/dispatch
RUN bun run build:web

# Go version must match go.mod.
# ghcr.io/cybermonklabs/legion/ci, the copy of golang:1.27.3-alpine (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS go-base

WORKDIR /src

# A `|` between proxy entries makes a go command fall through to the next source after any error,
# where a `,` falls through only after a 404 or a 410 (Go's module reference, "GOPROXY protocol").
# go.sum holds each module's hash either way, so this is a second path, not a weaker check
# (sjawhar/legion#2512).
ENV GOPROXY=https://proxy.golang.org|direct

# The direct fallback uses Git, which the Alpine Go image does not include.
RUN apk add --no-cache git

# licenses: go-licenses, built from tools/pinned/go-licenses (whose go.mod and go.sum
# go-third-party-notices.sh finds at /usr/local/tools/pinned/go-licenses), for the notices stage.
# It reads no module file or source of the envoy module, so neither a source change nor a
# dependency bump rebuilds it, and it builds at the same time as the module download and the
# compile.
FROM go-base AS licenses
COPY scripts/go-third-party-notices.sh /usr/local/bin/
COPY tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum /usr/local/tools/pinned/go-licenses/
RUN go-third-party-notices.sh --install

# gomod: the module files and their download, in a stage that copies no source, so a source change
# does not download the modules again.
FROM go-base AS gomod
COPY packages/envoy/go.mod packages/envoy/go.sum ./
RUN go mod download

# src: the whole module, so a binary that imports a new package of it builds here with no edit to
# this file, as the worker image's `COPY packages/envoy packages/envoy` builds agent-secrets. The
# root .dockerignore leaves out what no image compiles: test files, internal/integration,
# internal/smoke, deploy, infra (the envoy-infra module) and the changelog fragments. The build
# and notices stages both build on it, so the module is copied once.
FROM gomod AS src
COPY packages/envoy ./
# The Go contracts files are generated from packages/contracts/schemas; never
# trust the copy checked into the tree over a fresh regeneration.
COPY --from=gen /repo/packages/envoy/internal/contracts/generated.go ./internal/contracts/generated.go
COPY --from=gen /repo/packages/envoy/listenerwire/envelope_generated.go ./listenerwire/envelope_generated.go

FROM src AS build

# The legion commit this image is built from, which envoy-dispatch's /healthz reports as
# `commit` and envoy-broker's Dispatch reads name in their User-Agent, and which every binary below
# that connects to NATS names after its connection's name (internal/buildversion's commit;
# legacy-subjects-gate.sh reads it from the hub's census of connections). The release workflow
# passes its own github.sha, for the image it publishes and for the smoke image it tests first.
# Left empty — a local compose or hand build, and CI's smoke image (//packages/envoy:smoke_image),
# which publishes nothing to match — envoy-dispatch reports null, envoy-broker names `(devel)`,
# and no connection names a build; anything else must be a full commit sha, so no placeholder is
# ever reported as a commit.
# The four binaries are one `go build` command, so the compile of their packages and the four links
# are one build graph. `-o /out/` names each binary after its package (listener, dispatch, cipherd,
# cipher), and go build makes that directory; the last stage copies each binary to its name in the
# image. One -ldflags value serves all four: only cmd/dispatch and cmd/cipherd declare
# main.buildCommit (each one's `var buildCommit`), and the linker ignores an -X for a variable that
# a binary does not declare.
ARG LEGION_COMMIT=
RUN if [ -n "$LEGION_COMMIT" ] && ! printf '%s' "$LEGION_COMMIT" | grep -Eqx '[0-9a-f]{40}'; then \
      echo "LEGION_COMMIT must be a full 40-character commit sha or empty, got '$LEGION_COMMIT'" >&2; exit 1; \
    fi \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "-X main.buildCommit=${LEGION_COMMIT} -X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_COMMIT}" \
      -o /out/ ./cmd/listener ./cmd/dispatch ./cmd/cipherd ./cmd/cipher

# notices: /out/THIRD_PARTY_NOTICES, the image's /usr/share/doc/legion/THIRD_PARTY_NOTICES: the
# licenses of the Go modules the four binaries compile in (with the build's CGO_ENABLED and the
# image's own GOARCH, which decide them), of the npm packages the SPA inlines and the typeface it
# ships, and of the plain-words rules envoy-dispatch embeds, ce-noslop's MIT license
# (internal/dispatch/writingcheck/plainwords/skill/LICENSE). Fails the build when a module's or a
# package's license cannot be determined. A stage of its own, so the compile waits for neither
# go-licenses nor the SPA build. go-licenses comes built from the licenses stage, in the directory
# go-third-party-notices.sh installs it to (its `tool_dir`, under $HOME/.cache/legion, named after
# the cksum of the pinned module's go.mod, which the script reads at
# /usr/local/tools/pinned/go-licenses here too), so the script finds it and builds it no second
# time.
FROM src AS notices
COPY scripts/go-third-party-notices.sh scripts/assemble-third-party-notices.sh /usr/local/bin/
COPY tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum /usr/local/tools/pinned/go-licenses/
COPY --from=licenses /root/.cache/legion /root/.cache/legion
COPY --from=web /repo/packages/dispatch/web/dist/THIRD_PARTY_NOTICES.txt /tmp/dispatch-web-notices
RUN mkdir -p /out \
    && CGO_ENABLED=0 go-third-party-notices.sh /tmp/go-notices \
      ./cmd/listener ./cmd/dispatch ./cmd/cipherd ./cmd/cipher \
    && assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion Envoy image, with the license of each piece. Legion's own code is under the Apache License 2.0. The Debian packages the image installs carry their terms in /usr/share/doc/<package>/copyright." \
      "Go modules compiled into /usr/local/bin/envoy-listener, envoy-dispatch, envoy-broker and agent-secrets" /tmp/go-notices \
      "npm packages inlined into, and the typeface shipped with, the Dispatch web app, /srv/dispatch-web (served as /THIRD_PARTY_NOTICES.txt)" /tmp/dispatch-web-notices \
      "The plain-words rules embedded in envoy-dispatch: ce-noslop (EveryInc/compound-engineering-plugin, skills/ce-noslop at ee46dde75a40)" ./internal/dispatch/writingcheck/plainwords/skill/LICENSE

# Minimal runtime — static binary, no shell needed.
# curl is included for HEALTHCHECK and operational debugging.
# ghcr.io/cybermonklabs/legion/ci, the copy of debian:bookworm-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3

LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion

RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && rm -rf /var/lib/apt/lists/* \
    && groupadd -r envoy && useradd -r -g envoy envoy \
    && mkdir -p /home/envoy/.local/share/dispatch \
    && chown -R envoy:envoy /home/envoy

COPY --from=build /out/listener /usr/local/bin/envoy-listener
COPY --from=build /out/dispatch /usr/local/bin/envoy-dispatch
COPY --from=build /out/cipherd /usr/local/bin/envoy-broker
COPY --from=build /out/cipher /usr/local/bin/agent-secrets
COPY --from=notices /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES
COPY --from=web --chown=envoy:envoy /repo/packages/dispatch/web/dist /srv/dispatch-web
# The Amazon RDS CA bundle, for a secrets broker that signs in to an RDS database by IAM token to
# name as BROKER_DATABASE_URL's sslrootcert. It sits outside every file and directory Go's
# crypto/x509 reads the system roots from (/etc/ssl/certs among them), so no binary here trusts an
# RDS CA for any other connection; the smoke test (internal/smoke/rdsbundle_test.go) checks both.
COPY packages/envoy/docker/rds-global-bundle.pem /etc/ssl/rds/global-bundle.pem

# The same commit envoy-dispatch reports on /healthz, as the image's own label. Its presence is how
# a deploy check knows the pinned image serves /healthz's commit and schema_version (the
# deployment repository's deploy verification). Declared this late so a new commit reuses every
# layer above.
ARG LEGION_COMMIT=
LABEL org.opencontainers.image.revision=${LEGION_COMMIT}

ENV DISPATCH_WEB_DIST=/srv/dispatch-web

USER envoy

EXPOSE 9020

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD curl -sf http://localhost:9020/healthz || exit 1

ENTRYPOINT ["envoy-listener"]
