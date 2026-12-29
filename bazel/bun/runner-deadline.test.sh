#!/usr/bin/env bash
set -euo pipefail
unset LEGION_DEADLINE_END LEGION_DEADLINE_BUDGET LEGION_DEADLINE_FROM
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
runner=$TEST_SRCDIR/_main/bazel/bun/runner.sh
export TEST_SRCDIR=$scratch/runfiles
mkdir -p "$TEST_SRCDIR/_main/pkg"
cat > "$TEST_SRCDIR/env-bun" <<'EOF'
#!/usr/bin/env bash
echo "${LEGION_DEADLINE_END-unset} ${LEGION_DEADLINE_BUDGET-unset} ${LEGION_DEADLINE_FROM-unset}"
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

got=$(run zero env TEST_TIMEOUT=0 bash "$runner" env-bun - pkg -- bun) ||
  fail "the runner refused TEST_TIMEOUT 0, which rules_itest passes once service startup took the whole budget"
read -r end budget from <<<"$got"
[[ $end =~ ^[0-9]+$ ]] ||
  fail "with TEST_TIMEOUT 0 the runner exported LEGION_DEADLINE_END $end, not whole epoch seconds"
((end <= $(date +%s) + 1)) ||
  fail "with TEST_TIMEOUT 0 the runner exported LEGION_DEADLINE_END $end, later than 1 s from now"
[ "$budget" = 0 ] || fail "with TEST_TIMEOUT 0 the runner exported LEGION_DEADLINE_BUDGET $budget, not 0"
case $from in
  wrapper | short | parent | oldest | now | own) ;;
  *) fail "with TEST_TIMEOUT 0 the runner exported LEGION_DEADLINE_FROM $from, not a start it names" ;;
esac
echo "runner-deadline.test.sh: ok, TEST_TIMEOUT 0 runs the command"

got=$(run negative env TEST_TIMEOUT=-3 bash "$runner" env-bun - pkg -- bun) ||
  fail "the runner refused TEST_TIMEOUT -3, which rules_itest passes once service startup took more than the whole budget"
read -r end budget from <<<"$got"
[[ $end =~ ^[0-9]+$ ]] ||
  fail "with TEST_TIMEOUT -3 the runner exported LEGION_DEADLINE_END $end, not whole epoch seconds"
((end <= $(date +%s) + 1)) || fail "with TEST_TIMEOUT -3 the runner exported LEGION_DEADLINE_END $end, later than 1 s from now"
[ "$budget" = 0 ] || fail "with TEST_TIMEOUT -3 the runner exported LEGION_DEADLINE_BUDGET $budget, not 0"
case $from in
  wrapper | short | parent | oldest | now | own) ;;
  *) fail "with TEST_TIMEOUT -3 the runner exported LEGION_DEADLINE_FROM $from, not a start it names" ;;
esac
echo "runner-deadline.test.sh: ok, a TEST_TIMEOUT below 0 runs the command with no time left"

ln -s "$(command -v bash)" "$scratch/process-wrapper"

t0=$(date +%s)
read -r root end budget _ <<<"$(run setup env TEST_TIMEOUT=50 bash -c '
  printf "%s " "$(date +%s)"
  sleep 2
  exec bash "$1" env-bun - pkg -- bun' - "$runner")"
[[ $end =~ ^[0-9]+$ ]] || fail "a wrapper that ran the runner in its own process got LEGION_DEADLINE_END $end"
((t0 + 44 <= end && end <= root + 45)) ||
  fail "a wrapper that started between $t0 and $root, spent 2 s and then ran the runner in its own process got LEGION_DEADLINE_END $end, not 45 s after its start"
[ "$budget" = 50 ] || fail "LEGION_DEADLINE_BUDGET is $budget, not TEST_TIMEOUT's 50"
echo "runner-deadline.test.sh: ok, a wrapper's setup before exec counts"

t0=$(date +%s)
read -r root end _ from <<<"$(run prefork env TEST_TIMEOUT=50 bash -c '
  sleep 3
  "$1" -c "printf \"%s \" \"\$(date +%s)\"; sleep 2; bash \"\$1\" env-bun - pkg -- bun; exit \"\$?\"" - "$2"
  exit "$?"' - "$scratch/process-wrapper" "$runner")"
