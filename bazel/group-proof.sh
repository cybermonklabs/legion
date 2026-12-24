#!/usr/bin/env bash
set -euo pipefail
source bazel/full-suite.sh

index=$1
groups=$2
out=/work/mainwatch
bin=$RUNNER_TEMP/census-bin
cache=$RUNNER_TEMP/group-cache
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
common=(--config=ci --keep_going "${resource_args[@]}" --remote_cache=
  "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=merged-range
  "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots" "--build_metadata=COMMIT_SHA=$head")

in_base() {
  local name=$1
  shift
  "$bin/bazel" --output_base="$RUNNER_TEMP/ob-$name" --host_jvm_args=-Xmx16g "$@"
}

in_base index build "${common[@]}" //packages/dispatch:e2e_population
cp -L "$(in_base index info "${common[@]}" bazel-bin)/packages/dispatch/e2e_population.json" "$out/"
in_base index shutdown
python3 bazel/group-partition.py "$out/e2e_population.json" packages/dispatch/e2e/shard-weights.json \
  "$groups" "$index" "$out/partition.json" >"$out/labels.txt"
mapfile -t labels <"$out/labels.txt"
printf 'GROUP %s of %s at %s: %s targets\n' "$index" "$groups" "$head" "${#labels[@]}" | tee "$out/phases.txt"
"$RT_STORE" put "$out/labels.txt" labels.txt
"$RT_STORE" put "$out/phases.txt" phases.txt

run() {
  local name=$1 status=0 testlogs
  shift
  mkdir -p "$out/$name/testlogs/packages/dispatch"
  printf 'PHASE_BEGIN %s %s\n' "$name" "$(date -u +%FT%TZ)" | tee -a "$out/phases.txt"
  "$RT_STORE" put "$out/phases.txt" phases.txt
  in_base "$name" test "${common[@]}" "--disk_cache=$cache" \
    "--build_event_json_file=$out/$name/bep.json" "$@" "${labels[@]}" 2>&1 | tee "$out/$name/bazel.log" || status=$?
  printf 'PHASE_END %s %s bazel_exit=%s\n' "$name" "$(date -u +%FT%TZ)" "$status" | tee -a "$out/phases.txt"
  "$RT_STORE" put "$out/phases.txt" phases.txt
  "$RT_STORE" put "$out/$name/bep.json" "$name/bep.json"
  testlogs=$(in_base "$name" info "${common[@]}" bazel-testlogs)
  cp -RL "$testlogs/packages/dispatch/." "$out/$name/testlogs/packages/dispatch/" || true
  in_base "$name" shutdown
}

run fresh
run cached --remote_upload_local_results=false
printf '\n' >>packages/dispatch/e2e/inbox-threads.e2e.ts
run one-spec --remote_upload_local_results=false
git checkout -- packages/dispatch/e2e/inbox-threads.e2e.ts
