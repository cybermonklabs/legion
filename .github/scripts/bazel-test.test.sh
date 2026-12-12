#!/usr/bin/env bash
# Tests for .github/actions/bazel-test in each of its modes. Each case runs the action's own
# steps from its action.yml as a runner runs a composite action: each step's `if:` and `env:` read
# with the shared expression reader (workflow_expressions.py), a fresh GITHUB_OUTPUT for each
# step, GITHUB_ACTION_PATH at the action, and the job's environment. Of the action's `uses:` steps
# it models the two it has, the plan's download and the evidence's upload, each as a copy of a
# directory. What the cases prove:
#
# - start: the step lists the leg, queues `bazel-shards run` in the job's harness pool as the
#   entry `bazel fixture/<unit> leg <leg>`, writes that name to the leg's `queued` record and
#   returns while the queued run's test still waits for a release file that this harness writes
#   only later. The queued command is the listed one, with the list's --selection digest, and the
#   Bazel it runs takes the startup flags (--batch, an output base of the group's own) and the
#   flags of the group's catalog entry: the command line bazel-shards prints, the arguments Bazel
#   was called with and the markers the test writes (its output base, a --test_env of the
#   group's) all say so, and no Bazel process of that output base is left once the run ends. Its
#   BEP file and verdict.json land in the leg's directory, and the start keeps no evidence. The
#   queued run reads the start's own copy of the downloaded plan and its label files, kept outside
#   the leg's directory: the queued command's --plan and Bazel's --target_pattern_file name that
#   copy, which holds the downloaded bytes, and with the job's downloaded plan deleted while the
#   test waits, as a later step's download rewrites it in place, the run's verdict reader still
#   reads the leg's labels, and the pool's wait and collect pass with the leg's evidence complete.
# - run and list-only, the foreground while that start runs: the run step sets the outputs labels
#   and command, writes targets.txt and selection.json and prints the leg's line of targets, and
#   exits with the run's status; list-only runs nothing, and a later run takes its selection; a
#   failed run keeps its evidence. list-only with start or collect, and an unknown mode, are
#   refused.
# - collect: after the pool's wait it passes only an entry that exited 0, and fails an entry
#   that failed (naming its status), still runs, is missing or has a namesake, and a leg with no
#   `queued` record; an empty record passes. It runs no Bazel and does not list again: no second
#   marker, no further call of bazel-shards or of Bazel, selection.json unchanged. The evidence
#   steps then keep the testlogs of the BEP file's file:// test.log paths, for a failed and for a
#   cancelled run as well, the partial BEP file of the cancelled one included.
# - identity: list, start and collect keep one selection, the plan's digest; the invocation.json
#   a run writes names the plan's head, run, attempts, workflow, entry and configuration; and
#   bazel-shards refuses a plan of another run or another head, and a changed selection.
# - OIDC: ACTIONS_ID_TOKEN_REQUEST_TOKEN and ACTIONS_ID_TOKEN_REQUEST_URL, set in each step's
#   environment of a run and of a start, reach neither the queued command, nor Bazel's
#   environment and output base, nor the uploaded evidence, the pool's files or the steps'
#   output, while a third variable set beside them reaches the records that would show them.
#
# Every case drives the real action steps, harness-pool.sh, bazel-shards and the bazel-cache
# verdict reader built from this repository, and real Bazel (the bazelisk on PATH, at this
# checkout's .bazelversion) on a git repository the harness writes. That fixture has a test rule
# of its own whose tests write marker files (one passing, one failing, one that waits for a
# release file), a catalog (.github/ci/configurations.json) of one group a unit, each with the
# startup flags a started group needs (--batch, an output base under its unit's own directory,
# a heap cap) and flags of its own, and the router and executor workflows that catalog names.
# `bazel-shards plan` makes the run's configured plan from it, as ci.yaml's changes job does for a
# merge group: Bazel's own query of the fixture, and the real placement reader
# (ci_ok_classes.py, copied into the fixture with the modules it reads). The steps reach
# bazel-shards through the action's BAZEL_SHARDS seam and the reader through
# BAZEL_TEST_VERDICT_READER, as the action's description allows a test to; bazel-shards and Bazel
# are each called through a wrapper that records the call's arguments and environment and then
# runs the real one. Bazel reads no network: its own bazel_tools module depends on modules of the
# Bazel Central Registry, so the harness makes each a local stub module, the list read from the
# MODULE.bazel of the Bazel install itself, with the few files of platforms and rules_shell that
# bazel_tools' test tools load, and the registry is an empty directory, so that a module or file a
# later Bazel needs fails the plan with its name instead of going to the network.
#
# The two binaries: under `bazel test` they are the target's runfiles; run directly, the harness
# builds both once with the checkout's Bazel (bazel build --config=ci, as the action does), which
# on a runner with no Bazel cache costs the Go toolchain's standard library and their packages. A
# caller that built them already names them in the action's own seams, BAZEL_SHARDS and
# BAZEL_TEST_VERDICT_READER, each the path of the executable.
#
# Order is read from the tests' own marker files, written as they start and end, never from a
# sleep. Each wait for a file gives up after 60 s and fails its case.
#
# Run from anywhere: .github/scripts/bazel-test.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

