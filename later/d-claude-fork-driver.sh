#!/usr/bin/env bash
set -euo pipefail
T=/legion/scratch/tmp/tester/later
W=/legion/workspaces/cybermonklabs/legion/infra-8612
D=/legion/scratch/tmp/infra8612.qSP3vY/merge
P=efafa944cb8d90c4b6383408c1a90fd0cd6e53ed
V=a97a1d9a21e47f818397dd29cd4cae82d9651ff8
X=$(mktemp -d "$T/claude-fork-qualify.XXXXXX")
printf '%s\n' "$X" > "$T/d-claude-fork-qualified-tree.txt"
git -C "$W" archive "$V" scripts packages/envoy-client packages/dispatch/e2e packages/contracts packages/pi-shared packages/pi-envoy packages/claude-envoy packages/daemon/docker .omp-pin package.json | tar -x -C "$X"
cp "$T/host-records-claude-fork-topics.ts" "$X/scripts/e2e/lib/host-records-claude-fork-topics.ts"
ln -s "$D/node_modules" "$X/node_modules"
for p in "$X"/packages/*; do
  if [ -d "$D/packages/${p##*/}/node_modules" ] && [ ! -e "$p/node_modules" ]; then
    ln -s "$D/packages/${p##*/}/node_modules" "$p/node_modules"
  fi
done
if [ -e "$D/scripts/node_modules" ]; then ln -s "$D/scripts/node_modules" "$X/scripts/node_modules"; fi
bun build --target=bun --packages=external --outdir="$X/out" "$X/scripts/e2e/host-records-relay.ts"
(cd "$X" && bun scripts/e2e/lib/host-records-validate-selections.ts "$T/d-claude-fork-efafa944.txt")
rc=0
(cd "$X/scripts" && node --max-old-space-size=1536 "$D/node_modules/typescript/bin/tsc" --noEmit --skipLibCheck --strict --exactOptionalPropertyTypes false --target esnext --module preserve --moduleResolution bundler --types bun --allowImportingTsExtensions e2e/host-records-relay.ts) > "$X/types.log" 2>&1 || rc=$?
printf 'tsc exit %s\n' "$rc"
[ "$rc" -le 2 ] || { cat "$X/types.log"; exit 1; }
python3 - "$X/types.log" <<'PY'
import sys
lines=[line for line in open(sys.argv[1]) if line.startswith('e2e/lib/host-records')]
print(''.join(lines),end='')
if lines: raise SystemExit(1)
print('driver types: no diagnostics')
PY
export GIT_INDEX_FILE="$X/index"
git -C "$W" read-tree "$V"
blob=$(git -C "$W" hash-object -w "$X/scripts/e2e/lib/host-records-claude-fork-topics.ts")
git -C "$W" update-index --cacheinfo "100644,$blob,scripts/e2e/lib/host-records-claude-fork-topics.ts"
C=$(git -C "$W" commit-tree "$(git -C "$W" write-tree)" -p "$P" -m $'scratch: qualify D Claude fork replay and clear proof\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d')
unset GIT_INDEX_FILE
printf '%s\n' "$C" > "$T/d-claude-fork-qualified.commit"
sha256sum "$X/scripts/e2e/lib/host-records-claude-fork-topics.ts"
printf 'Qualified driver %s; source tree %s\n' "$C" "$X"
