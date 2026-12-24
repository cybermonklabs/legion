#!/usr/bin/env bash
set -euo pipefail
source bazel/full-suite.sh

label=${1:-//packages/dispatch:e2e_all}
out=/work/mainwatch
bin=$RUNNER_TEMP/census-bin
cache=$RUNNER_TEMP/reuse-cache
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
flags=(--config=ci --keep_going "--disk_cache=$cache" "${resource_args[@]}"
  "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=merged-range
  "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots" "--build_metadata=COMMIT_SHA=$head")

run() {
  local name=$1 status=0 testlogs
  shift
  mkdir -p "$out/$name/testlogs/packages/dispatch"
  printf 'REUSE_BEGIN %s %s\n' "$name" "$(date -u +%FT%TZ)" | tee -a "$out/phases.txt"
  "$bin/bazel" --output_base="$RUNNER_TEMP/ob-$name" --host_jvm_args=-Xmx64g test "${flags[@]}" \
    "--build_event_json_file=$out/$name/bep.json" "$@" "$label" 2>&1 | tee "$out/$name/bazel.log" || status=$?
  printf 'REUSE_END %s %s bazel_exit=%s\n' "$name" "$(date -u +%FT%TZ)" "$status" | tee -a "$out/phases.txt"
  testlogs=$("$bin/bazel" --output_base="$RUNNER_TEMP/ob-$name" info "${flags[@]}" bazel-testlogs)
  cp -RL "$testlogs/packages/dispatch/." "$out/$name/testlogs/packages/dispatch/" || true
}

run fresh
"$bin/bazel" --output_base="$RUNNER_TEMP/ob-fresh" build "${flags[@]}" //packages/dispatch:e2e_population
bin_dir=$("$bin/bazel" --output_base="$RUNNER_TEMP/ob-fresh" info "${flags[@]}" bazel-bin)
cp -L "$bin_dir/packages/dispatch/e2e_population.json" "$out/"
"$bin/bazel" --output_base="$RUNNER_TEMP/ob-fresh" shutdown
run cached --remote_upload_local_results=false
"$bin/bazel" --output_base="$RUNNER_TEMP/ob-cached" shutdown
printf '\n' >> packages/dispatch/e2e/inbox-threads.e2e.ts
run one-spec --remote_upload_local_results=false
git checkout -- packages/dispatch/e2e/inbox-threads.e2e.ts
