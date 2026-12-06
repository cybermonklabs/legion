#!/usr/bin/env bash
# Runs `bun install --frozen-lockfile` in the directory it is started in, in at most two attempts.
# Pass the time limit in seconds for each attempt first; each argument after it is passed on to
# that command (such as --ignore-scripts or --filter <pattern>):
#   .github/scripts/install-frozen-bun.sh <seconds> [<bun install argument>...]
# Retry only a timeout or a transient registry error: a refused, reset or closed connection, or a
# 408 (a request timeout), a 429 or a 5xx answer. Each attempt has a 5 s kill grace.
# Its cases are in .github/scripts/setup-fetch.test.sh.
set -euo pipefail

if [[ $# -lt 1 || ! $1 =~ ^[1-9][0-9]*$ ]]; then
  printf '::error::Usage: %s <positive integer seconds> [<bun install argument>...]\n' "${0##*/}" >&2
  exit 2
fi
seconds=$1
shift
command=(bun install --frozen-lockfile "$@")

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

for attempt in 1 2; do
  printf '%s: attempt %s of 2.\n' "${command[*]}" "$attempt" >&2
  # Use regular files so a child that inherits a stream cannot hold a logging pipe open.
  out="$work/$attempt.out"
  err="$work/$attempt.err"
  status=0
  LC_ALL=C timeout --verbose --kill-after=5s "${seconds}s" "${command[@]}" \
    > "$out" 2> "$err" || status=$?
  cat -- "$out"
  cat -- "$err" >&2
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
    -e '^error: GET [^[:space:]]+ - (408|429|5[0-9]{2})([[:space:]]|$)' "$err"; then
    reason='Bun reported a transient registry error'
  else
    reason='no retryable diagnostic'
    retry=false
  fi

  if [ "$attempt" -eq 2 ] || [ "$retry" = false ]; then
    printf '::error::%s failed on attempt %s of 2 (exit %s): %s.\n' \
      "${command[*]}" "$attempt" "$status" "$reason" >&2
    exit "$status"
  fi
  printf '::warning::%s will retry: %s.\n' "${command[*]}" "$reason" >&2
done
