#!/usr/bin/env bash
# The command of //docs/site:build, from the root of its copy (bazel/bun/runner.sh): the site's
# screenshots (`bun run docs:media`), its build (`bun run docs:build`, which generates the reference
# pages and writes dist/THIRD_PARTY_NOTICES.txt), then the public-only private-name scan of dist/.
#
# The copy is gone when the test ends, so what a reader needs of it is kept in Bazel's undeclared
# outputs ($TEST_UNDECLARED_OUTPUTS_DIR, which Bazel keeps as the target's test.outputs), pass or
# fail:
# - always, the harness's process logs and each failed shot's page (docs/site/media/.work/harness,
#   docs/site/media/.work/failed-shots), which are small and say why a run failed;
# - with DOCS_SITE_KEEP_SITE=1, which docs-site.yaml passes (--test_env), the built site
#   (docs/site/dist), the screenshots (docs/site/public/media) and their time elements
#   (docs/site/media/.work/time-elements), which that workflow uploads and publishes. A test leg of
#   ci.yaml keeps none of these: its run publishes nothing.
# Each is kept under its path from the root.
set -euo pipefail

keep() {
  local status=$? out=${TEST_UNDECLARED_OUTPUTS_DIR:-} paths path
  if [ -z "$out" ]; then
    echo "bazel-build.sh: no TEST_UNDECLARED_OUTPUTS_DIR, so nothing of the copy is kept" >&2
    exit "$status"
  fi
  paths=(docs/site/media/.work/harness docs/site/media/.work/failed-shots)
  if [ "${DOCS_SITE_KEEP_SITE:-}" = 1 ]; then
    paths+=(docs/site/dist docs/site/public/media docs/site/media/.work/time-elements)
  fi
  for path in "${paths[@]}"; do
    [ -e "$path" ] || continue
    mkdir -p "$out/$(dirname "$path")"
    cp -RL "$path" "$out/$path" || { echo "bazel-build.sh: could not keep $path" >&2; status=1; }
  done
  exit "$status"
}
trap keep EXIT

bun run docs:media
bun run docs:build
ls -l docs/site/dist/THIRD_PARTY_NOTICES.txt
PRIVATE_NAME_PUBLIC_ONLY=yes .github/scripts/check-private-names.sh docs/site/dist
