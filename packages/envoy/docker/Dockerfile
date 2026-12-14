# Build context is the repo root (bun workspace + Go module in packages/envoy).

# Dispatch SPA build + Go contract codegen. Both come from the bun workspace,
# so they share one stage keyed off the root lockfile.
# Bun is pinned to the version the repo locks, like packages/daemon/docker/worker.Dockerfile:
# bundler output differs across Bun releases, so a published SPA must not be built by whatever
# 1.x is newest that day. The web stage runs the copy of that Bun, named by digest;
# .github/scripts/check-bun-version.sh holds that row's upstream tag to .bun-version.
# ghcr.io/cybermonklabs/legion/ci, the copy of oven/bun:1.4.4 (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:1d22548f177f4ff38e0c15baa3c2c46c6c2060ba2d1bc573bb4720b407548f1d AS web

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
COPY packages/dispatch/package.json packages/dispatch/package.json
COPY packages/dispatch/e2e/package.json packages/dispatch/e2e/package.json
COPY packages/proof-editor/package.json packages/proof-editor/package.json
# proof-sdk-upstream is file:./proof-sdk-<commit>.tgz, a dependency of that manifest rather than a
# registry fetch: the upstream editor sources, which the install below reads from the context.
# The glob, not the file name the pinned commit is in, so raising that pin edits nothing here.
COPY packages/proof-editor/proof-sdk-*.tgz packages/proof-editor/
COPY packages/test-fixtures/package.json packages/test-fixtures/package.json
# What the glob costs, and the line that pays it, as in packages/daemon/docker/worker.Dockerfile.
# BuildKit builds every COPY source with AllowWildcard and AllowEmptyWildcard (buildkit v0.26.1
# frontend/dockerfile/dockerfile2llb/convert.go's dispatchCopy), and a wildcard matching nothing
# copies nothing and returns no error (solver/llbsolver/file/backend.go's docopy), where a COPY of
# an exact name the context does not hold fails at the cache key with `not found`. The tree's own
# count is tests/one-upstream-tarball.test.ts; this is the context's. An unmatched pattern is left
# in `$1` by the shell, so it is dropped before the count is taken and a context with no tarball
# is reported as the none it is.
RUN set -- packages/proof-editor/proof-sdk-*.tgz; [ -e "$1" ] || set --; \
    { [ "$#" -eq 1 ] && [ -f "$1" ]; } \
    || { echo "the build context holds $# entries matching packages/proof-editor/proof-sdk-*.tgz, want one regular file" >&2; exit 1; }
COPY packages/envoy/internal/dispatch/pmdoc/gen/package.json packages/envoy/internal/dispatch/pmdoc/gen/package.json
COPY docs/site/package.json docs/site/package.json
# What this stage installs, because the SPA build and the contract codegen that follow read no
# more: packages/dispatch, packages/contracts, packages/proof-editor, and the root workspace,
# which supplies what scripts/third-party-notices.ts imports (that script is imported by
# packages/dispatch/web/vite.config.ts). Every manifest is still copied above: the lockfile
# resolves against all of them. Each pattern begins with ./ because Bun reads a pattern
# without one as a package name, and the three packages are named @sjawhar/dispatch,
# @legion/contracts and @legion/proof-editor. Remove `--filter './'` and `bun run build:web`
# below fails with `Cannot find package 'spdx-expression-parse'`.
# --frozen-lockfile stays immediately after install:
# .github/scripts/check-bun-workspace-manifests.sh matches `bun install --frozen-lockfile`, and a
# flag written between the two takes this install out of that check's sight, silently.
# --ignore-scripts skips the lifecycle script of every package installed here. better-sqlite3 is
# the reason for it: under Bun that package's install script ends in node-gyp compiling it from
# source (oven-sh/bun#4290), and the stage would then need python3, make and g++ for a module
# the image never ships, which packages/proof-editor reaches through proof-sdk and nothing
# copies out of this stage.
# The one fetch of this layer, and the largest in the file: Bun reads from the npm registry every
# dependency the root lockfile pins for the four workspaces the filters below name, tens of
# megabytes of tarballs, so an attempt gets 600 s. Each network RUN of this file opens with the
# inline retry() packages/daemon/docker/worker.Dockerfile describes above its first copy (THE
# INLINE retry()), with its own `permanent` pattern for the tools it runs: Bun's here, apk's for
# git, go's for the module downloads, apt-get's for the runtime's packages.
RUN permanent='^error: GET [^ ]+ - (401|403|404|410)$|^error: Integrity check failed for tarball: |^error: lockfile had changes, but lockfile is frozen$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 600 "bun install" bun install --frozen-lockfile --ignore-scripts \
    --filter './' \
    --filter './packages/dispatch' \
    --filter './packages/contracts' \
    --filter './packages/proof-editor'

