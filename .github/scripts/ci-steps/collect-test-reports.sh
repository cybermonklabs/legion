#!/usr/bin/env bash
set -euo pipefail
export BEP_DIR="$RUNNER_TEMP/bazel-bep"
bash "$GITHUB_WORKSPACE/.github/scripts/ci-build-and-test.sh" publish || :
# Run after a failure or step timeout as well as after a successful Bazel exit.
if [[ -s "$RUNNER_TEMP/oom-kills-before" ]]; then
  "$GITHUB_WORKSPACE/.github/scripts/ci-oom-kills.sh" "$RUNNER_TEMP/oom-kills-before" > "$BEP_DIR/oom-kills.json"
fi
[[ -f "$BEP_DIR/bep.json" ]] || exit 0
[[ -s "$RUNNER_TEMP/testlogs-path" ]] || exit 0
TESTLOGS=$(<"$RUNNER_TEMP/testlogs-path")
export TESTLOGS
collector=.github/scripts/ci-collect-test-reports.py
collector_ref=$LEGION_BASE_SHA
collector_entry=$(git ls-tree "$collector_ref" -- "$collector")
if [[ -z "$collector_entry" ]]; then
  # The change introducing the collector can use only its reviewed blob.
  collector_ref=$TESTED_SHA
  if [[ $(git rev-parse --verify "$collector_ref:$collector") != 7b310f554fa22186b01a8ee4b065dfff17f7894f ]]; then
    echo '::error::The comparison base has no report collector and the tested collector differs from the reviewed file.'
    exit 1
  fi
fi
git show "$collector_ref:$collector" > "$RUNNER_TEMP/ci-collect-test-reports.py"
python3 -I "$RUNNER_TEMP/ci-collect-test-reports.py"
