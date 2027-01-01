#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 1 || ! $1 =~ ^[0-9a-f]{40}$ ]]; then
  printf 'Usage: %s BASE_SHA\n' "$0" >&2
  exit 2
fi
base=$1
head=$(git rev-parse HEAD)
if ! git merge-base --is-ancestor "$base" "$head"; then
  printf 'UNKNOWN: %s is not a readable ancestor of %s\n' "$base" "$head" >&2
  exit 1
fi

work=$(mktemp -d "$RUNNER_TEMP/train-medium.XXXXXXXX")
mkdir "$work/selector"
if ! git archive "$base" .github/scripts/ci-required.py .github/scripts/ci-selection-inputs.py .github/changelog-packages |
  tar -x -C "$work/selector"; then
  printf 'UNKNOWN: cannot read the selector at %s\n' "$base" >&2
  exit 1
fi

source .github/scripts/ci-tools.sh
if [[ $(ci_tools_field bazel version) != "$(<.bazelversion)" ]]; then
  printf 'UNKNOWN: Bazel tool pin does not match .bazelversion\n' >&2
  exit 1
fi
bazel=$work/bazel
if ! ci_tools_fetch bazel "$bazel" || ! chmod 755 "$bazel"; then
  printf 'UNKNOWN: could not prepare the pinned Bazel executable\n' >&2
  exit 1
fi

/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
snapshots=$work/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"
export LEGION_BASE_SHA=$base LEGION_BASE_KIND=merged-range LEGION_BASE_SNAPSHOTS=$snapshots

printf 'Train medium: base=%s head=%s\n' "$base" "$head"
selected=$(
  comparison="$work/comparison"
  git worktree add --quiet --detach "$comparison" "$base"
  clean_comparison() {
    (cd "$comparison" && "$bazel" shutdown) || true
    git worktree remove --force "$comparison"
  }
  trap clean_comparison EXIT
  BAZEL="$bazel" LEGION_TARGET_BAZEL="$bazel" GITHUB_WORKSPACE="$comparison" \
    python3 -I "$work/selector/.github/scripts/ci-required.py" "$base" "$head" medium
)
if [[ -z $selected ]]; then
  printf 'No medium Bazel targets for this join.\n'
  exit 0
fi
mapfile -t labels <<< "$selected"
printf 'Train medium target: %s\n' "${labels[@]}"

source bazel/full-suite.sh
resources=$(full_suite_resource_args /sys/fs/cgroup)
mapfile -t resource_args <<< "$resources"
exec "$bazel" test --config=ci --nocache_test_results "${resource_args[@]}" \
  "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=merged-range \
  "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots" "--build_metadata=COMMIT_SHA=$head" \
  "--build_event_json_file=$work/bep.json" "${labels[@]}"
