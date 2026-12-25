#!/usr/bin/env bash
set -uo pipefail
part=$1
bin=$(mktemp -d)
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bin/bazel" || exit 1
chmod 755 "$bin/bazel"
export PATH="$bin:$PATH"
RUNNER_TEMP=$(mktemp -d)
TESTED_SHA=$(git rev-parse HEAD)
export RUNNER_TEMP TESTED_SHA
bash .github/actions/setup-bazel/home-rc.sh || exit 1
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /dev/null || exit 1
echo "MEASURE cpus $(nproc) memory.max $(cat /sys/fs/cgroup/memory.max)"
case $part in
clickhouse)
  bazel build --config=ci //packages/envoy/internal/dispatch/telemetry/telemetrytest/cmd/storestate //bazel/clickhouse:clickhouse || exit 1
  for target in measure_262144_1717986918 measure_16384_1717986918 measure_16384_858993459 measure_262144_858993459; do
    start=$SECONDS
    bazel build --config=ci "//bazel/clickhouse:$target"
    echo "MEASURE target $target exit=$? $((SECONDS - start))s"
  done
  ;;
release)
  start=$SECONDS
  bazel fetch --config=ci --repo=@dispatch_base_release_source --repo=@dispatch_rollback_floor_release_source \
    --repo=@dispatch_retry_rollback_release_source --repo=@dispatch_rank_first_release_source \
    --repo=@dispatch_include_parent_release_source --repo=@dispatch_issue_create_source
  echo "MEASURE fetch of six exit=$? $((SECONDS - start))s"
  ;;
esac
