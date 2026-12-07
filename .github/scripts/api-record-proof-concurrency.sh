#!/usr/bin/env bash
# Eight processes, 25 real gh_read calls each, beside an unfinished/plain-line writer.
# FIFOs release the callers and plain writer by events, not CI-status polling.
set -euo pipefail
# shellcheck source=.github/scripts/gh-read.sh
source "${BASH_SOURCE[0]%/*}/gh-read.sh"
dir=$(mktemp -d "$RUNNER_TEMP/api-record-proof-concurrency.XXXXXX")
pids=()
plain=''
cleanup() {
  local pid
  for pid in "${pids[@]}" "${plain:-}"; do
    test -z "$pid" || kill "$pid" 2>/dev/null || true
  done
  rm -rf "$dir"
}
trap cleanup EXIT
mkfifo "$dir/first" "$dir/finished" "$dir/ready"
(
  printf 'proof-plain: unfinished first part '
  printf 'ready\n' > "$dir/ready"
  read -r _ < "$dir/first"
  for line in {1..80}; do
    if ((line % 2)); then
      printf 'proof-plain: whole line %s\n' "$line"
    else
      printf 'proof-plain: split line %s ' "$line"
      sleep 0.002
      printf 'rest\n'
    fi
  done
  read -r _ < "$dir/finished"
  printf 'proof-plain: rest of the first plain line\n'
) &
plain=$!
read -r _ < "$dir/ready"
for worker in {1..8}; do
  mkfifo "$dir/gate-$worker"
  (
    read -r _ < "$dir/gate-$worker"
    for ((call = 0; call < 25; call++)); do
      gh_read gh api rate_limit > /dev/null
      # Only the first successful call wakes the plain writer. Thus no plain newline can close
      # the unfinished prefix before at least one real record has landed behind it.
      if mkdir "$dir/first-returned" 2>/dev/null; then
        printf 'returned\n' > "$dir/first"
      fi
    done
  ) &
  pids+=("$!")
done
for worker in {1..8}; do printf 'go\n' > "$dir/gate-$worker"; done
status=0
for pid in "${pids[@]}"; do wait "$pid" || status=1; done
# On a caller failure before any successful call, release the plain writer for cleanup too.
if mkdir "$dir/first-returned" 2>/dev/null; then printf 'failed\n' > "$dir/first"; fi
printf 'finished\n' > "$dir/finished"
wait "$plain" || status=1
pids=()
plain=''
node "$GITHUB_WORKSPACE/.github/scripts/api-record-proof.cjs" evidence concurrency
exit "$status"
