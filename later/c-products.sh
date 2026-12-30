#!/usr/bin/env bash
set -euo pipefail
[[ $# == 1 ]] || { printf 'Usage: %s FINAL_C_SHA\n' "$0" >&2; exit 2; }
W=/legion/workspaces/cybermonklabs/legion/infra-8612
T=/legion/scratch/tmp/tester/later
P=$(git -C "$W" rev-parse "$1^{commit}")
X=$(mktemp -d "$T/c-products.XXXXXX")
trap 'rm -rf "$X"' EXIT
export GIT_INDEX_FILE=$X/index
git -C "$W" show "$P:scripts/e2e/controls/host-records/pi.patch" > "$X/pi.patch"
printf '%s\n' "product $P" "proof sha256 $(sha256sum "$X/pi.patch" | cut -d' ' -f1)"
git -C "$W" read-tree "$P"
git -C "$W" apply --cached --check "$X/pi.patch"
git -C "$W" apply --cached "$X/pi.patch"
TREE=$(git -C "$W" write-tree)
C=$(git -C "$W" commit-tree "$TREE" -p "$P" -m $'scratch: observe final C host-record boundaries (INFRA-8612 tester)\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d')
printf '%s\n' "$C" > "$T/c-${P:0:8}-held.commit"
printf 'held %s\n' "$C"
