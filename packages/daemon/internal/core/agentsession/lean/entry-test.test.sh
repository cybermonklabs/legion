#!/usr/bin/env bash
set -euo pipefail

package=packages/daemon/internal/core/agentsession/lean
script=$package/entry-test.sh
want=4
work=${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}/entry-test-contract
rm -rf "$work"
src=$work/runfiles
mkdir -p "$src/_main/$package/entries" "$src/_main/fake/pkg/pkg_test_" "$src/_main/fake/more/more_test_" \
  "$src/_main/fake/pkg/testdata/fuzz/FuzzStub" "$src/_main/stub" "$work/bin"
printf 'go test fuzz v1\nuint64(1)\n' > "$src/_main/fake/pkg/testdata/fuzz/FuzzStub/seed-1"
: > "$src/_main/$package/entries/step-stub.json"
cat > "$src/_main/stub/leancores" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
case $1 in
  info) printf '2100\tfake/pkg\tFuzzStub\n' ;;
  output) cat "$2" ;;
  verdict)
    [ "$#" = 6 ] && [ "$5" = --replay ] && [ "$6" = seed-1 ] || exit 2
    if ! grep -Fxq '{"Action":"pass","Package":"fake/pkg","Test":"FuzzStub/seed-1"}' "$3"; then
      echo 'FAIL: FuzzStub/seed-1 did not pass'
      exit 1
    fi
    ;;
  *) exit 2 ;;
esac
EOF
cat > "$src/_main/stub/fuzz" <<'EOF'
#!/usr/bin/env bash
case ${FUZZ_FAILURE:-} in
  new) printf 'go test fuzz v1\nuint64(2)\n' > testdata/fuzz/FuzzStub/new-failure; exit 1 ;;
  none) exit 1 ;;
esac
echo "GOMAXPROCS=${GOMAXPROCS-unset} $*" > "$FUZZ_RECORD"
case ${FUZZ_STUB:-clean} in
  clean) echo "fuzz: elapsed: 3s, execs: 40 (13/sec), new interesting: 0 (total: 8)"
         echo "fuzz: elapsed: 6s, execs: 42 (7/sec), new interesting: 0 (total: 8)"; echo PASS ;;
  fail) echo "fuzz: elapsed: 1s, execs: 9 (9/sec), new interesting: 0 (total: 8)"
        echo "--- FAIL: FuzzStub (1.00s)"
        echo "    --- FAIL: FuzzStub (0.00s)"
        echo "        stub_test.go:9: seed 77 (steps): events[0]: Generation is 2 in Go and 1 in the copy"
        exit 1 ;;
  byte-fail) echo "--- FAIL: FuzzStub (0.00s)"
             echo "    failure while testing seed corpus entry: FuzzStub/seed#0"
             printf '%s\n' '        stub_test.go:9: leancopy fuzz input: []byte("\x00\n\"x")'
             exit 1 ;;
  kept) echo "fuzz: elapsed: 1s, execs: 9 (9/sec), new interesting: 0 (total: 8)"
        echo "--- FAIL: FuzzStub (1.00s)"
        echo "    fuzzing process hung or terminated unexpectedly: exit status 2"
        echo "    Failing input written to testdata/fuzz/FuzzStub/0123abcd"
        exit 1 ;;
  timeout) echo "fuzz: elapsed: 3s, execs: 40 (13/sec), new interesting: 0 (total: 8)"
           echo "panic: test timed out after 2s"
           exit 2 ;;
esac
EOF
cat > "$src/_main/fake/pkg/pkg_test_/pkg_test" <<'EOF'
#!/usr/bin/env bash
if [ "${GO_TEST_WRAP:-0}" = 1 ] && [ "${BINARY_STUB:-seeds}" != unreported ]; then
  [ "${BINARY_STUB:-seeds}" != case-fails ] || case_failure='<failure message="Failed"></failure>'
  printf '<testsuites>\n\t<testsuite name="fake/pkg.TestStub">\n\t\t<testcase name="TestStub">%s</testcase>\n\t</testsuite>\n</testsuites>' \
    "${case_failure:-}" > "$XML_OUTPUT_FILE"
  [ -z "${case_failure:-}" ] || exit 1
