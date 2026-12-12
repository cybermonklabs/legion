#!/usr/bin/env bash
# The one preparation every test-x86_64 and test-browser leg of ci.yaml runs before its
# `bazel test`: what the leg's Playwright consumers read from the checkout and the machine, made
# once for the leg, in place of the binaries, dashboard, multiprocess, embedder, ask-card and
# visual jobs' steps of dispatch-browser.yaml.
#
#   .github/scripts/dispatch-e2e-prepare.sh <part-file>
#   .github/scripts/dispatch-e2e-prepare.sh --check-store <part-file>
#
# <part-file> is the leg's part: the labels its `bazel test` runs, one a line. The script reads it
# and does nothing for a part that holds no Playwright consumer, a test of //packages/dispatch
# whose name starts with e2e_. It decides from the part, so no step condition reads it.
#
# For a part that holds one, it makes, in this order:
#   - node_modules: the leg's, never another over it. A leg whose part holds a test with
#     @bun_checkout in its data publishes that install into the checkout before this script, and
#     any other leg runs the plain install; where the checkout holds none, this script runs the
#     plain one (`bun install --frozen-lockfile --ignore-scripts`).
#   - the assembled OpenAPI document (packages/contracts/scripts/gen-api.ts), which
#     visual-guard.ts reads, and contracts' dispatch bundle (`bun run build:dispatch`), which
#     Playwright's Node runner reads before the config loads;
#   - the dashboard, packages/dispatch/web/dist (`bun run build:web`), stamped with DISPATCH_BUILD:
#     web/vite.config.ts takes DISPATCH_BUILD, then GITHUB_SHA, then the clock, so the script sets
#     it to the tested commit (`git rev-parse HEAD`) unless the caller set one, and no target's
#     dashboard carries the clock;
#   - for a target that runs in the browser image's container (a shard or an alone target): the
#     static binaries its suite script executes in place of building
#     (packages/envoy/out/dispatch-e2e-broker: dispatch, dev-oidc-issuer, requestseed, natsd,
#     broker), built with CGO_ENABLED=0;
#   - for a target that runs Playwright on the host runner (e2e_multiprocess, e2e_embedder,
#     e2e_visual, e2e_ask_card and the cross-build pair): the server run-server.sh executes
#     (packages/envoy/dispatch-e2e), Playwright's Chromium, and a pull of the stacks' Postgres
#     image, exported as DISPATCH_E2E_PG_IMAGE;
#   - the connection limit each stack's Postgres must allow
#     (`go run ./internal/dispatch/store/cmd/connections`), exported as
#     DISPATCH_E2E_PG_CONNECTIONS;
#   - for a shard target: the S3-compatible file store its stacks upload to, `weed server` on port
#     18333 with its directory and log under $RUNNER_TEMP, waited for as the shard job waited
#     (dispatch-browser-wait-for-store.sh), its address exported as
#     DISPATCH_E2E_FILE_STORE_ENDPOINT. Each shard target names its own bucket.
#
# Each exported variable is also appended to $GITHUB_ENV where the runner sets it, so the leg's
# later steps hold it and the targets inherit it (env_inherit in packages/dispatch/BUILD.bazel).
#
# --check-store, after the leg's run: where the part holds a shard target, the check that no write
# grew the file store's collection (packages/envoy/internal/tests3/one-collection.sh), as the shard
# job's last step made it; otherwise nothing.
#
# It needs git, bun and go on PATH, docker on a host runner and weed in the browser container.
set -euo pipefail

usage() {
  echo "usage: .github/scripts/dispatch-e2e-prepare.sh [--check-store] <part-file>" >&2
  exit 2
}

check_store=
if [[ "${1:-}" == --check-store ]]; then
  check_store=1
  shift
