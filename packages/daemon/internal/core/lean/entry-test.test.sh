#!/usr/bin/env bash
# Exercise the entry runner with a Go binary stand-in: exploration always gets four workers,
# while CI only replays its corpus and fails if a corpus input does not pass.
set -euo pipefail

script=packages/daemon/internal/core/lean/entry-test.sh
want=4
work=${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}/entry-test-workers
rm -rf "$work"
src=$work/runfiles
mkdir -p "$src/_main/packages/daemon/internal/core/lean/entries" "$src/_main/fake/pkg/pkg_test_" \
  "$src/_main/fake/pkg/testdata/fuzz/FuzzStub" "$src/_main/stub" "$work/bin"
printf 'go test fuzz v1\nuint64(1)\n' > "$src/_main/fake/pkg/testdata/fuzz/FuzzStub/seed-1"
: > "$src/_main/packages/daemon/internal/core/lean/entries/step-stub.json"
cat > "$src/_main/fake/pkg/pkg_test_/pkg_test" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ ! ${LEANCOPY_SEED+x} && ! ${LEANCOPY_DURATION+x} && ! ${LEANCOPY_FAILURES+x} ]]
[ -f testdata/fuzz/FuzzStub/seed-1 ]
printf '{"Action":"%s","Package":"fake/pkg","Test":"FuzzStub/seed-1"}\n' "$REPLAY_RESULT"
EOF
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
EOF
chmod +x "$src/_main/stub/leancores" "$src/_main/stub/fuzz"
printf '#!/bin/sh\ncat\n' > "$work/bin/go"
chmod +x "$work/bin/go" "$src/_main/fake/pkg/pkg_test_/pkg_test"

failed=0
for cpus in 288 2; do
  printf '#!/bin/sh\necho %s\n' "$cpus" > "$work/bin/nproc"
  chmod +x "$work/bin/nproc"
  record=$work/record-$cpus
  run=$work/run-$cpus
  mkdir -p "$run/tmp" "$run/outputs"
  status=0
  env -i "PATH=$work/bin:$PATH" "TEST_SRCDIR=$src" "TEST_TMPDIR=$run/tmp" "TEST_TIMEOUT=60" \
    "TEST_UNDECLARED_OUTPUTS_DIR=$run/outputs" "LEANCORES=_main/stub/leancores" \
    "FUZZ_BINARY=_main/stub/fuzz" "FUZZ_RECORD=$record" \
    bash "$script" fuzz _main/packages/daemon/internal/core/lean/entries/step-stub.json \
    _main/fake/pkg/pkg_test_/pkg_test > "$run/out" 2>&1 || status=$?
  if ((status != 0)); then
    echo "FAIL: nproc $cpus: entry-test.sh fuzz exited $status:" >&2
    cat "$run/out" >&2
    failed=1
    continue
  fi
  if [ ! -s "$record" ]; then
    echo "UNKNOWN: nproc $cpus: the fuzz stand-in recorded nothing, so no worker count was read" >&2
    failed=1
    continue
  fi
  read -r given < "$record"
  case " $given " in
    " GOMAXPROCS=$want "*" -test.parallel $want "*) echo "PASS: nproc $cpus: the deep fuzz ran $want workers under GOMAXPROCS=$want" ;;
    *)
      echo "FAIL: nproc $cpus: the deep fuzz was given '$given', not $want workers under GOMAXPROCS=$want" >&2
      failed=1
      ;;
  esac
done

for failure in new none; do
  run=$work/fuzz-failure-$failure
  mkdir -p "$run/tmp" "$run/outputs"
  status=0
  env -i "PATH=$work/bin:$PATH" "TEST_SRCDIR=$src" "TEST_TMPDIR=$run/tmp" "TEST_TIMEOUT=60" \
    "TEST_UNDECLARED_OUTPUTS_DIR=$run/outputs" "LEANCORES=_main/stub/leancores" \
    "FUZZ_BINARY=_main/stub/fuzz" "FUZZ_FAILURE=$failure" \
    bash "$script" fuzz _main/packages/daemon/internal/core/lean/entries/step-stub.json \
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

# A skipped replay can return zero from the Go binary; only an explicit pass is enough.
for result in skip pass missing; do
  if [ "$result" = missing ]; then
    rm "$src/_main/fake/pkg/testdata/fuzz/FuzzStub/seed-1"
  fi
  run=$work/replay-$result
  mkdir -p "$run/tmp"
  status=0
  env -i "PATH=$work/bin:$PATH" "TEST_SRCDIR=$src" "TEST_TMPDIR=$run/tmp" \
    "LEANCORES=_main/stub/leancores" "REPLAY_RESULT=$result" \
    LEANCOPY_SEED=1 LEANCOPY_DURATION=1h LEANCOPY_FAILURES=ignore \
    bash "$script" entry 2100 _main/packages/daemon/internal/core/lean/entries/step-stub.json \
    _main/fake/pkg/pkg_test_/pkg_test > "$run/out" 2>&1 || status=$?
  case "$result:$status" in
    skip:1)
      grep -Fx 'FAIL: FuzzStub/seed-1 did not pass' "$run/out" || failed=1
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
done
exit "$failed"