fi
case ${BINARY_STUB:-seeds} in
  replay)
    [[ ! ${LEANCOPY_SEED+x} && ! ${LEANCOPY_DURATION+x} && ! ${LEANCOPY_COUNT+x} &&
       ! ${LEANCOPY_FAILURES+x} && ! ${LEANCOMPARE_PLANT+x} ]] || exit 2
    [ -f testdata/fuzz/FuzzStub/seed-1 ] || exit 2
    printf '{"Action":"%s","Package":"fake/pkg","Test":"FuzzStub/seed-1"}\n' "$REPLAY_RESULT"
    ;;
  seeds | noplant | unreported)
    if [ -n "${LEANCOPY_COUNT:-}" ] && [ -n "${LEANCOPY_DURATION:-}" ]; then
      echo "    stub_test.go:2: LEANCOPY_COUNT and LEANCOPY_DURATION are both set"
      exit 1
    fi
    count=${LEANCOPY_COUNT:-5}
    if [ "${LEANCOMPARE_PLANT:-}" = 1 ] && [ "${BINARY_STUB:-seeds}" != noplant ]; then
      echo "$LEANCOPY_SEED" >> "$LEANCOPY_FAILURES"
      echo "    stub_test.go:3: seed $LEANCOPY_SEED: events[0]: Generation is 2 in Go and 1 in the copy"
      echo "    stub_test.go:4: leancopy seeds: first=$LEANCOPY_SEED count=$count"
      exit 1
    fi
    echo "    stub_test.go:4: leancopy seeds: first=$LEANCOPY_SEED count=$count"
    ;;
  silent) echo "PASS" ;;
  wrong-base)
    if [ "${LEANCOMPARE_PLANT:-}" = 1 ]; then
      echo "$LEANCOPY_SEED" >> "$LEANCOPY_FAILURES"
      exit 1
    fi
    echo "    stub_test.go:4: leancopy seeds: first=101 count=5"
    ;;
esac
EOF
cat > "$src/_main/fake/more/more_test_/more_test" <<'EOF'
#!/usr/bin/env bash
[ "${GO_TEST_WRAP:-0}" != 1 ] || printf '<testsuites><testsuite name="fake/more.TestMore"><testcase name="TestMore"></testcase></testsuite></testsuites>' > "$XML_OUTPUT_FILE"
EOF
cat > "$src/_main/stub/test2json" <<'EOF'
#!/usr/bin/env bash
cat
EOF
chmod +x "$src/_main/stub/leancores" "$src/_main/stub/fuzz" "$src/_main/fake/pkg/pkg_test_/pkg_test" \
  "$src/_main/fake/more/more_test_/more_test" "$src/_main/stub/test2json"

failed=0
pass() { echo "PASS: $*"; }
fail() { echo "FAIL: $*" >&2; failed=1; }

more=()
run() {
  local name=$1 mode_args
  read -r -a mode_args <<< "$2"
  shift 2
  local dir=$work/run-$name
  mkdir -p "$dir/tmp" "$dir/outputs"
  status=0
  env -i "PATH=$work/bin:$PATH" "TEST_SRCDIR=$src" "TEST_TMPDIR=$dir/tmp" "TEST_TIMEOUT=60" \
    "TEST_UNDECLARED_OUTPUTS_DIR=$dir/outputs" "LEANCORES=_main/stub/leancores" "TEST2JSON=_main/stub/test2json" \
    "FUZZ_BINARY=_main/stub/fuzz" "FUZZ_RECORD=$dir/record" "LEANCOMPARE_TARGET=step_stub_${mode_args[0]}_compare" "$@" \
    bash "$script" "${mode_args[@]}" "_main/$package/entries/step-stub.json" \
    _main/fake/pkg/pkg_test_/pkg_test ${more[@]+"${more[@]}"} > "$dir/out" 2> "$dir/err" || status=$?
  last=$(tail -n 1 "$dir/out")
  record=$dir/record
}
line_is() {
  local form='^leancompare: target=[a-z_]+ seeds=[0-9]+ differences=[0-9]+ first_seed=([0-9]+|none) last_seed=([0-9]+|none) seconds=[0-9]+$'
  if [[ $last =~ $form ]] && [[ $last =~ $2 ]]; then
    pass "$1: the last line is '$last'"
  else
    fail "$1: the last line is '$last', want the leancompare form and $2"
    cat "$work/run-$1/out" "$work/run-$1/err" >&2
  fi
}
exits() {
  if { [ "$2" = zero ] && ((status == 0)); } || { [ "$2" = nonzero ] && ((status != 0)); }; then
    pass "$1: exited $status"
  else
    fail "$1: exited $status, want $2"
    cat "$work/run-$1/out" "$work/run-$1/err" >&2
  fi
}

