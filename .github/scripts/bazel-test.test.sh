#!/usr/bin/env bash
# Tests for bazel-test.sh, the shell of .github/actions/bazel-test, in each of its modes: a run
# with no mode named runs Bazel through execute and keeps its evidence through evidence in a
# second process, as the action does; a started unit's execute returns at once while its Bazel
# runs in the harness pool beside a run of another unit in an output base of its own; and a
# collection after the pool's wait keeps that one execution's evidence, runs no Bazel, and passes
# only an entry that exited 0, never one that failed, still runs, was cancelled or is missing.
# It also holds the refusals of a mode that would run nothing, a started leg with no target, and
# the provenance kept after a run or collection, even when its execution failed or was cancelled
# before producing a complete BEP file.
# The stable-proof consumer, ci_unit_results.py, reads the artifacts this harness produces and
# must accept their provenance only for that exact head, run and attempt.
# The OIDC run and start/wait/collect cases give each step fake request credentials: neither
# variable reaches Bazel's environment, the pool's recorder, or the evidence and logs they keep.
# The file-log case keeps the BEP's file:// test.log bytes under each leg of the same unit, first
# with executed provenance and then with reused-local provenance when Bazel reuses its result.
#
# Every case drives the real bazel-test.sh, harness-pool.sh and bazel-select.sh's leg verb, and
# real Bazel (the bazelisk on PATH, at this checkout's .bazelversion) on a workspace the harness
# writes: a test rule of its own whose tests write marker files, one passing, one failing and one
# that waits for a release file. Bazel reads no network there. Its own bazel_tools module depends
# on modules of the Bazel Central Registry, so the harness makes each one a local stub module, the
# list read from the MODULE.bazel of the Bazel install itself, with the few files of platforms and
# rules_shell that bazel_tools' test tools load; and the registry is an empty directory, so that a
# module or file a later Bazel needs fails the first Bazel command with its name instead of going
# to the network. Each unit's Bazel takes the startup flags a started unit needs: --batch, so no
# server outlives it, an output user root under the harness's directory, and
# --host_jvm_args=-Xmx512m. Cases use the shared serial output base or their own; overlap runs
# two concurrent bases, with the foreground unit beside the started one.
#
# The order overlap proves is read from the tests' own marker files, written by the tests as they
# start and end, never from a sleep: the started test has begun and not ended when the foreground
# run's BEP file says its build finished, and it ends only after the harness writes its release
# file. Each wait for a file gives up after 60 s and fails its case.
#
# Run from anywhere: .github/scripts/bazel-test.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

script="$script_dir/bazel-test.sh"
pool="$script_dir/harness-pool.sh"
work=$(mktemp -d)
began=$(date +%s.%N)
cleanup() {
  local session
  for session in "$work"/*/pool/*.session; do
    if [[ -e $session ]]; then
      pkill -KILL -s "$(< "$session")" 2> /dev/null || true
    fi
  done
  pkill -KILL -f -- "$work/" 2> /dev/null || true
  # Bazel's outputs, and the testlogs copied from them, are read-only.
  chmod -R u+w "$work" 2> /dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT

fixture="$work/workspace"
root="$work/bazel-root"
mkdir -p "$fixture/.github" "$work/registry" "$work/no-bazel"
cp "$script_dir/../../.bazelversion" "$fixture/.bazelversion"

# The Bazel install's own module file names bazel_tools' dependencies; `version` extracts the
# install under the output user root the units use, so the units extract nothing again.
(cd "$fixture" && bazel --batch --nohome_rc --nosystem_rc --output_user_root="$root" \
  --host_jvm_args=-Xmx512m version > "$work/version.log" 2>&1) || {
  cat "$work/version.log"
  echo "bazel-test.test.sh: bazel version failed, so the fixture has no Bazel to run" >&2
  exit 1
}
embedded=("$root"/install/*/embedded_tools/MODULE.bazel)
if [[ ! -f ${embedded[0]} ]]; then
  echo "bazel-test.test.sh: no embedded_tools/MODULE.bazel under $root/install" >&2
  exit 1
fi
{
  echo 'module(name = "bazel_test_fixture")'
  sed -nE 's/^bazel_dep\(name = "([^"]+)", version = "([^"]+)".*/\1 \2/p' "${embedded[0]}" |
    while read -r name version; do
      mkdir -p "$fixture/stubs/$name"
      printf 'module(name = "%s", version = "%s")\n' "$name" "$version" > "$fixture/stubs/$name/MODULE.bazel"
      : > "$fixture/stubs/$name/BUILD.bazel"
      printf 'bazel_dep(name = "%s", version = "%s")\n' "$name" "$version"
      printf 'local_path_override(module_name = "%s", path = "stubs/%s")\n' "$name" "$name"
    done
} > "$fixture/MODULE.bazel"
mkdir -p "$fixture/stubs/platforms/host" "$fixture/stubs/platforms/os" "$fixture/stubs/platforms/cpu" \
  "$fixture/stubs/rules_shell/shell"
