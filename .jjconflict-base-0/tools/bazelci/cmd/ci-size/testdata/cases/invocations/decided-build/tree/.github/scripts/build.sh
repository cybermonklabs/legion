#!/bin/bash
set -euo pipefail
case "${1:-}" in
previous) variable=PREVIOUS_BUILD target=e2e_previous ;;
first-rollout) variable=FIRST_BUILD target=e2e_first ;;
*) exit 2 ;;
esac
build=$1
dir=${!variable:-}
if [[ "$build" == first-rollout ]]; then
  export DISPATCH_E2E_FIRST=1
fi
export DISPATCH_E2E_DIR="$dir"
bunx playwright test --config e2e/playwright.config.ts --output "e2e/test-results/$target"