for cpus in 288 2; do
  printf '#!/bin/sh\necho %s\n' "$cpus" > "$work/bin/nproc"
  chmod +x "$work/bin/nproc"
  run "workers-$cpus" fuzz
  exits "workers-$cpus" zero
  if [ ! -s "$record" ]; then
    fail "nproc $cpus: the fuzz stand-in recorded nothing, so no worker count was read (UNKNOWN)"
    continue
  fi
  read -r given < "$record"
  case " $given " in
    " GOMAXPROCS=$want "*" -test.parallel $want "*) pass "nproc $cpus: the fuzz run ran $want workers under GOMAXPROCS=$want" ;;
    *) fail "nproc $cpus: the fuzz run was given '$given', not $want workers under GOMAXPROCS=$want" ;;
  esac
done

for failure in new none; do
  run=$work/fuzz-failure-$failure
  mkdir -p "$run/tmp" "$run/outputs"
  status=0
  env -i "PATH=$work/bin:$PATH" "TEST_SRCDIR=$src" "TEST_TMPDIR=$run/tmp" "TEST_TIMEOUT=60" \
    "TEST_UNDECLARED_OUTPUTS_DIR=$run/outputs" "LEANCORES=_main/stub/leancores" "TEST2JSON=_main/stub/test2json" \
    "FUZZ_BINARY=_main/stub/fuzz" "FUZZ_FAILURE=$failure" "FUZZ_RECORD=$run/record" \
    bash "$script" fuzz "_main/$package/entries/step-stub.json" \
    _main/fake/pkg/pkg_test_/pkg_test > "$run/out" 2>&1 || status=$?
  if [ "$status" != 1 ] || [ -e "$run/outputs/FuzzStub/seed-1" ]; then
    echo "FAIL: failed fuzz run $failure must not export a checked-in seed" >&2
    failed=1
  elif [ "$failure" = new ] && [ -s "$run/outputs/FuzzStub/new-failure" ]; then
    echo 'PASS: failed fuzz run saved the new reproducer'
  elif [ "$failure" = none ] && grep -Fq 'No new reproducer was written' "$run/out"; then
    echo 'PASS: failed fuzz run did not claim to save a reproducer'
  else
    cat "$run/out" >&2
    failed=1
  fi
done

run seeded-clean seeded LEANCOPY_SEED=100
exits seeded-clean zero
line_is seeded-clean ' target=step_stub_seeded_compare seeds=5 differences=0 first_seed=100 last_seed=104 '

run seeded-uint64 seeded LEANCOPY_SEED=18446744073709551614 LEANCOPY_COUNT=2
exits seeded-uint64 zero
line_is seeded-uint64 ' seeds=2 differences=0 first_seed=18446744073709551614 last_seed=18446744073709551615 '

run seeded-none seeded LEANCOPY_SEED=100 LEANCOPY_COUNT=0
exits seeded-none nonzero
line_is seeded-none ' seeds=0 differences=0 '

run seeded-silent seeded LEANCOPY_SEED=100 BINARY_STUB=silent
exits seeded-silent nonzero
line_is seeded-silent ' seeds=0 '

