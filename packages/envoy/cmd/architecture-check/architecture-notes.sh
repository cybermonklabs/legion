#!/usr/bin/env bash
# packages/envoy/cmd/architecture-check/architecture-notes.sh
#
# This repository's architecture-note check, as one test
# (//packages/envoy/cmd/architecture-check:architecture_notes): .github/actions/architecture-check's
# check.sh in its run mode with the command given as its binary, over the action's default path,
# .dispatch/architecture, without allow-empty; then a read of the note count the action hands on,
# which refuses a count that is not a positive whole number.
#
# Usage, from the root of a tree that holds the action and the notes:
#   architecture-notes.sh <architecture-check binary>
# Exits with check.sh's status (0 a valid set, 1 a refused set, 2 not judged), or 1 when the count
# it hands on is not a positive whole number.
. "$(dirname "${BASH_SOURCE[0]}")/../../../../.github/scripts/ci-log-command.sh" || exit "$?"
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
  { printf '%s' "the architecture-check action's count output is '$count', not a positive whole number" | ci_log_command error || exit "$?"; }
  exit 1
fi
echo "The architecture-check action judged $count notes."
