#!/usr/bin/env bash
set -euo pipefail

lint=${1:?usage: planted.sh <golangci-lint>}
cd "$(dirname "${BASH_SOURCE[0]}")/../.."
api=internal/dispatch/api
report=$(mktemp)
trap 'rm -f -- "$report" '"$api"'/zz_planted_*.go' EXIT
for case in checks/sql-place/testdata/planted/*.go.txt; do
  name=${case##*/}
  cp -- "$case" "$api/zz_planted_${name%.txt}"
done
"$lint" run -c .golangci-sql-place.yml --output.json.path "$report" "./$api" || true
for case in checks/sql-place/testdata/planted/*.go.txt; do
  name=${case##*/} name=${name%.go.txt}
  jq -r --arg name "$name" --arg file "$api/zz_planted_$name.go" \
    '[.Issues[] | select(.Pos.Filename == $file) | .FromLinter] | group_by(.) | map("\(.[0]) \(length)") | "\($name): \(if length == 0 then "PASSES" else "refused, " + join(", ") end)"' "$report"
done
jq -r '.Issues[] | select(.FromLinter == "typecheck") | "TYPECHECK \(.Pos.Filename):\(.Pos.Line) \(.Text)"' "$report"
