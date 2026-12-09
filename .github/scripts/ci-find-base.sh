#!/usr/bin/env bash
# ci.yaml's changes job: resolve the shared base to a commit and append its sha and registry
# mode to GITHUB_OUTPUT. Run from the checkout root with the step's event and migration inputs.
# Keep the run step's Bash -eo pipefail behavior, without adding nounset.
set -eo pipefail

base=$(.github/scripts/edited-migrations-base.sh)
base=$(git rev-parse --verify "$base^{commit}")
echo "sha=$base" >> "$GITHUB_OUTPUT"
mode='head'
if [ "$GITHUB_EVENT_NAME" = merge_group ] || { [ "$GITHUB_EVENT_NAME" = push ] && [[ $GITHUB_REF == refs/heads/automation/merge-bot/* ]]; } || { [ "$GITHUB_EVENT_NAME" = workflow_dispatch ] && [ "$GITHUB_REF" = refs/heads/main ]; }; then mode=merged-range; fi
echo "registry_mode=$mode" >> "$GITHUB_OUTPUT"
