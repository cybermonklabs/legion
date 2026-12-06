#!/usr/bin/env bash
# Tests for bazel/bazel-select.sh: the units the workflows write and the targets one leg of a unit
# runs, the two reads of .github/actions/bazel-test.
#
# Each row builds a small repository of its own: a router (ci.yaml), the workflows its jobs call,
# a workflow no job of it calls where a row needs one, and each sub-job's BAZEL_UNIT and
# BAZEL_TARGETS as the script's header writes them. Bazel is a stand-in that answers `bazel query`
# over the test targets the real query listed at a commit of this repository
# (bazel/testdata/select/tests.txt, and the two binaries this file names), and logs each query.
#
# No case reaches the network, starts a server or runs Bazel.
#
# Run from anywhere: bazel/bazel-select.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
select_script="$script_dir/bazel-select.sh"
testdata="$script_dir/testdata/select"
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../.github/scripts/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT

# The stand-in Bazel: `query --output=label --query_file=<file>` over the universe below, with
# the target patterns the units write (//a/..., //a:all, //a:b) and the operators the script
# builds a query of (+, -, tests(...), parentheses). STUB_FAIL makes every query fail. It logs
# every call to STUB_LOG, a query's text or any other command's words (which it refuses), so an
# empty log is a run that called no Bazel at all.
cat > "$work/bazel" <<'STUB'
#!/usr/bin/env python3
import os
import re
import sys
from pathlib import Path

args = sys.argv[1:]
log = Path(os.environ["STUB_LOG"])
if not args or args[0] != "query":
    with log.open("a") as handle:
        handle.write(f"bazel {' '.join(args)}\n")
    sys.exit(f"stand-in bazel: {args} is no query")
text = Path(next(a for a in args if a.startswith("--query_file="))[len("--query_file="):]).read_text().strip()
with log.open("a") as handle:
    handle.write(text + "\n")
if os.environ.get("STUB_FAIL"):
    sys.stderr.write("ERROR: the stand-in fails every query\n")
    sys.exit(7)
tests = {l for l in Path(os.environ["STUB_TESTS"]).read_text().splitlines() if l and not l.startswith("#")}
universe = tests | {"//packages/daemon/cmd/legion:legion", "//packages/envoy/cmd/dispatch:dispatch"}
tokens = re.findall(r'"[^"]*"|tests\(|\(|\)|\+|-', text)

def package(label):
    return label[2:].split(":", 1)[0]

def pattern(word):
    if word == "//...":
        return set(universe)
    if word.endswith("/..."):
        root = word[2:-4]
        return {l for l in universe if package(l) == root or package(l).startswith(root + "/")}
    if word.endswith(":all") or word.endswith(":*"):
        return {l for l in universe if package(l) == word[2:].rsplit(":", 1)[0]}
    label = word if ":" in word else f"{word}:{word.rsplit('/', 1)[-1]}"
    return {label} & universe

def parse(at):
    left, at = term(at)
    while at < len(tokens) and tokens[at] in "+-":
        operator = tokens[at]
        right, at = term(at + 1)
        left = left | right if operator == "+" else left - right
    return left, at

def term(at):
    token = tokens[at]
    if token == "tests(":
        inner, at = parse(at + 1)
        return inner & tests, at + 1
    if token == "(":
        inner, at = parse(at + 1)
        return inner, at + 1
    return pattern(token.strip('"')), at + 1

result, end = parse(0)
if end != len(tokens):
    sys.exit(f"stand-in bazel: cannot read {text!r}")
print("\n".join(sorted(result)))
STUB
chmod +x "$work/bazel"

