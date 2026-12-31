#!/usr/bin/env bash
set -euo pipefail
own_end=${LEGION_DEADLINE_END-} own_stamp=${LEGION_ACTION_DEADLINE_MS-}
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

ancestry() {
  local pid=$$ chain='' stat comm
  local -a fields
  while [ "$pid" -gt 0 ] && IFS= read -r stat 2>/dev/null <"/proc/$pid/stat"; do
    comm=${stat#*(}
    chain+="${chain:+ < }${comm%)*}"
    read -ra fields <<<"${stat##*) }"
    pid=${fields[1]}
  done
  echo "$chain"
}

if [ -z "$own_stamp" ]; then
  echo "deadline-end.test.sh: UNKNOWN, no LEGION_ACTION_DEADLINE_MS: this run is in no stamped Bazel action, so no end of its own is read against a stamp"
else
  [ -n "$own_end" ] ||
    fail "this test's own action has LEGION_ACTION_DEADLINE_MS $own_stamp but no LEGION_DEADLINE_END: the deadline.sh that runs this target exported no end"
  now=$(date +%s%3N)
  ((own_end <= own_stamp / 1000 - 4)) ||
    fail "this test's own deadline.sh exported LEGION_DEADLINE_END $own_end, later than 4 s before its LEGION_ACTION_DEADLINE_MS $own_stamp, which is 1 s before Bazel's TERM"
  echo "deadline-end.test.sh: ok, this test's own action ($(ancestry)) has LEGION_ACTION_DEADLINE_MS $own_stamp, $((own_stamp - now)) ms away, and LEGION_DEADLINE_END $own_end, $((own_end * 1000 - now)) ms away and $((own_stamp - own_end * 1000)) ms before that stamp"
fi

cat > "$scratch/date" <<'EOF'
#!/usr/bin/env bash
[[ $# = 1 && $1 = +%s ]] || exit 2
printf x >> "$0.reads"
echo $((DEADLINE_TEST_NOW + $(wc -c < "$0.reads") - 1))
EOF
chmod +x "$scratch/date"
start=$(date +%s)
start=$((start + 3600))
read -r end budget timeout <<<"$(env -u TEST_TIMEOUT PATH="$scratch:$PATH" DEADLINE_TEST_NOW="$start" \
  bash "$deadline" 1860 "$scratch/env-cmd")"
reads=0
if [ -f "$scratch/date.reads" ]; then
  reads=$(wc -c < "$scratch/date.reads")
fi
((reads == 1)) ||
  fail "deadline.sh 1860 with no stamp read date +%s $reads times, expected 1"
expected_end=$((start + 1855))
[ "$end $budget $timeout" = "$expected_end 1855 1855" ] ||
  fail "with no LEGION_ACTION_DEADLINE_MS and date +%s returning $start, deadline.sh 1860 exported end, budget and timeout '$end $budget $timeout', expected '$expected_end 1855 1855'"
echo "deadline-end.test.sh: ok, with no stamp TEST_TIMEOUT is the whole budget and the end counts from the clock reading"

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
if [ "$budget $timeout" != "1 1" ] || ((end < before + 1 || end > after + 1)); then
  fail "deadline.sh 5 exported LEGION_DEADLINE_END $end, LEGION_DEADLINE_BUDGET $budget and TEST_TIMEOUT $timeout, not 1 s after its start, 1 and 1"
fi
echo "deadline-end.test.sh: ok, a deadline of 5 s or less leaves 1 s"

if env LEGION_ACTION_DEADLINE_MS=0123 bash "$deadline" 60 "$scratch/env-cmd" 2>"$scratch/stamp.log"; then
  fail "deadline.sh ran with a LEGION_ACTION_DEADLINE_MS of 0123"
fi
grep -qF "LEGION_ACTION_DEADLINE_MS='0123' is not epoch milliseconds" "$scratch/stamp.log" ||
  fail "deadline.sh refused LEGION_ACTION_DEADLINE_MS 0123 without saying why: $(<"$scratch/stamp.log")"
echo "deadline-end.test.sh: ok"
