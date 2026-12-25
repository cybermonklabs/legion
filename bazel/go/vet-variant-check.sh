#!/usr/bin/env bash
set -euo pipefail
manifest='@@MANIFEST@@'
if [[ ! -s "$manifest" ]]; then
  echo "No nogo reports listed in $manifest" >&2
  exit 1
fi

status=0
while IFS=$'\t' read -r variant report; do
  if [[ ! -f "$report" || ! -r "$report" ]]; then
    printf '%s: missing or unreadable nogo report %s\n' "$variant" "$report" >&2
    status=1
  elif [[ -s "$report" ]]; then
    printf '%s:\n' "$variant" >&2
    cat -- "$report" >&2
    status=1
  fi
done < "$manifest"
exit "$status"
