#!/usr/bin/env bash
set -uo pipefail
source bazel/full-suite.sh

out=/work/mainwatch
bin=$RUNNER_TEMP/census-bin
cache=$RUNNER_TEMP/a1-cache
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
query=("--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request
  "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots")
say() { printf 'A1 %s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/a1.txt"; }
store() { "$RT_STORE" put "$1" "$2" >/dev/null 2>&1 || true; }

say "head=$head base=$base"
"$bin/bazel" query "${query[@]}" --output=label 'tests(//packages/dispatch:e2e_full_suite)' >"$out/suite.txt" 2>"$out/query.err"
say "e2e_full_suite targets: $(wc -l <"$out/suite.txt") (query exit $?)"
store "$out/query.err" query.err
store "$out/suite.txt" suite.txt
"$bin/bazel" query "${query[@]}" --output=label 'attr(tags, "cpu:2", tests(//packages/dispatch:e2e_full_suite))' >"$out/two-cpu.txt" 2>>"$out/query.err"
say "per-spec targets reserving two CPUs (the parts): $(wc -l <"$out/two-cpu.txt")"

status=0
"$bin/bazel" test "${common[@]}" --nocache_test_results \
  //packages/dispatch:e2e_spec_inbox_threads \
  //packages/dispatch:e2e_spec_accessibility_part_1 \
  //packages/dispatch:e2e_spec_agent_name_stub >"$out/targets.log" 2>&1 || status=$?
say "three per-spec targets: exit $status"
store "$out/targets.log" targets.log

inventory=0
LEGION_BASE_SHA=$base LEGION_BASE_KIND=pull-request LEGION_BASE_SNAPSHOTS=$snapshots \
  bash bazel/check-inventory.sh >"$out/inventory.log" 2>&1 || inventory=$?
say "inventory: exit $inventory"
store "$out/inventory.log" inventory.log
store "$out/a1.txt" a1.txt
