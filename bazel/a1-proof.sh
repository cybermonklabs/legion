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
say() { printf 'A1 %s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/a1.txt"; }
store() { "$RT_STORE" put "$1" "$2" >/dev/null 2>&1 || true; }

say "head=$head base=$base"
inv=0
LEGION_BASE_SHA=$base LEGION_BASE_KIND=pull-request LEGION_BASE_SNAPSHOTS=$snapshots \
  bash bazel/check-inventory.sh >"$out/inventory.log" 2>&1 || inv=$?
say "inventory: exit $inv"
grep -iE 'ratchet|::error' "$out/inventory.log" | head -8 | while IFS= read -r line; do say "  $line"; done
store "$out/inventory.log" inventory.log

status=0
"$bin/bazel" --host_jvm_args=-Xmx16g test "${common[@]}" --nocache_test_results --jobs=6 \
  //packages/dispatch:e2e_spec_editor_flush_part_1 \
  //packages/dispatch:e2e_spec_editor_flush_part_2 \
  //packages/dispatch:e2e_spec_editor_flush_part_3 \
  //packages/dispatch:e2e_spec_reference_picker_part_1 \
  //packages/dispatch:e2e_spec_reference_picker_part_2 \
  //packages/dispatch:e2e_spec_focus_after_landing_part_1 \
  //packages/dispatch:e2e_spec_focus_after_landing_part_2 \
  //packages/dispatch:e2e_spec_scroll_box_names_part_1 \
  //packages/dispatch:e2e_spec_push_device_part_1 \
  //packages/dispatch:e2e_spec_artifacts_refs_load \
  //packages/dispatch:e2e_spec_bar_latency \
  //packages/dispatch:e2e_spec_going_agent_answer \
  //packages/dispatch:e2e_spec_going_answer \
  //packages/dispatch:e2e_spec_list_parts >"$out/targets.log" 2>&1 || status=$?
say "the new parts and the five added specs: exit $status"
grep -E '^//packages/dispatch:[a-z_0-9]+ +(PASSED|FAILED|TIMEOUT|NO STATUS)' "$out/targets.log" |
  while IFS= read -r line; do say "  $line"; done
grep -E 'Executed [0-9]+ out of' "$out/targets.log" | tail -1 | while IFS= read -r line; do say "  $line"; done
store "$out/targets.log" targets.log
store "$out/a1.txt" a1.txt
