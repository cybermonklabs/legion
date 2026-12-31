#!/usr/bin/env bash
set -euo pipefail
unset LEGION_DEADLINE_END LEGION_DEADLINE_BUDGET LEGION_ACTION_DEADLINE_MS
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
runner=$TEST_SRCDIR/_main/bazel/bun/runner.sh
export TEST_SRCDIR=$scratch/runfiles
mkdir -p "$TEST_SRCDIR/_main/pkg"
cat > "$TEST_SRCDIR/env-bun" <<'EOF'
#!/usr/bin/env bash
echo "${LEGION_DEADLINE_END-unset} ${LEGION_DEADLINE_BUDGET-unset}"
EOF
chmod +x "$TEST_SRCDIR/env-bun"

run() {
  local name=$1
  shift
  mkdir "$scratch/$name"
  TEST_TMPDIR=$scratch/$name "$@"
}

fail() {
  echo "runner-deadline.test.sh: $*" >&2
  exit 1
}

now=$(date +%s)
stamp=$(((now + 59) * 1000 + 700))
got=$(run whole env TEST_TIMEOUT=60 LEGION_ACTION_DEADLINE_MS="$stamp" bash "$runner" env-bun - pkg -- bun)
[ "$got" = "$((now + 55)) 60" ] ||
  fail "under a TEST_TIMEOUT of 60 and LEGION_ACTION_DEADLINE_MS $stamp, 1 s before Bazel's TERM at $((now + 60)), the runner exported '$got', not LEGION_DEADLINE_END $((now + 55)), 5 s before that TERM, and LEGION_DEADLINE_BUDGET 60"
echo "runner-deadline.test.sh: ok, the end is 5 s before Bazel's TERM"

started=$((now - 11))
stamp=$(((started + 59) * 1000 + 700))
got=$(run itest env TEST_TIMEOUT=52 LEGION_ACTION_DEADLINE_MS="$stamp" bash "$runner" env-bun - pkg -- bun)
[ "$got" = "$((started + 55)) 52" ] ||
  fail "a runner that rules_itest's svcinit started 11 s into a 60 s test (svcinit ran 3 s in, its services took 8 s), with a TEST_TIMEOUT of 52, exported '$got', not LEGION_DEADLINE_END $((started + 55)), 5 s before the test's TERM, and LEGION_DEADLINE_BUDGET 52"
echo "runner-deadline.test.sh: ok, under rules_itest the services' startup counts"

got=$(run zero env TEST_TIMEOUT=0 LEGION_ACTION_DEADLINE_MS="$stamp" bash "$runner" env-bun - pkg -- bun) ||
  fail "the runner refused TEST_TIMEOUT 0, which rules_itest passes once service startup took the whole budget"
read -r end budget <<<"$got"
[ "$end" = $((started + 55)) ] ||
  fail "with TEST_TIMEOUT 0 the runner exported LEGION_DEADLINE_END $end, not $((started + 55)), 5 s before the test's TERM"
[ "$budget" = 0 ] || fail "with TEST_TIMEOUT 0 the runner exported LEGION_DEADLINE_BUDGET $budget, not 0"
echo "runner-deadline.test.sh: ok, TEST_TIMEOUT 0 runs the command"

got=$(run negative env TEST_TIMEOUT=-3 LEGION_ACTION_DEADLINE_MS="$stamp" bash "$runner" env-bun - pkg -- bun) ||
  fail "the runner refused TEST_TIMEOUT -3, which rules_itest passes once service startup took more than the whole budget"
read -r end budget <<<"$got"
[ "$end" = $((started + 55)) ] ||
  fail "with TEST_TIMEOUT -3 the runner exported LEGION_DEADLINE_END $end, not $((started + 55)), 5 s before the test's TERM"
[ "$budget" = 0 ] || fail "with TEST_TIMEOUT -3 the runner exported LEGION_DEADLINE_BUDGET $budget, not 0"
echo "runner-deadline.test.sh: ok, a TEST_TIMEOUT below 0 runs the command with no time left"

[ "$(run preset env TEST_TIMEOUT=60 LEGION_DEADLINE_END=123 LEGION_ACTION_DEADLINE_MS="$stamp" bash "$runner" env-bun - pkg -- bun)" = "123 unset" ] ||
  fail "the runner replaced a LEGION_DEADLINE_END that deadline.sh had exported"
[ "$(run unstamped env TEST_TIMEOUT=60 bash "$runner" env-bun - pkg -- bun)" = "unset unset" ] ||
  fail "the runner exported a deadline with no LEGION_ACTION_DEADLINE_MS"
[ "$(run outside env -u TEST_TIMEOUT LEGION_ACTION_DEADLINE_MS="$stamp" bash "$runner" env-bun - pkg -- bun)" = "unset unset" ] ||
  fail "the runner exported a deadline with no TEST_TIMEOUT"
echo "runner-deadline.test.sh: ok, the runner keeps deadline.sh's end and sets none without a stamp"

if run bad env TEST_TIMEOUT=6.5 LEGION_ACTION_DEADLINE_MS="$stamp" bash "$runner" env-bun - pkg -- bun 2>"$scratch/bad.log"; then
  fail "the runner ran with a TEST_TIMEOUT of 6.5"
fi
grep -qF 'TEST_TIMEOUT is 6.5, not whole seconds' "$scratch/bad.log" ||
  fail "the runner refused TEST_TIMEOUT 6.5 without saying why: $(<"$scratch/bad.log")"
if run badstamp env TEST_TIMEOUT=60 LEGION_ACTION_DEADLINE_MS=0123 bash "$runner" env-bun - pkg -- bun 2>"$scratch/badstamp.log"; then
  fail "the runner ran with a LEGION_ACTION_DEADLINE_MS of 0123"
fi
grep -qF "LEGION_ACTION_DEADLINE_MS='0123' is not epoch milliseconds" "$scratch/badstamp.log" ||
  fail "the runner refused LEGION_ACTION_DEADLINE_MS 0123 without saying why: $(<"$scratch/badstamp.log")"
echo "runner-deadline.test.sh: ok"
