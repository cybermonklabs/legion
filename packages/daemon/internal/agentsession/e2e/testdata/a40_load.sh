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
export A40_REPEATS=${A40_REPEATS:-5}
export A40_MODES=${A40_MODES:-"run split"}
export A40_COUNTS=${A40_COUNTS:-"8 32 112"}
export A40_WINDOWS=${A40_WINDOWS:-"30000 100000 200000"}
export A40_POLICIES=${A40_POLICIES:-default}
export A40_COMPANION=${A40_COMPANION:-1}
[[ $A40_REPEATS =~ ^[1-9][0-9]*$ ]]
result=0

run_case() {
  local label=$1 forced=$2
  export A40_FORCE_GC=$forced
  export A40_PROFILES="$out/$A40_POLICY/$A40_MODE-$A40_TURNS-$A40_TOKENS/$label"
  mkdir -p "$A40_PROFILES"
  printf '=== A40 workload: policy=%s mode=%s turns=%s tokens=%s repeat=%s toolBytes=%s\n' \
    "$A40_POLICY" "$A40_MODE" "$A40_TURNS" "$A40_TOKENS" "$label" "$A40_TOOL_BYTES"
  if ! (cd "$e2e" && time "$out/load.test" -test.v -test.run '^TestActiveLoadMemory$' -test.timeout 13m) 2>&1 | tee "$A40_PROFILES/test.log"; then
    result=1
  fi
}

for A40_POLICY in $A40_POLICIES; do
  export A40_POLICY
  export LEGION_HARNESS_E2E_HARNESS="$out/legion-harness"
  case "$A40_POLICY" in
    default) ;;
    gogc[1-9]*|limit[1-9]*)
      # gogcN runs every role with GOGC=N, limitN with GOMEMLIMIT=N MiB.
      [[ $A40_POLICY =~ ^(gogc|limit)([1-9][0-9]*)$ ]] || { printf 'Unknown GC policy: %s\n' "$A40_POLICY" >&2; exit 2; }
      knob=GOGC=${BASH_REMATCH[2]}
      [[ ${BASH_REMATCH[1]} == gogc ]] || knob=GOMEMLIMIT=${BASH_REMATCH[2]}MiB
      wrapper="$out/legion-harness-$A40_POLICY"
      printf '#!/bin/bash\nexec env %q %q "$@"\n' "$knob" "$LEGION_HARNESS_E2E_HARNESS" >"$wrapper"
      chmod 0755 "$wrapper"
      export LEGION_HARNESS_E2E_HARNESS="$wrapper"
      ;;
    *) printf 'Unknown GC policy: %s\n' "$A40_POLICY" >&2; exit 2 ;;
  esac
  for A40_MODE in $A40_MODES; do
    export A40_MODE
    for A40_TURNS in $A40_COUNTS; do
      for A40_TOKENS in $A40_WINDOWS; do
        export A40_TURNS A40_TOKENS
        for ((i=1; i<=A40_REPEATS; i++)); do run_case "$i" 0; done
        if [[ $A40_COMPANION == 1 ]]; then run_case forced 1; fi
      done
    done
    if [[ ${A40_STEPS:-0} == 1 ]]; then
      printf '=== A40 step check: policy=%s mode=%s\n' "$A40_POLICY" "$A40_MODE"
      case "$A40_MODE" in run) step=Run ;; split) step=Split ;; esac
      for ((i=1; i<=A40_REPEATS; i++)); do
        if ! (cd "$e2e" && time "$out/load.test" -test.v -test.run "^TestStepOverheadReads${step}$" -test.timeout 240s) 2>&1 |
          tee "$out/$A40_POLICY/steps-$A40_MODE-$i.log"; then
          result=1
        fi
      done
    fi
  done
done

python3 "$fixtures/a40_summarize.py" "$out" || result=1
exit "$result"
