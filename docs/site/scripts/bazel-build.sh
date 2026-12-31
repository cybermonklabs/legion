#!/usr/bin/env bash
set -euo pipefail

keep() {
  local status=$? out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel sets TEST_UNDECLARED_OUTPUTS_DIR} path
  local paths=(docs/site/media/.work/harness docs/site/media/.work/failed-shots)
  local outputs=(docs/site/dist docs/site/media/.work/time-elements)
  local shots=(docs/site/public/media/dispatch docs/site/public/media/legion)
  if ((status == 0)); then
    for path in "${outputs[@]}"; do
      if [[ ! -d $path ]]; then
        printf 'bazel-build.sh: missing output %s\n' "$path" >&2
        status=1
      fi
    done
    for path in "${shots[@]}"; do
      if [[ ! -d $path || -z $(find "$path" -type f -name '*.png' -size +0c -print -quit) ]]; then
        printf 'bazel-build.sh: no screenshot in %s\n' "$path" >&2
        status=1
      fi
    done
  fi
  if [[ ${DOCS_SITE_KEEP_SITE:-} == 1 ]]; then
    paths+=(docs/site/dist docs/site/public/media docs/site/media/.work/time-elements)
  fi
  for path in "${paths[@]}"; do
    [[ -e $path ]] || continue
    if ! mkdir -p -- "$out/$(dirname -- "$path")" || ! cp -RL -- "$path" "$out/$path"; then
      printf 'bazel-build.sh: could not keep %s\n' "$path" >&2
      status=1
    fi
  done
  exit "$status"
}
trap keep EXIT

test_runfiles=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}
bash packages/dispatch/e2e/tools/dispatch-browser-built-inputs.sh \
  --web-dist "$BUN_RUNNER_RUNFILE_ONLY_WEB_DIST" \
  --binaries "$BUN_RUNNER_RUNFILE_ONLY_E2E_BINARIES" \
  -- bun run docs:media
DOCS_REFERENCE_BINARIES="$test_runfiles/$BUN_RUNNER_RUNFILE_ONLY_DOCS_REFERENCE_BINARIES" \
  DOCS_BROKER_REFERENCE="$test_runfiles/$BUN_RUNNER_RUNFILE_ONLY_DOCS_BROKER_REFERENCE" \
  bun run docs:build
test -s docs/site/dist/THIRD_PARTY_NOTICES.txt
find docs/site/public/media/legion -type f -name '*.png' -exec truncate -s 0 {} +
