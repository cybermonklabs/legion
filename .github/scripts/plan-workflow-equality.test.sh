#!/usr/bin/env bash
# Tests for plan-workflow-equality.sh's independently invoked routes, their comparison and the combined run.
# The fake quint-check.sh replays bounded, saved TLC output and exits with a status chosen by each case; no case
# runs Quint, Java or TLC. The real routes wrap that output with their properties and the checker's exit status.
# The saved fixtures stay raw: they are the two agreeing runs of shard 0 of a 2,048-way split of ci_shape_1232 in
# one build Job of 4 CPUs, at 58,065 generated states, 4,320 distinct states and depth 44. Their .txt suffix keeps
# them out of .gitignore's *.log rule. Those old measurements prove no result for the current model.
#
# Run from anywhere: .github/scripts/plan-workflow-equality.test.sh
# CI runs it as //.github/scripts:plan_workflow_equality_test.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/plan-workflow-equality.sh"
logs="$script_dir/testdata/plan-workflow-equality"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# run_script <directory> <argument>...: sets out and status.
run_script() {
  local dir=$1
  shift
  status=0
  out=$(cd "$dir" && "$@" 2>&1) || status=$?
}

# A model declaring two properties, beside the real script and a bounded external-checker fake.
run_dir() {
  local dir="$work/$1"
  mkdir -p "$dir/scripts" "$dir/model"
  ln -s "$script" "$dir/scripts/plan-workflow-equality.sh"
  cat > "$dir/scripts/quint-check.sh" <<'QC'
#!/usr/bin/env bash
set -euo pipefail
dir=$(cd "$(dirname "$0")/.." && pwd)
case $1 in
  tlc) route=compile ;;
  tlc-data) route=data ;;
  *) exit 3 ;;
esac
printf '%s\n' "$route" >> "$dir/routes"
cat -- "$dir/$route.log"
exit "$(cat -- "$dir/$route.status")"
QC
  chmod +x "$dir/scripts/quint-check.sh"
  cp "$logs/compile.txt" "$dir/compile.log"
  cp "$logs/data.txt" "$dir/data.log"
  echo 0 > "$dir/compile.status"
  echo 0 > "$dir/data.status"
  printf 'module family_data {\n  val attestedDone = wf::attestedDone\n  val noOwnPass = wf::noOwnPass\n}\n' \
    > "$dir/model/family_data.qnt"
  echo "$dir"
}
compile_route() { run_script "$1/model" "$1/scripts/plan-workflow-equality.sh" compile m.qnt traces/e; }
data_route() { run_script "$1/model" "$1/scripts/plan-workflow-equality.sh" data d.tla c.tla 0123 traces/e; }
compare_routes() { run_script "$work" "$script" compare "$1/model/traces/e-compile.log" "$1/model/traces/e-data.log"; }
combined_run() { run_script "$1/model" "$1/scripts/plan-workflow-equality.sh" run m.qnt d.tla c.tla 0123 traces/e; }

# A passing pair produced by independently invoked CLI routes, not hand-written log metadata.
dir=$(run_dir separate)
echo "case: independently invoked routes followed by comparison pass when both hold and agree"
compile_route "$dir"
check "compile exits 0" "$(is "$status" 0)"
check "only the compile route ran" "$(is "$(cat "$dir/routes")" compile)"
data_route "$dir"
check "data exits 0" "$(is "$status" 0)"
compare_routes "$dir"
check "comparison exits 0" "$(is "$status" 0)"
compile_log="$dir/model/traces/e-compile.log"
data_log="$dir/model/traces/e-data.log"

# Change one observation, preserving the real route's header and trailer.
changed() {
  sed -e "$2" -- "$data_log" > "$work/$1"
  echo "$work/$1"
}

echo "case: comparison rejects differences in generated states, distinct states and depth"
log=$(changed distinct.log 's/^58065 states generated, 4320 distinct/58065 states generated, 4321 distinct/')
run_script "$work" "$script" compare "$compile_log" "$log"
check "distinct states differ: exits 1" "$(is "$status" 1)"
check "reports the actual distinct counts" "$(contains "$out" '4320 and 4321')"
log=$(changed generated.log 's/^58065 states generated/58066 states generated/')
run_script "$work" "$script" compare "$compile_log" "$log"
check "generated states differ: exits 1" "$(is "$status" 1)"
check "reports the actual generated counts" "$(contains "$out" '58065 and 58066')"
log=$(changed depth.log 's/search is 44\./search is 45./')
run_script "$work" "$script" compare "$compile_log" "$log"
check "depth differs: exits 1" "$(is "$status" 1)"
check "reports the actual depths" "$(contains "$out" '44 and 45')"
log=$(changed all.log 's/^58065 states generated, 4320 distinct/1,058,065 states generated, 14,320 distinct/;s/search is 44\./search is 45./')
run_script "$work" "$script" compare "$compile_log" "$log"
check "all three differ: exits 1" "$(is "$status" 1)"
check "reads the comma-separated counts" "$(contains "$out" '58065 and 1058065.*4320 and 14320.*44 and 45')"