action_dir="$repo/.github/actions/bazel-test"
pool="$script_dir/harness-pool.sh"
work=$(mktemp -d)
began=$(date +%s.%N)
cleanup() {
  local session
  for session in "$work"/jobs/*/temp/harness-pool/*.session; do
    if [[ -e $session ]]; then
      pkill -KILL -s "$(< "$session")" 2> /dev/null || true
    fi
  done
  pkill -KILL -f -- "$work/" 2> /dev/null || true
  # Bazel's outputs, the plan and the testlogs copied from them are read-only.
  chmod -R u+w "$work" 2> /dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT

# bazel-shards and the bazel-cache verdict reader, from the seams, the runfiles or a build of this
# checkout, as the header says.
shards_bin=${BAZEL_SHARDS:-} reader_bin=${BAZEL_TEST_VERDICT_READER:-}
if [[ -z $shards_bin && -z $reader_bin ]]; then
  shards_bin="$repo/tools/bazelci/cmd/bazel-shards/bazel-shards_/bazel-shards"
  reader_bin="$repo/tools/bazelci/cmd/bazel-cache/bazel-cache_/bazel-cache"
  if [[ ! -x $shards_bin || ! -x $reader_bin ]]; then
    build_began=$(date +%s.%N)
    if ! (cd "$repo" && bazel build --config=ci //tools/bazelci/cmd/bazel-shards //tools/bazelci/cmd/bazel-cache &&
      bazel info bazel-bin > "$work/bazel-bin") > "$work/build.log" 2>&1; then
      cat "$work/build.log"
      echo "bazel-test.test.sh: building bazel-shards and bazel-cache failed" >&2
      exit 1
    fi
    shards_bin="$(< "$work/bazel-bin")/tools/bazelci/cmd/bazel-shards/bazel-shards_/bazel-shards"
    reader_bin="$(< "$work/bazel-bin")/tools/bazelci/cmd/bazel-cache/bazel-cache_/bazel-cache"
    awk -v a="$build_began" -v b="$(date +%s.%N)" \
      'BEGIN { printf "bazel-test.test.sh: built bazel-shards and bazel-cache in %.1f s\n", b - a }'
  fi
fi
if [[ ! -x $shards_bin || ! -x $reader_bin ]]; then
  echo "bazel-test.test.sh: no executable bazel-shards ($shards_bin) and bazel-cache ($reader_bin)" >&2
  exit 1
fi
real_bazel=$(command -v bazel)

# The fixture's git and the action's steps take none of the caller's git configuration, workspace,
# credentials or runner files, and no pool of the job that runs this harness; the steps' runner
# files are each job's own (job, below).
unset "${!GIT_@}" BAZEL_SHARDS BAZEL_TEST_VERDICT_READER BUILD_WORKSPACE_DIRECTORY \
  GITHUB_OUTPUT GITHUB_ENV GITHUB_PATH GITHUB_STATE GITHUB_STEP_SUMMARY GITHUB_TOKEN GH_TOKEN \
  ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL \
  HARNESS_POOL_DIR HARNESS_POOL_LINE_TIMES HARNESS_POOL_SECONDS_PER_MINUTE HARNESS_POOL_DEADLINE_MS
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

fixture="$work/workspace"
root="$work/bazel-root"
mkdir -p "$fixture/.github/workflows" "$fixture/.github/ci" "$fixture/.github/scripts" "$work/registry"
cp "$repo/.bazelversion" "$fixture/.bazelversion"

# The Bazel install's own module file names bazel_tools' dependencies; `version` extracts the
# install under the output user root every Bazel of the fixture uses, so none extracts it again.
(cd "$fixture" && "$real_bazel" --batch --nohome_rc --nosystem_rc --output_user_root="$root" \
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
# Startup lines reach every Bazel of the fixture, the plan's query among them, which takes no
# flags of a group. No bazel-* links: groups run in output bases of their own at once. The ci
# configuration, which bazel-shards always names, passes the runtime identity and GOCACHE to the
# tests, as the repository's own .bazelrc does.
cat > "$fixture/.bazelrc" << RC
startup --output_user_root=$root
startup --host_jvm_args=-Xmx512m
common --registry=file://$work/registry
common --lockfile_mode=off
common --incompatible_autoload_externally=
common --host_platform=//:host
common --platforms=//:host
build --symlink_prefix=/
build --jobs=2
test --local_test_jobs=2
build --noshow_progress --color=no --curses=no
build:ci --verbose_failures
test:ci --test_env=LEGION_TEST_RUNTIME_ID
test:ci --test_env=GOCACHE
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
# Each test appends its pid to <name>.executions, and writes the moment it started and ended, the
# runtime identity and GOCACHE it was given, the FIXTURE_GROUP its group's --test_env gives it and
# its own directory, which is under the output base of the Bazel that ran it; block waits for the
# release file first.
cat > "$fixture/test.sh" << 'SH'
#!/usr/bin/env bash
set -euo pipefail
name=${TEST_TARGET##*:}
echo "$$" >> "$CONTROL_DIR/$name.executions"
date +%s.%N > "$CONTROL_DIR/$name.started"
echo "$LEGION_TEST_RUNTIME_ID" > "$CONTROL_DIR/$name.runtime"
echo "$GOCACHE" > "$CONTROL_DIR/$name.gocache"
echo "$FIXTURE_GROUP" > "$CONTROL_DIR/$name.group"
pwd -P > "$CONTROL_DIR/$name.where"
if [ "$name" = block ]; then
  until [ -e "$CONTROL_DIR/release" ]; do sleep 0.05; done
fi
date +%s.%N > "$CONTROL_DIR/$name.ended"
echo "fixture $name ran"
[ "$name" != fail ]
SH
chmod +x "$fixture/test.sh"
echo '# the image pins' > "$fixture/.github/ci-images.yaml"
echo '# the tool pins' > "$fixture/.github/ci-tools.yaml"

# The catalog: one configuration a unit, fixture-<unit>, whose group runs in an output base and
# writes its markers under units/<unit>, as a started group's catalog entry must.
configurations='[]'
add_unit() {
  local name=$1 legs=$2 dir="$work/units/$1"
  shift 2
  mkdir -p "$dir/control"
  configurations=$(jq -c --arg name "$name" --argjson legs "$legs" --arg dir "$dir" '. + [{
      name: ("fixture-" + $name), architecture: "x86-64", command: "test", execution: "bazel",
      startup_flags: ["--batch", ("--output_base=" + $dir + "/bazel-base"), "--host_jvm_args=-Xmx512m"],
      flags: ["--nocache_test_results", ("--test_env=CONTROL_DIR=" + $dir + "/control"),
        ("--test_env=FIXTURE_GROUP=fixture-" + $name)],
      executor: {workflow: ".github/workflows/fixture.yaml", job: "fixture",
        matrix: [range(1; $legs + 1) | {leg: .}], deadline_minutes: 5, runner: "ubuntu-24.04"},
      pattern_sets: [{from: ("fixture/" + $name), patterns: $ARGS.positional}]}]' \
    --args "$@" <<< "$configurations")
}
# run's second leg takes no target: its one target goes to leg 1.
add_unit run 2 //:pass
add_unit failing 1 //:fail
add_unit started 1 //:block
add_unit failed 1 //:fail
add_unit cancelled 1 //:pass //:block
jq '{configurations: .}' <<< "$configurations" > "$fixture/.github/ci/configurations.json"
# The router and the executor workflow the catalog names, whose job names each unit in a
# CONFIGURED_GROUP entry, as bazel-shards plan's catalog reader requires; a placement policy that
# holds nothing back; and the placement reader with the modules it reads, which bazel-shards plan
# runs from the checkout's own .github/scripts. The fixture is a git repository of one commit,
# whose head the plan names.
cat > "$fixture/.github/workflows/ci.yaml" << 'YAML'
on: merge_group
jobs:
  fixture:
    uses: ./.github/workflows/fixture.yaml
    with:
      job: fixture
YAML
{
  cat << 'YAML'
on:
  workflow_call:
    inputs:
      job:
        type: string
        required: true
jobs:
  fixture:
    runs-on: ubuntu-24.04
    timeout-minutes: 5
    strategy:
      matrix:
        leg: [1, 2]
    env:
YAML
  jq -r '.configurations | to_entries[] |
    "      CONFIGURED_GROUP\(if .key == 0 then "" else "_\(.key + 1)" end): \(.value.pattern_sets[0].from)"' \
    "$fixture/.github/ci/configurations.json"
  printf '    steps:\n      - run: "true"\n'
} > "$fixture/.github/workflows/fixture.yaml"
echo '{}' > "$fixture/.github/ci/pull-request-held-back.json"
for file in ci_ok_classes.py ci-ok-classes.jq workflow_expressions.py workflow_conditions.py; do
  cp "$script_dir/$file" "$fixture/.github/scripts/"
done
git -C "$fixture" init -q
git -C "$fixture" add -A
git -C "$fixture" -c user.name=fixture -c user.email=fixture@example.invalid commit -q -m fixture
head=$(git -C "$fixture" rev-parse HEAD)
runtime_id=$(cd "$fixture" && sha256sum -- .github/workflows/fixture.yaml .github/ci-images.yaml .github/ci-tools.yaml | sha256sum)
runtime_id=${runtime_id%% *}

# The composite action's runner: argv is the action's directory, the directory of
# workflow_expressions.py, the inputs as JSON, the directory of artifacts to download, the one to
# upload into, and the record to write. It runs from the job's workspace in the job's environment.
cat > "$work/runner.py" << 'PY'
"""Runs a composite action's steps as a GitHub runner runs them. Each step's `if:` and `env:` are
read with the shared expression reader, and a step after a failed one runs only when its `if:`
calls a status function, as GitHub reads an `if:` with none as `success() && <if>`. A `run:` step
gets GITHUB_ACTION_PATH and a fresh GITHUB_OUTPUT, whose lines become its outputs, and runs as
GitHub's bash runs a script, `bash --noprofile --norc -eo pipefail <file>`. Of `uses:` steps it
models download-artifact and upload-artifact, each a copy of a directory, and refuses any other.
The record holds each step's outcome and outputs, and the action's outputs; the exit status is 1
when a step failed without continue-on-error."""
import json
import os
import re
import shutil
import subprocess
import sys
from pathlib import Path

import yaml

action_dir, scripts, given, downloads, uploads, record = sys.argv[1:7]
sys.path.insert(0, scripts)
from workflow_expressions import Evaluator, evaluated_env, interpolate, runs, text_of  # noqa: E402

STATUS = re.compile(r"\b(?:always|success|failure|cancelled)\s*\(", re.I)


def outputs_of(path):
    values, lines, at = {}, Path(path).read_text().splitlines(), 0
    while at < len(lines):
        name, equals, value = lines[at].partition("=")
        if "<<" in name:
            name, delimiter = lines[at].split("<<", 1)
            body, at = [], at + 1
            while lines[at] != delimiter:
                body.append(lines[at])
                at += 1
            values[name] = "\n".join(body)
        elif equals:
            values[name] = value
        at += 1
    return values


def uses(step, evaluator, where):
    name = str(step["uses"]).split("@")[0]
    given = {str(k): text_of(interpolate(v, evaluator)) for k, v in (step.get("with") or {}).items()}
    if name == "actions/download-artifact":
        source = Path(downloads, given["name"])
        if not source.is_dir():
            print(f"::error::runner: no artifact {given['name']} to download", file=sys.stderr)
            return 1
        for path in sorted(source.rglob("*")):
            target = Path(given["path"], path.relative_to(source))
            if path.is_dir():
                target.mkdir(parents=True, exist_ok=True)
            else:
                target.parent.mkdir(parents=True, exist_ok=True)
                target.unlink(missing_ok=True)
                shutil.copy2(path, target)
        return 0
    if name == "actions/upload-artifact":
        source, target = Path(given["path"]), Path(uploads, given["name"])
        if not source.exists():
            return 0 if given.get("if-no-files-found") == "ignore" else 1
        if target.exists():
            if given.get("overwrite") != "true":
                return 1
            subprocess.run(["chmod", "-R", "u+w", str(target)], check=True)
            shutil.rmtree(target)
        shutil.copytree(source, target)
        return 0
    sys.exit(f"runner: {where} uses {name}, which this runner does not model")


action = yaml.safe_load(Path(action_dir, "action.yml").read_text())
inputs = {str(k): text_of((v or {}).get("default", "")) for k, v in action["inputs"].items()}
passed = json.loads(given)
if set(passed) - set(inputs):
    sys.exit(f"runner: the action declares no input {sorted(set(passed) - set(inputs))}")
inputs.update(passed)
context = {"inputs": inputs, "runner": {"temp": os.environ["RUNNER_TEMP"]}, "steps": {}}
files = Path(os.environ["RUNNER_TEMP"], "_runner_file_commands")
files.mkdir(parents=True, exist_ok=True)
failed, steps = False, []
for index, step in enumerate(action["runs"]["steps"]):
    where = step.get("name") or step.get("id") or step.get("uses")
    evaluator = Evaluator(context, failure=failed)
    outputs, outcome, code = {}, "skipped", None
    if runs(step, evaluator, where) and (not failed or STATUS.search(str(step.get("if", "")))):
        if "run" in step:
            if step.get("shell") != "bash":
                sys.exit(f"runner: {where} runs a shell other than bash")
            script, output = files / f"step-{index}.sh", files / f"set_output_{index}"
            script.write_text(step["run"])
            output.write_text("")
            env = dict(os.environ, **evaluated_env(step, evaluator),
                       GITHUB_ACTION_PATH=action_dir, GITHUB_OUTPUT=str(output))
            code = subprocess.run(["bash", "--noprofile", "--norc", "-eo", "pipefail", str(script)],
                                  env=env).returncode
            outputs = outputs_of(output)
        else:
            code = uses(step, evaluator, where)
        outcome = "success" if code == 0 else "failure"
        failed = failed or (code != 0 and not step.get("continue-on-error"))
    if step.get("id"):
        context["steps"][step["id"]] = {"outputs": outputs, "outcome": outcome}
    steps.append({"name": where, "id": step.get("id"), "outcome": outcome, "code": code, "outputs": outputs})
values = {str(k): text_of(interpolate((v or {}).get("value", ""), Evaluator(context)))
          for k, v in (action.get("outputs") or {}).items()}
Path(record).write_text(json.dumps({"steps": steps, "outputs": values}))
sys.exit(1 if failed else 0)
PY

# Each call of bazel-shards and of Bazel leaves its arguments, one a NUL-ended record, in
# calls/<command>/<call>.args and its environment in <call>.env, and then runs the real command.
mkdir -p "$work/bin" "$work/shim" "$work/calls/bazel" "$work/calls/shards"
recorder() {
  cat > "$1" << SH
#!/usr/bin/env bash
call=\$(mktemp "$work/calls/$2/XXXXXX")
printf '%s\0' "\$@" > "\$call.args"
env -0 > "\$call.env"
exec "$3" "\$@"
SH
  chmod +x "$1"
}
recorder "$work/bin/bazel-shards" shards "$shards_bin"
recorder "$work/shim/bazel" bazel "$real_bazel"

# The job's environment every step takes. The plan's producer attempt is 1, and the steps run in
# attempt 2 of the same run, as a failed-only rerun does.
export GITHUB_RUN_ID=9 GITHUB_RUN_ATTEMPT=2 GOCACHE="$work/the-step-gocache"
export HARNESS_POOL_SLOTS=2 HARNESS_POOL_POLL=0.05
export BAZEL_SHARDS="$work/bin/bazel-shards" BAZEL_TEST_VERDICT_READER=$reader_bin

# job <name>: a job of its own, with its runner directory (RUNNER_TEMP, whose harness-pool is the
# job's pool), its step summary and its uploaded artifacts, in the fixture's workspace.
job() {
  job_dir="$work/jobs/$1"
  export RUNNER_TEMP="$job_dir/temp" GITHUB_STEP_SUMMARY="$job_dir/summary" GITHUB_WORKSPACE=$fixture
  mkdir -p "$RUNNER_TEMP" "$job_dir/uploaded"
  touch "$GITHUB_STEP_SUMMARY"
  pool_dir="$RUNNER_TEMP/harness-pool"
}
# action <unit> <leg> [<input>=<value>...]: the action's steps for fixture/<unit>, leg <leg>, with
# the inputs an executor's step passes (job, workflow, changes, unit and leg) and the others
# given; sets status, output (both streams of every step) and out, the leg's directory.
action() {
  local unit=$1 leg=$2 pair inputs
  shift 2
  inputs=$(jq -nc --arg unit "$unit" --arg leg "$leg" '{job: "fixture", workflow: ".github/workflows/fixture.yaml",
    changes: ({result: "success", outputs: {}} | tojson), unit: $unit, leg: $leg}')
  for pair; do
    inputs=$(jq -c --arg name "${pair%%=*}" --arg value "${pair#*=}" '.[$name] = $value' <<< "$inputs")
  done
  out="$RUNNER_TEMP/bazel-test/fixture-$unit-$leg"
  status=0
  output=$(cd "$GITHUB_WORKSPACE" && timeout 180 python3 "$work/runner.py" "$action_dir" "$script_dir" "$inputs" \
    "$work/downloads" "$job_dir/uploaded" "$job_dir/record.json" 2>&1) || status=$?
}
collect() { action "$1" "$2" mode=collect; }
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
# outcomes: each step's outcome in the last action call, in the action's order, by id or name.
outcomes() { jq -r '[.steps[] | "\(.id // .name | split("@")[0]): \(.outcome)"] | join(", ")' "$job_dir/record.json"; }
step_output() { jq -r --arg id "$1" --arg name "$2" '.steps[] | select(.id == $id) | .outputs[$name] // ""' "$job_dir/record.json"; }
# step_code <id>: the exit status of that step in the last action call.
step_code() { jq -r --arg id "$1" '.steps[] | select(.id == $id) | .code' "$job_dir/record.json"; }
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
# lines_of <file>: the number of lines of the file, 0 for none.
lines_of() { if [[ -f $1 ]]; then wc -l < "$1"; else echo 0; fi; }
# results <name> <status>: the leg's test-results.jsonl holds one result of //:<name>, executed with
# that status; its testlogs copy holds that target's own test.log; and that copy is the file the
# BEP file names by its file:// test.log URI. A BEP line cut short by a run still writing it is
# skipped.
results() {
  local uri
  uri=$(jq -rR --arg label "//:$1" 'fromjson? | select(.id.testResult.label == $label) |
    .testResult.testActionOutput[]? | select(.name == "test.log") | .uri' "$out/bep.json" 2> /dev/null || true)
  if jq -se --arg status "$2" --arg label "//:$1" \
    '[.[] | select(.id.label == $label)] | length == 1 and .[0].status == $status and .[0].execution == "executed"' \
    "$out/test-results.jsonl" > /dev/null 2>&1 &&
    grep -qx "fixture $1 ran" "$out/testlogs/$1/test.log" 2> /dev/null &&
    [[ $uri == file:///* && $uri != *$'\n'* ]] && cmp -s "${uri#file://}" "$out/testlogs/$1/test.log"; then
    echo true
  else
    echo false
  fi
}
# uploaded <file>...: the leg's artifact, bazel-bep-fixture-<unit>-<leg>, holds each file of the
# leg's directory, with its bytes.
uploaded() {
  local file
  for file; do
    if ! cmp -s "$out/$file" "$job_dir/uploaded/bazel-bep-${out##*/}/$file"; then
      echo false
      return
    fi
  done
  echo true
}
# bep_holds <label>: the leg's BEP file holds a test result of that label.
bep_holds() { yes_if jq -eR --arg label "$1" 'fromjson? | select(.id.testResult.label == $label) | true' "$out/bep.json"; }
# no_pass: nothing in the leg's directory says a test passed.
no_pass() {
  if [[ -f $out/test-results.jsonl ]] && jq -e 'select(.status == "PASSED")' "$out/test-results.jsonl" > /dev/null; then
    echo false
  else
    echo true
  fi
}
# running: the pool's first entry's session, which the pool recorded, still holds a process.
running() {
  if [[ -s $pool_dir/000.session ]]; then
    yes_if pgrep -s "$(< "$pool_dir/000.session")"
  else
    echo false
  fi
}
# base_running <unit>: a process of the machine runs Bazel in that unit's output base.
base_running() { yes_if pgrep -f -- "--output_base=$work/units/$1/bazel-base"; }
# matching <bazel | shards> <argument>...: each recorded call of that command that had every
# argument given among its own, by its record without .args, one a line.
matching() {
  local kind=$1 file argument found
  shift
  for file in "$work/calls/$kind"/*.args; do
    [[ -e $file ]] || continue
    found=true
    for argument; do
      if ! grep -qzxF -- "$argument" "$file"; then
        found=false
        break
      fi
    done
    if $found; then
      echo "${file%.args}"
    fi
  done
}
# calls <bazel | shards> <argument>...: how many such calls there were.
calls() { matching "$@" | wc -l; }
# call_of <bazel | shards> <argument>...: the one such call's record.
call_of() { matching "$@" | tail -n 1; }
# arguments <record>: the call's arguments, one a line.
arguments() { tr '\0' '\n' < "$1.args"; }
# group_args <unit>: the startup flags, the command and the flags its catalog entry gives that
# unit's group, in the order bazel-shards puts them before the evidence flags it adds, one a line.
group_args() {
  jq -r --arg name "fixture-$1" '.configurations[] | select(.name == $name) |
    .startup_flags + [.command, "--config=ci"] + .flags | .[]' "$fixture/.github/ci/configurations.json"
}
# starts_with <text> <prefix>: true when the text's first lines are the prefix's lines.
starts_with() { is "$(head -n "$(wc -l <<< "$2")" <<< "$1")" "$2"; }
# printed_line <unit> <text>: true when the text holds the line bazel-shards prints for the group
# before it runs Bazel, `bazel-shards: fixture-<unit>: bazel <its arguments>`, beginning with the
# group's catalog arguments.
printed_line() {
  local prefix line
  prefix="bazel-shards: fixture-$1: bazel $(group_args "$1" | paste -sd ' ') "
  while IFS= read -r line; do
    if [[ $line == "$prefix"* ]]; then
      echo true
      return
    fi
  done <<< "$2"
  echo false
}
# fingerprint <file>: its bytes' digest and the moment it was last written, so a rewrite of the
# same bytes shows.
fingerprint() { echo "$(sha256sum < "$1") $(stat -c %y "$1")"; }
oidc_token=fixture-oidc-token-sentinel
oidc_url=https://oidc.invalid/fixture-request-sentinel
visible=fixture-visible-sentinel
# with_oidc <command>...: the command with the two request variables a job of `id-token: write`
# gives each step, and beside them FIXTURE_VISIBLE, which nothing removes: it shows that a record
# that lacks the two would have held them.
with_oidc() { ACTIONS_ID_TOKEN_REQUEST_TOKEN=$oidc_token ACTIONS_ID_TOKEN_REQUEST_URL=$oidc_url FIXTURE_VISIBLE=$visible "$@"; }
# no_oidc <path>...: neither request variable name nor either fake value occurs in these files or
# directories. A missing or unreadable file fails too; grep's only passing status here is 1.
no_oidc() {
  local status=0
  grep -raF -e ACTIONS_ID_TOKEN_REQUEST_TOKEN -e ACTIONS_ID_TOKEN_REQUEST_URL \
    -e "$oidc_token" -e "$oidc_url" -- "$@" > /dev/null 2>&1 || status=$?
  is "$status" 1
}
# shows_visible <environment file>: the NUL-separated environment holds FIXTURE_VISIBLE.
shows_visible() { yes_if grep -qzxF "FIXTURE_VISIBLE=$visible" "$1"; }

echo "case: plan"
# The run's plan, made as the changes job makes a merge group's: Bazel's query of the catalog's
# patterns and the placement reader, in attempt 1 of run 9.
mkdir -p "$work/downloads/configured-plan"
plan="$work/downloads/configured-plan/configured-plan.json"
echo '{}' > "$work/event.json"
status=0
output=$(cd "$fixture" && GITHUB_RUN_ATTEMPT=1 timeout 300 "$shards_bin" plan --configurations .github/ci/configurations.json \
  --workflow .github/workflows/ci.yaml --registry-mode head --base HEAD --event-name merge_group \
  --event-path "$work/event.json" --out "$plan" 2>&1) || status=$?
(cd "$fixture" && "$real_bazel" shutdown > /dev/null 2>&1) || true
expect 0 "bazel-shards plans the fixture's catalog"
if [[ $status != 0 ]]; then
  summary "bazel-test's run, start and collect modes (no plan, so no case ran)"
fi
plan_digest=$(sha256sum < "$plan")
plan_digest=${plan_digest%% *}
check "the plan names the fixture's head, run 9, producer attempt 1 and the merge group" \
  "$(yes_if jq -e --arg head "$head" '.head == $head and .run_id == "9" and .run_attempt == "1" and .event == "merge_group"' "$plan")"
check "  and each unit's legs, run's second taking no target" \
  "$(is "$(jq -c '[.entries[] | [.entry, .selected, .groups[0].count]]' "$plan")" \
    '[["fixture-run-1",true,1],["fixture-run-2",false,0],["fixture-failing-1",true,1],["fixture-started-1",true,1],["fixture-failed-1",true,1],["fixture-cancelled-1",true,2]]')"
# From here every step finds the recording Bazel first on PATH.
export PATH="$work/shim:$PATH"

echo "case: start"
job started
started_began=$(date +%s.%N)
with_oidc action started 1 mode=start
started_out=$out started_control="$work/units/started/control"
printf '%s\n' "$output" > "$work/started-output.log"
expect 0 "start of a leg whose test waits for its release returns"
check "  before its test ended, which it cannot until the release this harness writes later" \
  "$(absent "$started_control/block.ended" "$started_control/release")"
check "it printed the leg's line and its targets, as a run does" \
  "$(contains "$output" '^bazel-test: fixture/started leg 1 of 1 runs 1 target(s):$')"
check "  and the target itself" "$(contains "$output" '^//:block$')"
check "it queued the entry 'bazel fixture/started leg 1' and wrote that name to the leg's queued record" \
  "$(is "$(cat "$pool_dir/000.name")/$(cat "$out/queued")" "bazel fixture/started leg 1/bazel fixture/started leg 1")"
check "only the download and the run step ran: no collection, no evidence step, no upload" \
  "$(is "$(outcomes)" "download: success, run: success, collect: skipped, Keep each target's test.xml, test.log and outputs beside the BEP file: skipped, Keep each Go test target's test2json events: skipped, actions/upload-artifact: skipped")"
check "  so it kept no test-results.jsonl, testlogs or artifact" \
  "$(absent "$out/test-results.jsonl" "$out/testlogs" "$job_dir/uploaded/bazel-bep-fixture-started-1")"
check "the queued run's test runs" "$(appears "$started_control/block.started")"
check "  in the entry's own session, which still runs, with no exit status" \
  "$(is "$(running)/$(absent "$pool_dir/000.exit")" true/true)"
# The pool's recorder took the start step's environment when the step queued it.
read -r recorder_pid _ < "$pool_dir/000.pid" || recorder_pid=
tr '\0' '\n' < "/proc/$recorder_pid/environ" > "$job_dir/recorder.environment" 2> /dev/null || true
started_call=$(call_of shards run --source fixture/started)
started_plan="$RUNNER_TEMP/bazel-test-plan/fixture-started-1"
check "the queued command is the built bazel-shards' run of the leg from the start's copy of the plan, with the list's selection, the leg's directory and the workspace" \
  "$(is "$(arguments "$started_call")" "$(printf '%s\n' run --plan "$started_plan/configured-plan.json" \
    --workflow .github/workflows/fixture.yaml --source fixture/started --leg 1 --selection "$(jq -r .selection "$out/selection.json")" \
    --keep "$out" --verdict-reader "$reader_bin" --root "$fixture")")"
check "  a copy that holds the downloaded plan and its label files, byte for byte" \
  "$(yes_if diff -r "$RUNNER_TEMP/configured-plan" "$started_plan")"
check "bazel-shards printed the Bazel command of the group's catalog entry: its startup flags, then test and its flags" \
  "$(printed_line started "$(cat "$pool_dir/000.log")")"
started_bazel=$(call_of bazel "--output_base=$work/units/started/bazel-base")
check "  and Bazel was called with them, once" \
  "$(is "$(calls bazel "--output_base=$work/units/started/bazel-base")/$(starts_with "$(arguments "$started_bazel")" "$(group_args started)")" 1/true)"
check "  with the evidence flags naming the leg's directory" \
  "$(yes_if grep -qzxF -- "--build_event_json_file=$out/bep.json" "$started_bazel.args")"
check "  and the target pattern file of the start's copy of the plan" \
  "$(yes_if grep -qzxF -- "--target_pattern_file=$started_plan/$(jq -r '.entries[] | select(.entry == "fixture-started-1") | .groups[0].labels_file' "$plan")" "$started_bazel.args")"
check "the test ran under the group's own output base, with the --test_env of its flags" \
  "$(is "$(cat "$started_control/block.group")/$(yes_if grep -q "^$(cd "$work/units/started/bazel-base" && pwd -P)/execroot/" "$started_control/block.where")" fixture-started/true)"
check "  and the start step's GOCACHE and runtime identity" \
  "$(is "$(cat "$started_control/block.gocache")/$(cat "$started_control/block.runtime")" "$GOCACHE/$runtime_id")"
check "while it runs, a Bazel process holds the group's output base" "$(base_running started)"
started_temp=$RUNNER_TEMP

echo "case: run and list-only, in the foreground while the start's test waits"
job run
with_oidc action run 1 list-only=true
run_out=$out run_control="$work/units/run/control"
expect 0 "list-only of the leg passes"
check "it set the outputs labels and command, and the action's labels" \
  "$(is "$(step_output run labels)/$(step_output run command)/$(jq -r .outputs.labels "$job_dir/record.json")" '["//:pass"]/test/["//:pass"]')"
check "  and wrote targets.txt, and selection.json with the plan's digest, which listed.json keeps" \
  "$(is "$(cat "$out/targets.txt")/$(jq -c '[.entry, .selected, .labels, .selection, .command, .workflow, .plan_run_attempt]' "$out/selection.json")/$(yes_if cmp -s "$out/selection.json" "$out/listed.json")" \
    "//:pass/[\"fixture-run-1\",true,[\"//:pass\"],\"$plan_digest\",\"test\",\".github/workflows/fixture.yaml\",\"1\"]/true")"
check "list-only ran nothing: no Bazel, no test, no run of bazel-shards, no pool, no evidence step" \
  "$(is "$(calls bazel "--output_base=$work/units/run/bazel-base")/$(calls shards run --source fixture/run)/$(absent "$run_control/pass.executions" "$out/bep.json" "$out/invocation.json" "$pool_dir" "$job_dir/uploaded/bazel-bep-fixture-run-1")/$(outcomes)" \
    "0/0/true/download: success, run: success, collect: skipped, Keep each target's test.xml, test.log and outputs beside the BEP file: skipped, Keep each Go test target's test2json events: skipped, actions/upload-artifact: skipped")"
with_oidc action run 1
expect 0 "the run step with no mode, after list-only, runs the leg and passes"
run_output=$output
check "it printed the leg's line and its targets before Bazel ran them" \
  "$(contains "$output" '^bazel-test: fixture/run leg 1 of 2 runs 1 target(s):$')"
check "  and the target itself" "$(contains "$output" '^//:pass$')"
check "it set the same outputs labels and command" "$(is "$(step_output run labels)/$(step_output run command)" '["//:pass"]/test')"
check "it ran bazel-shards with the selection list-only listed" \
  "$(is "$(calls shards run --source fixture/run --selection "$plan_digest")/$(calls shards run --source fixture/run)" 1/1)"
check "bazel-shards printed and ran the Bazel command of the group's catalog entry" \
  "$(is "$(printed_line run "$output")/$(starts_with "$(arguments "$(call_of bazel "--output_base=$work/units/run/bazel-base")")" "$(group_args run)")" true/true)"
check "the test ran once, with the run step's runtime identity" \
  "$(is "$(lines_of "$run_control/pass.executions")/$(cat "$run_control/pass.runtime")" "1/$runtime_id")"
check "  under its own group's output base and --test_env, not the started group's, which the start's test recorded" \
  "$(is "$(cat "$run_control/pass.group")/$(yes_if grep -q "^$(cd "$work/units/run/bazel-base" && pwd -P)/execroot/" "$run_control/pass.where")/$(cat "$started_control/block.group")" fixture-run/true/fixture-started)"
check "verdict.json says PASS and complete, and the BEP file says the build finished" \
  "$(is "$(jq -c '[.outcome, .complete]' "$out/verdict.json")/$(yes_if jq -se 'any(.[]; .id.buildFinished != null)' "$out/bep.json")" '["PASS",true]/true')"
check "the evidence steps ran and kept the target's executed, passed result and its test.log" "$(results pass PASSED)"
check "  beside the leg's targets, its empty executed list and its one invocation in the Go events" \
  "$(is "$(cat "$RUNNER_TEMP/go-test-events/bazel/fixture-run-1/targets.txt")/$(lines_of "$RUNNER_TEMP/go-test-events/bazel/fixture-run-1/executed.jsonl")/$(jq -s 'map(select(.name == "fixture-run-1")) | length' "$RUNNER_TEMP/go-test-events/bazel/invocations.jsonl")/$(yes_if cmp -s "$out/bep.json" "$RUNNER_TEMP/go-test-events/bazel/fixture-run-1/bep.json")" "//:pass/0/1/true")"
check "it uploaded the leg's directory as bazel-bep-fixture-run-1" \
  "$(uploaded bep.json invocation.json selection.json targets.txt verdict.json testlogs/pass/test.log)"
foreground_ended=$(cat "$run_control/pass.ended" 2> /dev/null || true)
check "it ended while the started test still waits, its entry running with no exit status" \
  "$(is "$(absent "$started_control/block.ended")/$(RUNNER_TEMP=$started_temp pool_dir="$started_temp/harness-pool" running)/$(absent "$started_temp/harness-pool/000.exit")" true/true/true)"
action run 2
expect 0 "the run of a leg that takes no target passes"
check "  printing no line of targets, and running no Bazel, as bazel-shards says" \
  "$(is "$(contains "$output" '^bazel-test: fixture/run leg 2')/$(contains "$output" '^fixture-run-2: complete manifest requests no work for this entry$')/$(calls bazel "--output_base=$work/units/run/bazel-base")" false/true/1)"
job failing
action failing 1
expect 1 "the run of a leg whose test fails fails"
check "  in its run step, which exited 1 as bazel-shards did, while the evidence steps and the upload still ran" \
  "$(is "$(step_code run)/$(outcomes)" "1/download: success, run: failure, collect: skipped, Keep each target's test.xml, test.log and outputs beside the BEP file: success, Keep each Go test target's test2json events: success, actions/upload-artifact: success")"
check "  and kept the target's executed, failed result and its test.log" "$(results fail FAILED)"
check "  and a verdict of FAIL" "$(is "$(jq -r .outcome "$out/verdict.json")" FAIL)"
job refusals
action run 1 list-only=true mode=start
expect 1 "list-only with the mode start is refused"
check "  by name, before it lists" \
  "$(is "$(contains "$output" '^::error::bazel-test: list-only reads a leg.s targets for a later run step, so it takes the mode run, not start$')/$(absent "$out")" true/true)"
action run 1 list-only=true mode=collect
expect 1 "list-only with the mode collect is refused"
check "  by the collect step, by name" \
  "$(is "$(contains "$output" '^::error::bazel-test: list-only reads a leg.s targets for a later run step, so it takes the mode run, not collect$')/$(outcomes)" \
    "true/download: skipped, run: skipped, collect: failure, Keep each target's test.xml, test.log and outputs beside the BEP file: skipped, Keep each Go test target's test2json events: skipped, actions/upload-artifact: skipped")"
action run 1 mode=wrong
expect 1 "an unknown mode is refused"
check "  by name, before it lists" \
  "$(is "$(contains "$output" "^::error::bazel-test: mode is 'wrong', and a leg is run, started or collected")/$(absent "$out")" true/true)"
action run 1 mode=Collect
expect 1 "a mode that the conditions read as collect, and is not collect as written, is refused"
check "  by the collect step, by name, with nothing listed" \
  "$(is "$(contains "$output" "^::error::bazel-test: mode is 'Collect', and a leg is run, started or collected")/$(absent "$out")" true/true)"
check "no refusal ran Bazel or bazel-shards' run" \
  "$(is "$(calls bazel "--output_base=$work/units/run/bazel-base")/$(calls shards run --source fixture/run)" 1/2)"

echo "case: collect"
job started
out=$started_out
shards_calls=$(calls shards --source fixture/started)
selection_before=$(fingerprint "$out/selection.json" 2> /dev/null || true)
collect started 1
expect 1 "collect while the started run still runs fails"
check "  naming it unfinished" \
  "$(contains "$output" '^::error::bazel-test: fixture/started leg 1 is unfinished: its pool entry 000 has no exit status')"
check "  and keeps no pass" "$(no_pass)"
HARNESS_POOL_DIR="$job_dir/another-pool" collect started 1
expect 1 "collect of a leg whose pool holds no entry of its queued name fails"
check "  saying so" "$(contains "$output" "but the pool under $job_dir/another-pool holds no entry of that name")"
# A later step of the job downloads the plan in place again while the started run still runs;
# deleting the job's downloaded plan stands for that. After its test ends, the run reads the leg's
# labels once more, as the verdict reader's --requested, so it passes only from a copy of its own.
rm -rf -- "$RUNNER_TEMP/configured-plan"
check "the job's downloaded plan is deleted while the started test waits, the start's copy kept" \
  "$(is "$(absent "$RUNNER_TEMP/configured-plan" "$started_control/block.ended")/$(yes_if test -s "$started_plan/configured-plan.json")" true/true)"
touch "$started_control/release"
wait_pool
expect 0 "the pool's wait passes once the released test ends, with the job's downloaded plan gone"
check "the started test began before the foreground test ended, and ended after it" \
  "$(awk -v a="$(cat "$started_control/block.started")" -v b="$foreground_ended" -v c="$(cat "$started_control/block.ended")" \
    'BEGIN { print (a < b && b < c) ? "true" : "false" }')"
awk -v a="$started_began" -v b="$foreground_ended" -v c="$(cat "$started_control/block.ended")" \
  'BEGIN { printf "  the foreground test ended %.1f s after the start began, the started test %.1f s after it\n", b - a, c - b }'
check "no Bazel process of the group's output base is left: the run took --batch" "$(is "$(base_running started)" false)"
check "its BEP file says the build finished, and verdict.json says PASS and complete, in the leg's directory" \
  "$(is "$(yes_if jq -se 'any(.[]; .id.buildFinished != null)' "$out/bep.json")/$(jq -c '[.outcome, .complete]' "$out/verdict.json")" 'true/["PASS",true]')"
with_oidc collect started 1
expect 0 "collect passes the entry that exited 0"
check "  saying so" \
  "$(contains "$output" '^bazel-test: fixture/started leg 1 passed: its Bazel command, pool entry 000, exited 0$')"
check "  and its evidence steps keep the run's executed, passed result and its test.log" "$(results block PASSED)"
check "  and the BEP file, its copy beside the events" \
  "$(yes_if cmp -s "$out/bep.json" "$RUNNER_TEMP/go-test-events/bazel/fixture-started-1/bep.json")"
check "  and upload the leg's directory, its queued record and invocation.json among it" \
  "$(uploaded bep.json invocation.json queued selection.json verdict.json testlogs/block/test.log)"
check "collect is no second run: it downloaded and listed nothing, and called neither bazel-shards nor Bazel" \
  "$(is "$(outcomes | cut -d, -f1-3)/$(calls shards --source fixture/started)/$(calls bazel "--output_base=$work/units/started/bazel-base")" \
    "download: skipped, run: skipped, collect: success/$shards_calls/1")"
check "  where the start's one list and the queued run were each recorded" \
  "$(is "$(calls shards list --source fixture/started)/$(calls shards run --source fixture/started)" 1/1)"
check "  and the test ran once, with selection.json as the start left it and no listed.json" \
  "$(is "$(lines_of "$started_control/block.executions")/$(fingerprint "$out/selection.json")/$(absent "$out/listed.json")" "1/$selection_before/true")"
(cd "$fixture" && "$pool" start "bazel fixture/started leg 1" true > /dev/null)
wait_pool
expect 0 "a second pool entry of the same name, queued and waited for, passes"
collect started 1
expect 1 "  and collect then fails"
check "  saying it cannot tell which is its run" \
  "$(contains "$output" "^::error::bazel-test: the pool under $pool_dir holds more than one entry named 'bazel fixture/started leg 1'")"

job failed
action failed 1 mode=start
expect 0 "start of a leg whose test fails returns"
wait_pool
expect 1 "the pool's wait fails"
check "  naming the entry" "$(contains "$output" '^::error title=bazel fixture/failed leg 1::exited 1 ')"
collect failed 1
expect 1 "collect fails the entry that exited 1"
check "  naming the leg and the status" \
  "$(contains "$output" '^::error::bazel-test: fixture/failed leg 1 failed: its Bazel command, pool entry 000, exited 1$')"
check "  and its evidence steps, run after the failed judgement, keep the executed, failed result and the test.log its BEP file names" \
  "$(results fail FAILED)"
check "  in the uploaded leg, with a verdict of FAIL" \
  "$(is "$(jq -r .outcome "$job_dir/uploaded/bazel-bep-fixture-failed-1/verdict.json")/$(yes_if cmp -s "$out/testlogs/fail/test.log" "$job_dir/uploaded/bazel-bep-fixture-failed-1/testlogs/fail/test.log")" FAIL/true)"

job cancelled
cancelled_control="$work/units/cancelled/control"
action cancelled 1 mode=start
expect 0 "start of a leg of two targets, one passing and one waiting, returns"
check "its passing test ends while the other waits" \
  "$(is "$(appears "$cancelled_control/pass.ended")/$(appears "$cancelled_control/block.started")" true/true)"
tries=0
until [[ $(bep_holds //:pass) == true ]] || ((tries > 1200)); do
  sleep 0.05
  tries=$((tries + 1))
done
check "  and its BEP file holds that test's result" "$(bep_holds //:pass)"
# The job's cancellation: the pool judged as it is, with nothing waited for.
wait_pool --allow-none --now
expect 1 "the cancelled job's wait fails"
check "  naming the entry as still running" \
  "$(contains "$output" '^::error title=bazel fixture/cancelled leg 1::was still running after ')"
cp "$out/bep.json" "$work/partial-bep.json" 2> /dev/null || : > "$work/partial-bep.json"
partial_bytes=$(stat -c %s "$work/partial-bep.json")
collect cancelled 1
expect 1 "collect of the cancelled run fails"
check "  naming it unfinished" "$(contains "$output" '^::error::bazel-test: fixture/cancelled leg 1 is unfinished')"
check "  and its evidence steps keep the finished target's executed, passed result and the test.log its BEP file names" \
  "$(results pass PASSED)"
check "  and no result of the target still waiting" \
  "$(is "$(jq -s 'map(select(.id.label == "//:block")) | length' "$out/test-results.jsonl")" 0)"
check "  and upload the partial BEP file Bazel had written ($partial_bytes bytes)" \
  "$(is "$((partial_bytes > 0))/$(yes_if cmp -s -n "$partial_bytes" "$work/partial-bep.json" "$job_dir/uploaded/bazel-bep-fixture-cancelled-1/bep.json")" 1/true)"
# The leftover run is ended through the session the pool recorded for it. Bazel runs each test in
# a session of its own, out of that one's reach, so a KILL of the recorded session would end Bazel
# and leave its test running; an INT is Bazel's own cancel, which ends the test it runs before
# Bazel exits. A KILL then takes whatever of the session the INT left.
session=$(cat "$pool_dir/000.session" 2> /dev/null || true)
test_pid=$(cat "$cancelled_control/block.executions" 2> /dev/null || true)
pkill -INT -s "$session" 2> /dev/null || true
tries=0
while { pgrep -s "$session" > /dev/null || [[ -d /proc/$test_pid ]]; } && ((tries < 400)); do
  sleep 0.05
  tries=$((tries + 1))
done
pkill -KILL -s "$session" 2> /dev/null || true
check "interrupted through its session, every process of the cancelled run is gone, its waiting test among them" \
  "$(is "$(yes_if test -z "$(pgrep -s "$session")")/$(absent "/proc/$test_pid" "$cancelled_control/block.ended")" true/true)"
check "  and its recorder wrote the interrupted command's status" "$(appears "$pool_dir/000.exit")"

job never-started
collect run 1
expect 1 "collect of a leg no start chose targets for fails"
check "  saying there is no record of a start" \
  "$(contains "$output" '^::error::bazel-test: fixture/run leg 1 has no record of a start that chose its targets')"
job no-target
action run 2 mode=start
expect 0 "start of a leg that takes no target passes"
check "  saying it queues nothing, and writing an empty queued record and no pool" \
  "$(is "$(contains "$output" '^bazel-test: fixture/run leg 2 takes no target, so its start queues nothing$')/$(wc -c < "$out/queued")/$(cat "$out/targets.txt")/$(absent "$pool_dir")" true/0//true)"
collect run 2
expect 0 "its collection passes"
check "  saying the start queued nothing" \
  "$(contains "$output" '^bazel-test: fixture/run leg 2 took no target, so its start queued nothing and there is nothing to collect$')"
check "  and uploads the leg's selection" \
  "$(is "$(jq -c .labels "$job_dir/uploaded/bazel-bep-fixture-run-2/selection.json")" '[]')"

echo "case: identity"
for leg_out in "$run_out" "$started_out"; do
  unit=${leg_out##*/fixture-}
  unit=${unit%-1}
  check "the $unit run's invocation.json names the plan's head, run and attempt, this attempt, the digest, workflow, entry and configuration" \
    "$(is "$(jq -c . "$leg_out/invocation.json")" \
      "$(jq -nc --arg head "$head" --arg digest "$plan_digest" --arg unit "$unit" '{head: $head, run_id: "9", plan_run_attempt: "1",
        run_attempt: "2", plan_sha256: $digest, workflow: ".github/workflows/fixture.yaml", entry: "fixture-\($unit)-1",
        configuration: "fixture-\($unit)"}')")"
