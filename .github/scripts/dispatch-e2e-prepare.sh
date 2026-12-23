#!/usr/bin/env bash
# Prepare the checkout and host inputs for the Playwright targets of a test leg's part.
#
#   .github/scripts/dispatch-e2e-prepare.sh <selection.json> <job> <leg>
#
# It reads the leg's entry in the targets job's manifest (.github/scripts/ci-targets/targets.py),
# never its labels, so a target gets a preparation by declaring it in the graph:
#   playwright     a test of the part reaches //packages/dispatch:e2e_data, as every Dispatch
#                  Playwright target does: the checkout needs node_modules, the OpenAPI
#                  documents and the contracts bundle Playwright's Node runner reads.
#                  The setup actions provide Bazel and Bun in both CI jobs.
#   dispatch_host  a test of the part carries leg-prepare:dispatch-host, a Dispatch Playwright
#                  target that runs on the host: it needs the contracts bundle too, and
#                  packages/dispatch's Chromium and the pinned Postgres image, whose reference
#                  DISPATCH_E2E_PG_IMAGE is appended to GITHUB_ENV for the later steps.
# A part with none of them needs none of these inputs. Each shard owns its store. Each target
# receives the web dist and Go binaries through its Bazel runfiles, via
# dispatch-browser-built-inputs.sh, which also supplies DISPATCH_E2E_PG_CONNECTIONS.
# Exit codes: 0 done, 1 a failure (a missing or malformed entry, named, or a failed step), 2 usage.
set -euo pipefail

if (($# != 3)); then
  echo "usage: .github/scripts/dispatch-e2e-prepare.sh <selection.json> <job> <leg>" >&2
  exit 2
fi
manifest=$1 job=$2 leg=$3
fail() {
  echo "::error::dispatch-e2e-prepare: $job leg $leg: $*" >&2
  exit 1
}
[[ -f "$manifest" ]] || fail "the selection manifest $manifest does not exist"
entry=$(jq -c --arg job "$job" --arg leg "$leg" '.legs[$job][$leg] // null' "$manifest") ||
  fail "$manifest is not a selection manifest"
[[ $entry != null ]] || fail "$manifest holds no entry for $job leg $leg"
facts=$(jq -r '[.playwright, .dispatch_host] | if all(type == "boolean") then map(tostring) | join(" ") else empty end' <<<"$entry")
[[ -n $facts ]] ||
  fail "the entry for $job leg $leg holds no boolean playwright and dispatch_host: $entry"
read -r playwright dispatch_host <<<"$facts"

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
readonly root
readonly pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442

if [[ $playwright != true && $dispatch_host != true ]]; then
  echo "dispatch-e2e-prepare: $job leg $leg holds no Playwright target, so the leg needs none of this"
  exit 0
fi
echo "dispatch-e2e-prepare: $job leg $leg: playwright=$playwright dispatch_host=$dispatch_host"

cd "$root"
if [[ -d node_modules ]]; then
  echo "dispatch-e2e-prepare: the leg's node_modules is in place, so the script installs nothing"
else
  bun install --frozen-lockfile --ignore-scripts
fi
bazel build --config=ci //packages/contracts:api_generated
bazel_bin=$(bazel info --config=ci bazel-bin)
for version in 1 2; do
  doc="packages/contracts/generated/dispatch-api-v$version/openapi.json"
  install -D -m 0644 "$bazel_bin/packages/contracts/api_generated/$doc" "$doc"
done
(cd packages/contracts && DISPATCH_OPENAPI_PREBUILT=1 bun run build:dispatch)

if [[ $dispatch_host == true ]]; then
  (cd packages/dispatch && bunx playwright install chromium)
  # By its literal reference, which .github/scripts/check-ci-images.sh reads.
  docker pull ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442
  export DISPATCH_E2E_PG_IMAGE=$pg_image
  echo "dispatch-e2e-prepare: DISPATCH_E2E_PG_IMAGE=$DISPATCH_E2E_PG_IMAGE"
  if [[ -n "${GITHUB_ENV:-}" ]]; then
    printf 'DISPATCH_E2E_PG_IMAGE=%s\n' "$DISPATCH_E2E_PG_IMAGE" >>"$GITHUB_ENV"
  fi
fi

echo "dispatch-e2e-prepare: done"
