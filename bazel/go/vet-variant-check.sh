#!/usr/bin/env bash
set -euo pipefail
manifest='@@MANIFEST@@'
if [[ ! -s "$manifest" ]]; then
  echo "No nogo findings directories listed in $manifest" >&2
  exit 1
fi

status=0
while IFS=$'\t' read -r variant directory; do
  if [[ ! -d "$directory" ]]; then
    printf '%s: missing nogo findings directory %s\n' "$variant" "$directory" >&2
    status=1
  elif [[ -e "$directory/nogo.log" ]]; then
    printf '%s:\n' "$variant" >&2
    cat "$directory/nogo.log" >&2
    status=1
  fi
done < "$manifest"
exit "$status"
