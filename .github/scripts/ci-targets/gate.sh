#!/usr/bin/env bash
# gate: the one step of the `gate` job of .github/workflows/ci.yaml, the first job of each
# pull_request run, a draft's too (.github/ci-notes/ci-job-targets.md#the-pull-request-gate). It
# reads the pull request as GitHub gives it now (pr-state.sh, with the head's verdicts and other
# runs on a run of a label's event), decides whether the run tests its head (gate.py decide, which
# appends the step's outputs and writes <RUNNER_TEMP>/ci-gate-record/gate.json, which the job
# uploads), and cancels the runs of this pull request that the decision replaces (cancel-runs.sh).
#
# Inputs, from the environment: RUNNER_TEMP, GITHUB_EVENT_PATH, and those the three read.
#
# Usage: gate.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
state=$RUNNER_TEMP/ci-gate
record=$RUNNER_TEMP/ci-gate-record
label_run=()
if [ -n "$(jq -r '.label.name // empty' "$GITHUB_EVENT_PATH")" ]; then label_run=(--head-runs); fi

"$script_dir/pr-state.sh" "${label_run[@]}" "$state"
"$script_dir/gate.py" decide --event "$GITHUB_EVENT_PATH" --state "$state/pr-state.json" \
  --head-runs "$state/head-runs.json" --out "$record"
"$script_dir/cancel-runs.sh" "$state" "$record/gate.json"