echo 'HOST_CONSTRAINTS = []' > "$fixture/stubs/platforms/host/constraints.bzl"
: > "$fixture/stubs/platforms/host/BUILD.bazel"
for setting in os:linux,osx,macos,windows,freebsd,openbsd,android,ios,none cpu:x86_64,aarch64,arm64,arm,x86_32; do
  values=${setting#*:}
  cat > "$fixture/stubs/platforms/${setting%%:*}/BUILD.bazel" << BZL
package(default_visibility = ["//visibility:public"])

constraint_setting(name = "${setting%%:*}")

[constraint_value(name = value, constraint_setting = ":${setting%%:*}") for value in "$values".split(",")]
BZL
done
: > "$fixture/stubs/rules_shell/shell/BUILD.bazel"
cat > "$fixture/stubs/rules_shell/shell/sh_binary.bzl" << 'BZL'
def _sh_binary(ctx):
    executable = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.symlink(output = executable, target_file = ctx.files.srcs[0], is_executable = True)
    return [DefaultInfo(executable = executable)]

sh_binary = rule(
    implementation = _sh_binary,
    attrs = {"srcs": attr.label_list(allow_files = True)},
    executable = True,
)
BZL
cat > "$fixture/.bazelrc" << RC
common --registry=file://$work/registry
common --lockfile_mode=off
common --incompatible_autoload_externally=
common --host_platform=//:host
common --platforms=//:host
build --jobs=1
build --noshow_progress --color=no --curses=no
build:ci --verbose_failures
RC
cat > "$fixture/fixture.bzl" << 'BZL'
def _fixture_test(ctx):
    executable = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.symlink(output = executable, target_file = ctx.file.src, is_executable = True)
    return [DefaultInfo(executable = executable)]

fixture_test = rule(
    implementation = _fixture_test,
    attrs = {"src": attr.label(allow_single_file = True, mandatory = True)},
    test = True,
)
BZL
cat > "$fixture/BUILD.bazel" << 'BZL'
load(":fixture.bzl", "fixture_test")

platform(name = "host")

# The tests read and write the harness's marker directory, so they run outside the sandbox.
[fixture_test(name = name, src = "test.sh", tags = ["local", "no-sandbox"]) for name in ["pass", "fail", "block"]]
BZL
# Each test appends its pid to <name>.executions and writes the moment it started and ended, the
# runtime identity and the GOCACHE it was given; block waits for the release file first.
cat > "$fixture/test.sh" << 'SH'
#!/usr/bin/env bash
set -euo pipefail
name=${TEST_TARGET##*:}
echo "$$" >> "$CONTROL_DIR/$name.executions"
date +%s.%N > "$CONTROL_DIR/$name.started"
echo "$LEGION_TEST_RUNTIME_ID" > "$CONTROL_DIR/$name.runtime"
echo "$GOCACHE" > "$CONTROL_DIR/$name.gocache"
if [ "$name" = block ]; then
  until [ -e "$CONTROL_DIR/release" ]; do sleep 0.05; done
fi
date +%s.%N > "$CONTROL_DIR/$name.ended"
echo "fixture $name ran"
[ "$name" != fail ]
SH
chmod +x "$fixture/test.sh"
echo '# the calling workflow' > "$fixture/workflow.yaml"
echo '# the image pins' > "$fixture/.github/ci-images.yaml"
echo '# the tool pins' > "$fixture/.github/ci-tools.yaml"
runtime_id=$(cd "$fixture" && sha256sum -- workflow.yaml .github/ci-images.yaml .github/ci-tools.yaml | sha256sum)
runtime_id=${runtime_id%% *}

# A collection runs with this directory first on PATH: a Bazel it called would leave its mark.
cat > "$work/no-bazel/bazel" << 'SH'
#!/usr/bin/env bash
echo "$*" >> "$BAZEL_CALLED"
exit 99
SH
chmod +x "$work/no-bazel/bazel"

export JOB=fixture LEG=1 COMMAND=test LIST_ONLY=false GO_CPU_EXEC= DOWNLOAD=success
export CHANGES='{"result":"success","outputs":{}}' WORKFLOW_FILE=workflow.yaml GITHUB_WORKSPACE="$fixture"
export HARNESS_POOL_SLOTS=2 HARNESS_POOL_POLL=0.05 GOCACHE="$work/the-step-gocache" BAZEL_CALLED="$work/bazel-called"
export HEAD=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa GITHUB_SHA=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
export GITHUB_RUN_ID=9 GITHUB_RUN_ATTEMPT=2
unset MODE

# fresh <unit> <target>: a unit of its own, with its own runner directory, pool and markers, whose
# one leg's file in bazel-reached names //:<target>; its Bazel uses the shared output base.
fresh() {
  export UNIT=$1 RUNNER_TEMP="$work/$1"
  export HARNESS_POOL_DIR="$RUNNER_TEMP/pool" GITHUB_OUTPUT="$RUNNER_TEMP/output" GITHUB_STEP_SUMMARY="$RUNNER_TEMP/summary"
  control="$RUNNER_TEMP/control"
  out="$RUNNER_TEMP/bazel-test/$JOB-$UNIT-$LEG"
  mkdir -p "$RUNNER_TEMP/bazel-reached/$JOB" "$control"
  : > "$GITHUB_OUTPUT"
  : > "$GITHUB_STEP_SUMMARY"
  echo "//:$2" > "$RUNNER_TEMP/bazel-reached/$JOB/$UNIT.$LEG.txt"
  mkdir -p "$RUNNER_TEMP/evidence"
  ln -s "$out" "$RUNNER_TEMP/evidence/bazel-bep-$JOB-$UNIT-$LEG"
  jq -nc --arg job "$JOB" --arg unit "$UNIT" --argjson leg "$LEG" \
    '{result: "success", outputs: {bazel_units: ({($job): {($unit): [$leg]}} | tojson)}}' \
    > "$RUNNER_TEMP/changes.json"
  base "$work/serial-base"
  export FLAGS="--nocache_test_results --test_env=CONTROL_DIR=$control --test_env=GOCACHE --test_env=LEGION_TEST_RUNTIME_ID"
}
base() {
  export STARTUP_FLAGS="--batch --nohome_rc --nosystem_rc --output_base=$1 --output_user_root=$root --host_jvm_args=-Xmx512m"
}

# invoke <execute | evidence>: bazel-test.sh from the fixture's root, as the action's steps run it;
# sets status and output. Refusal cases also pass a missing or invalid part.
invoke() {
  status=0
  output=$(cd "$fixture" && timeout 120 "$script" "$@" 2>&1) || status=$?
}
collect() {
  status=0
  output=$(cd "$fixture" && PATH="$work/no-bazel:$PATH" MODE=collect timeout 30 "$script" evidence 2>&1) || status=$?
}
wait_pool() {
  status=0
  output=$(timeout 120 "$pool" wait "$@" 2>&1) || status=$?
}
# expect <status> <description>: checks the last call's status, and prints its output when it is
# not the one expected.
expect() {
  check "$2" "$(is "$status" "$1")"
  if [[ $status != "$1" ]]; then
    sed 's/^/    | /' <<< "$output"
  fi
}
appears() {
  local tries=0
  until [[ -e $1 ]]; do
    tries=$((tries + 1))
    if ((tries > 1200)); then
      echo false
      return
    fi
    sleep 0.05
  done
  echo true
}
# yes_if <command>...: true when the command succeeds, false otherwise; its own output is dropped.
yes_if() { if "$@" > /dev/null 2>&1; then echo true; else echo false; fi; }
# absent <path>...: true when none of the paths exists.
absent() {
  local path
  for path; do
    if [[ -e $path ]]; then
      echo false
      return
    fi
  done
  echo true
}
# results <status>: the leg's test-results.jsonl holds one result, executed with that status, of
# the unit's one target, and its testlogs copy holds that target's own test.log.
results() {
  local name
  name=$(sed 's|^//:||' "$RUNNER_TEMP/bazel-reached/$JOB/$UNIT.$LEG.txt")
  if jq -se --arg status "$1" --arg label "//:$name" \
    'length == 1 and .[0].id.label == $label and .[0].status == $status and .[0].execution == "executed"' \
    "$out/test-results.jsonl" > /dev/null 2>&1 &&
    grep -qx "fixture $name ran" "$out/testlogs/$name/test.log" 2> /dev/null; then
    echo true
  else
    echo false
  fi
}
# provenance: the artifact's identity is schema 1, with the actual head rather than GITHUB_SHA
# (a merge SHA on a pull request), and the run and attempt as strings, as ci_unit_results.py reads.
provenance() {
  yes_if jq -se --arg job "$JOB" --arg unit "$UNIT" --arg leg "$LEG" --arg head "$HEAD" \
    --arg run_id "$GITHUB_RUN_ID" --arg run_attempt "$GITHUB_RUN_ATTEMPT" \
    'length == 1 and .[0] == {schema: 1, kind: "bazel-leg", job: $job, unit: $unit,
      leg: $leg, head: $head, run_id: $run_id, run_attempt: $run_attempt}' "$out/provenance.json"
}
# consumer <exit status> <jq assertion> [<identity override>...]: judge this leg's real artifact
# with the unchanged stable-proof reader, under the name upload-artifact gives it.
consumer() {
  local expected_status=$1 query=$2 actual_status=0 verdict
  shift 2
  verdict=$(GITHUB_STEP_SUMMARY= python3 "$script_dir/ci_unit_results.py" evaluate \
    --unit "$JOB/$UNIT" --changes "$RUNNER_TEMP/changes.json" \
    --reached "$RUNNER_TEMP/bazel-reached" --evidence "$RUNNER_TEMP/evidence" --result success \
    --head "$HEAD" --run-id "$GITHUB_RUN_ID" --run-attempt "$GITHUB_RUN_ATTEMPT" \
    "$@" 2> "$RUNNER_TEMP/consumer.stderr") || actual_status=$?
  if [[ $actual_status == "$expected_status" ]] &&
    jq -se "length == 1 and (.[0] | ($query))" <<< "$verdict" > /dev/null; then
    echo true
  else
    printf '    consumer expected exit %s; got exit %s: %s\n' "$expected_status" "$actual_status" "$verdict" >&2
    cat "$RUNNER_TEMP/consumer.stderr" >&2
    echo false
  fi
}
# finished: the leg's BEP file holds the event that says its build finished.
finished() { yes_if jq -se 'any(.[]; .id.buildFinished != null)' "$out/bep.json"; }
# no_pass: nothing in the leg's directory says a test passed.
no_pass() {
  if [[ -f $out/test-results.jsonl ]] && jq -e 'select(.status == "PASSED")' "$out/test-results.jsonl" > /dev/null; then
    echo false
  else
    echo true
  fi
}
# running: the started entry's session, which the pool recorded, still holds a process.
running() {
  if [[ -s $HARNESS_POOL_DIR/000.session ]]; then
    yes_if pgrep -s "$(< "$HARNESS_POOL_DIR/000.session")"
  else
    echo false
  fi
}
invocations() {
  jq -s --arg name "$JOB-$UNIT-$LEG" '[.[] | select(.name == $name)] | length' "$RUNNER_TEMP/go-test-events/bazel/invocations.jsonl"
}

# The shim records what the Bazel client receives, then runs the real client it shadows.
record_bazel() {
  REAL_BAZEL=$(command -v bazel)
  export REAL_BAZEL
  mkdir -p "$RUNNER_TEMP/record-bazel"
  cat > "$RUNNER_TEMP/record-bazel/bazel" << 'SH'
#!/usr/bin/env bash
env -0 > "$RUNNER_TEMP/bazel.environment"
exec "$REAL_BAZEL" "$@"
SH
  chmod +x "$RUNNER_TEMP/record-bazel/bazel"
  base "$RUNNER_TEMP/bazel-base"
}
# no_oidc <path>...: neither request variable name nor either fake value occurs in these files
# or directories. A missing or unreadable file fails too; grep's only passing status here is 1.
oidc_token=fixture-oidc-token-sentinel
oidc_url=https://oidc.invalid/fixture-request-sentinel
no_oidc() {
  local status=0
  grep -raF -e ACTIONS_ID_TOKEN_REQUEST_TOKEN -e ACTIONS_ID_TOKEN_REQUEST_URL \
    -e "$oidc_token" -e "$oidc_url" -- "$@" > /dev/null 2>&1 || status=$?
  is "$status" 1
}

echo "case: default-run"
# No MODE at all, as bazel/bazel-select.test.sh runs the action's step: the mode is run.
fresh default-run pass
invoke execute
expect 0 "the run step with no mode passes for a passing target"
check "it printed the leg's line and its targets before Bazel ran them" \
  "$(contains "$output" '^bazel-test: fixture/default-run leg 1 of 1 runs 1 target(s):$')"
check "  and the target itself" "$(contains "$output" '^//:pass$')"
check "the test ran, and had ended when the call returned" "$(yes_if test -f "$control/pass.ended")"
check "the BEP file is there, and says the build finished" "$(finished)"
check "execute leaves evidence collection to its own call" \
  "$(absent "$out/provenance.json" "$out/test-results.jsonl" "$out/testlogs")"
invoke evidence
expect 0 "the always step keeps the completed run's evidence in a second process"
check "test-results.jsonl holds the target's one result, executed and passed, and testlogs its test.log" "$(results PASSED)"
check "the default run kept provenance for this leg's actual head, run and attempt" "$(provenance)"
check "the stable-proof consumer proves the default run with its recorded provenance" \
  "$(consumer 0 '.state == "proven" and .legs["1"].provenance.head == env.HEAD')"
for field in head run-id run-attempt; do
  case "$field" in
    head) wrong=$GITHUB_SHA ;;
    run-id) wrong=10 ;;
    run-attempt) wrong=3 ;;
  esac
  check "the consumer refuses that same artifact for another $field" \
    "$(consumer 1 ".state == \"refused\" and any(.reasons[]; contains(\"provenance ${field//-/_}\"))" "--$field" "$wrong")"
