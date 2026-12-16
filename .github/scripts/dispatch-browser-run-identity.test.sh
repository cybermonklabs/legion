#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source "$here/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
printf 'GITHUB_RUN_ID=123\nGITHUB_RUN_ATTEMPT=2\nGITHUB_JOB=test-browser\nRUNNER_NAME=runner\nGITHUB_SHA=abc\nOTHER=bad\n' > "$work/identity"
result=$(env -u RUNNER_TEMP -u GITHUB_RUN_ID -u OTHER LEGION_BROWSER_IDENTITY_FILE="$work/identity" \
  bash "$here/dispatch-browser-run-identity.sh" sh -c 'printf "%s %s %s %s" "${GITHUB_RUN_ID:-}" "${GITHUB_RUN_ATTEMPT:-}" "${RUNNER_TEMP-unset}" "${OTHER-unset}"')
check "the graph leg gets execution identity without inheriting the runner output layout" \
  "$(is "$result" '123 2 unset unset')"
cp "$work/identity" "$work/run-identity.env"
result=$(env -u LEGION_BROWSER_IDENTITY_FILE RUNNER_TEMP="$work" \
  bash "$here/dispatch-browser-run-identity.sh" sh -c 'printf "%s %s" "${GITHUB_RUN_ID:-}" "$RUNNER_TEMP"')
check "with no identity file named, it reads the identity from RUNNER_TEMP" "$(is "$result" "123 $work")"
summary "browser identity reaches execution without entering the action key"
