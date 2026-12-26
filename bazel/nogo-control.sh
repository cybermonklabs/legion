#!/usr/bin/env bash
set -uo pipefail
source bazel/full-suite.sh

base=$1
bin=$RUNNER_TEMP/census-bin
mkdir -p "$bin"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bin/bazel"
chmod 755 "$bin/bazel"
export PATH=$bin:$PATH
bash bazel/fetch-main-history.sh
snapshots=$(mktemp -d "$RUNNER_TEMP/change-base.XXXXXX")/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"
mapfile -t resource_args < <(full_suite_resource_args /sys/fs/cgroup)
status=0
"$bin/bazel" build --config=ci "${resource_args[@]}" \
  "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request \
  "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots" --noremote_accept_cached \
  //packages/envoy/internal/dispatch/delivery:delivery 2>&1 | tail -40
status=${PIPESTATUS[0]}
printf 'NOGO_CONTROL head=%s base=%s exit=%s\n' "$(git rev-parse HEAD)" "$base" "$status"
exit 0
