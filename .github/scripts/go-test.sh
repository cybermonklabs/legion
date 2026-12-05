#!/usr/bin/env bash
# .github/scripts/go-test.sh
#
# Runs one `go test` command of a CI job under gotestsum, the way every Go test step of a job
# ci-ok needs runs its tests, so the log names each test's result, the run's test2json events are
# kept for the job's artifact, and a merge group runs a failed test once more:
#
#   go-test.sh [--race-memory] go [-C DIR] test [GO TEST ARGUMENT]...
#
# The words after the options are the go test command the step ran before this script, as they
# stand, so every reader of a step's go command (check-ci-filters.sh's reducer, go_test_steps.py,
# go-test-step-expansion.py) reads it with this script's path and options taken off the front.
# They run as
#
#   gotestsum --format standard-verbose --jsonfile JSONFILE [RETRY] --packages "PACKAGES" -- FLAGS
#
# from DIR where the command names `go -C DIR`, else from the caller's directory. PACKAGES are the
# command's package arguments and FLAGS every other argument, in their order, split by go test's
# own rule: an argument that starts with `-` is a flag, one of the flags GO_VALUE_FLAGS names
# takes the next argument as its value when written without `=`, `-args` hands every later word
# to the test binary, and any other argument is a package. gotestsum takes the packages through
# --packages and nowhere else, since it refuses its retry beside packages written after `--`
# (cmd/main.go, Validate). FLAGS carry no -v and no -json: gotestsum runs `go test -json`, which
# runs the test binary with -test.v=test2json, and a -v beside it passes -test.v=true after that
# and takes test2json's framing away. The standard-verbose format prints each test's `=== RUN`
# and `--- PASS`, `--- FAIL` or `--- SKIP` line, and gotestsum's summary after them.
#
# RETRY is `--rerun-fails=1 --rerun-fails-run-root-test --rerun-fails-abort-on-data-race
# --rerun-fails-report <JSONFILE less .jsonl>.rerun-fails.txt`. It is on when GITHUB_EVENT_NAME is
# merge_group and off on every other event: a test that fails runs once more, from its root test,
# and passing then passes the step, which ci-ok names as a test that passed only on its retry
# (.github/scripts/ci-ok-retries.sh). gotestsum reruns nothing after a data race, a panic (a test
# that passes its -timeout panics), a build failure, more than 10 failed root tests (its default
# --rerun-fails-max-failures), a go test exit above 1, or a line on go test's standard error that
# does not start with `# `, `go: copying`, `go: creating`, `go: downloading`, `go: extracting`,
# `go: finding`, `HASH`, `testcache:` or `warning:` (cmd/rerunfails.go, hasErrors;
# testjson/execution.go, readStderr): its summary lists those lines under `=== Errors`.
# Where the retry is on, the go gotestsum runs is this script, as `go-test.sh --as-go GO` from a
# directory of its own put first on gotestsum's PATH alone. It execs GO under the caller's PATH,
# so the process gotestsum interrupts is go itself, and passes go test's output on as it stands,
# while jq reads a copy and writes such a line for each package that failed and printed no panic,
# where either:
#   - its test binary ended with a test begun and not ended: an os.Exit, a log.Fatal or a kill
#     inside that test. go test prints no result for that test and runs no test after it, and
#     gotestsum counts it failed, so a rerun of that test alone would pass the step with the
#     tests after it run in no attempt;
#   - a test of it failed and it printed a line that starts with `TestMain check failed: `: a
#     TestMain check that fails after the tests, which a rerun of the failed tests alone would run
#     without the tests it judged, and pass. A TestMain check of this repository that can fail a
#     package after m.Run prints that line on the path where it fails, beside its own message, as
#     packages/envoy/internal/dispatch/docs' report of a service left alive does (docs/testing.md,
#     "A TestMain check marks its failure"); a line it prints on every run, as docs' count of
#     services, carries no such mark, so a failed test of a run whose check passed runs once
#     more. A check that fails without the line is rerun as any failed test is.
# The line stops the rerun as a panic does, and gotestsum exits 3.
# GO_TEST_RETRY=off turns the retry off on any event. It is the switch for a run whose expected
# result is a failure (packages/envoy/scripts/airlock-mutants.sh's comparison fuzz test against a
# mutant) or whose -run a rerun of the root test would drop (kind's runtime legs), where a job runs
# such a run under this script. airlock-mutants.sh sets it itself for that comparison, the one go
# test it runs under this script: the mutants step of ci.yaml's airlock-lean job runs that script,
# and so does its own harness, over a fixture tree and a stand-in go. The script's named tests run
# as test binary runs of their own, built by a `go test -c` and none of them under this script, so
# no retry reaches them. kind's runtime legs are no job of ci.yaml.
# packages/envoy/scripts/forced-order.test.sh sets it off for every run of forced-order.sh it
# makes, since its fixtures fail on purpose and each case reads one attempt. Beside that harness
# and this script's own, which sets the event and GO_TEST_RETRY each case needs, the runs CI makes
# under this script whose expected result is a failure are airlock-lean's mutants' comparison fuzz
# tests (above) and those of packages/envoy/scripts/database-skips.test.sh (envoy-go-skips),
# through database-skips.sh: each mutant's comparison and each planted test fails on every attempt
# or panics on its -timeout, and database-skips.test.sh's stand-in gotestsum writes no jsonfile on
# any event, so a merge group's rerun changes no verdict.
# GO_TEST_RETRY=on turns the retry on on any event, for a workflow_dispatch run that proves the
# retry as a merge group would.
#
# --race-memory runs gotestsum under .github/scripts/race_memory.py, which samples the memory of
# the process tree every 5 s, names the tests running at each sample from the jsonfile as it
# grows, and fails the step when the peak passes RACE_MEM_LIMIT_KB although every test passed.
#
# JSONFILE, gotestsum's --jsonfile, is GO_TEST_JSONFILE, a path ending in .jsonl, where a script
# that reads it afterwards names it, else a file of EVENTS that this run creates itself, with the
# shell's noclobber, so no two go test runs of one job share a file, those that run at once in a
# harness pool included. A run .github/scripts/harness-pool.sh started, whose HARNESS_POOL_NAME is
# letters, digits, dots, underscores and hyphens alone, takes the pool entry's name,
# EVENTS/<HARNESS_POOL_NAME>.jsonl, else <HARNESS_POOL_NAME>-<n>.jsonl, n the first number whose
# file it creates, since the job's other records name the run by its entry: the --invocation of
# postgres-roundtrips.sh, and the rows of go_cpu_record.py, which names each run by its jsonfile's
# name. Any other run takes EVENTS/<GITHUB_JOB>-<n>.jsonl, n the first number whose file it
# creates. EVENTS is GO_TEST_EVENTS_DIR, else $RUNNER_TEMP/go-test-events on a runner, else
# ${TMPDIR:-/tmp}/go-test-events. gotestsum appends every attempt's events to the one jsonfile, and
# the rerun report goes beside it. Both stay there for the job's step
# .github/actions/go-test-events-upload, after its last go test step, which uploads the directory
# as the artifact go-test-events-<check run id> (docs/testing.md, "Which tests a CI job ran").
#
# After gotestsum ends it reads the jsonfile (.github/scripts/go-test.jq, no_test_failures) and
# fails the step on a package that failed in an attempt with no test failing, none left running
# and no build failure: a TestMain check after its tests pass, or a wrapper's own exit. gotestsum
# reruns such a package with -test.run=^$, which runs no test, so a check that needs the tests to
# have run passes there and gotestsum exits 0. Where a test of the package failed as well, this
# read finds no such attempt: the check's `TestMain check failed: ` line, which --as-go reads
# (above), is what stops the rerun.
#
# go takes a command-line -exec over GOFLAGS' -exec (goflags_exec). For this repository's
# go-cpu-exec.py recorder alone, this script keeps both: it appends GOFLAGS' value to the command's
# -exec value, whether tracing is on or off. The cleanup detector therefore runs as env, then
# go-cpu-exec.py, then the test binary: GODEBUG reaches only the test side, and the recorder sees
# the .test binary, not env, so its CPU row remains class `test` (docs/testing.md, "The CPU time of
# each test binary"). Other inherited executors keep go's command-line override rule: arbitrary
# executors, such as a simulator or a remote runner, need not compose.
#
# Under GitHub Actions (GITHUB_ACTIONS=true) every test binary runs in a cgroup of its own, keyed to
# one bpftrace this script starts for the whole run before gotestsum (go-test-trace.bt), through go
# test's -exec: FLAGS get `-exec '<this directory>/go-test-trace.sh'`, or that wrapper before the
# command's existing -exec value, at its place. With no explicit -exec, the wrapper precedes
# GOFLAGS' value where one exists. With both the cleanup detector and the CPU recorder, the order
# is tracer, env, go-cpu-exec.py, test binary. The wrapper records what the binary and every process
# under it read of the repository in the `reads` directory beside the jsonfile (GO_TEST_READS_DIR),
# which the job's artifact uploads and .github/actions/go-test-events-upload holds to the filters
# (.github/ci-notes/ci.md#the-trace-of-each-go-test-binary). bpftrace stops no
# process, so the binary's status, signals, timeouts and timing are as they are untraced, and
# gotestsum, the retry and the jsonfile read the run as before. Before it starts the tracer, this
# script runs `go-test-trace.sh --preflight`, which fails the step naming sudo, cgroup v2, the pinned
# bpftrace or BTF where one is missing, so a runner without them runs no test untraced; after
# gotestsum it stops the tracer and fails the step where the tracer died or lost an event, so no run
# passes on a partial trace. GO_TEST_TRACE=off turns the trace off and nothing else: go-cpu-exec.py
# still goes behind the command's -exec program, as above. GO_TEST_TRACE=on turns the trace on. Either
# holds on any machine: a harness whose fixture repository is no checkout of this one, as
# go-test.test.sh's, sets off.
#
# It exits with the status of what it ran - gotestsum's, or under --race-memory race_memory.py's,
# which is gotestsum's where that failed, 2 where RACE_MEM_LIMIT_KB is no number of kB, else 1
# where the peak passed it - or with 1 where that is 0 and the jsonfile shows such a package, is
# missing or is no stream jq can read; with 1 where gotestsum is not on PATH or the trace's
# preflight fails, and 2 on a usage error.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
events=${GO_TEST_EVENTS_DIR:-${RUNNER_TEMP:-${TMPDIR:-/tmp}}/go-test-events}

