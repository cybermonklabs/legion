#!/usr/bin/env bash
set -euo pipefail

usage="usage: sql-place.sh check|update <golangci-lint> [<package pattern>...]"
mode=${1:?$usage} lint=${2:?$usage}
shift 2
cd "$(dirname "${BASH_SOURCE[0]}")/../.."
list=$PWD/checks/sql-place/list.json
[ "$#" -gt 0 ] || mapfile -t patterns < <(go run ./cmd/dispatch-modules patterns)
[ "$#" -eq 0 ] || patterns=("$@")

report=$(mktemp)
trap 'rm -f -- "$report"' EXIT
code=0
"$lint" run -c .golangci-sql-place.yml --timeout 20m --output.json.path "$report" "${patterns[@]}" || code=$?
export LINT_BASELINE_TOOL_EXIT=$code LINT_BASELINE_MODULE=packages/envoy
LINT_BASELINE_UPDATE="bash packages/envoy/checks/sql-place/sql-place.sh update <golangci-lint>" \
  go -C ../../tools run ./lintbaseline/cmd/lint-baseline "$mode" --tool golangci-lint --baseline "$list" < "$report"
