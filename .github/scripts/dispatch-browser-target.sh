#!/usr/bin/env bash
# What each Dispatch browser target of packages/dispatch/BUILD.bazel runs before its leg, and where
# it runs the leg: on the runner, or in the pinned browser image.
#
#   .github/scripts/dispatch-browser-target.sh [--in-image] <binaries> <dashboard> -- <command> [<argument>...]
#
# <binaries> is the runfile e2e-bin/dispatch of //packages/dispatch:e2e_binaries: the directory
# that holds it holds the six Go binaries the stacks run. <dashboard> is
# //packages/dispatch:e2e_dashboard, the directory //packages/envoy/scripts:dispatch_head_build
# writes, whose web/ is this tree's dashboard. The target passes both as
# $${TEST_SRCDIR}/$(rlocationpath ...), which bazel/sh/checkout.sh expands, and runs this from
# packages/dispatch.
#
# It places what the suite reads from the checkout, under one lock, so targets that start at once
# place each thing once. Each copy is replaced only where it differs from what the target holds, so
# a target that places it again changes nothing under a leg that is reading it.
#   - The binaries go to packages/envoy/out/dispatch-e2e-broker, the one directory
#     e2e/run-broker.sh serves, as files of their own: run-broker.sh writes its secrets file there,
#     and Bazel's outputs are read-only.
#   - The dashboard goes to packages/dispatch/web/dist, the path the harness serves to every
#     process.
#   - The contracts' dist, which Playwright's Node runner reads, is built by
#     `bun run build:dispatch` in packages/contracts, again when the contracts' sources differ
#     from the ones it was built from.
#   - The OpenAPI documents are assembled from their committed entries before contracts build.
#
# It refuses a DISPATCH_E2E_PG_CONNECTIONS other than the number the connections binary prints.
# The configuration fixes that value (.github/ci/configurations.json), so no run reads a job's
# output for it; the binary is the store's own count, which a change to the store's pools moves.
#
# Then it exports what every leg reads: the binaries' paths; the leg's JSON report,
# playwright-report.json at the top of $TEST_UNDECLARED_OUTPUTS_DIR, which Bazel keeps as
# test.outputs/playwright-report.json and the cache's upload reads for a row that failed before it
# passed (PLAYWRIGHT_JSON_OUTPUT_FILE; the leg names the json reporter); a HOME of the test's own;
# and a TMPDIR of its own under /tmp, which it removes when the leg ends. The harness puts each
# stack's Postgres socket under TMPDIR (e2e/harness-postgres.ts, socketUrl), and a unix socket's
# path holds at most 107 bytes, which a path under Bazel's TEST_TMPDIR passes: 168 bytes in run
# 47736009707. So the leg runs as a child of this script, which removes that directory after it.
#
# --in-image runs the command in the browser image of .github/ci-images.yaml, by its digest: a leg
# that launches Firefox or WebKit runs where those browsers have the libraries and the fonts they
# were measured with (.github/docker/browser.Dockerfile), with the image's PostgreSQL and weed. The
# container shares the runner's network, so the stacks bind 127.0.0.1 as everywhere else, and it
# mounts the checkout and Bazel's output base at their own paths, so the command, the pinned Bun
# and the install that bazel/tools/with-tools.sh placed in the checkout resolve there as here.
# .github/ci-notes/dispatch-browser.md#what-a-browser-target-runs says why.
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-target.sh takes the binaries, the dashboard and the leg's" \
    "command: .github/scripts/dispatch-browser-target.sh [--in-image] <binaries> <dashboard>" \
    "-- <command> [<argument>...]. It was given: $*" >&2
  exit 2
}

in_image=false
if [ "${1:-}" = --in-image ]; then
  in_image=true
  shift
fi
[ "$#" -ge 4 ] && [ "$3" = -- ] || usage "$@"
binaries=$(dirname "$1")
dashboard=$2
shift 3

: "${TEST_TMPDIR:?a browser target runs under bazel test, which sets TEST_TMPDIR}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?a browser target runs under bazel test, which sets TEST_UNDECLARED_OUTPUTS_DIR}"
root=$(cd "$(dirname "$0")/../.." && pwd)
broker_dir=$root/packages/envoy/out/dispatch-e2e-broker
dist=$root/packages/dispatch/web/dist
contracts=$root/packages/contracts

for binary in broker connections dev-oidc-issuer dispatch natsd requestseed; do
  [ -x "$binaries/$binary" ] || { echo "dispatch-browser-target.sh: $binaries holds no executable $binary" >&2; exit 2; }
done
[ -f "$dashboard/web/index.html" ] || { echo "dispatch-browser-target.sh: $dashboard holds no web/index.html" >&2; exit 2; }

# The lock is the runner's, not the checkout's, as bazel/tools/with-tools.sh's is: it outlives no
# run, and two checkouts on one machine place into two trees.
exec 9>/tmp/legion-dispatch-e2e-place.lock
flock 9
mkdir -p "$broker_dir"
for binary in broker dev-oidc-issuer dispatch natsd requestseed; do
  cmp -s "$binaries/$binary" "$broker_dir/$binary" || install -m 0755 "$binaries/$binary" "$broker_dir/$binary"
