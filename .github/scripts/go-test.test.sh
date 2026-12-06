#!/usr/bin/env bash
# Tests for `go-test.sh`, the script every Go test step of a job ci-ok needs runs its go test
# command through: gotestsum with the standard-verbose format and a jsonfile, the go test
# command's packages split from its flags, one run of go test on every event, and the read of the
# jsonfile after gotestsum ends. Each case runs the real gotestsum and go over the fixture module
# .github/scripts/testdata/go-test/ (a go.mod of its own, so no module of this repository builds
# it), copied with go-test.sh, go-test.jq, race_memory.py, database-skips.sh and backend-count.sh
# into a repository laid out as this one is, under a temporary directory. A fixture that fails
# once keeps its count of attempts in a file under a directory this harness makes fresh for each
# case (testdata/go-test/state).
#
# The cases: a test that fails once fails its step in a merge group as on a pull request, which a
# copy that reruns a failed test in a merge group passes; a data race, a -timeout panic, a test
# that exits the test binary, a build failure, a line on go test's own standard error (and the
# compiler's -gcflags=-m output, which is none), the cleanup detector's GODEBUG on the test binary
# alone (-exec 'env GODEBUG=…', which prints none) against on the go command (which prints many),
# both -exec forms beside GOFLAGS' CPU recorder with the trace off, a test database-skips.sh runs
# and one backend-count.sh runs that each fail once, a TestMain that fails the package with no
# test failing, a TestMain check that fails after its tests and prints the
# `TestMain check failed: ` line beside a test that fails once, and race_memory.py over its limit
# with every test passing. Beside each, where a part of the script decides it, a copy of the
# script with that part changed runs the same case and must fail it.
# Then pooled go tests name each jsonfile after its pool entry, which a copy deaf to it does not.
# Then the split of the command's words: a flag's value is no package, `go -C <dir>` runs from
# that directory, and what the script refuses.
# Then the trace (GO_TEST_TRACE=on; every other case runs with it off, as a harness whose fixture
# repository is no checkout of this one does): the test that fails once, the step's own -exec
# program, GOFLAGS' -exec program (go-cpu-exec.py, as envoy-go's jobs name it there), both together,
# and the -timeout panic, each run under go-test-trace.sh, read by gotestsum and the jsonfile as
# they read it untraced, each run leaving a finished record of its own.
# Copies that drop the CPU recorder or put it before env show the missing or misclassified rows.
# The fixture repository is a git repository for these, since the wrapper's reader lists its
# tracked files, and holds go-test-trace.sh, go-cpu-exec.py and the engine module whose
# reads-parse mode reads the trace.
#
# Needs go (with cgo, for the -race case), gotestsum, jq, python3 and git, and fails naming any that
# is missing. The traced cases need the real tracer too (sudo, cgroup v2, the pinned bpftrace and
# BTF) and run only where it is; CI runs them in ci.yaml's test job, which installs the pinned
# bpftrace (.github/actions/install-bpftrace). Run from anywhere:
# .github/scripts/go-test.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

missing=()
for tool in go gotestsum jq python3 git; do
  command -v "$tool" >/dev/null 2>&1 || missing+=("$tool")
done
if [ "${#missing[@]}" -gt 0 ]; then
  check "go, gotestsum, jq, python3 and git are on PATH; missing: ${missing[*]}" false
  summary "go-test.sh"
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The repository the cases run in: the scripts under test where this one keeps them, and the
# fixture module where packages/envoy is, which is where database-skips.sh and backend-count.sh
# run their packages from.
repo="$work/repo"
module="$repo/packages/envoy"
mkdir -p "$repo/.github/scripts" "$module/scripts"
cp "$script_dir/go-test.sh" "$script_dir/go-test.jq" "$script_dir/race_memory.py" "$script_dir/go-test-trace.sh" \
  "$script_dir/go-test-trace.bt" \
  "$script_dir/ci_filter_coverage.py" "$script_dir/audited_scripts.py" "$script_dir/go_test_steps.py" \
  "$script_dir/go_build_tags.py" "$script_dir/workflow_paths.py" "$script_dir/go-cpu-exec.py" "$repo/.github/scripts/"
cp -R "$script_dir/testdata/go-test/." "$module/"
cp "$script_dir/../../packages/envoy/scripts/database-skips.sh" "$script_dir/../../packages/envoy/scripts/backend-count.sh" "$module/scripts/"
# The traced cases' reader lists the repository's tracked files: the fixture is a git repository
# whose index holds every file of it, under no git environment the caller set.
env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git -C "$repo" init -q
env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git -C "$repo" add -A
go_test="$repo/.github/scripts/go-test.sh"
fixture=example.com/gotestfixtures
# The fixture module is its own module: no go.work around the temporary directory takes it in.
export GOWORK=off

# tracer_available: a runner with passwordless sudo, cgroup v2, the pinned bpftrace and BTF, where
# the traced cases run; false in a pod with no BPF, where they are skipped and named.
tracer_available() {
  sudo -n true 2>/dev/null &&
    [ -e /sys/fs/cgroup/cgroup.controllers ] &&
    [ -r /sys/kernel/btf/vmlinux ] &&
    command -v bpftrace >/dev/null 2>&1 &&
    { local v; v=$(sudo -n "$(type -P bpftrace)" --version 2>&1) && [[ "$v" =~ 0\.(2[7-9]|[3-9][0-9])\. || "$v" =~ [1-9]\.[0-9]+\. ]]; }
}

