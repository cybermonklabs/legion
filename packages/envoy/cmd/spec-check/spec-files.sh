#!/usr/bin/env bash
# packages/envoy/cmd/spec-check/spec-files.sh
#
# envoy-go-build's two steps over this repository's spec files
# (.github/workflows/ci-job-envoy-go-build.yaml), as one test
# (//packages/envoy/cmd/spec-check:spec_files): "Check this repository's spec files with the
# composite action", which is .github/actions/spec-check's check.sh in its run mode with the command
# given as its binary, over the action's default path, .dispatch/spec, with allow-empty (main holds
# no spec file yet, so a missing directory reads as the empty tree); then "Read the statement count
# the spec-file action hands to the job", which refuses a count that is not a whole number.
#
# Usage, from the root of a tree that holds the action and the spec files:
#   spec-files.sh <spec-check binary>
# Exits with check.sh's status (0 a valid or empty tree, 1 a refused tree, 2 not judged), or 1 when
# the count it hands on is not a whole number.
set -euo pipefail

binary=$(readlink -f "${1:?usage: spec-files.sh <spec-check binary>}")
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
: >"$work/output"
GITHUB_ACTION_PATH="$PWD/.github/actions/spec-check" RUNNER_TEMP="$work" GITHUB_WORKSPACE="$PWD" \
  GITHUB_OUTPUT="$work/output" SPEC_CHECK_BINARY="$binary" \
  SPEC_CHECK_PATH=.dispatch/spec SPEC_CHECK_ALLOW_EMPTY=true \
  bash .github/actions/spec-check/check.sh run
# The step output the action hands on is the last count= line its step wrote.
count=$(sed -n 's/^count=//p' "$work/output" | tail -n 1)
if ! [[ $count =~ ^(0|[1-9][0-9]*)$ ]]; then
  echo "::error::the spec-check action's count output is '$count', not a whole number"
  exit 1
fi
echo "The spec-check action read $count statements."
