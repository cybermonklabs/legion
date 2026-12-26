#!/usr/bin/env bash
set -uo pipefail
source bazel/full-suite.sh
out=/work/mainwatch
bin=$RUNNER_TEMP/census-bin
cache=$RUNNER_TEMP/b0-cache
mkdir -p "$out" "$bin" "$cache"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bin/bazel"
chmod 755 "$bin/bazel"
export PATH=$bin:$PATH
bash bazel/fetch-main-history.sh
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
head=$(git rev-parse HEAD)
base=$(git merge-base HEAD origin/main)
snapshots=$(mktemp -d "$RUNNER_TEMP/change-base.XXXXXX")/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"
mapfile -t resource_args < <(full_suite_resource_args /sys/fs/cgroup)
common=(--config=ci --keep_going "${resource_args[@]}" "--disk_cache=$cache"
  "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request
  "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots" "--build_metadata=COMMIT_SHA=$head")
say() { printf 'B0 %s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/b0.txt"; }
store() { "$RT_STORE" put "$1" "$2" >/dev/null 2>&1 || true; }
say "head=$head base=$base"
status=0
"$bin/bazel" test "${common[@]}" --nocache_test_results //packages/dispatch:e2e_full_shard_1084 >"$out/shard.log" 2>&1 || status=$?
say "e2e_full_shard_1084 small: exit $status"
grep -E 'PASSED|FAILED|Executed' "$out/shard.log" | tail -3 | while IFS= read -r l; do say "  $l"; done
store "$out/shard.log" shard.log
inv=0
LEGION_BASE_SHA=$base LEGION_BASE_KIND=pull-request LEGION_BASE_SNAPSHOTS=$snapshots bash bazel/check-inventory.sh >"$out/inventory.log" 2>&1 || inv=$?
say "inventory: exit $inv"
grep -iE 'ratchet|error' "$out/inventory.log" | head -5 | while IFS= read -r l; do say "  $l"; done
store "$out/inventory.log" inventory.log
store "$out/b0.txt" b0.txt
