
ARG BUN_VERSION=1.4.4
ARG MISE_VERSION=v2026.8.12
ARG MISE_SHA256=0c782233b97745fd3ed317ba3acbfd7d256e6268470373757f0cc48d57bb87e6

ARG JJ_TOOL=github:sjawhar/jj@0.48.0-sami.20261222-110855

ARG GH_TOOL=gh@2.98.0
ARG GH_STACK_TOOL=github:github/gh-stack@0.3.0
ARG OMP_SHA256=9e0e69543971df5a1ce97f3546d88a4aca8230f72b1c1db48d298a67032def5c

ARG JJ_SHA256=2928a06abb81dbb1924b992792789f3b6851dd2d191fadba4852a9b05c1bdd3f

ARG GH_SHA256=3b8ac6b30336802fc1a858d7c084e11cdf24ac1a761ca90b68022d7d729208de

ARG GH_STACK_SHA256=957e822cfa7e435cd84a297cd96c419b58e51e3ac58be249762c24bd9e45099b
ARG WATCHMAN_TOOL=github:facebook/watchman@2026.12.14.00
ARG WATCHMAN_SHA256=89b75c77e8c4a9b1158644bd9c74ab4c2d2cdeb1c279bf02959b59c219542e16
ARG BAZELISK_VERSION=1.31.0
ARG BAZELISK_SHA256=37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1
ARG BAZEL_VERSION=8.9.0
ARG BAZEL_SHA256=bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
ARG LEAK_CHECK_TAG=leak-check-v72
ARG GITLEAKS_VERSION=8.30.1
ARG GITLEAKS_SHA256=551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb
ARG GO_VERSION=1.27.5
ARG GO_SHA256=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
# Held back: gopls v0.25.0 answers a rename sent right after an edit from the old text, https://go.dev/cl/865513
ARG GOPLS_VERSION=0.23.0
ARG UV_VERSION=0.13.5
ARG UV_SHA256=f68d291c75783122dad58ab77def0e13f3233f358731db5d6d7e8715603b928f
ARG NODE_VERSION=24.22.1
ARG NODE_SHA256=6c172a9ab6718f7b801fb5a7bd486af2ee5e32758086a04b84fcce2aa77095e6
ARG CHROMIUM_VERSION=158.0.8127.107
ARG CHROMIUM_SHA256=6cd5523dce2a8fe69e1578f36602afcee2ddda3d89ca8030abe25d60929353f7
ARG AWS_CLI_VERSION=2.38.4
ARG AWS_CLI_SHA256=10ab32a95b27138d7cc1c1ac4ebb4d3acab60cd0a0df2fc37c4e2c440ed40bce
ARG KUBECTL_VERSION=1.35.9
ARG KUBECTL_SHA256=3cfeaf80be482b435b0aa214aff6e0b2c312ee23c0ff20810c75517b6004c6eb
ARG YQ_VERSION=4.54.1
ARG YQ_SHA256=8e34fc298390875de416e6a4afcb8cabeceb25d9aa8506c1a2f9353cf702ea5f
ARG GCLOUD_VERSION=594.0.0
ARG GCLOUD_SHA256=1f7233537c26bba94a3ea3f9085a60396745eaf44b21b8454fc6fdd15bb6fcde
ARG GKE_AUTH_PLUGIN_SDK_VERSION=594.0.0
ARG GKE_AUTH_PLUGIN_ARCHIVE=google-cloud-sdk-gke-gcloud-auth-plugin-linux-x86_64-20261030071842.tar.gz
ARG GKE_AUTH_PLUGIN_SHA256=b8d3bf3ebce3aff0146d85457146869ea66da7dc62d291e176cb88b6e73dd452
ARG CLOUD_PROVIDER_GCP_COMMIT=b501ae55ece88511bfb26bc0cd4fe828a857fa8d
ARG AZURE_CLI_PYTHON_VERSION=3.13.17
ARG AGENT_BROWSER_VERSION=0.45.0
ARG AGENT_BROWSER_SHA256=5eff2baaabb337ec728e4571ccfb228ad1fb6babce529fcaf7a6062fcdec6087
ARG AGENT_BROWSER_PACKAGE_SHA512=97376d6d1c13b612f2ff6172c58056a6223bae0e821a88e8563ca6d543f9f615b07536031923b5dd7c3342212f61a227bc3b2d1e6342e54056eeb5e9eaf31730
ARG PGDG_KEY_SHA256=0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76
ARG PGVECTOR_VERSION=0.8.7-2.pgdg13+1
ARG PGVECTOR_SHA256=c0943d51cba6f7150f0be2b75adaa47f160e12404cfbab78426ddf31f7ebd0be
ARG TAR_VERSION=1.35+dfsg-4ubuntu0.5
ARG TAR_ORIG_SHA256=9ae57e981c1e73c0eebc2b26c9b0c4497fe310ef1d516ea430efb5470b71f7a8
ARG TAR_DEBIAN_SHA256=bf4a58f9465c635b2534ce5a1c28ac81c3e0fa41c214778abe8f83a7798d04c4
ARG UBUNTU_SNAPSHOT=20261213T000000Z
ARG MUSL_VERSION=1.2.6
ARG MUSL_SHA256=d585fd3b613c66151fc3249e8ed44f77020cb5e6c1e635a616d3f9f82460512a

FROM docker.io/oven/bun:1.4.4-slim@sha256:1846adf22496bd711036aae8be147e57bdebbaea2e5264e3e0b5af1db187d9a4 AS bun

FROM bun AS workspace-manifests
RUN --network=none --mount=type=bind,target=/context \
    cd /context \
    && bun install --frozen-lockfile --ignore-scripts --lockfile-only \
    && bun packages/daemon/docker/workspace-manifests.mjs /context /out

FROM bun AS plugin-runtime-deps
WORKDIR /repo
# hadolint ignore=DL3008
RUN permanent='URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 jq \
    && rm -rf /var/lib/apt/lists/*
COPY package.json bun.lock ./
COPY patches patches
COPY --from=workspace-manifests /out/ ./
COPY packages/proof-editor/proof-sdk-*.tgz packages/proof-editor/
RUN permanent='^error: GET [^ ]+ - (401|403|404|410)$|^error: Integrity check failed for tarball: |^error: lockfile had changes, but lockfile is frozen$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    retry 540 "bun install (root workspace)" env BUN_CONFIG_HTTP_IDLE_TIMEOUT=30 bun install --frozen-lockfile --ignore-scripts
RUN set -eu; \
    biome_pkg="$(bun -e "console.log(require('path').dirname(require.resolve('@biomejs/biome/package.json')))")"; \
    biome_bin="$(bun -e "const p=require('path');console.log(require.resolve('@biomejs/cli-linux-x64/biome',{paths:[p.dirname(require.resolve('@biomejs/biome/package.json'))]}))")"; \
    mkdir -p /out; \
    cp -L "$biome_bin" /out/biome && chmod +x /out/biome; \
    cp -L "$biome_pkg/LICENSE-MIT" /out/biome-LICENSE-MIT; \
    version="$(/out/biome --version)"; echo "biome: $version"; \
    test "$version" = "Version: 2.5.15"

FROM plugin-runtime-deps AS plugin-deps
RUN --mount=type=bind,source=packages/daemon/docker/resolve-playwright-core.mjs,target=/tmp/resolve-playwright-core.mjs \
    set -eu; \
    core="$(bun /tmp/resolve-playwright-core.mjs /repo/packages/dispatch/package.json)"; \
    mkdir -p /out; cp -a "$core" /out/playwright-core; \
    echo "playwright-core: $(jq -r .version /out/playwright-core/package.json) from $core"
WORKDIR /opt/omp-plugins
COPY packages/daemon/docker/omp-plugins/package.json packages/daemon/docker/omp-plugins/bun.lock ./
COPY packages/daemon/docker/omp-plugins/patches patches
RUN permanent='^error: GET [^ ]+ - (401|403|404|410)$|^error: Integrity check failed for tarball: |^error: lockfile had changes, but lockfile is frozen$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    retry 120 "bun install (Oh My Pi plugins)" env BUN_CONFIG_HTTP_IDLE_TIMEOUT=30 bun install --frozen-lockfile --ignore-scripts
WORKDIR /opt/codegraph-cli
COPY packages/daemon/docker/codegraph/package.json packages/daemon/docker/codegraph/bun.lock ./
RUN permanent='^error: GET [^ ]+ - (401|403|404|410)$|^error: Integrity check failed for tarball: |^error: lockfile had changes, but lockfile is frozen$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    mkdir -p /out \
    && retry 480 "bun install (CodeGraph CLI)" env BUN_CONFIG_HTTP_IDLE_TIMEOUT=30 bun install --frozen-lockfile --ignore-scripts \
    && cp -a node_modules/@colbymchenry/codegraph-linux-x64 /out/codegraph \
    && /out/codegraph/bin/codegraph --version \
    && /out/codegraph/node --version > /out/codegraph-node-version

FROM plugin-runtime-deps AS plugin
WORKDIR /repo
COPY packages/contracts packages/contracts
COPY packages/cipher-client packages/cipher-client
COPY packages/envoy-client packages/envoy-client
COPY packages/pi-shared packages/pi-shared
COPY packages/pi-envoy packages/pi-envoy
COPY packages/pi-legion packages/pi-legion
COPY plugins/pi-dispatch plugins/pi-dispatch
COPY skills skills
COPY scripts/pi-plugin-prepack.sh scripts/pi-plugin-prepack.sh
COPY scripts/plugin-skills.ts scripts/plugin-skills.ts
COPY scripts/third-party-notices.ts scripts/third-party-notices.ts
COPY scripts/bundled-dependencies.ts scripts/bundled-dependencies.ts
COPY scripts/daemon-contract.sh scripts/daemon-contract.sh
COPY scripts/codex-skill-transform.ts scripts/codex-skill-transform.ts
RUN bun build --target=bun scripts/codex-skill-transform.ts --outfile /out/codex-skill-transform.js
RUN bun packages/contracts/scripts/gen-api.ts

ARG PI_ENVOY_VERSION
WORKDIR /repo/packages/pi-envoy
RUN jq --arg v "$PI_ENVOY_VERSION" '(if $v != "" then .version = $v else . end) | .omp.extensions = ["dist/envoy.js"]' package.json > tmp.json \
    && mv tmp.json package.json \
    && rm -f ./*.tgz && bun pm pack \
    && mkdir -p /out/pi-envoy \
    && tar xzf ./*.tgz -C /out/pi-envoy --strip-components=1
WORKDIR /repo/packages/pi-legion
ARG PI_LEGION_VERSION
RUN contract="$(bash /repo/scripts/daemon-contract.sh)" \
    && jq --arg v "$PI_LEGION_VERSION" --argjson c "$contract" '(if $v != "" then .version = $v else . end) | .legion.daemonApiVersion = $c | .omp.extensions = ["dist/legion.js"]' package.json > tmp.json \
    && mv tmp.json package.json \
    && rm -f ./*.tgz && bun pm pack \
    && mkdir -p /out/pi-legion \
    && tar xzf ./*.tgz -C /out/pi-legion --strip-components=1
ARG PI_DISPATCH_VERSION
WORKDIR /repo/plugins/pi-dispatch
RUN jq --arg v "$PI_DISPATCH_VERSION" '(if $v != "" then .version = $v else . end) | .omp.extensions = ["dist/extension.js"]' package.json > tmp.json \
    && mv tmp.json package.json \
    && rm -f ./*.tgz && bun pm pack \
    && mkdir -p /out/pi-dispatch \
    && tar xzf ./*.tgz -C /out/pi-dispatch --strip-components=1

COPY .bun-version /repo/.bun-version
COPY bun.lock /repo/bun.lock
COPY packages/claude-envoy /repo/packages/claude-envoy
WORKDIR /repo/packages/claude-envoy
RUN set -eu; \
    bun scripts/build.ts --out /out/claude-envoy; \
    chmod -R go-w /out/claude-envoy; \
    test -f /out/claude-envoy/dist/envoy-channel.js; \
    bun scripts/build.ts --codex-out /out/codex-envoy --dist /out/claude-envoy/dist; \
    test -s /out/claude-envoy/legion/codex-role-server.js; \
    for role in architect planner implementer tester reviewer merger; do \
      for plugin in legion superpowers compound-engineering; do \
        test -f "/out/claude-envoy/legion/roles/$role/$plugin/.claude-plugin/plugin.json"; \
      done; \
    done

FROM docker.io/library/debian:bookworm-slim@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3 AS tools-base
# hadolint ignore=DL3008
RUN permanent='URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 ca-certificates curl openssl unzip \
    && rm -rf /var/lib/apt/lists/*

FROM tools-base AS cgcow-build
# hadolint ignore=DL3008
RUN permanent='URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 gcc libc6-dev \
    && rm -rf /var/lib/apt/lists/*
COPY packages/daemon/docker/codegraph/cgcow/build.sh packages/daemon/docker/codegraph/cgcow/cgcow.c packages/daemon/docker/codegraph/cgcow/preload.cjs /src/
COPY packages/daemon/docker/codegraph/cgcow/vendor/sqlite3.h packages/daemon/docker/codegraph/cgcow/vendor/sqlite3ext.h /src/vendor/
RUN --network=none sh /src/build.sh /out

FROM tools-base AS tools
ARG MISE_VERSION
ARG MISE_SHA256
ARG JJ_TOOL
ARG GH_TOOL
ARG GH_STACK_TOOL
ARG WATCHMAN_TOOL
RUN set -eu; \
    permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|^sha256sum: WARNING: .*computed checksum.* did NOT match$|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
  fetch_url='m=$1; o=$2; u=$3; h=$(mktemp); w=$(curl -sS -L --connect-timeout 15 --max-time "$m" -D "$h" -w "%{http_code} %{http_connect}" -o "$o" "$u"); s=$?; c=${w%% *}; p=${w##* }; if [ "$s" -eq 0 ]; then case $c in 2??) rm -f "$h"; exit 0 ;; esac; elif [ "$s" -eq 56 ] && [ "$c" = 000 ] && [ "$p" -ge 400 ] 2> /dev/null; then c=$p; else rm -f "$h" "$o"; exit "$s"; fi; rm -f "$o"; n=$(grep -n "^HTTP/" "$h" | tail -n 1 | cut -d: -f1); l=$(tail -n +"${n:-1}" "$h" | tr -d "\r"); rm -f "$h"; a=$(printf "%s\n" "$l" | grep -i "^retry-after:" | tail -n 1 | sed "s/^[^:]*: *//; s/ *$//"); z=$(printf "%s\n" "$l" | grep -ic "^x-ratelimit-remaining: *0 *$"); if [ "$c" = 429 ] || { [ "$c" = 403 ] && { [ -n "$a" ] || [ "$z" -gt 0 ]; }; }; then echo "fetch_url: $u answered HTTP $c, a rate limit (Retry-After: ${a:-none})" >&2; case $a in ""|*[!0-9]*) ;; *) sleep "$a" ;; esac; exit 22; fi; echo "curl: (22) The requested URL returned error: $c" >&2; exit 22'; export fetch_url; \
    t=/tmp/mise; mkdir -p "$t"; \
    retry 160 "mise download" sh -c "$fetch_url" sh 150 "$t/mise.tar.gz" \
      "https://github.com/jdx/mise/releases/download/${MISE_VERSION}/mise-${MISE_VERSION}-linux-x64.tar.gz"; \
    printf '%s  %s\n' "$MISE_SHA256" "$t/mise.tar.gz" > "$t/SHA256SUMS"; \
    sha256sum --check --strict "$t/SHA256SUMS"; \
    tar -xzf "$t/mise.tar.gz" -C "$t" --no-same-owner; \
    install -m 0755 "$t/mise/bin/mise" /usr/local/bin/mise; \
    mise --version; \
    rm -rf "$t"
