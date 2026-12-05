#!/usr/bin/env bash
# .github/scripts/go-test-trace.sh
#
# go test's -exec program on a runner: it runs one test binary in a cgroup of its own, keyed to the
# bpftrace .github/scripts/go-test.sh starts once for the run (go-test-trace.bt), and keeps a record
# of every tracked file of the repository the binary, or any process under it (bash, bun, `go run`,
# git), read, but for the reads that are not the test's (below). bpftrace stops no process, so a
# traced test keeps the timing, the signals and the setuid sudo it
# has untraced.
# .github/actions/go-test-events-upload holds the records to the files the changes job's filters
# attribute to each package's tests (`ci_filter_coverage.py reads-check`), so a read that no
# //ci:reads line of the test file declares fails the job by name
# (.github/ci-notes/ci.md#the-trace-of-each-go-test-binary).
#
#   go-test-trace.sh PROGRAM [ARGUMENT]...
#   go-test-trace.sh --preflight
#
# go-test.sh hands it to every go test it runs on a runner, as `-exec go-test-trace.sh`, or in front
# of the -exec program the step's command or GOFLAGS names already. With both the cleanup detector
# and this repository's GOFLAGS CPU recorder, the order is this wrapper, env, go-cpu-exec.py, then
# the test binary, so the recorder sees the binary rather than env. go-test.sh runs --preflight
# before starting the tracer. go test runs `go-test-trace.sh [executor words...] <test binary>
# <flags>` from the package's directory (cmd/go/internal/test/test.go, runTestActor), so the binary,
# the programs in front of it and every process under them run in the cgroup, and never the go
# command or the compiler. go test caches no result of a run with -exec, so every package's tests
# run traced.
#
# THE RECORD is GO_TEST_READS_DIR/<the package's directory>/<n>.json, its directory relative to the
# checkout (`_outside/<absolute path>` for one outside it), n the next number free there, so a rerun
# of a package keeps the first attempt's record beside its own. GO_TEST_READS_DIR is the `reads`
# directory that go-test.sh sets beside the run's jsonfile, else
# ${RUNNER_TEMP:-${TMPDIR:-/tmp}}/go-test-events/reads. The file is claimed empty before the binary
# starts and holds the record once the binary's slice of the stream is complete:
# ci_filter_coverage.py reads-parse reads the slice and writes the record (the repository files the
# test read, each with the program that read it, the counts of lines, resolved and not, the lines it
# could not resolve, and the count of the reads that were not the test's, by kind). An empty record
# is a run whose stream was never finished, which the check names.
#
# THE TRACER, AND THIS WRAPPER'S CGROUP. go-test.sh starts one bpftrace for the whole run, before
# gotestsum, under a parent cgroup of the run, and passes this wrapper the parent cgroup, the event
# stream and the two marker paths through the environment (GO_TEST_TRACE_PARENT, GO_TEST_TRACE_STREAM,
# GO_TEST_TRACE_MARKER, GO_TEST_TRACE_ENDMARKER). For each test binary this wrapper:
#   - makes a cgroup of its own under the parent (sudo mkdir) and starts the binary in it: a launcher
#     the wrapper moves into the cgroup (sudo, cgroup.procs) opens the marker, which registers the
#     cgroup with the tracer and prints the canary line for it; the wrapper waits to see that canary
#     in the stream, within CANARY seconds, before it lets the binary exec, else it fails the record;
#   - runs the binary, keeping its exit status, its signal forwarding, its ignored signals and its
#     timeouts (THE BINARY KEEPS ITS EXIT, below), and grace-kills the processes it leaves through the
#     cgroup (cgroup.kill);
#   - once the cgroup holds no process, marks its end in the stream (a helper of the cgroup opens the
#     end marker), waits until the tracer has written that end, within END seconds, and writes the
#     record from its cgroup's events between the two marks; then it removes the cgroup.
# go-test.sh stops the tracer after gotestsum and fails the run where the tracer died or lost an event.
#
# THE CALLS COVERED, and how. The open, stat, truncate and exec hooks bear a struct path, so the
# kernel resolves it (path()) and the line holds the absolute path, which this reader reads whole:
#   open, openat, openat2, creat     security_file_open: the file's bytes are read, or written by its
#                                    flags (O_WRONLY, O_RDWR, O_CREAT, O_TRUNC).
#   stat, lstat, statx, newfstatat   security_inode_getattr, which every stat flavour reaches.
#   execve, execveat                 sched_process_exec: the program a process runs, which names each
#                                    read it makes after it.
#   clone, clone3, fork, vfork       sched_process_fork: the process tree, so a child that runs none
#                                    of its own execs is named by its parent's program.
#   truncate, truncate64             vfs_truncate: a write of the path.
# access, readlink, unlink, rename, link and symlink reach hooks that bear a dentry but no struct path
# the kernel's path() allowlist covers, so the tracer walks the dentry's d_parent chain to the root,
# up to a depth bound, prints each component (leaf first) keyed by the thread id and then a terminator
# naming the call, and this reader joins the components into the absolute path (access and readlink are
# reads; unlink, rename, link and symlink are writes; a rename onto a tracked file marks it written).
# A path deeper than the bound fails the record closed (go-test-trace.bt's header says the hooks, the
# bound and how the walk crosses no mount). git's opens, stats and these calls are dropped in the
# kernel, the first of the reader's trace_left_out rules, so git's flood keeps no event off the ring.
#
# THE BINARY KEEPS ITS EXIT, ITS SIGNALS AND ITS TIMEOUTS. The launcher writes its own pid and execs
# the binary in its place, so the binary's pid is this wrapper's own child: it waits on it and exits
# with its status, or kills itself with the signal that killed it. go test's last-ditch kill sends the
# -exec program SIGQUIT, and an interrupt or a cancel sends SIGINT, SIGTERM or SIGHUP; this wrapper
# forwards each to the binary, which dumps its goroutines and exits as it would untraced. A signal this
# wrapper's parent left ignored stays ignored for the binary, as it would untraced, and no other is:
# bash starts a background command with SIGINT and SIGQUIT ignored, which `env --default-signal` takes
# back. A binary that ends while a process it started still runs would keep that process reading the
# repository unseen, so GRACE seconds after the binary is gone this wrapper kills the cgroup
# (cgroup.kill), says so, and exits with the binary's status.
#
# Exits as the binary did; 1 naming what is missing where the tracer is not set up, sudo, the pinned
# bpftrace, cgroup v2 or BTF is missing, or the cgroup or the record cannot be made; 2 on a usage
# error. A canary or an end mark not seen in its bound leaves the record empty and names the cause, so
# the job fails at reads-check and no record is written from a partial stream.
set -uo pipefail