done
check "the start listed and queued one digest, the downloaded plan's, which the queued run's copy holds" \
  "$(is "$(jq -r .selection "$started_out/selection.json")/$(calls shards run --source fixture/started --selection "$plan_digest")/$(sha256sum < "$started_plan/configured-plan.json" | cut -d ' ' -f 1)" \
    "$plan_digest/1/$plan_digest")"
job other-run
GITHUB_RUN_ID=10 action started 1 mode=start
expect 1 "a start in another run than the plan's fails"
check "  as bazel-shards refuses the plan" "$(contains "$output" '^configured plan belongs to another run$')"
check "  queuing nothing and writing no queued record" "$(absent "$pool_dir" "$out/queued")"
collect started 1
expect 1 "  and its collection fails, not passing a leg with no target"
check "  saying no start chose the leg's targets" "$(contains "$output" 'has no record of a start that chose its targets')"
git clone -q "$fixture" "$work/other-head"
git -C "$work/other-head" -c user.name=fixture -c user.email=fixture@example.invalid commit -q --allow-empty -m other
other_head=$(git -C "$work/other-head" rev-parse HEAD)
job other-head
GITHUB_WORKSPACE="$work/other-head" action run 1
expect 1 "a run in a checkout of another head than the plan's fails"
check "  as bazel-shards refuses the plan, naming both" \
  "$(contains "$output" "^configured plan belongs to $head, checkout is $other_head$")"