COPY .omp-pin /omp-pin
ARG OMP_SHA256
ARG JJ_SHA256
ARG GH_SHA256
ARG GH_STACK_SHA256
ARG WATCHMAN_SHA256
ARG GITLEAKS_VERSION
ARG GITLEAKS_SHA256
RUN set -eu; \
    permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|^sha256sum: WARNING: .*computed checksum.* did NOT match$|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
  fetch_url='m=$1; o=$2; u=$3; h=$(mktemp); w=$(curl -sS -L --connect-timeout 15 --max-time "$m" -D "$h" -w "%{http_code} %{http_connect}" -o "$o" "$u"); s=$?; c=${w%% *}; p=${w##* }; if [ "$s" -eq 0 ]; then case $c in 2??) rm -f "$h"; exit 0 ;; esac; elif [ "$s" -eq 56 ] && [ "$c" = 000 ] && [ "$p" -ge 400 ] 2> /dev/null; then c=$p; else rm -f "$h" "$o"; exit "$s"; fi; rm -f "$o"; n=$(grep -n "^HTTP/" "$h" | tail -n 1 | cut -d: -f1); l=$(tail -n +"${n:-1}" "$h" | tr -d "\r"); rm -f "$h"; a=$(printf "%s\n" "$l" | grep -i "^retry-after:" | tail -n 1 | sed "s/^[^:]*: *//; s/ *$//"); z=$(printf "%s\n" "$l" | grep -ic "^x-ratelimit-remaining: *0 *$"); if [ "$c" = 429 ] || { [ "$c" = 403 ] && { [ -n "$a" ] || [ "$z" -gt 0 ]; }; }; then echo "fetch_url: $u answered HTTP $c, a rate limit (Retry-After: ${a:-none})" >&2; case $a in ""|*[!0-9]*) ;; *) sleep "$a" ;; esac; exit 22; fi; echo "curl: (22) The requested URL returned error: $c" >&2; exit 22'; export fetch_url; \
    omp_pin="$(cat /omp-pin)"; \
    part() { case "$1" in "" | *[!A-Za-z0-9._-]* | *..*) return 1 ;; esac; }; \
    pinned() { \
      rest=${2#github:}; owner=${rest%%/*}; after=${rest#*/}; repo=${after%@*}; version=${after##*@}; \
      [ "$rest" != "$2" ] && [ "$after" != "$rest" ] && [ "$version" != "$after" ] && \
        part "$owner" && part "$repo" && part "$version" || \
        { echo "tools: $1 is '$2', which is no github:<owner>/<repo>@<version> pin of [A-Za-z0-9._-] parts without '..'" >&2; exit 1; }; \
    }; \
    pinned .omp-pin "$omp_pin"; \
    pinned "ARG JJ_TOOL" "$JJ_TOOL"; \
    pinned "ARG GH_STACK_TOOL" "$GH_STACK_TOOL"; \
    pinned "ARG WATCHMAN_TOOL" "$WATCHMAN_TOOL"; \
    part "${GH_TOOL#gh@}" && [ "${GH_TOOL#gh@}" != "$GH_TOOL" ] || { echo "tools: ARG GH_TOOL is '$GH_TOOL', which is no gh@<version> pin of [A-Za-z0-9._-] without '..'" >&2; exit 1; }; \
    omp_repo="${omp_pin#github:}"; omp_repo="${omp_repo%@*}"; omp_tag="v${omp_pin##*@}"; \
    jj_repo="${JJ_TOOL#github:}"; jj_repo="${jj_repo%@*}"; jj_tag="v${JJ_TOOL##*@}"; \
    gh_version="${GH_TOOL#gh@}"; \
    stack_repo="${GH_STACK_TOOL#github:}"; stack_repo="${stack_repo%@*}"; stack_version="${GH_STACK_TOOL##*@}"; \
    watchman_repo="${WATCHMAN_TOOL#github:}"; watchman_repo="${watchman_repo%@*}"; watchman_tag="v${WATCHMAN_TOOL##*@}"; \
    fetch() { \
      tool=$1; arg=$2; want=$3; url=$4; file=$5; \
      printf '%s\n' "$want" | grep -Eqx '[0-9a-f]{64}' || { echo "tools: $tool: ARG $arg is '$want', which is no 64-hex sha256, so the archive at $url is not fetched" >&2; exit 1; }; \
      retry 310 "$tool download" sh -c "$fetch_url" sh 300 "$file" "$url" || { echo "tools: $tool: the archive did not download from $url (exit $?)" >&2; exit 1; }; \
      got=$(sha256sum "$file"); got=${got%% *}; \
      [ "$got" = "$want" ] || { echo "tools: $tool: the archive from $url has sha256 $got, and ARG $arg pins $want" >&2; exit 1; }; \
      echo "tools: $tool: $url, sha256 $got"; \
    }; \
    asset() { printf 'https://github.com/%s/releases/download/%s/%s' "$1" "$2" "$3"; }; \
    t=/tmp/tools; mkdir -p "$t" /opt/omp /opt/tools; \
    fetch omp OMP_SHA256 "$OMP_SHA256" "$(asset "$omp_repo" "$omp_tag" "omp-${omp_tag}-linux-x64.tar.gz")" "$t/omp.tar.gz"; \
    fetch jj JJ_SHA256 "$JJ_SHA256" "$(asset "$jj_repo" "$jj_tag" "jj-${jj_tag}-x86_64-unknown-linux-musl.tar.gz")" "$t/jj.tar.gz"; \
    fetch gh GH_SHA256 "$GH_SHA256" "$(asset cli/cli "v${gh_version}" "gh_${gh_version}_linux_amd64.tar.gz")" "$t/gh.tar.gz"; \
    fetch gh-stack GH_STACK_SHA256 "$GH_STACK_SHA256" "$(asset "$stack_repo" "v${stack_version}" linux-amd64)" "$t/gh-stack"; \
    fetch watchman WATCHMAN_SHA256 "$WATCHMAN_SHA256" "$(asset "$watchman_repo" "$watchman_tag" "watchman-${watchman_tag}-linux.zip")" "$t/watchman.zip"; \
    fetch gitleaks GITLEAKS_SHA256 "$GITLEAKS_SHA256" "$(asset gitleaks/gitleaks "v${GITLEAKS_VERSION}" "gitleaks_${GITLEAKS_VERSION}_linux_x64.tar.gz")" "$t/gitleaks.tar.gz"; \
    tar -xzf "$t/omp.tar.gz" -C /opt/omp --strip-components=1 --no-same-owner; \
    tar -xzf "$t/jj.tar.gz" -C "$t" --no-same-owner ./jj; \
    tar -xzf "$t/gh.tar.gz" -C "$t" --no-same-owner "gh_${gh_version}_linux_amd64/bin/gh"; \
    unzip -q "$t/watchman.zip" "watchman-${watchman_tag}-linux/bin/watchman" -d "$t"; \
    tar -xzf "$t/gitleaks.tar.gz" -C "$t" --no-same-owner gitleaks LICENSE; \
    install -m 0755 "$t/jj" /opt/tools/jj; \
    install -m 0755 "$t/gh_${gh_version}_linux_amd64/bin/gh" /opt/tools/gh; \
    install -D -m 0755 "$t/gh-stack" /opt/tools/gh-extensions/gh-stack/gh-stack; \
    install -m 0755 "$t/watchman-${watchman_tag}-linux/bin/watchman" /opt/tools/watchman; \
    install -m 0755 "$t/gitleaks" /opt/tools/gitleaks; \
    install -m 0644 "$t/LICENSE" /opt/tools/gitleaks-LICENSE; \
    rm -rf "$t"; \
    /opt/omp/bin/omp --version; /opt/tools/jj --version; /opt/tools/gh --version; \
    stack="$(/opt/tools/gh-extensions/gh-stack/gh-stack --version)"; echo "tools: gh-stack: $stack"; \
    [ "$stack" = "gh stack version ${stack_version}" ] || { echo "tools: gh-stack: the binary says '$stack', and ARG GH_STACK_TOOL pins ${stack_version}" >&2; exit 1; }

FROM tools-base AS codex
ARG TARGETARCH
RUN --mount=type=bind,source=.codex-pin,target=/tmp/codex-pin \
    --mount=type=bind,source=bazel/tools/tools.MODULE.bazel,target=/tmp/codex-tools.MODULE.bazel \
    --mount=type=bind,source=packages/daemon/docker/install-codex.sh,target=/tmp/codex/packages/daemon/docker/install-codex.sh \
    --mount=type=bind,source=.github/scripts/ci-retry.sh,target=/tmp/codex/.github/scripts/ci-retry.sh \
    sh /tmp/codex/packages/daemon/docker/install-codex.sh /tmp/codex-pin "$TARGETARCH" /out/codex /tmp/codex-tools.MODULE.bazel

FROM tools AS bazel
ARG BAZELISK_VERSION
ARG BAZELISK_SHA256
ARG BAZEL_VERSION
ARG BAZEL_SHA256
RUN set -eu; \
    permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|^sha256sum: WARNING: .*computed checksum.* did NOT match$|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
  fetch_url='m=$1; o=$2; u=$3; h=$(mktemp); w=$(curl -sS -L --connect-timeout 15 --max-time "$m" -D "$h" -w "%{http_code} %{http_connect}" -o "$o" "$u"); s=$?; c=${w%% *}; p=${w##* }; if [ "$s" -eq 0 ]; then case $c in 2??) rm -f "$h"; exit 0 ;; esac; elif [ "$s" -eq 56 ] && [ "$c" = 000 ] && [ "$p" -ge 400 ] 2> /dev/null; then c=$p; else rm -f "$h" "$o"; exit "$s"; fi; rm -f "$o"; n=$(grep -n "^HTTP/" "$h" | tail -n 1 | cut -d: -f1); l=$(tail -n +"${n:-1}" "$h" | tr -d "\r"); rm -f "$h"; a=$(printf "%s\n" "$l" | grep -i "^retry-after:" | tail -n 1 | sed "s/^[^:]*: *//; s/ *$//"); z=$(printf "%s\n" "$l" | grep -ic "^x-ratelimit-remaining: *0 *$"); if [ "$c" = 429 ] || { [ "$c" = 403 ] && { [ -n "$a" ] || [ "$z" -gt 0 ]; }; }; then echo "fetch_url: $u answered HTTP $c, a rate limit (Retry-After: ${a:-none})" >&2; case $a in ""|*[!0-9]*) ;; *) sleep "$a" ;; esac; exit 22; fi; echo "curl: (22) The requested URL returned error: $c" >&2; exit 22'; export fetch_url; \
    t=/tmp/bazel; mkdir -p "$t"; \
    retry 70 "bazelisk download" sh -c "$fetch_url" sh 60 "$t/bazelisk" \
      "https://github.com/bazelbuild/bazelisk/releases/download/v${BAZELISK_VERSION}/bazelisk-linux-amd64"; \
    retry 190 "bazel download" sh -c "$fetch_url" sh 180 "$t/bazel" \
      "https://github.com/bazelbuild/bazel/releases/download/${BAZEL_VERSION}/bazel-${BAZEL_VERSION}-linux-x86_64"; \
    printf '%s  %s\n' "$BAZELISK_SHA256" "$t/bazelisk" "$BAZEL_SHA256" "$t/bazel" > "$t/SHA256SUMS"; \
    sha256sum --check --strict "$t/SHA256SUMS"; \
    home=/out/bazelisk; \
    install -D -m 0755 "$t/bazelisk" /out/bin/bazelisk; \
    install -D -m 0755 "$t/bazel" "$home/downloads/sha256/${BAZEL_SHA256}/bin/bazel"; \
    install -d -m 0755 "$home/downloads/metadata/bazelbuild"; \
    printf '%s' "$BAZEL_SHA256" > "$home/downloads/metadata/bazelbuild/bazel-${BAZEL_VERSION}-linux-x86_64"; \
    printf 'BAZELISK_HOME=/opt/bazelisk\n' > /out/bazeliskrc; \
    rm -rf "$t"

FROM docker.io/library/golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS go-base
WORKDIR /src

ENV GOPROXY=https://proxy.golang.org|direct
# hadolint ignore=DL3018
RUN permanent='^(WARNING: fetching [^ ]+|ERROR: [^ ]+): HTTP (401|403|404|410): '; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    retry 420 "apk add" apk add --no-cache git

FROM go-base AS go-licenses
COPY scripts/go-third-party-notices.sh /usr/local/bin/
COPY tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum /usr/local/tools/pinned/go-licenses/
RUN permanent='^go: .*: (404 Not Found|410 Gone)$|^go: .*: (invalid version: |reading [^ ]+ at revision [^ ]+: )unknown revision [^ ]+$|^(go: )?([^ ]+: )?verifying [^ ]+: checksum mismatch$|^SECURITY ERROR$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    retry 600 "go-licenses install" go-third-party-notices.sh --install

FROM go-base AS gopls
ARG GOPLS_VERSION
RUN permanent='^go: .*: (404 Not Found|410 Gone)$|^go: .*: (invalid version: |reading [^ ]+ at revision [^ ]+: )unknown revision [^ ]+$|^(go: )?([^ ]+: )?verifying [^ ]+: checksum mismatch$|^SECURITY ERROR$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    retry 600 "gopls install" env CGO_ENABLED=0 GOBIN=/out go install "golang.org/x/tools/gopls@v${GOPLS_VERSION}"

FROM go-base AS go-modules
ENV GOMODCACHE=/gomodcache
COPY go.work go.work.sum ./
COPY dispatch/internal/go.mod dispatch/internal/go.sum dispatch/internal/
COPY packages/atefake/go.mod packages/atefake/go.sum packages/atefake/
COPY packages/daemon/go.mod packages/daemon/go.sum packages/daemon/
COPY packages/envoy/go.mod packages/envoy/go.sum packages/envoy/
COPY packages/daemon/stockgit/go.mod packages/daemon/stockgit/
COPY tools/go.mod tools/go.sum tools/
RUN go work edit -dropuse=./packages/envoy/infra
RUN permanent='^go: .*: (404 Not Found|410 Gone)$|^go: .*: (invalid version: |reading [^ ]+ at revision [^ ]+: )unknown revision [^ ]+$|^(go: )?([^ ]+: )?verifying [^ ]+: checksum mismatch$|^SECURITY ERROR$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    retry 900 "go mod download" go mod download \
    && find /gomodcache/cache/download \( -path '*/@v/list' -o -name '@latest' \) -delete \
    && rm -rf /gomodcache/cache/download/sumdb

FROM go-modules AS go-tools
RUN CGO_ENABLED=0 GOPROXY=off GOSUMDB=off go -C /src/tools build -o /out/ \
    github.com/bazelbuild/buildtools/buildozer github.com/bazelbuild/buildtools/buildifier

FROM go-modules AS go-source
COPY dispatch dispatch
COPY packages/daemon packages/daemon
COPY packages/envoy packages/envoy
COPY tools tools
WORKDIR /src/packages/daemon

FROM go-source AS go-notices
COPY scripts/go-third-party-notices.sh /usr/local/bin/
COPY tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum /usr/local/tools/pinned/go-licenses/
COPY --from=go-licenses /root/.cache/legion /root/.cache/legion
RUN mkdir -p /out \
    && CGO_ENABLED=0 go-third-party-notices.sh /out/go-notices-legion ./cmd/legion ./cmd/legiond \
    && CGO_ENABLED=0 go-third-party-notices.sh /out/go-notices-legion-harness ./cmd/legion-harness \
    && CGO_ENABLED=0 go-third-party-notices.sh /out/go-notices-legion-toolwrap ./cmd/legion-toolwrap \
    && (cd /src/packages/envoy \
      && CGO_ENABLED=0 go-third-party-notices.sh /out/go-notices-agent-secrets ./cmd/cipher \
      && CGO_ENABLED=0 go-third-party-notices.sh /out/go-notices-envoy ./cmd/envoy ./cmd/envoy-agent) \
    && (cd /src/tools \
      && CGO_ENABLED=0 go-third-party-notices.sh /out/go-notices-legion-carry ./moves/cmd/legion-carry \
        github.com/bazelbuild/buildtools/buildozer github.com/bazelbuild/buildtools/buildifier)

FROM go-source AS go
ARG LEGION_REVISION
ARG LEGION_CONTRACT_ORDER
ARG PI_LEGION_VERSION
ARG PI_ENVOY_VERSION
ARG LEGION_GO_TAGS=
RUN test -n "$LEGION_REVISION" \
    && test -n "$LEGION_CONTRACT_ORDER" \
    && ldflags="-X main.revision=${LEGION_REVISION} -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=${LEGION_CONTRACT_ORDER}" \
    && if [ -n "$PI_LEGION_VERSION" ] && [ -n "$PI_ENVOY_VERSION" ]; then ldflags="$ldflags -X main.piLegionVersion=${PI_LEGION_VERSION} -X main.piEnvoyVersion=${PI_ENVOY_VERSION}"; fi \
    && daemon_flags="-X github.com/sjawhar/legion/daemon/internal/app.revision=${LEGION_REVISION} -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=${LEGION_CONTRACT_ORDER}" \
    && if [ -n "$PI_LEGION_VERSION" ] && [ -n "$PI_ENVOY_VERSION" ]; then daemon_flags="$daemon_flags -X github.com/sjawhar/legion/daemon/internal/app.piLegionVersion=${PI_LEGION_VERSION} -X github.com/sjawhar/legion/daemon/internal/app.piEnvoyVersion=${PI_ENVOY_VERSION}"; fi \
    && CGO_ENABLED=0 go build -tags "$LEGION_GO_TAGS" -ldflags "$ldflags" -o /out/legion ./cmd/legion \
    && CGO_ENABLED=0 go build -tags "$LEGION_GO_TAGS" -ldflags "$daemon_flags" -o /out/legiond ./cmd/legiond \
    && CGO_ENABLED=0 go build -ldflags "-X main.revision=${LEGION_REVISION}" -o /out/legion-harness ./cmd/legion-harness \
    && CGO_ENABLED=0 go build -o /out/legion-toolwrap ./cmd/legion-toolwrap \
    && CGO_ENABLED=0 go -C /src/packages/envoy build -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_REVISION}" -o /out/agent-secrets ./cmd/cipher \
    && CGO_ENABLED=0 go -C /src/packages/envoy build -o /out/envoy ./cmd/envoy \
    && CGO_ENABLED=0 go -C /src/packages/envoy build -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_REVISION}" -o /out/envoy-agent ./cmd/envoy-agent \
    && CGO_ENABLED=0 go -C /src/tools build -o /out/legion-carry ./moves/cmd/legion-carry

FROM docker.io/library/debian:trixie-slim@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4 AS toolchain
ARG UV_VERSION
ARG UV_SHA256
ARG NODE_VERSION
ARG NODE_SHA256
ARG AWS_CLI_VERSION
ARG AWS_CLI_SHA256
ARG KUBECTL_VERSION
ARG KUBECTL_SHA256
ARG YQ_VERSION
ARG YQ_SHA256
ARG GO_VERSION
ARG GO_SHA256
# hadolint ignore=DL3008
RUN permanent='URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 ca-certificates curl unzip xz-utils \
    && rm -rf /var/lib/apt/lists/*
COPY packages/daemon/docker/language-servers/package.json packages/daemon/docker/language-servers/package-lock.json /opt/language-servers/
COPY packages/daemon/docker/claude-code-acp/package.json packages/daemon/docker/claude-code-acp/package-lock.json /opt/claude-code-acp/
COPY packages/daemon/docker/codex-acp/package.json packages/daemon/docker/codex-acp/package-lock.json /opt/codex-acp/
RUN --mount=type=bind,source=packages/daemon/docker/change-acp-adapter.sh,target=/tmp/change-acp-adapter.sh \
    set -eu; \
    permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|^sha256sum: WARNING: .*computed checksum.* did NOT match$|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)|^npm (ERR!|error) code (E401|E403|E404|E410|EINTEGRITY)$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
  fetch_url='m=$1; o=$2; u=$3; h=$(mktemp); w=$(curl -sS -L --connect-timeout 15 --max-time "$m" -D "$h" -w "%{http_code} %{http_connect}" -o "$o" "$u"); s=$?; c=${w%% *}; p=${w##* }; if [ "$s" -eq 0 ]; then case $c in 2??) rm -f "$h"; exit 0 ;; esac; elif [ "$s" -eq 56 ] && [ "$c" = 000 ] && [ "$p" -ge 400 ] 2> /dev/null; then c=$p; else rm -f "$h" "$o"; exit "$s"; fi; rm -f "$o"; n=$(grep -n "^HTTP/" "$h" | tail -n 1 | cut -d: -f1); l=$(tail -n +"${n:-1}" "$h" | tr -d "\r"); rm -f "$h"; a=$(printf "%s\n" "$l" | grep -i "^retry-after:" | tail -n 1 | sed "s/^[^:]*: *//; s/ *$//"); z=$(printf "%s\n" "$l" | grep -ic "^x-ratelimit-remaining: *0 *$"); if [ "$c" = 429 ] || { [ "$c" = 403 ] && { [ -n "$a" ] || [ "$z" -gt 0 ]; }; }; then echo "fetch_url: $u answered HTTP $c, a rate limit (Retry-After: ${a:-none})" >&2; case $a in ""|*[!0-9]*) ;; *) sleep "$a" ;; esac; exit 22; fi; echo "curl: (22) The requested URL returned error: $c" >&2; exit 22'; export fetch_url; \
    t=/tmp/toolchain; mkdir -p "$t" /out/bin /opt/node; \
    retry 160 "uv download" sh -c "$fetch_url" sh 150 "$t/uv.tar.gz" \
      "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-x86_64-unknown-linux-gnu.tar.gz"; \
    retry 160 "node download" sh -c "$fetch_url" sh 150 "$t/node.tar.xz" "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-x64.tar.xz"; \
    retry 190 "awscli download" sh -c "$fetch_url" sh 180 "$t/awscli.zip" "https://awscli.amazonaws.com/awscli-exe-linux-x86_64-${AWS_CLI_VERSION}.zip"; \
    retry 190 "go download" sh -c "$fetch_url" sh 180 "$t/go.tar.gz" "https://go.dev/dl/go${GO_VERSION}.linux-amd64.tar.gz"; \
    retry 190 "kubectl download" sh -c "$fetch_url" sh 180 "$t/kubectl" "https://dl.k8s.io/release/v${KUBECTL_VERSION}/bin/linux/amd64/kubectl"; \
    retry 160 "yq download" sh -c "$fetch_url" sh 150 "$t/yq" \
      "https://github.com/mikefarah/yq/releases/download/v${YQ_VERSION}/yq_linux_amd64"; \
    printf '%s  %s\n' "$UV_SHA256" "$t/uv.tar.gz" "$NODE_SHA256" "$t/node.tar.xz" \
      "$AWS_CLI_SHA256" "$t/awscli.zip" "$GO_SHA256" "$t/go.tar.gz" \
      "$KUBECTL_SHA256" "$t/kubectl" "$YQ_SHA256" "$t/yq" > "$t/SHA256SUMS"; \
    sha256sum --check --strict "$t/SHA256SUMS"; \
    tar -xzf "$t/uv.tar.gz" -C /out/bin --strip-components=1 --no-same-owner \
      uv-x86_64-unknown-linux-gnu/uv uv-x86_64-unknown-linux-gnu/uvx; \
    install -m 0755 "$t/kubectl" /out/bin/kubectl; \
    install -m 0755 "$t/yq" /out/bin/yq; \
    tar -xJf "$t/node.tar.xz" -C /opt/node --strip-components=1 --no-same-owner; \
    for tool in node npm npx corepack; do ln -s "/opt/node/bin/$tool" "/out/bin/$tool"; done; \
    for shim in pnpm pnpx yarn yarnpkg; do \
      ln -s "/opt/node/lib/node_modules/corepack/dist/$shim.js" "/out/bin/$shim"; \
    done; \
    (cd /opt/language-servers && export PATH="/opt/node/bin:$PATH" \
      && retry 300 "npm ci (language servers)" npm ci --ignore-scripts --omit=dev --no-audit --no-fund); \
    for adapter in claude-code-acp codex-acp; do \
      (cd "/opt/$adapter" && export PATH="/opt/node/bin:$PATH" \
        && retry 300 "npm ci ($adapter)" npm ci --ignore-scripts --omit=dev --omit=optional --no-audit --no-fund); \
    done; \
    test -s /opt/claude-code-acp/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js; \
    test -s /opt/codex-acp/node_modules/@agentclientprotocol/codex-acp/dist/index.js; \
    for adapter in claude-code-acp codex-acp; do sh /tmp/change-acp-adapter.sh "/opt/$adapter"; done; \
    for tool in typescript-language-server tsc tsserver pyright pyright-langserver; do \
      ln -s "/opt/language-servers/node_modules/.bin/$tool" "/out/bin/$tool"; \
    done; \
    tar -xzf "$t/go.tar.gz" -C /opt --no-same-owner; \
    printf 'CGO_ENABLED=0\n' >> /opt/go/go.env; \
    goproxy='GOPROXY=file:///home/legion/go/pkg/mod/cache/download|https://proxy.golang.org|direct'; \
    sed -i "s#^GOPROXY=.*#$goproxy#" /opt/go/go.env; \
    grep -qxF "$goproxy" /opt/go/go.env; \
    for tool in go gofmt; do ln -s "/opt/go/bin/$tool" "/out/bin/$tool"; done; \
    unzip -q "$t/awscli.zip" -d "$t"; \
    "$t/aws/install" --install-dir /opt/aws-cli --bin-dir /out/bin; \
    mkdir -p /out/licenses; \
    cp "$t/aws/THIRD_PARTY_LICENSES" /out/licenses/aws-cli-THIRD_PARTY_LICENSES; \
    rm -rf "$t"