done
check "the test was given the runtime identity of the workflow and the two pin files" \
  "$(is "$(cat "$control/pass.runtime")" "$runtime_id")"
check "the leg's invocation is listed once, with its targets beside the events" \
  "$(is "$(invocations)/$(cat "$RUNNER_TEMP/go-test-events/bazel/fixture-default-run-1/targets.txt")" "1///:pass")"

echo "case: OIDC run"
fresh oidc-run pass
record_bazel
ACTIONS_ID_TOKEN_REQUEST_TOKEN=$oidc_token ACTIONS_ID_TOKEN_REQUEST_URL=$oidc_url \
  PATH="$RUNNER_TEMP/record-bazel:$PATH" invoke execute
printf '%s\n' "$output" > "$RUNNER_TEMP/execute.log"
expect 0 "OIDC run: execute with no MODE passes with fake request credentials"
ACTIONS_ID_TOKEN_REQUEST_TOKEN=$oidc_token ACTIONS_ID_TOKEN_REQUEST_URL=$oidc_url \
  PATH="$RUNNER_TEMP/record-bazel:$PATH" invoke evidence
printf '%s\n' "$output" > "$RUNNER_TEMP/evidence.log"
expect 0 "OIDC run: evidence passes with fake request credentials"
check "OIDC run: real Bazel executed the target and kept its passed result and test.log" "$(results PASSED)"
check "OIDC run: the Bazel shim recorded a nonempty environment" "$(yes_if test -s "$RUNNER_TEMP/bazel.environment")"
check "OIDC run: neither request variable name nor sentinel reaches the Bazel child" \
  "$(no_oidc "$RUNNER_TEMP/bazel.environment")"
