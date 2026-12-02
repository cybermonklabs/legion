#!/usr/bin/env bash
# .github/scripts/go-test-trace.sh
#
# go test's -exec program on a runner: it runs one test binary under strace and keeps a record of
# every tracked file of the repository the binary, or any process under it (bash, bun, `go run`,
# git), read, but for the reads that are not the test's (below).
# .github/actions/go-test-events-upload holds the records to the files the changes job's filters
# attribute to each package's tests (`ci_filter_coverage.py reads-check`), so a read that no
# //ci:reads line of the test file declares fails the job by name
# (.github/ci-notes/ci.md#the-trace-of-each-go-test-binary).
#
#   go-test-trace.sh PROGRAM [ARGUMENT]...
#   go-test-trace.sh --preflight
#
# .github/scripts/go-test.sh hands it to every go test it runs on a runner, as `-exec
# go-test-trace.sh`, or in front of the -exec program the step's command or GOFLAGS names already,
# and runs --preflight first. go test runs it as `go-test-trace.sh [that program...] <test binary>
# <flags>` from the package's directory (cmd/go/internal/test/test.go, runTestActor), so it traces
# the test binary, the program in front of it and every process under them, and never the go
# command or the compiler. go test caches no result of a run with -exec, so every package's tests
# run and are traced.
#
# THE RECORD is GO_TEST_READS_DIR/<the package's directory>/<n>.json, its directory relative to
# the checkout (`_outside/<absolute path>` for one outside it), n the next number free there, so a
# rerun of a package keeps the first attempt's record beside its own. GO_TEST_READS_DIR is the
# `reads` directory that go-test.sh sets beside the run's jsonfile, else
# ${RUNNER_TEMP:-${TMPDIR:-/tmp}}/go-test-events/reads. The file is claimed empty before the binary
# starts and holds the record once the trace has ended: ci_filter_coverage.py reads-parse reads
# strace's log from a FIFO as strace writes it, so no log is kept, and writes the record (the
# repository files the test read, each with the program that read it, the counts of lines,
# resolved and not, the lines it could not resolve, and the count of the reads that were not the
# test's, by kind). An empty record is a run whose trace never ended, which the check names.
#
# THE READS THAT ARE NOT THE TEST'S, which the record leaves out and counts by kind
# (ci_filter_coverage.py's trace_left_out; .github/ci-notes/ci.md#the-trace-of-each-go-test-binary
# says why this reader applies them, not the check). A path that a read of none of these kinds read
# too is the test's, named by the program of that read:
#   - a read by git. git reads its index and objects, and stats or hashes each work-tree file to
#     compare it with the index: what the test uses is git's output, and its own reads of the files
#     git names are counted as any read is. packages/daemon/internal/textcheck's
#     credential_argument_test.go declares `//ci:reads ** !docs/plans/** !docs/superpowers/**` and
#     reads no file of docs/plans, but the git ls-files it runs stats those files.
#   - a read by the go command of a `_test.go` file, or of a `go.mod` of a module that is not the
#     package's own. go/build opens every .go file of each directory it loads, to read the file's
#     build constraints and imports, and reads the go.mod of each nested module it walks past to
#     skip it: a build compiles none of the test files a tag leaves out, and reads no file of
#     another module. The go command's other reads are counted: non-test .go files, the package's
#     own module files, embedded files; and a file the compiler or the test binary read too is
#     kept by that read, so a .go file the run's compile holds is counted.
#   - a read of the file of an -exec program this script starts the binary through, such as
#     GOFLAGS' go-cpu-exec.py, which go-test.sh puts behind this script: its execve reads the
#     file, and then the interpreter its `#!` line names opens it. The programs are the tracked
#     files that the words of this script's command before the test binary (the first word whose
#     base name ends in `.test`) name and a process of the trace executed. Every other read the
#     program makes is counted, the files it is handed among them.
#
# THE CALLS TRACED, and why each is in. strace stops the tracee on these alone (--seccomp-bpf), so
# the trace costs a stop per listed call and nothing for any other:
#   open, openat, openat2, creat     the file's bytes are read, or written by the flags; -y decodes
#                                    the descriptor returned as the path the kernel opened.
#   stat, lstat, stat64, lstat64, newfstatat, fstatat64, statx
#                                    a test that stats a file depends on it as one that opens it
#                                    does: a `-f` check, a walk's file filter, a size or a mode.
#   access, faccessat, faccessat2    the same, for whether a file is there or runnable.
#   readlink, readlinkat             the target a tracked symbolic link holds.
#   execve, execveat                 the program file a process runs, and the program a record
#                                    names for each read the process makes after it.
#   chdir, fchdir                    the working directory a relative name of a call that takes
#                                    no directory descriptor (x86_64's stat, access, readlink and
#                                    execve, which bash and bun make) is read against.
#   clone, clone3, fork, vfork       the process tree: which program a thread or a child that runs
#                                    none of its own reads for, and the working directory it
#                                    starts in, shared under CLONE_FS and copied otherwise.
#   truncate, truncate64, rename, renameat, renameat2, link, linkat, symlink, symlinkat, unlink,
#   unlinkat                         a write of the path, after which the test's read of it is
#                                    of its own output, no read of the repository.
# And why the others are out: a call on a descriptor (read, mmap, fstat, getdents64, sendfile)
# reads a file an open already counted, and getdents64 lists a directory, of which git tracks no
# entry; chmod, chown, utimensat, the xattr calls and statfs read no file's bytes; mkdir and rmdir
# make or remove a directory; inotify_add_watch reads nothing until an open does. The list is a
# regex, so strace matches the names the host's architecture has: arm64 has no open, stat or
# access, and x86_64 no fstatat64.
#
# THE FLAGS. -f follows every process and thread; -y decodes each descriptor, AT_FDCWD among them
# (strace 5.15 and later), as its path; -e status=successful drops a call that failed, so a path
# probed and not there is no read; -q keeps attaches out of the log while each process's
# `+++ exited` line stays; -e signal=!SIGCHLD,SIGCONT,SIGURG,SIGWINCH leaves out the signals that
# end no process, the SIGURG Go's scheduler preempts with among them, and keeps each `+++ killed
# by` line, which strace writes only for a signal of that set: those two lines are how the
# binary's end is read;
# --seccomp-bpf stops the tracee on the listed calls alone; --kill-on-exit (strace 6.6 and later)
# kills every tracee when strace ends, since a tracee strace left would run on with a filter that
# fails every listed call. --preflight and every run fail naming strace where it is missing or
# older than 6.6: a job whose runner lacks it fails, and never runs a test untraced. GitHub's
# ubuntu-24.04 and ubuntu-24.04-arm images carry Ubuntu's strace 6.8, and no step installs it.
#
# THE BINARY KEEPS ITS EXIT, ITS SIGNALS AND ITS TIMEOUTS. strace starts the binary through a
# one-line sh that writes its own pid and execs the binary in its place, so the binary's pid is
# known and its descriptors are the ones it had. This script exits with the binary's status, or
# kills itself with the signal that killed the binary, read from the binary's `+++` line of the
# trace. go test's last-ditch kill sends the -exec program SIGQUIT, and an interrupt or a cancel
# sends SIGINT, SIGTERM or SIGHUP; strace ignores all four while it writes a log, so this script
# sends each one on to the binary, which dumps its goroutines and exits as it would untraced. A
# signal this script's parent left ignored stays ignored for the binary, as it would untraced, and
# no other is: bash starts a background command with SIGINT and SIGQUIT ignored, which `env
# --default-signal` takes back. Where this script is killed outright, strace, which setpriv's
# --pdeathsig kills with it, takes the binary with it (--kill-on-exit). A binary that ends while a
# process it started still runs would keep strace, and so go test, waiting for that process,
# where untraced go test goes on; so GRACE seconds after the binary is gone this script kills
# strace and the processes still traced with it, says so, and exits with the binary's status.
#
# Exits as the binary did; 1 naming what is missing where strace or setpriv is, the record cannot
# be claimed or strace cannot start the binary; 2 on a usage error.
set -uo pipefail

