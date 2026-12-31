#!/usr/bin/env bash
set -euo pipefail

keep() {
  local status=$? out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel sets TEST_UNDECLARED_OUTPUTS_DIR} path
  local paths=(docs/site/media/.work/harness docs/site/media/.work/failed-shots)
  if [[ ${DOCS_SITE_KEEP_SITE:-} == 1 ]]; then
    local site_paths=(docs/site/dist docs/site/public/media docs/site/media/.work/time-elements)
    if ((status == 0)); then
      for path in "${site_paths[@]}"; do
        if [[ ! -d $path ]]; then
          printf 'bazel-build.sh: missing output %s\n' "$path" >&2
          status=1
        fi
      done
    fi
    paths+=("${site_paths[@]}")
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
printf 'census docs media begins %(%s)T\n' -1
bash packages/dispatch/e2e/tools/dispatch-browser-built-inputs.sh \
  --web-dist "$BUN_RUNNER_RUNFILE_ONLY_WEB_DIST" \
  --binaries "$BUN_RUNNER_RUNFILE_ONLY_E2E_BINARIES" \
  -- bun run docs:media
printf 'census docs build begins %(%s)T\n' -1
DOCS_REFERENCE_BINARIES="$test_runfiles/$BUN_RUNNER_RUNFILE_ONLY_DOCS_REFERENCE_BINARIES" \
  DOCS_BROKER_REFERENCE="$test_runfiles/$BUN_RUNNER_RUNFILE_ONLY_DOCS_BROKER_REFERENCE" \
  bun run docs:build
printf 'census docs build ends %(%s)T\n' -1
test -s docs/site/dist/THIRD_PARTY_NOTICES.txt
