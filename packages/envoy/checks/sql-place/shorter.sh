#!/usr/bin/env bash
set -euo pipefail

base=${1:?usage: shorter.sh <list.json of the base>}
head=$(dirname "${BASH_SOURCE[0]}")/list.json
jq -rn --slurpfile base "$base" --slurpfile head "$head" '
  def counts: reduce (.[0] | to_entries[].value | to_entries[]) as $r ({}; .[$r.key] += $r.value.count);
  ($base | counts) as $b | [$head | counts | to_entries[] | select(.value > ($b[.key] // 0)) |
    "\(.key): the list holds \(.value) findings, and the base holds \($b[.key] // 0): move the SQL to a store package"] |
  if length > 0 then join("\n") + "\n" | halt_error(1) else empty end' || { echo "the list may only get shorter" >&2; exit 1; }
