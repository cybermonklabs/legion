#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/graph-checks.XXXXXXXXXX")
export TMPDIR=$work
cleanup() {
  if [ "$FAIL" -ne 0 ]; then
    for output in "$work"/*.out; do
      printf '\n--- %s ---\n' "${output##*/}"
      cat "$output"
    done
  fi
  rm -rf "$work"
}
trap cleanup EXIT

tree=$work/tree
mkdir -p "$tree/.github/scripts" "$tree/bazel"
cp "$script_dir/graph-checks.sh" "$tree/.github/scripts/"
stand_in() {
  local name
  name=$(basename "$1")
  cat > "$tree/$1" <<SH
#!/usr/bin/env bash
echo "$name \$*" >> "\$CASE_DIR/ran"
rules=none
while [ \$# -gt 0 ]; do [ "\$1" != --rules ] || rules=\$2; shift; done
echo "$name \$rules" >> "\$CASE_DIR/rules"
exit "\$(cat "\$CASE_DIR/$name" 2>/dev/null || echo 0)"
SH
  chmod +x "$tree/$1"
}
stand_in .github/scripts/check-image-trigger-paths.sh
stand_in bazel/test-inventory.sh
stand_in .github/scripts/check-planted-modes.sh
stand_in .github/scripts/ci-leg.test.sh
for program in graph_inputs.py go_name_lists.py deadline_timeouts.py; do
  stand_in ".github/scripts/$program.sh"
  printf 'import os, sys\nos.execv("%s", ["%s"] + sys.argv[1:])\n' \
    "$tree/.github/scripts/$program.sh" "$tree/.github/scripts/$program.sh" > "$tree/.github/scripts/$program"
done
cat > "$work/bazel" <<'SH'
#!/usr/bin/env bash
echo "bazel $*" >> "$CASE_DIR/ran"
case "$1" in
  run) echo '{"Files": ["x"], "Data": [], "Tools": []}' ;;
  test)
    status=$(cat "$CASE_DIR/bazel-test" 2>/dev/null || echo 4)
    case "$status" in
      4) echo "ERROR: No test targets were found, yet testing was requested" ;;
      2) echo "ERROR: --remote_timeoutt=120s :: Unrecognized option: --remote_timeoutt=120s" ;;
    esac
    exit "$status" ;;
esac
SH
chmod +x "$work/bazel"
git_tree() { git -C "$tree" -c user.name=harness -c user.email=harness@example.invalid "$@"; }
git_tree init -q
git_tree add -A
git_tree commit -q -m base
change_base=$(git_tree rev-parse HEAD)
git_tree commit -q --allow-empty -m head
run_env=()

run() {
  local name=$1 status=0
  shift
  mkdir -p "$work/$name"
  : > "$work/$name/ran"
  : > "$work/$name/rules"
  (cd "$work" && env -u GITHUB_ACTIONS -u RUNNER_TEMP CASE_DIR="$work/$name" BAZEL="$work/bazel" LEGION_BASE_SHA="$change_base" \
    "${run_env[@]}" "$tree/.github/scripts/graph-checks.sh" "$@") > "$work/$name.out" 2>&1 || status=$?
  echo "$status" > "$work/$name.status"
}
case_dir() { mkdir -p "$work/$1"; printf '%s' "$work/$1"; }
echo '{}' > "$work/execution.json"

echo "all pass"
run pass --execution "$work/execution.json"
check "it exits 0" "$(is "$(cat "$work/pass.status")" 0)"
check "it runs the other graph checks and the failed-target query" \
  "$(is "$(sed -E 's/ --(rules|execution) .*//; s/ +$//' "$work/pass/ran" | paste -sd ' ' -)" "check-image-trigger-paths.sh test-inventory.sh graph_inputs.py.sh go_name_lists.py.sh deadline_timeouts.py.sh check-planted-modes.sh ci-leg.test.sh --failed-targets-graph bazel test --config=remote //bazel/remote:all_files")"