ARG GCLOUD_VERSION
ARG GCLOUD_SHA256
RUN set -eu; \
    permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|^sha256sum: WARNING: .*computed checksum.* did NOT match$|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)|^DEBUG: https://dl\.google\.com:443 "GET /dl/cloudsdk/channels/rapid/components-2\.json HTTP/1\.1" (401|403|404|410) [0-9]+$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
  fetch_url='m=$1; o=$2; u=$3; h=$(mktemp); w=$(curl -sS -L --connect-timeout 15 --max-time "$m" -D "$h" -w "%{http_code} %{http_connect}" -o "$o" "$u"); s=$?; c=${w%% *}; p=${w##* }; if [ "$s" -eq 0 ]; then case $c in 2??) rm -f "$h"; exit 0 ;; esac; elif [ "$s" -eq 56 ] && [ "$c" = 000 ] && [ "$p" -ge 400 ] 2> /dev/null; then c=$p; else rm -f "$h" "$o"; exit "$s"; fi; rm -f "$o"; n=$(grep -n "^HTTP/" "$h" | tail -n 1 | cut -d: -f1); l=$(tail -n +"${n:-1}" "$h" | tr -d "\r"); rm -f "$h"; a=$(printf "%s\n" "$l" | grep -i "^retry-after:" | tail -n 1 | sed "s/^[^:]*: *//; s/ *$//"); z=$(printf "%s\n" "$l" | grep -ic "^x-ratelimit-remaining: *0 *$"); if [ "$c" = 429 ] || { [ "$c" = 403 ] && { [ -n "$a" ] || [ "$z" -gt 0 ]; }; }; then echo "fetch_url: $u answered HTTP $c, a rate limit (Retry-After: ${a:-none})" >&2; case $a in ""|*[!0-9]*) ;; *) sleep "$a" ;; esac; exit 22; fi; echo "curl: (22) The requested URL returned error: $c" >&2; exit 22'; export fetch_url; \
    t=/tmp/gcloud; mkdir -p "$t"; export CLOUDSDK_CONFIG="$t/config"; \
    retry 190 "gcloud download" sh -c "$fetch_url" sh 180 "$t/sdk.tar.gz" \
      "https://dl.google.com/dl/cloudsdk/channels/rapid/downloads/google-cloud-cli-${GCLOUD_VERSION}-linux-x86_64.tar.gz"; \
    printf '%s  %s\n' "$GCLOUD_SHA256" "$t/sdk.tar.gz" > "$t/SHA256SUMS"; \
    sha256sum --check --strict "$t/SHA256SUMS"; \
    tar -xzf "$t/sdk.tar.gz" -C /opt --no-same-owner; \
    retry 120 "google cloud sdk install.sh" env CLOUDSDK_CORE_VERBOSITY=debug /opt/google-cloud-sdk/install.sh \
      --quiet --usage-reporting false --path-update false --command-completion false; \
    /opt/google-cloud-sdk/bin/gcloud config set --installation component_manager/disable_update_check true; \
    /opt/google-cloud-sdk/bin/gcloud config set --installation core/custom_ca_certs_file /etc/ssl/certs/ca-certificates.crt; \
    sdkpython=/opt/google-cloud-sdk/platform/bundledpythonunix/bin/python3; \
    "$sdkpython" -m compileall -q -j0 -x '/python2/|/lib/third_party/yaml/|/third_party/gflags/|/generated_clients/' \
      /opt/google-cloud-sdk/lib /opt/google-cloud-sdk/platform/bq; \
    "$sdkpython" -m compileall -q -j0 /opt/google-cloud-sdk/lib/googlecloudsdk/generated_clients/apis/compute/v1; \
    rm -rf /opt/google-cloud-sdk/.install/.backup "$t"; \
    ln -s /opt/google-cloud-sdk/bin/gcloud /opt/google-cloud-sdk/bin/bq /out/bin/; \
    cp /opt/google-cloud-sdk/LICENSE /out/licenses/google-cloud-sdk-LICENSE; \
    cp /opt/google-cloud-sdk/platform/bundledpythonunix/lib/python3.*/LICENSE.txt /out/licenses/google-cloud-sdk-python-LICENSE.txt
ARG GKE_AUTH_PLUGIN_SDK_VERSION
ARG GKE_AUTH_PLUGIN_ARCHIVE
ARG GKE_AUTH_PLUGIN_SHA256
ARG CLOUD_PROVIDER_GCP_COMMIT
RUN set -eu; \
    permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|^sha256sum: WARNING: .*computed checksum.* did NOT match$|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
  fetch_url='m=$1; o=$2; u=$3; h=$(mktemp); w=$(curl -sS -L --connect-timeout 15 --max-time "$m" -D "$h" -w "%{http_code} %{http_connect}" -o "$o" "$u"); s=$?; c=${w%% *}; p=${w##* }; if [ "$s" -eq 0 ]; then case $c in 2??) rm -f "$h"; exit 0 ;; esac; elif [ "$s" -eq 56 ] && [ "$c" = 000 ] && [ "$p" -ge 400 ] 2> /dev/null; then c=$p; else rm -f "$h" "$o"; exit "$s"; fi; rm -f "$o"; n=$(grep -n "^HTTP/" "$h" | tail -n 1 | cut -d: -f1); l=$(tail -n +"${n:-1}" "$h" | tr -d "\r"); rm -f "$h"; a=$(printf "%s\n" "$l" | grep -i "^retry-after:" | tail -n 1 | sed "s/^[^:]*: *//; s/ *$//"); z=$(printf "%s\n" "$l" | grep -ic "^x-ratelimit-remaining: *0 *$"); if [ "$c" = 429 ] || { [ "$c" = 403 ] && { [ -n "$a" ] || [ "$z" -gt 0 ]; }; }; then echo "fetch_url: $u answered HTTP $c, a rate limit (Retry-After: ${a:-none})" >&2; case $a in ""|*[!0-9]*) ;; *) sleep "$a" ;; esac; exit 22; fi; echo "curl: (22) The requested URL returned error: $c" >&2; exit 22'; export fetch_url; \
    test "$(cat /opt/google-cloud-sdk/VERSION)" = "$GKE_AUTH_PLUGIN_SDK_VERSION"; \
    t="$(mktemp -d)"; \
    retry 70 "gke-gcloud-auth-plugin download" sh -c "$fetch_url" sh 60 "$t/plugin.tar.gz" \
      "https://dl.google.com/dl/cloudsdk/channels/rapid/components/${GKE_AUTH_PLUGIN_ARCHIVE}"; \
    printf '%s  %s\n' "$GKE_AUTH_PLUGIN_SHA256" "$t/plugin.tar.gz" | sha256sum --check --strict; \
    tar -xzf "$t/plugin.tar.gz" -C /opt/google-cloud-sdk --no-same-owner bin/gke-gcloud-auth-plugin; \
    /opt/google-cloud-sdk/bin/gke-gcloud-auth-plugin --version | grep -F -- "-g$(printf %.9s "$CLOUD_PROVIDER_GCP_COMMIT")"; \
    ln -s /opt/google-cloud-sdk/bin/gke-gcloud-auth-plugin /out/bin/; \
    rm -rf "$t"
ARG AZURE_CLI_PYTHON_VERSION
RUN --mount=type=bind,source=packages/daemon/docker/azure-cli/requirements.txt,target=/tmp/azure-cli/requirements.txt \
    set -eu; \
    permanent='^  cause: (HTTP status client error \((401|403|404|410) [^)]*\) for url \(|Because [^ ]+ was not found in the package registry)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    py="python${AZURE_CLI_PYTHON_VERSION%.*}"; \
    scratch="$(mktemp -d)"; export HOME="$scratch" UV_CACHE_DIR="$scratch/uv-cache"; \
    retry 120 "cpython ${AZURE_CLI_PYTHON_VERSION} download" env UV_PYTHON_INSTALL_DIR=/opt/azure-cli/python \
      /out/bin/uv venv --clear --python "cpython-${AZURE_CLI_PYTHON_VERSION}-linux-x86_64-gnu" /opt/azure-cli/env; \
    retry 300 "azure-cli wheels" /out/bin/uv pip install --python /opt/azure-cli/env/bin/python --require-hashes --only-binary :all: --no-deps \
      --compile-bytecode --no-cache -r /tmp/azure-cli/requirements.txt; \
    rm -rf /opt/azure-cli/python/.lock /opt/azure-cli/python/.temp /opt/azure-cli/python/.gitignore "$scratch"; \
    chmod -R a+rX,go-w /opt/azure-cli; \
    ln -s /opt/azure-cli/bin/az /out/bin/az; \
    cp /opt/azure-cli/env/lib/"$py"/site-packages/azure_cli-*.dist-info/licenses/LICENSE.txt /out/licenses/azure-cli-LICENSE.txt; \
    cp /opt/azure-cli/python/cpython-"${AZURE_CLI_PYTHON_VERSION}"-linux-x86_64-gnu/lib/"$py"/LICENSE.txt /out/licenses/azure-cli-python-LICENSE.txt
COPY --chmod=0755 packages/daemon/docker/azure-cli/az /opt/azure-cli/bin/az
ARG AGENT_BROWSER_VERSION
ARG AGENT_BROWSER_SHA256
ARG AGENT_BROWSER_PACKAGE_SHA512
RUN set -eu; \
    permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|^sha256sum: WARNING: .*computed checksum.* did NOT match$|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
  fetch_url='m=$1; o=$2; u=$3; h=$(mktemp); w=$(curl -sS -L --connect-timeout 15 --max-time "$m" -D "$h" -w "%{http_code} %{http_connect}" -o "$o" "$u"); s=$?; c=${w%% *}; p=${w##* }; if [ "$s" -eq 0 ]; then case $c in 2??) rm -f "$h"; exit 0 ;; esac; elif [ "$s" -eq 56 ] && [ "$c" = 000 ] && [ "$p" -ge 400 ] 2> /dev/null; then c=$p; else rm -f "$h" "$o"; exit "$s"; fi; rm -f "$o"; n=$(grep -n "^HTTP/" "$h" | tail -n 1 | cut -d: -f1); l=$(tail -n +"${n:-1}" "$h" | tr -d "\r"); rm -f "$h"; a=$(printf "%s\n" "$l" | grep -i "^retry-after:" | tail -n 1 | sed "s/^[^:]*: *//; s/ *$//"); z=$(printf "%s\n" "$l" | grep -ic "^x-ratelimit-remaining: *0 *$"); if [ "$c" = 429 ] || { [ "$c" = 403 ] && { [ -n "$a" ] || [ "$z" -gt 0 ]; }; }; then echo "fetch_url: $u answered HTTP $c, a rate limit (Retry-After: ${a:-none})" >&2; case $a in ""|*[!0-9]*) ;; *) sleep "$a" ;; esac; exit 22; fi; echo "curl: (22) The requested URL returned error: $c" >&2; exit 22'; export fetch_url; \
    t=/tmp/agent-browser; mkdir -p "$t" /opt/agent-browser/bin; \
    retry 160 "agent-browser download" sh -c "$fetch_url" sh 150 "$t/agent-browser" \
      "https://github.com/vercel-labs/agent-browser/releases/download/v${AGENT_BROWSER_VERSION}/agent-browser-linux-x64"; \
    retry 70 "agent-browser package download" sh -c "$fetch_url" sh 60 "$t/package.tgz" \
      "https://registry.npmjs.org/agent-browser/-/agent-browser-${AGENT_BROWSER_VERSION}.tgz"; \
    printf '%s  %s\n' "$AGENT_BROWSER_SHA256" "$t/agent-browser" > "$t/SHA256SUMS"; \
    sha256sum --check --strict "$t/SHA256SUMS"; \
    printf '%s  %s\n' "$AGENT_BROWSER_PACKAGE_SHA512" "$t/package.tgz" > "$t/SHA512SUMS"; \
    sha512sum --check --strict "$t/SHA512SUMS"; \
    a11y=package/cli/src/native/a11y; \
    tar -xzf "$t/package.tgz" -C "$t" --no-same-owner package/LICENSE package/skill-data package/skills \
      "$a11y/LICENSE-axe-core.txt" "$a11y/LICENSE-axe-core-THIRD-PARTY.txt"; \
    install -m 0755 "$t/agent-browser" /opt/agent-browser/bin/agent-browser-linux-x64; \
    mv "$t/package/LICENSE" "$t/package/skill-data" "$t/package/skills" /opt/agent-browser/; \
    test -s /opt/agent-browser/skill-data/core/SKILL.md; \
    chmod -R a+rX,go-w /opt/agent-browser; \
    ln -s /opt/agent-browser/bin/agent-browser /out/bin/agent-browser; \
    cp "$t/$a11y/LICENSE-axe-core.txt" /out/licenses/agent-browser-LICENSE-axe-core.txt; \
    cp "$t/$a11y/LICENSE-axe-core-THIRD-PARTY.txt" /out/licenses/agent-browser-LICENSE-axe-core-THIRD-PARTY.txt; \
    rm -rf "$t"
COPY --chmod=0755 packages/daemon/docker/agent-browser/agent-browser /opt/agent-browser/bin/agent-browser
ARG CHROMIUM_VERSION
ARG CHROMIUM_SHA256
RUN mkdir -p /opt/chromium-launcher/bin \
    && printf 'CHROMIUM_VERSION=%s\nCHROMIUM_SHA256=%s\n' "$CHROMIUM_VERSION" "$CHROMIUM_SHA256" > /opt/chromium-launcher/pin \
    && chmod 0444 /opt/chromium-launcher/pin \
    && ln -s /opt/chromium-launcher/bin/chromium /out/bin/chromium
COPY --chmod=0755 packages/daemon/docker/chromium/chromium packages/daemon/docker/chromium/chromium-install /opt/chromium-launcher/bin/

FROM docker.io/library/debian:trixie-slim@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4 AS textsearch-build
ARG PGDG_KEY_SHA256
ARG PG_TEXTSEARCH_COMMIT=fa142d049d08eac45a263f5abc250c8877ae076e
# hadolint ignore=DL3008
RUN permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|^sha256sum: WARNING: .*computed checksum.* did NOT match$|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
  fetch_url='m=$1; o=$2; u=$3; h=$(mktemp); w=$(curl -sS -L --connect-timeout 15 --max-time "$m" -D "$h" -w "%{http_code} %{http_connect}" -o "$o" "$u"); s=$?; c=${w%% *}; p=${w##* }; if [ "$s" -eq 0 ]; then case $c in 2??) rm -f "$h"; exit 0 ;; esac; elif [ "$s" -eq 56 ] && [ "$c" = 000 ] && [ "$p" -ge 400 ] 2> /dev/null; then c=$p; else rm -f "$h" "$o"; exit "$s"; fi; rm -f "$o"; n=$(grep -n "^HTTP/" "$h" | tail -n 1 | cut -d: -f1); l=$(tail -n +"${n:-1}" "$h" | tr -d "\r"); rm -f "$h"; a=$(printf "%s\n" "$l" | grep -i "^retry-after:" | tail -n 1 | sed "s/^[^:]*: *//; s/ *$//"); z=$(printf "%s\n" "$l" | grep -ic "^x-ratelimit-remaining: *0 *$"); if [ "$c" = 429 ] || { [ "$c" = 403 ] && { [ -n "$a" ] || [ "$z" -gt 0 ]; }; }; then echo "fetch_url: $u answered HTTP $c, a rate limit (Retry-After: ${a:-none})" >&2; case $a in ""|*[!0-9]*) ;; *) sleep "$a" ;; esac; exit 22; fi; echo "curl: (22) The requested URL returned error: $c" >&2; exit 22'; export fetch_url; \
    install -d -m 0755 /etc/apt/keyrings \
    && retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 ca-certificates curl \
    && retry 70 "the pgdg key download" sh -c "$fetch_url" sh 60 /etc/apt/keyrings/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc \
    && printf '%s  %s\n' "$PGDG_KEY_SHA256" /etc/apt/keyrings/pgdg.asc > /tmp/pgdg-key.sha256 \
    && sha256sum --check --strict /tmp/pgdg-key.sha256 \
    && rm -f /tmp/pgdg-key.sha256 \
    && echo 'deb [signed-by=/etc/apt/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt trixie-pgdg main' \
      > /etc/apt/sources.list.d/pgdg.list \
    && printf '%s\n' 'Package: *' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 100' '' \
      'Package: postgresql* libpq5 libpq-dev' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 600' \
      > /etc/apt/preferences.d/pgdg \
    && retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 \
    && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 build-essential postgresql-server-dev-18 git \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /src/pg_textsearch
RUN permanent='^fatal: repository [^ ]+ not found$|^fatal: unable to access [^ ]+: The requested URL returned error: (401|403|404|410)$|^fatal: (Authentication failed for|could not read (Username|Password) for) |^fatal: remote error: upload-pack: not our ref [0-9a-f]+$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    git init \
    && retry 60 "pg_textsearch source" git fetch --depth 1 https://github.com/timescale/pg_textsearch.git "$PG_TEXTSEARCH_COMMIT" \
    && git checkout --detach FETCH_HEAD \
    && make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no \
    && make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no install DESTDIR=/install

FROM docker.io/library/alpine:3.24.4@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf AS tar
# hadolint ignore=DL3018
RUN permanent='^(WARNING: fetching [^ ]+|ERROR: [^ ]+): HTTP (401|403|404|410): '; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    retry 420 "apk add" apk add --no-cache \
      acl acl-dev acl-doc acl-static attr autoconf automake binutils bison build-base \
      ca-certificates coreutils curl diffutils file findutils fortify-headers gettext-dev linux-headers \
      lzip patch xz zstd
RUN adduser -D -u 1000 builder \
    && install -d -m 0755 -o 1000 -g 1000 /out /out/licenses /src
