#!/usr/bin/env bash
set -euo pipefail
root=/work/.tmp/cap-stack.X6LKC1GY
final=$root/budget-safe
old=/work/.tmp/cap-dispatch.HLROZbl7/sources/generate
clock_old=$root/clock-old.cWoQTZ27
legion=/work/src/legion-wt/cap-stack-13379-sparse-X6LKC1GY
scratch=$(mktemp -d "$root/narrowed-plants.XXXXXXXX")
export GOTOOLCHAIN=local GOWORK=off GOTMPDIR=$root/gotmp
printf 'Evidence: %s\n' "$scratch"
[[ $(git -C "$legion" rev-parse HEAD) == 85be758d2e4e70a21959f679d960d6629a376a79 ]]
patch_tree=$root/regen-budget-safe.0HpT80xG/apply-check/go/tools/bzltestutil
for file in casecap.go casecap_test.go test2json.go; do
  cmp -- "$patch_tree/$file" "$final/go/tools/bzltestutil/$file"
done
plant() {
  local name=$1 before=$2 after=$3 file=$4 rc=0
  local rel=go/tools/bzltestutil/$file
  local copy=$scratch/$name.go
  diff -U1 --label "$rel" "$before/$rel" --label "$rel" "$after/$rel" > "$scratch/$name.diff" || rc=$?
  [[ $rc == 1 && -s $scratch/$name.diff ]]
  cp "$final/$rel" "$copy"
  patch --batch -F0 "$copy" "$scratch/$name.diff"
  jq -n --arg source "$final/$rel" --arg mutant "$copy" '{Replace: {($source): $mutant}}' > "$scratch/$name.json"
}
red() {
  local name=$1 overlay=$2 filter=$3 subtest=$4 symptom=$5 rc=0 output
  local log=$scratch/$name.log
  (cd "$final" && go test -count=1 -v -overlay "$overlay" ./go/tools/bzltestutil -run "$filter") > "$log" 2>&1 || rc=$?
  output=$(< "$log")
  if [[ $rc != 1 || $output != *"--- FAIL: $subtest "* || $output != *"$symptom"* ]]; then
    printf '%s: expected test failure with %s; got exit %s\n%s\n' "$name" "$symptom" "$rc" "$output" >&2
    exit 1
  fi
  printf '%s: refused (%s)\n' "$name" "$subtest"
}
plant no-wait "$old" "$root/dispatch-no-wait" casecap.go
plant no-sibling "$old" "$root/dispatch-no-sibling" casecap.go
plant prefix "$old" "$root/dispatch-old-prefix" casecap.go
plant no-parallel-union "$old" "$root/dispatch-no-union" casecap.go
plant no-descendants "$clock_old" "$root/clock-no-descendant" casecap.go
plant no-frame "$old" "$root/dispatch-framing-fault" test2json.go
plant frame-unset "$old" "$root/dispatch-frame-unset.0273lPrf" casecap.go
plant frame-end "$old" "$root/dispatch-frame-end.Y1CuXWKl" casecap.go
red no-wait "$scratch/no-wait.json" '^TestCaseClockLessSlotWaits$/^own_wait$' TestCaseClockLessSlotWaits/own_wait 'want "{\"case\":\"TestOne\",\"status\":\"pass\",\"seconds\":103,\"wait\":100}'
red no-sibling "$scratch/no-sibling.json" '^TestCaseClockLessSlotWaits$/^sibling_works$' TestCaseClockLessSlotWaits/sibling_works '\"wait\":1.5'
red prefix "$scratch/prefix.json" '^TestCaseClockLessSlotWaits$/(sequential_subtest|subtest_run_from_a_goroutine_beside_the_parent.s_work|sibling_named_a)' TestCaseClockLessSlotWaits/sequential_subtest '\"wait\":2'
for name in "subtest_run_from_a_goroutine_beside_the_parent's_work" sibling_named_a/b; do
  [[ $(< "$scratch/prefix.log") == *"--- FAIL: TestCaseClockLessSlotWaits/$name "* ]]
done
printf '%s\n' 'prefix: concurrent body and slash-sibling controls also failed'
red no-parallel-union "$scratch/no-parallel-union.json" '^TestCaseClockParallelSubtests$/^outside_slot_contention$' TestCaseClockParallelSubtests/outside_slot_contention 'took 72 s'
red no-descendants "$scratch/no-descendants.json" '^TestCaseClockParallelSubtests$/^own_work_overlaps$' TestCaseClockParallelSubtests/own_work_overlaps 'want 70 s'
red no-frame "$scratch/no-frame.json" '^TestCaseClockLessSlotWaits$' TestCaseClockLessSlotWaits/wait_of_an_ended_case 'unexpected framed === WAIT'
red no-wait-union "$root/budget-safe-no-union.json" '^TestCaseClockLessSlotWaits$/^parallel_subtest_waits,_then_runs_a_parallel_child$' TestCaseClockLessSlotWaits/parallel_subtest_waits,_then_runs_a_parallel_child '\"wait\":0.06'
red old-budget "$root/budget-safe-red.json" '^TestCaseClock(UnlocatedBudgetKeepsAmbiguousTime|SiblingNameDoesNotImplyParent)$' TestCaseClockUnlocatedBudgetKeepsAmbiguousTime/CONT_does_not_prove_the_timer_has_reset 'charged 31.12 s after 0 s wait'
for name in wait_on_parent_handle_while_child_runs wait_on_parent_handle_while_child_queues_and_runs; do
  [[ $(< "$scratch/old-budget.log") == *"--- FAIL: TestCaseClockUnlocatedBudgetKeepsAmbiguousTime/$name "* ]]
done
for order in false true; do
  [[ $(< "$scratch/old-budget.log") == *"--- FAIL: TestCaseClockSiblingNameDoesNotImplyParent/a/b/waiting_first=$order "* ]]
done
printf '%s\n' 'old-budget: both parent-handle and both slash-sibling controls also failed'
fixture() {
  local name=$1
  shift
  if bash "$root/native-controls.sh" "$legion" "$final" "$@" > "$scratch/$name.native.log" 2>&1; then
    printf '%s: expected wrapper result observed; log %s\n' "$name" "$scratch/$name.native.log"
  else
    local rc=$?
    printf >&2 '%s: native control did not give expected result (exit %s):\n%s\n' "$name" "$rc" "$(< "$scratch/$name.native.log")"
    exit "$rc"
  fi
}
GOFLAGS="-overlay=$scratch/frame-unset.json" fixture frame-unset reexec 2 'no framed package PASS'
GOFLAGS="-overlay=$scratch/frame-end.json" fixture frame-end reexec 2 'unfinished Go cases'
fixture intact-reexec reexec 0
GOFLAGS="-overlay=$scratch/no-wait.json" fixture native-no-wait clock 1
GOFLAGS="-overlay=$scratch/no-parallel-union.json" fixture native-no-parallel-union union 1 busy
fixture intact-parallel-union union 0 busy
printf 'All planted controls passed; raw evidence: %s\n' "$scratch"
