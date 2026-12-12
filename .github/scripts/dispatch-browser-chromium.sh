#!/usr/bin/env bash
# Installs the Chromium that packages/dispatch's Playwright pins (bunx playwright install
# chromium, run in packages/dispatch). Pass the time limit in seconds for each attempt. The install
# runs through retry_fetch (.github/scripts/ci-retry.sh): five attempts, the last starting 150 s
# after the first, each with a 5 s kill grace after its limit, so the worst case is
# 5 x (<seconds> + 5) + 150 s.
#
# Who runs it: the step "Install Playwright Chromium" of the multiprocess and embedder jobs of
# .github/workflows/dispatch-browser.yaml;
# .github/ci-notes/dispatch-browser.md#chromium-install says why the step installs no apt package
# and why it retries at 300 s an attempt.
#
# Run from the repository root: .github/scripts/dispatch-browser-chromium.sh 300
set -euo pipefail

if [[ $# -ne 1 || ! $1 =~ ^[1-9][0-9]*$ ]]; then
  printf '::error::Usage: %s <positive integer seconds>\n' "${0##*/}" >&2
  exit 2
fi

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-retry.sh
. "$script_dir/ci-retry.sh"
cd packages/dispatch
retry_fetch "Playwright's Chromium" "$1" -- bunx playwright install chromium >&2