ARG MUSL_VERSION
ARG MUSL_SHA256
RUN set -eu; \
    permanent='^tar: .*: every address gave an answer no retry changes$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
  fetch_url='m=$1; o=$2; u=$3; h=$(mktemp); w=$(curl -sS -L --connect-timeout 15 --max-time "$m" -D "$h" -w "%{http_code} %{http_connect}" -o "$o" "$u"); s=$?; c=${w%% *}; p=${w##* }; if [ "$s" -eq 0 ]; then case $c in 2??) rm -f "$h"; exit 0 ;; esac; elif [ "$s" -eq 56 ] && [ "$c" = 000 ] && [ "$p" -ge 400 ] 2> /dev/null; then c=$p; else rm -f "$h" "$o"; exit "$s"; fi; rm -f "$o"; n=$(grep -n "^HTTP/" "$h" | tail -n 1 | cut -d: -f1); l=$(tail -n +"${n:-1}" "$h" | tr -d "\r"); rm -f "$h"; a=$(printf "%s\n" "$l" | grep -i "^retry-after:" | tail -n 1 | sed "s/^[^:]*: *//; s/ *$//"); z=$(printf "%s\n" "$l" | grep -ic "^x-ratelimit-remaining: *0 *$"); if [ "$c" = 429 ] || { [ "$c" = 403 ] && { [ -n "$a" ] || [ "$z" -gt 0 ]; }; }; then echo "fetch_url: $u answered HTTP $c, a rate limit (Retry-After: ${a:-none})" >&2; case $a in ""|*[!0-9]*) ;; *) sleep "$a" ;; esac; exit 22; fi; echo "curl: (22) The requested URL returned error: $c" >&2; exit 22'; export fetch_url; \
    apk info -v > /tmp/apk-info; \
    echo "tar: the builder's packages (apk info -v):"; sed 's/^/    /' /tmp/apk-info; \
    musl="$(sed -n 's/^musl-dev-\([0-9][^ ]*\)$/\1/p' /tmp/apk-info)"; \
    acl="$(sed -n 's/^acl-static-\([0-9][^ ]*\)$/\1/p' /tmp/apk-info)"; \
    : "${musl:?apk info -v prints no musl-dev line}"; : "${acl:?apk info -v prints no acl-static line}"; \
    [ "${musl%-r*}" = "$MUSL_VERSION" ] || { echo "tar: Alpine's musl-dev upstream version is ${musl%-r*}, but ARG MUSL_VERSION pins $MUSL_VERSION" >&2; exit 1; }; \
    branch="$(cut -d. -f1-2 /etc/alpine-release)"; \
    bad() { echo "tar: the first two fields of /etc/alpine-release are '$branch', which is no <digits>.<digits> Alpine branch, so no address is fetched" >&2; exit 1; }; \
    case "$branch" in [0-9]*.[0-9]*) ;; *) bad ;; esac; \
    case "$branch" in *[!0-9.]*) bad ;; esac; \
    scratch="$(mktemp -d)"; \
    sweep='dest=$1; name=$2; shift 2; perm=0; n=0; e=$(mktemp); for url in "$@"; do n=$((n+1)); rc=0; timeout 80 sh -c "$fetch_url" sh 60 "$dest" "$url" 2> "$e" || rc=$?; cat "$e" >&2; if [ "$rc" -eq 0 ]; then echo "tar: $name from $url"; rm -f "$e"; exit 0; fi; if grep -Eq "curl: \\(22\\) The requested URL returned error: (401|403|404|410)" "$e"; then perm=$((perm+1)); fi; rm -f "$dest"; echo "tar: $name did not download from $url (exit $rc)" >&2; done; rm -f "$e"; [ "$perm" -eq "$n" ] && echo "tar: $name: every address gave an answer no retry changes" >&2; exit 1'; \
    fetch() { dest=$1; name=$2; shift 2; retry 260 "$name" sh -c "$sweep" sh "$dest" "$name" "$@"; }; \
    fetch "$scratch/musl.tar.gz" "musl-${MUSL_VERSION}.tar.gz" \
      "https://musl.libc.org/releases/musl-${MUSL_VERSION}.tar.gz" \
      "https://distfiles.alpinelinux.org/distfiles/edge/musl-${MUSL_VERSION}.tar.gz" \
      "https://distfiles.alpinelinux.org/distfiles/v${branch}/musl-${MUSL_VERSION}.tar.gz" \
      || { echo "tar: musl's release did not download from any of its addresses" >&2; exit 1; }; \
    printf '%s  %s\n' "$MUSL_SHA256" "$scratch/musl.tar.gz" > "$scratch/SHA256SUMS"; \
    sha256sum --check --strict "$scratch/SHA256SUMS"; \
    tar -xzf "$scratch/musl.tar.gz" -C "$scratch" "musl-${MUSL_VERSION}/COPYRIGHT"; \
    cp "$scratch/musl-${MUSL_VERSION}/COPYRIGHT" "/out/licenses/musl-${musl}-COPYRIGHT"; \
    cp /usr/share/doc/acl/COPYING.LGPL "/out/licenses/libacl-${acl}-COPYING.LGPL"; \
    rm -rf "$scratch" /tmp/apk-info; \
    for file in /out/licenses/*; do test -s "$file"; echo "tar: $file, $(wc -c < "$file") bytes"; done
USER 1000:1000
ARG TAR_VERSION
ARG TAR_ORIG_SHA256
ARG TAR_DEBIAN_SHA256
ARG UBUNTU_SNAPSHOT
RUN set -eu; \
    permanent='^tar: .*: every address gave an answer no retry changes$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
  fetch_url='m=$1; o=$2; u=$3; h=$(mktemp); w=$(curl -sS -L --connect-timeout 15 --max-time "$m" -D "$h" -w "%{http_code} %{http_connect}" -o "$o" "$u"); s=$?; c=${w%% *}; p=${w##* }; if [ "$s" -eq 0 ]; then case $c in 2??) rm -f "$h"; exit 0 ;; esac; elif [ "$s" -eq 56 ] && [ "$c" = 000 ] && [ "$p" -ge 400 ] 2> /dev/null; then c=$p; else rm -f "$h" "$o"; exit "$s"; fi; rm -f "$o"; n=$(grep -n "^HTTP/" "$h" | tail -n 1 | cut -d: -f1); l=$(tail -n +"${n:-1}" "$h" | tr -d "\r"); rm -f "$h"; a=$(printf "%s\n" "$l" | grep -i "^retry-after:" | tail -n 1 | sed "s/^[^:]*: *//; s/ *$//"); z=$(printf "%s\n" "$l" | grep -ic "^x-ratelimit-remaining: *0 *$"); if [ "$c" = 429 ] || { [ "$c" = 403 ] && { [ -n "$a" ] || [ "$z" -gt 0 ]; }; }; then echo "fetch_url: $u answered HTTP $c, a rate limit (Retry-After: ${a:-none})" >&2; case $a in ""|*[!0-9]*) ;; *) sleep "$a" ;; esac; exit 22; fi; echo "curl: (22) The requested URL returned error: $c" >&2; exit 22'; export fetch_url; \
    bad() { echo "tar: ARG TAR_VERSION is '$TAR_VERSION', which is no <upstream>-<revision> version of [A-Za-z0-9.+~-] without an epoch, so no address is fetched" >&2; exit 1; }; \
    case "$TAR_VERSION" in [0-9]*-*) ;; *) bad ;; esac; \
    case "$TAR_VERSION" in *[!A-Za-z0-9.+~-]* | *-) bad ;; esac; \
    case "$UBUNTU_SNAPSHOT" in \
      [0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]T[0-9][0-9][0-9][0-9][0-9][0-9]Z) ;; \
      *) echo "tar: ARG UBUNTU_SNAPSHOT is '$UBUNTU_SNAPSHOT', which is no Snapshot ID of 8 digits, T, 6 digits and Z, so no address is fetched" >&2; exit 1 ;; \
    esac; \
    orig="tar_${TAR_VERSION%-*}.orig.tar.xz"; debian="tar_${TAR_VERSION}.debian.tar.xz"; \
    sweep='dest=$1; name=$2; shift 2; perm=0; n=0; e=$(mktemp); for url in "$@"; do n=$((n+1)); rc=0; timeout 80 sh -c "$fetch_url" sh 60 "$dest" "$url" 2> "$e" || rc=$?; cat "$e" >&2; if [ "$rc" -eq 0 ]; then echo "tar: $name from $url"; rm -f "$e"; exit 0; fi; if grep -Eq "curl: \\(22\\) The requested URL returned error: (401|403|404|410)" "$e"; then perm=$((perm+1)); fi; rm -f "$dest"; echo "tar: $name did not download from $url (exit $rc)" >&2; done; rm -f "$e"; [ "$perm" -eq "$n" ] && echo "tar: $name: every address gave an answer no retry changes" >&2; exit 1'; \
    fetch() { dest=$1; name=$2; shift 2; retry 260 "$name" sh -c "$sweep" sh "$dest" "$name" "$@"; }; \
    for file in "$orig" "$debian"; do \
      fetch "/src/$file" "$file" \
        "https://launchpad.net/ubuntu/+archive/primary/+sourcefiles/tar/${TAR_VERSION}/${file}" \
        "https://snapshot.ubuntu.com/ubuntu/${UBUNTU_SNAPSHOT}/pool/main/t/tar/${file}" \
        "https://archive.ubuntu.com/ubuntu/pool/main/t/tar/${file}" \
        || { echo "tar: $file did not download from any of its addresses" >&2; exit 1; }; \
    done; \
    printf '%s  %s\n' "$TAR_ORIG_SHA256" "/src/$orig" "$TAR_DEBIAN_SHA256" "/src/$debian" > /src/SHA256SUMS; \
    sha256sum --check --strict /src/SHA256SUMS
RUN --mount=type=bind,source=packages/daemon/docker/tar/apply-patches.sh,target=/tmp/tar/apply-patches.sh \
    --mount=type=bind,source=packages/daemon/docker/tar/patches,target=/tmp/tar/patches \
    set -eu; \
    work=/tmp/tar-build; logs="$work/logs"; mkdir -p "$work/source" "$logs"; \
    failed() { echo "tar: $1 failed; the last 100 lines of its output:" >&2; tail -n 100 "$logs/$2" >&2; exit 1; }; \
    xz -dc "/src/tar_${TAR_VERSION%-*}.orig.tar.xz" > "$work/orig.tar"; \
    xz -dc "/src/tar_${TAR_VERSION}.debian.tar.xz" > "$work/debian.tar"; \
    tar -xf "$work/orig.tar" -C "$work/source"; \
    set -- "$work"/source/*; \
    [ "$#" -eq 1 ] || { echo "tar: the upstream tarball holds $# top-level entries, not one folder" >&2; exit 1; }; \
    src=$1; \
    tar -xf "$work/debian.tar" -C "$src"; \
    changelog="$(sed -n 1p "$src/debian/changelog")"; echo "tar: debian/changelog: $changelog"; \
    case "$changelog" in "tar ($TAR_VERSION) "*) ;; *) echo "tar: the first line of debian/changelog does not name ARG TAR_VERSION, $TAR_VERSION" >&2; exit 1 ;; esac; \
    sh /tmp/tar/apply-patches.sh "$src" /tmp/tar/patches; \
    env -C "$src" AUTOPOINT=true autoreconf -f -i > "$logs/autoreconf" 2>&1 || failed 'autoreconf -f -i' autoreconf; \
    cflags='-O2 -Wall -Wno-analyzer-null-argument -fstack-protector-strong -fstack-clash-protection -Wformat -Werror=format-security -fcf-protection'; \
    cppflags='-D_FORTIFY_SOURCE=3'; ldflags='-static-pie -Wl,-z,relro -Wl,-z,now'; \
    echo "tar: configure with CFLAGS='$cflags' CPPFLAGS='$cppflags' LDFLAGS='$ldflags'"; \
    echo "tar: the flags of debian/rules: DEB_CFLAGS_MAINT_APPEND -Wall -Wno-analyzer-null-argument;" \
      "DEB_BUILD_MAINT_OPTIONS future=+lfs, which adds no flag on a 64-bit architecture (dpkg's lfs is built in there)." \
      "The hardening features Ubuntu 26.04's dpkg-buildflags enables on amd64: stackprotectorstrong -fstack-protector-strong," \
      "stackclash -fstack-clash-protection, fortify -D_FORTIFY_SOURCE=3 (Ubuntu's level), format -Wformat -Werror=format-security," \
      "relro -Wl,-z,relro, branch -fcf-protection, pie (built into the compiler; here -static-pie)." \
      "-Wl,-z,now is dpkg's bindnow feature, which Ubuntu does not enable by default, added beyond them."; \
    env -C "$src" ./configure --prefix=/usr RSH=/usr/bin/rsh --libexecdir=/usr/sbin --enable-backup-scripts \
      --with-lzma=xz --disable-silent-rules --disable-nls ac_cv_func_openat2=no \
      CFLAGS="$cflags" CPPFLAGS="$cppflags" LDFLAGS="$ldflags" > "$logs/configure" 2>&1 || failed configure configure; \
    grep -E 'HAVE_OPENAT2|USE_ACL|HAVE_SYS_XATTR_H|ENABLE_NLS' "$src/config.h" || true; \
    grep -qxF '/* #undef HAVE_OPENAT2 */' "$src/config.h" || { echo "tar: config.h defines HAVE_OPENAT2, so tar would call the C library's openat2 and not gnulib's" >&2; exit 1; }; \
    make -C "$src" -j"$(nproc)" > "$logs/make" 2>&1 || failed make make; \
    nm "$src/src/tar" > "$logs/nm"; \
    grep -E ' T openat2$' "$logs/nm" || { echo "tar: nm src/tar lists no ' T openat2', so gnulib's openat2 is not in the binary" >&2; exit 1; }; \
    echo "tar: the suite, as $(id -un) with $(nproc) jobs"; df -h /; \
    if make -C "$src" check TESTSUITEFLAGS=-j"$(nproc)" > "$logs/check" 2>&1; then check=0; else check=$?; fi; \
    df -h /; \
    grep -E '^(ERROR|[0-9]+ tests|All [0-9]+|[0-9]+ failed)' "$logs/check" || true; \
    grep -E ': skipped \(' "$src/tests/testsuite.log" || true; \
    if [ "$check" -ne 0 ]; then \
      echo "tar: make check exited $check; the last 100 lines of its output:" >&2; tail -n 100 "$logs/check" >&2; \
      if [ -f "$src/tests/testsuite.log" ]; then \
        sed -n '/^## Summary of the failures\. ##$/,$p' "$src/tests/testsuite.log" > "$logs/failures"; \
        echo "tar: the failed tests' part of tests/testsuite.log:" >&2; head -n 3000 "$logs/failures" >&2; \
      fi; \
      exit 1; \
    fi; \
    strip -o /out/tar "$src/src/tar"; \
    info="$(file /out/tar)"; echo "$info"; \
    case "$info" in *"statically linked"* | *"static-pie linked"*) ;; *) echo "tar: file does not call /out/tar a static binary" >&2; exit 1 ;; esac; \
    digest="$(sha256sum /out/tar)"; printf '%s  /usr/bin/tar\n' "${digest%% *}" > /out/tar.sha256; \
    echo "tar: /out/tar.sha256: $(cat /out/tar.sha256)"; \
    cp "$src/COPYING" "/out/licenses/tar-${TAR_VERSION}-COPYING"; test -s "/out/licenses/tar-${TAR_VERSION}-COPYING"; \
    rm -rf "$work"

FROM tar AS tar-checked
RUN --mount=type=bind,source=packages/daemon/docker/tar/openat2-enosys.c,target=/tmp/tar/openat2-enosys.c \
    gcc -static -O2 -Wall -Wextra -Werror -o /out/openat2-enosys /tmp/tar/openat2-enosys.c
RUN --mount=type=bind,source=packages/daemon/docker/tar/tar-check.sh,target=/tmp/tar/tar-check.sh \
    set -eu; \
    export OPENAT2_ENOSYS=/out/openat2-enosys; \
    sh /tmp/tar/tar-check.sh --imports /out/tar; \
    sh /tmp/tar/tar-check.sh /out/tar kernel tar-stage-kernel; \
    /out/openat2-enosys run sh /tmp/tar/tar-check.sh /out/tar enosys tar-stage-enosys

