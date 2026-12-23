#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
state=$RUNNER_TEMP/ci-gate
record=$RUNNER_TEMP/ci-gate-record

"$script_dir/pr-state.sh" "$state"
"$script_dir/gate.py" decide --event "$GITHUB_EVENT_PATH" --state "$state/pr-state.json" \
  --head-runs "$state/head-runs.json" --out "$record"
"$script_dir/cancel-runs.sh" "$state" "$record/gate.json"