done
if ! diff -rq "$dashboard/web" "$dist" >/dev/null 2>&1; then
  rm -rf "$dist"
  mkdir -p "$(dirname "$dist")"
  cp -R "$dashboard/web" "$dist"
  chmod -R u+w "$dist"
fi
openapi_sources=$(cd "$contracts" && find schemas/dispatch-openapi schemas/dispatch-openapi-v2 scripts/gen-api.ts scripts/openapi-files.ts -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum)
if [ ! -f "$contracts/schemas/dispatch-openapi.json" ] ||
  [ ! -f "$contracts/schemas/dispatch-openapi-v2.json" ] ||
  [ "$(cat "$contracts/dist/.dispatch-e2e-openapi-sources" 2>/dev/null)" != "$openapi_sources" ]; then
  (cd "$root" && bun packages/contracts/scripts/gen-api.ts)
  mkdir -p "$contracts/dist"
  printf '%s\n' "$openapi_sources" > "$contracts/dist/.dispatch-e2e-openapi-sources"
fi
sources=$(cd "$contracts" && find package.json src -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum)
if [ "$(cat "$contracts/dist/.dispatch-e2e-sources" 2>/dev/null)" != "$sources" ]; then
  (cd "$contracts" && bun run build:dispatch)
  printf '%s\n' "$sources" > "$contracts/dist/.dispatch-e2e-sources"
fi
exec 9>&-

if [ -n "${DISPATCH_E2E_PG_CONNECTIONS:-}" ]; then
  counted=$("$binaries/connections")
  if [ "$counted" != "$DISPATCH_E2E_PG_CONNECTIONS" ]; then
    echo "::error::DISPATCH_E2E_PG_CONNECTIONS is $DISPATCH_E2E_PG_CONNECTIONS, and the store's" \
      "connections command prints $counted: write --test_env=DISPATCH_E2E_PG_CONNECTIONS=$counted" \
      "in this target's configuration of .github/ci/configurations.json" >&2
    exit 1
  fi
fi

export DISPATCH_E2E_SERVER_BIN=$broker_dir/dispatch
export DISPATCH_E2E_ISSUER_BIN=$broker_dir/dev-oidc-issuer
export DISPATCH_E2E_BROKER_BIN_DIR=$broker_dir
export PLAYWRIGHT_JSON_OUTPUT_FILE=$TEST_UNDECLARED_OUTPUTS_DIR/playwright-report.json
export HOME=$TEST_TMPDIR/home
mkdir -p "$HOME"
tmp=$(mktemp -d /tmp/dispatch-e2e.XXXXXX)
export TMPDIR=$tmp
container=""
child=""
cleanup() {
  [ -z "$container" ] || docker rm -f -v "$container" >/dev/null 2>&1 || true
  rm -rf -- "$tmp"
}
# A signal to this script reaches the leg too, as it did when the script exec'd the leg.
trap cleanup EXIT
trap '[ -z "$child" ] || kill -TERM "$child" 2>/dev/null || true; exit 143' TERM
trap '[ -z "$child" ] || kill -INT "$child" 2>/dev/null || true; exit 130' INT

status=0
if [ "$in_image" = false ]; then
  "$@" &
  child=$!
  wait "$child" || status=$?
  exit "$status"
fi

# Bazel's output base, which holds the runfiles, the test's own directories and the external
# repositories the placed install links into.
srcdir=$(readlink -f "$TEST_SRCDIR")
base=${srcdir%%/execroot/*}
[ "$base" != "$srcdir" ] || { echo "dispatch-browser-target.sh: $srcdir is under no execroot" >&2; exit 2; }
bun_dir=$(dirname "$(command -v bun)")
forward=()
while IFS= read -r name; do
  forward+=(-e "$name")
done < <(env | sed -n 's/^\(\(DISPATCH_E2E\|PLAYWRIGHT\|PWTEST\|TEST\)_[A-Za-z0-9_]*\)=.*/\1/p')
for name in CI GITHUB_ACTIONS HOME TMPDIR LC_ALL LANG; do
  forward+=(-e "$name")
done
# A name of its own, so the trap stops this container however the test ends: Bazel's timeout
# signals this script, and a container whose `docker run` client is killed keeps running.
container=dispatch-e2e-$$-$(date +%s%N)
# The runner's four CPUs and all but a gigabyte of its 16 GB, which a leg had in the job that ran
# it in this image before. TMPDIR is mounted at its own path, as the checkout and the output base
# are.
docker run --name "$container" --rm --init --ipc=host --network host \
  --user "$(id -u):$(id -g)" --cpus 4 --memory 15g \
  -v "$root:$root" -v "$base:$base" -v "$tmp:$tmp" -w "$PWD" \
  -e "PATH=$bun_dir:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" \
  "${forward[@]}" \
  ghcr.io/cybermonklabs/legion/ci@sha256:874abdf916b49e8cb057dbc8ab1e0bfcc950e2123193362628ade1ef2cbccafc \
  "$@" &
child=$!
wait "$child" || status=$?
exit "$status"
