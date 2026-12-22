#!/usr/bin/env bash
# One fixed nativeclock scenario (tools/moves/README.md, "Native clock build"). No command or ref input.
# --record is used only by the private PATH shims below: preserve each child's complete streams
# and status, including the tools the real CLI starts. Both stream writers must complete and
# report success before the call can succeed. No environment or process listing is printed.
set -euo pipefail

if [ "${1:-}" = --record ]; then
  shift
  tool=${1:?missing recorded tool}
  shift
  case "$tool" in git|go|bazel|buildozer|buildifier|legion-carry|native-go|sha256sum) ;; *) exit 2 ;; esac
  real=$(cat "${CARRY_NATIVE_CLOCK_TOOLS:?}/$tool")
  command_dir=$(mktemp -d "${CARRY_NATIVE_CLOCK_OUTPUTS:?}/commands/$tool.XXXXXX")
  args=("$@")
  if [ "$tool" = bazel ]; then
    args=("--bazelrc=${CARRY_NATIVE_CLOCK_POLICY:?}" "${args[@]}")
  fi
  jq -n --arg cwd "$PWD" --arg started "$(date -u +%FT%TZ)" \
    '{cwd: $cwd, started: $started, argv: $ARGS.positional,
      policy: {GOMAXPROCS: env.GOMAXPROCS, GOFLAGS: env.GOFLAGS, GOTOOLCHAIN: env.GOTOOLCHAIN,
        GOWORK: env.GOWORK, GOENV: env.GOENV, GOPROXY: env.GOPROXY, GOSUMDB: env.GOSUMDB,
        GOROOT: env.GOROOT, GOCACHE: env.GOCACHE, GOMODCACHE: env.GOMODCACHE,
        HOME: env.HOME, BAZELISK_HOME: env.BAZELISK_HOME}}' \
    --args -- "$real" "${args[@]}" > "$command_dir/command.json" || exit 125
  mkfifo "$command_dir/stdout.pipe" "$command_dir/stderr.pipe" || exit 125
  tee "$command_dir/stdout" < "$command_dir/stdout.pipe" &
  stdout_pid=$!
  tee "$command_dir/stderr" < "$command_dir/stderr.pipe" >&2 &
  stderr_pid=$!
  status=0
  "$real" "${args[@]}" > "$command_dir/stdout.pipe" 2> "$command_dir/stderr.pipe" || status=$?
  stdout_status=0
  stderr_status=0
  wait "$stdout_pid" || stdout_status=$?
  wait "$stderr_pid" || stderr_status=$?
  # Keep receipt failures distinct from the missing-fixture control's expected test exit 1.
  printf '%s\n' "$status" > "$command_dir/exit" || exit 125
  printf '%s\n' "$stdout_status" > "$command_dir/stdout.exit" || exit 125
  printf '%s\n' "$stderr_status" > "$command_dir/stderr.exit" || exit 125
  date -u +%FT%TZ > "$command_dir/finished" || exit 125
  rm -- "$command_dir/stdout.pipe" "$command_dir/stderr.pipe" || exit 125
  if [ "$stdout_status" -ne 0 ] || [ "$stderr_status" -ne 0 ]; then
    echo "native clock could not retain complete child streams: $command_dir" >&2
    exit 125
  fi
  exit "$status"
fi

[ "$#" -eq 0 ] || { echo 'prove-carry-native-clock.sh takes no arguments' >&2; exit 2; }
: "${TEST_UNDECLARED_OUTPUTS_DIR:?set TEST_UNDECLARED_OUTPUTS_DIR to the evidence directory}"
: "${TMPDIR:?set TMPDIR to runner scratch}"
: "${HOME:?preserve the runner HOME and its native Bazel caches}"
: "${BAZELISK_HOME:?native clock requires BAZELISK_HOME, the Bazelisk launcher cache}"
: "${TEST_SRCDIR:?run it as the Bazel test //tools/moves/cmd/legion-carry:native_clock_test, whose runfiles hold the source it builds}"
: "${TEST_TARGET:?run it as the Bazel test whose runfiles hold the source it builds}"
# The target's deadline (bazel/sh/deadline.sh) stops the whole run at LEGION_DEADLINE_END; the
# script ends its own work 60 seconds before it, to keep its events and receipts.
[[ ${LEGION_DEADLINE_END:-} =~ ^[1-9][0-9]*$ ]] || { echo 'native clock requires LEGION_DEADLINE_END, the end of its target deadline in epoch seconds' >&2; exit 2; }
deadline=$LEGION_DEADLINE_END
# time_left <step> <seconds>: fail by name unless <seconds> still fit before <step>, and leave the
# seconds that fit in $left.
time_left() {
  left=$((deadline - $(date +%s) - 60))
  [ "$left" -ge "$2" ] || {
    echo "native clock requires remaining job budget before $1: ${left}s left before the fixed deadline after the 60s evidence margin, $2s needed" >&2
    exit 1
  }
}