echo "case: comparison rejects missing, incomplete and no-verdict logs and empty searches"
for change in \
  'no-verdict|/^Model checking completed. No error has been found.$/d' \
  'error|s/^Model checking completed. No error has been found.$/Error: Invariant noOwnPass is violated./' \
  'queue|s/0 states left on queue\./12 states left on queue./' \
  'no-count|/ distinct states found, 0 states left on queue\.$/d' \
  'no-depth|/^The depth of the complete state graph search/d' \
  'zero-generated|s/^58065 states generated/0 states generated/' \
  'zero-distinct|s/4320 distinct states found/0 distinct states found/' \
  'no-properties|1d' \
  'no-exit-status|$d'; do
  name=${change%%|*}
  log=$(changed "$name.log" "${change#*|}")
  run_script "$work" "$script" compare "$compile_log" "$log"
  check "$name: exits 1" "$(is "$status" 1)"
done
run_script "$work" "$script" compare "$compile_log" "$work/missing.log"
check "missing log: exits 1" "$(is "$status" 1)"
run_script "$work" "$script" compare "$logs/compile.txt" "$logs/data.txt"
check "raw counts without route metadata: exits 1" "$(is "$status" 1)"
run_script "$work" "$script" compare "$compile_log" "$compile_log"
check "one route cannot stand for both: exits 1" "$(is "$status" 1)"

# changed_pair <name> <sed expression>: the same change in both real route logs, written to distinct paths.
changed_pair() {
  sed -e "$2" -- "$compile_log" > "$work/$1-compile.log"
  sed -e "$2" -- "$data_log" > "$work/$1-data.log"
}

echo "case: paired logs that agree but checked nothing or name no properties fail at each route's own guard"
# Equal counts and equal (missing) property lists leave the comparison nothing to reject, so only the
# validation of each route log can refuse these pairs.
for change in \
  'zero-generated|s/^58065 states generated/0 states generated/' \
  'zero-distinct|s/4320 distinct states found/0 distinct states found/' \
  'no-properties|1d'; do
  IFS='|' read -r name edit <<< "$change"
  changed_pair "pair-$name" "$edit"
  run_script "$work" "$script" compare "$work/pair-$name-compile.log" "$work/pair-$name-data.log"
  check "paired $name: exits 1" "$(is "$status" 1)"
done

echo "case: successful TLC output followed by a nonzero checker exit cannot pass"
for route in compile data; do
  dir=$(run_dir "separate-$route-fails")
  echo 7 > "$dir/$route.status"
  compile_route "$dir"
  if [[ $route == compile ]]; then check "compile preserves exit 7" "$(is "$status" 7)"; fi
  data_route "$dir"
  if [[ $route == data ]]; then check "data preserves exit 7" "$(is "$status" 7)"; fi
  compare_routes "$dir"
  check "$route's nonzero exit prevents comparison passing" "$(is "$status" 1)"
done

echo "case: routes that checked unequal property lists cannot pass"
dir=$(run_dir different-properties)
compile_route "$dir"
printf 'module family_data {\n  val attestedDone = wf::attestedDone\n}\n' > "$dir/model/family_data.qnt"
data_route "$dir"
compare_routes "$dir"
check "exits 1 despite matching TLC counts" "$(is "$status" 1)"

echo "case: combined run still holds both routes and compares them"
dir=$(run_dir combined)
combined_run "$dir"
check "matching runs exit 0" "$(is "$status" 0)"
for route in compile data; do
  dir=$(run_dir "combined-$route-fails")
  echo 1 > "$dir/$route.status"
  combined_run "$dir"
  check "$route failure exits 1" "$(is "$status" 1)"
  check "both routes ran even after a failed compile" "$(is "$(cat "$dir/routes")" $'compile\ndata')"
done
dir=$(run_dir combined-differ)
sed -i 's/^58065 states generated, 4320 distinct/58065 states generated, 4321 distinct/' "$dir/data.log"
combined_run "$dir"
check "successful checker exits with different counts exit 1" "$(is "$status" 1)"

echo "case: the script refuses unsupported arguments and routes with no properties"
for args in 'compare one.log' 'compile m.qnt' 'data d.tla c.tla' 'run m.qnt' 'equal'; do
  read -ra argv <<< "$args"
  run_script "$work" "$script" "${argv[@]}"
  check "$args: exits 2" "$(is "$status" 2)"
done
dir=$(run_dir no-family)
run_script "$dir" "$dir/scripts/plan-workflow-equality.sh" run m.qnt d.tla c.tla 0123 traces/e
check "no family_data.qnt: exits 2" "$(is "$status" 2)"
check "no route ran" "$(is "$([[ -e $dir/routes ]] && echo ran || echo none)" none)"
printf 'module family_data {}\n' > "$dir/model/family_data.qnt"
compile_route "$dir"
check "no declared properties: exits 2" "$(is "$status" 2)"

summary "plan-workflow-equality.sh"