job tampered
action run 1 list-only=true
expect 0 "list-only passes"
jq '.selection = "0000000000000000000000000000000000000000000000000000000000000000"' "$out/listed.json" > "$work/listed.json"
mv "$work/listed.json" "$out/listed.json"
action run 1
expect 1 "a run whose listed selection is not the plan's digest fails"
check "  as bazel-shards refuses it" "$(contains "$output" '^configured selection changed after list-only$')"
check "no refused run ran Bazel" "$(is "$(calls bazel "--output_base=$work/units/run/bazel-base")/$(calls bazel "--output_base=$work/units/started/bazel-base")" 1/1)"

echo "case: OIDC"
run_bazel=$(call_of bazel "--output_base=$work/units/run/bazel-base")
run_call=$(call_of shards run "$run_out")
check "the control: the variable set beside the two reaches the pool's recorder, the queued command and both Bazel calls" \
  "$(is "$(yes_if grep -qxF "FIXTURE_VISIBLE=$visible" "$work/jobs/started/recorder.environment")/$(shows_visible "$started_call.env")/$(shows_visible "$started_bazel.env")/$(shows_visible "$run_bazel.env")" true/true/true/true)"
check "neither request variable name nor value reaches the pool's recorder or the queued command's arguments and environment" \
  "$(no_oidc "$work/jobs/started/recorder.environment" "$started_call.args" "$started_call.env")"
check "  nor the run's call of bazel-shards" "$(no_oidc "$run_call.args" "$run_call.env")"
check "  nor Bazel's environment, in the run and in the start" "$(no_oidc "$run_bazel.env" "$started_bazel.env")"
check "  nor either group's output base, Bazel's own logs among it" \
  "$(no_oidc "$work/units/run/bazel-base" "$work/units/started/bazel-base")"
check "  nor the uploaded evidence of either leg" \
  "$(no_oidc "$work/jobs/run/uploaded" "$work/jobs/started/uploaded")"
check "  nor the start's pool, its log and line record among it" "$(no_oidc "$started_temp/harness-pool")"
printf '%s\n' "$run_output" > "$work/run-output.log"
check "  nor the output of the run's and the start's steps" "$(no_oidc "$work/run-output.log" "$work/started-output.log")"

awk -v a="$began" -v b="$(date +%s.%N)" 'BEGIN { printf "bazel-test.test.sh: %.1f s of wall time\n", b - a }'
summary "bazel-test's run, start and collect modes, with its real steps, harness-pool.sh, bazel-shards, bazel-cache and Bazel"