COPY packages/contracts packages/contracts
COPY packages/dispatch packages/dispatch
COPY packages/proof-editor packages/proof-editor
# The SPA compiles in the document schema manifest the server embeds (web/src/features/doc/schema.ts).
COPY packages/envoy/internal/dispatch/pmdoc/schema/blocks.json packages/envoy/internal/dispatch/pmdoc/schema/blocks.json
# The SPA build writes dist/THIRD_PARTY_NOTICES.txt with this (packages/dispatch/web/vite.config.ts).
COPY scripts/third-party-notices.ts scripts/third-party-notices.ts
# The stage ends with its working directory at /repo/packages/dispatch, which reaches nothing:
# every later stage copies out of it by absolute path (`COPY --from=web /repo/…`).
WORKDIR /repo/packages/contracts
RUN bun run gen:go
WORKDIR /repo/packages/dispatch
RUN bun run build:web

# Go version must match go.mod.
# ghcr.io/cybermonklabs/legion/ci, the copy of golang:1.27.3-alpine (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build

WORKDIR /src

# A `|` between proxy entries makes a go command fall through to the next source after any error,
# where a `,` falls through only after a 404 or a 410 (Go's module reference, "GOPROXY protocol").
# go.sum holds each module's hash either way, so this is a second path, not a weaker check
# (sjawhar/legion#2512).
ENV GOPROXY=https://proxy.golang.org|direct

# The direct fallback uses Git, which the Alpine Go image does not include. The package carries no
# version pin: Alpine's repository serves only its branch's current version of a package, so a
# pinned version stops resolving at the next update, and the base image's digest is the pin.
# The fetch retries on this file's canonical loop, five attempts, the fifth starting 150 s after
# the first; this base's busybox carries the `timeout` the loop runs, its `-k` too. 420 s an
# attempt, as the go-base stage of packages/daemon/docker/worker.Dockerfile gives its own
# `apk add`: under `--no-cache` each attempt reads Alpine's index from its CDN again and then
# fetches git's packages, so a retry also retries the index read.
# hadolint ignore=DL3018
RUN permanent='^(WARNING: fetching [^ ]+|ERROR: [^ ]+): HTTP (401|403|404): '; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 420 "apk add" apk add --no-cache git

# The image's third-party notices: go-licenses (pinned in go-third-party-notices.sh) is built in a
# layer of its own, before the module files, so neither a source change nor a dependency bump
# rebuilds it.
COPY scripts/go-third-party-notices.sh scripts/assemble-third-party-notices.sh /usr/local/bin/
# go-licenses comes down and is built in one act (`go install …@v2.0.1`, inside the script), with no
# download to separate out, so the retry wraps the script: 600 s an attempt, one module tree
# fetched from the proxy and compiled.
RUN permanent='^go: .*: (404 Not Found|410 Gone)$|^go: .*: (invalid version: |reading [^ ]+ at revision [^ ]+: )unknown revision [^ ]+$|^(go: )?([^ ]+: )?verifying [^ ]+: checksum mismatch$|^SECURITY ERROR$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 600 "go-licenses install" go-third-party-notices.sh --install
COPY packages/envoy/go.mod packages/envoy/go.sum ./
# The module cache of the four binaries below, this layer's only fetch and a few hundred megabytes
# of module zips from the proxy: 600 s an attempt. The builds that follow read this cache and
# download nothing, so they stay bare.
RUN permanent='^go: .*: (404 Not Found|410 Gone)$|^go: .*: (invalid version: |reading [^ ]+ at revision [^ ]+: )unknown revision [^ ]+$|^(go: )?([^ ]+: )?verifying [^ ]+: checksum mismatch$|^SECURITY ERROR$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 600 "go mod download" go mod download

# The whole module, so a binary that imports a new package of it builds here with no edit to this
# file, as the worker image's `COPY packages/envoy packages/envoy` builds agent-secrets. The root
# .dockerignore leaves out what no image compiles: test files, internal/integration,
# internal/smoke, deploy, infra (the envoy-infra module) and the changelog fragments.
COPY packages/envoy ./
# The Go contracts files are generated from packages/contracts/schemas; never
# trust the copy checked into the tree over a fresh regeneration.
COPY --from=web /repo/packages/envoy/internal/contracts/generated.go ./internal/contracts/generated.go
COPY --from=web /repo/packages/envoy/listenerwire/envelope_generated.go ./listenerwire/envelope_generated.go