# The tracer this script starts for the run, its scratch and the cgroups under it, and the retry's
# throwaway go directory, all torn down on exit. Declared before the cleanup trap, under set -u.
as_go="" tracer="" trace_parent="" tracer_scratch="" trace_stderr="" trace_fail=""

# stop_tracer: ends the run's bpftrace, reads its stderr for a lost-event count (which fails the run
# closed), prints how many lines the stream held, how many events the kernel filter dropped outside
# the checkout root and how many repeated reads it dropped, kills and removes the run's cgroups and
# the tracer's scratch. Idempotent.
stop_tracer() {
  if [ -n "$tracer" ]; then
    # Signal as root: the tracer runs under sudo, so a plain kill from this user cannot reach it,
    # and kill -0 on it can return EPERM on a live process (see start_tracer), so gating the kill on
    # kill -0 would skip it and leave bpftrace running. sudo kill of a tracer already gone is a
    # harmless no-op.
    sudo kill -INT "$tracer" 2>/dev/null || true
    wait "$tracer" 2>/dev/null || true
    if [ -n "$trace_stderr" ] && grep -qiE 'lost [0-9]+ events|total lost event count' "$trace_stderr" 2>/dev/null; then
      echo "::error::go-test.sh: the tracer (bpftrace) lost events, so a read may have gone unseen; the run fails closed ($(grep -iE 'lost' "$trace_stderr" | tr '\n' ' '))" >&2
      trace_fail=1
    fi
    tracer=""
  fi
  if [ -n "${trace_stream:-}" ] && [ -f "$trace_stream" ]; then
    held=$(wc -l <"$trace_stream" 2>/dev/null || echo 0)
    dropped=$(sed -n 's/^@dropped: \([0-9]*\).*/\1/p' "$trace_stream" | tail -n1)
    deduped=$(sed -n 's/^@deduped: \([0-9]*\).*/\1/p' "$trace_stream" | tail -n1)
    echo "go-test.sh: the tracer's stream held $held line(s); the kernel filter dropped ${dropped:-0} event(s) outside the checkout root and ${deduped:-0} repeated read(s) (go-test-trace.bt)" >&2
  fi
  if [ -n "$trace_parent" ] && [ -d "$trace_parent" ]; then
    for leaf in "$trace_parent"/*/; do
      [ -d "$leaf" ] || continue
      echo 1 | sudo tee "$leaf/cgroup.kill" >/dev/null 2>&1 || true
      sudo rmdir "$leaf" 2>/dev/null || true
    done
    sudo rmdir "$trace_parent" 2>/dev/null || true
    trace_parent=""
  fi
  [ -z "$tracer_scratch" ] || { rm -rf "$tracer_scratch"; tracer_scratch=""; }
}

cleanup() {
  stop_tracer
  [ -z "$as_go" ] || rm -rf "$as_go"
}
trap cleanup EXIT

# start_tracer: starts one bpftrace for the run under a parent cgroup of its own, waits for its ready
# line within 30 s, and exports the parent cgroup, the stream and the two marker paths for the
# wrapper of each test binary. Returns 1 naming the cause where it cannot start or is not ready.
start_tracer() {
  tracer_scratch=$(mktemp -d)
  trace_stream="$tracer_scratch/stream"
  trace_stderr="$tracer_scratch/stderr"
  : >"$trace_stream"
  : >"$trace_stderr"
  trace_marker="$tracer_scratch/marker"; : >"$trace_marker"
  trace_endmarker="$tracer_scratch/endmarker"; : >"$trace_endmarker"
  trace_parent="/sys/fs/cgroup/gotest-$$-$RANDOM"
  sudo mkdir "$trace_parent" 2>/dev/null || {
    echo "::error::go-test.sh: cannot make the run's parent cgroup $trace_parent; the trace needs cgroup v2 and sudo (go-test-trace.sh --preflight)" >&2
    trace_parent=""
    return 1
  }
  # The checkout root, which the tracer drops opens and stats outside of in the kernel, and its
  # inode and device, at which the tracer's dentry walk stops (both are compared, so a directory of
  # another filesystem that reuses the inode number is not taken for the root). A trailing slash
  # keeps a sibling directory whose name begins with the root's off the kept set. The device is
  # encoded as the kernel does s_dev, (major << 20) | minor, from stat's major and minor.
  local root rootino rootmajor rootminor rootdev
  root=$(cd "$here/../.." && pwd -P)
  rootino=$(stat -c %i "$root" 2>/dev/null) &&
    read -r rootmajor rootminor < <(stat -c '%Hd %Ld' "$root" 2>/dev/null) || {
    echo "::error::go-test.sh: cannot read the inode and device of the checkout root $root for the tracer's walk" >&2
    return 1
  }
  rootdev=$(( (rootmajor << 20) | rootminor ))
  sudo "$(type -P bpftrace)" -B line "$here/go-test-trace.bt" "$trace_marker" "$trace_endmarker" "$root/" "$rootino" "$rootdev" >"$trace_stream" 2>"$trace_stderr" &
  tracer=$!
  local i=0 state rc
  until grep -q 'go-test-trace.bt: ready' "$trace_stream" 2>/dev/null; do
    # The tracer's liveness, read from /proc rather than with kill -0. $tracer is the backgrounded
    # sudo, which runs bpftrace as root; once it has switched its real uid a kill -0 from this user
    # returns EPERM on it while it is alive, which reads as an exit and, under the load of several
    # tracers starting at once, failed a tracer that was only slow to print its ready line. A
    # process still running or sleeping is alive; one gone from /proc, or a zombie (exited, this
    # shell its parent, not yet reaped), is the real exit, whose status wait then records.
    state=$(cat "/proc/$tracer/stat" 2>/dev/null || true)
    state=${state#*) }
    if [ -z "$state" ] || [ "${state%% *}" = Z ]; then
      rc=0; wait "$tracer" 2>/dev/null || rc=$?
      echo "::error::go-test.sh: the tracer (bpftrace) exited ($rc) before it was ready: $(tr '\n' ' ' <"$trace_stderr")" >&2
      tracer=""
      return 1
    fi
    if [ "$i" -ge 300 ]; then
      echo "::error::go-test.sh: the tracer (bpftrace) was not ready within 30 s: $(tr '\n' ' ' <"$trace_stderr")" >&2
      return 1
    fi
    sleep 0.1
    i=$((i + 1))
  done
  export GO_TEST_TRACE_PARENT="$trace_parent" GO_TEST_TRACE_STREAM="$trace_stream" \
         GO_TEST_TRACE_MARKER="$trace_marker" GO_TEST_TRACE_ENDMARKER="$trace_endmarker"
}

# The go build and test flags that take a value as the next argument when written without `=`
# (`go help build`, `go help testflag`). Every other flag is a boolean, or written `-flag=value`.
GO_VALUE_FLAGS=" -asmflags -bench -benchtime -blockprofile -blockprofilerate -buildmode -compiler
  -count -covermode -coverpkg -coverprofile -cpu -cpuprofile -exec -fuzz -fuzzcachedir
  -fuzzminimizetime -fuzztime -gccgoflags -gcflags -installsuffix -ldflags -list -memprofile
  -memprofilerate -mod -modfile -mutexprofile -mutexprofilefraction -o -outputdir -overlay -p
  -parallel -pgo -pkgdir -run -shuffle -skip -tags -timeout -toolexec -trace -vet "
GO_VALUE_FLAGS=${GO_VALUE_FLAGS//$'\n'/ }

usage() {
  echo "go-test.sh: $1 (usage: go-test.sh [--race-memory] go [-C DIR] test [GO TEST ARGUMENT]...)" >&2
  exit 2
}

# goflags_exec: the -exec value GOFLAGS gives go test, which a command-line -exec replaces: the
# text after the `=` of its last `-exec=` or `--exec=` word, GOFLAGS split into words as go splits
# it (cmd/go/internal/base.InitGOFLAGS, through cmd/internal/quoted.Split): at spaces, tabs, CRs
# and newlines, a word that opens with a quote running to the next same quote, which neither word
# keeps. Status 1 where no word is one, or a quote is not closed, where go refuses GOFLAGS itself.
goflags_exec() {
  local rest=${GOFLAGS:-} blank=$' \t\r\n' word quote value="" found=false
  while rest=${rest#"${rest%%[!$blank]*}"} && [ -n "$rest" ]; do
    quote=${rest:0:1}
    if [ "$quote" = "'" ] || [ "$quote" = '"' ]; then
      rest=${rest:1}
      [[ "$rest" == *"$quote"* ]] || return 1
      word=${rest%%"$quote"*}
      rest=${rest#*"$quote"}
    else
      word=${rest%%[$blank]*}
      rest=${rest:${#word}}
    fi
    case "$word" in -exec=* | --exec=*) value=${word#*=} found=true ;; esac
  done
  [ "$found" = true ] && printf '%s' "$value"
}

# go-test.sh --as-go GO ARGUMENT...: the go gotestsum runs where the retry is on (the header says
# why). jq reads each go test event in turn: a test is begun at its run and ended at its pass, fail
# or skip, and a package's first output line that starts with `TestMain check failed: ` is kept.
# At its package's fail, where no output line of the package started with `panic: `, which stops
# gotestsum's rerun itself, jq names the tests still begun, or else, where a test of it failed, the
# line kept.
if [ "${1:-}" = --as-go ]; then
  [ $# -ge 2 ] || usage "--as-go names no go"
  go=$2
  shift 2
  [ "${1:-}" = test ] || exec "$go" "$@"
  # shellcheck disable=SC2016 # $e is jq's variable, not the shell's
  stopped='foreach (inputs | fromjson? | objects | select(.Package != null)) as $e ({};
      ($e.Output // "") as $line
      | if ($line | startswith("panic: ")) then .[$e.Package].panicked = true
        elif ($line | startswith("TestMain check failed: ")) then
          if .[$e.Package].check == null then .[$e.Package].check = ($line | rtrimstr("\n")) else . end
        elif $e.Test == null then .
        elif $e.Action == "run" then .[$e.Package].running[$e.Test] = true
        elif $e.Action == "fail" then .[$e.Package].failed = true | del(.[$e.Package].running[$e.Test])
        elif $e.Action == "pass" or $e.Action == "skip" then del(.[$e.Package].running[$e.Test])
        else . end;
    select($e.Test == null and $e.Action == "fail") | .[$e.Package] | select(.panicked | not)
    | if (.running // {} | length) > 0 then
        "::error::go-test.sh: the test binary of \($e.Package) ended with no result for \(.running | keys | join(", ")), begun and not ended: an os.Exit, a log.Fatal or a kill inside a test ends the binary before the tests after it run, and a rerun of that test alone would not run them either, so no test runs again"
      elif .failed and .check != null then
        "::error::go-test.sh: \($e.Package) failed a test and printed \"\(.check)\": a TestMain check failed after the tests, and a rerun of the failed tests alone would run it without the tests it judged, so no test runs again"
      else empty end)'
  exec "$go" "$@" > >(tee >(jq -n -R -r --unbuffered "$stopped" >&2))
fi

race_memory=false
while [ $# -gt 0 ]; do
  case "$1" in
    --race-memory) race_memory=true; shift ;;
    go) break ;;
    *) usage "unknown argument $1 before the go command" ;;
  esac
done
[ "${1:-}" = go ] || usage "no go command is given"
shift
dir=""
if [ "${1:-}" = -C ]; then
  [ -n "${2:-}" ] || usage "go -C names no directory"
  dir=$2
  shift 2
fi
[ "${1:-}" = test ] || usage "the command is go ${1:-}, not go test"
shift

packages=()
flags=()
exec_at=""
while [ $# -gt 0 ]; do
  word=$1
  shift
  case "$word" in
    -args | --args)
      flags+=("$word" "$@")
      break
      ;;
    -v | -v=* | --v | --v=* | -test.v | -test.v=* | --test.v | --test.v=*)
      usage "$word takes test2json's framing away: gotestsum's go test -json already runs the test binary verbose"
      ;;
    -json | -json=* | --json | --json=*)
      usage "$word is gotestsum's to pass"
      ;;
    -*=*)
      flags+=("$word")
      case "$word" in -exec=* | --exec=*) exec_at=$((${#flags[@]} - 1)) ;; esac
      ;;
    -*)
      flags+=("$word")
      if [[ "$GO_VALUE_FLAGS" == *" -${word#"${word%%[!-]*}"} "* ]]; then
        [ $# -gt 0 ] || usage "$word takes a value"
        flags+=("$1")
        case "$word" in -exec | --exec) exec_at=$((${#flags[@]} - 1)) ;; esac
        shift
      fi
      ;;
    *) packages+=("$word") ;;
  esac
done
[ "${#packages[@]}" -gt 0 ] || usage "the go test command names no package"

# Compose only this repository's CPU recorder; other executors keep go's override rule.
if [ -n "$exec_at" ] && inherited=$(goflags_exec); then
  case "$inherited" in
    "$here/go-cpu-exec.py" | "'$here/go-cpu-exec.py'" | "\"$here/go-cpu-exec.py\"")
      flags[exec_at]+=" $inherited"
      ;;
  esac
fi

retry=false
case "${GO_TEST_RETRY:-}" in
  "") [ "${GITHUB_EVENT_NAME:-}" = merge_group ] && retry=true ;;
  on) retry=true ;;
  off) ;;
  *) usage "GO_TEST_RETRY is \"$GO_TEST_RETRY\": on, off, or unset for on in a merge group alone" ;;
esac

trace=false
case "${GO_TEST_TRACE:-}" in
  "") [ "${GITHUB_ACTIONS:-}" = true ] && trace=true ;;
  on) trace=true ;;
  off) ;;
  *) usage "GO_TEST_TRACE is \"$GO_TEST_TRACE\": on, off, or unset for on under GitHub Actions alone" ;;
esac
if [ "$trace" = true ]; then
  "$here/go-test-trace.sh" --preflight || exit 1
  # go splits -exec's value at blanks outside quotes (cmd/internal/quoted.Split), and keeps what
  # a quote holds as it stands.
  wrapper="'$here/go-test-trace.sh'"
  if [ -n "$exec_at" ]; then
    if [[ "${flags[$exec_at]}" == -*=* ]]; then
      flags[exec_at]="${flags[$exec_at]%%=*}=$wrapper ${flags[$exec_at]#*=}"
    else
      flags[exec_at]="$wrapper ${flags[$exec_at]}"
    fi
  elif inherited=$(goflags_exec); then
    flags=(-exec "$wrapper $inherited" "${flags[@]}")
  else
    flags=(-exec "$wrapper" "${flags[@]}")
  fi
fi

command -v gotestsum >/dev/null 2>&1 ||
  { echo "::error::go-test.sh: gotestsum is not on PATH; .github/actions/install-gotestsum installs the version .github/ci-tools.yaml pins" >&2; exit 1; }

if [ -n "${GO_TEST_JSONFILE:-}" ]; then
  jsonfile=$GO_TEST_JSONFILE
  [[ "$jsonfile" == *.jsonl ]] || usage "GO_TEST_JSONFILE is \"$jsonfile\", not a path ending in .jsonl"
  mkdir -p "$(dirname "$jsonfile")"
  # A file an earlier run left under this name is no part of this run.
  rm -f "$jsonfile"
else
  mkdir -p "$events"
  # The pool entry's name or the job's, as the header says. Created here, empty, with noclobber,
  # which fails where the file exists: a run beside this one that creates the same name first
  # leaves this one the next number. A create that fails while no file holds the name (a
  # directory this run cannot write) ends the run here.
  if [[ ${HARNESS_POOL_NAME:-} =~ ^[A-Za-z0-9._-]+$ ]]; then
    stem=$HARNESS_POOL_NAME n=0
    jsonfile="$events/$stem.jsonl"
  else
    stem=${GITHUB_JOB:-go-test} n=1
    jsonfile="$events/$stem-$n.jsonl"
  fi
  until (set -C; : > "$jsonfile") 2>/dev/null; do
    [ -e "$jsonfile" ] ||
      { echo "::error::go-test.sh: cannot create $jsonfile" >&2; exit 1; }
    n=$((n + 1))
    jsonfile="$events/$stem-$n.jsonl"
  done
fi
rerun_report="${jsonfile%.jsonl}.rerun-fails.txt"
rm -f "$rerun_report"
if [ "$trace" = true ]; then
  # The records of the wrapper beside the jsonfile, in the directory the job's artifact uploads.
  export GO_TEST_READS_DIR
  GO_TEST_READS_DIR="$(dirname "$jsonfile")/reads"
  echo "go-test.sh: each test binary runs under .github/scripts/go-test-trace.sh, which records what it reads of the repository under $GO_TEST_READS_DIR (GO_TEST_TRACE=${GO_TEST_TRACE:-}, GITHUB_ACTIONS=${GITHUB_ACTIONS:-})"
fi

retry_flags=()
state=off
path=$PATH
if [ "$retry" = true ]; then
  retry_flags=(--rerun-fails=1 --rerun-fails-run-root-test --rerun-fails-abort-on-data-race --rerun-fails-report "$rerun_report")
  state=on
  # gotestsum's go, a directory of its own first on gotestsum's PATH: it runs this script's
  # --as-go under the caller's PATH, which runs the go found here.
  real_go=$(command -v go) ||
    { echo "::error::go-test.sh: go is not on PATH" >&2; exit 1; }
  as_go=$(mktemp -d)
  # shellcheck disable=SC2016 # "$@" is the arguments gotestsum gives that go, expanded there
  printf '#!/usr/bin/env bash\nPATH=%q exec %q --as-go %q "$@"\n' "$PATH" "$here/${BASH_SOURCE[0]##*/}" "$real_go" >"$as_go/go"
  chmod +x "$as_go/go"
  path="$as_go:$PATH"
