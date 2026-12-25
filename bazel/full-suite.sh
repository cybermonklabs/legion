#!/usr/bin/env bash

full_suite_resource_args() {
  local cgroup=$1 quota period extra bytes milli_cpu memory_mb
  if ! read -r quota period extra < "$cgroup/cpu.max" ||
    [[ ! $quota =~ ^[1-9][0-9]*$ || ! $period =~ ^[1-9][0-9]*$ || -n $extra ]]; then
    printf 'full-suite: %s/cpu.max must name a finite CPU quota and period\n' "$cgroup" >&2
    return 1
  fi
  if ! read -r bytes extra < "$cgroup/memory.max" ||
    [[ ! $bytes =~ ^[1-9][0-9]*$ || -n $extra ]]; then
    printf 'full-suite: %s/memory.max must name a finite byte limit\n' "$cgroup" >&2
    return 1
  fi
  milli_cpu=$((quota * 1000 / period))
  memory_mb=$((bytes / 1048576 * 67 / 100))
  if ((milli_cpu == 0 || memory_mb == 0)); then
    printf 'full-suite: cgroup limits are too small for Bazel\n' >&2
    return 1
  fi
  printf -- '--local_resources=cpu=%d.%03d\n--local_resources=memory=%d\n' \
    "$((milli_cpu / 1000))" "$((milli_cpu % 1000))" "$memory_mb"
}

full_suite_base_args() {
  local base=$1 previous=$2 snapshots=$3
  if [[ ! $previous =~ ^[0-9a-f]{40}$ ]]; then
    printf 'full-suite: the previous release must be one 40-hex commit, not "%s"\n' "$previous" >&2
    return 1
  fi
  printf -- '%s\n' "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=merged-range \
    "--repo_env=LEGION_PREVIOUS_RELEASE_SHA=$previous" "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots"
}

full_suite() {
  set -euo pipefail
  local head base previous started bazel_started ended status=0 resources snapshots bases
  local bindir=$RUNNER_TEMP/census-bin cache=$XDG_CACHE_HOME/disk out=/work/mainwatch
  local -a resource_args base_args
  resources=$(full_suite_resource_args /sys/fs/cgroup)
  mapfile -t resource_args <<< "$resources"
  head=$(git rev-parse HEAD)
  started=$(date -u +%FT%TZ)
  printf 'CENSUS_SETUP head=%s started=%s\n' "$head" "$started"
  printf 'CENSUS_RESOURCE %s\n' "${resource_args[@]}"
  mkdir -p "$out" "$cache" "$bindir"
  source .github/scripts/ci-tools.sh
  ci_tools_fetch bazel "$bindir/bazel"
  chmod 755 "$bindir/bazel"
  export PATH=$bindir:$PATH
  bash bazel/fetch-main-history.sh
  /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
  base=$(git merge-base HEAD origin/main)
  previous=$(LEGION_BASE_SHA=$base packages/envoy/scripts/dispatch-build-prepare.sh resolve previous)
  snapshots=$(mktemp -d "$RUNNER_TEMP/change-base.XXXXXX")
  snapshots=$snapshots/snapshots
  bases=$(full_suite_base_args "$base" "$previous" "$snapshots")
  mapfile -t base_args <<< "$bases"
  python3 bazel/stage-change-base.py --fetch-missing-blobs --commit "LEGION_PREVIOUS_RELEASE_SHA=$previous" "$base" "$snapshots"
  bazel_started=$(date -u +%FT%TZ)
  printf 'CENSUS_BAZEL_BEGIN head=%s base=%s started=%s\n' "$head" "$base" "$bazel_started"
  if (($# == 0)); then set -- //...; fi
  "$bindir/bazel" --host_jvm_args=-Xmx96g test --config=ci --keep_going \
    "--disk_cache=$cache" --nocache_test_results --remote_download_minimal \
    "${resource_args[@]}" \
    "${base_args[@]}" \
    "--build_metadata=COMMIT_SHA=$head" --build_metadata=REPO_URL=https://github.com/cybermonklabs/legion \
    "--build_event_json_file=$out/bep.json" --experimental_remote_cache_eviction_retries=0 \
    "$@" 2>&1 | tee "$out/bazel.log" || status=$?
  ended=$(date -u +%FT%TZ)
  printf 'CENSUS_BAZEL_END head=%s started=%s ended=%s bazel_exit=%s\n' "$head" "$bazel_started" "$ended" "$status" | tee "$out/verdict.txt"
  return "$status"
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  full_suite "$@"
fi
