#!/usr/bin/env bash
# W47 rerun, inside a build Job at a commit that holds the head plus .w47/ (manifest.tsv, the
# revert patches and this script). For each manifest line (MANIFEST-FORMAT.md): the selected
# rows once at the head, then with only that revert applied. A line holds when the rows pass at
# the head with none failing, and under the revert at least one fails at the named file:line.
# Results go to /work/out/w47-results.tsv, one line per manifest line, and each run's output to
# /work/out/w47-logs/.
set -u
root=$(git rev-parse --show-toplevel)
cd "$root" || exit 3
manifest=.w47/manifest.tsv
out=/work/out
logs=$out/w47-logs
mkdir -p "$logs"
results=$out/w47-results.tsv
printf 'verdict\tkind\trow\trepair\trevert\thead\treverted\tnamed\tfailed_at\n' >"$results"

preload="--preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts --preload @legion/test-fixtures/row-deadline"

# Runs one selection; prints "<pass> <fail>" and leaves the output in $2.
run_selection() {
  local kind=$1 log=$2 file=$3 pattern=$4
  if [[ $kind == web ]]; then
    (cd packages/dispatch && timeout 900 bun test --timeout 60000 $preload "$file" -t "$pattern") >"$log" 2>&1
    local pass fail
    pass=$(grep -a -E '^\s*[0-9]+ pass$' "$log" | tail -1 | tr -dc 0-9)
    fail=$(grep -a -E '^\s*[0-9]+ fail$' "$log" | tail -1 | tr -dc 0-9)
    echo "${pass:-0} ${fail:-0}"
  else
    (cd packages/envoy && timeout 1800 go test -count=1 -run "$pattern" -v "$file") >"$log" 2>&1
    local pass fail
    pass=$(grep -a -c -E '^\s*--- PASS' "$log")
    fail=$(grep -a -c -E '^\s*--- FAIL' "$log")
    echo "${pass:-0} ${fail:-0}"
  fi
}

# The test-file:line locations a run's failures name.
failed_at() {
  grep -a -oE '[A-Za-z0-9_.-]+\.test\.tsx?:[0-9]+|[A-Za-z0-9_]+_test\.go:[0-9]+' "$1" | sort -u | tr '\n' ' '
}

declare -A head_seen
index=0
while IFS=$'\t' read -r kind row repair revert file pattern assertion; do
  [[ -z $kind || $kind == \#* ]] && continue
  index=$((index + 1))
  key="$kind|$file|$pattern"
  head_log=$logs/head-$index.log
  if [[ -z ${head_seen[$key]:-} ]]; then
    head_seen[$key]=$(run_selection "$kind" "$head_log" "$file" "$pattern")
    head_seen[$key]="${head_seen[$key]}|$head_log"
  fi
  read -r head_pass head_fail <<<"${head_seen[$key]%%|*}"
  rev_log=$logs/revert-$index-$row-$repair.log
  if ! git apply -p1 ".w47/$revert"; then
    printf 'NOT-APPLIED\t%s\t%s\t%s\t%s\t%s/%s\t-\t%s\t-\n' "$kind" "$row" "$repair" "$revert" "$head_pass" "$head_fail" "$assertion" >>"$results"
    continue
  fi
  read -r rev_pass rev_fail <<<"$(run_selection "$kind" "$rev_log" "$file" "$pattern")"
  git apply -R -p1 ".w47/$revert" || { echo "revert $revert does not reverse" >&2; exit 3; }
  at=$(failed_at "$rev_log")
  named=${assertion%% *}
  verdict=DIFFERS
  if ((head_pass > 0 && head_fail == 0 && rev_fail > 0)) && [[ " $at " == *" $named "* ]]; then
    verdict=HOLDS
  fi
  printf '%s\t%s\t%s\t%s\t%s\t%s/%s\t%s/%s\t%s\t%s\n' "$verdict" "$kind" "$row" "$repair" "$revert" \
    "$head_pass" "$head_fail" "$rev_pass" "$rev_fail" "$assertion" "$at" >>"$results"
  echo "$verdict $row $repair: head $head_pass/$head_fail, reverted $rev_pass/$rev_fail, named $named, failed at $at"
done <"$manifest"
cat "$results"
grep -q -E '^(DIFFERS|NOT-APPLIED)' "$results" && exit 1
exit 0