fi
why="the retry is $state (GITHUB_EVENT_NAME=${GITHUB_EVENT_NAME:-}, GO_TEST_RETRY=${GO_TEST_RETRY:-})"
command=(gotestsum --format standard-verbose --jsonfile "$jsonfile" "${retry_flags[@]}" --packages "${packages[*]}" -- "${flags[@]}")
[ "$race_memory" = false ] || command=("$here/race_memory.py" "${command[@]}")
echo "go-test.sh: $why${dir:+, from $dir}: ${command[*]}"
if [ "$trace" = true ]; then
  start_tracer || { echo "::error::go-test.sh: the tracer did not start, so no test runs traced; the step fails" >&2; exit 1; }
fi

ran=0
if [ -n "$dir" ]; then
  (cd "$dir" && PATH=$path "${command[@]}") || ran=$?
else
  PATH=$path "${command[@]}" || ran=$?
fi
status=$ran
if [ "$trace" = true ]; then
  stop_tracer
  [ -z "$trace_fail" ] || { [ "$status" -ne 0 ] || status=1; }
fi

if [ ! -s "$jsonfile" ]; then
  echo "::error::go-test.sh: gotestsum wrote no jsonfile at $jsonfile (exit $ran), so no attempt of any package can be read" >&2
  [ "$status" -ne 0 ] || status=1
  exit "$status"
fi
lone=$(jq -n -r -L "$here" 'include "go-test"; no_test_failures(inputs) | "\(.package) \(.attempt)"' "$jsonfile") || {
  echo "::error::go-test.sh: $jsonfile is not a go test -json stream jq can read" >&2
  [ "$status" -ne 0 ] || status=1
  exit "$status"
}
while read -r package attempt; do
  [ -n "$package" ] || continue
  echo "::error::go-test.sh: $package failed in attempt $attempt with no test failing: a TestMain check after its tests passed, or a wrapper's own exit; a rerun runs no test of it, so it fails this step whatever a later attempt did" >&2
  [ "$status" -ne 0 ] || status=1
done <<<"$lone"
reported=""
[ ! -e "$rerun_report" ] || reported="; the rerun report is $rerun_report"
echo "go-test.sh: $(basename "${command[0]}") exited $ran, this step exits $status; the jsonfile is $jsonfile$reported"
exit "$status"
