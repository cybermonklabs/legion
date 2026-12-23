#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."

biome=node_modules/.bin/biome
if [ ! -x "$biome" ]; then
  echo "check-biome-tree: $biome is missing, so this check cannot run the Biome bun.lock pins; run bun install first" >&2
  exit 2
fi

log=$(mktemp)
trap 'rm -f "$log"' EXIT

set +e
"$biome" check . --skip=plugin --colors=off --max-diagnostics=none 2>&1 | tee "$log"
biome_status=${PIPESTATUS[0]}
set -e

skipped=()
messages=()
pending=""
while IFS= read -r line; do
  if [[ "$line" =~ ^([^ ].*)\ check(\ .*)?$ ]]; then
    pending=${BASH_REMATCH[1]}
    continue
  fi
  [ -n "${line// /}" ] || continue
  if [[ "$line" =~ ^\ \ [^\ ]+\ (The\ size\ of\ the\ file\ is\ .*exceeds\ the\ configured\ maximum.*)$ ]]; then
    if [ -z "$pending" ]; then
      echo "check-biome-tree: Biome printed a size diagnostic with no file header before it, so this check cannot name the file Biome skipped: ${BASH_REMATCH[1]}" >&2
      exit 2
    fi
    skipped+=("$pending")
    messages+=("${BASH_REMATCH[1]}")
  fi
  pending=""
done < "$log"

escape_message() {
  local text=${1//'%'/%25}
  text=${text//$'\r'/%0D}
  text=${text//$'\n'/%0A}
  printf '%s' "${text//'##['/%23%23%5B}"
}

escape_property() {
  local text
  text=$(escape_message "$1")
  text=${text//:/%3A}
  printf '%s' "${text//,/%2C}"
}

for i in "${!skipped[@]}"; do
  path=${skipped[$i]}
  echo "::error file=$(escape_property "$path")::$(escape_message "$path: Biome reads none of this file and still exits 0. ${messages[$i]} Split the file, or raise files.maxSize in the Biome configuration that applies to it.")"
done

if [ "$biome_status" -ne 0 ]; then
  exit "$biome_status"
fi
if [ "${#skipped[@]}" -gt 0 ]; then
  echo "check-biome-tree: Biome skipped ${#skipped[@]} file(s) for their size"
  exit 1
fi
if ! checked=$(grep -oE '^Checked [0-9]+ files? in ' "$log"); then
  echo "check-biome-tree: Biome printed no summary line, so this check cannot tell what it read" >&2
  exit 2
fi
if [[ "$checked" =~ ^Checked\ 0\  ]]; then
  echo "check-biome-tree: Biome checked no file, so this check has nothing to call clean" >&2
  exit 2
fi
echo "check-biome-tree: Biome skipped no file for its size"