usage() {
  echo "go-test-trace.sh: $1 (usage: go-test-trace.sh PROGRAM [ARGUMENT]... | go-test-trace.sh --preflight)" >&2
  exit 2
}

# The pinned bpftrace is at least this version: older bpftrace, and the images' own 0.20.2, refuse
# path() on these kernels. .github/ci-tools.yaml pins the version installed.
BPFTRACE_MIN=0.27.1

# version_ge A B: true where version A (dotted, up to three numbers) is at least B.
version_ge() {
  local a b i
  IFS=. read -r -a a <<<"${1%%[!0-9.]*}"
  IFS=. read -r -a b <<<"$2"
  for i in 0 1 2; do
    local x=${a[i]:-0} y=${b[i]:-0}
    [[ "$x" =~ ^[0-9]+$ ]] || x=0
    if [ "$x" -gt "$y" ]; then return 0; fi
    if [ "$x" -lt "$y" ]; then return 1; fi
  done
  return 0
}

# preflight: passwordless sudo, cgroup v2, the pinned bpftrace and BTF, or a line per thing missing.
preflight() {
  local bad=0 note="(.github/ci-notes/ci.md#the-trace-of-each-go-test-binary)"
  if ! sudo -n true 2>/dev/null; then
    echo "::error::go-test-trace.sh: passwordless sudo is not available; the tracer runs bpftrace as root and moves each test binary into a cgroup with it $note" >&2
    bad=1
  fi
  if [ ! -e /sys/fs/cgroup/cgroup.controllers ]; then
    echo "::error::go-test-trace.sh: /sys/fs/cgroup is not a cgroup v2 mount; each test binary is traced in a cgroup of its own $note" >&2
    bad=1
  fi
  local bpftrace version
  if ! bpftrace=$(type -P bpftrace); then
    echo "::error::go-test-trace.sh: bpftrace is not on PATH; .github/actions/install-bpftrace installs the version .github/ci-tools.yaml pins $note" >&2
    bad=1
  else
    version=$(sudo -n "$bpftrace" --version 2>&1) || true
    if [[ "$version" =~ ([0-9]+\.[0-9]+\.[0-9]+) ]]; then
      if ! version_ge "${BASH_REMATCH[1]}" "$BPFTRACE_MIN"; then
        echo "::error::go-test-trace.sh: bpftrace at $bpftrace is \`$version\`, not the pinned $BPFTRACE_MIN or later, which path() needs on these kernels $note" >&2
        bad=1
      fi
    else
      echo "::error::go-test-trace.sh: bpftrace at $bpftrace printed no version this preflight could read through sudo (\`$version\`); the tracer runs it as root, and it must report $BPFTRACE_MIN or later $note" >&2
      bad=1
    fi
  fi
  if [ ! -r /sys/kernel/btf/vmlinux ]; then
    echo "::error::go-test-trace.sh: /sys/kernel/btf/vmlinux is not readable; bpftrace needs the kernel's BTF to attach its hooks $note" >&2
    bad=1
  fi
  return "$bad"
}

