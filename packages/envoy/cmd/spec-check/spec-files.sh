#!/usr/bin/env bash
set -euo pipefail

binary=$(readlink -f "${1:?usage: spec-files.sh <spec-check binary>}")
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
: >"$work/output"
GITHUB_ACTION_PATH="$PWD/.github/actions/spec-check" RUNNER_TEMP="$work" GITHUB_WORKSPACE="$PWD" \
  GITHUB_OUTPUT="$work/output" SPEC_CHECK_BINARY="$binary" \
  SPEC_CHECK_PATH=.dispatch/spec SPEC_CHECK_ALLOW_EMPTY=true \
  bash .github/actions/spec-check/check.sh run
count=$(sed -n 's/^count=//p' "$work/output" | tail -n 1)
if ! [[ $count =~ ^(0|[1-9][0-9]*)$ ]]; then
  echo "::error::the spec-check action's count output is '$count', not a whole number"
  exit 1
fi
echo "The spec-check action read $count statements."
