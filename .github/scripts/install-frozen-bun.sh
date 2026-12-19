#!/usr/bin/env bash
# Run from the repository root. Pass the time limit in seconds for each attempt.
# Retry only a timeout or a transient registry error. Each attempt has a 5 s kill grace.
set -euo pipefail
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-guard.sh"

if [[ $# -ne 1 || ! $1 =~ ^[1-9][0-9]*$ ]]; then
  printf '::error::Usage: %s <positive integer seconds>\n' "${0##*/}" >&2
  exit 2
fi
seconds=$1

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

for attempt in 1 2; do
  printf 'bun install --frozen-lockfile: attempt %s of 2.\n' "$attempt" >&2
  # Use regular files so a child that inherits a stream cannot hold a logging pipe open.
  out="$work/$attempt.out"
  err="$work/$attempt.err"
  status=0
  LC_ALL=C timeout --verbose --kill-after=5s "${seconds}s" bun install --frozen-lockfile --ignore-scripts \
    > "$out" 2> "$err" || status=$?
  ci_log_guard cat -- "$out" "$err"
  if [ "$status" -eq 0 ]; then
    exit 0
  fi

  retry=true
  if grep -Fq 'error: lockfile had changes, but lockfile is frozen' "$err"; then
    reason='the frozen lockfile is out of date'
    retry=false
  # Bun can exit with either status. Require the signal diagnostic from timeout too.
  elif { [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; } &&
    grep -Fxq "timeout: sending signal TERM to command 'bun'" "$err"; then
    reason="the attempt reached its $seconds s time limit"
  elif grep -Eq -e '^error: Connection(Closed|Refused|Reset)([[:space:]]|$)' \
    -e '^error: GET [^[:space:]]+ - (429|5[0-9]{2})([[:space:]]|$)' "$err"; then
    reason='Bun reported a transient registry error'
  else
    reason='no retryable diagnostic'
    retry=false
  fi

  if [ "$attempt" -eq 2 ] || [ "$retry" = false ]; then
    printf '::error::bun install --frozen-lockfile failed on attempt %s of 2 (exit %s): %s.\n' \
      "$attempt" "$status" "$reason" >&2
    exit "$status"
  fi
  printf '::warning::bun install --frozen-lockfile will retry: %s.\n' "$reason" >&2
done
