#!/usr/bin/env bash
set -euo pipefail

runner=${1:?control_run.sh path required}
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/control-run.XXXXXXXX")
trap 'rm -rf "$work"' EXIT

cat >"$work/fixture" <<'EOF'
#!/usr/bin/env bash
emit() {
  for line; do
    case $line in
      '=== '*|*'--- '*|PASS|FAIL) printf '\026%s\n' "$line" ;;
      *) printf '\017    witness_test.go:1: %s\016\n' "$line" ;;
    esac
  done
}
case "$1" in
  noop) emit '=== RUN   TestTarget' '--- PASS: TestTarget (0.00s)' PASS; exit 0 ;;
  unknown) emit '=== RUN   TestTargetOther' 'fixture fault' '--- FAIL: TestTargetOther (0.00s)' FAIL; exit 1 ;;
  other) emit '=== RUN   TestTarget' 'different failure' '--- FAIL: TestTarget (0.00s)' FAIL; exit 1 ;;
  hit) emit '=== RUN   TestTarget' 'fixture fault' '--- FAIL: TestTarget (0.00s)' FAIL; exit 1 ;;
  both) emit '=== RUN   TestTarget' 'fixture fault' 'second fault' '--- FAIL: TestTarget (0.00s)' FAIL; exit 1 ;;
  empty) exit 0 ;;
  timeout) emit '=== RUN   TestTarget' 'fixture fault' '--- FAIL: TestTarget (0.00s)' FAIL; exit 124 ;;
  name_only) emit '=== RUN   TestTarget' '    --- FAIL: TestTarget/fixture_fault (0.00s)' 'different failure' '--- FAIL: TestTarget (0.00s)' FAIL; exit 1 ;;
  sibling_only|sibling_assertion|interleaved|incomplete|skipped|both_cases)
    emit '=== RUN   TestTarget' '=== RUN   TestTarget/run' '=== PAUSE TestTarget/run' \
      '=== RUN   TestTarget/split' '=== PAUSE TestTarget/split' '=== CONT  TestTarget/run' '=== CONT  TestTarget/split'
    emit 'fixture fault'
    case "$1" in
      sibling_only) run=PASS ;;
      sibling_assertion) emit '=== NAME  TestTarget/run' 'different failure'; run=FAIL ;;
      interleaved|both_cases)
        emit '=== NAME  TestTarget/run' 'fixture fault'
        emit '=== NAME  TestTarget'
        printf '%s\n' 'rig evidence'
        run=FAIL ;;
      incomplete) emit '=== NAME  TestTarget/run' 'fixture fault'; exit 1 ;;
      skipped) emit '=== NAME  TestTarget/run' 'fixture fault'; run=SKIP ;;
    esac
    split=FAIL
    if [[ $1 == interleaved ]]; then split=PASS; fi
    emit '--- FAIL: TestTarget (0.00s)' "    --- $run: TestTarget/run (0.00s)" \
      "    --- $split: TestTarget/split (0.00s)" FAIL
    exit 1 ;;
  guest_*)
    parent=TestTarget outer=FAIL guest_status=1 run=FAIL split=FAIL
    invocation=${LEGION_GO_CONTROL_GUEST_LOG%/*}
    invocation=${invocation##*/}
    case $1 in
      guest_clean) outer=PASS; guest_status=0; run=PASS; split=PASS ;;
      guest_sibling) run=PASS ;;
      guest_skip) run=SKIP ;;
      guest_wrong_parent) parent=TestOther ;;
      guest_unfinished_outer) outer= ;;
      guest_bad_status) guest_status=125 ;;
      guest_stale) invocation=old-invocation ;;
    esac
    emit '=== RUN   TestTarget'
    if [[ $1 == guest_duplicate_parent ]]; then emit '=== RUN   TestTarget'; fi
    case $1 in
      guest_launch|guest_absent)
        if [[ $1 == guest_launch ]]; then : >"${LEGION_GO_CONTROL_GUEST_LOG:?}"; fi
        # Quoted guest output in the outer report is not evidence.
        printf '%s\n' '=== RUN   TestTarget/run' 'fixture fault' '--- FAIL: TestTarget/run (0.00s)'
        emit '--- FAIL: TestTarget (0.00s)' FAIL
        exit 1 ;;
    esac
    {
      printf 'legion-control-guest\t%s\t%s\t%s\n' "$invocation" "$parent" "$guest_status"
      if [[ $1 == guest_forged ]]; then
        printf '%s\n' '=== RUN   TestTarget/run' 'fixture fault' '--- FAIL: TestTarget/run (0.00s)' FAIL
      else
        emit "=== RUN   $parent" "=== RUN   $parent/run" "=== RUN   $parent/split"
        if [[ $split == FAIL ]]; then emit 'fixture fault'; fi
        emit "=== NAME  $parent/run"
        if [[ $run == FAIL ]]; then emit 'fixture fault'; fi
        emit "--- $run: $parent/run (0.00s)" "--- $split: $parent/split (0.00s)" \
          "--- ${outer:-FAIL}: $parent (0.00s)" "${outer:-FAIL}"
      fi
      if [[ $1 != guest_truncated ]]; then printf '%s\n' legion-control-guest-end; fi
      if [[ $1 == guest_trailing ]]; then printf '%s\n' 'unexpected report data'; fi
    } >"${LEGION_GO_CONTROL_GUEST_LOG:?}"
    if [[ -n $outer ]]; then emit "--- $outer: TestTarget (0.00s)" "$outer"; fi
    exit "$((guest_status != 0))" ;;
  crash_after_witness)
    emit '=== RUN   TestTarget' 'fixture fault' '--- FAIL: TestTarget (0.00s)'
    printf '%s\n' 'panic: test timed out after 1s'
    exit 1 ;;
  # -test.v=test2json uses ^V for framing and ^O/^N for assertions;
  # ^[ escapes a literal marker in test output.
  framed_split) printf '\026%s\n' '=== RUN   TestTarget'; printf '\017%s\n' '    x_test.go:1: fixture'; printf '%s\016\n' ' fault'; printf '\026%s\n' '--- FAIL: TestTarget (0.00s)' FAIL; exit 1 ;;
  framed_escaped) printf '\026%s\n' '=== RUN   TestTarget'; printf '\017%s\016\n' 'fixture fa'$'\033\026''ult'; printf '\026%s\n' '--- FAIL: TestTarget (0.00s)' FAIL; exit 1 ;;
  framed_run_text) printf '%s\n' $'\033\026''=== RUN   TestTarget' 'fixture fault'; exit 1 ;;
  framed_printed_fault) printf '\026%s\n' '=== RUN   TestTarget' 'fixture fault'; printf '\017%s\016\n' '    x_test.go:1: different failure'; printf '\026%s\n' '--- FAIL: TestTarget (0.00s)' FAIL; exit 1 ;;
  framed_printed_fail) printf '\026%s\n' '=== RUN   TestTarget'; printf '\017%s\016\n' '    x_test.go:1: fixture fault'; printf '%s\n' '--- FAIL: TestTarget (0.00s)'; printf '\026%s\n' '--- SKIP: TestTarget (0.00s)' FAIL; exit 1 ;;