check "it hands the checker the --execution file" \
  "$(contains "$(grep '^graph_inputs.py.sh' "$work/pass/ran")" "^graph_inputs.py.sh --execution $work/execution.json --rules ")"
check "it prints each check's ceiling" \
  "$(is "$(grep -o 'ceiling [0-9]* s' "$work/pass.out" | paste -sd ' ' -)" "ceiling 600 s ceiling 360 s ceiling 600 s ceiling 360 s ceiling 60 s ceiling 120 s ceiling 120 s")"
check "it prints none of a passing Bazel's output" "$(is "$(grep -c 'No test targets' "$work/pass.out" || true)" 0)"
check "checks that read their own inputs get no rule-graph file" \
  "$(is "$(grep -E '^(check-(image|planted)|ci-leg\.test\.sh)' "$work/pass/rules" | cut -d' ' -f2 | paste -sd ' ' -)" "none none none")"
rules_file=$(grep -Ev '^(check-(image|planted)|ci-leg\.test\.sh)' "$work/pass/rules" | awk '{print $2}' | sort -u)
check "every other check gets the same one" \
  "$(is "$(grep -cEv '^(check-(image|planted)|ci-leg\.test\.sh)' "$work/pass/rules") $(wc -l <<< "$rules_file") $(grep -c '^none$' <<< "$rules_file" || true)" "4 1 0")"
run pass_again --execution "$work/execution.json"
check "and the next run a new one" "$(is "$(grep -Ev '^(check-(image|planted)|ci-leg\.test\.sh)' "$work/pass_again/rules" | awk '{print $2}' | sort -u | grep -cxF "$rules_file" || true)" 0)"

echo "one fails"
echo 1 > "$(case_dir inventory)/test-inventory.sh"
run inventory --execution "$work/execution.json"
check "it exits 1" "$(is "$(cat "$work/inventory.status")" 1)"
check "it names the failed check" "$(contains "$(cat "$work/inventory.out")" '^::error::the test inventory failed (exit 1)')"
check "the other checks still run" "$(is "$(wc -l < "$work/inventory/ran")" 8)"

echo "past a ceiling"
echo 124 > "$(case_dir ceiling)/check-image-trigger-paths.sh"
run ceiling --execution "$work/execution.json"
check "it exits 1" "$(is "$(cat "$work/ceiling.status")" 1)"
check "it names the check and its bound" \
  "$(contains "$(cat "$work/ceiling.out")" '^::error::the image trigger check ran past its 600 s ceiling .* so it is incomplete, not passed')"

echo "audit fails"
echo 1 > "$(case_dir audit)/graph_inputs.py.sh"
run audit --execution "$work/execution.json"
check "it exits 1" "$(is "$(cat "$work/audit.status")" 1)"
check "it names the audit" "$(contains "$(cat "$work/audit.out")" '^::error::the graph-input audit failed')"
check "the Go name lists do not run after it" "$(is "$(grep -c '^go_name_lists' "$work/audit/ran" || true)" 0)"
check "the deadline timeouts still run" "$(is "$(grep -c '^deadline_timeouts' "$work/audit/ran" || true)" 1)"

echo "deadlines fail"
echo 1 > "$(case_dir deadlines)/deadline_timeouts.py.sh"
run deadlines --execution "$work/execution.json"
check "it exits 1" "$(is "$(cat "$work/deadlines.status")" 1)"
check "it names the deadline timeouts" "$(contains "$(cat "$work/deadlines.out")" '^::error::the deadline timeouts failed (exit 1)')"

echo "deadlines after ci-leg.sh retires"
mkdir -p "$tree/.github/workflows"
cat > "$tree/.github/workflows/ci.yaml" <<'YAML'
jobs:
  ci:
    steps:
      - run: bazel test --test_timeout=60,300,900,4200 //p:all
YAML
cp "$script_dir/deadline_timeouts.py" "$tree/.github/scripts/"
cat > "$tree/.github/scripts/graph_inputs.py" <<'PY'
import json
import os
import sys
from pathlib import Path

