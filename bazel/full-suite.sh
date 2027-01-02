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

full_suite_ref_args() {
  local head=$1 base=$2
  if [[ $head == "$base" ]]; then
    printf -- '--repo_env=GITHUB_REF=refs/heads/main\n'
  fi
}

full_suite() {
  set -euo pipefail
  local head base previous started bazel_started ended status=0 resources snapshots
  local bindir=$RUNNER_TEMP/census-bin cache=$XDG_CACHE_HOME/disk out=/work/mainwatch
  local -a resource_args ref_args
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
  mapfile -t ref_args < <(full_suite_ref_args "$head" "$base")
  snapshots=$(mktemp -d "$RUNNER_TEMP/change-base.XXXXXX")
  snapshots=$snapshots/snapshots
  python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"
  previous=$(bash .github/actions/setup-bazel/day-old-release.sh "$head")
  bazel_started=$(date -u +%FT%TZ)
  printf 'CENSUS_BAZEL_BEGIN head=%s base=%s started=%s\n' "$head" "$base" "$bazel_started"
  if (($# == 0)); then set -- //...; fi
  "$bindir/bazel" --host_jvm_args=-Xmx96g test --config=ci --keep_going \
    --config=go-tag-action-reuse \
    "--disk_cache=$cache" --nocache_test_results --remote_download_minimal \
    "${resource_args[@]}" "${ref_args[@]}" \
    "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=merged-range \
    "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots" "--repo_env=TWO_BUILDS_PREVIOUS=$previous" \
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
