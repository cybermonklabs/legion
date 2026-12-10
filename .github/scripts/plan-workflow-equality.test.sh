#!/usr/bin/env bash
# Tests for `plan-workflow-equality.sh`: its comparison of the TLC run of a module compiled with its plans and the
# TLC run of the module compiled once with the same plans as data, on saved TLC logs, and its run of the two.
#
# The saved logs under testdata/plan-workflow-equality are the TLC runs of one build Job of 4 CPUs on the eight
# plans of shard 0 of the 2,048-way split of ci_shape_1232: compile.txt on the compile of that shard's own main
# module, and data.txt on the compile of family_data.qnt with the shard's plans as the data module plans_data_0.tla.
# Their suffix is .txt, since .gitignore keeps every *.log out of git.
# They agree, at 58,065 states generated, 4,320 distinct states and depth 44. A case that needs a log that differs
# writes it from one of them, one line changed.
#
# The run cases symlink the real script into a directory of their own, beside a quint-check.sh of the case's own
# that records its arguments, prints the saved log of its kind (compile.txt for tlc, data.txt for tlc-data) and
# exits with the case's status for that kind, so no case runs Quint, Java or TLC.
#
# Run from anywhere: .github/scripts/plan-workflow-equality.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/plan-workflow-equality.sh"
logs="$script_dir/testdata/plan-workflow-equality"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# run_script <directory> <argument>...: the script from that directory; sets out and status.
run_script() {
  local dir=$1
  shift
  set +e
  out=$(cd "$dir" && "$@" 2>&1)
  status=$?
  set -e
}

# changed <name> <sed expression>: data.txt with the expression applied, at $work/<name>; prints its path.
changed() {
  sed -e "$2" -- "$logs/data.txt" > "$work/$1"
  echo "$work/$1"
}

echo "case: compare passes the saved logs, which agree"
run_script "$work" "$script" compare "$logs/compile.txt" "$logs/data.txt"
check "exits 0" "$(is "$status" 0)"
check "prints the compile's counts" "$(contains "$out" "^plan-workflow-equality.sh: the compile's run: 58065 states generated, 4320 distinct states, depth 44 ")"
check "prints the data route's counts" "$(contains "$out" "^plan-workflow-equality.sh: the data route's run: 58065 states generated, 4320 distinct states, depth 44 ")"
check "and passes" "$(contains "$out" 'the routes agree: 58065 states generated, 4320 distinct states, depth 44: pass$')"

echo "case: compare fails runs that differ in distinct states, states generated or depth, naming each difference"
log=$(changed distinct.log 's/^58065 states generated, 4320 distinct/58065 states generated, 4321 distinct/')
run_script "$work" "$script" compare "$logs/compile.txt" "$log"
check "distinct states: exits 1" "$(is "$status" 1)"
check "and names them" "$(contains "$out" 'the routes differ in distinct states, 4320 and 4321: fail$')"
log=$(changed generated.log 's/^58065 states generated/58066 states generated/')
run_script "$work" "$script" compare "$logs/compile.txt" "$log"
check "states generated: exits 1" "$(is "$status" 1)"
check "and names them" "$(contains "$out" 'the routes differ in states generated, 58065 and 58066: fail$')"
log=$(changed depth.log 's/search is 44\./search is 45./')
run_script "$work" "$script" compare "$log" "$logs/compile.txt"
check "depth: exits 1" "$(is "$status" 1)"
check "and names it" "$(contains "$out" 'the routes differ in depth, 45 and 44: fail$')"
log=$(changed all.log 's/^58065 states generated, 4320 distinct/1,058,065 states generated, 14,320 distinct/;s/search is 44\./search is 45./')
run_script "$work" "$script" compare "$logs/compile.txt" "$log"
check "all three: exits 1" "$(is "$status" 1)"
check "and names all three, its counts read without their commas" \
  "$(contains "$out" 'the routes differ in states generated, 58065 and 1058065; distinct states, 4320 and 14320; depth, 44 and 45: fail$')"

echo "case: compare fails a log of a search that found an error, did not end, or has no count or depth"
log=$(changed error.log 's/^Model checking completed. No error has been found.$/Error: Invariant noOwnPass is violated./')
run_script "$work" "$script" compare "$logs/compile.txt" "$log"
check "an error found: exits 1" "$(is "$status" 1)"
check "and says so" "$(contains "$out" "the data route's run: $log holds no TLC search that ended with no error found")"
log=$(changed queue.log 's/0 states left on queue\./12 states left on queue./')
run_script "$work" "$script" compare "$logs/compile.txt" "$log"
check "states left on queue: exits 1" "$(is "$status" 1)"
check "and says the search did not end" "$(contains "$out" "counts 12 states left on queue: the search did not end")"
log=$(changed no-count.log '/ distinct states found, 0 states left on queue\.$/d')
run_script "$work" "$script" compare "$logs/compile.txt" "$log"
check "no final count: exits 1" "$(is "$status" 1)"
check "and says so" "$(contains "$out" 'holds no count of states generated, distinct states and states left on queue')"
log=$(changed no-depth.log '/^The depth of the complete state graph search/d')
run_script "$work" "$script" compare "$logs/compile.txt" "$log"
check "no depth: exits 1" "$(is "$status" 1)"
check "and says so" "$(contains "$out" 'holds no depth of a complete state graph search')"
run_script "$work" "$script" compare "$logs/compile.txt" "$work/none.log"
check "no log at all: exits 1" "$(is "$status" 1)"
check "and says the log lacks its counts" "$(contains "$out" 'a run.s log lacks its counts, so nothing shows the two routes agree: fail$')"