FROM docker.io/library/debian:trixie-slim@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4 AS runtime-base
ARG PGDG_KEY_SHA256
ARG PGVECTOR_VERSION
ARG PGVECTOR_SHA256
# hadolint ignore=DL3008
RUN permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|^sha256sum: WARNING: .*computed checksum.* did NOT match$|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
  fetch_url='m=$1; o=$2; u=$3; h=$(mktemp); w=$(curl -sS -L --connect-timeout 15 --max-time "$m" -D "$h" -w "%{http_code} %{http_connect}" -o "$o" "$u"); s=$?; c=${w%% *}; p=${w##* }; if [ "$s" -eq 0 ]; then case $c in 2??) rm -f "$h"; exit 0 ;; esac; elif [ "$s" -eq 56 ] && [ "$c" = 000 ] && [ "$p" -ge 400 ] 2> /dev/null; then c=$p; else rm -f "$h" "$o"; exit "$s"; fi; rm -f "$o"; n=$(grep -n "^HTTP/" "$h" | tail -n 1 | cut -d: -f1); l=$(tail -n +"${n:-1}" "$h" | tr -d "\r"); rm -f "$h"; a=$(printf "%s\n" "$l" | grep -i "^retry-after:" | tail -n 1 | sed "s/^[^:]*: *//; s/ *$//"); z=$(printf "%s\n" "$l" | grep -ic "^x-ratelimit-remaining: *0 *$"); if [ "$c" = 429 ] || { [ "$c" = 403 ] && { [ -n "$a" ] || [ "$z" -gt 0 ]; }; }; then echo "fetch_url: $u answered HTTP $c, a rate limit (Retry-After: ${a:-none})" >&2; case $a in ""|*[!0-9]*) ;; *) sleep "$a" ;; esac; exit 22; fi; echo "curl: (22) The requested URL returned error: $c" >&2; exit 22'; export fetch_url; \
    install -d -m 0755 /etc/apt/keyrings \
    && retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 ca-certificates curl \
    && retry 70 "the pgdg key download" sh -c "$fetch_url" sh 60 /etc/apt/keyrings/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc \
    && printf '%s  %s\n' "$PGDG_KEY_SHA256" /etc/apt/keyrings/pgdg.asc > /tmp/pgdg-key.sha256 \
    && sha256sum --check --strict /tmp/pgdg-key.sha256 \
    && rm -f /tmp/pgdg-key.sha256 \
    && retry 70 "pgvector download" sh -c "$fetch_url" sh 60 /tmp/postgresql-18-pgvector.deb \
      "https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p/pgvector/postgresql-18-pgvector_${PGVECTOR_VERSION}_amd64.deb" \
    && printf '%s  %s\n' "$PGVECTOR_SHA256" /tmp/postgresql-18-pgvector.deb > /tmp/pgvector.sha256 \
    && sha256sum --check --strict /tmp/pgvector.sha256 \
    && rm -f /tmp/pgvector.sha256 \
    && echo 'deb [signed-by=/etc/apt/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt trixie-pgdg main' \
      > /etc/apt/sources.list.d/pgdg.list \
    && printf '%s\n' 'Package: *' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 100' '' \
      'Package: postgresql* libpq5' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 600' \
      > /etc/apt/preferences.d/pgdg \
    && retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 \
    && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 bind9-dnsutils busybox bzip2 ca-certificates curl fonts-liberation gcc \
      git gstreamer1.0-libav gstreamer1.0-plugins-bad gstreamer1.0-plugins-base gstreamer1.0-plugins-good jq \
      libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libatspi2.0-0t64 libatomic1 libavif16 libc6-dev libcairo2 \
      libcups2t64 libcurl4t64 libdbus-1-3 libdrm2 libexpat1 \
      libegl1 libenchant-2-2 libepoxy0 libevdev2 libevent-2.1-7t64 libfontconfig1 libfreetype6 libgbm1 \
      libgdk-pixbuf-2.0-0 libgles2 libglib2.0-0t64 libglx0 libgstreamer-gl1.0-0 \
      libgstreamer-plugins-base1.0-0 libgstreamer1.0-0 libgtk-4-1 libgudev-1.0-0 libharfbuzz-icu0 \
      libharfbuzz0b libhyphen0 libicu76 libjpeg62-turbo liblcms2-2 libmanette-0.2-0 libnotify4 libnspr4 libnss3 libopengl0 \
      libopenjp2-7 libopus0 libpango-1.0-0 libpng16-16t64 libproxy1v5 libsecret-1-0 libsoup-3.0-0 libudev1 libvulkan1 \
      libwayland-client0 libwayland-egl1 libwayland-server0 libwebp7 libwebpdemux2 libwoff1 libx11-6 libxcb1 \
      libxcomposite1 libxdamage1 libxext6 libxfixes3 libxkbcommon0 libxml2 libxrandr2 libxslt1.1 locales netcat-openbsd openssh-client patch pigz \
      postgresql-18 /tmp/postgresql-18-pgvector.deb postgresql-client-18 procps python3 python3-yaml redis-tools socat sqlite3 \
      tmux unzip util-linux wget xdg-utils xz-utils zstd \
    && echo 'en_US.UTF-8 UTF-8' > /etc/locale.gen && locale-gen \
    && rm -rf /var/lib/apt/lists/* /var/lib/postgresql /etc/postgresql /tmp/postgresql-18-pgvector.deb \
      /etc/ssl/private/ssl-cert-snakeoil.key /etc/ssl/certs/ssl-cert-snakeoil.pem \
    && find /etc/ssl/certs -xtype l -delete \
    && chmod u-s /usr/lib/openssh/ssh-keysign \
    && chmod g-s /usr/bin/ssh-agent \
    && groupadd --gid 1000 legion \
    && useradd --uid 1000 --gid 1000 --create-home --shell /bin/bash legion \
    && install -d -m 0755 -o root -g root /opt/legion /opt/legion/bin \
    && install -d -m 0755 -o root -g root /var/run/legion /var/run/legion/gh /var/run/legion/private \
      /var/run/legion/state /var/run/legion/agent-secrets \
    && install -d -m 0700 -o 1000 -g 1000 /var/run/legion/watchman

# Use the source package of the Git installed in runtime-base so both builds get Debian's updates.
FROM runtime-base AS virtual-git
WORKDIR /build/virtual-git
RUN permanent='URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    sed -i 's/^Types: deb$/Types: deb deb-src/' /etc/apt/sources.list.d/debian.sources \
    && retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 \
    && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 build-essential dpkg-dev gettext \
      libcurl4-gnutls-dev libexpat1-dev libpcre2-dev zlib1g-dev \
    && retry 300 "apt-get source" apt-get source --download-only --only-source -o Debug::pkgAcquire::Worker=1 -o Debug::Acquire::http=1 -o Debug::Acquire::https=1 \
      "git=$(dpkg-query -W -f '${source:Version}' git)"
RUN --mount=type=bind,source=packages/daemon/docker/virtual-git/build.sh,target=/tmp/virtual-git/build.sh \
    --mount=type=bind,source=packages/daemon/docker/virtual-git/promised-cache-tree.patch,target=/tmp/virtual-git/promised-cache-tree.patch \
    sh /tmp/virtual-git/build.sh /tmp/virtual-git/promised-cache-tree.patch /out \
    && rm -rf /build/virtual-git /var/lib/apt/lists/*
WORKDIR /
ARG LEGION_REVISION
RUN --mount=type=bind,source=packages/daemon/docker/virtual-git/source.sh,target=/tmp/virtual-git-source.sh \
    sh /tmp/virtual-git-source.sh "$LEGION_REVISION" /out

FROM tar-checked AS tar-stressed
RUN --mount=type=bind,from=runtime-base,source=/var/lib/dpkg/status,target=/tmp/debian-status \
    --mount=type=bind,from=go,source=/out/legion-carry,target=/tmp/legion-carry \
    --mount=type=bind,source=packages/daemon/docker/tar/tar-stress.sh,target=/tmp/tar/tar-stress.sh \
    OPENAT2_ENOSYS=/out/openat2-enosys sh /tmp/tar/tar-stress.sh /out/tar 2000 2 tar-stage-stress \
    && touch /out/stress-passed

FROM runtime-base AS debian-packages
RUN dpkg-query -W -f '${db:Status-Status} ${Package}\n' > /tmp/dpkg-packages \
    && sed -n 's/^installed //p' /tmp/dpkg-packages | LC_ALL=C sort -u > /debian-packages

FROM tools AS notices
ARG BUN_VERSION
ARG MISE_VERSION
ARG JJ_TOOL
ARG GH_TOOL
ARG GH_STACK_TOOL
ARG WATCHMAN_TOOL
ARG UV_VERSION
ARG AWS_CLI_VERSION
ARG KUBECTL_VERSION
ARG CLOUD_PROVIDER_GCP_COMMIT
ARG YQ_VERSION
ARG AGENT_BROWSER_VERSION
ARG GO_VERSION
ARG GOPLS_VERSION
ARG BAZELISK_VERSION
ARG BAZEL_VERSION
COPY --from=worker-notice-sources / /in/
COPY --from=plugin-deps /out/codegraph-node-version /in/codegraph-node-version.built
COPY packages/daemon/docker/language-servers/package.json /in/language-servers/package.json
COPY packages/daemon/docker/codegraph/package.json /in/codegraph/package.json
COPY packages/daemon/docker/claude-code-acp/package.json /in/claude-code-acp/package.json
COPY packages/daemon/docker/codex-acp/package.json /in/codex-acp/package.json
RUN --network=none set -eu; \
    test -s /in/worker-notice-pins; \
    while IFS='=' read -r name pinned; do \
      if ! actual="$(printenv "$name")" || [ "$actual" != "$pinned" ]; then \
        printf 'Worker notice sources do not match the image argument %s\n' "$name" >&2; exit 1; \
      fi; \
    done < /in/worker-notice-pins; \
    rm /in/worker-notice-pins; \
    omp_pin="$(cat /omp-pin)"; omp_repo="${omp_pin#github:}"; omp_repo="${omp_repo%@*}"; \
    omp_tag="v${omp_pin##*@}"; \
    jj_repo="${JJ_TOOL#github:}"; jj_repo="${jj_repo%@*}"; jj_tag="v${JJ_TOOL##*@}"; \
    gh_tag="v${GH_TOOL#gh@}"; \
    stack_repo="${GH_STACK_TOOL#github:}"; stack_repo="${stack_repo%@*}"; stack_tag="v${GH_STACK_TOOL##*@}"; \
    watchman_repo="${WATCHMAN_TOOL#github:}"; watchman_repo="${watchman_repo%@*}"; watchman_tag="v${WATCHMAN_TOOL##*@}"; \
    codegraph_node_tag="$(cat /in/codegraph-node-version)"; \
    if [ "$codegraph_node_tag" != "$(cat /in/codegraph-node-version.built)" ]; then \
      echo "Worker notice sources do not match the installed CLI's Node version" >&2; exit 1; \
    fi; \
    pin() { sed -n "s|^ *\"$2\": \"\([^\"]*\)\".*|\1|p" "/in/$1/package.json"; }; \
    typescript_version=$(pin language-servers typescript); tsls_version=$(pin language-servers typescript-language-server); pyright_version=$(pin language-servers pyright); \
    codegraph_version=$(pin codegraph @colbymchenry/codegraph); \
    acp_version=$(pin claude-code-acp @agentclientprotocol/claude-agent-acp); \
    codex_acp_version=$(pin codex-acp @agentclientprotocol/codex-acp); \
    : "${typescript_version:?typescript pin not read from /in/language-servers/package.json}"; : "${tsls_version:?typescript-language-server pin not read from /in/language-servers/package.json}"; : "${pyright_version:?pyright pin not read from /in/language-servers/package.json}"; : "${codegraph_version:?@colbymchenry/codegraph pin not read from /in/codegraph/package.json}"; : "${acp_version:?@agentclientprotocol/claude-agent-acp pin not read from /in/claude-code-acp/package.json}"; : "${codex_acp_version:?@agentclientprotocol/codex-acp pin not read from /in/codex-acp/package.json}"; \
    printf 'omp_repo=%s\nomp_tag=%s\njj_repo=%s\njj_tag=%s\ngh_tag=%s\nstack_repo=%s\nstack_tag=%s\nwatchman_repo=%s\nwatchman_tag=%s\ncodegraph_node_tag=%s\ncodegraph_version=%s\ntypescript_version=%s\ntsls_version=%s\npyright_version=%s\nacp_version=%s\ncodex_acp_version=%s\n' \
      "$omp_repo" "$omp_tag" "$jj_repo" "$jj_tag" "$gh_tag" "$stack_repo" "$stack_tag" "$watchman_repo" "$watchman_tag" "$codegraph_node_tag" "$codegraph_version" \
      "$typescript_version" "$tsls_version" "$pyright_version" "$acp_version" "$codex_acp_version" > /in/tags.env; \
    sed -n '1,/^ \*\/$/p' /in/agent-browser-installHook.js > /in/agent-browser-react-devtools-LICENSE; \
    grep -qx ' \*/' /in/agent-browser-react-devtools-LICENSE; grep -q 'MIT license' /in/agent-browser-react-devtools-LICENSE; \
    rm /in/agent-browser-installHook.js; \
    crates() { \
      lock="${5:-Cargo.lock}"; \
      printf '%s links Rust crates whose license texts its release does not ship. They are the packages listed in\nhttps://github.com/%s/blob/%s/%s, the lockfile of the release this image installs; the\nlicense of each is published with it on crates.io.\n' "$3" "$1" "$2" "$lock" > "/in/$4"; \
    }; \
    crates "$jj_repo" "$jj_tag" jj jj-crates; \
    crates astral-sh/uv "$UV_VERSION" uv uv-crates; \
    crates jdx/mise "${MISE_VERSION}" mise mise-crates; \
    crates vercel-labs/agent-browser "v${AGENT_BROWSER_VERSION}" agent-browser agent-browser-crates cli/Cargo.lock; \
    printf 'agent-browser embeds a static build of its packages/dashboard web app. The npm packages it is built from are the\ndependencies listed under the packages/dashboard importer of\nhttps://github.com/vercel-labs/agent-browser/blob/v%s/pnpm-lock.yaml, the lockfile of the release this image\ninstalls, and the packages that lockfile resolves them to; the license of each is published with it on npmjs.com.\n' "$AGENT_BROWSER_VERSION" > /in/agent-browser-dashboard-npm; \
    printf 'gopls links Go modules whose license texts its binary does not carry. They are the modules listed in\nhttps://github.com/golang/tools/blob/gopls/v%s/gopls/go.mod, the module file of the release this image builds; the\nlicense of each is published with its source and shown on pkg.go.dev.\n' "$GOPLS_VERSION" > /in/gopls-modules; \
    printf 'kubectl links Go modules whose license texts its binary does not carry. They are the modules listed in\nhttps://github.com/kubernetes/kubernetes/blob/v%s/go.mod, the module file of the release this image installs.\nThe k8s.io modules that file replaces with ./staging/src (kubectl itself, client-go, apimachinery, cli-runtime\nand component-base among them) are source of the Kubernetes release itself, each with its license file under\nhttps://github.com/kubernetes/kubernetes/tree/v%s/staging/src/k8s.io; the license of every other module is in\nhttps://github.com/kubernetes/kubernetes/tree/v%s/LICENSES/vendor.\n' "$KUBECTL_VERSION" "$KUBECTL_VERSION" "$KUBECTL_VERSION" > /in/kubectl-modules; \
    printf 'gke-gcloud-auth-plugin links Go modules whose license texts its binary does not carry. They are the modules listed in\nhttps://github.com/kubernetes/cloud-provider-gcp/blob/%s/go.mod, the module file of the commit its version names; the\nlicense of each is published with its source and shown on pkg.go.dev.\n' "$CLOUD_PROVIDER_GCP_COMMIT" > /in/gke-gcloud-auth-plugin-modules; \
    printf 'yq links Go modules whose license texts its binary does not carry. They are the modules listed in\nhttps://github.com/mikefarah/yq/blob/v%s/go.mod, the module file of the release this image installs; the\nlicense of each is published with its source and shown on pkg.go.dev.\n' "$YQ_VERSION" > /in/yq-modules; \
    printf 'gh-stack links Go modules whose license texts its binary does not carry. They are the modules listed in\nhttps://github.com/%s/blob/%s/go.mod, the module file of the release this image installs; the\nlicense of each is published with its source and shown on pkg.go.dev.\n' "$stack_repo" "$stack_tag" > /in/gh-stack-modules; \
    printf 'watchman links statically every library it uses but glibc and the GCC runtime, and its release ships none of\ntheir license texts. They are the Ubuntu 24.04 packages\nhttps://github.com/%s/blob/%s/.github/workflows/linux.yml installs for the release build, and the projects the\nCMake build at that tag fetches, folly and Boost among them; the license of each is published with its source.\n' "$watchman_repo" "$watchman_tag" > /in/watchman-libraries; \
    printf 'bazelisk links Go modules whose license texts its binary does not carry. They are the modules listed in\nhttps://github.com/bazelbuild/bazelisk/blob/v%s/go.mod, the module file of the release this image installs; the\nlicense of each is published with its source and shown on pkg.go.dev.\n' "$BAZELISK_VERSION" > /in/bazelisk-modules; \
    printf 'Bazel bundles a JDK and libraries whose license texts its binary does not all carry. Those of the JDK are in the\nbinary, under embedded_tools/jdk/legal of the zip archive appended to it. The Java libraries its server links are\nthe artifacts listed in https://github.com/bazelbuild/bazel/blob/%s/maven_install.json, the lockfile of the\nrelease this image installs, each with its license published beside it in its Maven repository; the sources it\nvendors are under https://github.com/bazelbuild/bazel/tree/%s/third_party, with the license files kept there.\n' "$BAZEL_VERSION" "$BAZEL_VERSION" > /in/bazel-libraries