# The router of every row: a ci.yaml with a job of each shape the units verb reads.
#   daemon-go      two units of one called workflow, one of them on three legs
#   text-checks    an inline job whose unit is in its own env:
#   pi-shared      a Bun package's unit
#   envoy-go-build a test unit, and a build unit in the same sub-job (BAZEL_UNIT_2)
#   envoy-go-checks, tool-fallback, tool-fallback-arm  units whose first target is the job's own
#                  _steps target
#   worker-image   a called workflow of its own
#   preview, dispatch-browser  two jobs that call one workflow, each with the job id it hands it
#   dispatch-two-builds  two units of one sub-job, each with its own _steps target
#   lint           a unit made of _steps targets alone
write_router() {
  local root=$1
  mkdir -p "$root/.github/workflows"
  cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: [pull_request, merge_group, workflow_dispatch, schedule]
jobs:
  changes:
    runs-on: ubuntu-24.04-arm
    steps:
      - run: "true"
  lint:
    needs: changes
    uses: ./.github/workflows/ci-job-lint.yaml
  daemon-go:
    needs: changes
    uses: ./.github/workflows/ci-job-daemon-go.yaml
  text-checks:
    needs: changes
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: text-checks/text-checks
      BAZEL_TARGETS: //packages/daemon/internal/textcheck:textcheck_test //tools/...
    steps:
      - run: "true"
  pi-shared:
    needs: changes
    uses: ./.github/workflows/ci-job-pi-shared.yaml
  envoy-go-build:
    needs: changes
    uses: ./.github/workflows/ci-job-envoy-go-build.yaml
  envoy-go-checks:
    needs: changes
    uses: ./.github/workflows/ci-job-envoy-go-checks.yaml
  tool-fallback:
    needs: changes
    uses: ./.github/workflows/ci-job-tool-fallback.yaml
  tool-fallback-arm:
    needs: changes
    uses: ./.github/workflows/ci-job-tool-fallback-arm.yaml
  worker-image:
    needs: changes
    uses: ./.github/workflows/worker-image.yaml
  preview:
    needs: changes
    uses: ./.github/workflows/dispatch-browser.yaml
    with:
      job: preview
  dispatch-browser:
    needs: changes
    uses: ./.github/workflows/dispatch-browser.yaml
    with:
      job: dispatch-browser
  dispatch-two-builds:
    needs: changes
    uses: ./.github/workflows/ci-job-dispatch-two-builds.yaml
YAML
  called "$root" ci-job-lint.yaml lint/go-notices "//.github/ci/jobs:lint_go_notices_steps //.github/ci/jobs:lint_release_paths_steps"
  cat > "$root/.github/workflows/ci-job-daemon-go.yaml" <<'YAML'
on: workflow_call
jobs:
  daemon-go-legs:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: daemon-go/legs[3]
      BAZEL_TARGETS: >-
        //packages/daemon/...
        -//packages/daemon/internal/daemon:all
        -//packages/daemon/cmd/legion:all
    steps:
      - run: "true"
  daemon-go-daemon:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: daemon-go/daemon
      BAZEL_TARGETS: //packages/daemon/internal/daemon:all //packages/daemon/cmd/legion:all
    steps:
      - run: "true"
YAML
  called "$root" ci-job-pi-shared.yaml pi-shared/pi-shared "//packages/pi-shared:all"
  cat > "$root/.github/workflows/ci-job-envoy-go-build.yaml" <<'YAML'
on: workflow_call
jobs:
  envoy-go-build:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: envoy-go-build/envoy-go-build
      BAZEL_TARGETS: //packages/envoy/cmd/dispatch:dispatch_test
      BAZEL_UNIT_2: envoy-go-build/services
      BAZEL_TARGETS_2: //packages/daemon/cmd/legion:legion //packages/envoy/cmd/dispatch:dispatch
    steps:
      - run: "true"
YAML
  called "$root" ci-job-envoy-go-checks.yaml envoy-go-checks/envoy-go-checks "//.github/ci/jobs:envoy-go-checks_steps //packages/envoy/scripts/..."
  called "$root" ci-job-tool-fallback.yaml tool-fallback/tool-fallback "//.github/ci/jobs:tool-fallback_steps"
  called "$root" ci-job-tool-fallback-arm.yaml tool-fallback-arm/tool-fallback-arm "//.github/ci/jobs:tool-fallback-arm_steps"
  called "$root" worker-image.yaml worker-image/worker-image "//packages/daemon:worker_image"
  cat > "$root/.github/workflows/dispatch-browser.yaml" <<'YAML'
on:
  workflow_call:
    inputs:
      job:
        type: string
jobs:
  preview:
    if: inputs.job == 'preview'
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: preview/preview
      BAZEL_TARGETS: //packages/dispatch:all
    steps:
      - run: "true"
  full:
    if: inputs.job == 'dispatch-browser'
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: dispatch-browser/full[2]
      BAZEL_TARGETS: //packages/dispatch/...
    steps:
      - run: "true"
YAML
  cat > "$root/.github/workflows/ci-job-dispatch-two-builds.yaml" <<'YAML'
on: workflow_call
jobs:
  dispatch-two-builds:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: dispatch-two-builds/dispatch-two-builds
      BAZEL_TARGETS: //packages/envoy/scripts:dispatch_previous_build //.github/ci/jobs:dispatch-two-builds_steps
      BAZEL_UNIT_2: dispatch-two-builds/dispatch-two-builds-go
      BAZEL_TARGETS_2: //packages/envoy/cmd/dispatch:dispatch_test //.github/ci/jobs:dispatch_two_builds_go_steps
    steps:
      - run: "true"
YAML
  cat > "$root/.github/workflows/release.yaml" <<'YAML'
name: release
on: push
jobs:
  release:
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
YAML
}