fi
(($# == 1)) || usage
part=$1
[[ -f "$part" ]] || {
  echo "dispatch-e2e-prepare: the part file $part does not exist" >&2
  exit 1
}

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
readonly root
readonly pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:64a2ade09b1bf637379a33e12fac971605d4ff6e0e3a7eba02ef3006c855b215
readonly store=http://127.0.0.1:18333

# The part's Playwright consumers, sorted by where they run.
container=0
host=0
shard=0
while IFS= read -r label || [[ -n "$label" ]]; do
  label=${label#@@}
  label=${label#@}
  case "$label" in
  //packages/dispatch:e2e_multiprocess | //packages/dispatch:e2e_embedder | \
    //packages/dispatch:e2e_visual | //packages/dispatch:e2e_ask_card | \
    //packages/dispatch:e2e_cross_build_previous | //packages/dispatch:e2e_cross_build_first_rollout)
    host=$((host + 1))
    ;;
  //packages/dispatch:e2e_*_shard_[0-9]*)
    container=$((container + 1))
    shard=$((shard + 1))
    ;;
  //packages/dispatch:e2e_*)
    container=$((container + 1))
    ;;
  esac
done <"$part"

if [[ -n "$check_store" ]]; then
  if ((shard == 0)); then
    echo "dispatch-e2e-prepare: $part holds no shard target, so no file store ran"
    exit 0
  fi
  : "${RUNNER_TEMP:?the log of the file store is under RUNNER_TEMP, which the runner sets}"
  cd "$root"
  exec packages/envoy/internal/tests3/one-collection.sh check dispatch-e2e-objects "$RUNNER_TEMP/weed.log"
fi

if ((container + host == 0)); then
  echo "dispatch-e2e-prepare: $part holds no Playwright consumer, so the leg needs none of this"
  exit 0
fi
echo "dispatch-e2e-prepare: $part holds $container container and $host host Playwright target(s), $shard of them shard targets"

# export_env <name> <value>: exports it here and for the leg's later steps.
export_env() {
  export "$1=$2"
  echo "dispatch-e2e-prepare: $1=$2"
  if [[ -n "${GITHUB_ENV:-}" ]]; then
    printf '%s=%s\n' "$1" "$2" >>"$GITHUB_ENV"
  fi
}

cd "$root"
if [[ -d node_modules ]]; then
  echo "dispatch-e2e-prepare: the leg's node_modules is in place, so the script installs nothing"
else
  bun install --frozen-lockfile --ignore-scripts
fi
bun packages/contracts/scripts/gen-api.ts
(cd packages/contracts && bun run build:dispatch)

DISPATCH_BUILD=${DISPATCH_BUILD:-$(git rev-parse HEAD)}
export DISPATCH_BUILD
echo "dispatch-e2e-prepare: the dashboard's build marker is DISPATCH_BUILD=$DISPATCH_BUILD"
(cd packages/dispatch && bun run build:web)
[[ -f packages/dispatch/web/dist/THIRD_PARTY_NOTICES.txt ]] || {
  echo "dispatch-e2e-prepare: the dashboard build wrote no web/dist/THIRD_PARTY_NOTICES.txt" >&2
  exit 1
}

if ((container > 0)); then
  bin=$root/packages/envoy/out/dispatch-e2e-broker
  mkdir -p "$bin"
  (
    cd packages/envoy
    CGO_ENABLED=0 go build -ldflags='-s -w' -o "$bin/" ./cmd/dispatch ./cmd/dev-oidc-issuer ./internal/cipher/ciphertest/requestseed ./internal/testnats/cmd/natsd
    CGO_ENABLED=0 go build -ldflags='-s -w' -o "$bin/broker" ./cmd/cipherd
  )
fi
if ((host > 0)); then
  (cd packages/envoy && go build -o ./dispatch-e2e ./cmd/dispatch)
  (cd packages/dispatch && bunx playwright install chromium)
  docker pull ghcr.io/cybermonklabs/legion/ci@sha256:64a2ade09b1bf637379a33e12fac971605d4ff6e0e3a7eba02ef3006c855b215
  export_env DISPATCH_E2E_PG_IMAGE "$pg_image"
fi

connections=$(cd packages/envoy && go run ./internal/dispatch/store/cmd/connections)
[[ "$connections" =~ ^[1-9][0-9]*$ ]] || {
  echo "dispatch-e2e-prepare: go run ./internal/dispatch/store/cmd/connections printed '$connections', not a positive whole number" >&2
  exit 1
}
export_env DISPATCH_E2E_PG_CONNECTIONS "$connections"

if ((shard > 0)); then
  : "${RUNNER_TEMP:?the directory and log of the file store go under RUNNER_TEMP, which the runner sets}"
  mkdir -p "$RUNNER_TEMP/weed"
  nohup weed server -s3 -dir="$RUNNER_TEMP/weed" -ip=127.0.0.1 -s3.port=18333 \
    -volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024 \
    -master.raftHashicorp -master.raftBootstrap \
    >"$RUNNER_TEMP/weed.log" 2>&1 &
  .github/scripts/dispatch-browser-wait-for-store.sh
  export_env DISPATCH_E2E_FILE_STORE_ENDPOINT "$store"
fi
echo "dispatch-e2e-prepare: done"