ARG GCLOUD_VERSION
ARG GITLEAKS_VERSION
ARG AZURE_CLI_PYTHON_VERSION
ARG TAR_VERSION
ARG TAR_ORIG_SHA256
ARG TAR_DEBIAN_SHA256
ARG LEGION_REVISION
COPY packages/daemon/docker/azure-cli/requirements.in packages/daemon/docker/azure-cli/requirements.txt /in/azure-cli/
COPY scripts/assemble-third-party-notices.sh /usr/local/bin/
COPY --from=debian-packages /debian-packages /in/debian-packages
COPY --from=textsearch-build /src/pg_textsearch/LICENSE /in/pg_textsearch-LICENSE
COPY --from=go-notices /out/go-notices-legion /in/go-notices-legion
COPY --from=go-notices /out/go-notices-legion-harness /in/go-notices-legion-harness
COPY --from=go-notices /out/go-notices-legion-toolwrap /in/go-notices-legion-toolwrap
COPY --from=go-notices /out/go-notices-agent-secrets /in/go-notices-agent-secrets
COPY --from=go-notices /out/go-notices-envoy /in/go-notices-envoy
COPY --from=go-notices /out/go-notices-legion-carry /in/go-notices-legion-carry
COPY --from=plugin /out/pi-envoy/dist/THIRD_PARTY_NOTICES /in/pi-envoy-notices
COPY --from=plugin /out/pi-dispatch/dist/THIRD_PARTY_NOTICES /in/pi-dispatch-notices
COPY --from=plugin /out/pi-legion/dist/THIRD_PARTY_NOTICES /in/pi-legion-notices
COPY --from=plugin /out/claude-envoy/dist/THIRD_PARTY_NOTICES /in/claude-envoy-notices
COPY --from=tar-checked /out/licenses/ /in/tar-licenses/
COPY --from=toolchain /opt/node/LICENSE /in/node-LICENSE
COPY --from=toolchain /out/licenses/aws-cli-THIRD_PARTY_LICENSES /in/aws-cli-THIRD_PARTY_LICENSES
COPY --from=toolchain /out/licenses/google-cloud-sdk-LICENSE /in/google-cloud-sdk-LICENSE
COPY --from=toolchain /out/licenses/google-cloud-sdk-python-LICENSE.txt /in/google-cloud-sdk-python-LICENSE.txt
COPY --from=toolchain /out/licenses/azure-cli-LICENSE.txt /in/azure-cli-LICENSE.txt
COPY --from=toolchain /out/licenses/azure-cli-python-LICENSE.txt /in/azure-cli-python-LICENSE.txt
COPY --from=toolchain /opt/agent-browser/LICENSE /in/agent-browser-LICENSE
COPY --from=toolchain /out/licenses/agent-browser-LICENSE-axe-core.txt /in/agent-browser-LICENSE-axe-core.txt
COPY --from=toolchain /out/licenses/agent-browser-LICENSE-axe-core-THIRD-PARTY.txt /in/agent-browser-LICENSE-axe-core-THIRD-PARTY.txt
COPY --from=toolchain /opt/language-servers/node_modules/typescript/LICENSE.txt /in/typescript-LICENSE.txt
COPY --from=toolchain /opt/language-servers/node_modules/typescript/ThirdPartyNoticeText.txt /in/typescript-ThirdPartyNoticeText.txt
COPY --from=toolchain /opt/language-servers/node_modules/typescript-language-server/LICENSE /in/typescript-language-server-LICENSE
COPY --from=toolchain /opt/language-servers/node_modules/pyright/LICENSE.txt /in/pyright-LICENSE.txt
COPY --from=toolchain /opt/language-servers/node_modules/pyright/dist/typeshed-fallback/LICENSE /in/pyright-typeshed-LICENSE
COPY --from=toolchain /opt/claude-code-acp/node_modules/@agentclientprotocol/claude-agent-acp/LICENSE /in/claude-agent-acp-LICENSE
COPY --from=toolchain /opt/claude-code-acp/node_modules/@agentclientprotocol/sdk/LICENSE /in/acp-sdk-LICENSE
COPY --from=toolchain /opt/claude-code-acp/node_modules/@anthropic-ai/claude-agent-sdk/LICENSE.md /in/claude-agent-sdk-LICENSE.md
COPY --from=toolchain /opt/codex-acp/node_modules/@agentclientprotocol/codex-acp/LICENSE /in/codex-acp-LICENSE
COPY --from=toolchain /opt/codex-acp/node_modules/@agentclientprotocol/sdk/LICENSE /in/codex-acp-sdk-LICENSE
COPY --from=virtual-git /out/opt/legion/virtual-git/source.txt /in/virtual-git-source
COPY --from=plugin-deps --chmod=0644 /out/biome-LICENSE-MIT /in/biome-LICENSE-MIT
RUN set -eu; mkdir -p /out; . /in/tags.env; \
    azure_cli_version=$(sed -n 's/^azure-cli==//p' /in/azure-cli/requirements.in); \
    : "${azure_cli_version:?azure-cli pin not read from /in/azure-cli/requirements.in}"; \
    distributions="$(sed -n 's/^\([A-Za-z0-9._-]*==[^ ]*\).*/\1/p' /in/azure-cli/requirements.txt)"; \
    : "${distributions:?no name==version pin read from /in/azure-cli/requirements.txt}"; \
    printf 'azure-cli installs these Python distributions under /opt/azure-cli/env, each from its wheel, with the\nlicense file that wheel ships, where it ships one, and the METADATA that names its license, both in its\n*.dist-info directory under /opt/azure-cli/env/lib/%s/site-packages:\n%s\n' "python${AZURE_CLI_PYTHON_VERSION%.*}" "$distributions" > /in/azure-cli-distributions; \
    set -- /in/tar-licenses/musl-*-COPYRIGHT; \
    [ "$#" -eq 1 ] || { echo "notices: /in/tar-licenses holds $# musl licences, not one" >&2; exit 1; }; \
    musl_license=$1; musl_version=${1##*/musl-}; musl_version=${musl_version%-COPYRIGHT}; \
    set -- /in/tar-licenses/libacl-*-COPYING.LGPL; \
    [ "$#" -eq 1 ] || { echo "notices: /in/tar-licenses holds $# libacl licences, not one" >&2; exit 1; }; \
    acl_license=$1; acl_version=${1##*/libacl-}; acl_version=${acl_version%-COPYING.LGPL}; \
    printf '/usr/bin/tar is GNU tar, which this image builds from the Ubuntu tar source package %s\n(https://launchpad.net/ubuntu/+source/tar/%s) and these two files of it, each checked against its SHA-256:\n\n  tar_%s.orig.tar.xz  %s\n  tar_%s.debian.tar.xz  %s\n\nLaunchpad serves each at https://launchpad.net/ubuntu/+archive/primary/+sourcefiles/tar/%s/<file>. The build\napplies the patches that debian/patches/series of that source lists, in its order, then the patches under\npackages/daemon/docker/tar/patches, and builds tar as the tar stage of packages/daemon/docker/worker.Dockerfile\nsays, linked statically with musl and libacl, whose sections follow this one. The patches and that Dockerfile\nare in https://github.com/cybermonklabs/legion at commit %s.\nGNU tar is under the GNU General Public License, version 3 or later; the COPYING of that source follows.\n\n' \
      "$TAR_VERSION" "$TAR_VERSION" "${TAR_VERSION%-*}" "$TAR_ORIG_SHA256" "$TAR_VERSION" "$TAR_DEBIAN_SHA256" "$TAR_VERSION" "$LEGION_REVISION" > /in/tar-source; \
    cat "/in/tar-licenses/tar-${TAR_VERSION}-COPYING" >> /in/tar-source; \
    assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion worker image, with the license of each piece. Legion's own code is under the Apache License 2.0. The Debian packages the image installs, listed in the first section below, carry their terms in /usr/share/doc/<package>/copyright. /usr/bin/tar is not the binary of the Debian package tar, which that list still names: it is GNU tar, which this image builds from Ubuntu's tar source package and links statically with musl and libacl. Its section and theirs, next after that list, give their licenses and where that source is. The image ships only a chromium launcher and a download pin, not Chrome: a running pod fetches Chrome for Testing on first browser use. The downloaded browser's ABOUT and chrome://credits page stay with that runtime installation, not in these image notices. The CodeGraph plugin is patched (the patch is in /opt/omp-plugins/patches) and keeps its MIT license at /opt/omp-plugins/node_modules/@bopstack/pi-codegraph/LICENSE. npm packages installed unmodified carry their own license files beside them: the plugin's dependencies under /opt/omp-plugins/node_modules, the CodeGraph CLI's dependencies under /opt/codegraph/lib/node_modules, and the language servers under /opt/language-servers/node_modules, and the ACP adapter for Claude Code with the SDKs it runs under /opt/legion/claude-code-acp/node_modules (their sections below). azure-cli's Python distributions carry their own license files in their *.dist-info directories under /opt/azure-cli/env, where a wheel ships one (azure-cli's sections below)." \
      "Debian packages installed in the image, one per line, each with its terms in /usr/share/doc/<package>/copyright" /in/debian-packages \
      "Git for virtual workspaces: source and license locations" /in/virtual-git-source \
      "GNU tar ${TAR_VERSION}, /usr/bin/tar, in place of the binary of the Debian package tar: where its source is, then the COPYING of that source" /in/tar-source \
      "libacl ${acl_version%-r*}, linked statically into /usr/bin/tar: the COPYING.LGPL of Alpine's acl-doc ${acl_version}" "$acl_license" \
      "musl ${musl_version%-r*}, linked statically into /usr/bin/tar (Alpine's musl-dev ${musl_version}), and the musl of /usr/local/bin/jj, the jj release's x86_64 musl build: COPYRIGHT of musl's ${musl_version%-r*} release, https://musl.libc.org/releases/musl-${musl_version%-r*}.tar.gz (the tar stage checks the archive against ARG MUSL_SHA256)" "$musl_license" \
      "pg_textsearch for PostgreSQL 18: upstream LICENSE from the source built in textsearch-build" /in/pg_textsearch-LICENSE \
      "Go modules compiled into /opt/legion/bin/legion and /opt/legion/bin/legiond" /in/go-notices-legion \
      "Go modules compiled into /opt/legion/bin/legion-harness" /in/go-notices-legion-harness \
      "Go modules compiled into /opt/legion/bin/legion-toolwrap" /in/go-notices-legion-toolwrap \
      "Go modules compiled into /opt/legion/bin/agent-secrets" /in/go-notices-agent-secrets \
      "Go modules compiled into /opt/legion/bin/envoy and /opt/legion/bin/envoy-agent" /in/go-notices-envoy \
      "Go modules compiled into /opt/legion/bin/legion-carry, buildozer and buildifier" /in/go-notices-legion-carry \
      "Biome 2.5.15, /opt/legion/bin/biome: LICENSE-MIT from @biomejs/biome npm package (Biome is offered under Apache-2.0 or MIT)" /in/biome-LICENSE-MIT \
      "npm packages inlined into the pi-envoy plugin, /opt/legion/pi-envoy (also its dist/THIRD_PARTY_NOTICES)" /in/pi-envoy-notices \
      "npm packages inlined into the pi-dispatch plugin, /opt/legion/pi-dispatch (also its dist/THIRD_PARTY_NOTICES)" /in/pi-dispatch-notices \
      "npm packages inlined into the pi-legion plugin, /opt/legion/pi-legion (also its dist/THIRD_PARTY_NOTICES)" /in/pi-legion-notices \
      "npm packages inlined into the claude-envoy plugin, /opt/legion/claude-envoy (also its dist/THIRD_PARTY_NOTICES)" /in/claude-envoy-notices \
      "Bun ${BUN_VERSION}, /usr/local/bin/bun: LICENSE.md of github.com/oven-sh/bun at bun-v${BUN_VERSION}" /in/bun-LICENSE.md \
      "Oh My Pi, /opt/omp and the native module it extracted into /home/legion/.omp/natives: LICENSE of github.com/${omp_repo} at ${omp_tag}" /in/omp-LICENSE \
      "Oh My Pi, /opt/omp: packages/coding-agent/THIRD-PARTY-NOTICES.txt of github.com/${omp_repo} at ${omp_tag}" /in/omp-coding-agent-THIRD-PARTY-NOTICES.txt \
      "Oh My Pi's native module, embedded in /opt/omp/bin/omp and extracted into /home/legion/.omp/natives: packages/natives/THIRD-PARTY-NOTICES.txt of github.com/${omp_repo} at ${omp_tag}" /in/omp-natives-THIRD-PARTY-NOTICES.txt \
      "jj, /usr/local/bin/jj: LICENSE of github.com/${jj_repo} at ${jj_tag}" /in/jj-LICENSE \
      "jj: the Rust crates it links" /in/jj-crates \
      "watchman, /usr/local/bin/watchman: LICENSE of github.com/${watchman_repo} at ${watchman_tag}" /in/watchman-LICENSE \
      "watchman: the libraries it links" /in/watchman-libraries \
      "GitHub CLI, /usr/local/bin/gh: LICENSE of github.com/cli/cli at ${gh_tag}" /in/gh-LICENSE \
      "gitleaks ${GITLEAKS_VERSION}, /usr/local/bin/gitleaks: LICENSE from its release archive" /opt/tools/gitleaks-LICENSE \
      "gh-stack, the gh stack extension, /opt/legion/gh-extensions/gh-stack: LICENSE of github.com/${stack_repo} at ${stack_tag}" /in/gh-stack-LICENSE \
      "gh-stack: the Go modules it links" /in/gh-stack-modules \
      "mise ${MISE_VERSION}, /usr/local/bin/mise: LICENSE of github.com/jdx/mise at ${MISE_VERSION}" /in/mise-LICENSE \
      "mise: the Rust crates it links" /in/mise-crates \
      "uv and uvx, /usr/local/bin/uv and uvx: LICENSE-APACHE of github.com/astral-sh/uv at ${UV_VERSION} (uv is offered under Apache-2.0 or MIT)" /in/uv-LICENSE-APACHE \
      "uv: LICENSE-MIT of github.com/astral-sh/uv at ${UV_VERSION}" /in/uv-LICENSE-MIT \
      "uv: the Rust crates it links" /in/uv-crates \
      "Node.js, /opt/node (with npm and corepack): the LICENSE its release archive ships" /in/node-LICENSE \
      "Node.js ${codegraph_node_tag}, /opt/codegraph/node (the runtime the CodeGraph CLI bundles): LICENSE of github.com/nodejs/node at ${codegraph_node_tag}" /in/codegraph-node-LICENSE \
      "AWS CLI v2, /opt/aws-cli: LICENSE.txt of github.com/aws/aws-cli at ${AWS_CLI_VERSION}" /in/aws-cli-LICENSE.txt \
      "AWS CLI v2: the THIRD_PARTY_LICENSES its installer archive ships" /in/aws-cli-THIRD_PARTY_LICENSES \
      "Google Cloud SDK ${GCLOUD_VERSION}, /opt/google-cloud-sdk (gcloud and bq at /usr/local/bin): the LICENSE its release archive ships; the libraries it vendors under /opt/google-cloud-sdk/lib/third_party, platform/bq/third_party and platform/gsutil/third_party carry the license files the archive ships beside them" /in/google-cloud-sdk-LICENSE \
      "Google Cloud SDK: the LICENSE.txt of the CPython it bundles, /opt/google-cloud-sdk/platform/bundledpythonunix" /in/google-cloud-sdk-python-LICENSE.txt \
      "azure-cli ${azure_cli_version}, /opt/azure-cli (az at /usr/local/bin): the LICENSE.txt its wheel ships" /in/azure-cli-LICENSE.txt \
      "azure-cli: the LICENSE.txt of CPython ${AZURE_CLI_PYTHON_VERSION}, /opt/azure-cli/python, which uv installs" /in/azure-cli-python-LICENSE.txt \
      "azure-cli: the Python distributions it installs" /in/azure-cli-distributions \
      "kubectl v${KUBECTL_VERSION}, /usr/local/bin/kubectl: LICENSE of github.com/kubernetes/kubernetes at v${KUBECTL_VERSION}" /in/kubectl-LICENSE \
      "kubectl: the Go modules it links" /in/kubectl-modules \
      "gke-gcloud-auth-plugin, /usr/local/bin/gke-gcloud-auth-plugin: LICENSE of github.com/kubernetes/cloud-provider-gcp at ${CLOUD_PROVIDER_GCP_COMMIT}, the same bytes as that of kubectl" /in/kubectl-LICENSE \
      "gke-gcloud-auth-plugin: the Go modules it links" /in/gke-gcloud-auth-plugin-modules \
      "yq v${YQ_VERSION}, /usr/local/bin/yq: LICENSE of github.com/mikefarah/yq at v${YQ_VERSION}" /in/yq-LICENSE \
      "yq: the Go modules it links" /in/yq-modules \
      "agent-browser v${AGENT_BROWSER_VERSION}, /opt/agent-browser (/usr/local/bin/agent-browser): the LICENSE its npm package ships" /in/agent-browser-LICENSE \
      "agent-browser: the Rust crates it links" /in/agent-browser-crates \
      "agent-browser: the axe-core it embeds, the LICENSE-axe-core.txt its npm package ships (cli/src/native/a11y of github.com/vercel-labs/agent-browser at v${AGENT_BROWSER_VERSION})" /in/agent-browser-LICENSE-axe-core.txt \
      "agent-browser: axe-core's LICENSE-axe-core-THIRD-PARTY.txt, which its npm package ships beside that file" /in/agent-browser-LICENSE-axe-core-THIRD-PARTY.txt \
      "agent-browser: the React DevTools installHook.js it embeds, vendored from github.com/facebook/react: the copyright and MIT license that head cli/src/native/react/installHook.js of github.com/vercel-labs/agent-browser at v${AGENT_BROWSER_VERSION}" /in/agent-browser-react-devtools-LICENSE \
      "agent-browser: the npm packages of the dashboard it embeds" /in/agent-browser-dashboard-npm \
      "CodeGraph CLI, /opt/codegraph: LICENSE of github.com/colbymchenry/codegraph at v${codegraph_version}" /in/codegraph-LICENSE \
      "Go ${GO_VERSION}, /opt/go (go and gofmt at /usr/local/bin): LICENSE of github.com/golang/go at go${GO_VERSION}" /in/go-LICENSE \
      "gopls v${GOPLS_VERSION}, /usr/local/bin/gopls: LICENSE of github.com/golang/tools at gopls/v${GOPLS_VERSION}" /in/gopls-LICENSE \
      "gopls: the Go modules it links" /in/gopls-modules \
      "bazelisk v${BAZELISK_VERSION}, /usr/local/bin/bazelisk (and /usr/local/bin/bazel, a link to it): LICENSE of github.com/bazelbuild/bazelisk at v${BAZELISK_VERSION}" /in/bazelisk-LICENSE \
      "bazelisk: the Go modules it links" /in/bazelisk-modules \
      "Bazel ${BAZEL_VERSION}, /opt/bazelisk (the binary bazelisk runs as bazel): LICENSE of github.com/bazelbuild/bazel at ${BAZEL_VERSION}" /in/bazel-LICENSE \
      "Bazel: the JDK and the libraries it bundles" /in/bazel-libraries \
      "TypeScript ${typescript_version}, /opt/language-servers/node_modules/typescript (tsc and tsserver at /usr/local/bin): the LICENSE.txt its npm package ships" /in/typescript-LICENSE.txt \
      "TypeScript: the ThirdPartyNoticeText.txt its npm package ships" /in/typescript-ThirdPartyNoticeText.txt \
      "typescript-language-server ${tsls_version}, /opt/language-servers/node_modules/typescript-language-server (/usr/local/bin/typescript-language-server): the LICENSE its npm package ships" /in/typescript-language-server-LICENSE \
      "pyright ${pyright_version}, /opt/language-servers/node_modules/pyright (pyright and pyright-langserver at /usr/local/bin): the LICENSE.txt its npm package ships" /in/pyright-LICENSE.txt \
      "pyright: the LICENSE of the typeshed stubs it bundles, /opt/language-servers/node_modules/pyright/dist/typeshed-fallback" /in/pyright-typeshed-LICENSE \
      "claude-agent-acp ${acp_version}, /opt/legion/claude-code-acp/node_modules/@agentclientprotocol/claude-agent-acp, in which Legion changed dist/v1/acp-agent.js: the LICENSE its npm package ships" /in/claude-agent-acp-LICENSE \
      "Agent Client Protocol SDK, /opt/legion/claude-code-acp/node_modules/@agentclientprotocol/sdk, which that adapter speaks: the LICENSE its npm package ships" /in/acp-sdk-LICENSE \
      "Claude Agent SDK, /opt/legion/claude-code-acp/node_modules/@anthropic-ai/claude-agent-sdk, which that adapter runs Claude Code through: the LICENSE.md its npm package ships" /in/claude-agent-sdk-LICENSE.md \
      "codex-acp ${codex_acp_version}, /opt/legion/codex-acp/node_modules/@agentclientprotocol/codex-acp, in which Legion changed dist/index.js: the LICENSE its npm package ships" /in/codex-acp-LICENSE \
      "Agent Client Protocol SDK, /opt/legion/codex-acp/node_modules/@agentclientprotocol/sdk, which that adapter speaks: the LICENSE its npm package ships" /in/codex-acp-sdk-LICENSE; \
    for line in "https://github.com/cybermonklabs/legion at commit ${LEGION_REVISION}." "are in https://github.com/cybermonklabs/legion at commit ${LEGION_REVISION}."; do \
      grep -Fqx "$line" /out/THIRD_PARTY_NOTICES || { echo "notices: no line of /out/THIRD_PARTY_NOTICES reads: $line" >&2; exit 1; }; \
    done; \
    if grep -Fn org.opencontainers.image.revision /out/THIRD_PARTY_NOTICES >&2; then \
      echo "notices: name the Legion commit, not a label of this image, which an image built FROM it replaces" >&2; exit 1; \
    fi

FROM runtime-base AS webkit-check
RUN install -d -m 0755 -o 1000 -g 1000 /out
USER 1000:1000
RUN --mount=type=bind,from=plugin-deps,source=/out/playwright-core,target=/tmp/playwright-core \
    --mount=type=bind,from=toolchain,source=/opt/node,target=/opt/node \
    --mount=type=bind,source=packages/daemon/docker/webkit-launch.mjs,target=/tmp/webkit-launch.mjs \
    set -eu; \
    permanent='^Error: Download failed: server returned code (401|403|404|410) body '; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    scratch="$(mktemp -d)"; \
    export HOME="$scratch" TMPDIR="$scratch" PLAYWRIGHT_BROWSERS_PATH="$scratch/browsers"; \
    retry 300 "webkit download" /opt/node/bin/node /tmp/playwright-core/cli.js install webkit; \
    /opt/node/bin/node /tmp/webkit-launch.mjs /tmp/playwright-core > /out/webkit-check; \
    cat /out/webkit-check; \
    rm -rf "$scratch"

FROM runtime-base AS tar-control
RUN install -d -m 0755 -o 1000 -g 1000 /out
USER 1000:1000
RUN --mount=type=bind,from=tar-checked,source=/out/openat2-enosys,target=/tmp/tar/openat2-enosys \
    --mount=type=bind,source=packages/daemon/docker/tar/tar-check.sh,target=/tmp/tar/tar-check.sh \
    set -eu; \
    scratch="$(mktemp -d)"; export TMPDIR="$scratch" OPENAT2_ENOSYS=/tmp/tar/openat2-enosys; \
    package="$(dpkg-query -W tar)"; echo "tar-control: dpkg-query -W tar: $package"; \
    debian_sha="$(sha256sum /usr/bin/tar)"; echo "tar-control: sha256sum /usr/bin/tar: $debian_sha"; \
    if sh /tmp/tar/tar-check.sh /usr/bin/tar kernel debian-kernel > "$scratch/debian-kernel" 2>&1; then kernel=0; else kernel=$?; fi; \
    cat "$scratch/debian-kernel"; \
    if /tmp/tar/openat2-enosys run sh /tmp/tar/tar-check.sh /usr/bin/tar enosys debian-enosys > "$scratch/debian-enosys" 2>&1; then enosys=0; else enosys=$?; fi; \
    cat "$scratch/debian-enosys"; \
    for status in "$kernel" "$enosys"; do \
      [ "$status" != 3 ] || { echo "tar-control: a tar-check.sh run exited 3: its probe did not answer as its path needs, so the control proves nothing" >&2; exit 1; }; \
    done; \
    sed -n '/^tar-check: /p' "$scratch/debian-kernel" "$scratch/debian-enosys" > /out/tar-check; \
    shape() { \
      for name in create extract create-gzip extract-gzip create-nested list-nested tree-plain tree-gzip; do printf 'tar-check: %s %s pass\n' "$1" "$name"; done; \
      printf 'tar-check: %s jail-rel %s\ntar-check: %s jail-abs %s\ntar-check: %s %s\n' "$1" "$2" "$1" "$2" "$1" "$3"; \
    }; \
    result() { \
      got="$(sed -n "/^tar-check: $1 /p" /out/tar-check)"; \
      if [ "$2" = 1 ] && [ "$got" = "$(shape "$1" escaped FAIL)" ]; then echo escapes; \
      elif [ "$2" = 0 ] && [ "$got" = "$(shape "$1" pass PASS)" ]; then echo refuses; \
      else echo other; fi; \
    }; \
    kernel="$(result debian-kernel "$kernel")"; enosys="$(result debian-enosys "$enosys")"; \
    case "$kernel $enosys" in \
      "escapes escapes") echo "Debian's tar escapes the jail case: the control can fail" > /out/marker ;; \
      "refuses refuses") echo "Debian's tar refuses the jail case" > /out/marker ;; \
      *) echo "tar-control: Debian's tar gave neither expected shape (debian-kernel: $kernel, debian-enosys: $enosys); its runs are above" >&2; exit 1 ;; \
    esac; \
    echo "tar-control: $(cat /out/marker)"; \
    rm -rf "$scratch"

# List the variable trees at their producers, independently of the COPYs into the payload.
FROM plugin AS dist-plugins
ARG LEGION_REVISION
RUN set -eu; \
    printf '%s\n' "$LEGION_REVISION" | grep -Eqx '[0-9a-f]{40}'; \
    for plugin in pi-envoy claude-envoy; do \
      printf '%s\n' "$LEGION_REVISION" > "/out/$plugin/dist/build-commit"; \
      chmod 0444 "/out/$plugin/dist/build-commit"; \
    done; \
    cd /out; \
    find pi-envoy pi-dispatch pi-legion claude-envoy codex-envoy ! -type d -printf 'opt/legion/%p\n' > /plugin-inventory

FROM codex AS dist-codex
RUN cd /out && find codex ! -type d -printf 'opt/legion/%p\n' > /codex-inventory

FROM tools AS dist-runtime
ARG LEAK_CHECK_TAG
RUN set -eu; \
    cd /; find opt/omp ! -type d -print > /omp-inventory; \
    printf 'LEGION_LEAK_CHECK_TAG=%s\n' "${LEAK_CHECK_TAG:?}" > /release-env; \
    mkdir /bun-links; ln -s bun /bun-links/bunx

FROM scratch AS dist-direct
COPY --from=bun /usr/local/bin/bun /rootfs/usr/local/bin/bun
COPY --from=dist-runtime /bun-links/ /rootfs/usr/local/bin/
COPY --from=go /out/legion /out/legiond /out/legion-harness /out/legion-toolwrap /out/agent-secrets /out/envoy /out/envoy-agent /out/legion-carry /rootfs/opt/legion/bin/
COPY --chmod=0755 packages/daemon/docker/dispatch packages/daemon/docker/gh packages/daemon/docker/git packages/daemon/docker/jj packages/pi-legion/preload/not-dumpable.ts /rootfs/opt/legion/bin/
COPY packages/daemon/docker/claude-code/package.json packages/daemon/docker/claude-code/package-lock.json /rootfs/opt/legion/claude-code/
COPY --chmod=0555 packages/daemon/docker/gh-stock.sh /rootfs/usr/local/bin/gh
COPY --chmod=0555 packages/daemon/docker/legion-testpg /rootfs/usr/local/bin/legion-testpg
COPY --from=worker-notice-sources /bun-LICENSE.md /omp-LICENSE /omp-coding-agent-THIRD-PARTY-NOTICES.txt /omp-natives-THIRD-PARTY-NOTICES.txt /rootfs/usr/share/doc/legion-dist/
COPY --from=go-notices /out/go-notices-legion /out/go-notices-legion-harness /out/go-notices-legion-toolwrap /out/go-notices-agent-secrets /out/go-notices-envoy /out/go-notices-legion-carry /rootfs/usr/share/doc/legion-dist/
COPY LICENSE /rootfs/usr/share/doc/legion-dist/LICENSE

FROM dist-runtime AS dist-direct-inventory
RUN --mount=type=bind,from=dist-direct,source=/rootfs,target=/direct \
    cd /direct && find . ! -type d -printf '%P\n' > /direct-inventory

FROM scratch AS dist-input
COPY --from=dist-direct /rootfs/ /rootfs/
COPY --from=dist-direct-inventory /direct-inventory /
COPY --from=dist-plugins /plugin-inventory /
COPY --from=dist-runtime /omp-inventory /
COPY --from=dist-codex /codex-inventory /
COPY --from=dist-runtime /release-env /
COPY --from=dist-plugins /out/pi-envoy /rootfs/opt/legion/pi-envoy
COPY --from=dist-plugins /out/pi-dispatch /rootfs/opt/legion/pi-dispatch
COPY --from=dist-plugins /out/pi-legion /rootfs/opt/legion/pi-legion
COPY --from=dist-plugins /out/claude-envoy /rootfs/opt/legion/claude-envoy
COPY --from=dist-plugins /out/codex-envoy /rootfs/opt/legion/codex-envoy
COPY --from=dist-codex /out/codex /rootfs/opt/legion/codex
COPY --from=dist-runtime /opt/omp /rootfs/opt/omp

FROM runtime-base AS runtime
LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion
COPY --from=textsearch-build --chown=0:0 --chmod=0644 /install/usr/lib/postgresql/18/lib/pg_textsearch.so /usr/lib/postgresql/18/lib/
COPY --from=textsearch-build --chown=0:0 --chmod=0644 /install/usr/share/postgresql/18/extension/pg_textsearch.control /install/usr/share/postgresql/18/extension/pg_textsearch--*.sql /usr/share/postgresql/18/extension/
RUN set -eu; \
    sharedir=$(/usr/lib/postgresql/18/bin/pg_config --sharedir); \
    printf "\nshared_preload_libraries = 'pg_textsearch'\npg_textsearch.compress_segments = off\n" \
      >> "$sharedir/postgresql.conf.sample"

COPY --from=toolchain /opt/node /opt/node
COPY --from=toolchain /opt/language-servers /opt/language-servers
COPY --from=toolchain /opt/claude-code-acp /opt/legion/claude-code-acp
COPY --from=toolchain /opt/codex-acp /opt/legion/codex-acp
COPY --from=toolchain /opt/go /opt/go
COPY --from=toolchain /opt/aws-cli /opt/aws-cli
COPY --from=toolchain /opt/google-cloud-sdk /opt/google-cloud-sdk
COPY --from=toolchain /opt/azure-cli /opt/azure-cli
COPY --from=toolchain /opt/agent-browser /opt/agent-browser
COPY --from=toolchain /out/bin/ /usr/local/bin/
COPY --from=toolchain /opt/chromium-launcher /opt/chromium-launcher
COPY --from=gopls /out/gopls /usr/local/bin/gopls
RUN dpkg-divert --local --no-rename --divert /usr/libexec/tar.debian --add /usr/bin/tar
COPY --from=tar-checked --chown=0:0 --chmod=0755 /out/tar /usr/bin/tar
USER 1000:1000
RUN --mount=type=bind,from=tar-checked,source=/out,target=/tmp/tar/out \
    --mount=type=bind,from=tar-control,source=/out,target=/tmp/tar/control \
    --mount=type=bind,from=tar-stressed,source=/out/stress-passed,target=/tmp/tar/stress-passed \
    --mount=type=bind,source=packages/daemon/docker/tar/tar-check.sh,target=/tmp/tar/tar-check.sh \
    --mount=type=bind,source=packages/daemon/docker/tar/tar-options.sh,target=/tmp/tar/tar-options.sh \
    set -eu; \
    test -f /tmp/tar/stress-passed; \
    scratch="$(mktemp -d)"; export TMPDIR="$scratch" OPENAT2_ENOSYS=/tmp/tar/out/openat2-enosys; \
    resolved="$(readlink -f /usr/bin/tar)"; echo "tar: readlink -f /usr/bin/tar: $resolved"; test "$resolved" = /usr/bin/tar; \
    found="$(command -v tar)"; echo "tar: command -v tar: $found"; test "$found" = /usr/bin/tar; \
    image="$(sha256sum /usr/bin/tar)"; echo "tar: sha256sum /usr/bin/tar: $image"; \
    sha256sum --check --strict /tmp/tar/out/tar.sha256; \
    diversion="$(dpkg-divert --list /usr/bin/tar)"; echo "tar: dpkg-divert --list /usr/bin/tar: $diversion"; \
    test "$diversion" = 'local diversion of /usr/bin/tar to /usr/libexec/tar.debian'; \
    sh /tmp/tar/tar-check.sh /usr/bin/tar kernel image-kernel; \
    /tmp/tar/out/openat2-enosys run sh /tmp/tar/tar-check.sh /usr/bin/tar enosys image-enosys; \
    /tmp/tar/out/openat2-enosys run sh /tmp/tar/tar-options.sh /usr/bin/tar; \
    cat /tmp/tar/control/tar-check; \
    marker="$(cat /tmp/tar/control/marker)"; echo "tar-control: $marker"; \
    rm -rf "$scratch"
USER root
COPY --from=bun /usr/local/bin/bun /usr/local/bin/bun
RUN ln -s bun /usr/local/bin/bunx
COPY --from=tools /opt/tools/jj /usr/local/bin/jj
COPY --from=tools /opt/tools/watchman /usr/local/bin/watchman
COPY --from=tools /opt/tools/gh /usr/local/libexec/gh-real
COPY --from=tools /opt/tools/gitleaks /usr/local/bin/gitleaks
ARG GITLEAKS_VERSION
ENV PUBLIC_LEAK_CHECK_GITLEAKS=/usr/local/bin/gitleaks
COPY --chmod=0555 packages/daemon/docker/gh-stock.sh /usr/local/bin/gh
COPY --from=tools /opt/tools/gh-extensions /opt/legion/gh-extensions
COPY --from=tools /usr/local/bin/mise /usr/local/bin/mise
COPY --from=bazel /out/bin/bazelisk /usr/local/bin/bazelisk
RUN ln -s bazelisk /usr/local/bin/bazel
COPY --from=bazel /out/bazelisk /opt/bazelisk
COPY --from=bazel /out/bazeliskrc /home/legion/.bazeliskrc
COPY --chmod=0644 packages/daemon/docker/bazel.bazelrc /etc/bazel.bazelrc
COPY --from=plugin-deps /out/codegraph /opt/codegraph
COPY --from=plugin-deps /opt/omp-plugins /opt/omp-plugins
COPY --from=tools /opt/omp /opt/omp
COPY --chmod=555 packages/daemon/docker/legion-testpg /usr/local/bin/legion-testpg
RUN install -m 0444 -o root -g root /dev/null /var/run/legion/testpg.log
RUN /usr/bin/git config --system core.packedGitWindowSize 32m \
    && /usr/bin/git config --system core.packedGitLimit 256m \
    && /usr/bin/git config --system pack.windowMemory 64m \
    && /usr/bin/git config --system core.deltaBaseCacheLimit 64m \
    && /usr/bin/git config --system core.preloadIndex false
# codegraph on PATH takes the pod's full-build lock for init, index and install --init, as @bopstack/pi-codegraph and a
# session's warm-up do (codegraph/codegraph-launcher.sh), and runs CodeGraph's own launcher from libexec, whose bundle
# directory is still /opt/codegraph. The same RUN relinks the bundle's node, so the lock adds no layer.
RUN --mount=type=bind,source=packages/daemon/docker/codegraph/codegraph-launcher.sh,target=/tmp/codegraph-launcher.sh \
    --mount=type=bind,source=packages/daemon/docker/codegraph/codegraph-build-lock.py,target=/tmp/codegraph-build-lock.py \
    --mount=type=bind,from=cgcow-build,source=/out,target=/tmp/cgcow \
    set -eu; \
    rm -f /opt/codegraph/node; \
    ln -s /opt/node/bin/node /opt/codegraph/node; \
    test ! -e /opt/codegraph/libexec/codegraph; \
    install -d -m 0755 -o 0 -g 0 /opt/codegraph/libexec; \
    mv /opt/codegraph/bin/codegraph /opt/codegraph/libexec/codegraph; \
    install -m 0555 -o 0 -g 0 /tmp/codegraph-launcher.sh /opt/codegraph/bin/codegraph; \
    install -m 0444 -o 0 -g 0 /tmp/codegraph-build-lock.py /opt/codegraph/libexec/codegraph-build-lock.py; \
    install -d -m 0755 -o 0 -g 0 /opt/codegraph/libexec/cgcow; \
    install -m 0444 -o 0 -g 0 /tmp/cgcow/cgcow.so /tmp/cgcow/preload.cjs /opt/codegraph/libexec/cgcow/; \
    python3 -I -c 'import ctypes, sys; ctypes.CDLL(None).prctl; compile(open(sys.argv[1]).read(), sys.argv[1], "exec")' \
      /opt/codegraph/libexec/codegraph-build-lock.py; \
    flock --version > /dev/null; \
    /opt/codegraph/bin/codegraph --version
ENV OMP_PROFILE=legion \
    LEGION_OMP_PATH=/opt/omp/bin/omp \
    HOME=/home/legion \
    USER=legion \
    DO_NOT_TRACK=1 \
    CODEGRAPH_NO_WAL_DEFER=1 \
    PATH=/opt/legion/bin:/opt/omp/bin:/opt/codegraph/bin:/usr/local/bin:/usr/bin:/bin
USER 1000:1000
WORKDIR /home/legion
RUN set -eu; \
    bun --version; omp --version; omp --help | grep -q -e '--session-id'; jj --version; watchman --version; gh --version; git --version; codegraph --version; \
    test "$("$PUBLIC_LEAK_CHECK_GITLEAKS" version)" = "$GITLEAKS_VERSION"; \
    scratch="$(mktemp -d)"; \
    MISE_CACHE_DIR="$scratch/mise-cache" MISE_DATA_DIR="$scratch/mise-data" mise --version; \
    git init --quiet --bare "$scratch/origin.git"; \
    jj git clone "$scratch/origin.git" "$scratch/clone"; \
    rm -rf "$scratch"; \
    omp plugin link /opt/omp-plugins/node_modules/@bopstack/pi-codegraph; \
    rm -rf /home/legion/.omp/profiles/legion/logs
COPY --from=go-modules --chown=1000:1000 /gomodcache/cache/download /home/legion/go/pkg/mod/cache/download
ENV AWS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt COREPACK_DEFAULT_TO_LATEST=0 CGO_ENABLED=0
RUN set -eu; \
    permanent='^Error: Server answered with HTTP (401|403|404|410) when performing the request to '; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404|410): ' > /dev/null && ! grep -Eiq -e '^(retry-after:|x-ratelimit-remaining: *0[[:space:]]*$)' "$e"; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    scratch="$(mktemp -d)"; \
    export TMPDIR="$scratch" COREPACK_HOME="$scratch/corepack" XDG_CONFIG_HOME="$scratch/config" \
      CLOUDSDK_CONFIG="$scratch/gcloud" AZURE_CONFIG_DIR="$scratch/azure"; \
    uv --version; uvx --version; node --version; npm --version; npx --version; corepack --version; \
    aws --version; kubectl version --client; yq --version; \
    gcloud --version; bq version; gke-gcloud-auth-plugin --version; az version; \
    test "$(gcloud config get-value core/custom_ca_certs_file 2>/dev/null)" = /etc/ssl/certs/ca-certificates.crt; \
    test "$(gcloud config get-value component_manager/disable_update_check 2>/dev/null)" = true; \
    retry 120 "corepack pnpm" pnpm --version; \
    retry 120 "corepack yarn" yarn --version; \
    yarnpkg --version; \
    pnpx --help > "$scratch/pnpx-help"; sed -n 1p "$scratch/pnpx-help"; \
    go version; goroot="$(go env GOROOT)"; echo "GOROOT: $goroot"; test "$goroot" = /opt/go; gcc --version; \
    test "$(env -u CGO_ENABLED go env CGO_ENABLED)" = 0; \
    test "$(env -u GOPROXY go env GOPROXY)" = 'file:///home/legion/go/pkg/mod/cache/download|https://proxy.golang.org|direct'; \
    modcache=/home/legion/go/pkg/mod/cache/download; \
    test -z "$(find "$modcache" \( -path '*/@v/list' -o -name '@latest' \) -print -quit)"; \
    test "$(stat -c '%U' "$modcache")" = legion; test -w "$modcache"; \
    printf 'go module cache: %s modules\n' "$(find "$modcache" -name '*.zip' | wc -l)"; \
    printf 'package main\n' | gofmt; gopls version; \
    typescript-language-server --version; tsc --version; pyright --version; \
    python3 --version; python3 -c 'import yaml'; curl --version; wget --version; jq --version; chromium --version; \
    test ! -e /usr/bin/chromium; \
    agent-browser --version; ab_core="$(agent-browser skills path core)"; echo "agent-browser skills path core: $ab_core"; \
    test "$ab_core" = /opt/agent-browser/skill-data/core; \
    socat -V > "$scratch/socat-V"; sed -n '/^socat version/p' "$scratch/socat-V"; \
    tmux -V; busybox --help > "$scratch/busybox-help"; sed -n 1p "$scratch/busybox-help"; \
    ssh-keygen -q -t ed25519 -N '' -f "$scratch/probe-key"; ssh-keygen -l -f "$scratch/probe-key.pub"; \
    flock --version; \
    psql --version; redis-cli --version; sqlite3 --version; nc -h; dig -v; unzip -v; \
    xz --version; pigz --version; zstd --version; bzip2 --version 2> "$scratch/bzip2-version" || { cat "$scratch/bzip2-version" >&2; exit 1; }; sed -n 1p "$scratch/bzip2-version"; \
    grep -Fx "shared_preload_libraries = 'pg_textsearch'" "$(/usr/lib/postgresql/18/bin/pg_config --sharedir)/postgresql.conf.sample"; \
    grep -Fx "pg_textsearch.compress_segments = off" "$(/usr/lib/postgresql/18/bin/pg_config --sharedir)/postgresql.conf.sample"; \
    legion-testpg check; \
    probe_dsn='postgres://legion_test@127.0.0.1:5433/legion_test?sslmode=disable'; \
    LEGION_TESTPG_DIR="$scratch/testpg" LEGION_TEST_PG_DSN="$probe_dsn" legion-testpg ensure; \
    psql -X -q "$probe_dsn" -c 'set session_replication_role = replica'; \
    psql -X -q "$probe_dsn" -c "set deadlock_timeout = '2s'"; \
    psql -X -q "$probe_dsn" -c 'create database probe'; \
    probe_db_dsn='postgres://legion_test@127.0.0.1:5433/probe?sslmode=disable'; \
    test "$(psql -X -tAq "$probe_db_dsn" -c "select extversion from pg_extension where extname = 'vector'")" = 0.8.7; \
    test "$(psql -X -tAq "$probe_db_dsn" -c 'show shared_preload_libraries')" = pg_textsearch; \
    test "$(psql -X -tAq "$probe_db_dsn" -c 'show pg_textsearch.compress_segments')" = off; \
    test "$(psql -X -tAq "$probe_db_dsn" -c "select extversion from pg_extension where extname = 'pg_textsearch'")" = 1.5.1; \
    psql -X -q -v ON_ERROR_STOP=1 "$probe_db_dsn" -c 'create extension if not exists pg_textsearch'; \
    test "$(psql -X -tAq "$probe_db_dsn" -c "select has_schema_privilege('pg_toast', 'USAGE')")" = t; \
    psql -X -q "$probe_dsn" -c 'drop database probe with (force)'; \
    LEGION_TESTPG_DIR="$scratch/testpg" legion-testpg stop; \
    chmod 000 "$scratch/testpg/server.log"; \
    LEGION_TESTPG_DIR="$scratch/testpg" LEGION_TEST_PG_DSN="$probe_dsn" legion-testpg ensure; \
    test "$(stat -c %a "$scratch/testpg/server.log")" = 600; \
    test "$(psql -X -tAq "$probe_dsn" -c 'select 1')" = 1; \
    LEGION_TESTPG_DIR="$scratch/testpg" legion-testpg stop; \
    rm -rf "$scratch"