seconds = os.environ["PLANTED_DEADLINE"]
rule = {"type": "RULE", "rule": {
    "name": "//p:planted_test", "ruleClass": "sh_test", "attribute": [
        {"name": "timeout", "explicitlySpecified": True, "stringValue": "long"},
        {"name": "tags", "stringListValue": [f"deadline:{seconds}"]},
    ],
}}
Path(sys.argv[sys.argv.index("--rules") + 1]).write_text(json.dumps(rule) + "\n")
PY
run_env=(PYTHONPATH="$script_dir/../../bazel" PLANTED_DEADLINE=901)
run retired_over --execution "$work/execution.json"
check "the graph check rejects a deadline above the pinned timeout with no ci-leg.sh" \
  "$(is "$(cat "$work/retired_over.status") $(grep -c '//p:planted_test: its deadline of 901 s is longer than its timeout long (900 s)' "$work/retired_over.out")" "1 1")"
run_env=(PYTHONPATH="$script_dir/../../bazel" PLANTED_DEADLINE=900)
run retired_fits --execution "$work/execution.json"
check "the graph check accepts a deadline equal to the pinned timeout with no ci-leg.sh" \
  "$(is "$(cat "$work/retired_fits.status")" 0)"
run_env=()
git_tree checkout -q -- .github/scripts/graph_inputs.py .github/scripts/deadline_timeouts.py
rm "$tree/.github/workflows/ci.yaml"

echo "planted modes fail"
echo 1 > "$(case_dir modes)/check-planted-modes.sh"
run modes --execution "$work/execution.json"
check "it exits 1" "$(is "$(cat "$work/modes.status")" 1)"
check "it names the planted file modes" "$(contains "$(cat "$work/modes.out")" '^::error::the planted file modes failed (exit 1)')"

echo "failed-target query fails"
echo 1 > "$(case_dir failed_tree)/ci-leg.test.sh"
run failed_tree --execution "$work/execution.json"
check "a missing whole-tree mark fails the graph checks" "$(is "$(cat "$work/failed_tree.status")" 1)"
check "it names the failed-target query" "$(contains "$(cat "$work/failed_tree.out")" '^::error::the failed-target graph query failed (exit 1)')"

echo "remote refused"
echo 2 > "$(case_dir remote)/bazel-test"
run remote --execution "$work/execution.json"
check "it exits 1" "$(is "$(cat "$work/remote.status")" 1)"
check "it prints Bazel's ERROR line" "$(contains "$(cat "$work/remote.out")" '^ERROR: --remote_timeoutt=120s :: Unrecognized option')"
check "it names the exit" "$(contains "$(cat "$work/remote.out")" '^::error::bazel test --config=remote exited 2 where')"
check "it names the failed check" "$(contains "$(cat "$work/remote.out")" '^::error::the remote configuration failed (exit 1)')"
check "the other checks ran" "$(is "$(wc -l < "$work/remote/ran")" 8)"
echo 0 > "$(case_dir remote_zero)/bazel-test"
run remote_zero --execution "$work/execution.json"
check "a run that exits 0 fails it too" "$(is "$(cat "$work/remote_zero.status")" 1)"

echo "no execution"
run noexec
check "it exits 0" "$(is "$(cat "$work/noexec.status")" 0)"
check "it asks Bazel for ExecutedByCI over the checkout" \
  "$(is "$(grep '^bazel run ' "$work/noexec/ran")" "bazel run //tools/bazelci/cmd/ci-executed -- --workspace $tree")"
check "it hands the checker a file of what Bazel printed" \
  "$(is "$(grep -c '^graph_inputs.py.sh --execution /' "$work/noexec/ran")" 1)"

echo "usage"
run usage --bogus
check "it exits 2" "$(is "$(cat "$work/usage.status")" 2)"
check "it runs no check" "$(is "$(wc -l < "$work/usage/ran")" 0)"
echo "the checker of the change base"
check "a tree whose checker files are the change base's runs the inventory once" \
  "$(contains "$(cat "$work/pass.out")" "^graph-checks: the test inventory's checker files are those of the change base ($change_base)")"
