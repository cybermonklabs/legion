#!/bin/bash
set -euo pipefail
project=chromium
# pick prints the specs of a lane; the project it sets stays in the substitution's subshell.
pick() {
  project=webkit
  printf '%s\n' e2e/a.e2e.ts
}
specs=$(pick)
bunx playwright test --config e2e/playwright.config.ts --project="$project" $specs