echo "case: the script refuses arguments it does not take"
run_script "$work" "$script" compare "$logs/compile.txt"
check "compare of one log exits 2" "$(is "$status" 2)"
run_script "$work" "$script" equal
check "an unknown mode exits 2" "$(is "$status" 2)"
check "and prints the usage" "$(contains "$out" '^plan-workflow-equality.sh: usage: ')"

# A directory with the script and a quint-check.sh of the case's own, and a family_data.qnt of two properties.
run_dir() {
  local dir="$work/$1"
  mkdir -p "$dir/scripts" "$dir/model"
  ln -s "$script" "$dir/scripts/plan-workflow-equality.sh"
  cat > "$dir/scripts/quint-check.sh" <<'QC'
#!/usr/bin/env bash
dir=$(cd "$(dirname "$0")/.." && pwd)
printf '%s\n' "$*" >> "$dir/quint-check.args"
case $1 in
  tlc) cat -- "$dir/compile.log"; exit "$(cat -- "$dir/compile.status")" ;;
  tlc-data) cat -- "$dir/data.log"; exit "$(cat -- "$dir/data.status")" ;;
esac
exit 3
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

echo "case: run holds family_data.qnt's properties on both routes, keeps both logs and passes where they agree"
dir=$(run_dir run-agree)
run_script "$dir/model" "$dir/scripts/plan-workflow-equality.sh" run shards/approved_0.qnt shards/plans_data_0.tla \
  /c/family_data.tla 0123 traces/equal-shard-0
check "exits 0" "$(is "$status" 0)"
check "the compile's route is the tlc kind on the module, with every property" \
  "$(is "$(sed -n 1p "$dir/quint-check.args")" 'tlc hold shards/approved_0.qnt traces/equal-shard-0-compile.json attestedDone noOwnPass')"
check "the data route is the tlc-data kind on the compiled module, bound to the data" \
  "$(is "$(sed -n 2p "$dir/quint-check.args")" 'tlc-data hold /c/family_data.tla 0123 shards/plans_data_0.tla FAMILY_PLANS=PlansData traces/equal-shard-0-data.json attestedDone noOwnPass')"
check "each run's log is kept beside its trace file" \
  "$(cmp -s "$dir/model/traces/equal-shard-0-compile.log" "$logs/compile.txt" && cmp -s "$dir/model/traces/equal-shard-0-data.log" "$logs/data.txt" && echo true || echo false)"
check "and passes" "$(contains "$out" 'the routes agree: 58065 states generated, 4320 distinct states, depth 44: pass$')"

echo "case: run fails where either route fails, and runs the data route after a compile's run that failed"
dir=$(run_dir run-compile-fails)
echo 1 > "$dir/compile.status"
run_script "$dir/model" "$dir/scripts/plan-workflow-equality.sh" run m.qnt d.tla c.tla 0123 traces/e
check "a failed compile's run: exits 1" "$(is "$status" 1)"
check "the data route ran still" "$(is "$(wc -l < "$dir/quint-check.args")" 2)"
check "and it says both must pass" "$(contains "$out" "the compile's run exited 1, the data route's 0")"
dir=$(run_dir run-data-fails)
echo 2 > "$dir/data.status"
run_script "$dir/model" "$dir/scripts/plan-workflow-equality.sh" run m.qnt d.tla c.tla 0123 traces/e
check "a refused data route: exits 1" "$(is "$status" 1)"
check "and says both must pass" "$(contains "$out" 'both runs must pass before their counts can agree: fail$')"

echo "case: run fails two runs that pass and differ"
dir=$(run_dir run-differ)
sed -i 's/^58065 states generated, 4320 distinct/58065 states generated, 4321 distinct/' "$dir/data.log"
run_script "$dir/model" "$dir/scripts/plan-workflow-equality.sh" run m.qnt d.tla c.tla 0123 traces/e
check "exits 1" "$(is "$status" 1)"
check "and names the difference" "$(contains "$out" 'the routes differ in distinct states, 4320 and 4321: fail$')"

echo "case: run refuses a directory with no family_data.qnt"
dir=$(run_dir run-nowhere)
run_script "$dir" "$dir/scripts/plan-workflow-equality.sh" run m.qnt d.tla c.tla 0123 traces/e
check "exits 2" "$(is "$status" 2)"
check "and runs no route" "$(is "$([ -e "$dir/quint-check.args" ] && echo ran || echo none)" none)"

summary "plan-workflow-equality.sh"
