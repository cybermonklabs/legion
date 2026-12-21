#!/usr/bin/env bash
# entry-test.sh's deep fuzz gives the engine the same number of workers, and GOMAXPROCS with them,
# whatever CPU count the box reports: the run here reports 288, as a dev box with no cgroup limit
# of the test's own does, and 2. The fuzz binary and leancores are stand-ins that record what they
# were given, so no Lean or Go builds.
set -euo pipefail

script=packages/daemon/internal/core/lean/entry-test.sh
want=4
work=${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}/entry-test-workers
rm -rf "$work"
src=$work/runfiles
mkdir -p "$src/_main/packages/daemon/internal/core/lean/entries" "$src/_main/fake/pkg/pkg_test_" \
  "$src/_main/stub" "$work/bin"
mkdir -p "$src/_main/shared/fixtures"
printf '%s\n' 'declared fixture' > "$src/_main/shared/fixtures/plan.txt"
: > "$src/_main/packages/daemon/internal/core/lean/entries/step-stub.json"
: > "$src/_main/fake/pkg/pkg_test_/pkg_test"
cat > "$src/_main/stub/leancores" <<'EOF'
#!/usr/bin/env bash
case $1 in
  info) printf '2100\tfake/pkg\tFuzzStub\n' ;;
esac
EOF
cat > "$src/_main/stub/fuzz" <<'EOF'
#!/usr/bin/env bash
[ "$(cat ../../shared/fixtures/plan.txt)" = 'declared fixture' ] || exit 1
echo "GOMAXPROCS=${GOMAXPROCS-unset} $*" > "$FUZZ_RECORD"
EOF
chmod +x "$src/_main/stub/leancores" "$src/_main/stub/fuzz"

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
exit "$failed"
