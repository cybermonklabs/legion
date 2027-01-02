#!/usr/bin/env bash
set -eo pipefail

if ! IFS=. read -r now _ < /proc/uptime ||
   ! started=$(cat -- "$RUNNER_TEMP/worker-start" 2>/dev/null) ||
   ! [[ $now =~ ^(0|[1-9][0-9]{0,9})$ && $started =~ ^(0|[1-9][0-9]{0,9})$ ]] ||
   (( now < started )); then
  echo '::error::Could not read the worker build start time.' >&2
  exit 1
fi
minutes=$(( (25 * 60 - (now - started) - 1) / 60 ))
if (( minutes < 1 )); then
  echo '::error::The worker build has insufficient time for the next step.' >&2
  exit 1
fi
if (( minutes > MAX_MINUTES )); then
  minutes=$MAX_MINUTES
fi
printf 'minutes=%s\n' "$minutes" >> "$GITHUB_OUTPUT"
if [[ ${RECORD_EXPORT_DEADLINE:-} == true ]]; then
  printf 'Worker image export deadline: run=%s attempt=%s source=%s minutes=%s\n' \
    "$GITHUB_RUN_ID" "$GITHUB_RUN_ATTEMPT" "$GITHUB_SHA" "$minutes"
elif [[ ${RECORD_UPLOAD_DEADLINE:-} == true ]]; then
  printf 'Worker archive upload deadline: run=%s attempt=%s source=%s minutes=%s\n' \
    "$GITHUB_RUN_ID" "$GITHUB_RUN_ATTEMPT" "$GITHUB_SHA" "$minutes"
fi