COPY packages/daemon/docker/claude-code/package.json packages/daemon/docker/claude-code/package-lock.json /opt/legion/claude-code/
RUN --mount=type=bind,from=webkit-check,source=/out,target=/tmp/webkit-check \
    set -eu; \
    cat /tmp/webkit-check/webkit-check; \
    case "$(cat /tmp/webkit-check/webkit-check)" in \
      "webkit: Playwright "*) ;; \
      *) echo "the webkit-check stage's marker does not start with 'webkit: Playwright '" >&2; exit 1 ;; \
    esac
COPY --from=plugin /out/pi-envoy /opt/legion/pi-envoy
COPY --from=plugin /out/pi-dispatch /opt/legion/pi-dispatch
COPY --from=plugin /out/pi-legion /opt/legion/pi-legion
COPY --from=plugin /out/claude-envoy /opt/legion/claude-envoy
COPY --from=plugin /out/codex-envoy /opt/legion/codex-envoy
COPY --from=codex /out/codex /opt/legion/codex
# Role files: stage each role's skills per host into /opt/legion/role-files/<role>/<host>/skills/
# and role text into /opt/legion/roles/. Each role's directory is isolated — no cross-role union.
# Community skills come from the pi-legion build output (bundled superpowers and compound-engineering).
# At launch, the selected role's staged skills are linked to the host's discovery directory, and for
# Claude Code its task agents beside them.
# This has no dependency on pi-legion extensions, only its bundled community packages.
USER root
RUN --mount=type=bind,source=.legion/roles,target=/tmp/role-text-src \
    set -eu; \
    install -d -m 0755 -o root -g root /opt/legion/roles; \
    install -d -m 0755 -o 1000 -g 1000 /opt/legion/role-files; \
    for role in architect planner implementer tester reviewer merger; do \
      src="/tmp/role-text-src/$role.md"; \
      test -f "$src" || { echo "role text missing: $src" >&2; exit 1; }; \
      install -m 0644 -o root -g root "$src" "/opt/legion/roles/$role.md"; \
    done; \
    echo "role-files: installed role text for 6 roles"
USER 1000:1000
COPY --chmod=0755 scripts/install-role-files.sh /opt/legion/bin/install-role-files
COPY --from=plugin --chmod=0644 /out/codex-skill-transform.js /opt/legion/bin/codex-skill-transform.js
COPY --chmod=0755 scripts/activate-role.sh /opt/legion/bin/activate-role
RUN --mount=type=bind,source=packages/pi-shared/src/role-skills.json,target=/tmp/role-skills.json \
    set -eu; \
    sp=/opt/legion/pi-legion/node_modules/superpowers/skills; \
    ce=/opt/legion/pi-legion/node_modules/compound-engineering/skills; \
    for role in architect planner implementer tester reviewer merger controller; do \
      for host in omp claude codex; do \
        dest="/opt/legion/role-files/$role/$host/skills"; \
        set --; if [ "$host" != omp ]; then set -- --shared-skills /opt/legion/claude-envoy/skills; fi; \
        install-role-files \
          --role "$role" --host "$host" \
          --target-dir "$dest" \
          --skill-table /tmp/role-skills.json \
          --skills-source /opt/legion/pi-legion/dist/skills \
          --roles-source /nonexistent \
          --community-root "superpowers=$sp" \
          --community-root "compound-engineering=$ce" "$@"; \
        if [ "$host" != omp ]; then \
          for skill in using-dispatch asking-well dispatch-writing-specs plain-words envoy agent-secrets; do \
            test -s "$dest/$skill/SKILL.md" || { echo "role-files: $dest has no skill $skill" >&2; exit 1; }; \
          done; \
        fi; \
      done; \
      cp -R "/opt/legion/claude-envoy/legion/roles/$role/agents" "/opt/legion/role-files/$role/claude/agents"; \
      test -s "/opt/legion/role-files/$role/claude/agents/fresh-reader.md"; \
    done; \
    echo "role-files: staged skills for 7 roles x 3 hosts"