# run_case <case> <event> <command...>: runs the command from the fixture module on a
# GITHUB_EVENT_NAME of <event> and a GITHUB_JOB of <case>, with GO_TEST_JSONFILE and
# HARNESS_POOL_NAME unset, GO_TEST_TRACE off (a traced case passes `env GO_TEST_TRACE=on` in its
# command), the case's own attempt counters and its own events directory (GO_TEST_EVENTS_DIR), and
# leaves its merged output in $out and its status in $status.
run_case() {
  local name=$1 event=$2
  shift 2
  mkdir -p "$work/state/$name"
  status=0
  out=$(cd "$module" && env -u GO_TEST_JSONFILE -u HARNESS_POOL_NAME GO_TEST_TRACE=off \
    GITHUB_EVENT_NAME="$event" GITHUB_JOB="$name" \
    GO_TEST_FIXTURE_STATE="$work/state/$name" GO_TEST_EVENTS_DIR="$work/reports/$name" "$@" 2>&1) || status=$?
}

# attempts <case> <counter>: how many times a fixture of the case ran, 0 where it never did.
attempts() { cat "$work/state/$1/$2" 2>/dev/null || echo 0; }

cpu_exec="$repo/.github/scripts/go-cpu-exec.py"
# cpu_rows <case> <jq filter>: the filter over the case's CPU rows, read into one array ([] where
# no row was written).
cpu_rows() {
  local rows=("$work/cpu/$1"/*.json)
  [ -e "${rows[0]}" ] || rows=()
  jq -s -c "$2" "${rows[@]}" </dev/null 2>/dev/null || echo "no row read"
}

# variant <name> <script> <sed program> <what the copy lacks>: a copy of go-test.sh, go-test.jq and
# race_memory.py under $work/variants/<name>, with the sed program applied to <script> there. It
# checks the copy differs from the script, so a control whose program no longer matches the
# script fails here rather than passing on an unchanged copy.
variant() {
  mkdir -p "$work/variants/$1"
  cp "$repo/.github/scripts/go-test.sh" "$repo/.github/scripts/go-test.jq" "$repo/.github/scripts/race_memory.py" "$work/variants/$1/"
  sed -E "$3" "$repo/.github/scripts/$2" >"$work/variants/$1/$2"
  check "the copy of $2 $4 differs from it" "$(cmp -s "$work/variants/$1/$2" "$repo/.github/scripts/$2" && echo false || echo true)"
}

echo "case: a test that fails once fails its step in a merge group, as on a pull request"
for name in once once-pull-request; do
  event=merge_group
  [ "$name" = once ] || event=pull_request
  run_case "$name" "$event" "$go_test" go test -count=1 ./once/
  check "on $event: exits 1" "$(is "$status" 1)"
  check "on $event: runs the test once" "$(is "$(attempts "$name" once)" 1)"
  check "on $event: runs gotestsum with no --rerun-fails" "$(is "$(contains "$out" '--rerun-fails')" false)"
  check "on $event: hands gotestsum the package through --packages and the flags after --" \
    "$(contains "$out" "--packages ./once/ -- -count=1\$")"
  check "on $event: prints the --- PASS line of the test that passes" "$(contains "$out" '^--- PASS: TestPassesEveryTime ')"
  check "on $event: prints the --- FAIL line of the test that fails once" "$(contains "$out" '^--- FAIL: TestFailsOnceThenPasses ')"
  check "on $event: names its jsonfile by its job, the first of the job" \
    "$([ -s "$work/reports/$name/$name-1.jsonl" ] && echo true || echo false)"
  check "on $event: gotestsum's summary has no === Errors section" "$(is "$(contains "$out" '^=== Errors')" false)"
done

variant rerun go-test.sh 's/^(command=\(gotestsum .*) --packages /\1 $([ "${GITHUB_EVENT_NAME:-}" != merge_group ] || echo --rerun-fails=1) --packages /' \
  "that adds --rerun-fails=1 to gotestsum's flags in a merge group"
run_case once-rerun merge_group "$work/variants/rerun/go-test.sh" go test -count=1 ./once/
check "a copy that reruns a failed test in a merge group passes the step there" "$(is "$status" 0)"
check "a copy that reruns a failed test in a merge group runs the test twice" "$(is "$(attempts once-rerun once)" 2)"

variant default-format go-test.sh 's/ --format standard-verbose//' "with gotestsum's default format"
run_case once-default-format merge_group "$work/variants/default-format/go-test.sh" go test -count=1 ./once/
check "a copy with gotestsum's default format prints no --- PASS line by name" \
  "$(is "$(contains "$out" '--- PASS: TestPassesEveryTime')" false)"

echo "case: a second go test of the same job takes the next jsonfile"
run_case once merge_group "$go_test" go test -count=1 ./once/
check "leaves the first job's file and writes once-2.jsonl beside it" \
  "$([ -s "$work/reports/once/once-1.jsonl" ] && [ -s "$work/reports/once/once-2.jsonl" ] && echo true || echo false)"

# at_once <case> <script>: four runs of <script> on ./once/, started together under one GITHUB_JOB
# and one events directory with no HARNESS_POOL_NAME, so each takes a <job>-<n>.jsonl; waits for
# all four.
at_once() {
  mkdir -p "$work/state/$1"
  for _ in 1 2 3 4; do
    (cd "$module" && env -u GO_TEST_JSONFILE -u HARNESS_POOL_NAME GO_TEST_TRACE=off \
      GITHUB_EVENT_NAME=pull_request GITHUB_JOB="$1" GO_TEST_FIXTURE_STATE="$work/state/$1" \
      GO_TEST_EVENTS_DIR="$work/reports/$1" "$2" go test -count=1 ./once/ >/dev/null 2>&1) &
  done
  wait
}
# jsonfiles <case>: how many of the case's jsonfiles hold events.
jsonfiles() { find "$work/reports/$1" -name "$1-*.jsonl" -size +0 | wc -l | tr -d ' '; }

echo "case: go tests of one job that start at once each take a jsonfile of their own"
at_once together "$go_test"
check "four runs write four jsonfiles" "$(is "$(jsonfiles together)" 4)"
variant unclaimed go-test.sh 's/\(set -C; : > ("\$jsonfile")\)/[ ! -e \1 ]/' \
  "that looks for a free name without creating it"
at_once together-unclaimed "$work/variants/unclaimed/go-test.sh"
check "a copy that looks for a free name without creating it writes fewer than four" \
  "$([ "$(jsonfiles together-unclaimed)" -lt 4 ] && echo true || echo false)"

# pooled <case> <script>: two runs of <script> on ./once/ queued through the real harness-pool.sh
# under the names of two of race-impossible's entries, in at_once's environment but for the
# HARNESS_POOL_NAME the pool gives each, with a pool directory of the case's own, then the pool's
# wait. The case reads the jsonfiles, not the wait's status: on a pull_request event the fixture's
# test that fails once fails a run.
pooled() {
  local name
  mkdir -p "$work/state/$1"
  for name in race-impossible-internal-bus race-impossible-internal-dispatch-api-pg-stat; do
    (cd "$module" && env -u GO_TEST_JSONFILE GO_TEST_TRACE=off \
      GITHUB_EVENT_NAME=pull_request GITHUB_JOB="$1" GO_TEST_FIXTURE_STATE="$work/state/$1" \
      GO_TEST_EVENTS_DIR="$work/reports/$1" HARNESS_POOL_DIR="$work/pools/$1" \
      "$script_dir/harness-pool.sh" start "$name" "$2" go test -count=1 ./once/ >/dev/null 2>&1) || true
  done
  HARNESS_POOL_DIR="$work/pools/$1" "$script_dir/harness-pool.sh" wait >/dev/null 2>&1 || true
}

echo "case: a go test the harness pool starts names its jsonfile after its pool entry"
pooled pooled "$go_test"
check "the bus entry's run writes race-impossible-internal-bus.jsonl, with events in it" \
  "$([ -s "$work/reports/pooled/race-impossible-internal-bus.jsonl" ] && echo true || echo false)"
check "the pg-stat entry's run writes race-impossible-internal-dispatch-api-pg-stat.jsonl, with events in it" \
  "$([ -s "$work/reports/pooled/race-impossible-internal-dispatch-api-pg-stat.jsonl" ] && echo true || echo false)"
check "and neither writes a jsonfile under the job's name" \
  "$(compgen -G "$work/reports/pooled/pooled-*.jsonl" >/dev/null && echo false || echo true)"
variant poolless go-test.sh 's/\[\[ \$\{HARNESS_POOL_NAME:-\} =~/[[ "" =~/' "that ignores HARNESS_POOL_NAME"
pooled pooled-poolless "$work/variants/poolless/go-test.sh"
check "a copy that ignores HARNESS_POOL_NAME writes no race-impossible-internal-bus.jsonl" \
  "$([ ! -e "$work/reports/pooled-poolless/race-impossible-internal-bus.jsonl" ] && echo true || echo false)"
check "its two runs taking the job's names instead" "$(is "$(jsonfiles pooled-poolless)" 2)"

echo "case: a test whose first run reports a data race fails its step"
run_case race merge_group env CGO_ENABLED=1 "$go_test" go test -count=1 -race ./race/
check "fails its step" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "ran the test once" "$(is "$(attempts race race)" 1)"
check "prints the race detector's report" "$(contains "$out" 'WARNING: DATA RACE')"

echo "case: a test that passes its -timeout fails its step"
run_case timeout merge_group "$go_test" go test -count=1 -timeout 5s ./timeout/
check "fails its step" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "ran the test once" "$(is "$(attempts timeout timeout)" 1)"
check "takes 5s as -timeout's value and no package" "$(contains "$out" '--packages ./timeout/ -- -count=1 -timeout 5s$')"
check "prints the timeout's panic" "$(contains "$out" 'panic: test timed out after 5s')"

echo "case: a test that exits the test binary fails its step"
# os.Exit in a test (a log.Fatal, or an os.Exit in a helper) stops the test binary before the
# tests after it run, and go test prints no result for the test it stopped in: the package fails.
run_case exit merge_group "$go_test" go test -count=1 ./exitonce/
check "fails its step" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "ran the test that exits the binary once" "$(is "$(attempts exit exitonce)" 1)"

echo "case: a package that fails to build fails its step"
run_case build merge_group "$go_test" go test -count=1 ./unbuildable/
check "fails its step" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "gotestsum lists the build output under === Errors" "$(contains "$out" '^=== Errors')"
check "the jsonfile marks the package's failure as a build's" \
  "$(contains "$(jq -r "select(.Action == \"fail\" and .Package == \"$fixture/unbuildable\") | .FailedBuild // empty" "$work/reports/build/build-1.jsonl")" .)"
check "go-test.sh does not take the build failure for a package that failed with no test failing" \
  "$(is "$(contains "$out" 'with no test failing')" false)"

echo "case: a line on go test's own standard error shows under === Errors"
# gotestsum's summary lists under === Errors each line on go test's standard error that none of
# its allowed prefixes starts (testjson/execution.go, readStderr): a GODEBUG that prints goes on
# the test binary (-exec 'env GODEBUG=…'), whose output go test -json carries as test output, and
# never on the go command itself, whose lines would fill that section with the go tool's own. A
# pattern that matches no package makes go print one such line.
run_case stderr merge_group "$go_test" go test -count=1 ./once/ ./nogo/...
check "fails its step" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "gotestsum's summary shows an === Errors section" "$(contains "$out" '^=== Errors')"
check "the section holds go's line" "$(contains "$out" 'go: warning: "./nogo/..." matched no packages')"
check "ran the test that fails once only once" "$(is "$(attempts stderr once)" 1)"
# The compiler's output under -gcflags=-m is no such line: go test -json files it as one
# build-output event that begins with its `# <package>` header, which gotestsum's addError passes
# over.
run_case gcflags merge_group "$go_test" go test -count=1 -gcflags=-m ./once/
check "the compiler's -gcflags=-m output leaves gotestsum's summary with no === Errors section" \
  "$(is "$(contains "$out" '^=== Errors')" false)"

echo "case: the cleanup detector on the test binary alone (-exec) leaves go's standard error empty"
# The rule above is why the cleanup detector (ci_job_reads.py's CLEANUP_DETECTOR) is go test's
# `-exec 'env GODEBUG=checkfinalizers=1'`. With GODEBUG=checkfinalizers=1 on the go command itself
# the go tool runs the detector too and prints a `checkfinalizers: queue: …` line to its own
# standard error at each collection, so the summary lists them under === Errors.
run_case exec merge_group "$go_test" go test -count=1 -exec 'env GODEBUG=checkfinalizers=1' ./once/
check "hands gotestsum the -exec flag with its value as one word" \
  "$(contains "$out" '--packages ./once/ -- -count=1 -exec env GODEBUG=checkfinalizers=1$')"
check "gotestsum's summary has no === Errors section" "$(is "$(contains "$out" '^=== Errors')" false)"
check "and no checkfinalizers line" "$(is "$(contains "$out" 'checkfinalizers:')" false)"
run_case exec-whole merge_group env GODEBUG=checkfinalizers=1 "$go_test" go test -count=1 ./once/
check "the same run with GODEBUG on the go command shows an === Errors section in gotestsum's summary" \
  "$(contains "$out" '^=== Errors')"
check "the section holds the go tool's own checkfinalizers lines" \
  "$(contains "${out#*=== Errors}" '^checkfinalizers: queue: ')"

echo "case: the cleanup detector keeps GOFLAGS' CPU recorder with tracing off"
run_case exec-goflags merge_group env -u GO_CPU_PARENT GOFLAGS="${GOFLAGS:+$GOFLAGS }-exec=$cpu_exec" \
  GO_CPU_DIR="$work/cpu/exec-goflags" GITHUB_WORKSPACE="$repo" "$go_test" \
  go test -count=1 -exec 'env GODEBUG=checkfinalizers=1' ./once/
check "fails after the test that fails once runs once" "$(is "$status:$(attempts exec-goflags once)" 1:1)"
check "neither traces nor puts the detector on the go command" \
  "$(is "$(contains "$out" 'each test binary runs under\|^=== Errors\|checkfinalizers:')" false)"
# These fields establish class test: no parent, cwd inside the workspace, no listing flag and a
# .test binary. One row, not env's row or a duplicate recorder, preserves the fixture's exit.
check "records exactly one test-class row, in the package cwd, with exit 1" \
  "$(is "$(cpu_rows exec-goflags 'sort_by(.start) | map([.binary, .cwd, .parent, any(.args[]; startswith("-test.list")), .exit, .signal])')" \
    '[["once.test","packages/envoy/once",null,false,1,null]]')"

echo "case: quoted executors and -exec=VALUE keep the same order"
run_case exec-goflags-equals pull_request env -u GO_CPU_PARENT GOFLAGS="${GOFLAGS:+$GOFLAGS }\"-exec='$cpu_exec'\"" \
  GO_CPU_DIR="$work/cpu/exec-goflags-equals" GITHUB_WORKSPACE="$repo" "$go_test" \
  go test -count=1 -run TestPassesEveryTime "-exec=env 'GODEBUG=checkfinalizers=1'" ./once/
check "passes and runs the selected test" "$(is "$status:$(contains "$out" '^--- PASS: TestPassesEveryTime ')" 0:true)"
check "records the .test binary, not env, with exit 0" \
  "$(is "$(cpu_rows exec-goflags-equals 'map([.binary, .cwd, .parent, .exit])')" \
    '[["once.test","packages/envoy/once",null,0]]')"

echo "case: both executors preserve a failed fixture's exit on a pull request"
run_case exec-goflags-fail pull_request env -u GO_CPU_PARENT GOFLAGS="${GOFLAGS:+$GOFLAGS }-exec=$cpu_exec" \
  GO_CPU_DIR="$work/cpu/exec-goflags-fail" GITHUB_WORKSPACE="$repo" "$go_test" \
  go test -count=1 -exec 'env GODEBUG=checkfinalizers=1' ./once/
check "exits 1 after one attempt" "$(is "$status:$(attempts exec-goflags-fail once)" 1:1)"
check "the recorder preserves the binary's failed exit" \
  "$(is "$(cpu_rows exec-goflags-fail 'map([.binary, .exit, .signal])')" '[["once.test",1,null]]')"

echo "case: both executors keep a TestMain check's failure"
run_case exec-goflags-leaks merge_group env -u GO_CPU_PARENT GOFLAGS="${GOFLAGS:+$GOFLAGS }-exec=$cpu_exec" \
  GO_CPU_DIR="$work/cpu/exec-goflags-leaks" GITHUB_WORKSPACE="$repo" "$go_test" \
  go test -count=1 -exec 'env GODEBUG=checkfinalizers=1' ./leaks/
check "fails after one attempt" \
  "$([ "$status" -ne 0 ] && [ "$(attempts exec-goflags-leaks flaky)" = 1 ] && echo true || echo false)"
check "the log holds the line the TestMain check printed" \
  "$(contains "$out" 'TestMain check failed: TestLeaks left its service alive')"
check "records one failed test binary" \
  "$(is "$(cpu_rows exec-goflags-leaks 'map([.binary, .exit])')" '[["leaks.test",1]]')"

# Keep the controls beside go-test.sh: its recorder match names that directory's real script.
sed -E 's/^      flags\[exec_at\]\+=" \$inherited"$/      : # CPU recorder omitted/' "$go_test" >"$repo/.github/scripts/go-test-no-cpu.sh"
chmod +x "$repo/.github/scripts/go-test-no-cpu.sh"
check "the copy that drops the inherited recorder differs from go-test.sh" \
  "$(cmp -s "$repo/.github/scripts/go-test-no-cpu.sh" "$go_test" && echo false || echo true)"
run_case exec-goflags-no-cpu pull_request env GOFLAGS="${GOFLAGS:+$GOFLAGS }-exec=$cpu_exec" \
  GO_CPU_DIR="$work/cpu/exec-goflags-no-cpu" GITHUB_WORKSPACE="$repo" "$repo/.github/scripts/go-test-no-cpu.sh" \
  go test -count=1 -run TestPassesEveryTime -exec 'env GODEBUG=checkfinalizers=1' ./once/
check "the copy passes but writes no CPU row" \
  "$(is "$status:$(cpu_rows exec-goflags-no-cpu 'length')" 0:0)"
sed -E 's/^      flags\[exec_at\]\+=" \$inherited"$/      flags[exec_at]="$inherited ${flags[$exec_at]}"/' "$go_test" >"$repo/.github/scripts/go-test-cpu-first.sh"
chmod +x "$repo/.github/scripts/go-test-cpu-first.sh"
check "the copy that puts the recorder before env differs from go-test.sh" \
  "$(cmp -s "$repo/.github/scripts/go-test-cpu-first.sh" "$go_test" && echo false || echo true)"
run_case exec-goflags-cpu-first pull_request env -u GO_CPU_PARENT GOFLAGS="${GOFLAGS:+$GOFLAGS }-exec=$cpu_exec" \
  GO_CPU_DIR="$work/cpu/exec-goflags-cpu-first" GITHUB_WORKSPACE="$repo" "$repo/.github/scripts/go-test-cpu-first.sh" \
  go test -count=1 -run TestPassesEveryTime -exec 'env GODEBUG=checkfinalizers=1' ./once/
check "the reversed order passes but records env, which is class run rather than test" \
  "$(is "$status:$(cpu_rows exec-goflags-cpu-first 'map([.binary, .cwd, .exit])')" \
    '0:[["env","packages/envoy/once",0]]')"

echo "case: an explicit executor still replaces an unrelated inherited executor"
run_case exec-override pull_request env GOFLAGS="${GOFLAGS:+$GOFLAGS }-exec=/no/such/inherited-executor" \
  "$go_test" go test -count=1 -run TestPassesEveryTime -exec 'env GODEBUG=checkfinalizers=1' ./once/
check "passes without trying to compose the unrelated executor" "$(is "$status" 0)"

echo "case: a test database-skips.sh runs that fails once fails its step in a merge group"
run_case dbcount merge_group env FIXTURE_DATABASE_URL=set RUNNER_TEMP="$work/runner/dbcount" \
  scripts/database-skips.sh --var FIXTURE_DATABASE_URL ./dbcount/
check "exits 1" "$(is "$status" 1)"
check "ran the test once" "$(is "$(attempts dbcount dbcount)" 1)"
check "keeps its jsonfile in the runner's go-test-events" \
  "$(compgen -G "$work/runner/dbcount/go-test-events/database-skips-*.jsonl" >/dev/null && echo true || echo false)"
check "runs it under go-test.sh" "$(contains "$out" '^go-test.sh: the command')"

echo "case: a test backend-count.sh runs that fails once on one store fails its step in a merge group"
# The fixture module holds no store registry, so the case gives the script one naming the fixture's
# two stores, aws and gcp (BACKEND_COUNT_REGISTRY, which backend-count.sh reads the stores from).
mkdir -p "$work/registry"
: >"$work/registry/aws.go"
: >"$work/registry/gcp.go"
run_case stores merge_group env RUNNER_TEMP="$work/runner/stores" BACKEND_COUNT_REGISTRY="$work/registry" \
  scripts/backend-count.sh ./stores/ -- TestCountsOnEachStore
check "exits 1" "$(is "$status" 1)"
check "counts the pass on aws and none on gcp" "$(contains "$out" '^TestCountsOnEachStore aws=1 gcp=0$')"
check "ran the gcp subtest once" "$(is "$(attempts stores gcp)" 1)"
check "keeps its jsonfile in the runner's go-test-events" \
  "$(compgen -G "$work/runner/stores/go-test-events/backend-count-*.jsonl" >/dev/null && echo true || echo false)"

echo "case: a TestMain that fails the package after its tests passed fails its step, naming the package"
run_case testmain merge_group "$go_test" go test -count=1 ./testmain/
check "exits 1" "$(is "$status" 1)"
check "gotestsum exited 1, go test's own status" "$(contains "$out" 'gotestsum exited 1, this step exits 1')"
check "names the package" "$(contains "$out" "$fixture/testmain failed with no test failing")"
variant no-read go-test.sh 's/no_test_failures\(inputs\)/empty/' "that reads nothing of the jsonfile"
run_case testmain-no-read merge_group "$work/variants/no-read/go-test.sh" go test -count=1 ./testmain/
check "a copy that does not read the jsonfile names no package" "$(is "$(contains "$out" 'with no test failing')" false)"

echo "case: a TestMain check that fails after its tests, beside a test that fails once, fails its step"
# The package's TestMain prints why and the `TestMain check failed: ` line, and fails it, whenever
# TestLeaks ran, and TestFlaky fails its first attempt.
run_case leaks merge_group "$go_test" go test -count=1 ./leaks/
check "fails its step" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "ran the test that fails once only once" "$(is "$(attempts leaks flaky)" 1)"
check "the log holds the line the TestMain check printed" \
  "$(contains "$out" 'TestMain check failed: TestLeaks left its service alive')"
run_case leaks-alone merge_group "$go_test" go test -count=1 -run '^TestLeaks$' ./leaks/
check "with TestLeaks alone, no test failing, the step fails" "$(is "$status" 1)"
check "and the read of the jsonfile names the package" "$(contains "$out" "$fixture/leaks failed with no test failing")"
run_case leaks-pull-request pull_request "$go_test" go test -count=1 ./leaks/
check "on a pull_request event the same package fails its step" "$(is "$status" 1)"
check "and runs the test that fails once only once" "$(is "$(attempts leaks-pull-request flaky)" 1)"

echo "case: race_memory.py over its limit fails its step although every test passed"
run_case memory merge_group env RACE_MEM_LIMIT_KB=1 "$go_test" --race-memory go test -count=1 ./memory/
check "exits 1" "$(is "$status" 1)"
check "the test passed" "$(contains "$out" '^--- PASS: TestHoldsMemoryWhileSampled ')"
check "a sample names the test running, read from gotestsum's jsonfile" \
  "$(contains "$out" '^race memory: at .*; tests running: TestHoldsMemoryWhileSampled$')"
check "says the peak passed the limit" "$(contains "$out" 'passed the limit of 1 kB')"
variant memory-exit-0 race_memory.py '/^    if peak_kb > limit_kb:$/{n;s/return 1/return 0/}' "that exits 0 whatever the peak"
run_case memory-exit-0 merge_group env RACE_MEM_LIMIT_KB=1 "$work/variants/memory-exit-0/go-test.sh" --race-memory go test -count=1 ./memory/
check "a copy of race_memory.py that exits 0 whatever the peak passes the step" "$(is "$status" 0)"

echo "case: the command's words split into packages and flags as go test reads them"
run_case split pull_request "$go_test" go test -run TestPassesEveryTime -tags fixture -count=1 ./once/ -parallel 2
check "exits 0: -run keeps the passing test alone" "$(is "$status" 0)"
check "the values of -run, -tags and -parallel are flags, and ./once/ the one package" \
  "$(contains "$out" '--packages ./once/ -- -run TestPassesEveryTime -tags fixture -count=1 -parallel 2$')"
variant bool-run go-test.sh 's/ -run / /' "that takes -run for a boolean flag"
run_case split-bool-run pull_request "$work/variants/bool-run/go-test.sh" go test -run TestPassesEveryTime -count=1 ./once/
check "a copy that takes -run for a boolean flag hands its value on as a package" \
  "$(contains "$out" '--packages TestPassesEveryTime ./once/ -- -run -count=1$')"
run_case chdir pull_request "$go_test" go -C once test -count=1 -run TestPassesEveryTime .
check "go -C <dir> runs from that directory: exits 0" "$(is "$status" 0)"
check "and says so" "$(contains "$out" ', from once: gotestsum ')"
run_case jsonfile pull_request env GO_TEST_JSONFILE="$work/named/kept.jsonl" "$go_test" go test -count=1 -run TestPassesEveryTime ./once/
check "GO_TEST_JSONFILE names the jsonfile a script reads afterwards" "$([ -s "$work/named/kept.jsonl" ] && echo true || echo false)"

echo "case: what go-test.sh refuses before it runs anything"
run_case refuse-v merge_group "$go_test" go test -count=1 -v ./once/
check "a -v exits 2" "$(is "$status" 2)"
check "a -v is refused for taking test2json's framing away" "$(contains "$out" "takes test2json's framing away")"
check "a -v runs no test" "$(is "$(attempts refuse-v once)" 0)"
run_case refuse-json merge_group "$go_test" go test -json -count=1 ./once/
check "a -json exits 2, as gotestsum's to pass" "$(is "$status" 2)"
run_case refuse-packages merge_group "$go_test" go test -count=1
check "a command with no package exits 2" "$(is "$status" 2)"
run_case refuse-vet merge_group "$go_test" go vet ./once/
check "a go command that is not go test exits 2" "$(is "$status" 2)"
run_case refuse-value merge_group "$go_test" go test ./once/ -timeout
check "a value flag with no value exits 2" "$(is "$status" 2)"
run_case refuse-name merge_group env GO_TEST_JSONFILE="$work/named/kept.txt" "$go_test" go test -count=1 ./once/
check "a GO_TEST_JSONFILE that does not end in .jsonl exits 2" "$(is "$status" 2)"

if tracer_available; then
echo "case: a traced test that fails once fails its step in a merge group"
# go-test-trace.sh in front of the test binary keeps the binary's exit, so gotestsum reads the
# test's failure as untraced.
wrapper="'$repo/.github/scripts/go-test-trace.sh'"
record() { cat "$work/reports/$1/reads/packages/envoy/$2/$3.json" 2>/dev/null || true; }
run_case once-trace merge_group env GO_TEST_TRACE=on "$go_test" go test -count=1 ./once/
check "exits 1" "$(is "$status" 1)"
check "hands go test the wrapper as -exec, before the step's own flags" \
  "$(contains "$out" "--packages ./once/ -- -exec $wrapper -count=1\$")"
check "ran the test once" "$(is "$(attempts once-trace once)" 1)"
check "the record is finished and names the binary's exit 1" \
  "$(is "$(record once-trace once 1 | jq -r '"\(.complete) \(.end) \(.package)"')" "true exited 1 packages/envoy/once")"
check "says where the records are" "$(contains "$out" "^go-test.sh: each test binary runs under .github/scripts/go-test-trace.sh")"

echo "case: the step's own -exec program runs behind the wrapper"
run_case exec-trace merge_group env GO_TEST_TRACE=on "$go_test" go test -count=1 -exec 'env GODEBUG=checkfinalizers=1' ./once/
check "fails its step after one attempt" "$(is "$status:$(attempts exec-trace once)" 1:1)"
check "hands go test the wrapper and the step's program in one -exec value, at its place" \
  "$(contains "$out" "--packages ./once/ -- -count=1 -exec $wrapper env GODEBUG=checkfinalizers=1\$")"
check "gotestsum's summary has no === Errors section" "$(is "$(contains "$out" '^=== Errors')" false)"
check "the record names env, the program the wrapper ran" "$(is "$(record exec-trace once 1 | jq -r '.command[0]')" env)"

echo "case: GOFLAGS' -exec program runs behind the wrapper, and writes the test binary's CPU row"
# envoy-go's jobs set GOFLAGS to -exec=<workspace>/.github/scripts/go-cpu-exec.py, and go takes a
# command-line -exec over GOFLAGS', so go-test.sh hands go test one -exec: the wrapper, then that
# program. The wrapper starts go-cpu-exec.py, which starts the test binary and writes its row: no
# parent, its directory inside the workspace, no -test.list and a binary ending in .test, so a
# row of the class test, which a job's and a package's CPU seconds count (docs/testing.md).
run_case goflags-trace pull_request env GO_TEST_TRACE=on GOFLAGS="${GOFLAGS:+$GOFLAGS }-exec=$cpu_exec" \
  GO_CPU_DIR="$work/cpu/goflags-trace" GITHUB_WORKSPACE="$repo" "$go_test" go test -count=1 -run TestPassesEveryTime ./once/
check "passes its step" "$(is "$status" 0)"
check "hands go test one -exec, the wrapper and then GOFLAGS' program, before the step's own flags" \
  "$(contains "$out" "--packages ./once/ -- -exec $wrapper $cpu_exec -count=1 -run TestPassesEveryTime\$")"
check "the record names go-cpu-exec.py, the program the wrapper ran" \
  "$(is "$(record goflags-trace once 1 | jq -r '.command[0]')" go-cpu-exec.py)"
check "and leaves out go-cpu-exec.py's own file, which only that program read, counting it" \
  "$(is "$(record goflags-trace once 1 | jq -c '[(.reads | has(".github/scripts/go-cpu-exec.py")), .left_out.exec_programs, .through]')" \
    '[false,1,[".github/scripts/go-cpu-exec.py"]]')"
check "go-cpu-exec.py wrote one row, the test binary's, of the class test" \
  "$(is "$(cpu_rows goflags-trace 'map([.binary, .cwd, .parent, any(.args[]; startswith("-test.list"))])')" \
    '[["once.test","packages/envoy/once",null,false]]')"
sed -E 's/^  elif inherited=\$\(goflags_exec\); then$/  elif false; then/' "$go_test" >"$repo/.github/scripts/go-test-alone.sh"
chmod +x "$repo/.github/scripts/go-test-alone.sh"
check "the copy of go-test.sh that hands go test the wrapper alone differs from it" \
  "$(cmp -s "$repo/.github/scripts/go-test-alone.sh" "$go_test" && echo false || echo true)"
run_case goflags-alone pull_request env GO_TEST_TRACE=on GOFLAGS="${GOFLAGS:+$GOFLAGS }-exec=$cpu_exec" \
  GO_CPU_DIR="$work/cpu/goflags-alone" GITHUB_WORKSPACE="$repo" "$repo/.github/scripts/go-test-alone.sh" go test -count=1 -run TestPassesEveryTime ./once/
check "a copy that hands go test the wrapper alone passes its step" "$(is "$status" 0)"
check "and hands go test the wrapper alone, which go takes over GOFLAGS' -exec" \
  "$(contains "$out" "--packages ./once/ -- -exec $wrapper -count=1 -run TestPassesEveryTime\$")"
check "its record names the test binary, which the wrapper ran itself" \
  "$(is "$(record goflags-alone once 1 | jq -r '.command[0]')" once.test)"
check "and go-cpu-exec.py wrote no row" "$(is "$(cpu_rows goflags-alone 'length')" 0)"

echo "case: the real trace, explicit cleanup detector and inherited CPU recorder all run"
run_case exec-goflags-trace merge_group env -u GO_CPU_PARENT GO_TEST_TRACE=on \
  GOFLAGS="${GOFLAGS:+$GOFLAGS }-exec=$cpu_exec" GO_CPU_DIR="$work/cpu/exec-goflags-trace" \
  GITHUB_WORKSPACE="$repo" "$go_test" go test -count=1 -exec 'env GODEBUG=checkfinalizers=1' ./once/
check "fails after one attempt" "$(is "$status:$(attempts exec-goflags-trace once)" 1:1)"
check "does not put the cleanup detector on the go command" "$(is "$(contains "$out" '^=== Errors\|checkfinalizers:')" false)"
check "the record is complete, names env and preserves exit 1" \
  "$(is "$(record exec-goflags-trace once 1 | jq -c '[.complete, .command[0], .end]')" '[true,"env","exited 1"]')"
check "the trace identifies the recorder as an executor rather than a test read" \
  "$(is "$(record exec-goflags-trace once 1 | jq -c '[(.reads | has(".github/scripts/go-cpu-exec.py")), .left_out.exec_programs, .through]')" \
    '[false,1,[".github/scripts/go-cpu-exec.py"]]')"
check "records exactly one test-class row with the binary cwd and exit 1" \
  "$(is "$(cpu_rows exec-goflags-trace 'sort_by(.start) | map([.binary, .cwd, .parent, any(.args[]; startswith("-test.list")), .exit, .signal])')" \
    '[["once.test","packages/envoy/once",null,false,1,null]]')"

echo "case: a traced test that passes its -timeout still panics, and fails its step"
before=$FAIL
run_case timeout-trace merge_group env GO_TEST_TRACE=on "$go_test" go test -count=1 -timeout 5s ./timeout/
check "fails its step" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "ran the test once" "$(is "$(attempts timeout-trace timeout)" 1)"
check "prints the timeout's panic" "$(contains "$out" 'panic: test timed out after 5s')"
check "the record names the binary's exit 2" "$(is "$(record timeout-trace timeout 1 | jq -r .end)" "exited 2")"
if [ "$FAIL" -gt "$before" ]; then
  # On a failure, print what the run produced so a CI round shows the cause: gotestsum's and
  # go-test.sh's output (the stream counts among it) and the record the trace wrote.
  echo "  diag: gotestsum and go-test.sh output:"; sed 's/^/    /' <<<"$out"
  echo "  diag: the record of attempt 1:"; { record timeout-trace timeout 1 | sed 's/^/    /'; } 2>/dev/null
fi
else
  echo "skip: the traced cases need the real tracer (sudo, cgroup v2, the pinned bpftrace and BTF); this machine has none, so CI runs them"
fi

run_case refuse-trace merge_group env GO_TEST_TRACE=sometimes "$go_test" go test -count=1 ./once/
check "a GO_TEST_TRACE that is neither on nor off exits 2" "$(is "$status" 2)"

summary "go-test.sh"