run seeded-plant seeded LEANCOPY_SEED=100 LEANCOMPARE_PLANT=1
exits seeded-plant nonzero
line_is seeded-plant ' seeds=5 differences=1 first_seed=100 last_seed=104 '
if grep -q 'difference at seed 100 ' "$work/run-seeded-plant/err"; then
  pass "seeded-plant: the failing seed is named"
else
  fail "seeded-plant: no 'difference at seed 100' line"
fi

run fuzz-none fuzz FUZZ_STUB=none
exits fuzz-none nonzero
line_is fuzz-none ' seeds=0 differences=0 first_seed=none last_seed=none '

run fuzz-clean fuzz FUZZ_STUB=clean
exits fuzz-clean zero
line_is fuzz-clean ' target=step_stub_fuzz_compare seeds=42 differences=0 first_seed=none last_seed=none '

run fuzz-fail fuzz FUZZ_STUB=fail
exits fuzz-fail nonzero
line_is fuzz-fail ' seeds=9 differences=1 first_seed=77 last_seed=77 '
if [ "$(cat "$work/run-fuzz-fail/outputs/FuzzStub/seed-77" 2> /dev/null)" = $'go test fuzz v1\nuint64(77)' ] &&
  grep -q "its input is kept in $work/run-fuzz-fail/outputs/FuzzStub" "$work/run-fuzz-fail/err"; then
  pass "fuzz-fail: the failing seed is kept as its corpus file, and the run says where"
else
  fail "fuzz-fail: no outputs/FuzzStub/seed-77 holding the corpus lines, or no line naming it"
  ls -R "$work/run-fuzz-fail/outputs" >&2 || true
fi

run fuzz-byte-fail fuzz FUZZ_STUB=byte-fail
exits fuzz-byte-fail nonzero
line_is fuzz-byte-fail ' seeds=0 differences=1 first_seed=none last_seed=none '
if [ "$(cat "$work/run-fuzz-byte-fail/outputs/FuzzStub/seed-bytes" 2> /dev/null)" = $'go test fuzz v1\n[]byte("\\x00\\n\\"x")' ]; then
  pass "a failing byte input added by the Go test is kept as a replayable corpus file"
else
  fail "the failing byte input was lost or changed"
fi

run fuzz-kept fuzz FUZZ_STUB=kept
exits fuzz-kept nonzero
line_is fuzz-kept ' seeds=9 differences=1 first_seed=none last_seed=none '

run fuzz-timeout fuzz FUZZ_STUB=timeout
exits fuzz-timeout nonzero
line_is fuzz-timeout ' seeds=40 differences=0 first_seed=none last_seed=none '

mkdir -p "$work/run-seeded-stale/outputs"
echo 99 > "$work/run-seeded-stale/outputs/failures.txt"
run seeded-stale seeded LEANCOPY_SEED=100
exits seeded-stale zero
line_is seeded-stale ' seeds=5 differences=0 first_seed=100 last_seed=104 '

run seeded-count-duration seeded LEANCOPY_SEED=100 LEANCOPY_COUNT=3 LEANCOPY_DURATION=5m
exits seeded-count-duration zero
line_is seeded-count-duration ' seeds=3 differences=0 first_seed=100 last_seed=102 '

fixed=(LEANCOMPARE_TARGET= "TEST_TARGET=//$package:step_stub_fixed_seed_test")
run fixed-clean 'fixed-seed 100 5 ^TestStub$' "${fixed[@]}"
exits fixed-clean zero
line_is fixed-clean ' target=step_stub_fixed_seed_test seeds=5 differences=0 first_seed=100 last_seed=104 '

run fixed-wrong-base 'fixed-seed 100 5 ^TestStub$' "${fixed[@]}" BINARY_STUB=wrong-base
exits fixed-wrong-base nonzero
line_is fixed-wrong-base ' seeds=5 differences=0 first_seed=101 last_seed=105 '

