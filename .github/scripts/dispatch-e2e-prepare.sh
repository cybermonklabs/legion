#!/usr/bin/env bash
# Prepare the checkout and host inputs for the Playwright targets of a test leg's part.
#
#   .github/scripts/dispatch-e2e-prepare.sh <selection.json> <job> <leg>
#
# It reads the leg's entry in the targets job's manifest (.github/scripts/ci-targets/targets.py),
# never its labels, so a target gets a preparation by declaring it in the graph:
#   playwright     a test of the part reaches //packages/dispatch:e2e_data, as every Dispatch
#                  Playwright target does: the checkout needs node_modules, the assembled OpenAPI
#                  documents and the contracts bundle Playwright's Node runner reads. A target in
#                  the browser container needs nothing more: it uses that container's tools.
#   dispatch_host  a test of the part carries leg-prepare:dispatch-host, a Dispatch Playwright
#                  target that runs on the host: it needs the contracts bundle too, and
#                  packages/dispatch's Chromium and the pinned Postgres image, whose reference
#                  DISPATCH_E2E_PG_IMAGE is appended to GITHUB_ENV for the later steps.
#   docs_chromium  a test of the part carries leg-prepare:docs-chromium, as //docs/site:build does:
#                  its screenshots (docs/site/media/shots.ts) launch headless Chromium on the host
#                  from HOME, so it needs the Chromium of docs/site's @playwright/test. It reads its
#                  contracts from Bazel runfiles and its database from the leg's own Postgres
#                  (ci.yaml's LEGION_TEST_PG_DSN), so it needs neither the bundle nor the image.
# A part with none of them needs none of these inputs. Each shard owns its store. Each target
# receives the web dist and Go binaries through its Bazel runfiles, via
# dispatch-browser-built-inputs.sh, which also supplies DISPATCH_E2E_PG_CONNECTIONS.
# Exit codes: 0 done, 1 a failure (a missing or malformed entry, named, or a failed step), 2 usage.
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail

if (($# != 3)); then
  echo "usage: .github/scripts/dispatch-e2e-prepare.sh <selection.json> <job> <leg>" >&2
  exit 2
fi
manifest=$1 job=$2 leg=$3
fail() {
  { printf '%s' "dispatch-e2e-prepare: $job leg $leg: $*" | ci_log_command error || exit "$?"; }
  exit 1
}
[[ -f "$manifest" ]] || fail "the selection manifest $manifest does not exist"
entry=$(jq -c --arg job "$job" --arg leg "$leg" '.legs[$job][$leg] // null' "$manifest") ||
  fail "$manifest is not a selection manifest"
[[ $entry != null ]] || fail "$manifest holds no entry for $job leg $leg"
facts=$(jq -r '[.playwright, .dispatch_host, .docs_chromium] | if all(type == "boolean") then map(tostring) | join(" ") else empty end' <<<"$entry")
[[ -n $facts ]] ||
  fail "the entry for $job leg $leg holds no boolean playwright, dispatch_host and docs_chromium: $entry"
read -r playwright dispatch_host docs_chromium <<<"$facts"

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$root/.github/scripts/ci-log-guard.sh"
. "$root/.github/scripts/ci-file-command.sh"
readonly root
readonly pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6

if [[ $playwright != true && $dispatch_host != true && $docs_chromium != true ]]; then
  echo "dispatch-e2e-prepare: $job leg $leg holds no Playwright target, so the leg needs none of this"
  exit 0
fi
echo "dispatch-e2e-prepare: $job leg $leg: playwright=$playwright dispatch_host=$dispatch_host docs_chromium=$docs_chromium"

cd "$root"
if [[ -d node_modules ]]; then
  echo "dispatch-e2e-prepare: the leg's node_modules is in place, so the script installs nothing"
else
  ci_log_guard bun install --frozen-lockfile --ignore-scripts
fi
# The Dispatch Playwright targets' Node runner reads the generated OpenAPI documents and the
# contracts bundle. //docs/site:build gets its contracts through Bazel runfiles, so it needs neither.
if [[ $playwright == true || $dispatch_host == true ]]; then
  bun packages/contracts/scripts/gen-api.ts
  (cd packages/contracts && bun run build:dispatch)
fi

if [[ $dispatch_host == true ]]; then
  (cd packages/dispatch && ci_log_guard bunx playwright install chromium)
  # By its literal reference, which .github/scripts/check-ci-images.sh reads.
  ci_log_guard docker pull ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6
  export DISPATCH_E2E_PG_IMAGE=$pg_image
  echo "dispatch-e2e-prepare: DISPATCH_E2E_PG_IMAGE=$DISPATCH_E2E_PG_IMAGE"
  if [[ -n "${GITHUB_ENV:-}" ]]; then
    ci_file_env DISPATCH_E2E_PG_IMAGE "$DISPATCH_E2E_PG_IMAGE"
  fi
fi

# Install the pinned copy @playwright/test resolves in the lockfile, from docs/site, as
# docs-site.yaml installs it for the Pages publish. `bunx playwright install chromium` is
# idempotent, so a leg that also holds a Dispatch host target installs it once.
if [[ $docs_chromium == true ]]; then
  (cd docs/site && ci_log_guard bunx playwright install chromium)
fi
echo "dispatch-e2e-prepare: done"
