#!/usr/bin/env bash
# Harness for bazel/bun/runner.sh's stop signals. Bazel stops a test by signalling its main process,
# the runner, and the runner must pass the signal on to its command and wait for it. Each case runs
# the runner over a small bash command that traps TERM, INT and HUP, takes a second to clean up,
# and marks that it did, then signals the runner alone, as Bazel does:
#   TERM, INT, HUP  the command gets the signal, finishes its cleanup before the runner returns,
#                   and the runner keeps its status (143, 130, 129). INT reaches a bash command
#                   only when it starts with INT not ignored: bash ignores it in a job run in the
#                   background, and a shell cannot trap what it was started ignoring;
#   clean pass      a command that is not signalled keeps its own status.
# Every case runs with a macOS-style env first on PATH, which refuses any GNU long option, so a
# runner that depends on GNU env (`env --default-signal`) fails every case.
#
# Run from anywhere: bash bazel/bun/runner-signals.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
runner=$script_dir/runner.sh

# The reporter of .github/scripts/test-lib.sh, which only the harnesses of //bazel may hold.
PASS=0
FAIL=0
check() {
  if [ "$2" = true ]; then
    echo "  PASS: $1"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $1"
    FAIL=$((FAIL + 1))
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The runner's runfiles: a main tree the command runs in, and a Bun it never runs.
mkdir -p "$work/runfiles/_main/pkg" "$work/bin"
: > "$work/runfiles/bun"
cat > "$work/runfiles/_main/pkg/command.sh" <<'COMMAND'
#!/usr/bin/env bash
# Traps the three stop signals, cleans up for a second, marks it, and exits as the shell would.
cleanup() {
  sleep 1
  echo "$1" > "$MARK"
  exit "$2"
}
trap 'cleanup TERM 143' TERM
trap 'cleanup INT 130' INT
trap 'cleanup HUP 129' HUP
echo "$$" > "$MARK.started"
if [ "${STAY:-}" = true ]; then
  sleep 60 &
  wait "$!"
fi
exit 7
COMMAND
chmod +x "$work/runfiles/_main/pkg/command.sh"

# macOS's env: no GNU long option.
cat > "$work/bin/env" <<'STANDIN'
#!/bin/sh
case "${1:-}" in
  --*) echo "env: illegal option -- ${1#--}" >&2; exit 125 ;;
esac
exec /usr/bin/env "$@"
STANDIN
chmod +x "$work/bin/env"

# start <name> [STAY]: the runner over the command, in the background, as Bazel starts a test:
# with INT and QUIT at their defaults, which a background job of this shell would have ignored.
start() {
  local name=$1
  mkdir -p "$work/$name.tmp"
  rm -f "$work/$name.mark" "$work/$name.mark.started"
  PATH="$work/bin:$PATH" MARK="$work/$name.mark" STAY="${2:-}" TEST_SRCDIR="$work/runfiles" \
    TEST_TMPDIR="$work/$name.tmp" \
    perl -e '$SIG{INT} = $SIG{QUIT} = "DEFAULT"; exec { $ARGV[0] } @ARGV' -- \
    bash "$runner" bun - pkg -- ./command.sh > "$work/$name.out" 2>&1 &
  started=$!
}

for signal in TERM INT HUP; do
  echo "case: $signal to the runner alone"
  start "$signal" true
  for _ in $(seq 1 100); do
    [ -s "$work/$signal.mark.started" ] && break
    sleep 0.1
  done
  check "the command started" "$([ -s "$work/$signal.mark.started" ] && echo true || echo false)"
  kill -"$signal" "$started" 2>/dev/null || true
  status=0
  wait "$started" || status=$?
  case "$signal" in TERM) expected=143 ;; INT) expected=130 ;; HUP) expected=129 ;; esac
  check "the runner keeps the command's status, $expected" "$(is "$status" "$expected")"
  check "the command got $signal and finished its cleanup before the runner returned" \
    "$(is "$(cat "$work/$signal.mark" 2>/dev/null || echo none)" "$signal")"
  command=$(cat "$work/$signal.mark.started" 2>/dev/null || echo 0)
  check "no command outlives the runner" "$([ "$command" != 0 ] && ! kill -0 "$command" 2>/dev/null && echo true || echo false)"
done

echo "case: clean pass"
start pass
status=0
wait "$started" || status=$?
check "the runner keeps the command's own status, 7" "$(is "$status" 7)"
check "the command cleaned up nothing" "$([ ! -e "$work/pass.mark" ] && echo true || echo false)"

echo
echo "Results: $PASS passed, $FAIL failed"
# Every check ran: a case that ended early would leave this short, and pass with nothing failed.
[ "$FAIL" -eq 0 ] && [ "$PASS" -eq 14 ] || {
  for f in "$work"/*.out; do
    echo "--- $f"
    cat "$f"
  done
  exit 1
}
echo "PASS: bazel/bun/runner.sh passes TERM, INT and HUP to its command and waits for it"