COPY --from=go /out/legion /opt/legion/bin/legion
COPY --from=go /out/legiond /opt/legion/bin/legiond
COPY --from=go /out/legion-harness /opt/legion/bin/legion-harness
COPY --from=go /out/legion-toolwrap /opt/legion/bin/legion-toolwrap
COPY --from=go /out/agent-secrets /opt/legion/bin/agent-secrets
COPY --from=go /out/envoy /out/envoy-agent /opt/legion/bin/
COPY --from=go /out/legion-carry /opt/legion/bin/legion-carry
COPY --from=go-tools /out/buildozer /out/buildifier /opt/legion/bin/
COPY --from=plugin-deps --chmod=0755 /out/biome /opt/legion/bin/biome
COPY --from=notices /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES
COPY --from=virtual-git /out/opt/legion/virtual-git /opt/legion/virtual-git
RUN --mount=type=bind,source=packages/daemon/docker/virtual-git/check.sh,target=/tmp/virtual-git-check.sh \
    set -eu; \
    git=/opt/legion/virtual-git/bin/git; \
    sh /tmp/virtual-git-check.sh "$git"; \
    test "$("$git" config --system --get core.packedGitWindowSize)" = 32m; \
    unset GIT_EXEC_PATH; \
    exec_path="$("$git" --exec-path)"; \
    helper="$(realpath -e "$exec_path/git-remote-https")"; \
    case "$helper" in \
      /opt/legion/virtual-git/*) test -x "$helper" ;; \
      *) echo "virtual workspace Git resolved its HTTPS helper outside its prefix: $helper" >&2; exit 1 ;; \
    esac; \
    printf 'capabilities\n\n' | "$git" remote-https fixture https://example.invalid > /tmp/virtual-git-capabilities; \
    grep -Fx fetch /tmp/virtual-git-capabilities; \
    rm /tmp/virtual-git-capabilities
COPY --chmod=0755 packages/daemon/docker/dispatch /opt/legion/bin/dispatch
COPY --chmod=0755 packages/daemon/docker/gh /opt/legion/bin/gh
COPY --chmod=0755 packages/daemon/docker/git /opt/legion/bin/git
COPY --chmod=0755 packages/daemon/docker/jj /opt/legion/bin/jj
COPY --chmod=0755 packages/pi-legion/preload/not-dumpable.ts /opt/legion/bin/
ARG LEAK_CHECK_TAG
ENV LEGION_LEAK_CHECK_TAG=${LEAK_CHECK_TAG}
ARG GH_STACK_TOOL
RUN --mount=type=bind,source=packages/daemon/docker/legion-carry-check/check.sh,target=/tmp/legion-carry-check.sh \
    sh /tmp/legion-carry-check.sh
ARG BAZEL_VERSION
ARG LEGION_REVISION
ARG LEGION_CONTRACT_ORDER
ARG ROLE_RULES=2
LABEL org.cybermonklabs.envoy.role-rules=${ROLE_RULES}
ARG PI_LEGION_VERSION
ARG PI_ENVOY_VERSION
USER root
RUN for dir in /opt/legion/pi-envoy/dist /opt/legion/claude-envoy/dist; do \
      printf '%s\n' "$LEGION_REVISION" > "$dir/build-commit" && chmod 0444 "$dir/build-commit"; \
    done
USER 1000:1000
ARG JJ_TOOL
RUN --mount=type=bind,source=packages/pi-envoy/package.json,target=/tmp/source/pi-envoy.json \
    --mount=type=bind,source=packages/pi-legion/package.json,target=/tmp/source/pi-legion.json \
    --mount=type=bind,source=packages/contracts/fixtures/daemon-api/released-contracts.json,target=/tmp/source/released-contracts.json \
    set -eu; \
    for plugin in pi-envoy pi-legion; do \
      case "$plugin" in pi-envoy) want="${PI_ENVOY_VERSION:-}" ;; *) want="${PI_LEGION_VERSION:-}" ;; esac; \
      if [ -n "$want" ]; then source="the release's"; else \
        source="this commit's"; want="$(jq -er '.version | strings' "/tmp/source/$plugin.json")"; \
      fi; \
      have="$(jq -er '.version | strings' "/opt/legion/$plugin/package.json")"; \
      echo "$plugin: /opt/legion/$plugin $have, $source $want"; test "$have" = "$want"; \
    done; \
    for dir in /opt/legion /opt/legion/bin /var/run/legion /var/run/legion/gh /var/run/legion/private \
      /var/run/legion/state /var/run/legion/agent-secrets; do \
      owner="$(stat -c '%u:%g %a' "$dir")"; echo "$dir: $owner"; test "$owner" = "0:0 755"; \
    done; \
    for dir in /var/run/legion/gh /var/run/legion/private /var/run/legion/state /var/run/legion/agent-secrets; do \
      test -z "$(ls -A "$dir")"; \
    done; \
    testpg_log="$(stat -c '%u:%g %a %s' /var/run/legion/testpg.log)"; echo "/var/run/legion/testpg.log: $testpg_log"; \
    test "$testpg_log" = "0:0 444 0"; \
    watchman_dir="$(stat -c '%u:%g %a' /var/run/legion/watchman)"; echo "/var/run/legion/watchman: $watchman_dir"; \
    test "$watchman_dir" = "1000:1000 700"; test -z "$(ls -A /var/run/legion/watchman)"; \
    for file in /usr/lib/postgresql/18/lib/pg_textsearch.so \
      /usr/share/postgresql/18/extension/pg_textsearch.control /usr/share/postgresql/18/extension/pg_textsearch--*.sql; do \
      owner="$(stat -c '%u:%g %a' "$file")"; echo "$file: $owner"; test "$owner" = "0:0 644"; \
    done; \
    plugins="$(find /opt/legion/pi-envoy /opt/legion/pi-dispatch /opt/legion/pi-legion /opt/legion/claude-envoy /opt/legion/gh-extensions /opt/legion/bin/not-dumpable.ts \( ! -user 0 -o ! -group 0 -o -perm /022 \) -print)"; \
    echo "plugin, gh extension and preload files not root's alone: ${plugins:-none}"; test -z "$plugins"; test -r /opt/legion/bin/not-dumpable.ts; \
    kubectl="$(command -v kubectl)"; test "$kubectl" = /usr/local/bin/kubectl; \
    stat -c '%a %n' /usr/lib/openssh/ssh-keysign /usr/bin/ssh-agent; \
    setid="$(find /usr/lib/openssh /usr/bin/ssh-agent -perm /6000)"; echo "set-id bits: ${setid:-none}"; test -z "$setid"; \
    git="$(command -v git)"; echo "git: $git"; test "$git" = /opt/legion/bin/git; /usr/bin/git --version; \
    for setting in core.packedGitWindowSize=32m core.packedGitLimit=256m pack.windowMemory=64m core.deltaBaseCacheLimit=64m core.preloadIndex=false; do \
      key="${setting%%=*}"; value="$(/usr/bin/git config --system --get "$key" || true)"; \
      echo "gitconfig: $key=$value"; test "$key=$value" = "$setting"; \
    done; \
    jj_path="$(command -v jj)"; echo "jj: $jj_path"; test "$jj_path" = /opt/legion/bin/jj; \
    jj_version="$(jj --version)"; echo "jj --version: $jj_version"; \
    case "$jj_version" in "jj ${JJ_TOOL##*@}-"*) ;; *) exit 1 ;; esac; \
    watchman="$(command -v watchman)"; watchman_file="$(stat -c '%u:%g %a' /usr/local/bin/watchman)"; \
    echo "watchman: $watchman $watchman_file"; test "$watchman" = /usr/local/bin/watchman; test "$watchman_file" = "0:0 755"; \
    watchman_version="$(/usr/local/bin/watchman --version)"; echo "watchman --version: $watchman_version"; \
    test "$watchman_version" = 20261214.024058.0; \
    flock="$(command -v flock)"; echo "flock: $flock"; test "$flock" = /usr/bin/flock; \
    nc="$(command -v nc)"; echo "nc: $nc"; test "$nc" = /usr/bin/nc; \
    tar="$(command -v tar)"; echo "tar: $tar"; test "$tar" = /usr/bin/tar; \
    patch="$(command -v patch)"; patch_version="$(patch --version | sed -n 1p)"; echo "patch: $patch $patch_version"; \
    test "$patch" = /usr/bin/patch; case "$patch_version" in "GNU patch "*) ;; *) exit 1 ;; esac; \
    legion="$(command -v legion)"; echo "legion: $legion"; test "$legion" = /opt/legion/bin/legion; \
    legiond="$(command -v legiond)"; echo "legiond: $legiond"; test "$legiond" = /opt/legion/bin/legiond; \
    probe="$(mktemp -d)"; git init -q "$probe"; \
    GIT_AUTHOR_NAME='Image probe' GIT_AUTHOR_EMAIL=image-probe@example.invalid \
      GIT_COMMITTER_NAME='Image probe' GIT_COMMITTER_EMAIL=image-probe@example.invalid \
      LEGION_ROLE=tester DISPATCH_HOST=omp DISPATCH_SESSION_ID=image-probe \
      git -C "$probe" commit --allow-empty -q -m probe; \
    message="$(git -C "$probe" log -1 --format=%B)"; printf 'probe commit:\n%s\n' "$message"; \
    printf '%s\n' "$message" | grep -qx 'Omp-Session: image-probe'; \
    printf '%s\n' "$message" | grep -qx 'Legion-Role: tester'; \
    rm -rf "$probe"; \
    gh="$(command -v gh)"; echo "gh: $gh"; test "$gh" = /opt/legion/bin/gh; /usr/local/bin/gh --version; \
    ghdata="$(mktemp -d)"; mkdir -p "$ghdata/gh/extensions"; ln -s /opt/legion/gh-extensions/gh-stack "$ghdata/gh/extensions/gh-stack"; \
    stack="$(XDG_DATA_HOME="$ghdata" XDG_CONFIG_HOME="$ghdata/config" XDG_STATE_HOME="$ghdata/state" XDG_CACHE_HOME="$ghdata/cache" \
      GH_CONFIG_DIR="$ghdata/gh-config" GH_NO_UPDATE_NOTIFIER=1 GH_STACK_NO_UPDATE_NOTIFIER=1 GH_TELEMETRY=0 /usr/local/bin/gh stack --version)"; \
    rm -rf "$ghdata"; echo "gh stack: $stack"; test "$stack" = "gh stack version ${GH_STACK_TOOL##*@}"; \
    npm="$(command -v npm)"; echo "npm: $npm"; test "$npm" = /usr/local/bin/npm; \
    bazel="$(command -v bazel)"; echo "bazel: $bazel"; test "$bazel" = /usr/local/bin/bazel; \
    test "$(readlink /usr/local/bin/bazel)" = bazelisk; \
    bazel_files="$(find /usr/local/bin/bazelisk /opt/bazelisk /home/legion/.bazeliskrc /etc/bazel.bazelrc \( ! -user 0 -o ! -group 0 -o -perm /022 \) -print)"; \
    echo "bazelisk and Bazel files not root's alone: ${bazel_files:-none}"; test -z "$bazel_files"; \
    bazel_version="$(cd /tmp && USE_BAZEL_VERSION="$BAZEL_VERSION" HTTPS_PROXY=http://127.0.0.1:9 HTTP_PROXY=http://127.0.0.1:9 bazel --version)"; \
    echo "bazel --version: $bazel_version"; test "$bazel_version" = "bazel ${BAZEL_VERSION}"; \
    biome="$(command -v biome)"; echo "biome: $biome"; test "$biome" = /opt/legion/bin/biome; \
    biome_version="$(biome --version)"; echo "biome --version: $biome_version"; test "$biome_version" = "Version: 2.5.15"; \
    DISPATCH_HOST=omp DISPATCH_SESSION_ID=image-check HOME=/tmp \
      /opt/legion/pi-envoy/bin/dispatch --help > /tmp/dispatch-help; \
    echo "dispatch: $(sed -n 1p /tmp/dispatch-help)"; grep -q '^Usage: dispatch ' /tmp/dispatch-help; \
    rm /tmp/dispatch-help; \
    dispatch="$(command -v dispatch)"; echo "dispatch on PATH: $dispatch"; test "$dispatch" = /opt/legion/bin/dispatch; \
    DISPATCH_HOST=omp DISPATCH_SESSION_ID=image-check HOME=/tmp \
      dispatch --help > /tmp/dispatch-help; \
    first="$(sed -n 1p /tmp/dispatch-help)"; echo "dispatch of the image: $first"; \
    case "$first" in "Usage: dispatch "*) ;; *) exit 1 ;; esac; \
    rm /tmp/dispatch-help; \
    agent_secrets="$(command -v agent-secrets)"; test "$agent_secrets" = /opt/legion/bin/agent-secrets; \
    harness="$(command -v legion-harness)"; test "$harness" = /opt/legion/bin/legion-harness; \
    "$harness" run --help >/dev/null; \
    toolwrap="$(command -v legion-toolwrap)"; echo "legion-toolwrap: $toolwrap"; test "$toolwrap" = /opt/legion/bin/legion-toolwrap; \
    version="$(legion version)"; echo "$version"; \
    expected="legion (devel) commit ${LEGION_REVISION}"; \
    if [ -n "${PI_LEGION_VERSION:-}" ] && [ -n "${PI_ENVOY_VERSION:-}" ]; then \
      expected="$(printf '%s\nplugins @sjawhar/pi-legion %s @sjawhar/pi-envoy %s' "$expected" "$PI_LEGION_VERSION" "$PI_ENVOY_VERSION")"; \
    fi; \
    test "$version" = "$expected"; \
    daemon_version="$(legiond version)"; echo "$daemon_version"; \
    test "$daemon_version" = "legiond${expected#legion}"; \
    role_rules="$(legion version --role-rules)"; echo "role rules: $role_rules, the image's label $ROLE_RULES"; \
    test "$role_rules" = "$ROLE_RULES"; \
    contracts="$(legion version --contracts)"; echo "$contracts"; \
    last="$(jq -e max /tmp/source/released-contracts.json)"; \
    expected="$(printf '%s\n' "${LEGION_CONTRACT_ORDER:-}" | awk -F, -v l="$last" 'sub(/^v1:/, "") { print "contract", l + NF; print "order stamped"; for (k = 1; k <= NF; k++) print $k, l + k }')"; \
    test "$(printf '%s\n' "$contracts" | awk 'NR > 2 && NF == 3 { print $1, $2; next } 1')" = "$expected"; \
    daemon_contracts="$(legiond version --contracts)"; echo "$daemon_contracts"; \
    test "$(printf '%s\n' "$daemon_contracts" | awk 'NR > 2 && NF == 3 { print $1, $2; next } 1')" = "$expected"; \
    legion probe-image --plugin-root /opt/legion/pi-legion --envoy-plugin-root /opt/legion/pi-envoy --claude-root /opt/legion/claude-envoy --claude-code-pin /opt/legion/claude-code --skip-agent-models; \
    agent-secrets --help >/dev/null; \
    /opt/legion/bin/envoy-agent -h 2>/dev/null; \
    envoy --help >/dev/null; \
    rm -rf /home/legion/.omp/profiles/legion/logs /home/legion/.config/go; \
    test -s /home/legion/.omp/profiles/legion/agent/agent.db
RUN --network=none --mount=type=tmpfs,target=/run/codex-home set -eu; \
    test -z "$(find /opt/legion/codex-envoy /opt/legion/codex \( ! -user 0 -o ! -group 0 -o -perm /022 \) -print)"; \
    codex_version="$(HOME=/run/codex-home CODEX_HOME=/run/codex-home /opt/legion/codex/bin/codex --version)"; echo "$codex_version"; \
    test "$codex_version" = "codex-cli $(cat /opt/legion/codex/version)"; \
    test -x /opt/legion/codex/bin/codex-code-mode-host; \
    codex_acp_version="$(node /opt/legion/codex-acp/node_modules/@agentclientprotocol/codex-acp/dist/index.js --version)"; echo "$codex_acp_version"; \
    test "$codex_acp_version" = "@agentclientprotocol/codex-acp $(jq -r '.dependencies["@agentclientprotocol/codex-acp"]' /opt/legion/codex-acp/package.json)"; \
    test -s /opt/legion/claude-envoy/legion/codex-role-server.js; \
    DISPATCH_HOST=codex DISPATCH_SESSION_ID=image-check HOME=/tmp \
      /opt/legion/codex-envoy/bin/dispatch --help >/dev/null; \
    if [ -e /home/legion/.codex ] || [ -L /home/legion/.codex ]; then \
      echo "the image ships /home/legion/.codex: a build step ran Codex with its default home" >&2; \
      ls -laR /home/legion/.codex >&2; exit 1; \
    fi
USER root
RUN python3 - <<'PY'
import os
import stat
import zipfile

entries = elf_bytes = elfs = archives = 0
seen = set()
payloads = {
    "chrome_crashpad_handler", "chrome_sandbox", "libwidevinecdm.so",
    "resources.pak", "chrome_100_percent.pak", "chrome_200_percent.pak",
    "icudtl.dat", "v8_context_snapshot.bin",
}
needle = b"ChromeMain\x00"
tail = len(needle) - 1

def refuse(detail):
    raise SystemExit("browser-free image assertion: " + detail)

def walk_error(error):
    refuse(str(error))

for directory, dirs, files in os.walk("/", followlinks=False, onerror=walk_error):
    if directory == "/":
        dirs[:] = [name for name in dirs if name not in {"proc", "sys", "dev"}]
    for name in dirs + files:
        path = os.path.join(directory, name)
        entries += 1
        parts = path.lower().split("/")
        if (path in {"/opt/chromium", "/usr/lib/chromium"}
                or "chrome-linux64" in parts or "widevinecdm" in parts
                or "ms-playwright" in parts or "legion-chrome-for-testing" in parts
                or "/.agent-browser/browsers" in path
                or "/.cache/puppeteer" in path):
            refuse("browser tree or cache at " + path)
    for name in files:
        path = os.path.join(directory, name)
        info = os.lstat(path)
        if not stat.S_ISREG(info.st_mode):
            continue
        if name in payloads:
            refuse("browser payload at " + path)
        if info.st_nlink > 1:
            if (info.st_dev, info.st_ino) in seen:
                continue
            seen.add((info.st_dev, info.st_ino))
        with open(path, "rb") as source:
            magic = source.read(4)
            if magic == b"\x7fELF":
                elfs += 1
                overlap = b""
                while chunk := source.read(1024 * 1024):
                    elf_bytes += len(chunk)
                    if needle in chunk or needle in overlap + chunk[:tail]:
                        refuse("Chrome ELF payload at " + path)
                    overlap = (overlap + chunk[-tail:])[-tail:]
            elif magic == b"PK\x03\x04":
                source.seek(0)
                # Malformed ZIPs in the Go SDK are fixtures, not usable browser archives.
                try:
                    archive = zipfile.ZipFile(source)
                except zipfile.BadZipFile:
                    continue
                archives += 1
                with archive:
                    if any("chrome-linux64/" in item.filename.lower()
                           or "widevinecdm/" in item.filename.lower()
                           for item in archive.filelist):
                        refuse("Chrome archive at " + path)
print(f"browser-free image assertion: OK; {entries} entries, {elfs} ELF files ({elf_bytes} bytes), {archives} ZIP archives; no Chrome payload or downloaded browser cache")
PY
RUN --network=none \
    --mount=type=tmpfs,target=/etc/git-cache \
    --mount=type=bind,source=packages/daemon/docker/gh-routing_test.sh,target=/tmp/gh-routing_test.sh \
    bash /tmp/gh-routing_test.sh
USER 1000:1000
COPY --chmod=0644 packages/daemon/docker/fonts/local.conf /etc/fonts/local.conf
RUN --network=none \
    --mount=type=tmpfs,target=/tmp/fontconfig-cache \
    --mount=type=bind,source=packages/daemon/docker/fonts/check.sh,target=/tmp/fonts-check.sh \
    XDG_CACHE_HOME=/tmp/fontconfig-cache sh /tmp/fonts-check.sh
ENTRYPOINT ["legion"]
