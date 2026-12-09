#!/usr/bin/env bash
# Run the prepared JSON projection with the declared standard-tool adapter.
# No Git, fetch, caller event or implicit comparison is used at execution.
# Usage: LINT_INPUTS_BIN=<producer> check-shellcheck.sh <inputs dir> <ShellCheck executable>
set -euo pipefail
: "${LINT_INPUTS_BIN:?LINT_INPUTS_BIN must name the built lint-inputs executable}"
[ "$#" -eq 2 ] || { echo 'usage: check-shellcheck.sh <inputs dir> <ShellCheck executable>' >&2; exit 2; }
exec "$LINT_INPUTS_BIN" shellcheck --projection "$1/shellcheck.json" --inputs "$1" --tool "$2"