usage() {
  echo "go-test-trace.sh: $1 (usage: go-test-trace.sh PROGRAM [ARGUMENT]... | go-test-trace.sh --preflight)" >&2
  exit 2
}

# preflight: strace on PATH, at least 6.6, and setpriv, or a line that names what is missing.
preflight() {
  strace=$(type -P strace) || {
    echo "::error::go-test-trace.sh: strace is not on PATH; a Go test of a CI job runs under it so its reads of the repository can be checked (.github/ci-notes/ci.md#the-trace-of-each-go-test-binary)" >&2
    return 1
  }
  local version
  version=$("$strace" -V 2>&1) || true
  if ! [[ "$version" =~ version\ ([0-9]+)\.([0-9]+) ]]; then
    echo "::error::go-test-trace.sh: \`$strace -V\` names no version: ${version:0:200}" >&2
    return 1
  fi
  if [ "${BASH_REMATCH[1]}" -lt 6 ] || { [ "${BASH_REMATCH[1]}" -eq 6 ] && [ "${BASH_REMATCH[2]}" -lt 6 ]; }; then
    echo "::error::go-test-trace.sh: strace ${BASH_REMATCH[1]}.${BASH_REMATCH[2]} at $strace is older than 6.6, which --kill-on-exit needs" >&2
    return 1
  fi
  setpriv=$(type -P setpriv) || {
    echo "::error::go-test-trace.sh: setpriv (util-linux) is not on PATH; it kills strace with this script" >&2
    return 1
  }
}

