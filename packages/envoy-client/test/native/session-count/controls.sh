#!/usr/bin/env bash
# Plays every build of the search by its number, each in a process of its own.
set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /tmp/install.txt 2>&1 || { tail -20 /tmp/install.txt; exit 1; }
cd packages/envoy-client
one() { out=$(mktemp); bun test/native/session-orders/run-controls.ts "$1" > "$out" 2>&1; code=$?; echo "CONTROL $1 exit $code $(tr '\n' ' ' < "$out" | cut -c1-420)"; return "$code"; }
export -f one
IDS=$(grep -o '"id": *"[0-9]*"' test/native/session-orders/control-results.json | grep -o '[0-9]*' | sort -un)
echo "CONTROLS $(wc -w <<< "$IDS")"
xargs -P "${JOBS:-14}" -I{} bash -c 'one {}' <<< "$IDS"
status=$?
echo "CONTROLS-DONE $status"
exit "$status"
