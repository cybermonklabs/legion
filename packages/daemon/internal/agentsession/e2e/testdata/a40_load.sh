#!/usr/bin/env bash
# Run from the checkout root. LEGION_TEST_PG_DSN must name a private Postgres instance.
set -euo pipefail
: "${LEGION_TEST_PG_DSN:?}"
root=$PWD
out=$(realpath "$1")
mkdir -p "$out"
e2e=packages/daemon/internal/agentsession/e2e
fixtures=$(realpath "$(dirname "$0")")
export GOFLAGS=-p=2
export LEGION_HARNESS_E2E_HARNESS="$out/legion-harness"
export LEGION_HARNESS_E2E_TOOLWRAP="$out/legion-toolwrap"
export LEGION_HARNESS_E2E_MOCKMODEL="$out/mockmodel"
python3 - "$root" "$e2e" "$fixtures" "$out/overlay.json" <<'PY'
import json, sys
from pathlib import Path
root, e2e, fixtures, dest = map(Path, sys.argv[1:])
e2e = root / e2e
replacements = {
    e2e / 'a40_load_test.go': fixtures / 'a40_load_test.go.txt',
    root / 'packages/daemon/cmd/legion-harness/a40_probe.go': fixtures / 'a40_probe.go.txt',
}
for source in replacements.values():
    if not source.is_file():
        raise FileNotFoundError(source)
dest.write_text(json.dumps({'Replace': {str(k): str(v) for k, v in replacements.items()}}))
PY

time go build -overlay "$out/overlay.json" -o "$LEGION_HARNESS_E2E_HARNESS" ./packages/daemon/cmd/legion-harness
time go build -o "$LEGION_HARNESS_E2E_TOOLWRAP" ./packages/daemon/cmd/legion-toolwrap
time go build -o "$LEGION_HARNESS_E2E_MOCKMODEL" "./$e2e/mockmodel"
time go test -c -overlay "$out/overlay.json" -o "$out/load.test" "./$e2e"
export A40_TOOL_BYTES=${A40_TOOL_BYTES:-10485760}
result=0
for A40_MODE in ${A40_MODES:-run split}; do
  for A40_TURNS in ${A40_COUNTS:-8 32 112}; do
    for A40_TOKENS in ${A40_WINDOWS:-30000 100000 200000}; do
      export A40_MODE A40_TURNS A40_TOKENS
      export A40_PROFILES="$out/$A40_MODE-$A40_TURNS-$A40_TOKENS"
      mkdir -p "$A40_PROFILES"
      printf '=== A40 workload: %s turns=%s tokens=%s toolBytes=%s\n' "$A40_MODE" "$A40_TURNS" "$A40_TOKENS" "$A40_TOOL_BYTES"
      if (cd "$e2e" && time "$out/load.test" -test.v -test.run '^TestActiveLoadMemory$' -test.timeout 13m) 2>&1 | tee "$A40_PROFILES/test.log"; then
        # A zero exit without a selected test is not evidence.
        if ! grep -Fqx -- 'PASS' "$A40_PROFILES/test.log" || ! grep -Fq 'phase=soft-compaction' "$A40_PROFILES/test.log"; then
          echo 'UNKNOWN: missing active-load witness or samples'
          result=1
          continue
        fi
        for profile in "$A40_PROFILES"/*.pb.gz; do
          printf '=== A40 profile: %s\n' "${profile#"$out/"}"
          go tool pprof -top -nodecount=10 -sample_index=inuse_space "$LEGION_HARNESS_E2E_HARNESS" "$profile" || result=1
          go tool pprof -top -nodecount=10 -sample_index=alloc_space "$LEGION_HARNESS_E2E_HARNESS" "$profile" || result=1
        done
      else
        result=1
      fi
    done
  done
done
exit "$result"
