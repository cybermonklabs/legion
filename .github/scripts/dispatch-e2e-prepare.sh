#!/usr/bin/env bash
# Prepare the checkout and host inputs for a test-x86_64 or test-browser leg's Playwright targets.
#
#   .github/scripts/dispatch-e2e-prepare.sh <part-file>
#
# A part with no //packages/dispatch:e2e_* target and no //docs/site:build needs none of these
# inputs. For a part with a dispatch browser target, the checkout needs node_modules, the assembled
# OpenAPI documents and the contracts bundle Playwright's Node runner reads. Host dispatch targets
# also need Chromium and the pinned Postgres image. Container targets use their browser container's
# tools. Each shard owns its store. //docs/site:build runs docs/site/media/shots.ts on the host, so
# it needs the same pinned Chromium; it reads its contracts from Bazel runfiles and its database
# from the leg's own Postgres (ci.yaml's LEGION_TEST_PG_DSN), so it needs neither the contracts
# bundle nor the Postgres image pull.
#
# Each target receives the web dist and Go binaries through its Bazel runfiles, via
# dispatch-browser-built-inputs.sh; that script also supplies DISPATCH_E2E_PG_CONNECTIONS.
# DISPATCH_E2E_PG_IMAGE is appended to GITHUB_ENV for host targets in later steps.
set -euo pipefail

if (($# != 1)); then
  echo "usage: .github/scripts/dispatch-e2e-prepare.sh <part-file>" >&2
  exit 2
fi
part=$1
[[ -f "$part" ]] || {
  echo "dispatch-e2e-prepare: the part file $part does not exist" >&2
  exit 1
}

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
readonly root
readonly pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6

container=0
host=0
docs_site=0
while IFS= read -r label || [[ -n "$label" ]]; do
  label=${label#@@}
  label=${label#@}
  case "$label" in
  //packages/dispatch:e2e_multiprocess | //packages/dispatch:e2e_embedder | \
    //packages/dispatch:e2e_visual | //packages/dispatch:e2e_ask_card | \
    //packages/dispatch:e2e_cross_build_previous | //packages/dispatch:e2e_cross_build_first_rollout)
    host=$((host + 1))
    ;;
  //docs/site:build)
    docs_site=1
    ;;
  //packages/dispatch:e2e_*)
    container=$((container + 1))
    ;;
  esac
done <"$part"

if ((container + host + docs_site == 0)); then
  echo "dispatch-e2e-prepare: $part holds no Playwright consumer, so the leg needs none of this"
  exit 0
fi
docs_note=""
if ((docs_site)); then
  docs_note=" and the docs site build"
fi
echo "dispatch-e2e-prepare: $part holds $container container and $host host dispatch Playwright target(s)$docs_note"

cd "$root"
if [[ -d node_modules ]]; then
  echo "dispatch-e2e-prepare: the leg's node_modules is in place, so the script installs nothing"
else
  bun install --frozen-lockfile --ignore-scripts
fi
# The dispatch e2e targets' Node runner reads the generated OpenAPI documents and the contracts
# bundle. //docs/site:build gets its contracts through Bazel runfiles, so it needs neither.
if ((container + host > 0)); then
  bun packages/contracts/scripts/gen-api.ts
  (cd packages/contracts && bun run build:dispatch)
fi

if ((host > 0)); then
  (cd packages/dispatch && bunx playwright install chromium)
  docker pull ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6
  export DISPATCH_E2E_PG_IMAGE=$pg_image
  echo "dispatch-e2e-prepare: DISPATCH_E2E_PG_IMAGE=$DISPATCH_E2E_PG_IMAGE"
  if [[ -n "${GITHUB_ENV:-}" ]]; then
    printf 'DISPATCH_E2E_PG_IMAGE=%s\n' "$DISPATCH_E2E_PG_IMAGE" >>"$GITHUB_ENV"
  fi
fi

# //docs/site:build runs docs/site/media/shots.ts, which launches headless Chromium on the host and
# reads the browser from HOME. Install the pinned copy @playwright/test resolves in the lockfile,
# from docs/site, as docs-site.yaml installs it for the Pages publish. `bunx playwright install
# chromium` is idempotent, so a leg that also holds a dispatch host target installs it once.
if ((docs_site)); then
  (cd docs/site && bunx playwright install chromium)
fi
echo "dispatch-e2e-prepare: done"