check "OIDC run: neither request variable name nor sentinel reaches the raw BEP" "$(no_oidc "$out/bep.json")"
check "OIDC run: neither request variable name nor sentinel reaches the leg's evidence or testlogs" "$(no_oidc "$out")"
check "OIDC run: neither request variable name nor sentinel reaches execute or evidence output" \
  "$(no_oidc "$RUNNER_TEMP/execute.log" "$RUNNER_TEMP/evidence.log")"
check "OIDC run: Bazel kept its own command.log" "$(yes_if test -s "$RUNNER_TEMP/bazel-base/command.log")"
check "OIDC run: neither request variable name nor sentinel reaches Bazel's output-base files and logs" \
  "$(no_oidc "$RUNNER_TEMP/bazel-base")"

echo "case: OIDC start/wait/collect"
fresh oidc-start block
record_bazel
ACTIONS_ID_TOKEN_REQUEST_TOKEN=$oidc_token ACTIONS_ID_TOKEN_REQUEST_URL=$oidc_url \
  PATH="$RUNNER_TEMP/record-bazel:$PATH" MODE=start invoke execute
printf '%s\n' "$output" > "$RUNNER_TEMP/start.log"
expect 0 "OIDC start: execute queues the unit with fake request credentials"
check "OIDC start: the pooled test runs while its recorder's environment is inspected" "$(appears "$control/block.started")"
# The pool inherits its environment when start launches its recorder, before Bazel begins.
# Read that process too: removal only inside the pooled command must not pass this case.
pool_environment=false
if read -r pool_pid _ < "$HARNESS_POOL_DIR/000.pid" &&
  cp "/proc/$pool_pid/environ" "$HARNESS_POOL_DIR/000.environment"; then
  pool_environment=$(yes_if test -s "$HARNESS_POOL_DIR/000.environment")