[ $# -gt 0 ] || usage "no program is given"
if [ "$1" = --preflight ]; then
  [ $# -eq 1 ] || usage "--preflight takes no argument"
  preflight
  exit
fi

# The tracer go-test.sh started and the scratch it shares with this wrapper. Unset means the tracer
# was never set up, which fails closed: no test runs with no trace of it.
for var in GO_TEST_TRACE_PARENT GO_TEST_TRACE_STREAM GO_TEST_TRACE_MARKER GO_TEST_TRACE_ENDMARKER; do
  [ -n "${!var:-}" ] || {
    echo "::error::go-test-trace.sh: $var is unset; go-test.sh sets it when it starts the tracer, so the tracer is not running and this binary would run untraced (.github/ci-notes/ci.md#the-trace-of-each-go-test-binary)" >&2
    exit 1
  }
done
parent=$GO_TEST_TRACE_PARENT
stream=$GO_TEST_TRACE_STREAM
marker=$GO_TEST_TRACE_MARKER
endmarker=$GO_TEST_TRACE_ENDMARKER

preflight || exit 1

here=$(cd "${BASH_SOURCE[0]%/*}" && pwd -P)
root=$(cd "$here/../.." && pwd -P)
directory=$(pwd -P)
case "$directory" in
  "$root") package=. key=. ;;
  "$root"/*) package=${directory#"$root"/} key=$package ;;
  *) package=$directory key=_outside$directory ;;
esac
records="${GO_TEST_READS_DIR:-${RUNNER_TEMP:-${TMPDIR:-/tmp}}/go-test-events/reads}/$key"
mkdir -p "$records" && [ -w "$records" ] || {
  echo "::error::go-test-trace.sh: $package: cannot write its trace's record under $records" >&2
  exit 1
}
attempt=1
until (set -C && : >"$records/$attempt.json") 2>/dev/null; do
  attempt=$((attempt + 1))
done
record="$records/$attempt.json"

# The cgroup of this binary, under the run's parent cgroup, named so no two wrappers of the run share
# one. Its id, the inode of its directory, is the cgroup id the tracer prints each event with.
cgroup="$parent/b-$$-$attempt"
sudo mkdir "$cgroup" 2>/dev/null || {
  echo "::error::go-test-trace.sh: $package: cannot make its cgroup $cgroup; the tracer is not set up for this run" >&2
  exit 1
}
cgid=$(stat -c %i "$cgroup") || {
  echo "::error::go-test-trace.sh: $package: cannot read the id of its cgroup $cgroup" >&2
  sudo rmdir "$cgroup" 2>/dev/null || true
  exit 1
}

scratch=$(mktemp -d)
cleanup() {
  rm -rf "$scratch"
  sudo rmdir "$cgroup" 2>/dev/null || true
}
trap cleanup EXIT
pidfile="$scratch/pid"
gate="$scratch/gate"
mkfifo "$gate"
# A read-write open of the gate FIFO, so a write to it never waits for a reader. The launcher reads
# each go-ahead from it on fd 3.
exec {gatefd}<>"$gate"

# The signals ignored when this wrapper started, which the binary inherits ignored, as it would
# untraced; read before any trap below, since bash reports a signal ignored on entry as `''`.
reset=()
for sig in INT QUIT; do
  [ "$(trap -p "$sig")" = "trap -- '' SIG$sig" ] || reset+=("$sig")
done
defaults=()
[ "${#reset[@]}" -eq 0 ] || defaults=("--default-signal=$(IFS=,; echo "${reset[*]}")")

# seen PATTERN BOUND OFFSET: waits up to BOUND tenths of a second for a line of the stream, from
# byte OFFSET on, to match the extended regex PATTERN; true where it appears, false where the bound
# passes. It keeps a cursor from OFFSET and each poll scans only the bytes the stream has grown by
# since the last poll, not the whole slice from OFFSET again: the one run-long stream grows to
# millions of lines, so re-reading a binary's slice from its start every 0.1 s - and every wrapper
# of the run doing so at once - was a quadratic cost that starved the tracer and left marks unseen.
# grep reads the slice through a process substitution, not a pipe, so grep's own exit status is the
# test (a match is 0) whatever the reader's: under `set -o pipefail` a `tail | grep -q` whose grep
# matches before tail is done makes tail exit on SIGPIPE, and the pipeline's status is then that
# signal, not the match, so a mark in the middle of the stream went unseen. Reading from OFFSET on
# keeps each binary to its own slice of the one run-long stream.
seen() {
  local pattern=$1 bound=$2 pos=$3 i=0 size
  while [ "$i" -lt "$bound" ]; do
    size=$(stat -c %s "$stream" 2>/dev/null || echo 0)
    if [ "$size" -ge "$pos" ]; then
      grep -Eq -- "$pattern" <(tail -c +"$pos" "$stream" 2>/dev/null) && return 0
      pos=$((size + 1))
    fi
    sleep 0.1
    i=$((i + 1))
  done
  return 1
}

CANARY=100  # tenths of a second to wait for the canary before failing the record
END=100     # tenths of a second to wait for the end mark before failing the record
GRACE=100   # hundredths of a second after the binary is gone before the cgroup is killed

# The launcher: it writes its own pid, waits for the wrapper to move it into the cgroup (the first
# go-ahead), opens the marker, which registers the cgroup and prints the canary, waits for the wrapper
# to see that canary (the second go-ahead), then execs the binary in its place, in the cgroup.
# shellcheck disable=SC2016 # $$, $1, $2 and $@ are the launcher's own
env -u GO_TEST_READS_DIR "${defaults[@]}" /bin/sh -c \
  'printf "%s\n" "$$" >"$1"; IFS= read -r _ <&3; : <"$2"; IFS= read -r _ <&3; shift 2; exec "$@"' \
  sh "$pidfile" "$marker" "$@" 3<&"$gatefd" &
binary=$!

# Wait for the launcher's pid, then move it into the cgroup and let it open the marker.
while [ ! -s "$pidfile" ] && kill -0 "$binary" 2>/dev/null; do sleep 0.01; done
# The stream's size before the marker open, so the canary, the end wait and the slice read only this
# binary's own bytes - never again all that the binaries before it wrote - and a mark of a recycled
# cgroup id before this offset is no mark of this binary's.
start=1
if [ -s "$pidfile" ] && printf '%s\n' "$binary" | sudo tee "$cgroup/cgroup.procs" >/dev/null 2>&1; then
  start=$(( $(stat -c %s "$stream" 2>/dev/null || echo 0) + 1 ))
  printf '\n' >&"$gatefd"
  if seen "^$cgid"$'\t'"M"$'\t' "$CANARY" "$start"; then
    traced=true
  else
    traced=false
    echo "::error::go-test-trace.sh: $package: the tracer's canary for cgroup $cgid never reached the stream within $((CANARY / 10)) s; its record is left empty, so reads-check fails the job (.github/ci-notes/ci.md#the-trace-of-each-go-test-binary)" >&2
  fi
else
  traced=false
  echo "::error::go-test-trace.sh: $package: could not move its test binary into cgroup $cgid; its record is left empty, so reads-check fails the job (.github/ci-notes/ci.md#the-trace-of-each-go-test-binary)" >&2
fi
# Let the binary exec whether or not the tracer took it: an untraced run still gives gotestsum the
# test's result, and the empty record fails the job at reads-check.
printf '\n' >&"$gatefd"

pending=()
for sig in INT TERM QUIT HUP; do
  # shellcheck disable=SC2064 # each trap keeps its own signal's name
  trap "pending+=($sig)" "$sig"
done

# Wait for the binary, forwarding each signal this wrapper is sent. wait returns 128+n when a trapped
# signal interrupts it; the binary is gone only where a wait that is not so interrupted returns, or
# where it is no longer alive.
status=0
while :; do
  wait "$binary"; status=$?
  while [ "${#pending[@]}" -gt 0 ]; do
    kill -s "${pending[0]}" "$binary" 2>/dev/null || true
    pending=("${pending[@]:1}")
  done
  [ "$status" -gt 128 ] && kill -0 "$binary" 2>/dev/null && continue
  break
done
if [ "$status" -le 128 ]; then
  end="exited $status"
else
  end="killed SIG$(kill -l "$((status - 128))" 2>/dev/null || echo "$((status - 128))")"
fi

# Grace: the processes the binary left run on in the cgroup. Wait GRACE hundredths for the cgroup to
# empty, then kill what is left with it.
killed=false
waited=0
while grep -q '^populated 1$' "$cgroup/cgroup.events" 2>/dev/null; do
  if [ "$waited" -gt "$GRACE" ]; then
    echo 1 | sudo tee "$cgroup/cgroup.kill" >/dev/null 2>&1 || true
    killed=true
    break
  fi
  sleep 0.05
  waited=$((waited + 5))
done
if [ "$killed" = true ]; then
  echo "go-test-trace.sh: $package: the test binary ended and processes it started still ran $((GRACE / 100)) s later; they were killed with the cgroup" >&2
fi

# Mark the end of this cgroup's slice: a helper of the cgroup opens the end marker, which the tracer
# prints the end line for. Then wait until that line reaches the stream.
complete=false
if [ "$traced" = true ]; then
  endpid="$scratch/endpid"
  # shellcheck disable=SC2016 # $$, $1 and $2 are the helper's own
  /bin/sh -c 'printf "%s\n" "$$" >"$1"; IFS= read -r _ <&3; : <"$2"' \
    sh "$endpid" "$endmarker" 3<&"$gatefd" &
  helper=$!
  while [ ! -s "$endpid" ] && kill -0 "$helper" 2>/dev/null; do sleep 0.01; done
  if [ -s "$endpid" ] && printf '%s\n' "$helper" | sudo tee "$cgroup/cgroup.procs" >/dev/null 2>&1; then
    printf '\n' >&"$gatefd"
    seen "^$cgid"$'\t'"E"$'\t' "$END" "$start" && complete=true
  fi
  wait "$helper" 2>/dev/null || true
  if [ "$complete" != true ]; then
    echo "::error::go-test-trace.sh: $package: the tracer's end mark for cgroup $cgid never reached the stream within $((END / 10)) s; its record is left empty, so reads-check fails the job (.github/ci-notes/ci.md#the-trace-of-each-go-test-binary)" >&2
  fi
fi

# Write the record from this cgroup's slice: its lines between the canary mark and the end mark, with
# the cgroup field stripped, fed to the reader. Never from a partial stream: an incomplete slice
# leaves the record empty, which the check names.
if [ "$complete" = true ]; then
  tail -c +"$start" "$stream" 2>/dev/null |
    awk -F'\t' -v g="$cgid" '
      $1 != g { next }
      $2 == "M" { on = 1; next }
      $2 == "E" { on = 0; next }
      on { sub(/^[^\t]*\t/, ""); print }
    ' |
    PYTHONDONTWRITEBYTECODE=1 python3 "$here/ci_filter_coverage.py" reads-parse --root "$root" \
      --package "$package" --attempt "$attempt" --program "${1##*/}" --end "$end" -- "$@" >"$record" ||
    { echo "::error::go-test-trace.sh: $package: the reader of the trace failed, so attempt $attempt's record is unfinished" >&2; : >"$record"; }
fi

# Exit as the binary did: its status, or kill this wrapper with the signal that killed it.
case "$end" in
  "killed SIG"*)
    sig=${end#killed SIG}
    cleanup
    trap - EXIT INT TERM QUIT HUP
    trap - "$sig" 2>/dev/null || true
    ulimit -c 0
    kill -s "$sig" "$$"
    exit $((128 + $(kill -l "$sig")))
    ;;
esac
exit "$status"