((end <= root + 45)) ||
  fail "a test whose process-wrapper started by $root and spent 2 s before it started the runner as a child got LEGION_DEADLINE_END $end, not 45 s after the process-wrapper's start"
((t0 + 3 + 45 - 1 <= end)) ||
  fail "the runner counted from a process above Bazel's process-wrapper: LEGION_DEADLINE_END $end, before $((t0 + 47)), 45 s after the earliest start the process-wrapper could have"
[ "$from" = wrapper ] || fail "a runner that counted from its process-wrapper exported LEGION_DEADLINE_FROM $from, not wrapper"
echo "runner-deadline.test.sh: ok, time the test spent before it started the runner counts"

t0=$(date +%s)
read -r end _ from <<<"$(run child env TEST_TIMEOUT=50 "$scratch/process-wrapper" -c '
  bash -c "sleep 2; out=\$(TEST_TIMEOUT=48 bash \"\$1\" env-bun - pkg -- bun); echo \"\$out\"" - "$1"
  exit "$?"' - "$runner")"
done=$(date +%s)
((t0 + 2 + 43 - 1 <= end && end <= done + 43)) ||
  fail "a runner that a parent started 2 s late with a TEST_TIMEOUT of 48, as rules_itest does, got LEGION_DEADLINE_END $end, not 43 s after the runner's own start"
[ "$from" = parent ] || fail "a runner whose parent gave it its own TEST_TIMEOUT exported LEGION_DEADLINE_FROM $from, not parent"
echo "runner-deadline.test.sh: ok, a child given its own TEST_TIMEOUT counts from its own start"

t0=$(date +%s)
read -r end _ from <<<"$(run direct env TEST_TIMEOUT=50 "$scratch/process-wrapper" -c '
  sleep 2
  out=$(TEST_TIMEOUT=48 bash "$1" env-bun - pkg -- bun)
  echo "$out"' - "$runner")"
done=$(date +%s)
((t0 + 2 + 43 - 1 <= end && end <= done + 43)) ||
  fail "a runner that its process-wrapper started 2 s late with a TEST_TIMEOUT of 48 got LEGION_DEADLINE_END $end, not 43 s after the runner's own start"
[ "$from" = parent ] || fail "a runner whose process-wrapper gave it its own TEST_TIMEOUT exported LEGION_DEADLINE_FROM $from, not parent"
echo "runner-deadline.test.sh: ok, a process-wrapper that gives the runner its own TEST_TIMEOUT is not the test's start"

t0=$(date +%s)
read -r root end _ from <<<"$(run short env TEST_TIMEOUT=5 "$scratch/process-wrapper" -c '
  printf "%s " "$(date +%s)"
  bash "$1" env-bun - pkg -- bun
  exit "$?"' - "$runner")"
((t0 <= end && end <= root + 1)) ||
  fail "under a TEST_TIMEOUT of 5 s the runner exported LEGION_DEADLINE_END $end, not 1 s after its process-wrapper's start between $t0 and $root"
[ "$from" = short ] || fail "under a TEST_TIMEOUT of 5 s the runner exported LEGION_DEADLINE_FROM $from, not short"
echo "runner-deadline.test.sh: ok, a TEST_TIMEOUT of 5 s or less is named"

[ "$(run preset env TEST_TIMEOUT=60 LEGION_DEADLINE_END=123 bash "$runner" env-bun - pkg -- bun)" = "123 unset unset" ] ||
  fail "the runner replaced a LEGION_DEADLINE_END that deadline.sh had exported"
[ "$(run outside env -u TEST_TIMEOUT bash "$runner" env-bun - pkg -- bun)" = "unset unset unset" ] ||
  fail "the runner exported a deadline with no TEST_TIMEOUT"
if run bad env TEST_TIMEOUT=6.5 bash "$runner" env-bun - pkg -- bun 2>"$scratch/bad.log"; then
  fail "the runner ran with a TEST_TIMEOUT of 6.5"
fi
grep -qF 'TEST_TIMEOUT is 6.5, not whole seconds' "$scratch/bad.log" ||
  fail "the runner refused TEST_TIMEOUT 6.5 without saying why: $(<"$scratch/bad.log")"
