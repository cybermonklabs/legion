#!/usr/bin/env bash
set -euo pipefail
unset LEGION_DEADLINE_END LEGION_DEADLINE_BUDGET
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

late() {
  env TEST_TIMEOUT="$1" bash -c '
    printf "%s " "$(date +%s)"
    sleep "$1"
    exec bash "$2" "$3" "$4"' - "$2" "$deadline" "$3" "$scratch/env-cmd"
}

read -r start end budget timeout <<<"$(late 10 6 10)"
[[ $end =~ ^[0-9]+$ ]] || fail "a test that spent 6 s before deadline.sh got LEGION_DEADLINE_END $end"
((end < start + 10)) ||
  fail "a test that started at $start and spent 6 s before deadline.sh 10 got LEGION_DEADLINE_END $end, at or after Bazel's TERM at $((start + 10))"
((start + 4 <= end && end <= start + 5)) ||
  fail "a test that started at $start and spent 6 s before deadline.sh 10 got LEGION_DEADLINE_END $end, not 5 s after its start"
[ "$budget $timeout" = "5 5" ] || fail "deadline.sh 10 exported LEGION_DEADLINE_BUDGET $budget and TEST_TIMEOUT $timeout, not 5 and 5"
echo "deadline-end.test.sh: ok, time spent before deadline.sh counts"

read -r start end _ <<<"$(late 10 0 60)"
((start + 4 <= end && end <= start + 5)) ||
  fail "under a Bazel TEST_TIMEOUT of 10 s, deadline.sh 60 got LEGION_DEADLINE_END $end, not 5 s after the start at $start"
echo "deadline-end.test.sh: ok, a Bazel timeout shorter than the deadline bounds the end"

read -r start end _ <<<"$(late 60 3 6)"
((end <= start + 1)) ||
  fail "a test that spent 3 s of deadline.sh 6's 1 s budget before it started got LEGION_DEADLINE_END $end, after the spent end $((start + 1))"
echo "deadline-end.test.sh: ok, a spent budget stays spent"

got=$(env TEST_TIMEOUT=0 bash "$deadline" 60 "$scratch/env-cmd") ||
  fail "deadline.sh refused TEST_TIMEOUT 0"
read -r end _ <<<"$got"
((end <= $(date +%s) + 1)) || fail "with TEST_TIMEOUT 0 deadline.sh exported LEGION_DEADLINE_END $end, later than 1 s from now"
echo "deadline-end.test.sh: ok, TEST_TIMEOUT 0 runs the command"

before=$(date +%s)
read -r end budget timeout <<<"$(env -u TEST_TIMEOUT bash "$deadline" 60 "$scratch/env-cmd")"
after=$(date +%s)
((before + 54 <= end && end <= after + 55)) ||
  fail "outside Bazel deadline.sh 60 exported LEGION_DEADLINE_END $end, not 55 s after its start (between $before and $after)"
[ "$budget $timeout" = "55 55" ] || fail "outside Bazel deadline.sh 60 exported LEGION_DEADLINE_BUDGET $budget and TEST_TIMEOUT $timeout"
echo "deadline-end.test.sh: ok, outside Bazel the end is 55 s after the start"

if env TEST_TIMEOUT=6.5 bash "$deadline" 60 "$scratch/env-cmd" 2>"$scratch/bad.log"; then
  fail "deadline.sh ran with a TEST_TIMEOUT of 6.5"
fi
grep -qF 'TEST_TIMEOUT is 6.5, not whole seconds' "$scratch/bad.log" ||
  fail "deadline.sh refused TEST_TIMEOUT 6.5 without saying why: $(<"$scratch/bad.log")"
echo "deadline-end.test.sh: ok"
