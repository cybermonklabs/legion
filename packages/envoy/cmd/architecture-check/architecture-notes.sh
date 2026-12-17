#!/usr/bin/env bash
set -euo pipefail

binary=$(readlink -f "${1:?usage: architecture-notes.sh <architecture-check binary>}")
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
: >"$work/output"
GITHUB_ACTION_PATH="$PWD/.github/actions/architecture-check" RUNNER_TEMP="$work" GITHUB_WORKSPACE="$PWD" \
  GITHUB_OUTPUT="$work/output" ARCHITECTURE_CHECK_BINARY="$binary" \
  ARCHITECTURE_CHECK_PATH=.dispatch/architecture ARCHITECTURE_CHECK_ALLOW_EMPTY=false \
  bash .github/actions/architecture-check/check.sh run
# The step output the action hands on is the last count= line its step wrote.
count=$(sed -n 's/^count=//p' "$work/output" | tail -n 1)
if ! [[ $count =~ ^[1-9][0-9]*$ ]]; then
  echo "::error::the architecture-check action's count output is '$count', not a positive whole number"
  exit 1
fi
echo "The architecture-check action judged $count notes."
