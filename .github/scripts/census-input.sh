#!/usr/bin/env bash
# Census input preparation belongs to //tools/bazelci/cmd/lint-inputs collect.
# The native quality_class_check executes Conftest over its declared census.json.
# This adapter executes an explicit native check specification, never caller Git.
# Usage: LINT_INPUTS_BIN=<producer> census-input.sh <check specification>
set -euo pipefail
: "${LINT_INPUTS_BIN:?LINT_INPUTS_BIN must name the built lint-inputs executable}"
[ "$#" -eq 1 ] || { echo 'usage: census-input.sh <check specification>' >&2; exit 2; }
exec "$LINT_INPUTS_BIN" check --spec "$1"
