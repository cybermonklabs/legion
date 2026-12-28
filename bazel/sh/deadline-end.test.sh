#!/usr/bin/env bash
set -euo pipefail
unset LEGION_DEADLINE_END LEGION_DEADLINE_BUDGET LEGION_DEADLINE_FROM
deadline=${DEADLINE_SH:-$TEST_SRCDIR/_main/bazel/sh/deadline.sh}
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
cat > "$scratch/env-cmd" <<'EOF'
#!/usr/bin/env bash
echo "${LEGION_DEADLINE_END-unset} ${LEGION_DEADLINE_BUDGET-unset} ${TEST_TIMEOUT-unset} ${LEGION_DEADLINE_FROM-unset}"
EOF
chmod +x "$scratch/env-cmd"

fail() {
  echo "deadline-end.test.sh: $*" >&2
  exit 1
}

ln -s "$(command -v bash)" "$scratch/process-wrapper"

late() {
  mkdir "$scratch/$1"
  env TEST_TMPDIR="$scratch/$1" TEST_TIMEOUT="$2" "$scratch/process-wrapper" -c '
    printf "%s " "$(date +%s)"
    sleep "$1"
    if [ "$2" = exec ]; then exec bash "$3" "$4" "$5"; fi
    bash "$3" "$4" "$5"
    exit "$?"' - "$3" "$4" "$deadline" "$5" "$scratch/env-cmd"
}

t0=$(date +%s)
read -r root end budget timeout _ <<<"$(late exec 10 6 exec 10)"
[[ $end =~ ^[0-9]+$ ]] || fail "a test that spent 6 s before it ran deadline.sh got LEGION_DEADLINE_END $end"
((end < root + 10)) ||
  fail "a test that started by $root and spent 6 s before it ran deadline.sh 10 in its own process got LEGION_DEADLINE_END $end, at or after Bazel's TERM"
((t0 + 4 <= end && end <= root + 5)) ||
  fail "a test that started between $t0 and $root and spent 6 s before it ran deadline.sh 10 in its own process got LEGION_DEADLINE_END $end, not 5 s after its start"
[ "$budget $timeout" = "5 5" ] || fail "deadline.sh 10 exported LEGION_DEADLINE_BUDGET $budget and TEST_TIMEOUT $timeout, not 5 and 5"
echo "deadline-end.test.sh: ok, time spent before deadline.sh in its own process counts"

t0=$(date +%s)
read -r root end _ _ from <<<"$(env TEST_TMPDIR=rel/fork TEST_TIMEOUT=10 bash -c '
  sleep 3
  "$1" -c "printf \"%s \" \"\$(date +%s)\"; sleep 6; TEST_TMPDIR=\"\$PWD/rel/fork\" bash \"\$1\" 10 \"\$2\"; exit \"\$?\"" - "$2" "$3"
  exit "$?"' - "$scratch/process-wrapper" "$deadline" "$scratch/env-cmd")"
((end <= root + 5)) ||
  fail "a test whose process-wrapper started by $root and spent 6 s before it started deadline.sh 10 as a child got LEGION_DEADLINE_END $end, not 5 s after the process-wrapper's start"
((t0 + 3 + 5 - 1 <= end)) ||
  fail "deadline.sh counted from a process above Bazel's process-wrapper: LEGION_DEADLINE_END $end, before $((t0 + 7)), 5 s after the earliest start the process-wrapper could have"
[ "$from" = wrapper ] || fail "deadline.sh that counted from its process-wrapper exported LEGION_DEADLINE_FROM $from, not wrapper"
echo "deadline-end.test.sh: ok, the test's start is its process-wrapper's, whose TEST_TMPDIR test-setup.sh made absolute"

t0=$(date +%s)
read -r end _ _ from <<<"$(env TEST_TMPDIR="$scratch/fork" TEST_TIMEOUT=10 "$scratch/process-wrapper" -c '
  sleep 3
  out=$(TEST_TIMEOUT=7 bash "$1" 10 "$2")
  echo "$out"' - "$deadline" "$scratch/env-cmd")"
((t0 + 3 + 2 - 1 <= end && end <= $(date +%s) + 2)) ||
  fail "deadline.sh 10 started 3 s late by a process-wrapper that passed it its own TEST_TIMEOUT of 7 got LEGION_DEADLINE_END $end, not 2 s after its own start"
[ "$from" = parent ] || fail "deadline.sh given its own TEST_TIMEOUT by its process-wrapper exported LEGION_DEADLINE_FROM $from, not parent"
read -r end _ _ from <<<"$(env TEST_TMPDIR="$scratch/fork" TEST_TIMEOUT=10 "$scratch/process-wrapper" -c '
  bash -c "sleep 3; out=\$(TEST_TIMEOUT=7 bash \"\$1\" 10 \"\$2\"); echo \"\$out\"" - "$1" "$2"
  exit "$?"' - "$deadline" "$scratch/env-cmd")"
