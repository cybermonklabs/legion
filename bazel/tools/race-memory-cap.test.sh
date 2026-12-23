#!/usr/bin/env bash
# Harness for the memory cap of a with_tools_test (race_memory_limit_kb, bazel/tools/defs.bzl):
# with-tools.sh runs the wrapped test under race_memory.py when LEGION_RACE_MEMORY names it, with
# the cap RACE_MEM_LIMIT_KB, over stand-in wrapped tests:
#   over the cap    a test that passes but whose process grows past a low cap fails, naming the cap,
#                   its peak and the test its framing lines said was running;
#   a process below the test
#                   a test that stays small while a process it started grows past a low cap fails,
#                   since a rules_go test binary under Bazel runs its tests in a child of its own;
#   under the cap   the same test under a higher cap passes, with its arguments and environment as
#                   the wrapper was given them, and its output whole, and names its peak;
#   failing test    a test that fails keeps its own status, under the cap or over it, and a
#                   signalled one reports as a shell does;
#   no cap          without LEGION_RACE_MEMORY the test runs alone, unsampled;
#   the sampler's own directory
#                   a module that shadows one the sampler imports, beside race_memory.py or on
#                   PYTHONPATH, does not run, and the sampler still runs the test and names its peak;
#   bad cap         a cap that is unset or not a number of kB above 0 fails with status 2, and the
#                   test never runs;
#   TERM            a deadline's TERM to the whole group leaves the sampler reading: what the test
#                   writes after it, as a Go test binary's own failure under a deadline, reaches the
#                   output, and the test's status is the target's.
#
# Each case runs the real with-tools.sh and race_memory.py, from a runfiles tree of this harness's
# own, so with-tools.sh resolves the stand-in as it resolves a target's inner test.
#
# Run from anywhere: bash bazel/tools/race-memory-cap.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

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
contains() { grep -q -- "$2" <<< "$1" && echo true || echo false; }
summary() {
  echo
  echo "Results: $PASS passed, $FAIL failed"
  [ "$FAIL" -eq 0 ] || exit 1
  echo "PASS: $1"
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
runfiles=$work/runfiles
mkdir -p "$runfiles/_main/bazel/tools"
cp "$script_dir/with-tools.sh" "$script_dir/race_memory.py" "$runfiles/_main/bazel/tools/"

# The stand-in wrapped test: framing lines, as a rules_go test binary writes them, that leave one
# test running (one paused, one ended); a line of the test's own output that reads like one; its
# arguments and GODEBUG; a line with no newline. When sampled, the harness lets it allocate
# after it has read the framing, and lets it exit after a sample has seen the allocation.
cat > "$runfiles/_main/grower" <<'SH'
#!/usr/bin/env bash
exec python3 -B -c '
import os, sys
for line in ["=== RUN   TestNamed", "=== RUN   TestPaused", "=== PAUSE TestPaused", "=== RUN   TestEnded",
             "--- PASS: TestEnded (0.00s)"]:
    sys.stdout.write("\x16" + line + "\n")
sys.stdout.write("=== RUN   TestOnlyInItsOwnOutput\n")
for arg in sys.argv[1:]:
    sys.stdout.write("arg: %s\n" % arg)
sys.stdout.write("GODEBUG: %s\n" % os.environ.get("GODEBUG", "unset"))
sys.stdout.flush()
gate_path = os.environ.get("SAMPLE_GATE")
gate = open(gate_path) if gate_path else None
if gate:
    gate.readline()
sys.stdout.write("no newline")
sys.stdout.flush()
block = b"x" * (int(os.environ["GROW_MIB"]) << 20)
if gate:
    gate.readline()
    gate.close()
sys.exit(int(os.environ.get("STATUS", "0")))
' "$@"
SH
# The stand-in of a test binary under a deadline: it outlives the TERM and writes its own failure.
cat > "$runfiles/_main/late" <<'SH'
#!/usr/bin/env bash
trap 'echo "written after the TERM"; exit 5' TERM
echo ready > "$TERM_READY"
read -r _ < "$TERM_PARK" || :
SH
# The stand-in of a test binary whose tests run in a process below it, as a rules_go test binary under
# Bazel runs them in a child of its own: it stays small, and its grandchild holds $GROW_MIB MiB
# until a sample sees it. The middle process starts the grandchild from a different thread,
# as Go can fork from the thread on which a goroutine runs.
cat > "$runfiles/_main/tree" <<'SH'
#!/usr/bin/env bash
python3 -B -c '
import subprocess, sys, threading
grow = """import os
block = b"x" * (int(os.environ["GROW_MIB"]) << 20)
with open(os.environ["SAMPLE_GATE"]) as gate:
    gate.readline()
"""
done = []
thread = threading.Thread(target=lambda: done.append(subprocess.run([sys.executable, "-B", "-c", grow]).returncode))
thread.start()
thread.join()
sys.exit(done[0])
'
SH
chmod +x "$runfiles/_main/grower" "$runfiles/_main/late" "$runfiles/_main/tree"

# capped <wrapped> <cap, or '' for none> <arguments...>: with-tools.sh over the runfile <wrapped>,
# its merged output in $out and its status in $status.
capped() {
  local wrapped=$1 cap=$2
  shift 2
  local sampler=()
  [ -z "$cap" ] || sampler=(LEGION_RACE_MEMORY=_main/bazel/tools/race_memory.py "RACE_MEM_LIMIT_KB=$cap")
  local -a command=(env -u LEGION_RACE_MEMORY -u RACE_MEM_LIMIT_KB TEST_SRCDIR="$runfiles"
    LEGION_WRAPPED_TEST="_main/$wrapped" GODEBUG=checkfinalizers=1 "${sampler[@]}"
    bash "$runfiles/_main/bazel/tools/with-tools.sh" "$@")
  if [[ "$cap" =~ ^[1-9][0-9]*$ ]] && [ "${SAMPLE:-1}" = 1 ] &&
    [[ "$wrapped" = grower || "$wrapped" = tree ]]; then
    hold_until_sample "$wrapped" "${command[@]}"
  else
    status=0
    out=$("${command[@]}" 2>&1) || status=$?
  fi
}

hold_until_sample() {
  local wrapped=$1
  shift
  local sample_dir gate stream log release pid line left
  local reached=false allocated=false end=$((SECONDS + 45))
  local rss_pattern='^race memory: at .*VmRSS ([0-9]+) kB'
  local minimum=$((GROW_MIB * 768))
  sample_dir=$(mktemp -d "$work/sample.XXXXXX")
  gate=$sample_dir/release stream=$sample_dir/output log=$sample_dir/log
  mkfifo "$gate" "$stream"
  : > "$log"
  exec {release}<>"$gate"
  SAMPLE_GATE="$gate" "$@" > "$stream" 2>&1 &
  pid=$!
  while ((left = end - SECONDS, left > 0)) && IFS= read -r -t "$left" line; do
    printf '%s\n' "$line" >> "$log"
    if [ "$wrapped" = grower ] && [ "$allocated" = false ] && [[ "$line" = "GODEBUG: "* ]]; then
      printf '\n' >&"$release"
      allocated=true
    elif [ "$reached" = false ] && { [ "$wrapped" = tree ] || [ "$allocated" = true ]; } &&
      [[ "$line" =~ $rss_pattern ]] && [ "${BASH_REMATCH[1]}" -ge "$minimum" ]; then
      printf '\n' >&"$release"
      reached=true
    fi
  done < "$stream"
  if [ "$reached" = false ]; then
    # A missing sample must fail the harness, not accidentally agree with a failing-command case.
    printf '\n\n' >&"$release"
    wait "$pid" || true
    status=125
    out=$(cat "$log")
    echo "no sample observed the fixture's allocation" >&2
  else
    status=0
    wait "$pid" || status=$?
    out=$(cat "$log")
  fi
  exec {release}>&-
}

echo "case: over the cap"
GROW_MIB=64 capped grower 32768 -test.run '^TestNamed$$'
check "a passing test over the cap fails" "$(is "$status" 1)"
check "names the cap" "$(contains "$out" 'race memory: the limit is 32768 kB (RACE_MEM_LIMIT_KB)')"
check "names its peak over the cap" "$(contains "$out" 'race memory: the peak of [0-9]* kB passed the limit of 32768 kB')"
check "names the test running at the highest sample" "$(contains "$out" 'had these tests running: TestNamed\.')"

echo "case: under the cap"
GROW_MIB=64 capped grower 8388608 -test.run '^TestNamed$$'
check "the same test under a higher cap passes" "$(is "$status" 0)"
check "keeps the wrapper's arguments" "$(contains "$out" '^arg: -test.run$')"
check "keeps the environment" "$(contains "$out" '^GODEBUG: checkfinalizers=1$')"
check "keeps a line with no newline whole" "$(contains "$out" '^no newline$')"
check "names its peak" "$(contains "$out" 'race memory: the peak was [0-9]* kB (Vm\(HWM\|RSS\)), the limit 8388608 kB')"
check "names no breach" "$(is "$(contains "$out" 'passed the limit')" false)"

echo "case: a process below the test"
GROW_MIB=96 capped tree 65536
check "a test whose grandchild passes the cap fails" "$(is "$status" 1)"
check "names the grandchild's peak over the cap" "$(contains "$out" 'race memory: the peak of [0-9]* kB passed the limit of 65536 kB')"
GROW_MIB=96 capped tree 8388608
check "the same test under a higher cap passes" "$(is "$status" 0)"

echo "case: failing test"
GROW_MIB=1 SAMPLE=0 STATUS=3 capped grower 8388608
check "a failing test under the cap keeps its status" "$(is "$status" 3)"
GROW_MIB=64 STATUS=3 capped grower 32768
check "a failing test over the cap keeps its status" "$(is "$status" 3)"
check "a failing test over the cap names the breach" "$(contains "$out" 'race memory: the peak of [0-9]* kB passed the limit of 32768 kB')"
printf '#!/usr/bin/env bash\nkill -KILL $$\n' > "$runfiles/_main/killed"
chmod +x "$runfiles/_main/killed"
capped killed 8388608
check "a signalled test reports 128 and its signal" "$(is "$status" 137)"

echo "case: no cap"
GROW_MIB=1 capped grower '' -test.v
check "the test passes" "$(is "$status" 0)"
check "the test ran" "$(contains "$out" '^arg: -test.v$')"
check "no sampler ran" "$(is "$(contains "$out" 'race memory:')" false)"

echo "case: the sampler's own directory"
# The shadow module is subprocess, since the sampler starts no test without it.
shadow='print("shadow module ran"); raise SystemExit(97)'
printf '%s\n' "$shadow" > "$runfiles/_main/bazel/tools/subprocess.py"
GROW_MIB=1 capped grower 8388608
rm "$runfiles/_main/bazel/tools/subprocess.py"
check "a module beside the sampler does not run" "$(is "$(contains "$out" 'shadow module ran')" false)"
check "the sampler still runs the test" "$(is "$status" 0)"
check "the sampler still reports its peak" "$(contains "$out" 'race memory: the peak was')"
mkdir "$work/pythonpath"
printf '%s\n' "$shadow" > "$work/pythonpath/subprocess.py"
PYTHONPATH="$work/pythonpath" GROW_MIB=1 capped grower 8388608
check "a module on PYTHONPATH does not run" "$(is "$(contains "$out" 'shadow module ran')" false)"
check "the sampler on PYTHONPATH still runs the test" "$(is "$status" 0)"

echo "case: bad cap"
for cap in 0 -1 '8 GiB'; do
  GROW_MIB=1 capped grower "$cap"
  check "cap '$cap' fails with status 2" "$(is "$status" 2)"
  check "cap '$cap' names the variable" "$(contains "$out" 'RACE_MEM_LIMIT_KB is')"
  check "cap '$cap' runs no test" "$(is "$(contains "$out" '=== RUN')" false)"
done

set +e
out=$(env -u RACE_MEM_LIMIT_KB TEST_SRCDIR="$runfiles" LEGION_WRAPPED_TEST=_main/grower \
  LEGION_RACE_MEMORY=_main/bazel/tools/race_memory.py GROW_MIB=1 \
  bash "$runfiles/_main/bazel/tools/with-tools.sh" 2>&1)
status=$?
set -e
check "an unset cap fails with status 2" "$(is "$status" 2)"
check "an unset cap runs no test" "$(is "$(contains "$out" '=== RUN')" false)"

echo "case: TERM"
# The wrapper in a session of its own, as deadline.sh's timeout runs a test in a group of its own,
# so the TERM to that group reaches the sampler and the test and not this harness. in-session
# writes the session's id, its own pid, before it becomes with-tools.sh.
cat > "$work/in-session" <<'SH'
#!/usr/bin/env bash
echo "$$" > "$1"
shift
exec bash "$@"
SH
mkfifo "$work/term.ready" "$work/term.park"
exec {ready}<>"$work/term.ready" {park}<>"$work/term.park"
setsid env TEST_SRCDIR="$runfiles" LEGION_WRAPPED_TEST=_main/late \
  TERM_READY="$work/term.ready" TERM_PARK="$work/term.park" \
  LEGION_RACE_MEMORY=_main/bazel/tools/race_memory.py RACE_MEM_LIMIT_KB=8388608 \
  bash "$work/in-session" "$work/term.group" "$runfiles/_main/bazel/tools/with-tools.sh" \
  > "$work/term.out" 2>&1 &
session=$!
if ! IFS= read -r -t 30 -u "$ready" announced || [ "$announced" != ready ]; then
  echo "the TERM fixture did not acknowledge readiness" >&2
  if [ -s "$work/term.group" ]; then kill -TERM -- "-$(cat "$work/term.group")" || true; fi
  wait "$session" || true
  exit 1
fi
kill -TERM -- "-$(cat "$work/term.group")"
set +e
wait "$session"
status=$?
set -e
exec {ready}>&- {park}>&-
term_out=$(cat "$work/term.out")
check "the test's output after the TERM reaches the log" "$(contains "$term_out" '^written after the TERM$')"
check "the sampler reports once the test ends" "$(contains "$term_out" '^race memory: the peak was')"
check "the target takes the test's status" "$(is "$status" 5)"

summary "race memory cap"
