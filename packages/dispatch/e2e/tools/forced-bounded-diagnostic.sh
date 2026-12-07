#!/usr/bin/env bash
# Forces the two timeout diagnostics, at the head or in another checkout that BASE_DIR names.
# That checkout must hold packages/test-fixtures/src/bounded-run.test.ts and
# packages/dispatch/e2e/acceptance/outside-agent-public.test.ts: the runner copies the head's two
# tests into it. The generic child and the public T5 relay hold name their own forced timeout
# rather than relying on machine load.
set -u

if [ "$PWD" = "${BASE_DIR:-}" ]; then
  : "${FORCED_HEAD_DIR:?FORCED_HEAD_DIR is required while forcing the base}"
  cp "$FORCED_HEAD_DIR/packages/test-fixtures/src/bounded-run.test.ts" \
    packages/test-fixtures/src/bounded-run.test.ts
  cp "$FORCED_HEAD_DIR/packages/dispatch/e2e/acceptance/outside-agent-public.test.ts" \
    packages/dispatch/e2e/acceptance/outside-agent-public.test.ts
fi

run_forced() {
  local title=$1 log rc named pass fail bound
  shift
  log=$(mktemp) || return 2
  # Bun hides passing test names in agent mode; the check reads the name in the result.
  AGENT=0 "$@" -t "$title" >"$log" 2>&1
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
(
  cd packages/test-fixtures || exit 2
  run_forced 'a bounded child at its bound reports its last output and the processes it still runs' \
    bun run test src/bounded-run.test.ts
) || first=$?
second=0
run_forced 'a T5 relay hold that never closes leaves a named timeout diagnostic' \
  bun test --randomize --timeout 60000 packages/dispatch/e2e/acceptance/outside-agent-public.test.ts || second=$?
case "$first:$second" in
  0:0) exit 0 ;;
  1:1) exit 1 ;;
  *)
    printf 'forced bounded diagnostic: expected both rows to agree, got generic=%s public=%s\n' "$first" "$second" >&2
    exit 2
    ;;
esac