((t0 + 3 + 2 - 1 <= end && end <= $(date +%s) + 2)) ||
  fail "deadline.sh 10 started 3 s late by a parent that passed it its own TEST_TIMEOUT of 7 got LEGION_DEADLINE_END $end, not 2 s after its own start"
[ "$from" = parent ] || fail "deadline.sh given its own TEST_TIMEOUT by its parent exported LEGION_DEADLINE_FROM $from, not parent"
echo "deadline-end.test.sh: ok, a parent that sets its own TEST_TIMEOUT is not the test's start"

t0=$(date +%s)
read -r end _ _ from <<<"$(env TEST_TMPDIR="$scratch/other" TEST_TIMEOUT=10 bash -c '
  sleep 3
  TEST_TMPDIR="$1/fork" bash "$2" 10 "$3"
  exit "$?"' - "$scratch" "$deadline" "$scratch/env-cmd")"
((t0 + 3 + 5 - 1 <= end && end <= $(date +%s) + 5)) ||
  fail "deadline.sh under a parent of another test, with the same TEST_TIMEOUT and another TEST_TMPDIR, got LEGION_DEADLINE_END $end, not 5 s after its own start"
[ "$from" = oldest ] || fail "deadline.sh under a parent of another test exported LEGION_DEADLINE_FROM $from, not oldest"
echo "deadline-end.test.sh: ok, a parent of another test is not the test's start"

t0=$(date +%s)
mkdir "$scratch/budget"
read -r root end _ _ from <<<"$(env TEST_TMPDIR="$scratch/budget" TEST_TIMEOUT=60 "$scratch/process-wrapper" -c '
  printf "%s " "$(date +%s)"
  bash "$1" 5 "$2"
  exit "$?"' - "$deadline" "$scratch/env-cmd")"
((t0 <= end && end <= root + 1)) ||
  fail "deadline.sh 5 exported LEGION_DEADLINE_END $end, not 1 s after its process-wrapper's start between $t0 and $root"
[ "$from" = short ] || fail "deadline.sh 5 exported LEGION_DEADLINE_FROM $from, not short"
echo "deadline-end.test.sh: ok, a budget of 5 s or less is named"

t0=$(date +%s)
read -r root end _ <<<"$(late short 10 0 exec 60)"
((t0 + 4 <= end && end <= root + 5)) ||
  fail "under a Bazel TEST_TIMEOUT of 10 s, deadline.sh 60 got LEGION_DEADLINE_END $end, not 5 s after the start between $t0 and $root"
echo "deadline-end.test.sh: ok, a Bazel timeout shorter than the deadline bounds the end"

read -r root end _ <<<"$(late spent 59 3 exec 6)"
((end <= root + 1)) ||
  fail "a test that spent 3 s of deadline.sh 6's 1 s budget before it ran deadline.sh got LEGION_DEADLINE_END $end, after the spent end $((root + 1))"
echo "deadline-end.test.sh: ok, a spent budget stays spent"

got=$(late zero 0 0 exec 60) || fail "deadline.sh refused TEST_TIMEOUT 0"
read -r _ end _ <<<"$got"
((end <= $(date +%s) + 1)) || fail "with TEST_TIMEOUT 0 deadline.sh exported LEGION_DEADLINE_END $end, later than 1 s from now"
echo "deadline-end.test.sh: ok, TEST_TIMEOUT 0 runs the command"

before=$(date +%s)
read -r end budget timeout from <<<"$(env -u TEST_TIMEOUT -u TEST_TMPDIR bash "$deadline" 60 "$scratch/env-cmd")"
after=$(date +%s)
((before + 54 <= end && end <= after + 55)) ||
  fail "outside Bazel deadline.sh 60 exported LEGION_DEADLINE_END $end, not 55 s after its start (between $before and $after)"
[ "$budget $timeout" = "55 55" ] || fail "outside Bazel deadline.sh 60 exported LEGION_DEADLINE_BUDGET $budget and TEST_TIMEOUT $timeout"
[ "$from" = own ] || fail "outside Bazel deadline.sh 60 exported LEGION_DEADLINE_FROM $from, not own"
echo "deadline-end.test.sh: ok, outside Bazel the end is 55 s after the start"

if env TEST_TIMEOUT=6.5 TEST_TMPDIR="$scratch/zero" bash "$deadline" 60 "$scratch/env-cmd" 2>"$scratch/bad.log"; then
  fail "deadline.sh ran with a TEST_TIMEOUT of 6.5"
fi
grep -qF 'TEST_TIMEOUT is 6.5, not whole seconds' "$scratch/bad.log" ||
  fail "deadline.sh refused TEST_TIMEOUT 6.5 without saying why: $(<"$scratch/bad.log")"
echo "deadline-end.test.sh: ok"
