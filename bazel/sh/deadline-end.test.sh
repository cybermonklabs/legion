#!/usr/bin/env bash
set -euo pipefail
unset LEGION_DEADLINE_END LEGION_DEADLINE_BUDGET LEGION_ACTION_DEADLINE_MS
deadline=${DEADLINE_SH:-$TEST_SRCDIR/_main/bazel/sh/deadline.sh}
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
cat > "$scratch/env-cmd" <<'EOF'
#!/usr/bin/env bash
echo "${LEGION_DEADLINE_END-unset} ${LEGION_DEADLINE_BUDGET-unset} ${TEST_TIMEOUT-unset}"
EOF
chmod +x "$scratch/env-cmd"

fail() {
  echo "deadline-end.test.sh: $*" >&2
  exit 1
}

for start in $(seq 20); do
  before=$(date +%s)
  read -r end budget timeout <<<"$(env -u TEST_TIMEOUT bash "$deadline" 1860 "$scratch/env-cmd")"
  after=$(date +%s)
  [ "$budget $timeout" = "1855 1855" ] ||
    fail "start $start of 20: with no LEGION_ACTION_DEADLINE_MS, deadline.sh 1860 exported LEGION_DEADLINE_BUDGET $budget and TEST_TIMEOUT $timeout, not 1855 and 1855"
  ((before + 1855 <= end && end <= after + 1855)) ||
    fail "start $start of 20: with no LEGION_ACTION_DEADLINE_MS, deadline.sh 1860 exported LEGION_DEADLINE_END $end, not 1855 s after its start (between $before and $after)"
done
echo "deadline-end.test.sh: ok, with no stamp TEST_TIMEOUT is the whole budget, in 20 starts of 20"

before=$(date +%s)
started=$((before - 6))
stamp=$(((started + 59) * 1000 + 300))
read -r end budget timeout <<<"$(env LEGION_ACTION_DEADLINE_MS="$stamp" bash "$deadline" 60 "$scratch/env-cmd")"
after=$(date +%s)
[ "$end" = $((started + 55)) ] ||
  fail "a test that started at $started, 6 s before deadline.sh 60 ran, with LEGION_ACTION_DEADLINE_MS $stamp 1 s before Bazel's TERM at $((started + 60)), got LEGION_DEADLINE_END $end, not $((started + 55)), 5 s before that TERM"
[ "$budget" = 55 ] || fail "deadline.sh 60 exported LEGION_DEADLINE_BUDGET $budget, not 55"
((end - after <= timeout && timeout <= end - before)) ||
  fail "deadline.sh 60 exported TEST_TIMEOUT $timeout, not what was left until its end $end (it ran between $before and $after)"
echo "deadline-end.test.sh: ok, time the test spent before deadline.sh counts"

before=$(date +%s)
read -r end _ timeout <<<"$(env LEGION_ACTION_DEADLINE_MS=$(((before + 100) * 1000)) bash "$deadline" 60 "$scratch/env-cmd")"
after=$(date +%s)
((before + 55 <= end && end <= after + 55)) ||
  fail "under a LEGION_ACTION_DEADLINE_MS 100 s away deadline.sh 60 exported LEGION_DEADLINE_END $end, not 55 s after its start (between $before and $after)"
[ "$timeout" = 55 ] || fail "under a LEGION_ACTION_DEADLINE_MS 100 s away deadline.sh 60 exported TEST_TIMEOUT $timeout, not 55"
echo "deadline-end.test.sh: ok, a stamp after the budget's end leaves it"

before=$(date +%s)
read -r end _ timeout <<<"$(env LEGION_ACTION_DEADLINE_MS=$(((before - 10) * 1000)) bash "$deadline" 60 "$scratch/env-cmd")"
[ "$end $timeout" = "$((before - 14)) 1" ] ||
  fail "under a LEGION_ACTION_DEADLINE_MS 10 s past deadline.sh 60 exported LEGION_DEADLINE_END $end and TEST_TIMEOUT $timeout, not $((before - 14)) and 1"
echo "deadline-end.test.sh: ok, an end already past stays past"

before=$(date +%s)
read -r end budget timeout <<<"$(bash "$deadline" 5 "$scratch/env-cmd")"
after=$(date +%s)
[ "$budget $timeout" = "1 1" ] && ((before + 1 <= end && end <= after + 1)) ||
  fail "deadline.sh 5 exported LEGION_DEADLINE_END $end, LEGION_DEADLINE_BUDGET $budget and TEST_TIMEOUT $timeout, not 1 s after its start, 1 and 1"
echo "deadline-end.test.sh: ok, a deadline of 5 s or less leaves 1 s"

if env LEGION_ACTION_DEADLINE_MS=0123 bash "$deadline" 60 "$scratch/env-cmd" 2>"$scratch/stamp.log"; then
  fail "deadline.sh ran with a LEGION_ACTION_DEADLINE_MS of 0123"
fi
grep -qF "LEGION_ACTION_DEADLINE_MS='0123' is not epoch milliseconds" "$scratch/stamp.log" ||
  fail "deadline.sh refused LEGION_ACTION_DEADLINE_MS 0123 without saying why: $(<"$scratch/stamp.log")"
echo "deadline-end.test.sh: ok"
