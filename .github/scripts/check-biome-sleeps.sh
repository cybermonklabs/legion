#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."

biome=node_modules/.bin/biome
if [ ! -x "$biome" ]; then
  echo "check-biome-sleeps: $biome is missing, so this check cannot run the Biome bun.lock pins; run bun install first" >&2
  exit 2
fi
if ! command -v bun > /dev/null; then
  echo "check-biome-sleeps: bun is not on PATH, so the sleep policy cannot be read" >&2
  exit 2
fi

log=$(mktemp)
trap 'rm -f "$log"' EXIT

set +e
"$biome" lint . --only=plugin --colors=off --max-diagnostics=none 2>&1 | tee "$log"
biome_status=${PIPESTATUS[0]}
bun .github/scripts/check-biome-sleeps.ts
policy_status=$?
set -e

read_status=0
if ! checked=$(grep -oE '^Checked [0-9]+ files? in ' "$log"); then
  echo "check-biome-sleeps: Biome printed no summary line, so this check cannot tell what it read" >&2
  read_status=2
elif [[ "$checked" =~ ^Checked\ 0\  ]]; then
  echo "check-biome-sleeps: Biome checked no file, so this check has nothing to call clean" >&2
  read_status=2
fi

case $biome_status in
  0 | 1) ;;
  *) biome_status=2 ;;
esac
case $policy_status in
  0 | 1) ;;
  *) policy_status=2 ;;
esac
status=$read_status
for each in "$biome_status" "$policy_status"; do
  if [ "$each" -gt "$status" ]; then
    status=$each
  fi
done
if [ "$biome_status" -eq 1 ]; then
  echo "check-biome-sleeps: Biome reported a real-clock sleep in a test file the Bun list does not name; wait for the fact or move the time on a fake clock (docs/testing/a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard.md)"
fi
exit "$status"
