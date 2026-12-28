#!/usr/bin/env bash
set -euo pipefail
proof=/work/restore-discard-unit
mkdir -p "$proof"
base=bcba0cb075ff26b6df2b0906d8777c59999e84fa
reader=14b56da27119f6688f7418c9d4a514347ec6a4e9
[[ $(git rev-parse HEAD) == "$base" && -z $(git status --porcelain) ]]
sha256sum "$RT_INPUTS/"* | tee "$proof/inputs.txt"
git apply --index "$RT_INPUTS/reader.patch"
[[ $(git write-tree) == "$reader" ]]
cp "$RT_INPUTS/restore-edits-mirror-regression.test.ts" packages/dispatch/web/src/features/writes/
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
cd packages/dispatch
bun ../contracts/scripts/gen-api.ts
bun run build:contracts
if bun run test:web web/src/features/writes/restore-edits-mirror-regression.test.ts 2>&1 | tee "$proof/unit.log"; then
  echo 'The old reader unexpectedly passed the Discard control' >&2
  exit 1
fi
expected='restart copy: reopening a discarded writer cannot load the old queued request'
grep -F "(fail) $expected" "$proof/unit.log"
grep -F 'discarded request is unavailable to the automatic resume loop' "$proof/unit.log"
grep -E '^ +3 pass$' "$proof/unit.log"
grep -E '^ +1 fail$' "$proof/unit.log"
