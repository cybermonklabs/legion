#!/usr/bin/env bash
set -euo pipefail
[[ $# == 1 ]] || { printf 'Usage: %s FINAL_D_SHA\n' "$0" >&2; exit 2; }
W=/legion/workspaces/cybermonklabs/legion/infra-8612
T=/legion/scratch/tmp/tester/later
P=$(git -C "$W" rev-parse "$1^{commit}")
PATCH=$T/d-controls/patches/codex-host-records-proof.patch
export GIT_INDEX_FILE=$T/d-held.index
trap 'rm -f "$GIT_INDEX_FILE"' EXIT
git -C "$W" read-tree "$P"
git -C "$W" apply --cached "$PATCH"
C=$(git -C "$W" commit-tree "$(git -C "$W" write-tree)" -p "$P" -m $'scratch: Codex storage hold boundaries on final D\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d')
printf '%s\n' "$C" > "$T/d-held-product.commit"
printf 'Codex held product %s\n' "$C"