# bounded <step> <command>...: run one setup command that fetches or compiles in the time left,
# and name the step when that time runs out. timeout signals its whole process group, so the
# recorder's stream writers and the real tool stop with it.
bounded() {
  local step=$1 status=0
  shift
  time_left "$step" 1
  timeout -k 5 "$left" "$@" || status=$?
  if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
    echo "native clock requires remaining job budget: $step did not finish in the ${left}s left before the fixed deadline after the 60s evidence margin" >&2
    exit 1
  fi
  return "$status"
}

time_left setup 1
for tool in git go bazel jq sha256sum tee mkfifo setsid ps awk timeout; do
  command -v "$tool" >/dev/null || { echo "native clock requires $tool on PATH" >&2; exit 2; }
done

self=$(readlink -f "$0")
export CARRY_NATIVE_CLOCK_OUTPUTS="$TEST_UNDECLARED_OUTPUTS_DIR/native-clock"
mkdir "$CARRY_NATIVE_CLOCK_OUTPUTS"
mkdir "$CARRY_NATIVE_CLOCK_OUTPUTS/commands"
scratch=$(mktemp -d "$TMPDIR/carry-native-clock.XXXXXX")
scenario=
# Go's timeout can end the test before its synchronous cleanup finishes. Stop and wait for
# its process-group writers and nested Bazel servers, whose separate sessions name scratch.
writers() {
  ps -e -o pid= -o pgid= -o stat= -o args= |
    SCRATCH="$scratch/" SCENARIO="$scenario" awk '
      $3 !~ /^Z/ && (($2 == ENVIRON["SCENARIO"] && ENVIRON["SCENARIO"] != "") || index($0, ENVIRON["SCRATCH"]) > 0) { print $1 }' || {
    echo 'native clock cleanup could not list writers' >&2
    return 1
  }
}

stop_writers() {
  local pids signal grace deadline
  pids=$(writers) || return 1
  for signal in TERM KILL; do
    [ -n "$pids" ] || return 0
    # PIDs come only from ps; re-listing decides whether they stopped, including already-gone PIDs.
    # shellcheck disable=SC2086
    kill -s "$signal" $pids 2>/dev/null || true
    # Each wait is bounded by elapsed time, not by a count of listings, which take time of their
    # own: 10s after TERM, 5s after KILL. SECONDS counts whole seconds, so a wait can end up to
    # one second early, and the listing running at the deadline still finishes.
    grace=10
    [ "$signal" = TERM ] || grace=5
    deadline=$((SECONDS + grace))
    while [ "$SECONDS" -lt "$deadline" ]; do
      sleep 0.1
      pids=$(writers) || return 1
      [ -n "$pids" ] || return 0
    done
  done
  echo "native clock cleanup: writers still running after SIGKILL: $pids" >&2
  return 1
}

