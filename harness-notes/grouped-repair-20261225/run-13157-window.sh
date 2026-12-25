#!/usr/bin/env bash
set -uo pipefail
workspace=/legion/scratch/tmp/infra9352.r17/wfix13157/packages/pi-envoy
out=/legion/scratch/tmp/infra9352-joint.CBBnv5
flock -o /legion/scratch/tmp/infra9352.build.lock bash -uo pipefail -c '
  cd "$1" || exit
  out=$2
  run() {
    local label=$1
    shift
    printf "\nCOMMAND %s:" "$label"
    printf " %q" "$@"
    printf "\n"
    "$@" 2>&1 | tee "$out/$label.log"
    local result=${PIPESTATUS[0]}
    printf "EXIT %s: %s\n" "$label" "$result"
    return "$result"
  }
  run 13157-window-green bun test --timeout 50000 extensions/registration-retry.test.ts --test-name-pattern "a return preserves only its prior role opening.s known row subjects" || exit
  run 13157-window-observation bun test --timeout 50000 extensions/role-differential.test.ts --test-name-pattern "seed 5 #117, A.s known interest row with an unknown holder"
  run 13157-window-reached bun test --timeout 50000 extensions/registration-retry.test.ts src/role-topics.test.ts src/registration-state.test.ts --test-name-pattern "^(?!.*a return preserves only its prior role opening.s known row subjects)" || exit
  run 13157-window-envoy bun test --timeout 50000 extensions/envoy.test.ts || exit
  run 13157-window-typecheck bun run typecheck || exit
  run 13157-window-biome bun x --no-install biome check --diagnostic-level=warn --max-diagnostics=none extensions/envoy.ts extensions/registration-retry.test.ts || exit
' _ "$workspace" "$out"
