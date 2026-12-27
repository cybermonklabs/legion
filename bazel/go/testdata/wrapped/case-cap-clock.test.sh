#!/bin/sh
set -eu

inner=$TEST_SRCDIR/$1
checker=$2
export LEGION_CASE_CAP_TARGET="${TEST_TARGET:?Bazel sets the public label}"
wrapper=$TEST_SRCDIR/_main/bazel/go/wrapper.sh
work=$(mktemp -d "${TEST_TMPDIR:?}/go-clock.XXXXXXXX")

run() {
  cap=$1
  out=$work/$cap
  # The checker resolves the fixture fragment under the action's private root.
  # A symlink to the declared checker keeps the fragment out of the CI exception list.
  mkdir -p "$out"
  for case in LiveClock SlotWait WorkAfterASlotWait WorkBesideASlotWait; do
    printf '["TestCaseCap%s"]\t%s\n' "$case" "$cap"
  done > "$work/cap-$cap.tsv"
  TEST_UNDECLARED_OUTPUTS_DIR="$out" XML_OUTPUT_FILE="$out/test.xml" \
    LEGION_GO_CASE_RUNFILES="$work" LEGION_CASE_CAP_CHECK=check LEGION_CASE_CAPS="cap-$cap.tsv" \
    "$wrapper" "$inner" -test.parallel 8 \
    -test.run '^TestCaseCap(LiveClock|SlotWait|WorkAfterASlotWait|WorkBesideASlotWait)$' > "$out/log" 2>&1
}

ln -s "$TEST_SRCDIR/$checker" "$work/check"
if [ "${3:-}" = --outside-live ]; then
  outside_probe() {
    mode=$1 expected=$2 actual=0
    out=$work/$mode
    mkdir "$out"
    LEGION_CASECAP_LIVE_TESTMAIN="$mode" TEST_UNDECLARED_OUTPUTS_DIR="$out" \
      XML_OUTPUT_FILE="$out/test.xml" LEGION_GO_CASE_RUNFILES="$work" \
      LEGION_CASE_CAP_CHECK=check LEGION_CASE_CAPS=default \
      "$wrapper" "$inner" -test.run '^TestCaseCapLiveClock$' > "$out/log" 2>&1 || actual=$?
    cat "$out/log"
    [ "$actual" = "$expected" ] || return 1
    if [ "$expected" = 1 ]; then grep -F '[""] took ' "$out/log"; fi
    cat "$out"/casecap/go-*.jsonl
  }
  outside_probe fast 0
  outside_probe slow 1
  exit 0
fi
# Run the two 1.2-second cases together to keep the action close to one case's time.
run 1 &
low=$!
run 2 &
high=$!
low_status=0 high_status=0
wait "$low" || low_status=$?
wait "$high" || high_status=$?
over() { grep -F "[\"TestCaseCap$1\"] took " "$work/1/log" | grep -F "$2; cap 1 s ("; }
if [ "$low_status" -ne 1 ] || [ "$high_status" -ne 0 ] ||
    ! over LiveClock ' s' || ! over WorkBesideASlotWait '' ||
    ! over WorkAfterASlotWait ' s of its own' || grep -F '["TestCaseCapSlotWait"]' "$work/1/log" ||
    ! grep -Eq '"case":"TestCaseCapSlotWait","status":"pass","seconds":1\.[0-9]+,"wait":1\.' "$work"/2/casecap/go-*.jsonl; then
  printf 'expected the cases with 1.2 s of their own to fail at 1 s and pass at 2 s, and the case that waited 1.2 s for a slot to pass at both; got statuses %s and %s\n' "$low_status" "$high_status" >&2
  cat "$work/1/log" "$work/2/log" "$work"/2/casecap/go-*.jsonl >&2
  exit 1
fi
printf 'the cases passed under the 2 s cap, and the slot wait under the 1 s cap\n'