cleanup() {
  local status=$?
  # At the deadline, deadline.sh's timeout sends TERM to this process group, then KILL 30 seconds
  # later. Ignored here, and in each command cleanup starts, the TERM cannot cut the removal short.
  trap '' TERM INT HUP
  if ! stop_writers; then
    echo "native clock cleanup kept $scratch: could not confirm all writers stopped" >&2
    [ "$status" -ne 0 ] || status=1
  elif ! rm -rf -- "$scratch"; then
    echo "native clock cleanup could not remove $scratch" >&2
    [ "$status" -ne 0 ] || status=1
  fi
  exit "$status"
}
trap cleanup EXIT
# Bash runs the EXIT trap for a fatal signal with $? at 0, so each signal exits with its own
# status first, and cleanup keeps it.
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir "$scratch/bin" "$scratch/real-tools" "$scratch/wrappers" "$scratch/source" "$scratch/tmp" "$scratch/bazel"
export CARRY_NATIVE_CLOCK_TOOLS="$scratch/real-tools"
export CARRY_NATIVE_CLOCK_POLICY="$scratch/native.bazelrc"
export CARRY_NATIVE_CLOCK_RECORDER="$scratch/wrappers/legion-carry"
# Every nested Bazel keeps its output root, install base included, in this scratch, so cleanup's
# rm -rf removes it on any exit; TestNativeClockBuild refuses an output base outside it.
export CARRY_NATIVE_CLOCK_OUTPUT_ROOT="$scratch/bazel"
# Measurement branch only: CLOCK_CPU sets the local CPUs, CLOCK_DISK_CACHE a nested disk cache,
# CLOCK_HOST_MODCACHE makes go_repository use the host module cache, and CLOCK_GOPROXY serves the
# Go modules from a local file proxy with Bazel's downloader off.
cpu=${CLOCK_CPU:-2}
{
  printf 'startup --output_user_root=%s\nbuild --local_resources=cpu=%s\n' "$CARRY_NATIVE_CLOCK_OUTPUT_ROOT" "$cpu"
  [ -z "${CLOCK_DISK_CACHE:-}" ] || printf 'build --disk_cache=%s\n' "$CLOCK_DISK_CACHE"
  [ -z "${CLOCK_HOST_MODCACHE:-}" ] || printf 'common --repo_env=GO_REPOSITORY_USE_HOST_MODCACHE=1\n'
  [ -z "${CLOCK_GOPROXY:-}" ] || printf 'common --repo_env=GOPROXY=%s\ncommon --repo_env=GOSUMDB=off\ncommon --repository_disable_download\n' "$CLOCK_GOPROXY"
} > "$CARRY_NATIVE_CLOCK_POLICY"
cp "$CARRY_NATIVE_CLOCK_POLICY" "$CARRY_NATIVE_CLOCK_OUTPUTS/native.bazelrc"
cp "$self" "$CARRY_NATIVE_CLOCK_OUTPUTS/setup.sh"
# The runner's HOME remains intact. The scenario requires its repository-cache configuration and
# publishes only that file's hash and that one line, never the whole file (which could hold
# authentication options) or the process environment.
export GOWORK=off GOTOOLCHAIN=local GOENV=off GOMAXPROCS=$cpu GOFLAGS=-p=$cpu
for name in GOMAXPROCS GOFLAGS GOTOOLCHAIN GOWORK GOENV; do
  printf '%s=%s\n' "$name" "${!name}"
done > "$CARRY_NATIVE_CLOCK_OUTPUTS/compile-policy.txt"
if [ -n "${CLOCK_GOPROXY:-}" ]; then
  export GOPROXY=$CLOCK_GOPROXY GOSUMDB=off
else
  export GOPROXY='https://proxy.golang.org|direct' GOSUMDB=sum.golang.org
fi
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
export TMPDIR="$scratch/tmp"
# The outer checkout's verified backend digest must not constrain another graph's Bazel pin.
unset GOTMPDIR BAZELISK_VERIFY_SHA256
for tool in git go bazel sha256sum; do
  command -v "$tool" > "$scratch/real-tools/$tool"
done
for tool in git go bazel buildozer buildifier legion-carry native-go sha256sum; do
  # These fixed PATH shims are receipt glue, not a second implementation of the scenario.
  printf '#!/usr/bin/env bash\nexec bash %q --record %q "$@"\n' "$self" "$tool" > "$scratch/wrappers/$tool"
  chmod +x "$scratch/wrappers/$tool"
done
export PATH="$scratch/wrappers:$PATH"

