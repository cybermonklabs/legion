#!/usr/bin/env bash
set -euo pipefail
out=/work/mainwatch
base=a057097bed66438325c4e9991dcf11f8adb06c8d
mkdir -p "$out" "$RUNNER_TEMP/tests-bin"
test "$(git rev-parse HEAD)" = 7386d0fa9589f119c59970d4c905e00f766629dd
git rev-parse HEAD HEAD^{tree}
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/tests-bin/bazel"
chmod 755 "$RUNNER_TEMP/tests-bin/bazel"
export PATH="$RUNNER_TEMP/tests-bin:$PATH"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
bash bazel/fetch-main-history.sh
snapshots=$(mktemp -d "$RUNNER_TEMP/reader.XXXXXXXX")/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"
LEGION_BASE_SHA=$base LEGION_BASE_KIND=pull-request LEGION_BASE_SNAPSHOTS=$snapshots bash bazel/check-inventory.sh 2>&1 | tee "$out/inventory.log"
grep -F 'test inventory: complete' "$out/inventory.log"
bash scripts/e2e/lib/process-tree.test.sh
cd packages/claude-envoy
bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/proc-readers.test.ts tests/codex-pruned-install.test.ts 2>&1 | tee "$out/tests.log"
grep -F '6 pass' "$out/tests.log"