# /out/THIRD_PARTY_NOTICES, the image's /usr/share/doc/legion/THIRD_PARTY_NOTICES: the licenses of
# the Go modules the four binaries below compile in (with the build's CGO_ENABLED and the image's
# own GOARCH, which decide them), of the npm packages the SPA inlines and the typeface it ships,
# and of the plain-words rules envoy-dispatch embeds, ce-noslop's MIT license
# (internal/dispatch/writingcheck/plainwords/skill/LICENSE). Fails the build when a module's or a
# package's license cannot be determined.
COPY --from=web /repo/packages/dispatch/web/dist/THIRD_PARTY_NOTICES.txt /tmp/dispatch-web-notices
RUN mkdir -p /out \
    && CGO_ENABLED=0 go-third-party-notices.sh /tmp/go-notices \
      ./cmd/listener ./cmd/dispatch ./cmd/cipherd ./cmd/cipher \
    && assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion Envoy image, with the license of each piece. Legion's own code is under the Apache License 2.0. The Debian packages the image installs carry their terms in /usr/share/doc/<package>/copyright." \
      "Go modules compiled into /usr/local/bin/envoy-listener, envoy-dispatch, envoy-broker and agent-secrets" /tmp/go-notices \
      "npm packages inlined into, and the typeface shipped with, the Dispatch web app, /srv/dispatch-web (served as /THIRD_PARTY_NOTICES.txt)" /tmp/dispatch-web-notices \
      "The plain-words rules embedded in envoy-dispatch: ce-noslop (EveryInc/compound-engineering-plugin, skills/ce-noslop at ee46dde75a40)" ./internal/dispatch/writingcheck/plainwords/skill/LICENSE

# The legion commit this image is built from, which envoy-dispatch's /healthz reports as
# `commit` and envoy-broker's Dispatch reads name in their User-Agent, and which every binary below
# that connects to NATS names after its connection's name (internal/buildversion's commit;
# legacy-subjects-gate.sh reads it from the hub's census of connections). The release workflow
# passes its own github.sha, for the image it publishes and for the smoke image it tests first.
# Left empty — a local compose or hand build, and the pull-request lane's smoke image, which
# publishes nothing to match — envoy-dispatch reports null, envoy-broker names `(devel)`, and no
# connection names a build; anything else must be a full commit sha, so no placeholder is ever
# reported as a commit.
ARG LEGION_COMMIT=
RUN if [ -n "$LEGION_COMMIT" ] && ! printf '%s' "$LEGION_COMMIT" | grep -Eqx '[0-9a-f]{40}'; then \
      echo "LEGION_COMMIT must be a full 40-character commit sha or empty, got '$LEGION_COMMIT'" >&2; exit 1; \
    fi \
    && build="-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_COMMIT}" \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/envoy-listener ./cmd/listener \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "-X main.buildCommit=${LEGION_COMMIT} $build" -o /out/envoy-dispatch ./cmd/dispatch \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "-X main.buildCommit=${LEGION_COMMIT} $build" -o /out/envoy-broker ./cmd/cipherd \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) \
    go build -ldflags "$build" -o /out/agent-secrets ./cmd/cipher

# Minimal runtime — static binary, no shell needed.
# curl is included for HEALTHCHECK and operational debugging.
# ghcr.io/cybermonklabs/legion/ci, the copy of debian:bookworm-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3

LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion

# This file's only apt fetches, and the only RUN of this stage that fetches at all. Five attempts,
# with 10, 20, 40 and 80 s of sleep between them, 150 s in all, each attempt under a bound of its
# own: 120 s for the index read, a few megabytes from the Debian mirror, and 300 s for the package
# set, the bounds this RUN sets for a set this small. The index read carries
# `-o APT::Update::Error-Mode=any`, which makes a failed index read fail the command instead of
# warning and exiting 0: without it the retry has nothing to retry. Both apt calls carry
# `-o Debug::pkgAcquire::Worker=1`, whose line for each failed URL holds its status
# (packages/daemon/docker/worker.Dockerfile's paragraph on apt-get update says why). groupadd,
# useradd, mkdir and chown fetch nothing and stay bare.
RUN permanent='URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 \
    && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 ca-certificates curl \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd -r envoy && useradd -r -g envoy envoy \
    && mkdir -p /home/envoy/.local/share/dispatch \
    && chown -R envoy:envoy /home/envoy

COPY --from=build /out/envoy-listener /usr/local/bin/envoy-listener
COPY --from=build /out/envoy-dispatch /usr/local/bin/envoy-dispatch
COPY --from=build /out/envoy-broker /usr/local/bin/envoy-broker
COPY --from=build /out/agent-secrets /usr/local/bin/agent-secrets
COPY --from=build /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES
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
