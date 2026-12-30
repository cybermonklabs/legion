#!/usr/bin/env bash




set -uo pipefail

if [[ $# -eq 0 ]]; then
  printf 'usage: with-harness.sh <command> [argument…]\n' >&2
  exit 2
fi

exports="$(mktemp)"
errors="$(mktemp)"
harness=""
ready=false

cleanup() {
  if [[ -n "$harness" ]]; then
    kill "$harness" 2>/dev/null
    wait "$harness" 2>/dev/null
    if ! "$ready"; then
      printf 'the harness stopped before it was up:\n' >&2
      cat -- "$errors" >&2
    fi
  fi
  rm -f -- "$exports" "$errors"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

exec {harness_output}< <(exec bun e2e/harness-up.ts 2>"$errors")
harness=$!

while IFS= read -r -u "$harness_output" line; do
  printf '%s\n' "$line" >>"$exports" || exit 1
  if [[ $line == 'export DISPATCH_E2E_REUSE_SERVERS=1' ]]; then
    ready=true
    break
  fi
done
"$ready" || exit 1

# shellcheck disable=SC1090 # the stack's own exports, written by e2e/harness-up.ts above
. "$exports"

"$@"