run fixed-blind 'fixed-seed 100 5 ^TestStub$' "${fixed[@]}" BINARY_STUB=noplant
exits fixed-blind nonzero
line_is fixed-blind ' target=step_stub_fixed_seed_test seeds=5 differences=0 '
if grep -q 'with one difference planted at seed 100' "$work/run-fixed-blind/err"; then
  pass "fixed-blind: the control's failure is named"
else
  fail "fixed-blind: no failure names the control"
fi

reported() {
  local dir=$work/run-$1 cases roots
  cases=$(grep -c '<testcase ' "$dir/test.xml" 2> /dev/null || true)
  roots=$(grep -o '</\?testsuites>' "$dir/test.xml" 2> /dev/null | tr -d '\n' || true)
  if [ "${cases:-0}" != "$2" ] || { [ "$2" = 0 ] && [ -e "$dir/test.xml" ]; } ||
    { [ "$2" != 0 ] && [ "$roots" != '<testsuites></testsuites>' ]; }; then
    fail "$1: the target's report holds '${cases:-no}' cases under '$roots', want $2 under one root (0 is no report)"
    cat "$dir/test.xml" "$dir/out" "$dir/err" >&2 || true
  else
    pass "$1: the target's report holds $2 cases"
  fi
}
for result in clean:zero:1 wrong-base:nonzero:0 case-fails:nonzero:1 unreported:zero:0 clean-more:zero:2 unreported-more:zero:0; do
  IFS=: read -r stub code cases <<< "$result"
  more=()
  [ "$stub" = "${stub%-more}" ] || more=(_main/fake/more/more_test_/more_test)
  run "report-$stub" 'fixed-seed 100 5 ^TestStub$' "${fixed[@]}" "XML_OUTPUT_FILE=$work/run-report-$stub/test.xml" "BINARY_STUB=$(sed -e 's/-more$//' -e 's/^clean$/seeds/' <<< "$stub")"
  exits "report-$stub" "$code"
  reported "report-$stub" "$cases"
done

for result in skip pass duplicate missing; do
  replay_result=$result
  case $result in
    duplicate)
      overlay=$src/_main/$package/replay/step-stub
      mkdir -p "$overlay"
      printf 'go test fuzz v1\nuint64(2)\n' > "$overlay/seed-1"
      replay_result=pass
      ;;
    missing)
      rm "$overlay/seed-1" "$src/_main/fake/pkg/testdata/fuzz/FuzzStub/seed-1"
      ;;
  esac
  run=$work/run-replay-$result
  mkdir -p "$run/tmp"
  status=0
  env -i "PATH=$work/bin:$PATH" "TEST_SRCDIR=$src" "TEST_TMPDIR=$run/tmp" "XML_OUTPUT_FILE=$run/test.xml" \
    "LEANCORES=_main/stub/leancores" "TEST2JSON=_main/stub/test2json" "REPLAY_RESULT=$replay_result" BINARY_STUB=replay \
    LEANCOPY_SEED=1 LEANCOPY_DURATION=1h LEANCOPY_COUNT=12 LEANCOPY_FAILURES=ignore LEANCOMPARE_PLANT=1 \
    bash "$script" entry 2100 "_main/$package/entries/step-stub.json" \
    _main/fake/pkg/pkg_test_/pkg_test > "$run/out" 2>&1 || status=$?
  case "$result:$status" in
    skip:1)
      grep -Fx 'FAIL: FuzzStub/seed-1 did not pass' "$run/out" || failed=1
      ;;
    duplicate:1)
      grep -Fq 'duplicate replay filename seed-1' "$run/out" || failed=1
      ;;
    missing:1)
      grep -Fx 'FAIL: no checked-in replay corpus for fake/pkg/FuzzStub' "$run/out" || failed=1
      ;;
    pass:0)
      echo 'PASS: the entry ran the corpus without host seed overrides or random fuzzing'
      ;;
    *)
      echo "FAIL: corpus replay returned $result, but the entry runner exited $status" >&2
      cat "$run/out" >&2
      failed=1
      ;;
  esac
  cases=0
  [ "$result" != pass ] || cases=1
  reported "replay-$result" "$cases"
done
exit "$failed"
