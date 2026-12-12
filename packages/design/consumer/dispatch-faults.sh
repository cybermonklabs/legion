#!/usr/bin/env bash
# Each mutant lives in a fresh checkout. Run this only in the authorized builds Job.
set -e
consumer=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root=$(CDPATH='' cd -- "$consumer/../../.." && pwd)
scratch=$(mktemp -d "${TMPDIR:?}/dispatch-faults.XXXXXX")
trap 'rm -rf -- "$scratch"' EXIT

refused() {
  local name=$1 symbol=$2 diagnostic=$3 status=0
  shift 3
  printf 'FAULT CHECK %s: ' "$name"
  printf '%q ' "$@"
  printf '\n'
  "$@" > "$scratch/$name.log" 2>&1 || status=$?
  cat "$scratch/$name.log"
  local output
  output=$(<"$scratch/$name.log")
  if [[ $status -eq 0 || $output != *"$symbol"* || ! $output =~ $diagnostic ]]; then
    printf 'FAIL fault %s: exit=%s; required symbol=%s; required diagnostic=%s\n' "$name" "$status" "$symbol" "$diagnostic" >&2
    exit 1
  fi
  printf 'PASS fault %s: exit=%s; named %s; diagnostic=%s\n' "$name" "$status" "$symbol" "$diagnostic"
}

faults=(changed-baseline copied-swatch copied-token-table copied-font copied-control re-export raw-colour event-import removed-export incompatible-prop)

for fault in "${faults[@]}"; do
  copy="$scratch/$fault"
  printf 'COMMAND: git clone --depth 1 file://%s %s\n' "$root" "$copy"
  git clone --depth 1 "file://$root" "$copy"
  cd "$copy"
  printf 'COMMAND (%s): bun install --frozen-lockfile\n' "$copy"
  bun install --frozen-lockfile
  # faults.ts plants only where this names the checkout that holds it, which keeps each fault here.
  DESIGN_FAULT_CLONE="$copy" bun packages/design/consumer/faults.ts --plant-dispatch "$fault"
  case "$fault" in
    changed-baseline)
      baseline=$(<"$copy/baseline-fault-path.txt")
      git -c user.name='Design fault fixture' -c user.email='fixture@example.invalid' add -- "$baseline"
      git -c user.name='Design fault fixture' -c user.email='fixture@example.invalid' commit -m 'test: change a scratch baseline' --only -- "$baseline"
      refused "$fault" "$baseline" 'baseline-integrity' bun packages/design/consumer/faults.ts --baseline-check HEAD^
      ;;
    copied-swatch|copied-token-table|copied-font|copied-control|re-export)
      planted=$(<"$copy/dispatch-fault-path.txt")
      case "$fault" in
        copied-swatch) diagnostic='copies a shared swatch' ;;
        copied-token-table) diagnostic='copies a table with three or more shared colour roles' ;;
        copied-font) diagnostic='copies the shared font bytes' ;;
        copied-control) diagnostic='defines a shared design export' ;;
        re-export) diagnostic='re-exports a design package entry' ;;
      esac
      # Match the planted path and its finding on one line, never the summary.
      diagnostic="${planted//./\\.}:"$'[^\n]*'"$diagnostic"
      refused "$fault" "$planted" "$diagnostic" bun packages/design/src/checks/copy-search.ts --app packages/dispatch/web/scripts/design-app.ts
      ;;
    raw-colour)
      cd "$copy/packages/design/consumer"
      refused "$fault" 'StepButton.tsx' 'raw colour utility bg-white' bun driver.ts --check raw-colours
      ;;
    event-import)
      refused "$fault" 'consumer-event-fault.test.tsx' 'noRestrictedImports|restricted' bunx biome check --max-diagnostics=none packages/design/tests/consumer-event-fault.test.tsx
      ;;
    removed-export)
      cd "$copy/packages/dispatch"
      refused "$fault" 'configureDesign' 'has no exported member|no exported member' bunx tsc -b web/tsconfig.app.json web/tsconfig.test.json web/tsconfig.scripts.json e2e/tsconfig.json --force
      ;;
    incompatible-prop)
      cd "$copy/packages/dispatch"
      refused "$fault" 'CreateDocument.tsx' 'not assignable|not exist' bunx tsc -b web/tsconfig.app.json web/tsconfig.test.json web/tsconfig.scripts.json e2e/tsconfig.json --force
      ;;
  esac
  cd "$root"
  rm -rf -- "$copy"
done
printf -v fault_names '%s, ' "${faults[@]}"
printf 'PASS Dispatch faults: %s; %s planted faults refused; no skipped faults\n' "${fault_names%, }" "${#faults[@]}"
