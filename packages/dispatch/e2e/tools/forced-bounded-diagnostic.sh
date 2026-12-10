#!/usr/bin/env bash
# Forces the timeout diagnostics of two bounded rows. One is the generic bounded child in
# bounded-subprocess.test.ts. The other is the public leg's T5 relay hold in
# outside-agent-public.test.ts. Each row names its own forced timeout, so machine load does not
# decide its result. At the head, the script runs the checked-in tests. At the merge base
# (BASE_DIR), it first copies three files from the head (FORCED_HEAD_DIR): the two test files and
# outside-agent-fixture.ts, which the public test imports. The script copies no
# bounded-subprocess.ts. The fixture runs no leg and imports no bounded-subprocess.ts. So both
# tests run their children through the base's own bounded-subprocess.ts, unchanged.
set -u

if [ "$PWD" = "${BASE_DIR:-}" ]; then
  : "${FORCED_HEAD_DIR:?FORCED_HEAD_DIR is required while forcing the base}"
  cp "$FORCED_HEAD_DIR/packages/dispatch/e2e/__tests__/bounded-subprocess.test.ts" \
    packages/dispatch/e2e/__tests__/bounded-subprocess.test.ts
  cp "$FORCED_HEAD_DIR/packages/dispatch/e2e/__tests__/outside-agent-public.test.ts" \
    packages/dispatch/e2e/__tests__/outside-agent-public.test.ts
  cp "$FORCED_HEAD_DIR/packages/dispatch/e2e/__tests__/outside-agent-fixture.ts" \
    packages/dispatch/e2e/__tests__/outside-agent-fixture.ts
fi

cd packages/dispatch || exit 2

run_forced() {
  local file=$1 title=$2 log rc named pass fail bound
  log=$(mktemp) || return 2
  bun run test:harness "$file" -t "$title" >"$log" 2>&1
  rc=$?
  cat "$log"
  named=$(grep -F -c "$title" "$log" || true)
  pass=$(grep -cE '^ *1 pass$' "$log" || true)
  fail=$(grep -cE '^ *[1-9][0-9]* fail$' "$log" || true)
  bound=$(grep -c '^bounded child:.*bound passed' "$log" || true)
  rm -f "$log"
  case "$rc:$named:$pass:$fail:$bound" in
    0:[1-9]*:1:0:[1-9]*)
      printf 'forced bounded diagnostic: %s passed with its timeout plant fired\n' "$title"
      return 0
      ;;
    1:[1-9]*:0:[1-9]*:[1-9]*)
      printf 'forced bounded diagnostic: %s failed with its timeout plant fired\n' "$title"
      return 1
      ;;
    *)
      printf 'forced bounded diagnostic: %s did not run as one named result with its plant fired (exit=%s named=%s pass=%s fail=%s bound=%s)\n' "$title" "$rc" "$named" "$pass" "$fail" "$bound" >&2
      return 2
      ;;
  esac
}

first=0
run_forced e2e/__tests__/bounded-subprocess.test.ts \
  'a bounded child at its bound reports its last output and the processes it still runs' || first=$?
second=0
run_forced e2e/__tests__/outside-agent-public.test.ts \
  'a T5 relay hold that never closes leaves a named timeout diagnostic' || second=$?
case "$first:$second" in
  0:0) exit 0 ;;
  1:1) exit 1 ;;
  *)
    printf 'forced bounded diagnostic: expected both rows to agree, got generic=%s public=%s\n' "$first" "$second" >&2
    exit 2
    ;;
esac
