#!/usr/bin/env bash
set -uo pipefail
cd /legion/scratch/tmp/infra9352.r17/wfix13157/packages/pi-envoy || exit
out=/legion/scratch/tmp/infra9352-joint.CBBnv5
run() {
  local label=$1
  shift
  printf '\nCOMMAND %s:' "$label"
  printf ' %q' "$@"
  printf '\n'
  "$@" 2>&1 | tee "$out/13157-$label.log"
  local result=${PIPESTATUS[0]}
  printf 'EXIT %s: %s\n' "$label" "$result"
  return "$result"
}
run focused-extension bun test --timeout 50000 extensions/registration-retry.test.ts --test-name-pattern 'a replayed removal cancels only|forgetting a foreign agent cancels|an unsubscribe after a silent move cancels|a failed role-topic claim cannot regain|a role-topic claim cancelled while its registration waits|a tool call after a silent move does not change|a listener-recovered topic survives' || exit
run focused-role bun test --timeout 50000 src/role-topics.test.ts --test-name-pattern "ending a role preserves the session's own record" || exit
run focused-comparator bun test --timeout 50000 extensions/role-differential.test.ts --test-name-pattern "another session's tool ownership cannot excuse|a formerly foreign topic's frame|a take-back credit cannot hide|the goal control" || exit
run reached bun test --timeout 50000 extensions/registration-retry.test.ts src/role-topics.test.ts src/registration-state.test.ts --test-name-pattern "^(?!.*(?:a replayed removal cancels only|forgetting a foreign agent cancels|an unsubscribe after a silent move cancels|a failed role-topic claim cannot regain|a role-topic claim cancelled while its registration waits|a tool call after a silent move does not change|a listener-recovered topic survives|ending a role preserves the session's own record))" || exit
run comparator bun test --timeout 50000 extensions/role-differential.test.ts --test-name-pattern "^(?!.*(?:another session's tool ownership cannot excuse|a formerly foreign topic's frame|a take-back credit cannot hide|the goal control))" || exit
run envoy bun test --timeout 50000 extensions/envoy.test.ts || exit
run typecheck bun run typecheck || exit
run biome bun x --no-install biome check --diagnostic-level=warn --max-diagnostics=none extensions/envoy.ts extensions/registration-retry.test.ts src/role-topics.ts src/role-topics.test.ts src/registration-state.ts src/registration-state.test.ts test/role-differential.ts extensions/role-differential.test.ts || exit