fi
check "OIDC start: the pool recorder's captured environment is nonempty" "$pool_environment"
check "OIDC start: neither request variable name nor sentinel reaches the pool recorder" \
  "$(no_oidc "$HARNESS_POOL_DIR/000.environment")"
touch "$control/release"
ACTIONS_ID_TOKEN_REQUEST_TOKEN=$oidc_token ACTIONS_ID_TOKEN_REQUEST_URL=$oidc_url wait_pool
printf '%s\n' "$output" > "$RUNNER_TEMP/wait.log"
expect 0 "OIDC start: wait passes with fake request credentials"
ACTIONS_ID_TOKEN_REQUEST_TOKEN=$oidc_token ACTIONS_ID_TOKEN_REQUEST_URL=$oidc_url collect
printf '%s\n' "$output" > "$RUNNER_TEMP/collect.log"
expect 0 "OIDC start: collect passes with fake request credentials"
check "OIDC start: collect keeps the real executed result and test.log" "$(results PASSED)"
check "OIDC start: the pooled Bazel shim recorded a nonempty environment" "$(yes_if test -s "$RUNNER_TEMP/bazel.environment")"
check "OIDC start: neither request variable name nor sentinel reaches the pooled Bazel child" \
  "$(no_oidc "$RUNNER_TEMP/bazel.environment")"
check "OIDC start: neither request variable name nor sentinel reaches the raw BEP" "$(no_oidc "$out/bep.json")"
check "OIDC start: neither request variable name nor sentinel reaches the leg's evidence or testlogs" "$(no_oidc "$out")"
check "OIDC start: neither request variable name nor sentinel reaches the pool's files and logs" "$(no_oidc "$HARNESS_POOL_DIR")"
check "OIDC start: neither request variable name nor sentinel reaches start, wait or collect output" \
  "$(no_oidc "$RUNNER_TEMP/start.log" "$RUNNER_TEMP/wait.log" "$RUNNER_TEMP/collect.log")"
check "OIDC start: Bazel kept its own command.log" "$(yes_if test -s "$RUNNER_TEMP/bazel-base/command.log")"
check "OIDC start: neither request variable name nor sentinel reaches Bazel's output-base files and logs" \
  "$(no_oidc "$RUNNER_TEMP/bazel-base")"