esac
EOF
chmod +x "$work/fixture"

check() {
  local mode=$1 want_status=$2 want=$3 message=${4:-fixture fault} status=0 run_line=${5:-'=== RUN   TestTarget'}
  bash "$runner" fixture "$run_line" "$message" "$work/fixture" "$mode" >"$work/log" 2>&1 || status=$?
  if [[ $status != "$want_status" ]] || ! grep -Fxq "control fixture: $want" "$work/log"; then
    printf 'fixture %s: exit %s, want %s; want verdict %s\n' "$mode" "$status" "$want_status" "$want" >&2
    cat "$work/log" >&2
    exit 1
  fi
  printf 'fixture %s: %s\n' "$mode" "$want"
}

check guest_both 0 'caught the expected failure' 'fixture fault' $'=== RUN   TestTarget/run\n=== RUN   TestTarget/split'
check guest_clean 1 'the test passed against the mutant' 'fixture fault' $'=== RUN   TestTarget/run\n=== RUN   TestTarget/split'
check guest_sibling 1 'the test failed with another message' 'fixture fault' '=== RUN   TestTarget/run'
check guest_skip 1 'UNKNOWN: the mutant run did not complete every required test' 'fixture fault' '=== RUN   TestTarget/run'
check guest_launch 1 'UNKNOWN: invalid or incomplete guest test report' 'fixture fault' '=== RUN   TestTarget/run'
check guest_absent 1 'UNKNOWN: the run executed no test' 'fixture fault' '=== RUN   TestTarget/run'
check guest_forged 1 'UNKNOWN: invalid or incomplete guest test report' 'fixture fault' '=== RUN   TestTarget/run'
check guest_wrong_parent 1 'UNKNOWN: invalid or incomplete guest test report' 'fixture fault' '=== RUN   TestTarget/run'
check guest_truncated 1 'UNKNOWN: invalid or incomplete guest test report' 'fixture fault' '=== RUN   TestTarget/run'
check guest_unfinished_outer 1 'UNKNOWN: invalid or incomplete guest test report' 'fixture fault' '=== RUN   TestTarget/run'
check guest_bad_status 1 'UNKNOWN: invalid or incomplete guest test report' 'fixture fault' '=== RUN   TestTarget/run'
check guest_duplicate_parent 1 'UNKNOWN: invalid or incomplete guest test report' 'fixture fault' '=== RUN   TestTarget/run'
check guest_trailing 1 'UNKNOWN: invalid or incomplete guest test report' 'fixture fault' '=== RUN   TestTarget/run'
check guest_stale 1 'UNKNOWN: invalid or incomplete guest test report' 'fixture fault' '=== RUN   TestTarget/run'
check sibling_only 1 'the test failed with another message' 'fixture fault' '=== RUN   TestTarget/run'
check sibling_assertion 1 'the test failed with another message' 'fixture fault' '=== RUN   TestTarget/run'
check incomplete 1 'UNKNOWN: the mutant run did not complete every required test' 'fixture fault' '=== RUN   TestTarget/run'
check skipped 1 'UNKNOWN: the mutant run did not complete every required test' 'fixture fault' '=== RUN   TestTarget/run'
check crash_after_witness 1 'UNKNOWN: no completed mutant failure'
check interleaved 0 'caught the expected failure' 'fixture fault' '=== RUN   TestTarget/run'
check interleaved 1 'the test failed with another message' 'fixture fault' $'=== RUN   TestTarget/run\n=== RUN   TestTarget/split'
check both_cases 0 'caught the expected failure' 'fixture fault' $'=== RUN   TestTarget/run\n=== RUN   TestTarget/split'
check both_cases 0 'caught the expected failure' $'TestTarget/run\tfixture fault\nTestTarget/split\tfixture fault'
check sibling_assertion 1 'the test failed with another message' $'TestTarget/run\tfixture fault'
check both_cases 0 'caught the expected failure' $'TestTarget/run\tfixture fault\trig evidence\tTestTarget'
check both_cases 1 'the test failed with another message' $'TestTarget/run\tfixture fault\trig evidence'
check framed_printed_fault 1 'the test failed with another message'
check framed_printed_fail 1 'UNKNOWN: the mutant run did not complete every required test'
check noop 1 'the test passed against the mutant'
check unknown 1 'UNKNOWN: the run executed no test'
check other 1 'the test failed with another message'
check hit 0 'caught the expected failure'
check empty 1 'UNKNOWN: the run executed no test'
check timeout 1 'UNKNOWN: no completed mutant failure'
check name_only 1 'the test failed with another message' 'fixture_fault'
check framed_split 1 'the test failed with another message'
check framed_escaped 1 'the test failed with another message'
check framed_run_text 1 'UNKNOWN: the run executed no test'
check both 0 'caught the expected failure' $'fixture fault\nsecond fault'
check hit 1 'the test failed with another message' $'fixture fault\nsecond fault'
check both 1 'the test failed with another message' $'fixture fault\nthird fault'