# called <root> <file> <unit> <targets>: a called workflow with one sub-job and one unit.
called() {
  cat > "$1/.github/workflows/$2" <<YAML
on: workflow_call
jobs:
  ${3%%/*}:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: $3
      BAZEL_TARGETS: $4
    steps:
      - run: "true"
YAML
}

# repo <name>: a directory that holds the router.
repo() {
  local root="$work/$1"
  mkdir -p "$root"
  write_router "$root"
  echo "$root"
}

DAEMON_LEGS_WHOLE='whole
//packages/daemon/...
-//packages/daemon/internal/daemon:all
-//packages/daemon/cmd/legion:all'

echo "case: the leg verb: a whole file's share, and a reached file as it stands"
leg_dir="$work/leg"
mkdir -p "$leg_dir"
printf 'whole\n//tools/...\n-//tools/models/...\n' > "$leg_dir/whole.txt"
: > "$leg_dir/queries.log"
shares=""
for n in 1 2 3 4 5; do
  shares="$shares$(BAZEL="$work/bazel" STUB_LOG="$leg_dir/queries.log" STUB_TESTS="$testdata/tests.txt" "$select_script" leg "$leg_dir/whole.txt" 5 "$n" test | wc -l) "
done
check "five legs take 3, 3, 2, 2 and 2 of the 12 tests under //tools/quality" "$(is "$shares" "3 3 2 2 2 ")"
check "leg 2 starts where leg 1 ended" \
  "$(is "$(BAZEL="$work/bazel" STUB_LOG="$leg_dir/queries.log" STUB_TESTS="$testdata/tests.txt" "$select_script" leg "$leg_dir/whole.txt" 5 2 test | head -1)" //tools/quality/internal/diag:diag_test)"
check "a build unit's whole file gives its patterns to leg 1" \
  "$(is "$("$select_script" leg "$leg_dir/whole.txt" 1 1 build | tr '\n' ' ')" "//tools/... -//tools/models/... ")"
printf '//a:b_test\n//a:c_test\n' > "$leg_dir/reached.txt"
check "a reached file is the leg's targets as written" \
  "$(is "$("$select_script" leg "$leg_dir/reached.txt" 2 1 test | tr '\n' ' ')" "//a:b_test //a:c_test ")"

echo "case: the units verb: each unit as the answer reads it, with the runner, setup-bazel and bazel-test steps that run it"
root=$(repo units)
cat > "$root/.github/workflows/ci-job-daemon-go.yaml" <<'YAML'
on: workflow_call
jobs:
  daemon-go-legs:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: daemon-go/legs[3]
      BAZEL_TARGETS: >-
        //packages/daemon/...
        -//packages/daemon/internal/lookpath/...
      BAZEL_UNIT_2: daemon-go/services
      BAZEL_TARGETS_2: //packages/daemon/internal/lookpath:lookpath
    steps:
      - uses: ./.github/actions/setup-bazel
        with:
          job: daemon-go
      - uses: ./.github/actions/bazel-test
        with:
          job: daemon-go
          unit: legs
          flags: --config=race --test_timeout=60
      - uses: ./.github/actions/bazel-test
        with:
          job: daemon-go
          unit: services
          command: build
YAML
units_status=0
units_out=$(cd "$root" && "$select_script" units) || units_status=$?
check "it exits 0" "$(is "$units_status" 0)"
check "a unit's legs and patterns are the answer's" \
  "$(is "$(jq -c '.["daemon-go"].legs | [.legs, .patterns]' <<<"$units_out")" '[3,["//packages/daemon/...","-//packages/daemon/internal/lookpath/..."]]')"
check "  with the sub-job that writes it: its workflow, job id, runs-on and setup-bazel" \
  "$(is "$(jq -c '.["daemon-go"].legs.runs | map([.workflow, .job, .runs_on, .setup_bazel, .restore_cache])' <<<"$units_out")" '[[".github/workflows/ci-job-daemon-go.yaml","daemon-go-legs","ubuntu-24.04",true,true]]')"
check "  and the bazel-test step that runs it, its flags as words" \
  "$(is "$(jq -c '.["daemon-go"].legs.runs[0].steps' <<<"$units_out")" '[{"command":"test","flags":["--config=race","--test_timeout=60"]}]')"
check "a second unit of the sub-job gets its own step, a build" \
  "$(is "$(jq -c '.["daemon-go"].services.runs[0].steps' <<<"$units_out")" '[{"command":"build","flags":[]}]')"
check "an inline job of ci.yaml that sets no Bazel up says so, and runs its unit with no step" \
  "$(is "$(jq -c '.["text-checks"]["text-checks"].runs | map([.workflow, .setup_bazel, .restore_cache, .steps])' <<<"$units_out")" '[[".github/workflows/ci.yaml",false,false,[]]]')"
# setup-bazel with restore-cache: 'false' reports setup_bazel=true and restore_cache=false.
cat > "$root/.github/workflows/ci-job-tool-fallback.yaml" <<'YAML'
on: workflow_call
jobs:
  tool-fallback:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: tool-fallback/tool-fallback
      BAZEL_TARGETS: //.github/ci/jobs:tool-fallback_steps
    steps:
      - uses: ./.github/actions/setup-bazel
        with:
          job: tool-fallback
          restore-cache: "false"
YAML
units_out=$(cd "$root" && "$select_script" units)
check "setup-bazel with restore-cache: 'false' sets restore_cache to false" \
  "$(is "$(jq -c '.["tool-fallback"]["tool-fallback"].runs | map([.setup_bazel, .restore_cache])' <<<"$units_out")" '[[true,false]]')"
printf '      - uses: ./.github/actions/bazel-test\n        with:\n          job: daemon-go\n          unit: typo\n' >> "$root/.github/workflows/ci-job-daemon-go.yaml"
units_status=0
units_err=$(cd "$root" && "$select_script" units 2>&1 >/dev/null) || units_status=$?
check "a bazel-test step whose unit no BAZEL_UNIT of its job names: exit 1" "$(is "$units_status" 1)"
check "  naming the workflow, job and unit" \
  "$(contains "$units_err" ".github/workflows/ci-job-daemon-go.yaml job daemon-go-legs runs .github/actions/bazel-test for unit 'typo', which no BAZEL_UNIT of the job names")"
called "$root" ci-job-daemon-go.yaml no-such-job/legs //packages/daemon/...
units_status=0
units_err=$(cd "$root" && "$select_script" units 2>&1 >/dev/null) || units_status=$?
check "a unit that names no job of ci.yaml: exit 1" "$(is "$units_status" 1)"
check "  naming the unit and why" \
  "$(contains "$units_err" "::error::bazel-select units: the units cannot be read: .github/workflows/ci-job-daemon-go.yaml job no-such-job BAZEL_UNIT names no-such-job, which is no job of .github/workflows/ci.yaml that runs .github/workflows/ci-job-daemon-go.yaml")"

echo "case: the units verb reads a unit of a workflow no job of ci.yaml runs, named by its caller's job id"
# dispatch-browser.yaml under dispatch-browser-nightly.yaml and docs-site.yaml under
# docs-pages.yaml: .github/actions/bazel-test runs such a unit whole, by the job id the caller
# hands it, so the units verb must list it.
root=$(repo uncalled)
called "$root" nightly-suite.yaml 'nightly-suite/shard[2]' '//tools/... -//tools/models/...'
units_status=0
units_out=$(cd "$root" && "$select_script" units) || units_status=$?
check "it exits 0" "$(is "$units_status" 0)"
check "the unit is listed under the job id it names, with its legs, patterns and workflow" \
  "$(is "$(jq -c '.["nightly-suite"].shard | [.legs, .patterns, (.runs | map(.workflow))]' <<<"$units_out")" '[2,["//tools/...","-//tools/models/..."],[".github/workflows/nightly-suite.yaml"]]')"
called "$root" nightly-suite.yaml text-checks/other //packages/daemon/...
units_status=0
units_err=$(cd "$root" && "$select_script" units 2>&1 >/dev/null) || units_status=$?
check "such a workflow naming a job of ci.yaml: exit 1" "$(is "$units_status" 1)"
check "  naming the unit and why" \
  "$(contains "$units_err" ".github/workflows/nightly-suite.yaml job text-checks BAZEL_UNIT names text-checks, which is no job of .github/workflows/ci.yaml that runs .github/workflows/nightly-suite.yaml")"

echo "case: the bazel-test action's step runs its unit whole when changes did not succeed or left the leg no file"
# .github/actions/bazel-test's run step, as the runner runs it (bash -eo pipefail), in a repository
# the rows above build, with GITHUB_ACTION_PATH at the action itself, so it calls this
# bazel-select.sh. A leg with no bazel-reached artifact, or with a changes result other than
# success, runs its share of the unit's patterns, the share a leg of a whole unit takes. Bazel's
# queries go to the stand-in above; any other command logs its words and the targets it was
# handed.
action_step="$work/bazel-test-step.sh"
python3 - "$script_dir/../.github/actions/bazel-test/action.yml" > "$action_step" <<'PY'
import sys
import yaml
steps = yaml.safe_load(open(sys.argv[1]))["runs"]["steps"]
print(next(step["run"] for step in steps if step.get("name") == "Run the leg's targets with Bazel"))
PY
action_bin="$work/action-bin"
mkdir -p "$action_bin"
cat > "$action_bin/bazel" <<'STUB'
#!/usr/bin/env bash
if [ "${1:-}" = query ]; then exec "$STAND_IN" "$@"; fi
printf '%s\n' "$*" >> "$RAN_LOG"
for word; do
  case $word in --target_pattern_file=*) cat "${word#--target_pattern_file=}" >> "$RAN_TARGETS" ;; esac
done
STUB
chmod +x "$action_bin/bazel"
action_root=$(repo action-step)
# run_action_step <run dir> <changes JSON> <leg>: the step for daemon-go/legs (three legs, in the
# router above) on that leg, with RUNNER_TEMP at <run dir>; sets action_status, action_out (its
# output) and ran (the targets bazel test was handed).
run_action_step() {
  local run=$1 changes=$2 leg=$3
  : > "$run/ran.log"
  : > "$run/ran.txt"
  action_status=0
  action_out=$(cd "$action_root" &&
    env PATH="$action_bin:$PATH" BAZEL="$action_bin/bazel" STAND_IN="$work/bazel" STUB_LOG="$run/queries.log" \
      STUB_TESTS="$testdata/tests.txt" RAN_LOG="$run/ran.log" RAN_TARGETS="$run/ran.txt" RUNNER_TEMP="$run" \
      GITHUB_ACTION_PATH="$script_dir/../.github/actions/bazel-test" GITHUB_WORKSPACE="$action_root" \
      JOB=daemon-go UNIT=legs LEG="$leg" FLAGS= STARTUP_FLAGS= COMMAND=test GO_CPU_EXEC= RUN_UNDER= CHANGES="$changes" \
      bash --noprofile --norc -eo pipefail "$action_step" 2>&1) || action_status=$?
  ran=$(cat "$run/ran.txt")
}
# whole_share <leg>: the targets that leg of daemon-go/legs takes when the answer runs it whole.
whole_share() {
  printf '%s\n' "$DAEMON_LEGS_WHOLE" > "$work/action-whole.txt"
  BAZEL="$work/bazel" STUB_LOG="$work/action-queries.log" STUB_TESTS="$testdata/tests.txt" \
    "$select_script" leg "$work/action-whole.txt" 3 "$1" test
}
SUCCEEDED='{"result": "success", "outputs": {}}'
FAILED='{"result": "failure", "outputs": {}}'
run="$work/action-no-artifact"
mkdir -p "$run"
every=""
for leg in 1 2 3; do
  run_action_step "$run" "$SUCCEEDED" "$leg"
  check "no artifact, leg $leg of 3: exits 0" "$(is "$action_status" 0)"
  check "  runs bazel test once" "$(is "$(grep -c '^test --config=ci ' "$run/ran.log" || true)" 1)"
  check "  on the leg's share of the unit whole, as a whole file of the answer gives it" "$(is "$ran" "$(whole_share "$leg")")"
  [ "$leg" != 1 ] || no_artifact_out=$action_out
  every="$every$ran"$'\n'
done
check "  the three legs run each test of the unit's patterns once" \
  "$(is "$(sort <<<"${every%$'\n'}")" "$(grep -E '^//packages/daemon[:/]' "$testdata/tests.txt" | grep -v '^//packages/daemon/internal/daemon:' | grep -v '^//packages/daemon/cmd/legion:' | sort)")"
check "  and the step says why" \
  "$(contains "$no_artifact_out" "::warning::bazel-test: the artifact bazel-reached holds no daemon-go/legs.1.txt, so daemon-go/legs runs whole")"
run="$work/action-failed"
mkdir -p "$run/bazel-reached/daemon-go"
printf '//packages/daemon/internal/lookpath:lookpath_test\n' > "$run/bazel-reached/daemon-go/legs.1.txt"
run_action_step "$run" "$FAILED" 1
check "changes failed, and the artifact names one test for the leg: exits 0" "$(is "$action_status" 0)"
check "  runs the leg's share of the unit whole, not the file's one test" "$(is "$ran" "$(whole_share 1)")"
check "  and says why" \
  "$(contains "$action_out" "::warning::bazel-test: ci.yaml's first job (changes) ended failure, so daemon-go/legs runs whole")"
run_action_step "$run" "$SUCCEEDED" 1
check "changes succeeded, with that artifact: the leg runs the file's one test" \
  "$(is "$ran" //packages/daemon/internal/lookpath:lookpath_test)"
run_action_step "$run" "" 1
check "a step handed no changes reads the artifact alone: the leg runs the file's one test" \
  "$(is "$action_status/$ran" 0///packages/daemon/internal/lookpath:lookpath_test)"
run_action_step "$run" "failure" 1
check "a step handed changes that are no toJSON(needs.changes): exit 1" "$(is "$action_status" 1)"
check "  naming the input, and running nothing" \
  "$(is "$(contains "$action_out" "::error::bazel-test: the input changes holds no toJSON(needs.changes) with a result")/$ran" true/)"

summary "bazel/bazel-select.sh"