echo "case: file-log collection and provenance"
fresh file-log pass
base "$RUNNER_TEMP/bazel-base"
FLAGS=${FLAGS/--nocache_test_results/--cache_test_results=yes}
cp "$RUNNER_TEMP/bazel-reached/$JOB/$UNIT.1.txt" "$RUNNER_TEMP/bazel-reached/$JOB/$UNIT.2.txt"
first_out=$out
for leg in 1 2; do
  export LEG=$leg
  out="$RUNNER_TEMP/bazel-test/$JOB-$UNIT-$LEG"
  execution=executed
  if [[ $LEG == 2 ]]; then execution=reused-local; fi
  invoke execute
  expect 0 "file-log leg $LEG: execute passes"
  invoke evidence
  expect 0 "file-log leg $LEG: evidence passes"
  log_uri=$(jq -rs '
    [.[] | select(.id.testResult.label == "//:pass") |
     .testResult.testActionOutput[]? | select(.name == "test.log") | .uri] |
    if length == 1 then .[0] else "" end' "$out/bep.json") || log_uri=
  check "file-log leg $LEG: the BEP names one file:// test.log for //:pass" "$(contains "$log_uri" '^file:///')"
  check "file-log leg $LEG: the BEP-named test.log exists" "$(yes_if test -f "${log_uri#file://}")"
  check "file-log leg $LEG: its own testlogs/pass/test.log has the BEP-named file's bytes" \
    "$(yes_if cmp -s "${log_uri#file://}" "$out/testlogs/pass/test.log")"
  check "file-log leg $LEG: test-results.jsonl records //:pass as PASSED and $execution" \
    "$(yes_if jq -se --arg execution "$execution" \
      'length == 1 and .[0].id.label == "//:pass" and .[0].status == "PASSED" and .[0].execution == $execution' \
      "$out/test-results.jsonl")"
done
check "file-log: both legs keep their own copy of the target's test.log" \
  "$(yes_if cmp -s "$first_out/testlogs/pass/test.log" "$out/testlogs/pass/test.log")"
check "file-log: the second leg reused the result without running the test again" "$(is "$(wc -l < "$control/pass.executions")" 1)"
export LEG=1

echo "case: overlap"
fresh overlap block
start_began=$(date +%s.%N)
MODE=start invoke execute
expect 0 "start of a unit whose test waits for its release returns"
check "  before its test ended, which it cannot until the release this harness writes later" \
  "$(absent "$control/block.ended" "$control/release")"
check "it printed the leg's line and its targets, as a run does" \
  "$(contains "$output" '^bazel-test: fixture/overlap leg 1 of 1 runs 1 target(s):$')"
check "  and the target itself" "$(contains "$output" '^//:block$')"
check "it queued the entry 'bazel fixture/overlap leg 1'" "$(is "$(cat "$HARNESS_POOL_DIR/000.name")" "bazel fixture/overlap leg 1")"
check "  and recorded that entry beside the leg's directory" "$(is "$(cat "$out.queued")" "bazel fixture/overlap leg 1")"
check "the queued Bazel runs the test" "$(appears "$control/block.started")"
check "  in the entry's own session, which still runs" "$(running)"
check "  and has no exit status" "$(absent "$HARNESS_POOL_DIR/000.exit")"
check "start kept no evidence: no provenance.json, no test-results.jsonl, no testlogs" \
  "$(absent "$out/provenance.json" "$out/test-results.jsonl" "$out/testlogs")"
check "start wrote the leg's invocation and targets, and an empty executed list" \
  "$(is "$(invocations)/$(cat "$RUNNER_TEMP/go-test-events/bazel/fixture-overlap-1/targets.txt")/$(wc -c < "$RUNNER_TEMP/go-test-events/bazel/fixture-overlap-1/executed.jsonl")" "1///:block/0")"
check "start wrote no output of the step" "$(is "$(cat "$GITHUB_OUTPUT")" "")"
MODE=start invoke evidence
expect 0 "start's evidence part does nothing, as the action does"
check "it still kept no provenance, results or testlogs while Bazel runs" \
  "$(absent "$out/provenance.json" "$out/test-results.jsonl" "$out/testlogs")"
check "the started test has the step's GOCACHE and runtime identity" \
  "$(is "$(cat "$control/block.gocache")/$(cat "$control/block.runtime")" "$GOCACHE/$runtime_id")"
started_temp=$RUNNER_TEMP started_out=$out started_control=$control
# The foreground unit, in an output base of its own, while the started one waits.
fresh foreground pass
base "$work/foreground-base"
invoke execute
expect 0 "a run of another unit in its own output base passes while the started test waits"
foreground_finished=$(finished)
started_ended=$(yes_if test -e "$started_control/block.ended")
foreground_end=$(cat "$control/pass.ended")
invoke evidence
expect 0 "the foreground unit's always step keeps its evidence in a second process"
check "its BEP file says its build finished while the started test had not ended" \
  "$(is "$foreground_finished/$started_ended" true/false)"
invoke evidence
expect 0 "the foreground run's separate evidence call passes"
check "  and it kept its own result" "$(results PASSED)"
export UNIT=overlap RUNNER_TEMP=$started_temp HARNESS_POOL_DIR=$started_temp/pool GITHUB_STEP_SUMMARY=$started_temp/summary
out=$started_out control=$started_control
check "the started unit still runs after the foreground run ended" "$(running)"
touch "$control/release"
wait_pool
expect 0 "the pool's wait passes once the released test ends"
check "the started test began before the foreground test ended, and ended after it" \
  "$(awk -v a="$(cat "$control/block.started")" -v b="$foreground_end" -v c="$(cat "$control/block.ended")" \
    'BEGIN { print (a < b && b < c) ? "true" : "false" }')"
awk -v a="$start_began" -v b="$foreground_end" -v c="$(cat "$control/block.ended")" \
  'BEGIN { printf "  the foreground test ended %.1f s after the start began, the started test %.1f s after it\n", b - a, c - b }'
collect
expect 0 "collect passes the entry that exited 0"
check "  and keeps the started run's own executed result and test.log" "$(results PASSED)"
check "  and records the started leg's actual head, run and attempt" "$(provenance)"
check "the stable-proof consumer proves the collected execution with its recorded provenance" \
  "$(consumer 0 '.state == "proven" and .legs["1"].provenance.head == env.HEAD')"
check "  and the BEP file Bazel wrote, its copy beside the events" \
  "$(yes_if cmp -s "$out/bep.json" "$RUNNER_TEMP/go-test-events/bazel/fixture-overlap-1/bep.json")"
check "collect called no Bazel, and the test ran once" \
  "$(is "$(absent "$BAZEL_CALLED")/$(wc -l < "$control/block.executions")" true/1)"

echo "case: failed-unit"
fresh failed-unit fail
MODE=start invoke execute
expect 0 "start of a failing unit returns"
wait_pool
expect 1 "the pool's wait fails"
check "  naming the entry" "$(contains "$output" '^::error title=bazel fixture/failed-unit leg 1::exited 3 ')"
collect
expect 1 "collect fails the entry that exited 3"
check "  naming the unit and the status" \
  "$(contains "$output" '^::error::bazel-test: fixture/failed-unit leg 1 failed: its Bazel command, pool entry 000, exited 3$')"
check "  and keeps the real failed result and its test.log" "$(results FAILED)"
check "  and keeps provenance despite the failed execution" "$(provenance)"
check "the consumer accepts its provenance but refuses its failed execution" \
  "$(consumer 1 '.state == "refused" and all(.reasons[]; contains("provenance") | not)')"
check "collect called no Bazel" "$(absent "$BAZEL_CALLED")"

echo "case: unfinished-unit"
fresh unfinished-unit block
MODE=start invoke execute
expect 0 "start of a unit whose test waits returns"
check "the test runs" "$(appears "$control/block.started")"
collect
expect 1 "collect while the entry still runs fails"
check "  saying it is unfinished" "$(contains "$output" '^::error::bazel-test: fixture/unfinished-unit leg 1 is unfinished: its pool entry 000 has no exit status')"
check "  and keeps no pass" "$(no_pass)"
check "  and keeps the unfinished leg's provenance" "$(provenance)"
HARNESS_POOL_DIR="$RUNNER_TEMP/another-pool" collect
expect 1 "collect of a started leg with targets whose pool holds no entry of its name fails"
check "  saying so" "$(contains "$output" "but the pool under $RUNNER_TEMP/another-pool holds no entry of that name")"
check "  and keeps no pass" "$(no_pass)"
check "neither collect called Bazel, and the test still waits, never run again" \
  "$(is "$(absent "$BAZEL_CALLED")/$(wc -l < "$control/block.executions")" true/1)"
touch "$control/release"
wait_pool
expect 0 "the released entry ends, and the pool's wait passes"

echo "case: collect-after-wait"
fresh collect-after-wait pass
MODE=start invoke execute
expect 0 "start returns"
wait_pool
expect 0 "the pool's wait passes"
collect
expect 0 "collect passes"
check "  and keeps the one executed result" "$(results PASSED)"
# fingerprint: every file of the leg's directory and its events directory, with its bytes.
fingerprint() {
  (cd "$RUNNER_TEMP" && find bazel-test go-test-events -type f -print0 | sort -z | xargs -0 sha256sum)
}
first=$(fingerprint)
collect
expect 0 "a second collect passes"
check "  and leaves every file of the leg's evidence as the first left it" "$(is "$(fingerprint)" "$first")"
check "one invocation, one result, and the test ran once" \
  "$(is "$(invocations)/$(wc -l < "$out/test-results.jsonl")/$(wc -l < "$control/pass.executions")" 1/1/1)"
check "neither collect called Bazel" "$(absent "$BAZEL_CALLED")"

echo "case: cancelled-unit"
fresh cancelled-unit block
MODE=start invoke execute
expect 0 "start returns"
check "the test runs" "$(appears "$control/block.started")"
# The job's cancellation path: the pool judged as it is, with nothing waited for.
wait_pool --allow-none --now
expect 1 "the cancelled job's wait fails"
check "  naming the entry as still running" \
  "$(contains "$output" '^::error title=bazel fixture/cancelled-unit leg 1::was still running after ')"
cp "$out/bep.json" "$work/partial-bep.json" 2> /dev/null || : > "$work/partial-bep.json"
partial_bytes=$(stat -c %s "$work/partial-bep.json")
collect
expect 1 "collect of the cancelled unit fails"
check "  saying it is unfinished" "$(contains "$output" '^::error::bazel-test: fixture/cancelled-unit leg 1 is unfinished')"
check "  keeps the partial BEP file Bazel had written ($partial_bytes bytes)" \
  "$(is "$((partial_bytes > 0))/$(yes_if cmp -s -n "$partial_bytes" "$work/partial-bep.json" "$out/bep.json")" 1/true)"
check "  and keeps no pass" "$(no_pass)"
check "  and keeps provenance despite cancellation" "$(provenance)"
check "the consumer accepts its provenance but refuses its unfinished BEP evidence" \
  "$(consumer 1 '.state == "refused" and all(.reasons[]; contains("provenance") | not)')"
check "collect called no Bazel" "$(absent "$BAZEL_CALLED")"
# The leftover unit is ended through the session the pool recorded for it. Bazel runs each test in
# a session of its own, out of that one's reach, so a KILL of the recorded session would end Bazel
# and leave its test running; an INT is Bazel's own cancel, which ends the test it runs before
# Bazel exits. A KILL then takes whatever of the session the INT left.
session=$(cat "$HARNESS_POOL_DIR/000.session")
test_pid=$(cat "$control/block.executions")
check "the waiting test still runs when the harness ends its unit" "$(yes_if test -d "/proc/$test_pid")"
pkill -INT -s "$session" 2> /dev/null || true
tries=0
while { pgrep -s "$session" > /dev/null || [[ -d /proc/$test_pid ]]; } && ((tries < 400)); do
  sleep 0.05
  tries=$((tries + 1))
done
pkill -KILL -s "$session" 2> /dev/null || true
check "interrupted by that session, every process of the started unit is gone" \
  "$(yes_if test -z "$(pgrep -s "$session")")"
check "  its test among them, which never ended" "$(absent "/proc/$test_pid" "$control/block.ended")"
check "  and its recorder wrote the interrupted command's status" "$(appears "$HARNESS_POOL_DIR/000.exit")"

echo "case: failed run evidence and list-only"
fresh failed-run pass
DOWNLOAD=failure invoke execute
expect 1 "a synchronous run that cannot read its targets fails"
invoke evidence
expect 0 "the always-on evidence part still succeeds without a BEP file"
check "it kept provenance even though execution failed before Bazel started" "$(provenance)"
check "it ran no Bazel and queued nothing" "$(absent "$out/bep.json" "$HARNESS_POOL_DIR")"
fresh list-only pass
LIST_ONLY=true invoke execute
expect 0 "list-only reads its selected targets"
check "it wrote the selected labels" "$(is "$(cat "$GITHUB_OUTPUT")" 'labels=["//:pass"]')"
LIST_ONLY=true invoke evidence
expect 0 "list-only's evidence part does nothing"
check "it kept no provenance or test evidence and queued nothing" \
  "$(absent "$out/provenance.json" "$out/bep.json" "$out/test-results.jsonl" "$out/testlogs" "$HARNESS_POOL_DIR")"

echo "case: refusals and a leg with no target"
fresh refusals pass
invoke
expect 2 "a missing part argument is refused"
check "  with usage" "$(is "$output" 'usage: bazel-test.sh execute | evidence')"
invoke wrong
expect 2 "an unknown part argument is refused"
check "  with usage" "$(is "$output" 'usage: bazel-test.sh execute | evidence')"
MODE=wrong invoke execute
expect 1 "an unknown mode is refused"
check "  by name" "$(contains "$output" "^::error::bazel-test: mode is 'wrong', and a leg is run, started or collected")"
for mode in start collect; do
  MODE=$mode LIST_ONLY=true invoke execute
  expect 1 "list-only with the mode $mode is refused"
  check "  saying list-only takes the mode run" "$(contains "$output" "^::error::bazel-test: list-only reads a leg's targets for a later run step, so it takes mode run, not $mode\$")"
done
check "nothing was queued or run" "$(absent "$HARNESS_POOL_DIR" "$out/bep.json")"
# A start whose download failed while changes succeeded fails before choosing targets: its
# collection is no pass of a leg that chose none.
MODE=start DOWNLOAD=failure invoke execute
expect 1 "a start that cannot read its leg's targets fails"
collect
expect 1 "  and its collection fails, not passing a leg with no target"
check "  saying no start chose the leg's targets" "$(contains "$output" 'has no record of a start that chose its targets')"
# Leg 2 of a whole build unit of one pattern takes none: the build's patterns go to leg 1.
export LEG=2
fresh no-target pass
echo whole > "$RUNNER_TEMP/bazel-reached/$JOB/$UNIT.1.txt"
echo //:pass >> "$RUNNER_TEMP/bazel-reached/$JOB/$UNIT.1.txt"
cp "$RUNNER_TEMP/bazel-reached/$JOB/$UNIT.1.txt" "$RUNNER_TEMP/bazel-reached/$JOB/$UNIT.2.txt"
COMMAND=build MODE=start invoke execute
expect 0 "start of a leg that takes no target passes"
check "  and queues nothing" "$(absent "$HARNESS_POOL_DIR")"
COMMAND=build collect
expect 0 "its collection passes"
check "  saying the start queued nothing" "$(contains "$output" '^bazel-test: fixture/no-target leg 2 took no target, so its start queued nothing')"
check "  and keeps provenance for the empty leg" "$(provenance)"
check "no collect of any case called Bazel" "$(absent "$BAZEL_CALLED")"

awk -v a="$began" -v b="$(date +%s.%N)" 'BEGIN { printf "bazel-test.test.sh: %.1f s of wall time\n", b - a }'
summary "bazel-test.sh runs, starts and collects a leg with real Bazel and the harness pool"
