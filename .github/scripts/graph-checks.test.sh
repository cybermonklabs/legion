#!/usr/bin/env bash
# Harness for .github/scripts/graph-checks.sh over a scratch checkout whose six checked programs
# are stand-ins: each records that it ran and its arguments, and exits with the status its case
# gives it (a file named for it in the case's directory). A stand-in that exits 124 stands for a
# check that `timeout` stopped at its ceiling, since that is the status timeout gives. A stand-in
# Bazel answers `bazel run //tools/bazelci/cmd/ci-executed` with an ExecutedByCI JSON, and
# `bazel test --config=remote //bazel/remote:all_files` with 4, the status of a run that took every
# option and found no test, or the status its case gives (a file named bazel-test). Cases:
#   all pass          exits 0, runs the six checks in order with their ceilings, hands the
#                     graph-input checker the --execution file, and hands every check that reads
#                     the graph (the inventory, the audit's two programs and the stamped binaries)
#                     one rule-graph file in --rules, a new one for each run, and prints none of
#                     Bazel's output for the remote check;
#   one fails         a failed inventory fails the command, naming it, and the other checks run;
#   past a ceiling    an image check stopped at its ceiling fails as incomplete, naming the bound;
#   audit fails       a failed graph-input checker fails the audit, and the Go name lists do not run
#                     after it in the same ceiling;
#   stamped binaries fail  a failed stamped-binaries check fails the command, naming it, and the
#                     checks after it run;
#   planted modes fail  a failed planted-mode check fails the command, naming it;
#   remote refused    a remote option Bazel refuses (exit 2) fails the remote configuration check,
#                     the last, which prints Bazel's ERROR line and names the exit; so does a run
#                     that exits 0, which is not the no-test status;
#   no execution      with no --execution, the command asks Bazel for ExecutedByCI over the checkout
#                     and hands the checker what it printed;
#   usage             an unknown argument exits 2 and runs no check.
#
# Run from anywhere: bash .github/scripts/graph-checks.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

tree=$work/tree
mkdir -p "$tree/.github/scripts" "$tree/bazel"
cp "$script_dir/graph-checks.sh" "$tree/.github/scripts/"
# stand_in <path>: a program at <path> of the scratch checkout that records its run and arguments in
# $CASE_DIR/ran and the file its --rules names (else "none") in $CASE_DIR/rules, and exits with the
# status in $CASE_DIR/<its name>, else 0.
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
# The Python programs run as `python3 <path>`, so the stand-ins are Python that exec a stand-in shell.
for program in graph_inputs.py go_name_lists.py stamped_binaries.py; do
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

# run <name> [args...]: runs the command in the scratch checkout with the case's statuses.
run() {
  local name=$1 status=0
  shift
  mkdir -p "$work/$name"
  : > "$work/$name/ran"
  : > "$work/$name/rules"
  (cd "$work" && CASE_DIR=$work/$name BAZEL=$work/bazel "$tree/.github/scripts/graph-checks.sh" "$@") \
    > "$work/$name.out" 2>&1 || status=$?
  echo "$status" > "$work/$name.status"
}
case_dir() { mkdir -p "$work/$1"; printf '%s' "$work/$1"; }
echo '{}' > "$work/execution.json"

echo "all pass"
run pass --execution "$work/execution.json"
check "it exits 0" "$(is "$(cat "$work/pass.status")" 0)"
check "it runs the image check, the inventory, the audit's two programs, the stamped binaries, the planted modes, then the remote check" \
  "$(is "$(sed -E 's/ --(rules|execution) .*//; s/ +$//' "$work/pass/ran" | paste -sd ' ' -)" "check-image-trigger-paths.sh test-inventory.sh graph_inputs.py.sh go_name_lists.py.sh stamped_binaries.py.sh check-planted-modes.sh bazel test --config=remote //bazel/remote:all_files")"
check "it hands the checker the --execution file" \
  "$(contains "$(grep '^graph_inputs.py.sh' "$work/pass/ran")" "^graph_inputs.py.sh --execution $work/execution.json --rules ")"
check "it prints each check's ceiling" \
  "$(is "$(grep -o 'ceiling [0-9]* s' "$work/pass.out" | paste -sd ' ' -)" "ceiling 600 s ceiling 360 s ceiling 600 s ceiling 300 s ceiling 60 s ceiling 120 s")"
check "it prints none of a passing Bazel's output" "$(is "$(grep -c 'No test targets' "$work/pass.out" || true)" 0)"
check "neither the image check nor the planted modes gets a rule-graph file" \
  "$(is "$(grep -E '^check-(image|planted)' "$work/pass/rules" | cut -d' ' -f2 | paste -sd ' ' -)" "none none")"
rules_file=$(grep -Ev '^check-(image|planted)' "$work/pass/rules" | awk '{print $2}' | sort -u)
check "every other check gets the same one" \
  "$(is "$(grep -cEv '^check-(image|planted)' "$work/pass/rules") $(wc -l <<< "$rules_file") $(grep -c '^none$' <<< "$rules_file" || true)" "4 1 0")"
run pass_again --execution "$work/execution.json"
check "and the next run a new one" "$(is "$(grep -Ev '^check-(image|planted)' "$work/pass_again/rules" | awk '{print $2}' | sort -u | grep -cxF "$rules_file" || true)" 0)"

echo "one fails"
echo 1 > "$(case_dir inventory)/test-inventory.sh"
run inventory --execution "$work/execution.json"
check "it exits 1" "$(is "$(cat "$work/inventory.status")" 1)"
check "it names the failed check" "$(contains "$(cat "$work/inventory.out")" '^::error::the test inventory failed (exit 1)')"
check "the other checks still run" "$(is "$(wc -l < "$work/inventory/ran")" 7)"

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

echo "stamped binaries fail"
echo 1 > "$(case_dir stamped)/stamped_binaries.py.sh"
run stamped --execution "$work/execution.json"
check "it exits 1" "$(is "$(cat "$work/stamped.status")" 1)"
check "it names the stamped binaries" "$(contains "$(cat "$work/stamped.out")" '^::error::the stamped binaries failed (exit 1)')"
check "the checks after it run" "$(is "$(sed -n '6,7p' "$work/stamped/ran" | cut -d' ' -f1 | paste -sd ' ' -)" "check-planted-modes.sh bazel")"

echo "planted modes fail"
echo 1 > "$(case_dir modes)/check-planted-modes.sh"
run modes --execution "$work/execution.json"
check "it exits 1" "$(is "$(cat "$work/modes.status")" 1)"
check "it names the planted file modes" "$(contains "$(cat "$work/modes.out")" '^::error::the planted file modes failed (exit 1)')"

echo "remote refused"
echo 2 > "$(case_dir remote)/bazel-test"
run remote --execution "$work/execution.json"
check "it exits 1" "$(is "$(cat "$work/remote.status")" 1)"
check "it prints Bazel's ERROR line" "$(contains "$(cat "$work/remote.out")" '^ERROR: --remote_timeoutt=120s :: Unrecognized option')"
check "it names the exit" "$(contains "$(cat "$work/remote.out")" '^::error::bazel test --config=remote exited 2 where')"
check "it names the failed check" "$(contains "$(cat "$work/remote.out")" '^::error::the remote configuration failed (exit 1)')"
check "the other checks ran" "$(is "$(wc -l < "$work/remote/ran")" 7)"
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

summary "graph-checks.sh runs the image check, the inventory, the graph-input audit, the stamped binaries, the planted modes and the remote configuration check, each under its ceiling, and fails when any fails or runs past its bound"