inventory_stand_in() {
  cat > "$tree/bazel/test-inventory.sh" <<SH
#!/usr/bin/env bash
cd "\$(dirname "\${BASH_SOURCE[0]}")/.." || exit 2
where=base-tree
[ ! -e head-input.txt ] || where=tree
rules=none
while [ \$# -gt 0 ]; do [ "\$1" != --rules ] || rules=\$2; shift; done
graph=none
[ ! -e "\$rules" ] || graph=\$(cat "\$rules")
[ "\$rules" = none ] || [ -e "\$rules" ] || echo queried > "\$rules"
[ ! -e "\$CASE_DIR/$1-doctor" ] || [ "\$rules" = none ] || echo doctored > "\$rules"
echo "$1 \$where \$rules \$graph" >> "\$CASE_DIR/rules"
echo "$1 \$where \${LEGION_BASE_SHA:-none} \${PYTHONSAFEPATH:-unset}" >> "\$CASE_DIR/env"
echo "$1 \$where \$PWD \$(cat input.txt) \$(cat head-input.txt 2>/dev/null || echo none)" >> "\$CASE_DIR/inputs"
for module in json.py bazel/size_ratchet.py bazel/tomllib.py bazel/xml/__init__.py bazel/__pycache__/size_ratchet.cpython-313.pyc; do
  [ ! -e "\$module" ] || echo "$1 \$where \$module" >> "\$CASE_DIR/modules"
done
[ ! -e "\$CASE_DIR/imports" ] ||
  PYTHONDONTWRITEBYTECODE=1 python3 -c 'import sys; sys.path.insert(0, "bazel"); import json, tomllib, xml; print(sys.argv[1], json.__file__, tomllib.__file__, xml.__file__)' "$1 \$where" >> "\$CASE_DIR/imports"
sed "s#@PWD@#\$PWD#g" "\$CASE_DIR/$1-\$where-lines" 2>/dev/null | if [ "\$graph" = doctored ]; then grep -v '^::error::'; else cat; fi
status=\$(cat "\$CASE_DIR/$1-\$where-status" 2>/dev/null || echo 0)
if [ -e "\$CASE_DIR/check-cap" ]; then
  PYTHONDONTWRITEBYTECODE=1 python3 -c '
import sys
from pathlib import Path

sys.path.insert(0, "bazel/casecap")
from graph import CAP

if int(Path("bazel/casecap/cap.txt").read_text()) > CAP:
    print("::error::test case ratchet: //p:t: raised cap")
    sys.exit(1)
'
  status=\$?
fi
[ ! -e "\$CASE_DIR/$1-\$where-incomplete" ] || exit "\$status"
echo "test inventory: complete"
exit "\$status"
SH
  chmod +x "$tree/bazel/test-inventory.sh"
}
inventory_stand_in base-inventory
echo committed > "$tree/input.txt"
mkdir -p "$tree/bazel/casecap/census"
echo 'package main' > "$tree/bazel/casecap/census/main.go"
echo 'CAP = 1' > "$tree/bazel/casecap/graph.py"
echo 1 > "$tree/bazel/casecap/cap.txt"
git_tree add -A
git_tree commit -q -m "the base's checker"
base=$(git_tree rev-parse HEAD)
change_base=$base
inventory_stand_in test-inventory.sh
git_tree commit -q -am "this tree's checker"
echo uncommitted > "$tree/input.txt"
echo untracked > "$tree/head-input.txt"
printf 'def same_rules(base):\n    return True\n' > "$tree/bazel/size_ratchet.py"
summary_line='test size ratchet: compared 1 exception with change base x'
finding='::error::test size ratchet: //p:t: unlisted test budget (small, moderate, 300)'
named="^::error::the checker of the change base ($base) finds in this tree what it does not find in the base's tree, and this tree's checker does not report it: test size ratchet: //p:t: unlisted test budget (small, moderate, 300)$"
lines() { local name=$1 file=$2; shift 2; printf '%s\n' "$@" > "$(case_dir "$name")/$file-lines"; }
field() { awk -v who="$2" -v where="$3" '$1 == who && $2 == where { $1 = $2 = ""; sub(/^ +/, ""); print }' "$work/$1"; }

lines dropped base-inventory-tree "$summary_line" "$finding"
lines dropped base-inventory-base-tree "$summary_line"
lines dropped test-inventory.sh-tree "$summary_line"
echo 1 > "$work/dropped/base-inventory-tree-status"
inventory_file=$(stat -c '%i %Y' "$tree/bazel/test-inventory.sh")
run dropped --execution "$work/execution.json"
check "a finding the base's checker makes in this tree, not in the base's tree, and this tree's checker drops, fails the run" \
  "$(is "$(cat "$work/dropped.status")" 1)"
check "it names that finding" "$(contains "$(cat "$work/dropped.out")" "$named")"
check "both of its runs compare with the change base, with PYTHONSAFEPATH set" \
  "$(is "$(field dropped/env base-inventory tree) / $(field dropped/env base-inventory base-tree)" "$base 1 / $base 1")"
tree_rules=$(field dropped/rules base-inventory tree)
check "on this tree it queries a rule graph of its own, not the one this tree's checker wrote" \
  "$(is "$([ "${tree_rules% *}" != "$(field dropped/rules test-inventory.sh tree | cut -d' ' -f1)" ] && echo other) ${tree_rules#* }" "other none")"
check "on the base's tree it reads that tree's own graph" "$(is "$(field dropped/rules base-inventory base-tree)" "none none")"
inputs_tree=$(field dropped/inputs base-inventory tree)
inputs_base=$(field dropped/inputs base-inventory base-tree)
check "it runs on a copy of this tree outside the checkout, with this tree's uncommitted and untracked inputs" \
  "$(is "$([ "${inputs_tree%% *}" != "$tree" ] && echo elsewhere) ${inputs_tree#* }" "elsewhere uncommitted untracked")"
check "and on the base's own tree, with the base's inputs" \
  "$(is "$([ "${inputs_base%% *}" != "$tree" ] && echo elsewhere) ${inputs_base#* }" "elsewhere committed none")"
check "neither of its runs sees this tree's added bazel/size_ratchet.py, which this tree's checker sees" \
  "$(is "$(grep -c '^base-inventory ' "$work/dropped/modules" || true) $(field dropped/modules test-inventory.sh tree)" "0 bazel/size_ratchet.py")"
check "this tree's checker file is untouched, its tree is as it was, and both worktrees and their output bases are gone" \
  "$(is "$(stat -c '%i %Y' "$tree/bazel/test-inventory.sh") $(git_tree status --porcelain | wc -l) $(git_tree worktree list | wc -l) $(grep -c '^bazel clean --expunge$' "$work/dropped/ran")" "$inventory_file 3 1 2")"

lines inherited base-inventory-tree "$summary_line" "$finding"
lines inherited base-inventory-base-tree "$summary_line" "$finding"
lines inherited test-inventory.sh-tree "$summary_line"
run inherited --execution "$work/execution.json"
check "a finding the base's tree already has does not fail the run, though this tree's checker drops it" \
  "$(is "$(cat "$work/inherited.status")" 0)"
check "it says so" \
  "$(contains "$(cat "$work/inherited.out")" "^graph-checks: the checker of the change base ($base) finds nothing new in this tree that this tree's checker drops")"

bun_line="::error::Bun timeout ratchet: Command '@PWD@/bazel/bun-tool' failed"
lines paths base-inventory-tree "$summary_line" "$bun_line"
lines paths base-inventory-base-tree "$summary_line" "$bun_line"
lines paths test-inventory.sh-tree "$summary_line"
run paths --execution "$work/execution.json"
check "a line that names a path in each run's own tree is the same finding in both" "$(is "$(cat "$work/paths.status")" 0)"

lines kept base-inventory-tree "$summary_line" "$finding"
lines kept base-inventory-base-tree "$summary_line"
lines kept test-inventory.sh-tree "$summary_line" "$finding" '::error::test case ratchet: //p:u: a new case'
echo 1 > "$work/kept/test-inventory.sh-tree-status"
run kept --execution "$work/execution.json"
check "a new finding this tree's checker reports too fails only the inventory" \
  "$(is "$(cat "$work/kept.status") $(grep -c '^::error::the checker of the change base' "$work/kept.out") $(grep -c '^::error::the test inventory failed' "$work/kept.out")" "1 0 1")"

lines advisory base-inventory-tree "$summary_line" "$finding"
lines advisory base-inventory-base-tree "$summary_line"
lines advisory test-inventory.sh-tree "$summary_line" "$finding"
run advisory --execution "$work/execution.json"
check "a finding this tree's checker prints but passes fails the run, by name" \
  "$(is "$(cat "$work/advisory.status") $(contains "$(cat "$work/advisory.out")" "$named")" "1 true")"

touch "$(case_dir doctored)/test-inventory.sh-doctor"
lines doctored base-inventory-tree "$summary_line" "$finding"
lines doctored base-inventory-base-tree "$summary_line"
lines doctored test-inventory.sh-tree "$summary_line"
run doctored --execution "$work/execution.json"
check "a rule graph this tree's checker rewrites does not hide the finding from the base's checker" \
  "$(is "$(cat "$work/doctored.status") $(contains "$(cat "$work/doctored.out")" "$named") $(field doctored/rules base-inventory tree | cut -d' ' -f2)" "1 true none")"

echo 'X = 1' > "$tree/json.py"
echo 'X = 1' > "$tree/bazel/tomllib.py"
mkdir -p "$tree/bazel/xml" "$tree/bazel/__pycache__"
echo 'X = 1' > "$tree/bazel/xml/__init__.py"
: > "$tree/bazel/__pycache__/size_ratchet.cpython-313.pyc"
touch "$(case_dir modules)/imports"
lines modules base-inventory-tree "$summary_line"
lines modules base-inventory-base-tree "$summary_line"
lines modules test-inventory.sh-tree "$summary_line"
run modules --execution "$work/execution.json"
standard=$(python3 -c 'import json, tomllib, xml; print(json.__file__, tomllib.__file__, xml.__file__)')
check "the base's checker imports the standard json, tomllib and xml, not this tree's json.py, bazel/tomllib.py or bazel/xml" \
  "$(is "$(cat "$work/modules.status") $(field modules/imports base-inventory tree) / $(field modules/imports base-inventory base-tree)" "0 $standard / $standard")"
check "this tree's own checker, which has no such guard, imports this tree's three" \
  "$(is "$(field modules/imports test-inventory.sh tree | tr ' ' '\n' | grep -cvxF -f <(tr ' ' '\n' <<< "$standard"))" 3)"
check "its copy of this tree keeps the root json.py, which PYTHONSAFEPATH keeps off its path, and none of this tree's bazel/ modules or bazel/__pycache__" \
  "$(is "$(grep -c '^base-inventory ' "$work/modules/modules") $(field modules/modules base-inventory tree) $(grep -c '^test-inventory.sh ' "$work/modules/modules")" "1 json.py 5")"
rm -r "$tree/json.py" "$tree/bazel/tomllib.py" "$tree/bazel/xml" "$tree/bazel/__pycache__"

lines partial base-inventory-tree "$summary_line"
lines partial base-inventory-base-tree "$summary_line"
echo 2 > "$work/partial/base-inventory-tree-status"
touch "$work/partial/base-inventory-tree-incomplete"
run partial --execution "$work/execution.json"
check "a base checker that prints its size summary and then exits 2 in this tree fails the run as UNKNOWN" \
  "$(is "$(cat "$work/partial.status") $(grep -c "on this tree did not end with \"test inventory: complete\" and the exit of a finished inventory (exit 2), so what it finds there is UNKNOWN" "$work/partial.out")" "1 1")"

lines crashed base-inventory-tree "$summary_line" 'every test file git tracks is in a Bazel test target (1 files)'
lines crashed base-inventory-base-tree "$summary_line"
echo 1 > "$work/crashed/base-inventory-tree-status"
touch "$work/crashed/base-inventory-tree-incomplete"
run crashed --execution "$work/execution.json"
check "one that stops after its every-test-file line with exit 1 fails it as UNKNOWN too" \
  "$(is "$(cat "$work/crashed.status") $(grep -c "on this tree did not end with \"test inventory: complete\" and the exit of a finished inventory (exit 1)" "$work/crashed.out")" "1 1")"

lines finished_badly base-inventory-tree "$summary_line"
lines finished_badly base-inventory-base-tree "$summary_line"
echo 2 > "$work/finished_badly/base-inventory-tree-status"
run finished_badly --execution "$work/execution.json"
check "one that ends with that line but exits 2 fails it as UNKNOWN" \
  "$(is "$(cat "$work/finished_badly.status") $(grep -c "on this tree did not end with .* (exit 2)" "$work/finished_badly.out")" "1 1")"

lines silent_base base-inventory-tree "$summary_line"
lines silent_base base-inventory-base-tree "$summary_line"
echo 2 > "$work/silent_base/base-inventory-base-tree-status"
touch "$work/silent_base/base-inventory-base-tree-incomplete"
run silent_base --execution "$work/execution.json"
check "a base checker that does not finish on the base's tree fails the run as UNKNOWN" \
  "$(is "$(cat "$work/silent_base.status") $(grep -c "on the change base's tree did not end with \"test inventory: complete\"" "$work/silent_base.out")" "1 1")"

echo 124 > "$(case_dir slow)/base-inventory-tree-status"
run slow --execution "$work/execution.json"
check "a base checker past its ceiling fails the run" \
  "$(is "$(cat "$work/slow.status") $(grep -c "ran past its 360 s ceiling" "$work/slow.out")" "1 1")"

git_tree commit -q --allow-empty -m "the next entry of a merge group, which keeps this tree's checker"
lines group base-inventory-tree "$summary_line" "$finding"
lines group base-inventory-base-tree "$summary_line"
lines group test-inventory.sh-tree "$summary_line"
lines group test-inventory.sh-base-tree "$summary_line"
run group --execution "$work/execution.json"
check "where HEAD^1 holds this tree's checker, the change base's checker still judges the tree" \
  "$(is "$(cat "$work/group.status") $(contains "$(cat "$work/group.out")" "$named")" "1 true")"
git_tree reset -q --soft HEAD^

change_base=
run nobase --execution "$work/execution.json"
check "a run with no change base fails as UNKNOWN" \
  "$(is "$(cat "$work/nobase.status") $(grep -c 'no change base was read' "$work/nobase.out")" "1 1")"
mkdir -p "$work/runner/ci-targets"
echo "$base" > "$work/runner/ci-targets/base.txt"
run_env=(GITHUB_ACTIONS=true RUNNER_TEMP="$work/runner")
lines actions base-inventory-tree "$summary_line" "$finding"
run actions --execution "$work/execution.json"
check "in Actions it reads the change base from the run's ci-targets/base.txt" \
  "$(is "$(cat "$work/actions.status") $(contains "$(cat "$work/actions.out")" "$named")" "1 true")"
rm "$work/runner/ci-targets/base.txt"
run actions_unread --execution "$work/execution.json"
check "and fails as UNKNOWN where it cannot" \
  "$(is "$(cat "$work/actions_unread.status") $(grep -c 'no change base was read' "$work/actions_unread.out")" "1 1")"
run_env=()
change_base=$base

rm "$tree/bazel/size_ratchet.py"
git_tree show "$base:bazel/test-inventory.sh" > "$tree/bazel/test-inventory.sh"
echo '// this tree' >> "$tree/bazel/casecap/census/main.go"
run census --execution "$work/execution.json"
check "a tree whose only checker change is the case census runs the base's checker on it" \
  "$(is "$(cat "$work/census.status") $(grep -c '^::group::the checker of the change base on this tree' "$work/census.out")" "0 1")"
git_tree checkout -q -- bazel/test-inventory.sh bazel/casecap/census/main.go

git_tree show "$base:bazel/test-inventory.sh" > "$tree/bazel/test-inventory.sh"
mkdir "$tree/bazel/casecap/graph"
echo 'CAP = 2' > "$tree/bazel/casecap/graph/__init__.py"
echo 2 > "$tree/bazel/casecap/cap.txt"
touch "$(case_dir nested_shadow)/check-cap"
run nested_shadow --execution "$work/execution.json"
check "a nested Python package that hides a raised cap from this tree's inventory does not hide it from the base's checker" \
  "$(is "$(cat "$work/nested_shadow.status") $(grep -c '^::error::the test inventory failed' "$work/nested_shadow.out") $(grep -c '^::error::the checker of the change base .*: test case ratchet: //p:t: raised cap$' "$work/nested_shadow.out")" "1 0 1")"
rm "$tree/bazel/casecap/graph/__init__.py"
rmdir "$tree/bazel/casecap/graph"
git_tree checkout -q -- bazel/test-inventory.sh bazel/casecap/cap.txt

cat > "$work/legacy-inventory.sh" <<'SH'
#!/usr/bin/env bash
cd "$(dirname "${BASH_SOURCE[0]}")/.." || exit 2
where=base-tree
[ ! -e head-input.txt ] || where=tree
cat "$CASE_DIR/legacy-$where-lines" 2> /dev/null
[ ! -e "$CASE_DIR/legacy-$where-crash" ] || exit 2
failed=0
exit "$failed"
SH
legacy_blob=$(git_tree hash-object -w "$work/legacy-inventory.sh")
GIT_INDEX_FILE=$work/legacy.index git -C "$tree" read-tree "$base"
GIT_INDEX_FILE=$work/legacy.index git -C "$tree" update-index --cacheinfo "100755,$legacy_blob,bazel/test-inventory.sh"
legacy_tree=$(GIT_INDEX_FILE=$work/legacy.index git -C "$tree" write-tree)
change_base=$(git_tree commit-tree "$legacy_tree" -p "$base" -m "a base whose inventory is the earlier one")
sed -i "s/^LEGACY_INVENTORY=.*/LEGACY_INVENTORY=$legacy_blob/" "$tree/.github/scripts/graph-checks.sh"
lines legacy legacy-tree "$summary_line"
lines legacy legacy-base-tree "$summary_line"
run legacy --execution "$work/execution.json"
check "the earlier inventory, pinned by its blob, runs with the completion line added to its copy" \
  "$(is "$(cat "$work/legacy.status") $(grep -c '^test inventory: complete$' "$work/legacy.out")" "0 3")"
touch "$(case_dir legacy_crash)/legacy-tree-crash"
run legacy_crash --execution "$work/execution.json"
check "and a run of it that stops early fails as UNKNOWN" \
  "$(is "$(cat "$work/legacy_crash.status") $(grep -c 'on this tree did not end with "test inventory: complete"' "$work/legacy_crash.out")" "1 1")"
cp "$script_dir/graph-checks.sh" "$tree/.github/scripts/"
run legacy_other --execution "$work/execution.json"
check "an inventory with no completion line that is not the pinned blob fails as UNKNOWN" \
  "$(is "$(cat "$work/legacy_other.status") $(grep -c "prints no \"test inventory: complete\" line and is not the earlier inventory" "$work/legacy_other.out")" "1 1")"
change_base=$base

summary "graph-checks.sh runs each check under its ceiling, fails when any fails or runs past its bound, and fails on a finding the change base's checker makes in a copy of this tree, not in the base's tree, that this tree's checker does not fail on"