# The source is this test's runfiles: the tools module, and the Envoy go.mod that tools/go.mod's
# replace makes Go read to load the graph. Building what the test declares is what lets a change
# to any of it reach the test through Bazel's graph.
runfiles=$TEST_SRCDIR/_main
cp -RL "$runfiles/tools" "$scratch/source/tools"
# Bazel also links the test's own executable into its runfiles, at its label's path.
own=${TEST_TARGET#//}
rm -- "$scratch/source/${own/://}"
mkdir -p "$scratch/source/packages/envoy"
cp -L "$runfiles/packages/envoy/go.mod" "$scratch/source/packages/envoy/go.mod"
git -C "$scratch/source" init -q
git -C "$scratch/source" add -A
# Git's object ids of the copied tools tree and Envoy go.mod, the bytes this run builds: where a
# job's checkout holds a commit unedited, they equal <commit>:tools and <commit>:packages/envoy/go.mod.
source_tree=$(git -C "$scratch/source" write-tree)
git -C "$scratch/source" rev-parse "$source_tree:tools" "$source_tree:packages/envoy/go.mod" > "$CARRY_NATIVE_CLOCK_OUTPUTS/carry-source.txt"
# The scenario runs as it runs by hand, outside a Bazel test: with TEST_SRCDIR set, testrepo builds
# no legion-carry and wants the binary of a go_test's data.
unset "${!TEST_@}" "${!RUNFILES_@}" "${!GTEST_@}" TESTBRIDGE_TEST_ONLY XML_OUTPUT_FILE JAVA_RUNFILES PYTHON_RUNFILES
go version > "$CARRY_NATIVE_CLOCK_OUTPUTS/go-version.txt"
go env -json GOVERSION GOROOT GOTOOLCHAIN GOOS GOARCH GOFLAGS GOWORK GOPROXY GOSUMDB GOCACHE GOMODCACHE GOPATH \
  > "$CARRY_NATIVE_CLOCK_OUTPUTS/go-policy.json"
# Only the launcher is the job's: it selects the native backend from the frozen fixture's own
# .bazelversion, which the scenario records (native-bazel.txt) and requires.
sha256sum "$(go env GOROOT)/bin/go" "$(cat "$scratch/real-tools/bazel")" \
  > "$CARRY_NATIVE_CLOCK_OUTPUTS/launcher-sdk.sha256"
cp "$scratch/source/tools/go.mod" "$CARRY_NATIVE_CLOCK_OUTPUTS/carry-tools.go.mod"
cp "$scratch/source/tools/go.sum" "$CARRY_NATIVE_CLOCK_OUTPUTS/carry-tools.go.sum"
bounded 'the module download' go -C "$scratch/source/tools" mod download
bounded 'the buildozer and buildifier build' env GOPROXY=off GOSUMDB=off go -C "$scratch/source/tools" build -o "$scratch/bin/" tool
for tool in buildozer buildifier; do
  printf '%s\n' "$scratch/bin/$tool" > "$scratch/real-tools/$tool"
  go version -m "$scratch/bin/$tool" > "$CARRY_NATIVE_CLOCK_OUTPUTS/$tool.buildinfo"
  sha256sum "$scratch/bin/$tool" > "$CARRY_NATIVE_CLOCK_OUTPUTS/$tool.sha256"
done
package=github.com/sjawhar/legion/tools/moves/cmd/legion-carry
test_dir="$scratch/source/tools/moves/cmd/legion-carry"
(cd "$test_dir" && bounded 'the nativeclock test compile' go test -tags=nativeclock -c -o "$scratch/carry-native.test" .)
go version -m "$scratch/carry-native.test" > "$CARRY_NATIVE_CLOCK_OUTPUTS/test.buildinfo"
sha256sum "$scratch/carry-native.test" > "$CARRY_NATIVE_CLOCK_OUTPUTS/test.sha256"
test_args=(-test.v=test2json '-test.run=^TestNativeClockBuild$' -test.count=1)
export LEGION_TEST_BAZEL_GRAPH=https://github.com/cybermonklabs/legion.git
controls="$CARRY_NATIVE_CLOCK_OUTPUTS/controls"
mkdir "$controls" "$scratch/controls" "$scratch/controls/home"

# control_path <tool>: a PATH that holds every native program but <tool>, and the programs the
# recorder runs. The control proves its own premise before it runs.
control_path() {
  local missing=$1 dir="$scratch/controls/without-$1" tool path
  mkdir "$dir"
  for tool in git go bazel buildozer buildifier; do
    [ "$tool" = "$missing" ] || cp "$scratch/wrappers/$tool" "$dir/$tool"
  done
  path="$dir:/usr/bin:/bin"
  for tool in git go bazel buildozer buildifier bash env jq mktemp date cat tee mkfifo rm; do
    if [ "$tool" = "$missing" ]; then
      if (PATH=$path && command -v "$tool" >/dev/null); then
        echo "native clock control: $tool is still on $path" >&2
        exit 1
      fi
    elif ! (PATH=$path && command -v "$tool" >/dev/null); then
      echo "native clock control: $tool is not on $path" >&2
      exit 1
    fi
  done
  printf '%s' "$path"
}

# control <name> <message> <assignment>...: one quick missing-input case. The compiled scenario
# runs with the assignments, which take away exactly one required prerequisite and leave every
# other one in place, and must fail before any build naming that prerequisite and no other.
# A pass, a skip, a launch or setup failure, or another named prerequisite does not stand in.
control() {
  local name=$1 expected=$2 status=0
  shift 2
  # Each control runs under its own one-minute Go timeout.
  time_left "the $name control" 60
  (cd "$test_dir" && env "$@" go tool test2json -p "$package" -t \
    "$scratch/carry-native.test" "${test_args[@]}" -test.timeout=1m) \
    > "$controls/$name.jsonl" 2> "$controls/$name.stderr" || status=$?
  printf '%s\n' "$status" > "$controls/$name.exit"
  if [ "$status" -ne 1 ] || ! jq -se --arg expected "$expected" '
    ([.[] | select(.Action == "run") | .Test] == ["TestNativeClockBuild"]) and
    ([.[] | select(.Test != null and (.Action == "pass" or .Action == "fail" or .Action == "skip")) |
      {test: .Test, action: .Action}] == [{test: "TestNativeClockBuild", action: "fail"}]) and
    ([.[] | select(.Test == null and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | .Action] == ["fail"]) and
    ([.[] | select(.Output != null) | .Output | select(contains("native clock requires "))] as $named |
      ($named | length) == 1 and ($named[0] | contains($expected)))
    ' "$controls/$name.jsonl" > "$controls/$name.accepted.json"; then
    echo "native clock control without $name did not fail naming that prerequisite alone (exit $status); it named:" >&2
    jq -r 'select(.Output != null) | .Output | select(contains("native clock requires "))' "$controls/$name.jsonl" >&2 || true
    exit 1
  fi
}

for tool in buildozer buildifier bazel; do
  path=$(control_path "$tool")
  control "$tool" "native clock requires $tool on PATH" "PATH=$path"
done
control fixture-source 'native clock requires LEGION_TEST_BAZEL_GRAPH: fixture source is not set' LEGION_TEST_BAZEL_GRAPH=
control cache-configuration 'native clock requires cache configuration: ' "HOME=$scratch/controls/home"
# Native Go events must prove the one named scenario executed, rather than accepting a
# successful package build, an empty selection or a prerequisite skip. Its Go timeout is what is
# left before the deadline, less 60 seconds for events and receipts.
budget=$((deadline - $(date +%s) - 60))
[ "$budget" -gt 0 ] || { echo 'native clock requires remaining target budget: setup and controls left no positive Go timeout after the 60s evidence margin' >&2; exit 1; }
status=0
# A background subshell is not a process-group leader in this non-interactive shell:
# setsid runs in place, so the waited PID is also the scenario's process-group ID.
(cd "$test_dir" && exec setsid go tool test2json -p "$package" -t \
  "$scratch/carry-native.test" "${test_args[@]}" "-test.timeout=${budget}s") \
  > "$CARRY_NATIVE_CLOCK_OUTPUTS/native-events.jsonl" 2> "$CARRY_NATIVE_CLOCK_OUTPUTS/native-events.stderr" &
scenario=$!
wait "$scenario" || status=$?
printf '%s\n' "$status" > "$CARRY_NATIVE_CLOCK_OUTPUTS/native-events.exit"
if [ "$status" -ne 0 ] || ! jq -se '
  ([.[] | select(.Action == "run") | .Test] == ["TestNativeClockBuild"]) and
  ([.[] | select(.Test != null and (.Action == "pass" or .Action == "fail" or .Action == "skip")) |
    {test: .Test, action: .Action}] == [{test: "TestNativeClockBuild", action: "pass"}]) and
  ([.[] | select(.Test == null and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | .Action] == ["pass"])
  ' "$CARRY_NATIVE_CLOCK_OUTPUTS/native-events.jsonl" > "$CARRY_NATIVE_CLOCK_OUTPUTS/events-accepted.json"; then
  echo 'native clock failed: inspect native-clock/native-events.* and commands/ in undeclared outputs' >&2
  exit 1
fi
git -C "$scratch/source" add -A
[ "$(git -C "$scratch/source" write-tree)" = "$source_tree" ] || { echo 'native clock failed: the scenario changed the source it built' >&2; exit 1; }
echo 'native clock: TestNativeClockBuild passed; child receipts are in native-clock/'