[ $# -gt 0 ] || usage "no program is given"
if [ "$1" = --preflight ]; then
  [ $# -eq 1 ] || usage "--preflight takes no argument"
  preflight
  exit
fi

# The signals ignored when this script started, which the binary inherits ignored, as it would
# untraced; read before any trap below, since bash reports a signal ignored on entry as `''`.
reset=()
for sig in INT QUIT; do
  [ "$(trap -p "$sig")" = "trap -- '' SIG$sig" ] || reset+=("$sig")
done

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

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
fifo="$scratch/trace"
pidfile="$scratch/pid"
mkfifo "$fifo" "$scratch/tick"
# The shell's own descriptors, which no child holds: a FIFO no one writes, which the loop below
# waits on between its looks, and the binary's standard error, kept while the shell's own is
# dropped from the start of strace to its end: bash names there a background job a signal ended,
# and the binary's end is said below, once.
exec {tick}<>"$scratch/tick" {stderr}>&2

# The reader, a child of this script and none of strace's, so it outlives a strace this script
# kills, and this script waits for it.
PYTHONDONTWRITEBYTECODE=1 python3 "$here/ci_filter_coverage.py" reads-parse --root "$root" \
  --package "$package" --attempt "$attempt" --program "${1##*/}" --pid-file "$pidfile" \
  --end "$scratch/end" -- "$@" <"$fifo" >"$record" {tick}<&- {stderr}>&- &
reader=$!

pending=()
for sig in INT TERM QUIT HUP; do
  # shellcheck disable=SC2064 # each trap keeps its own signal's name
  trap "pending+=($sig)" "$sig"
done

calls='open|openat|openat2|creat|stat|lstat|stat64|lstat64|newfstatat|fstatat64|statx|access|faccessat|faccessat2|readlink|readlinkat|execve|execveat|chdir|fchdir|clone|clone3|fork|vfork|truncate|truncate64|rename|renameat|renameat2|link|linkat|symlink|symlinkat|unlink|unlinkat'
defaults=()
[ "${#reset[@]}" -eq 0 ] || defaults=("--default-signal=$(IFS=,; echo "${reset[*]}")")
exec 2>/dev/null
# shellcheck disable=SC2016 # $$, $1 and $@ are the inner sh's
"$setpriv" --pdeathsig KILL -- env -u GO_TEST_READS_DIR "${defaults[@]}" "$strace" -f -y -q --seccomp-bpf --kill-on-exit \
  -e 'signal=!SIGCHLD,SIGCONT,SIGURG,SIGWINCH' -e status=successful -e trace="/^($calls)\$" -o "$fifo" -- \
  /bin/sh -c 'printf "%s\n" "$$" >"$1" && shift && exec "$@"' sh "$pidfile" "$@" 2>&"$stderr" {tick}<&- {stderr}>&- &
tracer=$!

# GRACE seconds, in hundredths, after the binary is gone before strace is killed with what it left.
GRACE=100
binary=""
gone=0
killed=false
while kill -0 "$tracer"; do
  [ -n "$binary" ] || { [ -s "$pidfile" ] && read -r binary <"$pidfile"; } || true
  if [ -n "$binary" ]; then
    while [ "${#pending[@]}" -gt 0 ]; do
      kill -s "${pending[0]}" "$binary" 2>/dev/null || true
      pending=("${pending[@]:1}")
    done
    if ! kill -0 "$binary" 2>/dev/null; then
      gone=$((gone + 5))
      if [ "$gone" -gt "$GRACE" ]; then
        kill -s KILL "$tracer" 2>/dev/null || true
        killed=true
      fi
    fi
  fi
  read -r -t 0.05 -u "$tick" _ || true
done
traced=0
wait "$tracer" || traced=$?
exec 2>&"$stderr" {stderr}>&-
# A reader still waiting for strace to open the FIFO, which a strace that never started never
# did, is let go: an open for reading and writing never waits.
: 1<>"$fifo"
wait "$reader" || echo "::error::go-test-trace.sh: $package: the reader of the trace failed, so attempt $attempt's record is unfinished" >&2

end=""
[ ! -s "$scratch/end" ] || read -r end <"$scratch/end"
if [ "$killed" = true ]; then
  echo "go-test-trace.sh: $package: the test binary ended and processes it started still ran $((GRACE / 100)) s later; they were killed with the tracer" >&2
fi
case "$end" in
  "exited "*) exit "${end#exited }" ;;
  "killed SIG"*)
    sig=${end#killed SIG}
    rm -rf "$scratch"
    trap - EXIT INT TERM QUIT HUP
    trap - "$sig" 2>/dev/null || true
    ulimit -c 0
    kill -s "$sig" "$$"
    exit $((128 + $(kill -l "$sig")))
    ;;
esac
# No end of the binary in the trace: strace's own status, which names the binary's where strace
# ran it and its own failure where it could not.
exit "$traced"
