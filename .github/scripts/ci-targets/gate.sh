#!/usr/bin/env bash
# gate: the pull request's gate, one step of the `targets` job of .github/workflows/ci.yaml after
# its selection (.github/ci-notes/ci-job-targets.md#the-pull-request-gate). It reads the pull
# request as GitHub gives it now (pr-state.sh, with the head's other runs on a run of a label's
# event), decides whether the run tests its head (targets.py gate, which appends the step's
# outputs), and cancels the runs of this pull request that the decision replaces (cancel-runs.sh).
#
# Inputs, from the environment: RUNNER_TEMP, GITHUB_EVENT_PATH, and those the three read.
#
# Usage: gate.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
state=$RUNNER_TEMP/ci-gate
label_run=()
if [ -n "$(jq -r '.label.name // empty' "$GITHUB_EVENT_PATH")" ]; then label_run=(--head-runs); fi

"$script_dir/pr-state.sh" "${label_run[@]}" "$state"
"$script_dir/targets.py" gate --route pull_request --event "$GITHUB_EVENT_PATH" --state "$state/pr-state.json" \
  --head-runs "$state/head-runs.json" --out "$RUNNER_TEMP/ci-targets"
"$script_dir/cancel-runs.sh" "$state" "$RUNNER_TEMP/ci-targets/gate.json"
