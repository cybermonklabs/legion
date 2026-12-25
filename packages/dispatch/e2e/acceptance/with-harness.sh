#!/usr/bin/env bash




set -uo pipefail

if [[ $# -eq 0 ]]; then
  printf 'usage: with-harness.sh <command> [argument…]\n' >&2
  exit 2
fi

exports="$(mktemp)"
errors="$(mktemp)"
harness=""

cleanup() {
  if [[ -n "$harness" ]]; then
    kill "$harness" 2>/dev/null
    wait "$harness" 2>/dev/null
    if ! grep -q '^export DISPATCH_E2E_REUSE_SERVERS=1$' "$exports"; then
      printf 'the harness stopped before it was up:\n' >&2
      cat -- "$errors" >&2
    fi
  fi
  rm -f -- "$exports" "$errors"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

bun e2e/harness-up.ts >"$exports" 2>"$errors" &
harness=$!

until grep -q '^export DISPATCH_E2E_REUSE_SERVERS=1$' "$exports"; do
  if ! kill -0 "$harness" 2>/dev/null; then
    exit 1
  fi
  sleep 1
done

# shellcheck disable=SC1090 # the stack's own exports, written by e2e/harness-up.ts above
. "$exports"

"$@"
