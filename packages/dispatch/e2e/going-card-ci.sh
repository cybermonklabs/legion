#!/usr/bin/env bash
set -euo pipefail

browser=(bun x playwright test --config e2e/playwright.config.ts --project=chromium --workers=1)
no_model='without an answer model'
DISPATCH_E2E_MODELS=fake "${browser[@]}" e2e/going-agent-answer.e2e.ts e2e/going-answer.e2e.ts \
  --grep-invert "$no_model" --output e2e/test-results/e2e_going_agent/fake

env -u DISPATCH_E2E_MODELS "${browser[@]}" e2e/going-answer.e2e.ts \
  --grep "$no_model" --output e2e/test-results/e2e_going_agent/unconfigured
