#!/usr/bin/env bash
# Tests for bazel/bazel-select.sh, the answer of ci.yaml's first job. One row for each event and
# for each case that runs a job whole, and the negative rows.
#
# Each row builds a small repository of its own: a router (ci.yaml) whose changes job answers
# from steps.select, the workflows its jobs call, each sub-job's BAZEL_UNIT and BAZEL_TARGETS as
# .github/ci-notes/ci.md#how-the-changes-job-selects-jobs-and-targets-with-bazel writes them, a
# base commit and a head commit; the merge-group rows of a group behind another add the head of
# the group ahead between the two, and take the base from ci.yaml's base step's own script,
# .github/scripts/edited-migrations-base.sh, as the first job does. The event is a payload the
# script's own event-fields verb reads, which also says whether the run selects as a pull request
# (a dispatch naming as-pull-request-labels does; .github/ci-notes/ci.md#a-dispatch-that-selects-as-a-pull-request).
# bazel-diff's answer is
# bazel/testdata/select/<change>.bazel-diff.txt and <change>.reached.txt, its raw answer
# and bazel/affected.sh's stdout, captured in the pod over scratch commits of this repository,
# each changing one file. Bazel is a stand-in that answers `bazel query` over the test targets
# the real query listed at that commit (bazel/testdata/select/tests.txt, and the two binaries
# this file names), and logs each query, so a row can say that no query ran. The effective rows
# build a router of their own (write_effective_router), whose changes job's event step runs this
# checkout's event-fields, as ci_router_outputs.py runs ci.yaml's. The action rows run the
# bazel-test action's step and, beside it on the same inputs, inline_step, the same step with the
# runtime identity, the leg rule and Bazel's argv written inline in shell rather than in those verbs.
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

# The router of every row: one job of each shape the script answers.
#   daemon-go      two units of one called workflow, one of them on three legs, and a label term
#   text-checks    an inline job whose unit is in its own env:
#   pi-shared      a Bun package's unit
#   envoy-go-build a test unit, and a build unit in the same sub-job (BAZEL_UNIT_2)
#   envoy-go-checks, tool-fallback, tool-fallback-arm  units whose first target is the job's own
#                  _steps target; the two tool-fallback jobs read one output
#   worker-image   a job only a merge group's first attempt runs, its output answered as any
#                  job's is
#   dispatch-two-builds  the job two-builds-previous runs alone, with the unit that answers the
#                  step gate dispatch_two_builds_go
#   formal-models  the job a formal-models-deep dispatch runs alone, whole, its one unit the job's
#                  own _steps target
#   lint           a job no output selects, with the unit that answers the step gate go_notices
#   preview        a job whose if: tests an output for NOT 'true' as well: ci-ok-classes.jq puts it
#                  in no class, so no output selects it, and its output answers for its unit as a
#                  step gate's does
write_router() {
  local root=$1
  mkdir -p "$root/.github/workflows"
  cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: [pull_request, merge_group, workflow_dispatch, schedule]
jobs:
  changes:
    runs-on: ubuntu-24.04-arm
    outputs:
      daemon_go_tests: ${{ steps.scope.outputs.every_job && 'true' || (!steps.event.outputs.pull_request || contains(fromJSON(steps.event.outputs.labels), 'lane:daemon_go_tests')) && steps.select.outputs.daemon_go_tests || 'false' }}
      text_checks: ${{ steps.scope.outputs.every_job && 'true' || steps.select.outputs.text_checks }}
      pi_shared: ${{ steps.scope.outputs.every_job && 'true' || steps.select.outputs.pi_shared }}
      envoy_go_build: ${{ steps.scope.outputs.every_job && 'true' || steps.select.outputs.envoy_go_build }}
      envoy_go_checks: ${{ steps.scope.outputs.every_job && 'true' || steps.select.outputs.envoy_go_checks }}
      tool_fallback: ${{ steps.scope.outputs.every_job && 'true' || steps.select.outputs.tool_fallback }}
      worker_image: ${{ steps.scope.outputs.every_job && 'true' || steps.select.outputs.worker_image }}
      dispatch_browser: ${{ steps.scope.outputs.every_job && 'true' || steps.select.outputs.dispatch_browser }}
      preview: ${{ steps.scope.outputs.every_job && 'true' || steps.select.outputs.preview }}
      dispatch_two_builds: ${{ steps.scope.outputs.every_job && 'true' || steps.scope.outputs.two_builds_alone && 'true' || steps.select.outputs.dispatch_two_builds }}
      dispatch_two_builds_go: ${{ steps.scope.outputs.every_job && 'true' || steps.scope.outputs.two_builds_alone && 'true' || steps.select.outputs.dispatch_two_builds_go }}
      formal_models: ${{ steps.scope.outputs.every_job && 'true' || steps.scope.outputs.formal_models_deep && 'true' || steps.select.outputs.formal_models }}
      go_notices: ${{ steps.scope.outputs.every_job && 'true' || steps.select.outputs.go_notices }}
      bazel_units: ${{ steps.select.outputs.bazel_units }}
      selector_failed: ${{ steps.select.outputs.selector_failed }}
    steps:
      - run: "true"
  lint:
    needs: changes
    uses: ./.github/workflows/ci-job-lint.yaml
  daemon-go:
    needs: changes
    if: needs.changes.outputs.daemon_go_tests == 'true'
    uses: ./.github/workflows/ci-job-daemon-go.yaml
  text-checks:
    needs: changes
    if: needs.changes.outputs.text_checks == 'true'
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: text-checks/text-checks
      BAZEL_TARGETS: //packages/daemon/internal/textcheck:textcheck_test //tools/...
    steps:
      - run: "true"
  pi-shared:
    needs: changes
    if: needs.changes.outputs.pi_shared == 'true'
    uses: ./.github/workflows/ci-job-pi-shared.yaml
  envoy-go-build:
    needs: changes
    if: needs.changes.outputs.envoy_go_build == 'true'
    uses: ./.github/workflows/ci-job-envoy-go-build.yaml
  envoy-go-checks:
    needs: changes
    if: needs.changes.outputs.envoy_go_checks == 'true'
    uses: ./.github/workflows/ci-job-envoy-go-checks.yaml
  tool-fallback:
    needs: changes
    if: ${{ !cancelled() && needs.changes.outputs.tool_fallback == 'true' }}
    uses: ./.github/workflows/ci-job-tool-fallback.yaml
  tool-fallback-arm:
    needs: changes
    if: ${{ !cancelled() && needs.changes.outputs.tool_fallback == 'true' }}
    uses: ./.github/workflows/ci-job-tool-fallback-arm.yaml
  worker-image:
    needs: changes
    if: github.event_name == 'merge_group' && github.run_attempt == '1' && needs.changes.outputs.worker_image == 'true'
    uses: ./.github/workflows/worker-image.yaml
  preview:
    needs: changes
    if: needs.changes.outputs.preview == 'true' && needs.changes.outputs.dispatch_browser != 'true'
    uses: ./.github/workflows/dispatch-browser.yaml
    with:
      job: preview
  dispatch-browser:
    needs: changes
    if: needs.changes.outputs.dispatch_browser == 'true'
    uses: ./.github/workflows/dispatch-browser.yaml
    with:
      job: dispatch-browser
  dispatch-two-builds:
    needs: changes
    if: needs.changes.outputs.dispatch_two_builds == 'true'
    uses: ./.github/workflows/ci-job-dispatch-two-builds.yaml
  formal-models:
    needs: changes
    if: needs.changes.outputs.formal_models == 'true'
    uses: ./.github/workflows/ci-job-formal-models.yaml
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
  called "$root" ci-job-formal-models.yaml formal-models/formal-models "//.github/ci/jobs:formal-models_steps"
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

# repo <name> [no-module]: a repository whose base commit holds the router (and MODULE.bazel,
# but with no-module), with a `base` tag on it; `change <root> <path>` then makes a head commit
# that edits that one file and tags it `head`.
repo() {
  local root="$work/$1"
  mkdir -p "$root"
  git -C "$root" init -q
  git -C "$root" config user.email harness@example.invalid
  git -C "$root" config user.name harness
  write_router "$root"
  mkdir -p "$root/packages/daemon/internal/lookpath"
  echo 'package lookpath' > "$root/packages/daemon/internal/lookpath/lookpath.go"
  echo '{}' > "$root/bun.lock"
  [ "${2:-}" = no-module ] || echo 'module(name = "fixture")' > "$root/MODULE.bazel"
  git -C "$root" add -A
  git -C "$root" commit -q -m base
  git -C "$root" tag base
  echo "$root"
}

change() {
  local root=$1 path=$2
  if [ "$path" = MODULE.bazel ] && [ ! -f "$root/$path" ]; then
    echo 'module(name = "fixture")' > "$root/$path"
  else
    echo '# a change' >> "$root/$path"
  fi
  git -C "$root" add -A
  git -C "$root" commit -q -m "change $path"
  git -C "$root" tag -f head >/dev/null
}

# payload <file> <event> [json]: the event payload a run of that event carries, in the fields
# the event-fields verb reads, written as GitHub's payloads write them.
payload() {
  printf '%s\n' "${3:-{\}}" > "$1"
}

# run_select <root> <event> <payload json> <change fixture or -> [env...]: the three verbs a
# run of the first job makes, in order, in that repository. EVERY_JOB, TWO_BUILDS_ALONE, FORMAL_MODELS_ALONE,
# OUTCOMES, NO_BASE_REASON and STUB_FAIL may be given as env words, and BASE, the plan's base, which is the
# repository's `base` tag otherwise. The event `local` takes its fields from `event-fields --local`,
# with the payload and GitHub's variables still set. Sets `out` (both verbs' output), `outputs`
# (the answer's name=value lines), `event_out` (the event-fields verb's), `status`, `queries` (how
# many Bazel calls the stand-in logged) and `reached` (the bazel-reached directory).
run_select() {
  local root=$1 event=$2 json=$3 fixture=$4
  shift 4
  local run="$root.run"
  local local_flag=()
  [ "$event" != local ] || local_flag=(--local)
  rm -rf "$run"
  mkdir -p "$run/affected"
  payload "$run/event.json" "$event" "$json"
  if [ "$fixture" != - ]; then
    cp "$testdata/$fixture.reached.txt" "$run/affected/reached.txt"
    cp "$testdata/$fixture.bazel-diff.txt" "$run/affected/bazel-diff.txt"
  fi
  : > "$run/queries.log"
  set +e
  out=$(
    cd "$root" &&
      export GITHUB_EVENT_PATH="$run/event.json" GITHUB_EVENT_NAME="$event" GITHUB_REF=refs/heads/x GITHUB_SHA="$(git rev-parse head)" &&
      GITHUB_OUTPUT="$run/event.out" "$select_script" event-fields ${local_flag[@]+"${local_flag[@]}"} > "$run/event-fields.json" &&
      env BASE="$(git rev-parse base)" "$@" EVENT_FIELDS="$run/event-fields.json" HEAD="$(git rev-parse head)" \
        BAZEL="$work/bazel" STUB_LOG="$run/queries.log" STUB_TESTS="$testdata/tests.txt" \
        BAZEL_SELECT_DIR="$run/select" BAZEL_REACHED_DIR="$run/reached" BAZEL_AFFECTED_DIR="$run/affected" \
        GITHUB_OUTPUT="$run/plan.out" "$select_script" plan 2>&1 &&
      env OUTCOMES="plan=success setup=success affected=success" "$@" \
        BAZEL="$work/bazel" STUB_LOG="$run/queries.log" STUB_TESTS="$testdata/tests.txt" \
        BAZEL_SELECT_DIR="$run/select" BAZEL_REACHED_DIR="$run/reached" BAZEL_AFFECTED_DIR="$run/affected" \
        GITHUB_OUTPUT="$run/answer.out" "$select_script" answer 2>&1
  )
  status=$?
  set -e
  outputs=$(cat "$run/answer.out" 2>/dev/null || true)
  event_out=$(cat "$run/event.out" 2>/dev/null || true)
  plan_out=$(cat "$run/plan.out" 2>/dev/null || true)
  queries=$(wc -l < "$run/queries.log")
  reached="$run/reached"
}

# value <name>: the answer's output of that name.
value() { sed -n "s/^$1=//p" <<<"$outputs"; }
plan_value() { sed -n "s/^$1=//p" <<<"$plan_out"; }
units() { value bazel_units; }
file_is() { [ -f "$1" ] && [ "$(cat "$1")" = "$2" ] && echo true || echo false; }

# answer_again <root> [env...]: the answer verb again, after run_select, in that run's directories,
# with OUTCOMES all success unless given, into that run's bazel-reached, which the answer empties
# before it writes; sets `outputs` and `queries` as run_select does.
answer_again() {
  local root=$1
  shift
  : > "$root.run/answer.out"
  (
    cd "$root" && env OUTCOMES="plan=success setup=success affected=success" "$@" \
      BAZEL="$work/bazel" STUB_LOG="$root.run/queries.log" STUB_TESTS="$testdata/tests.txt" \
      BAZEL_SELECT_DIR="$root.run/select" BAZEL_REACHED_DIR="$root.run/reached" BAZEL_AFFECTED_DIR="$root.run/affected" \
      GITHUB_OUTPUT="$root.run/answer.out" "$select_script" answer > "$root.run/answer-again.log" 2>&1
  )
  outputs=$(cat "$root.run/answer.out")
  queries=$(wc -l < "$root.run/queries.log")
}

ALL_TRUE="daemon_go_tests=true text_checks=true pi_shared=true envoy_go_build=true envoy_go_checks=true tool_fallback=true worker_image=true dispatch_browser=true preview=true dispatch_two_builds=true dispatch_two_builds_go=true formal_models=true go_notices=true"
every_output_true() {
  local word
  for word in $ALL_TRUE; do
    [ "$(value "${word%%=*}")" = true ] || { echo false; return; }
  done
  echo true
}
WHOLE_UNITS='{"daemon-go":{"daemon":[1],"legs":[1,2,3]},"dispatch-browser":{"full":[1,2]},"dispatch-two-builds":{"dispatch-two-builds":[1],"dispatch-two-builds-go":[1]},"envoy-go-build":{"envoy-go-build":[1],"services":[1]},"envoy-go-checks":{"envoy-go-checks":[1]},"formal-models":{"formal-models":[1]},"lint":{"go-notices":[1]},"pi-shared":{"pi-shared":[1]},"preview":{"preview":[1]},"text-checks":{"text-checks":[1]},"tool-fallback":{"tool-fallback":[1]},"tool-fallback-arm":{"tool-fallback-arm":[1]},"worker-image":{"worker-image":[1]}}'
DAEMON_LEGS_WHOLE='whole
//packages/daemon/...
-//packages/daemon/internal/daemon:all
-//packages/daemon/cmd/legion:all'

MERGE_GROUP='{"merge_group": {"base_sha": "BASE", "head_sha": "HEAD"}}'
PULL_REQUEST='{"pull_request": {"number": 7, "draft": false, "base": {"sha": "BASE"}, "labels": []}}'

echo "case: merge_group, a Go leaf change: the query, and each unit runs the tests it reached"
root=$(repo mg-go)
change "$root" packages/daemon/internal/lookpath/lookpath.go
run_select "$root" merge_group "$MERGE_GROUP" go-leaf
check "exits 0" "$(is "$status" 0)"
check "plans the query" "$(is "$(plan_value mode)/$(plan_value query)" query/true)"
check "the daemon's job runs: its legs unit reached the leaf's test" "$(is "$(value daemon_go_tests)" true)"
check "text-checks runs" "$(is "$(value text_checks)" true)"
check "go_notices is true: the go-notices unit's _steps targets are reached" "$(is "$(value go_notices)" true)"
check "pi-shared does not run: the change reached none of its targets" "$(is "$(value pi_shared)" false)"
check "tool-fallback does not run" "$(is "$(value tool_fallback)" false)"
check "dispatch_two_builds and its Go gate are false" "$(is "$(value dispatch_two_builds)/$(value dispatch_two_builds_go)" false/false)"
check "the build unit runs the binary the tool reached among its patterns" \
  "$(file_is "$reached/envoy-go-build/services.1.txt" //packages/daemon/cmd/legion:legion)"
check "selector_failed is false" "$(is "$(value selector_failed)" false)"
# The legs unit's reached tests: the leaf's readers under //packages/daemon/, but the two
# subtracted packages.
expected=$(grep '^//packages/daemon[/:]' "$testdata/go-leaf.reached.txt" | grep -v '^//packages/daemon/internal/daemon:\|^//packages/daemon/cmd/legion:' | LC_ALL=C sort)
got=$(cat "$reached/daemon-go/legs.1.txt" "$reached/daemon-go/legs.2.txt" "$reached/daemon-go/legs.3.txt" 2>/dev/null)
check "the three legs hold every reached label of the unit once, sorted, no label dropped" "$(is "$got" "$expected")"
sizes=$(for n in 1 2 3; do wc -l < "$reached/daemon-go/legs.$n.txt"; done | sort -n | uniq | tr '\n' ' ')
check "in contiguous runs of equal count (sizes $sizes)" \
  "$(python3 -c 'import sys; s=[int(x) for x in sys.argv[1:]]; print("true" if max(s)-min(s) <= 1 else "false")' $sizes)"
check "bazel_units lists the three legs, and no unit the change did not reach" \
  "$(contains "$(units)" '"daemon-go":{"daemon":\[1\],"legs":\[1,2,3\]}')"
check "and leaves out pi-shared and the tool-fallback jobs" \
  "$(is "$(grep -c 'pi-shared\|tool-fallback' <<<"$(units)")" 0)"

echo "case: merge_group with .github/workflows/release.yaml changed: every job, whole, no query"
root=$(repo mg-workflow)
change "$root" .github/workflows/release.yaml
run_select "$root" merge_group "$MERGE_GROUP" go-leaf
check "exits 0" "$(is "$status" 0)"
check "plans no query" "$(is "$(plan_value mode)/$(plan_value query)" workflow/)"
check "every output is true" "$(every_output_true)"
check "every unit runs whole, on every leg" "$(is "$(units)" "$WHOLE_UNITS")"
check "  worker-image, the job a merge group's first attempt alone runs, among them: the workflow rule starts it whole" \
  "$(is "$(value worker_image)/$(file_is "$reached/worker-image/worker-image.1.txt" 'whole
//packages/daemon:worker_image')" true/true)"
check "a whole leg's file is the line whole and the unit's patterns" "$(file_is "$reached/daemon-go/legs.2.txt" "$DAEMON_LEGS_WHOLE")"
check "calls no Bazel: the stand-in's log is empty, so its units come from the workflows as written" "$(is "$queries" 0)"
check "and no selector_failed" "$(is "$(value selector_failed)" false)"

# queue <name> <ahead path> <behind path>: two groups of the merge queue in a repository of its
# own (repo, change): main stays at the `base` commit M; the first group's head E1 changes <ahead
# path> on M; the second group's head E2, checked out and tagged `head`, changes <behind path> on
# E1, as the queue builds each group on the head of the group ahead of it. Origin is the
# repository itself, whose main is still M while both groups wait. Sets root, ahead (E1) and
# GROUP_BEHIND, the second group's payload, whose base_sha is E1, the head of the group ahead.
queue() {
  root=$(repo "$1")
  git -C "$root" branch -q -M main
  git -C "$root" checkout -q -b gh-readonly-queue/main/pr-2-behind
  change "$root" "$2"
  ahead=$(git -C "$root" rev-parse HEAD)
  change "$root" "$3"
  git -C "$root" remote add origin "$root"
  GROUP_BEHIND="{\"merge_group\": {\"base_sha\": \"$ahead\", \"head_sha\": \"$(git -C "$root" rev-parse HEAD)\"}}"
}

# base_step <root>: the commit ci.yaml's step "Find the commit this run's change is measured
# against" hands the plan as BASE on a merge-group run checked out at <root>'s HEAD: what the
# repository's own .github/scripts/edited-migrations-base.sh prints there. Sets base_sha (empty
# when the script fails) and base_said (its messages).
base_step() {
  base_sha=$(cd "$1" && GITHUB_EVENT_NAME=merge_group GITHUB_SHA="$(git rev-parse HEAD)" \
    "$script_dir/../.github/scripts/edited-migrations-base.sh" 2>"$1.base-step.err") || base_sha=
  base_said=$(cat "$1.base-step.err")
}

echo "case: merge_group behind another group: the base step's commit is main's under the group, and the plan and the answer measure from it"
# The second group's own entry changes a file no target reads; the entry ahead of it changes the
# Go leaf. bazel-diff from M to E2 holds the leaf's change, which the go-leaf answer stands for.
queue mg-behind packages/daemon/internal/lookpath/lookpath.go notes.txt
main_sha=$(git -C "$root" rev-parse base)
base_step "$root"
check "the base step prints main's commit under the group, not E1, the event's base_sha" \
  "$(is "$base_sha" "$main_sha")"
check "  and names it the merge base with main" \
  "$(contains "$base_said" "^edited-migrations base: $main_sha, the merge base of HEAD ")"
run_select "$root" merge_group "$GROUP_BEHIND" go-leaf BASE="$base_sha"
check "exits 0" "$(is "$status" 0)"
check "the event fields keep the event's own base_sha, the head of the group ahead" \
  "$(is "$(jq -r '.merge_group.base_sha' "$root.run/event-fields.json")" "$ahead")"
check "plans the query" "$(is "$(plan_value mode)/$(plan_value query)" query/true)"
check "  from main's commit, the base bazel/affected.sh is handed" \
  "$(is "$(plan_value base)/$(jq -r .base "$root.run/select/plan.json")" "$main_sha/$main_sha")"
check "the daemon's job runs: the entry ahead's change reached its legs unit's test" \
  "$(is "$(value daemon_go_tests)" true)"
check "  and selector_failed is false" "$(is "$(value selector_failed)" false)"

echo "case: merge_group behind a group that changes a workflow file: every job, whole, no query"
# A workflow is no input of the targets that run the job it defines, so the plan's workflow rule
# runs every job whole; it diffs from the plan's base, so the entry ahead's workflow file counts.
queue mg-behind-workflow .github/workflows/release.yaml packages/daemon/internal/lookpath/lookpath.go
base_step "$root"
check "the base step prints main's commit under the group, not E1" "$(is "$base_sha" "$(git -C "$root" rev-parse base)")"
run_select "$root" merge_group "$GROUP_BEHIND" go-leaf BASE="$base_sha"
check "exits 0" "$(is "$status" 0)"
check "plans no query: the workflow rule" "$(is "$(plan_value mode)/$(plan_value query)" workflow/)"
check "  naming the file the entry ahead changed" \
  "$(is "$(jq -c .changed_workflows "$root.run/select/plan.json")" '[".github/workflows/release.yaml"]')"
check "every output is true" "$(every_output_true)"
check "every unit runs whole, on every leg" "$(is "$(units)" "$WHOLE_UNITS")"
check "calls no Bazel" "$(is "$queries" 0)"
run_select "$root" merge_group "$GROUP_BEHIND" go-leaf BASE="$ahead"
check "control: measured from E1, the event's base_sha, the plan queries, so the group would run its own entry's targets alone" \
  "$(is "$(plan_value mode)/$(jq -c .changed_workflows "$root.run/select/plan.json")" "query/[]")"

echo "case: pull_request with ci.yaml changed: every job, whole, no query"
root=$(repo pr-ci)
change "$root" .github/workflows/ci.yaml
run_select "$root" pull_request "$PULL_REQUEST" go-leaf OUTCOMES="plan=success setup=skipped affected=skipped"
check "exits 0" "$(is "$status" 0)"
check "plans no query" "$(is "$(plan_value mode)/$(plan_value query)" workflow/)"
check "every output is true (the slow suites' labels stay in ci.yaml's expressions)" "$(every_output_true)"
check "every unit runs whole" "$(is "$(units)" "$WHOLE_UNITS")"
check "no query ran" "$(is "$queries" 0)"
check "and no selector_failed" "$(is "$(value selector_failed)" false)"

echo "case: pull_request with a called workflow changed: the jobs that call it whole, the query for the rest"
root=$(repo pr-called)
change "$root" .github/workflows/ci-job-daemon-go.yaml
run_select "$root" pull_request "$PULL_REQUEST" bun-lock
check "exits 0" "$(is "$status" 0)"
check "plans the query" "$(is "$(plan_value mode)" query)"
check "daemon-go runs whole, its legs on every leg" "$(file_is "$reached/daemon-go/legs.3.txt" "$DAEMON_LEGS_WHOLE")"
check "pi-shared runs on the Bun targets the lock change reached" "$(file_is "$reached/pi-shared/pi-shared.1.txt" '//packages/pi-shared:bun_test
//packages/pi-shared:typecheck')"
check "and tool-fallback, which the lock change does not reach, stays false" "$(is "$(value tool_fallback)" false)"

echo "case: pull_request with release.yaml changed: no job but the one whose target declares it (cmd/legion's test)"
root=$(repo pr-release)
change "$root" .github/workflows/release.yaml
run_select "$root" pull_request "$PULL_REQUEST" release-yaml
check "exits 0" "$(is "$status" 0)"
check "plans the query: release.yaml is no workflow ci.yaml calls" "$(is "$(plan_value mode)" query)"
check "daemon-go runs the cmd/legion test through its daemon unit" \
  "$(file_is "$reached/daemon-go/daemon.1.txt" //packages/daemon/cmd/legion:legion_test)"
check "and its legs unit runs the textcheck test the change reached" "$(contains "$(units)" '"daemon-go":{"daemon":\[1\],"legs":\[1\]}')"
check "pi-shared runs: release.yaml is data of its Bun test" "$(is "$(value pi_shared)" true)"
check "the merge group's workflow rule does not apply: worker_image is the query's answer, false, since release.yaml is no data of the image target" \
  "$(is "$(value worker_image)/$([ -e "$reached/worker-image/worker-image.1.txt" ] && echo listed || echo unlisted)" false/unlisted)"

echo "case: pull_request_review (large-pr-lanes.yaml's call): the pull request's rules and the query"
root=$(repo review)
change "$root" packages/daemon/internal/lookpath/lookpath.go
run_select "$root" pull_request_review '{"review": {"state": "approved"}, "pull_request": {"number": 7, "draft": false, "base": {"sha": "BASE"}, "labels": [{"name": "large-pr"}]}}' go-leaf
check "exits 0" "$(is "$status" 0)"
check "plans the query" "$(is "$(plan_value mode)" query)"
check "the event fields keep the event and the pull request's labels" \
  "$(is "$(jq -c '[.event_name, .pull_request.labels]' "$root.run/event-fields.json")" '["pull_request_review",["large-pr"]]')"
check "daemon-go runs on the reached tests" "$(is "$(value daemon_go_tests)" true)"

echo "case: pull_request_review with release.yaml changed: the pull request's workflow rule, not the merge group's"
root=$(repo review-release)
change "$root" .github/workflows/release.yaml
run_select "$root" pull_request_review "$PULL_REQUEST" release-yaml
check "plans the query" "$(is "$(plan_value mode)" query)"
check "and starts no job whole" "$(is "$(jq '.whole | length' "$root.run/select/answer.json")" 0)"

echo "case: workflow_dispatch of a branch, without every-job: the query, and the pull request's workflow rule"
root=$(repo dispatch-branch)
change "$root" .github/workflows/ci.yaml
run_select "$root" workflow_dispatch '{"inputs": {"every-job": "false", "migration-base": "", "two-builds-previous": ""}, "ref": "refs/heads/x"}' go-leaf
check "exits 0" "$(is "$status" 0)"
check "ci.yaml changed, so every job, whole" "$(is "$(plan_value mode)/$(units)" "workflow/$WHOLE_UNITS")"
check "the event fields keep the dispatch's inputs" "$(is "$(jq -r '.inputs["every-job"]' "$root.run/event-fields.json")" false)"

echo "case: workflow_dispatch naming as-pull-request-labels: the fields record a pull request with those labels, and plan and answer take a pull request's rules"
root=$(repo dispatch-as-pr)
change "$root" .github/workflows/release.yaml
run_select "$root" workflow_dispatch '{"inputs": {"as-pull-request-labels": "[\"lane:envoy_go\"]", "every-job": "false", "migration-base": "", "two-builds-previous": ""}, "ref": "refs/heads/x"}' release-yaml
check "exits 0" "$(is "$status" 0)"
check "the fields record it as a pull request with those labels, with no number and no base" \
  "$(is "$(jq -c '[.event_name, .selects_as_pull_request, .pull_request]' "$root.run/event-fields.json")" \
    '["workflow_dispatch",true,{"number":null,"draft":false,"base_sha":null,"labels":["lane:envoy_go"]}]')"
check "the verb writes pull_request and the labels, which ci.yaml's gates read" \
  "$(is "$event_out" $'pull_request=true\nlabels=["lane:envoy_go"]')"
check "plans the query: release.yaml is no workflow ci.yaml calls, by a pull request's workflow rule" "$(is "$(plan_value mode)" query)"
dispatched=$outputs dispatched_whole=$(jq -c .whole "$root.run/select/answer.json")
run_select "$root" pull_request "$PULL_REQUEST" release-yaml
check "and answers, output for output, as a pull request of the same change" "$(is "$dispatched" "$outputs")"
check "  running whole what that pull request runs whole" "$(is "$dispatched_whole" "$(jq -c .whole "$root.run/select/answer.json")")"
check "that pull request's fields select as one too, with its own labels" \
  "$(is "$(jq -c '[.selects_as_pull_request, .pull_request.labels]' "$root.run/event-fields.json")/$event_out" $'[true,[]]/pull_request=true\nlabels=[]')"

echo "case: workflow_dispatch with an empty as-pull-request-labels, a merge group and an approval's run select as no pull request"
root=$(repo dispatch-plain)
change "$root" packages/daemon/internal/lookpath/lookpath.go
for row in "workflow_dispatch|{\"inputs\": {\"as-pull-request-labels\": \"\", \"every-job\": \"false\"}}" \
  "workflow_dispatch|{\"inputs\": {\"every-job\": \"false\"}}" "merge_group|$MERGE_GROUP" \
  "pull_request_review|{\"review\": {\"state\": \"approved\"}, \"pull_request\": {\"number\": 7, \"draft\": false, \"base\": {\"sha\": \"BASE\"}, \"labels\": [{\"name\": \"lane:envoy_go\"}]}}"; do
  run_select "$root" "${row%%|*}" "${row#*|}" go-leaf
  check "${row%%|*} ${row#*|}: exits 0" "$(is "$status" 0)"
  check "  the fields select as no pull request" "$(is "$(jq -c .selects_as_pull_request "$root.run/event-fields.json")" false)"
  check "  and the verb writes no pull_request and no labels" "$(is "$event_out" $'pull_request=\nlabels=[]')"
done

echo "case: the event-fields verb refuses as-pull-request-labels where no pull request selects so, and a value no list of labels"
for row in "refs/heads/x|{\"every-job\": \"true\", \"as-pull-request-labels\": \"[]\"}|every-job" \
  "refs/heads/x|{\"two-builds-previous\": \"v1\", \"as-pull-request-labels\": \"[]\"}|two-builds-previous" \
  "refs/heads/x|{\"formal-models-deep\": \"true\", \"as-pull-request-labels\": \"[]\"}|formal-models-deep" \
  "refs/heads/main|{\"as-pull-request-labels\": \"[]\"}|main" \
  "refs/tags/v1|{\"as-pull-request-labels\": \"[]\"}|refs/tags/v1" \
  "refs/heads/x|{\"as-pull-request-labels\": \"lane:envoy_go\"}|lane:envoy_go" \
  "refs/heads/x|{\"as-pull-request-labels\": \"[\\\"lane:envoy_go\\\", 1]\"}|lane:envoy_go"; do
  IFS='|' read -r ref inputs condition <<<"$row"
  printf '{"inputs": %s}\n' "$inputs" > "$work/refused.json"
  : > "$work/refused.out"
  set +e
  err=$(GITHUB_EVENT_PATH="$work/refused.json" GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=$ref GITHUB_SHA=abc \
    GITHUB_OUTPUT="$work/refused.out" "$select_script" event-fields 2>&1 >"$work/refused.stdout")
  status=$?
  set -e
  check "$ref $inputs: exits 1" "$(is "$status" 1)"
  # Check the error channel and the relevant input/ref/value, not the English explanation.
  check "  one error annotation identifies the refused input and condition" "$(
    if [[ $err == ::error::* && $err != *$'\n'* && $err == *as-pull-request-labels* && $err == *"$condition"* ]]; then
      echo true
    else
      echo false
    fi
  )"
  check "  and writes no stdout or step output" "$(
    [ ! -s "$work/refused.stdout" ] && [ ! -s "$work/refused.out" ] && echo true || echo false
  )"
done

echo "case: workflow_dispatch of main, or with every-job: every job, every target, no Bazel"
root=$(repo dispatch-main)
change "$root" README.md
run_select "$root" workflow_dispatch '{"inputs": {"every-job": "true"}}' - EVERY_JOB=true OUTCOMES=plan=success
check "exits 0" "$(is "$status" 0)"
check "plans no query" "$(is "$(plan_value mode)/$(plan_value query)" every-job/)"
check "every output is true" "$(every_output_true)"
check "every unit runs whole" "$(is "$(units)" "$WHOLE_UNITS")"
check "no query ran" "$(is "$queries" 0)"
check "and no selector_failed" "$(is "$(value selector_failed)" false)"

echo "case: schedule: every job, every target, no Bazel"
root=$(repo schedule)
change "$root" README.md
run_select "$root" schedule '{"schedule": "37 16 * * *"}' - EVERY_JOB=true OUTCOMES=plan=success
check "exits 0" "$(is "$status" 0)"
check "plans every-job, with no Bazel step" "$(is "$(plan_value mode)/$(plan_value query)" every-job/)"
check "every output is true" "$(every_output_true)"
check "every unit runs whole" "$(is "$(units)" "$WHOLE_UNITS")"
check "no query ran" "$(is "$queries" 0)"

echo "case: workflow_dispatch with two-builds-previous: the two-build job alone"
root=$(repo two-builds)
change "$root" README.md
run_select "$root" workflow_dispatch '{"inputs": {"two-builds-previous": "v1.2.3"}}' - TWO_BUILDS_ALONE=true OUTCOMES=plan=success
check "exits 0" "$(is "$status" 0)"
check "plans no Bazel step" "$(is "$(plan_value mode)/$(plan_value query)" two-builds/)"
check "dispatch_two_builds and its Go gate are true" "$(is "$(value dispatch_two_builds)/$(value dispatch_two_builds_go)" true/true)"
check "every other output is false" \
  "$(is "$(value daemon_go_tests)$(value text_checks)$(value pi_shared)$(value tool_fallback)$(value go_notices)" falsefalsefalsefalsefalse)"
check "bazel_units lists the two-build job's units alone, whole" \
  "$(is "$(units)" '{"dispatch-two-builds":{"dispatch-two-builds":[1],"dispatch-two-builds-go":[1]}}')"
check "no query ran" "$(is "$queries" 0)"
check "formal_models is false" "$(is "$(value formal_models)" false)"

echo "case: workflow_dispatch with formal-models-deep: the formal-models job alone, whole"
# A deep dispatch, with or without formal-models-models, runs formal-models alone at the depth
# deep: the scope step writes formal_models_deep, the plan answers with no Bazel step, and the
# answer lists the job's units whole, as it lists the two-build job's for two-builds-previous.
root=$(repo formal-models-deep)
change "$root" README.md
run_select "$root" workflow_dispatch '{"inputs": {"formal-models-deep": "true", "formal-models-models": "airlock"}}' - FORMAL_MODELS_ALONE=true OUTCOMES=plan=success
check "exits 0" "$(is "$status" 0)"
check "plans no Bazel step" "$(is "$(plan_value mode)/$(plan_value query)" formal-models/)"
check "formal_models is true" "$(is "$(value formal_models)" true)"
check "every other output is false" \
  "$(is "$(value daemon_go_tests)$(value text_checks)$(value pi_shared)$(value tool_fallback)$(value go_notices)$(value dispatch_two_builds)" falsefalsefalsefalsefalsefalse)"
check "bazel_units lists the formal-models job's unit alone, whole" \
  "$(is "$(units)" '{"formal-models":{"formal-models":[1]}}')"
check "its leg's file is the unit's patterns, whole" \
  "$(file_is "$reached/formal-models/formal-models.1.txt" 'whole
//.github/ci/jobs:formal-models_steps')"
check "no query ran" "$(is "$queries" 0)"
check "and no selector_failed" "$(is "$(value selector_failed)" false)"

echo "case: a base with no MODULE.bazel: every job, whole, no query, no selector_failed"
root=$(repo no-module no-module)
change "$root" MODULE.bazel
run_select "$root" pull_request "$PULL_REQUEST" go-leaf OUTCOMES="plan=success setup=skipped affected=skipped"
check "exits 0" "$(is "$status" 0)"
check "plans no query" "$(is "$(plan_value mode)/$(plan_value query)" no-workspace/)"
check "every output is true" "$(every_output_true)"
check "every unit runs whole" "$(is "$(units)" "$WHOLE_UNITS")"
check "calls no Bazel: the stand-in's log is empty, so its units come from the workflows as written" "$(is "$queries" 0)"
check "and selector_failed is false" "$(is "$(value selector_failed)" false)"

echo "case: event-fields --local prints the fixed local event, a pull request with no labels, whatever GitHub's and CI's variables say"
LOCAL_FIELDS='{"event_name":"local","ref":"","sha":"","merge_group":null,"pull_request":{"number":null,"draft":false,"base_sha":null,"labels":[]},"selects_as_pull_request":true,"inputs":null}'
printf '%s\n' '{"pull_request": {"number": 7, "draft": false, "base": {"sha": "BASE"}, "labels": [{"name": "lane:envoy_go"}]}}' > "$work/local-pr.json"
printf '%s\n' "$MERGE_GROUP" > "$work/local-mg.json"
printf '%s\n' '{"inputs": {"as-pull-request-labels": "[]", "every-job": "false"}}' > "$work/local-dispatch.json"
: > "$work/local.out"
local_plain=$(env -u GITHUB_EVENT_NAME -u GITHUB_ACTIONS -u CI -u GITHUB_EVENT_PATH -u GITHUB_OUTPUT -u GITHUB_REF -u GITHUB_SHA \
  "$select_script" event-fields --local)
local_pr=$(env GITHUB_EVENT_NAME=pull_request GITHUB_ACTIONS=true CI=true GITHUB_EVENT_PATH="$work/local-pr.json" \
  GITHUB_REF=refs/pull/7/merge GITHUB_SHA=abc GITHUB_OUTPUT="$work/local.out" "$select_script" event-fields --local)
local_mg=$(env GITHUB_EVENT_NAME=merge_group GITHUB_ACTIONS=true CI=true GITHUB_EVENT_PATH="$work/local-mg.json" \
  GITHUB_REF=refs/heads/gh-readonly-queue/main/pr-7-abc GITHUB_SHA=abc GITHUB_OUTPUT="$work/local.out" "$select_script" event-fields --local)
check "with none of those variables set it prints the local event" "$(is "$local_plain" "$LOCAL_FIELDS")"
check "  it selects as a pull request with no labels, no number and no base, as a dispatch naming as-pull-request-labels [] does" \
  "$(is "$(jq -c '[.selects_as_pull_request, .pull_request]' <<<"$local_plain")" \
    "$(GITHUB_EVENT_NAME=workflow_dispatch GITHUB_EVENT_PATH="$work/local-dispatch.json" GITHUB_REF=refs/heads/x GITHUB_SHA=abc \
      GITHUB_OUTPUT= "$select_script" event-fields | jq -c '[.selects_as_pull_request, .pull_request]')")"
check "  the same under a pull_request's GITHUB_EVENT_NAME, GITHUB_ACTIONS, CI and GITHUB_EVENT_PATH, whose label it does not take" \
  "$(is "$local_pr" "$local_plain")"
check "  the same under a merge_group's" "$(is "$local_mg" "$local_plain")"
check "  and it writes no step output" "$([ ! -s "$work/local.out" ] && echo true || echo false)"
check "control: event-fields without --local reads those variables, and selects as that pull request, with its label" \
  "$(is "$(GITHUB_EVENT_NAME=pull_request GITHUB_EVENT_PATH="$work/local-pr.json" GITHUB_REF=refs/pull/7/merge GITHUB_SHA=abc \
    GITHUB_OUTPUT= "$select_script" event-fields | jq -c '[.event_name, .selects_as_pull_request, .pull_request.labels]')" \
    '["pull_request",true,["lane:envoy_go"]]')"
local_status=0
"$select_script" event-fields --local extra > /dev/null 2>&1 || local_status=$?
check "a word after --local is refused with the usage" "$(is "$local_status" 2)"

echo "case: a local run with a base takes a pull request's rules, and answers output for output as an unlabelled pull request of the same change"
root=$(repo local-release)
change "$root" .github/workflows/release.yaml
run_select "$root" local '{}' release-yaml
check "exits 0, with the local event's fields and no step output" \
  "$(is "$status/$(jq -r .event_name "$root.run/event-fields.json")/$event_out" 0/local/)"
check "plans the query: release.yaml is no workflow ci.yaml calls, by a pull request's workflow rule, not a merge group's" \
  "$(is "$(plan_value mode)" query)"
local_outputs=$outputs local_whole=$(jq -c .whole "$root.run/select/answer.json")
run_select "$root" pull_request "$PULL_REQUEST" release-yaml
check "  the same outputs as that pull request" "$(is "$local_outputs" "$outputs")"
check "  running whole what that pull request runs whole" "$(is "$local_whole" "$(jq -c .whole "$root.run/select/answer.json")")"
root=$(repo local-ci-yaml)
change "$root" .github/workflows/ci.yaml
run_select "$root" local '{}' go-leaf OUTCOMES="plan=success setup=skipped affected=skipped"
check "ci.yaml changed: the workflow mode, every unit whole, as on a pull request" \
  "$(is "$status/$(plan_value mode)/$(units)" "0/workflow/$WHOLE_UNITS")"

echo "case: a local run with no base: no-base, every job whole, no query, and the caller's reason kept as it is given"
root=$(repo local-no-base)
change "$root" packages/daemon/internal/lookpath/lookpath.go
run_select "$root" local '{}' go-leaf BASE= NO_BASE_REASON="no default branch was fetched" OUTCOMES="plan=success setup=skipped affected=skipped"
check "exits 0" "$(is "$status" 0)"
check "the fields are the local event's, and no step output is written" \
  "$(is "$(jq -r .event_name "$root.run/event-fields.json")/$event_out" local/)"
check "plans no-base, with no query and no base" "$(is "$(plan_value mode)/$(plan_value query)/$(plan_value base)" no-base//)"
check "plan.json's base is null, its base_fact the reason word for word, and its head the head" \
  "$(is "$(jq -c --arg head "$(git -C "$root" rev-parse head)" '[.base, .base_fact, .head == $head]' "$root.run/select/plan.json")" \
    '[null,"no default branch was fetched",true]')"
check "every output is true" "$(every_output_true)"
check "every unit runs whole" "$(is "$(units)" "$WHOLE_UNITS")"
check "a whole leg's file is the line whole and the unit's patterns" "$(file_is "$reached/daemon-go/legs.2.txt" "$DAEMON_LEGS_WHOLE")"
check "calls no Bazel" "$(is "$queries" 0)"
check "and selector_failed is false" "$(is "$(value selector_failed)" false)"
run_select "$root" local '{}' go-leaf BASE= NO_BASE_REASON=
check "with no NO_BASE_REASON the plan refuses, naming it, and writes no plan" \
  "$(is "$status/$(contains "$out" '::error::bazel-select plan: .*NO_BASE_REASON')/$([ -e "$root.run/select/plan.json" ] && echo plan || echo none)" 1/true/none)"

echo "case: a pull_request or a merge_group with no base still fails the plan, and the answer fails open"
root=$(repo ci-no-base)
change "$root" packages/daemon/internal/lookpath/lookpath.go
for row in "pull_request|$PULL_REQUEST" "merge_group|$MERGE_GROUP"; do
  event=${row%%|*}
  run_select "$root" "$event" "${row#*|}" go-leaf BASE= NO_BASE_REASON="no default branch was fetched"
  check "$event: the plan exits 1, naming no base" \
    "$(is "$status/$(contains "$out" "::error::bazel-select plan: this $event run names no base")" 1/true)"
  check "$event:   and writes no plan: the local reason makes no no-base run of it" \
    "$([ ! -e "$root.run/select/plan.json" ] && echo true || echo false)"
  answer_again "$root" OUTCOMES=plan=failure
  check "$event: the answer fails open: every output true, every unit whole, and selector_failed" \
    "$(is "$(every_output_true)/$(units)/$(value selector_failed)" "true/$WHOLE_UNITS/true")"
  check "$event:   with no query" "$(is "$queries" 0)"
done

echo "case: a change to .bazelversion: every job, whole, no query, no selector_failed; a change to another file still queries"
# bazel-diff would hash the base with the base's Bazel, and setup-bazel verified the head's alone, so
# the plan asks it nothing, on a pull request and on a merge group alike.
root=$(repo bazel-version)
echo 8.9.0 > "$root/.bazelversion"
git -C "$root" add .bazelversion && git -C "$root" commit -qm 'pin Bazel' && git -C "$root" tag -f base >/dev/null
echo 9.0.0 > "$root/.bazelversion"
git -C "$root" commit -qam 'move Bazel' && git -C "$root" tag -f head >/dev/null
for event in pull_request merge_group; do
  if [ "$event" = pull_request ]; then event_json=$PULL_REQUEST; else event_json=$MERGE_GROUP; fi
  run_select "$root" "$event" "$event_json" go-leaf OUTCOMES="plan=success setup=skipped affected=skipped"
  check "$event: exits 0" "$(is "$status" 0)"
  check "$event: plans no query, in the mode of its own" "$(is "$(plan_value mode)/$(plan_value query)" bazel-version/)"
  check "$event: says why: the two pins, and the base's Bazel is not the one setup-bazel verified" \
    "$(contains "$out" "bazel-select plan: bazel-version: .bazelversion pins Bazel 8.9.0 at the base and 9.0.0 at the head, and bazel-diff would hash the base with the base's Bazel, which is not the one setup-bazel verified")"
  check "$event: every output is true" "$(every_output_true)"
  check "$event: every unit runs whole" "$(is "$(units)" "$WHOLE_UNITS")"
  check "$event: calls no Bazel" "$(is "$queries" 0)"
  check "$event: and selector_failed is false" "$(is "$(value selector_failed)" false)"
done
git -C "$root" tag -f base head >/dev/null
change "$root" packages/daemon/internal/lookpath/lookpath.go
run_select "$root" merge_group "$MERGE_GROUP" go-leaf
check "a head that changes another file, over a base that pins the same Bazel: the query" \
  "$(is "$(plan_value mode)/$(plan_value query)" query/true)"
check "  which runs the daemon's job on the tests it reached" "$(is "$(value daemon_go_tests)/$(value selector_failed)" true/false)"

echo "case: a change to .github/actions/install-helm/ reaches the _steps target of each job that uses it, and each runs whole"
root=$(repo action)
change "$root" README.md
run_select "$root" merge_group "$MERGE_GROUP" install-helm
check "exits 0" "$(is "$status" 0)"
check "envoy-go-checks runs whole" "$(file_is "$reached/envoy-go-checks/envoy-go-checks.1.txt" 'whole
//.github/ci/jobs:envoy-go-checks_steps
//packages/envoy/scripts/...')"
check "tool-fallback runs whole" "$(contains "$(units)" '"tool-fallback":{"tool-fallback":\[1\]}')"
check "tool_fallback, which both tool-fallback jobs read, is true" "$(is "$(value tool_fallback)" true)"
check "tool-fallback-arm, whose own step files the change did not reach, has no unit listed" \
  "$(is "$(grep -c '"tool-fallback-arm"' <<<"$(units)")" 0)"
check "daemon-go runs the textcheck test it reached, not whole" "$(is "$(cat "$reached/daemon-go/legs.1.txt")" //packages/daemon/internal/textcheck:textcheck_test)"

echo "case: a bun.lock change reaches every Bun target of the router"
root=$(repo lock)
change "$root" bun.lock
run_select "$root" merge_group "$MERGE_GROUP" bun-lock
check "exits 0" "$(is "$status" 0)"
check "pi-shared runs its Bun test" "$(is "$(value pi_shared)" true)"

echo "case: a unit's own step target (dispatch_two_builds_go_steps) is reached: the unit runs its tests, not the step target alone"
# bazel-diff's answer for a bun.lock change (bazel/testdata/select/bun-lock.*) reaches
# //.github/ci/jobs:dispatch_two_builds_go_steps, the step files of the dispatch-two-builds-go
# unit, and not the unit's test: the step that runs the unit reads //:bun_install_inputs, so a
# change there changes what that test runs on, and a reached step target runs its unit whole.
root=$(repo unit-steps)
change "$root" bun.lock
run_select "$root" merge_group "$MERGE_GROUP" bun-lock
check "exits 0" "$(is "$status" 0)"
check "the dispatch_two_builds_go gate is true" "$(is "$(value dispatch_two_builds_go)" true)"
leg_targets=$(
  cd "$root" && BAZEL="$work/bazel" STUB_LOG="$root.run/queries.log" STUB_TESTS="$testdata/tests.txt" \
    "$select_script" leg "$reached/dispatch-two-builds/dispatch-two-builds-go.1.txt" 1 1 test 2>&1
) || true
check "its leg runs the unit's Go test, //packages/envoy/cmd/dispatch:dispatch_test" \
  "$(contains "$leg_targets" '//packages/envoy/cmd/dispatch:dispatch_test')"

echo "case: a reached unit step target runs that unit whole, and leaves the job's other units decided on their own"
root=$(repo unit-steps-isolated)
cat > "$root/.github/workflows/ci-job-dispatch-two-builds.yaml" <<'YAML'
on: workflow_call
jobs:
  dispatch-two-builds:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: dispatch-two-builds/dispatch-two-builds
      BAZEL_TARGETS: //packages/envoy/scripts:dispatch_previous_build //.github/ci/jobs:dispatch-two-builds_steps
      BAZEL_UNIT_2: dispatch-two-builds/dispatch-two-builds-go[2]
      BAZEL_TARGETS_2: //packages/envoy/cmd/dispatch:dispatch_test //.github/ci/jobs:dispatch_two_builds_go_steps
      BAZEL_UNIT_3: dispatch-two-builds/partial
      BAZEL_TARGETS_3: //packages/pi-shared:bun_test //packages/daemon/internal/lookpath:lookpath_test
    steps:
      - run: "true"
YAML
git -C "$root" commit -qam 'add partial sibling unit' && git -C "$root" tag -f base >/dev/null
change "$root" bun.lock
run_select "$root" merge_group "$MERGE_GROUP" bun-lock
check "exits 0" "$(is "$status" 0)"
check "the job itself is not marked whole in answer.json" \
  "$(is "$(jq '.whole | has("dispatch-two-builds")' "$root.run/select/answer.json")" false)"
check "the unit whose _steps target was reached runs whole on every leg" \
  "$(file_is "$reached/dispatch-two-builds/dispatch-two-builds-go.2.txt" 'whole
//packages/envoy/cmd/dispatch:dispatch_test
//.github/ci/jobs:dispatch_two_builds_go_steps')"
check "an unreached sibling unit of the same job is not listed" \
  "$(is "$(jq '.["dispatch-two-builds"] | has("dispatch-two-builds")' <<<"$(units)")" false)"
check "and its leg file is not written" \
  "$([ ! -f "$reached/dispatch-two-builds/dispatch-two-builds.1.txt" ] && echo true || echo false)"
check "a partially reached sibling unit runs only its reached target, not whole" \
  "$(file_is "$reached/dispatch-two-builds/partial.1.txt" //packages/pi-shared:bun_test)"

echo "case: a change no target reads: no job runs, and no leg starts"
root=$(repo nothing)
change "$root" README.md
run_select "$root" merge_group "$MERGE_GROUP" install-helm
: > "$root.run/affected/reached.txt"
: > "$root.run/affected/bazel-diff.txt"
(
  cd "$root" && env OUTCOMES="plan=success setup=success affected=success" \
    BAZEL="$work/bazel" STUB_LOG="$root.run/queries.log" STUB_TESTS="$testdata/tests.txt" \
    BAZEL_SELECT_DIR="$root.run/select" BAZEL_REACHED_DIR="$root.run/reached2" BAZEL_AFFECTED_DIR="$root.run/affected" \
    GITHUB_OUTPUT="$root.run/answer2.out" "$select_script" answer > /dev/null
)
outputs=$(cat "$root.run/answer2.out")
check "every output is false" "$(is "$(grep -c '=true' <<<"$outputs")" 0)"
check "bazel_units is empty" "$(is "$(units)" '{}')"
check "and the reached directory holds no file" "$(is "$(find "$root.run/reached2" -type f | wc -l)" 0)"

echo "case: a change that reaches a binary and no test: the build unit runs on it"
root=$(repo binary-only)
change "$root" README.md
run_select "$root" merge_group "$MERGE_GROUP" install-helm
: > "$root.run/affected/reached.txt"
printf '//packages/daemon/cmd/legion:legion\n' > "$root.run/affected/bazel-diff.txt"
(
  cd "$root" && env OUTCOMES="plan=success setup=success affected=success" \
    BAZEL="$work/bazel" STUB_LOG="$root.run/queries.log" STUB_TESTS="$testdata/tests.txt" \
    BAZEL_SELECT_DIR="$root.run/select" BAZEL_REACHED_DIR="$root.run/reached2" BAZEL_AFFECTED_DIR="$root.run/affected" \
    GITHUB_OUTPUT="$root.run/answer2.out" "$select_script" answer > /dev/null
)
outputs=$(cat "$root.run/answer2.out")
check "envoy_go_build is true: its services unit names the binary" "$(is "$(value envoy_go_build)" true)"
check "bazel_units lists the services unit alone" "$(is "$(units)" '{"envoy-go-build":{"services":[1]}}')"
check "the build unit's file is the binary the tool reached" \
  "$(file_is "$root.run/reached2/envoy-go-build/services.1.txt" //packages/daemon/cmd/legion:legion)"

echo "case: the bazel-diff step failed: every job, whole, selector_failed"
root=$(repo failed-affected)
change "$root" packages/daemon/internal/lookpath/lookpath.go
run_select "$root" merge_group "$MERGE_GROUP" go-leaf OUTCOMES="plan=success setup=success affected=failure"
check "exits 0, so the step's outputs reach the jobs" "$(is "$status" 0)"
check "says why, as an error" "$(contains "$out" '::error::bazel-select: the affected step ended failure')"
check "every output is true" "$(every_output_true)"
check "every unit runs whole" "$(is "$(units)" "$WHOLE_UNITS")"
check "selector_failed is true" "$(is "$(value selector_failed)" true)"

echo "case: the Bazel setup failed on a run that queries: selector_failed"
root=$(repo failed-setup)
change "$root" packages/daemon/internal/lookpath/lookpath.go
run_select "$root" merge_group "$MERGE_GROUP" go-leaf OUTCOMES="plan=success setup=failure affected=skipped"
check "says which step" "$(contains "$out" '::error::bazel-select: the setup step ended failure')"
check "every output is true, and selector_failed" "$(is "$(every_output_true)/$(value selector_failed)" true/true)"

echo "case: bazel query failed: selector_failed"
root=$(repo failed-query)
change "$root" packages/daemon/internal/lookpath/lookpath.go
run_select "$root" merge_group "$MERGE_GROUP" go-leaf STUB_FAIL=1
check "says the query failed" "$(contains "$out" 'bazel query tests(.*) failed: ERROR: the stand-in fails every query')"
check "every output is true, and selector_failed" "$(is "$(every_output_true)/$(value selector_failed)" true/true)"

echo "case: a job an output selects names no unit: selector_failed, also on a run that selects every job"
root=$(repo no-unit)
rm "$root/.github/workflows/ci-job-pi-shared.yaml"
printf 'on: workflow_call\njobs:\n  pi-shared:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: "true"\n' > "$root/.github/workflows/ci-job-pi-shared.yaml"
git -C "$root" commit -qam 'no unit' && git -C "$root" tag -f base >/dev/null
change "$root" README.md
run_select "$root" schedule '{}' - EVERY_JOB=true OUTCOMES=plan=success
check "names the job" "$(contains "$out" 'no BAZEL_UNIT names the job pi-shared, which an output of changes selects')"
check "every output is true, and selector_failed" "$(is "$(every_output_true)/$(value selector_failed)" true/true)"

echo "case: a unit that names a job which does not run its workflow: selector_failed"
root=$(repo wrong-job)
called "$root" ci-job-pi-shared.yaml text-checks/pi-shared "//packages/pi-shared:all"
git -C "$root" commit -qam 'wrong job' && git -C "$root" tag -f base >/dev/null
change "$root" README.md
run_select "$root" merge_group "$MERGE_GROUP" go-leaf
check "names the unit and the job" "$(contains "$out" 'names text-checks, which is no job of .github/workflows/ci.yaml that runs .github/workflows/ci-job-pi-shared.yaml')"
check "selector_failed is true" "$(is "$(value selector_failed)" true)"

echo "case: the plan step failed: every job, whole, selector_failed"
root=$(repo failed-plan)
change "$root" README.md
run_select "$root" merge_group '{"merge_group": {}}' go-leaf OUTCOMES="plan=failure"
check "selector_failed is true, and every output true" "$(is "$(value selector_failed)/$(every_output_true)" true/true)"

echo "case: ci-ok's classes cannot be read off ci.yaml: every job, whole, selector_failed"
# The jobs each output selects are ci-ok's reading (ci_ok_classes.py, which runs jq): a jq that
# fails leaves the answer no job to hold an output to.
root=$(repo no-classes)
change "$root" README.md
mkdir -p "$work/failing-jq"
printf '#!/usr/bin/env bash\necho "jq: error: the stand-in fails" >&2\nexit 3\n' > "$work/failing-jq/jq"
chmod +x "$work/failing-jq/jq"
run_select "$root" merge_group "$MERGE_GROUP" go-leaf
(
  cd "$root" && env PATH="$work/failing-jq:$PATH" OUTCOMES="plan=success setup=success affected=success" \
    BAZEL="$work/bazel" STUB_LOG="$root.run/queries.log" STUB_TESTS="$testdata/tests.txt" \
    BAZEL_SELECT_DIR="$root.run/select" BAZEL_REACHED_DIR="$root.run/reached2" BAZEL_AFFECTED_DIR="$root.run/affected" \
    GITHUB_OUTPUT="$root.run/answer2.out" "$select_script" answer > "$root.run/answer2.log" 2>&1
)
outputs=$(cat "$root.run/answer2.out")
check "says why, with jq's own message" \
  "$(contains "$(cat "$root.run/answer2.log")" "::error::bazel-select: ci-ok's classes cannot be read off .github/workflows/ci.yaml: jq: error: the stand-in fails")"
check "every output is true, every unit whole, and selector_failed" \
  "$(is "$(every_output_true)/$(units)/$(value selector_failed)" "true/$WHOLE_UNITS/true")"

echo "case: the label terms are ci.yaml's: a pull request with no label still gets the tool's answer"
root=$(repo labels)
change "$root" packages/daemon/internal/lookpath/lookpath.go
run_select "$root" pull_request "$PULL_REQUEST" go-leaf
check "daemon_go_tests is the tool's answer, true, which ci.yaml's label term then holds back" "$(is "$(value daemon_go_tests)" true)"

echo "case: an output a job's if: tests for NOT 'true' selects no job: preview keeps its own output"
root=$(repo negated)
change "$root" README.md
run_select "$root" merge_group "$MERGE_GROUP" go-leaf
check "dispatch_browser is answered for its own job, and preview, which selects no job, for its unit" \
  "$(is "$(value dispatch_browser)/$(value preview)" false/false)"

echo "case: the leg verb: a whole file's share, and a reached file as it stands, a file of no label too"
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
: > "$leg_dir/empty.txt"
printf ' \n\t\n' > "$leg_dir/blank.txt"
check "an empty and a blank leg file each give one empty line, the pattern file Bazel is handed" \
  "$(is "$("$select_script" leg "$leg_dir/empty.txt" 1 1 test | tr '\n' N)/$("$select_script" leg "$leg_dir/blank.txt" 2 1 test | tr '\n' N)" N/N)"

echo "case: invocation gives the entire Bazel argv, without shell expansion or free-form additions"
invocation_dir="$work/invocation"
mkdir -p "$invocation_dir"
invocation_paths=(--workspace "/checkout root" --bep-file "/out dir/bep.json" --target-pattern-file "/out dir/targets.txt")
# run_invocation <command> <startup flags> <flags> <CPU wrapper> [path/host/evidence options]: the
# four inputs as the action passes them, each --<input>=<value>.
run_invocation() {
  local command=$1 startup=$2 flags=$3 wrapper=$4
  shift 4
  invocation_status=0
  "$select_script" invocation "${invocation_paths[@]}" --command="$command" --startup-flags="$startup" \
    --flags="$flags" --go-cpu-exec="$wrapper" "$@" \
    > "$invocation_dir/argv" 2> "$invocation_dir/stderr" || invocation_status=$?
  invocation_out=$(python3 - "$invocation_dir/argv" <<'PY'
import json
import sys
from pathlib import Path
data = Path(sys.argv[1]).read_bytes()
assert not data or data.endswith(b"\0"), "argv must end with NUL, not newline"
print(json.dumps([word.decode() for word in data.split(b"\0")[:-1]], separators=(",", ":")))
PY
)
  invocation_err=$(cat "$invocation_dir/stderr")
}
refused_invocation() {
  check "refuses $1 with exit 1 and no argv" "$(is "$invocation_status/$invocation_out" '1/[]')"
  check "  one ::error:: line names $1" \
    "$(is "$(wc -l < "$invocation_dir/stderr")/$(contains "$invocation_err" "^::error::bazel-select invocation: .*$2")" '1/true')"
}
run_invocation test "" $' \t--test_timeout=60  --test_env=EXAMPLE=value\t' ""
check "plain test exits 0, without stderr" "$(is "$invocation_status/$invocation_err" '0/')"
check "plain test has CI, its flags, unzipped outputs, BEP and targets in order" \
  "$(is "$invocation_out" '["test","--config=ci","--test_timeout=60","--test_env=EXAMPLE=value","--nozip_undeclared_test_outputs","--build_event_json_file=/out dir/bep.json","--target_pattern_file=/out dir/targets.txt"]')"
run_invocation build "" "" ""
check "build has no test-only output flag" \
  "$(is "$invocation_status/$invocation_out" '0/["build","--config=ci","--build_event_json_file=/out dir/bep.json","--target_pattern_file=/out dir/targets.txt"]')"
run_invocation test $'--host_jvm_args=-Xmx1g\t--server_javabase=/jdk' '--config=race' ""
check "startup flags precede the command and unit flags follow CI" \
  "$(is "$invocation_out" '["--host_jvm_args=-Xmx1g","--server_javabase=/jdk","test","--config=ci","--config=race","--nozip_undeclared_test_outputs","--build_event_json_file=/out dir/bep.json","--target_pattern_file=/out dir/targets.txt"]')"
run_invocation test "" '--test_arg="two words" --test_arg=* --test_arg=\literal' ""
check "flag quotes, globs and backslashes are literal, with whitespace alone splitting words" \
  "$(is "$invocation_out" '["test","--config=ci","--test_arg=\"two","words\"","--test_arg=*","--test_arg=\\literal","--nozip_undeclared_test_outputs","--build_event_json_file=/out dir/bep.json","--target_pattern_file=/out dir/targets.txt"]')"
run_invocation test "" "" ""
cp "$invocation_dir/argv" "$invocation_dir/default.argv"
defaults_status=0
env COMMAND=build STARTUP_FLAGS=--batch FLAGS=--config=other GO_CPU_EXEC=.github/scripts/go-cpu-exec.py \
  "$select_script" invocation "${invocation_paths[@]}" \
  > "$invocation_dir/argv" 2> "$invocation_dir/stderr" || defaults_status=$?
check "absent options take exactly the action's declared defaults, and a caller's COMMAND, STARTUP_FLAGS, FLAGS and GO_CPU_EXEC are not read" \
  "$(is "$defaults_status/$(cmp -s "$invocation_dir/default.argv" "$invocation_dir/argv" && echo true || echo false)/$(cat "$invocation_dir/stderr")" '0/true/')"
run_invocation test "" "" ".github/scripts/go-cpu-exec.py" --go-cpu-dir "/cpu dir"
check "CPU wrapper and its environment/sandbox arguments are separate argv elements, with run_under kept whole" \
  "$(is "$invocation_out" '["test","--config=ci","--nozip_undeclared_test_outputs","--run_under=/checkout root/.github/scripts/go-cpu-exec.py --bazel","--test_env=GO_CPU_DIR=/cpu dir","--test_env=GITHUB_JOB","--test_env=GITHUB_ACTION","--sandbox_writable_path=/cpu dir","--build_event_json_file=/out dir/bep.json","--target_pattern_file=/out dir/targets.txt"]')"
run_invocation test "--host_jvm_args=-Xmx1g" "--config=race" "" \
  --output_base "/output base" --batch --keep_going \
  --execution_log_compact_file "/out dir/execution.log" --profile "/out dir/profile.json"
check "closed host/evidence options use startup and command segments without changing the unit flags" \
  "$(is "$invocation_out" '["--host_jvm_args=-Xmx1g","--output_base=/output base","--batch","test","--config=ci","--config=race","--nozip_undeclared_test_outputs","--keep_going","--execution_log_compact_file=/out dir/execution.log","--profile=/out dir/profile.json","--build_event_json_file=/out dir/bep.json","--target_pattern_file=/out dir/targets.txt"]')"
run_invocation test "" "--config=race --test_timeout=60" "" --quality --keep_going
check "--quality adds the shared quality configuration after the unit's flags, and nothing else" \
  "$(is "$invocation_status/$invocation_out" '0/["test","--config=ci","--config=race","--test_timeout=60","--config=quality","--nozip_undeclared_test_outputs","--keep_going","--build_event_json_file=/out dir/bep.json","--target_pattern_file=/out dir/targets.txt"]')"
run_invocation build "" "" "" --quality
refused_invocation "--quality beside the build command" "--quality runs .bazelrc's test:quality, a configuration of test alone, and the command is build"
run_invocation run "" "" ""
refused_invocation "another command" "command is run, and a unit is run with test or build"
run_invocation "" "" "" ""
refused_invocation "an explicitly empty command" "command is , and a unit is run with test or build"
for field in command startup-flags flags go-cpu-exec; do
  values=(test "" "" "")
  case "$field" in
    command) values[0]='${{ steps.mode.outputs.command }}' ;;
    startup-flags) values[1]='--host_jvm_args=${{ steps.jvm.outputs.heap }}' ;;
    flags) values[2]='--test_filter=${{ steps.tagged-tests.outputs.filter }}' ;;
    go-cpu-exec) values[3]='${{ steps.cpu.outputs.wrapper }}' ;;
  esac
  run_invocation "${values[@]}" --go-cpu-dir "/cpu dir"
  refused_invocation "unresolved --$field" "${field//-/_} contains an unresolved expression"
done
for option in workspace go-cpu-dir bep-file target-pattern-file output_base execution_log_compact_file profile; do
  run_invocation test "" "" "" "--$option" '${{ steps.path.outputs.file }}'
  refused_invocation "unresolved --$option" "${option//-/_} contains an unresolved expression"
done
run_invocation test "" "" ".github/scripts/go-cpu-exec.py"
refused_invocation "CPU wrapper without a directory" "--go-cpu-exec requires --go-cpu-dir"
run_invocation test "" "" ".github/scripts/go-cpu-exec.py" --go-cpu-dir ""
refused_invocation "CPU wrapper with an empty directory" "--go-cpu-exec requires --go-cpu-dir"
run_invocation test "" "" "" --config=other
refused_invocation "an unlisted configuration option" "unrecognized arguments: --config=other"
run_invocation test "" "" "" -- --config=other //extra:target
refused_invocation "free-form words after --" "unrecognized arguments:"
run_invocation test "" "" "" --out=/other
refused_invocation "an abbreviated option" "unrecognized arguments: --out=/other"

echo "case: runtime-id is the test runtime identity a shell line writes, sha256sum over sha256sum, from the calling workflow and the two pin files"
runtime_root=$(repo runtime-id)
printf '# images\n' > "$runtime_root/.github/ci-images.yaml"
printf '# tools\n' > "$runtime_root/.github/ci-tools.yaml"
# inline_runtime_id <root> <workflow file>: the identity as a shell line writes it in that checkout,
# sha256sum over sha256sum.
inline_runtime_id() {
  local id
  id=$(cd "$1" && sha256sum -- "$2" .github/ci-images.yaml .github/ci-tools.yaml | sha256sum)
  echo "${id%% *}"
}
# runtime_id <workflow file>: the verb in that repository; sets runtime_out, runtime_status and
# runtime_err.
runtime_id() {
  runtime_status=0
  runtime_out=$(cd "$runtime_root" && "$select_script" runtime-id "$1" 2> "$work/runtime.err") || runtime_status=$?
  runtime_err=$(cat "$work/runtime.err")
}
runtime_id .github/workflows/ci-job-daemon-go.yaml
daemon_runtime=$runtime_out
check "it prints the sha256 of sha256sum's lines for the workflow and the pin files, as the shell line writes it" \
  "$(is "$runtime_status/$daemon_runtime" "0/$(inline_runtime_id "$runtime_root" .github/workflows/ci-job-daemon-go.yaml)")"
runtime_id .github/workflows/ci.yaml
check "  another workflow gives its own, as the shell line's does" \
  "$(is "$runtime_out/$([ "$runtime_out" != "$daemon_runtime" ] && echo differs)" "$(inline_runtime_id "$runtime_root" .github/workflows/ci.yaml)/differs")"
printf '# tools moved\n' > "$runtime_root/.github/ci-tools.yaml"
runtime_id .github/workflows/ci-job-daemon-go.yaml
check "  a change to a pin file changes it, as it changes the shell line's" \
  "$(is "$runtime_out/$([ "$runtime_out" != "$daemon_runtime" ] && echo differs)" "$(inline_runtime_id "$runtime_root" .github/workflows/ci-job-daemon-go.yaml)/differs")"
: > "$runtime_root/.github/workflows/empty.yaml"
runtime_id .github/workflows/empty.yaml
check "an empty workflow file is refused, exit 1, naming it" \
  "$(is "$runtime_status/$(contains "$runtime_err" '::error::bazel-select runtime-id: workflow must name a non-empty file: .github/workflows/empty.yaml')" 1/true)"
runtime_id .github/workflows/no-such.yaml
check "a missing workflow file is refused, exit 1" \
  "$(is "$runtime_status/$(contains "$runtime_err" 'workflow must name a non-empty file: .github/workflows/no-such.yaml')" 1/true)"
rm "$runtime_root/.github/ci-images.yaml"
runtime_id .github/workflows/ci.yaml
check "a pin file it cannot read is refused, exit 1, naming it" \
  "$(is "$runtime_status/$(contains "$runtime_err" '.github/ci-images.yaml cannot be read')" 1/true)"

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
          list-only: 'true'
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
check "  and the bazel-test step that runs it, its flags as words, and not the one that only lists the leg's targets (list-only)" \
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

echo "case: finite runner matrices retain irrelevant runtime-selected leg axes and every setup call"
matrix_root=$(repo unit-matrices)
cat > "$matrix_root/.github/workflows/ci.yaml" <<'YAML'
on: pull_request
jobs:
  changes:
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  daemon-go:
    needs: changes
    uses: ./.github/workflows/ci-job-daemon-go.yaml
    with:
      ci-ok-changes: ${{ toJSON(needs.changes) }}
      job: daemon-go
YAML
cat > "$matrix_root/.github/workflows/ci-job-daemon-go.yaml" <<'YAML'
on:
  workflow_call:
    inputs:
      ci-ok-changes:
        type: string
        default: '{}'
      job:
        type: string
jobs:
  daemon-go-legs:
    runs-on: ${{ matrix.runner }}
    strategy:
      matrix:
        runner: [ubuntu-24.04, ubuntu-24.04-arm]
        config: [race]
        leg: ${{ fromJSON(inputs.ci-ok-changes || '{}').result != 'success' && fromJSON('[1, 2, 3]') || fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['daemon-go']['legs'] }}
    env:
      BAZEL_UNIT: daemon-go/legs[3]
      BAZEL_TARGETS: //packages/daemon/...
    steps:
      - uses: ./.github/actions/setup-bazel
        with:
          job: ${{ inputs.job }}
          restore-disk-cache: 'false'
      - uses: ./.github/actions/setup-bazel
        with:
          restore-cache: 'false'
      - uses: ./.github/actions/bazel-test
        with:
          job: daemon-go
          unit: legs
          changes: ${{ inputs.ci-ok-changes }}
          leg: ${{ matrix.leg }}
          flags: --config=${{ matrix.config }}
YAML
matrix_units=$(cd "$matrix_root" && "$select_script" units)
check "both finite runners remain in the inventory without selected-leg outputs" \
  "$(is "$(jq -c '.["daemon-go"].legs.runs | map(.runs_on)' <<<"$matrix_units")" '["ubuntu-24.04","ubuntu-24.04-arm"]')"
check "the unresolved leg axis remains symbolic rather than deleting either cache user" \
  "$(is "$(jq -c '.["daemon-go"].legs.runs | map(.unresolved_matrix | has("leg"))' <<<"$matrix_units")" '[true,true]')"
check "the runtime leg axis is not replaced by the fail-open branch's concrete legs" \
  "$(is "$(jq -c '.["daemon-go"].legs.runs | map(.matrix | has("leg"))' <<<"$matrix_units")" '[false,false]')"
check "each raw restore flag is kept per call, including the repository-only restore" \
  "$(is "$(jq -c '.["daemon-go"].legs.runs[0].setup_bazel_calls' <<<"$matrix_units")" '[{"job":"daemon-go","restore_cache":true,"restore_disk_cache":false},{"job":"","restore_cache":false,"restore_disk_cache":true}]')"
check "the concrete matrix and build configuration are kept on both runs" \
  "$(is "$(jq -c '.["daemon-go"].legs.runs | map([.matrix.runner,.steps[0].flags])' <<<"$matrix_units")" '[["ubuntu-24.04",["--config=race"]],["ubuntu-24.04-arm",["--config=race"]]]')"

cat > "$matrix_root/.github/workflows/ci-job-daemon-go.yaml" <<'YAML'
on: workflow_call
jobs:
  daemon-go:
    runs-on: ${{ matrix.runner }}
    strategy:
      matrix:
        runner: ${{ fromJSON(needs.unknown.outputs.runners) }}
    env:
      BAZEL_UNIT: daemon-go/daemon-go
      BAZEL_TARGETS: //packages/daemon/...
YAML
matrix_status=0
matrix_err=$(cd "$matrix_root" && "$select_script" units 2>&1 >/dev/null) || matrix_status=$?
check "an unresolved runner axis fails instead of silently dropping a cache user" "$(is "$matrix_status" 1)"
check "the refusal identifies the unknown run shape" "$(contains "$matrix_err" 'matrix.runner affects the run shape but cannot be resolved')"

echo "case: batched answer: one tests(//...) query for all test units, plus //... only when a build unit needs it"
root=$(repo batched)
change "$root" packages/daemon/internal/lookpath/lookpath.go
run_select "$root" merge_group "$MERGE_GROUP" go-leaf
check "exits 0" "$(is "$status" 0)"
check "runs two whole-graph queries for all twelve units (tests + build unit)" "$(is "$queries" 2)"
check "the two queries are tests(//...) and //..." \
  "$(is "$(tr '\n' '|' < "$root.run/queries.log")" 'tests("//...")|"//..."|')"
# When the build unit's job runs whole (workflow changed on a PR), only the single tests(//...) query runs.
change "$root" .github/workflows/ci-job-envoy-go-build.yaml
run_select "$root" pull_request "$PULL_REQUEST" go-leaf
check "exits 0 with only test units to answer" "$(is "$status" 0)"
check "runs a single tests(//...) query when no build unit is queried" "$(is "$queries" 1)"
check "the one query is tests(//...)" "$(is "$(cat "$root.run/queries.log")" 'tests("//...")')"
# A unit whose positive pattern matches nothing in the whole-graph sets falls back to a per-unit query.
called "$root" ci-job-pi-shared.yaml pi-shared/pi-shared "//packages/pi-shared:no_such_target"
git -C "$root" commit -qam 'unmatched target' && git -C "$root" tag -f base >/dev/null
change "$root" packages/daemon/internal/lookpath/lookpath.go
run_select "$root" merge_group "$MERGE_GROUP" go-leaf
check "fallback runs after the two whole-graph queries for an unmatched pattern" \
  "$(is "$(grep -c 'no_such_target' "$root.run/queries.log")" 2)"

# The router of the effective rows, in place of write_router's: its changes job runs the real event
# step (ci_router_outputs runs it from this checkout, as it runs ci.yaml's own) and answers from
# steps.select; each job calls a workflow of its own that hands its bazel-test step
# toJSON(needs.changes) and its job.workflow_file_path, as ci.yaml's do.
#   lint             no output gates it (always run): plain steps, each a check its env: marks
#                    (CHECK_CLASS: quality) but the one gated on the event, a marked one gated on
#                    the answer, one whose env reads the runner and a marked step of a local
#                    action; and its unit's step has no if:
#   conflicts        an inline job no output gates (always run), with one marked plain step
#   text-checks      gated on its own output alone, with one marked plain step; its unit's step
#                    names no workflow
#   envoy-go-checks  a slow suite a pull request holds back without its lane label
#   dispatch-memory  a step whose flags and env read the outputs of a step only CI runs
#   daemon-go        a unit on two legs whose legs matrix reads bazel_units, as ci.yaml's units do
write_effective_router() {
  local root=$1
  rm -f "$root"/.github/workflows/*.yaml
  cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: [pull_request, merge_group, workflow_dispatch, schedule]
jobs:
  changes:
    runs-on: ubuntu-24.04-arm
    outputs:
      text_checks: ${{ steps.select.outputs.text_checks }}
      envoy_go_checks: ${{ (!steps.event.outputs.pull_request || contains(fromJSON(steps.event.outputs.labels), 'lane:envoy_go_checks')) && steps.select.outputs.envoy_go_checks || 'false' }}
      dispatch_memory: ${{ steps.select.outputs.dispatch_memory }}
      daemon_go_tests: ${{ steps.select.outputs.daemon_go_tests }}
      bazel_units: ${{ steps.select.outputs.bazel_units }}
      selector_failed: ${{ steps.select.outputs.selector_failed }}
      pull_request: ${{ steps.event.outputs.pull_request }}
    steps:
      - id: event
        run: mkdir -p "$RUNNER_TEMP/event-fields" && bazel/bazel-select.sh event-fields > "$RUNNER_TEMP/event-fields/event-fields.json"
      - id: select
        run: bazel/bazel-select.sh answer
  lint:
    needs: changes
    if: ${{ !cancelled() && !github.event.pull_request.draft && (github.event_name != 'merge_group' || github.run_attempt == '1') }}
    uses: ./.github/workflows/ci-job-lint.yaml
    with:
      ci-ok-changes: ${{ toJSON(needs.changes) }}
  conflicts:
    needs: changes
    if: ${{ !cancelled() && !github.event.pull_request.draft && (github.event_name != 'merge_group' || github.run_attempt == '1') }}
    steps:
      - name: Check no file holds a conflict marker
        env:
          CHECK_CLASS: quality
        run: echo no conflicts
  text-checks:
    needs: changes
    if: needs.changes.outputs.text_checks == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')
    uses: ./.github/workflows/ci-job-text-checks.yaml
    with:
      ci-ok-changes: ${{ toJSON(needs.changes) }}
  envoy-go-checks:
    needs: changes
    if: needs.changes.outputs.envoy_go_checks == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')
    uses: ./.github/workflows/ci-job-envoy-go-checks.yaml
    with:
      ci-ok-changes: ${{ toJSON(needs.changes) }}
  dispatch-memory:
    needs: changes
    if: needs.changes.outputs.dispatch_memory == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')
    uses: ./.github/workflows/ci-job-dispatch-memory.yaml
    with:
      ci-ok-changes: ${{ toJSON(needs.changes) }}
  daemon-go:
    needs: changes
    if: needs.changes.outputs.daemon_go_tests == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')
    uses: ./.github/workflows/ci-job-daemon-go.yaml
    with:
      ci-ok-changes: ${{ toJSON(needs.changes) }}
YAML
  effective_called "$root" lint lint //tools/... <<'YAML'
      - name: Check bun.lock agrees with the workspace manifests
        env:
          CHECK_CLASS: quality
        run: echo lockfile
      - name: Find main's commit under this merge group
        if: ${{ !cancelled() && github.event_name == 'merge_group' }}
        run: echo merge group base
      - name: Check the text when text-checks is selected
        if: fromJSON(inputs.ci-ok-changes).outputs.text_checks == 'true'
        env:
          CHECK_CLASS: quality
        run: echo text
      - name: Check the report
        env:
          CHECK_CLASS: quality
          OUT: ${{ runner.temp }}/report
        run: echo "$OUT"
      - name: Check the notes with a local action
        uses: ./.github/actions/notes-check
        env:
          CHECK_CLASS: quality
      - uses: ./.github/actions/setup-bazel
        with:
          job: lint
          export-go-env: 'true'
      - uses: ./.github/actions/bazel-test
        with:
          job: lint
          unit: lint
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
YAML
  effective_called "$root" text-checks text-checks //packages/daemon/internal/textcheck:textcheck_test <<'YAML'
      - name: Check the text's own rule
        env:
          CHECK_CLASS: quality
        run: echo text rule
      - uses: ./.github/actions/bazel-test
        with:
          job: text-checks
          unit: text-checks
          changes: ${{ inputs.ci-ok-changes }}
YAML
  effective_called "$root" envoy-go-checks envoy-go-checks "//.github/ci/jobs:envoy-go-checks_steps //packages/envoy/scripts/..." <<'YAML'
      - uses: ./.github/actions/bazel-test
        with:
          job: envoy-go-checks
          unit: envoy-go-checks
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
          flags: --test_timeout=900
YAML
  effective_called "$root" dispatch-memory dispatch-memory //packages/envoy/cmd/dispatch:dispatch_test <<'YAML'
      - id: tagged-tests
        run: echo "filter=TestMemory" >> "$GITHUB_OUTPUT"
      - uses: ./.github/actions/bazel-test
        env:
          DISPATCH_TEST_DATABASE_URL: ${{ steps.service-address.outputs.url }}
        with:
          job: dispatch-memory
          unit: dispatch-memory
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
          flags: --test_filter=${{ steps.tagged-tests.outputs.filter }} --test_env=DISPATCH_TEST_DATABASE_URL --test_env=HOME
YAML
  cat > "$root/.github/workflows/ci-job-daemon-go.yaml" <<'YAML'
on:
  workflow_call:
    inputs:
      ci-ok-changes:
        type: string
jobs:
  daemon-go:
    runs-on: ubuntu-24.04
    strategy:
      matrix:
        leg: ${{ fromJSON(inputs.ci-ok-changes || '{}').result != 'success' && fromJSON('[1, 2]') || fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['daemon-go']['legs'] }}
    env:
      BAZEL_UNIT: daemon-go/legs[2]
      BAZEL_TARGETS: //packages/daemon/...
    steps:
      - uses: ./.github/actions/bazel-test
        with:
          job: daemon-go
          unit: legs
          leg: ${{ matrix.leg }}
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
YAML
}

# effective_called <root> <job> <unit> <targets>: .github/workflows/ci-job-<job>.yaml, called with
# ci-ok-changes, one sub-job of that job's name writing the unit, and the steps on stdin.
effective_called() {
  {
    printf 'on:\n  workflow_call:\n    inputs:\n      ci-ok-changes:\n        type: string\njobs:\n'
    printf '  %s:\n    runs-on: ubuntu-24.04\n    env:\n      BAZEL_UNIT: %s/%s\n      BAZEL_TARGETS: %s\n    steps:\n' "$2" "$2" "$3" "$4"
    cat
  } > "$1/.github/workflows/ci-job-$2.yaml"
}

# effective_repo <name>: a repository (repo) whose base commit holds the effective rows' router and
# the two pin files the test runtime identity hashes.
effective_repo() {
  local root
  root=$(repo "$1")
  write_effective_router "$root"
  printf '# images\n' > "$root/.github/ci-images.yaml"
  printf '# tools\n' > "$root/.github/ci-tools.yaml"
  mkdir -p "$root/bazel"
  cp "$script_dir/graph_records.bzl" "$root/bazel/"
  git -C "$root" add -A && git -C "$root" commit -qm 'the effective router' && git -C "$root" tag -f base >/dev/null
  echo "$root"
}

# run_effective <root> [env...] [-- effective args...]: the effective verb after run_select
# (and answer_again), with their inputs, the stand-in Bazel, and no GITHUB_RUN_ID or GITHUB_RUN_ATTEMPT but as
# given. Sets effective_status, effective_out (its output) and effective (effective.json's path).
run_effective() {
  local root=$1
  shift
  local -a given=()
  while [ "$#" -gt 0 ] && [ "$1" != -- ]; do given+=("$1"); shift; done
  [ "$#" -eq 0 ] || shift
  effective_status=0
  effective_out=$(cd "$root" && env -u GITHUB_RUN_ID -u GITHUB_RUN_ATTEMPT BASE="$(git rev-parse base)" "${given[@]}" \
    EVENT_FIELDS="$root.run/event-fields.json" BAZEL="$work/bazel" STUB_LOG="$root.run/queries.log" \
    STUB_TESTS="$testdata/tests.txt" BAZEL_SELECT_DIR="$root.run/select" BAZEL_REACHED_DIR="$root.run/reached" \
    "$select_script" effective "$@" 2>&1) || effective_status=$?
  effective="$root.run/select/effective.json"
}
# pair <job>: that job's one pair in effective.json.
pair() { jq -c --arg job "$1" '.pairs[] | select(.job == $job)' "$effective"; }
# leg_share <file content> <legs> <leg>: the targets the leg verb gives that leg of a test unit's
# leg file of that content.
leg_share() {
  printf '%s\n' "$1" > "$work/leg-share.txt"
  BAZEL="$work/bazel" STUB_LOG="$work/leg-share-queries.log" STUB_TESTS="$testdata/tests.txt" \
    "$select_script" leg "$work/leg-share.txt" "$2" "$3" test
}

echo "case: effective on an empty affected answer: the always-run job's unconditional unit is admitted, and its leg fails as in CI, where an answer that lists no unit uploads no bazel-reached; a job its output leaves false is not admitted"
root=$(effective_repo effective-empty)
change "$root" packages/daemon/internal/lookpath/lookpath.go
run_select "$root" local '{}' go-leaf
check "plans the query" "$(is "$status/$(plan_value mode)" 0/query)"
: > "$root.run/affected/reached.txt"
: > "$root.run/affected/bazel-diff.txt"
answer_again "$root"
check "the answer lists no unit" "$(is "$(units)/$(value text_checks)" '{}/false')"
run_effective "$root"
check "effective exits 0, and writes schema 1" "$(is "$effective_status/$(jq .schema "$effective")" 0/1)"
check "lint's one pair is admitted on leg 1, and refused for the action's own reason: bazel-reached holds no file, so its download failed while changes succeeded" \
  "$(is "$(pair lint | jq -c '[.admitted, .leg, .source, .why]')" "[true,1,null,\"the download of the artifact bazel-reached ended failure while ci.yaml's first job succeeded, so this leg cannot read its targets, and its share of lint/lint whole could leave out a target another leg does not run\"]")"
check "  so its labels are none, and unresolved" \
  "$(is "$(pair lint | jq -c '[.labels, (.unresolved | index("labels") != null)]')" '[[],true]')"
check "  its patterns are the unit's BAZEL_TARGETS, and its legs unknown" \
  "$(is "$(pair lint | jq -c '[.patterns, .legs]')" '[["//tools/..."],null]')"
check "  its inputs are the invocation verb's, at the action's defaults" \
  "$(is "$(pair lint | jq -c .inputs)" '{"command":"test","flags":[],"go-cpu-exec":"","startup-flags":[]}')"
check "  it reads no fact only CI holds, but its labels are unresolved, so it is not complete" \
  "$(is "$(pair lint | jq -c '[.unresolved, .complete]')" '[["labels"],false]')"
check "  and its setup call exports the Go environment" "$(is "$(pair lint | jq -c '.setup_bazel_calls | map(.export_go_env)')" '[true]')"
lint_pair_runtime=$(pair lint | jq -r .runtime_id)
check "  its runtime_id is the runtime-id verb's of the file that defines its sub-job, and the shell line's" \
  "$(is "$lint_pair_runtime/$lint_pair_runtime" "$(cd "$root" && "$select_script" runtime-id .github/workflows/ci-job-lint.yaml)/$(inline_runtime_id "$root" .github/workflows/ci-job-lint.yaml)")"
check "the job is always run in ci-ok's classes, and admitted" \
  "$(is "$(jq -c '.jobs.lint | [.class, .admitted]' "$effective")" '["always_run",true]')"
check "text-checks, whose output the answer left false, is not admitted, and its pair requests nothing" \
  "$(is "$(jq -c '.jobs["text-checks"] | [.class, .admitted]' "$effective")/$(pair text-checks | jq -c '[.admitted, .labels, .source]')" \
    '["selected_by:text_checks",false]/[false,[],null]')"
check "  its step names no workflow, so it has no runtime_id, workflow is unresolved, and it is not complete" \
  "$(is "$(pair text-checks | jq -c '[.runtime_id, (.unresolved | index("workflow") != null), .complete]')" '[null,true,false]')"
check "daemon-go, whose legs matrix reads bazel_units, which lists no leg of it: one pair, not admitted, its leg axis unresolved" \
  "$(is "$(jq -c '[.pairs[] | select(.job == "daemon-go") | [.admitted, .leg, (.unresolved | index("leg") != null), (.unresolved_matrix | has("leg"))]]' "$effective")" \
    '[[false,null,true,true]]')"
check "the decision holds the plan's base, the answer and the changes outputs" \
  "$(is "$(jq -c '.decision | [.event, .selects_as_pull_request, .labels, .mode, .selector_failed, .base == .plan.base, .base_fact, .changes_outputs.text_checks, .changes_unresolved]' "$effective")" \
    '["local",true,[],"query",false,true,null,"false",null]')"
check "plain_checks holds each job that runs a step its env: marks a check, gated or not, and no other job" \
  "$(is "$(jq -c '.plain_checks | keys' "$effective")" '["conflicts","lint","text-checks"]')"
check "  lint's marked steps, each admitted on the run's facts: the plain ones yes, the answer's gated one no; the merge group's step and the bazel-test step, with no mark, are not there" \
  "$(is "$(jq -c '[.plain_checks.lint | .class, .admitted, (.runs[] | [.workflow, .job, .admitted, (.steps | map([.index, .name, .admitted]))])]' "$effective")" \
    '["always_run",true,[".github/workflows/ci-job-lint.yaml","lint",true,[[1,"Check bun.lock agrees with the workspace manifests",true],[3,"Check the text when text-checks is selected",false],[4,"Check the report",true],[5,"Check the notes with a local action",true]]]]')"
check "  a step's run and env as CI gives them, an env value that reads the runner null and unresolved" \
  "$(is "$(jq -c '.plain_checks.lint.runs[0].steps[2] | [.run, .env, .unresolved]' "$effective")" '["echo \"$OUT\"",{"CHECK_CLASS":"quality","OUT":null},["env.OUT"]]')"
check "  a marked step of a local action, with its uses and no run" \
  "$(is "$(jq -c '.plain_checks.lint.runs[0].steps[3] | [.uses, .run]' "$effective")" '["./.github/actions/notes-check",null]')"
check "  the inline job's one step" \
  "$(is "$(jq -c '[.plain_checks.conflicts | .admitted, (.runs[] | [.workflow, .job, (.steps | map([.run, .admitted]))])]' "$effective")" \
    '[true,[".github/workflows/ci.yaml","conflicts",[["echo no conflicts",true]]]]')"
check "  and text-checks' marked step, which the answer does not admit, since it leaves the job's output false" \
  "$(is "$(jq -c '[.plain_checks["text-checks"] | .class, .admitted, (.runs[] | .steps | map([.name, .admitted]))]' "$effective")" \
    '["selected_by:text_checks",false,[["Check the text'"'"'s own rule",false]]]')"
# A bazel-reached that holds a file, but none of lint's: CI uploads it, the download succeeds, and
# lint's leg runs the unit whole.
mkdir -p "$root.run/reached/text-checks"
printf '//packages/daemon/internal/textcheck:textcheck_test\n' > "$root.run/reached/text-checks/text-checks.1.txt"
run_effective "$root"
check "with another unit's file in bazel-reached, lint's pair reads none of its own: the unit whole, for the action's own reason, complete" \
  "$(is "$(pair lint | jq -c '[.source, .why, .legs, .unresolved, .complete]')" '["whole-unlisted","the artifact bazel-reached holds no lint/lint.1.txt",1,[],true]')"
check "  its labels are every test of the unit's patterns" \
  "$(is "$(pair lint | jq -r '.labels[]')" "$(grep '^//tools[/:]' "$testdata/tests.txt" | LC_ALL=C sort)")"
# A second answer and a second plan into the same directories, as two local runs on the default
# ones make: the answer empties bazel-reached before it writes, and a plan that fails leaves no
# record of the run before it.
answer_again "$root"
check "a second answer into the same bazel-reached empties it first: the file put there before is gone" \
  "$([ -d "$root.run/reached" ] && [ -z "$(find "$root.run/reached" -type f)" ] && echo true || echo false)"
run_effective "$root"
check "  so effective reads this answer's bazel-reached, and lint's download fails again" \
  "$(is "$(pair lint | jq -c '[.source, .legs]')" '[null,null]')"
second_plan_status=0
(cd "$root" && env -u NO_BASE_REASON EVENT_FIELDS="$root.run/event-fields.json" BASE= HEAD="$(git rev-parse head)" \
  BAZEL_SELECT_DIR="$root.run/select" GITHUB_OUTPUT="$root.run/plan-second.out" \
  "$select_script" plan > "$root.run/plan-second.log" 2>&1) || second_plan_status=$?
check "a later plan that fails (a local run that names no base and no NO_BASE_REASON) leaves no plan.json, answer.json or effective.json of the run before" \
  "$(is "$second_plan_status/$(for name in plan answer effective; do [ ! -e "$root.run/select/$name.json" ] || echo "$name"; done)" 1/)"

echo "case: effective runs an always-whole unit on every target, even with an empty affected answer or a listed subset"
root=$(effective_repo effective-always-whole)
change "$root" packages/daemon/internal/lookpath/lookpath.go
run_select "$root" local '{}' go-leaf
: > "$root.run/affected/reached.txt"
: > "$root.run/affected/bazel-diff.txt"
answer_again "$root"
check "the answer lists no unit, so no bazel-reached artifact downloads" \
  "$(is "$status/$(units)/$(find "$root.run/reached" -type f)" '0/{}/')"
cat > "$root/.github/workflows/ci-job-lint.yaml" <<'YAML'
on:
  workflow_call:
    inputs:
      ci-ok-changes:
        type: string
jobs:
  lint:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: lint/lint
      BAZEL_TARGETS: //tools/...
      BAZEL_UNIT_2: lint/always
      BAZEL_TARGETS_2: //tools/...
    steps:
      - id: every-run
        uses: ./.github/actions/bazel-test
        with:
          job: lint
          unit: always
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
          always-whole: 'true'
      - id: selected
        uses: ./.github/actions/bazel-test
        with:
          job: lint
          unit: lint
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
      - id: runtime-whole
        uses: ./.github/actions/bazel-test
        with:
          job: lint
          unit: always
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
          always-whole: ${{ steps.choose.outputs.whole }}
YAML
run_effective "$root"
always_pair=$(pair lint | jq -c 'select(.step.id == "every-run")')
check "always-whole ignores the failed download: admitted, whole, no warning reason, complete" \
  "$(is "$effective_status/$(jq -c '[.admitted, .source, .why, .legs, .unresolved, .complete]' <<<"$always_pair")" \
    '0/[true,"whole",null,1,[],true]')"
all_tools=$(grep '^//tools[/:]' "$testdata/tests.txt" | LC_ALL=C sort)
check "  expanding every target of the unit" \
  "$(is "$(jq -r '.labels[]' <<<"$always_pair")" "$all_tools")"
check "the ordinary unit still refuses the failed download while changes succeeded" \
  "$(is "$(pair lint | jq -c 'select(.step.id == "selected") | [.source, .why, .unresolved, .complete]')" \
    "[null,\"the download of the artifact bazel-reached ended failure while ci.yaml's first job succeeded, so this leg cannot read its targets, and its share of lint/lint whole could leave out a target another leg does not run\",[\"labels\"],false]")"
check "an unknown always-whole input stays unresolved, with no claimed labels or complete pair" \
  "$(is "$(pair lint | jq -c 'select(.step.id == "runtime-whole") | [.source, .labels, .unresolved, .complete]')" \
    '[null,[],["always-whole"],false]')"
mkdir -p "$root.run/reached/lint"
printf '//tools/models/cmd/models:models_test\n' > "$root.run/reached/lint/always.1.txt"
run_effective "$root"
always_pair=$(pair lint | jq -c 'select(.step.id == "every-run")')
check "always-whole ignores a one-target subset file: whole, no warning reason, complete" \
  "$(is "$effective_status/$(jq -c '[.source, .why, .complete]' <<<"$always_pair")" '0/["whole",null,true]')"
check "  still expanding every target of the unit, not the file's subset" \
  "$(is "$(jq -r '.labels[]' <<<"$always_pair")" "$all_tools")"

echo "case: graph execution facts come from the step and job, and always-whole ignores the reached file"
root=$(effective_repo effective-graph)
change "$root" packages/daemon/internal/lookpath/lookpath.go
run_select "$root" local '{}' go-leaf
cat > "$root/.github/workflows/ci-job-lint.yaml" <<'YAML'
on:
  workflow_call:
    inputs:
      ci-ok-changes:
        type: string
jobs:
  lint:
    runs-on: ubuntu-24.04
    timeout-minutes: 9
    env:
      BAZEL_UNIT: lint/graph
      BAZEL_TARGETS: //packages/daemon/internal/textcheck:textcheck_test
    steps:
      - &graph
        id: step-bound
        uses: ./.github/actions/bazel-test
        timeout-minutes: ${{ 2 }}
        with: &inputs
          job: lint
          unit: graph
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
          always-whole: 'true'
          graph-checker: test_inventory
      - id: inherited-bound
        uses: ./.github/actions/bazel-test
        with: *inputs
      - <<: *graph
        id: unknown-checker
        with:
          <<: *inputs
          graph-checker: not-a-checker
      - <<: *graph
        id: unresolved-checker
        with:
          <<: *inputs
          graph-checker: ${{ steps.choose.outputs.checker }}
      - <<: *graph
        id: unresolved-bound
        timeout-minutes: ${{ steps.choose.outputs.minutes }}
      - <<: *graph
        id: zero-bound
        timeout-minutes: 0
      - <<: *graph
        id: fractional-bound
        timeout-minutes: 1.5
      - <<: *graph
        id: empty-bound
        timeout-minutes:
      - <<: *graph
        id: ordinary
        with:
          <<: *inputs
          graph-checker: ""
YAML
mkdir -p "$root.run/reached/lint"
printf '//tools/models/cmd/models:models_test\n' > "$root.run/reached/lint/graph.1.txt"
run_effective "$root"
check "graph facts resolve a step's limit expression to seconds, and a step with no limit takes the job's" \
  "$(is "$effective_status/$(pair lint | jq -sc '[.[] | select(.step.id == "step-bound" or .step.id == "inherited-bound") | [.graph, .complete]]')" \
    '0/[[{"bound_seconds":120,"checker":"test_inventory"},true],[{"bound_seconds":540,"checker":"test_inventory"},true]]')"
check "an unknown or unresolved checker and an unresolved, zero, fractional or empty bound leave graph unresolved, its unknown part null" \
  "$(is "$(pair lint | jq -sc '[.[] | select(.step.id | test("^(unknown-checker|unresolved-checker|unresolved-bound|zero-bound|fractional-bound|empty-bound)$")) | [.graph, (.unresolved | index("graph") != null), .complete]]')" \
    '[[{"bound_seconds":120,"checker":null},true,false],[{"bound_seconds":120,"checker":null},true,false],[{"bound_seconds":null,"checker":"test_inventory"},true,false],[{"bound_seconds":null,"checker":"test_inventory"},true,false],[{"bound_seconds":null,"checker":"test_inventory"},true,false],[{"bound_seconds":null,"checker":"test_inventory"},true,false]]')"
check "a step without graph preparation has an explicit null graph and remains complete" \
  "$(is "$(pair lint | jq -c 'select(.step.id == "ordinary") | [has("graph"), .graph, .complete]')" '[true,null,true]')"
check "the always-whole graph unit ignores the downloaded subset and takes its own one target" \
  "$(is "$(pair lint | jq -sc 'all(.[]; .source == "whole" and .labels == ["//packages/daemon/internal/textcheck:textcheck_test"])')" true)"
rm "$root.run/reached/lint/graph.1.txt"
run_effective "$root"
check "the same graph unit also resolves whole with no file for its leg" \
  "$(is "$(pair lint | jq -c 'select(.step.id == "step-bound") | [.source, .labels, .complete]')" \
    '["whole",["//packages/daemon/internal/textcheck:textcheck_test"],true]')"

echo "case: effective on a held-back lane: a pull request without its label does not admit it, one with the label does, and a local run, a pull request with no labels, does not"
root=$(effective_repo effective-lane)
change "$root" .github/workflows/ci.yaml
# lane: the job's admitted, its pair's, and the changes output after the label term.
lane() { jq -c '[.jobs["envoy-go-checks"].admitted, (.pairs[] | select(.job == "envoy-go-checks") | .admitted), .decision.changes_outputs.envoy_go_checks]' "$effective"; }
run_select "$root" pull_request "$PULL_REQUEST" go-leaf OUTCOMES="plan=success setup=skipped affected=skipped"
check "plans the workflow mode: ci.yaml changed, so the answer selects every job" \
  "$(is "$status/$(plan_value mode)/$(value envoy_go_checks)" 0/workflow/true)"
run_effective "$root" GITHUB_RUN_ATTEMPT=1
check "a pull request with no lane label: the label term holds the suite back, and it is not admitted" \
  "$(is "$effective_status/$(lane)" '0/[false,false,"false"]')"
check "  text-checks, a job its output selects and not one ci-ok runs on every change, is admitted, and so is its marked plain step" \
  "$(is "$(jq -c '[.plain_checks["text-checks"] | .class, .admitted, (.runs[] | .steps | map([.name, .admitted]))]' "$effective")" \
    '["selected_by:text_checks",true,[["Check the text'"'"'s own rule",true]]]')"
pull_request_lane=$(lane)
pull_request_lint=$(jq -c '.jobs.lint.admitted' "$effective")
run_effective "$root"
check "the same pull request with no GITHUB_RUN_ATTEMPT: each job's if: reads the attempt only on a merge group, so its admission is the same as with attempt 1" \
  "$(is "$(lane)/$(jq -c '.jobs.lint.admitted' "$effective")" "$pull_request_lane/$pull_request_lint")"
run_select "$root" pull_request '{"pull_request": {"number": 7, "draft": false, "base": {"sha": "BASE"}, "labels": [{"name": "lane:envoy_go_checks"}]}}' go-leaf \
  OUTCOMES="plan=success setup=skipped affected=skipped"
run_effective "$root" GITHUB_RUN_ATTEMPT=1
check "the pull request with the lane label admits it" "$(is "$(lane)/$(jq -c .decision.labels "$effective")" '[true,true,"true"]/["lane:envoy_go_checks"]')"
check "  on the answer's whole file, for the answer's reason, with the step's own flags" \
  "$(is "$(pair envoy-go-checks | jq -c '[.source, .why, .inputs.flags]')" '["whole","this change edits .github/workflows/ci.yaml",["--test_timeout=900"]]')"
check "  its labels the leg split of that whole file" \
  "$(is "$(pair envoy-go-checks | jq -r '.labels[]')" "$(leg_share $'whole\n//.github/ci/jobs:envoy-go-checks_steps\n//packages/envoy/scripts/...' 1 1)")"
run_select "$root" local '{}' go-leaf OUTCOMES="plan=success setup=skipped affected=skipped"
run_effective "$root"
check "a local run selects as a pull request with no labels: the label term holds the suite back, as on the pull request without its label" \
  "$(is "$effective_status/$(lane)/$(jq -c '[.decision.selects_as_pull_request, .decision.labels]' "$effective")" "0/$pull_request_lane/[true,[]]")"
check "  its event step's outputs are a pull request's with no labels" \
  "$(is "$(jq -c .decision.event_outputs "$effective")" '{"labels":"[]","pull_request":"true"}')"
cp "$effective" "$work/effective-local.json"
run_effective "$root" GITHUB_EVENT_NAME=pull_request GITHUB_ACTIONS=true CI=true GITHUB_RUN_ATTEMPT=2 GITHUB_RUN_ID=99 \
  GITHUB_REF=refs/pull/7/merge GITHUB_SHA=abc
check "  and the local export is the same byte for byte under a pull request's GitHub and CI variables" \
  "$(cmp -s "$work/effective-local.json" "$effective" && echo true || echo false)"
check "the local run's daemon-go, its legs matrix read from the answer: a pair on each of its two legs, admitted" \
  "$(is "$(jq -c '[.pairs[] | select(.job == "daemon-go") | [.leg, .admitted, .source, .matrix.leg]]' "$work/effective-local.json")" \
    '[[1,true,"whole",1],[2,true,"whole",2]]')"
check "  each with its leg's share of the whole unit" \
  "$(is "$(jq -r '.pairs[] | select(.job == "daemon-go" and .leg == 2) | .labels[]' "$work/effective-local.json")" "$(leg_share $'whole\n//packages/daemon/...' 2 2)")"

echo "case: effective on a step whose flag and env read another step's outputs: they stay unresolved, and the pair is not claimed complete"
memory=$(jq -c '.pairs[] | select(.job == "dispatch-memory")' "$work/effective-local.json")
check "the pair is admitted, and its labels are known" \
  "$(is "$(jq -c '[.admitted, .source, .labels]' <<<"$memory")" '[true,"whole",["//packages/envoy/cmd/dispatch:dispatch_test"]]')"
check "  its flag keeps the expression intact, and flags is unresolved" \
  "$(is "$(jq -c '[.inputs.flags[0], (.unresolved | index("flags") != null)]' <<<"$memory")" '["--test_filter=${{ steps.tagged-tests.outputs.filter }}",true]')"
check "  its env reads steps.service-address: null and unresolved, so its forward is unresolved; HOME's is inherited" \
  "$(is "$(jq -c '[.env.step.DISPATCH_TEST_DATABASE_URL, (.unresolved | index("env.step.DISPATCH_TEST_DATABASE_URL") != null), .forwarded]' <<<"$memory")" \
    '[null,true,{"DISPATCH_TEST_DATABASE_URL":"unresolved","HOME":"inherited"}]')"
check "  so it is not complete, while lint's pair, which reads no such fact, is" \
  "$(is "$(jq -c .complete <<<"$memory")/$(jq -c '.pairs[] | select(.job == "lint") | .complete' "$work/effective-local.json")" false/true)"

echo "case: effective resolves runner.temp only when its caller supplies --runner-temp"
effective_called "$root" lint lint //tools/... <<'YAML'
      - name: Check a report under runner.temp
        env:
          CHECK_CLASS: quality
          OUT: ${{ runner.temp }}/report
        run: echo "$OUT"
      - uses: ./.github/actions/bazel-test
        env:
          GOCACHE: ${{ runner.temp }}/go-build-darwin
        with:
          job: lint
          unit: lint
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
YAML
run_effective "$root"
check "without --runner-temp the step env stays unresolved and the pair incomplete" \
  "$(is "$effective_status/$(pair lint | jq -c '[.env.step.GOCACHE, .unresolved, .complete]')" '0/[null,["env.step.GOCACHE"],false]')"
check "without --runner-temp the decision has no runner context" \
  "$(is "$(jq '.decision | has("runner")' "$effective")" false)"
run_effective "$root" -- --runner-temp '/some/dir with spaces'
check "--runner-temp resolves the step env and makes its pair complete" \
  "$(is "$effective_status/$(pair lint | jq -c '[.env.step.GOCACHE, .unresolved, .complete]')" '0/["/some/dir with spaces/go-build-darwin",[],true]')"
check "--runner-temp is recorded in the decision" \
  "$(is "$(jq -c '.decision.runner' "$effective")" '{"temp":"/some/dir with spaces"}')"
check "the same runner context resolves marked plain steps" \
  "$(is "$(jq -c '.plain_checks.lint.runs[0].steps[0] | [.env.OUT, .unresolved]' "$effective")" '["/some/dir with spaces/report",[]]')"
for invalid in '' '${{ runner.temp }}'; do
  run_effective "$root" -- --runner-temp "$invalid"
  check "effective refuses an empty or unresolved runner directory through Failed" \
    "$(is "$effective_status/$(contains "$effective_out" '^::error::bazel-select effective: --runner-temp requires')" 1/true)"
done
run_effective "$root" -- --unknown-option
check "effective refuses unknown arguments through Failed" \
  "$(is "$effective_status/$(contains "$effective_out" '^::error::bazel-select effective: unrecognized arguments: --unknown-option$')" 1/true)"
run_effective "$root" -- --runner-temp
check "effective refuses a missing runner directory through Failed" \
  "$(is "$effective_status/$(contains "$effective_out" '^::error::bazel-select effective: argument --runner-temp: expected one argument$')" 1/true)"

echo "case: effective exports only resolved positive paths of admitted cache restores before the Bazel step"
effective_called "$root" lint lint //tools/... <<'YAML'
      - uses: ' actions/cache/restore@0123456789abcdef '
        if: true
        with:
          path: |
            ${{ runner.temp }}/go-build-darwin
            /shared/literal
            ${{ runner.temp }}/ci-unit-openapi

            !foo
            ${{ steps.x.outputs.path }}
            ${{ runner.temp }}/go-build-darwin
      - uses: actions/cache/restore
        with:
          path: /shared/literal
      - uses: actions/cache/restore@0123456789abcdef
        if: false
        with:
          path: ${{ runner.temp }}/false-restore
      - uses: actions/cache/restore@0123456789abcdef
        if: steps.x.outputs.restore == 'true'
        with:
          path: ${{ runner.temp }}/unknown-restore
      - uses: actions/cache@0123456789abcdef
        with:
          path: ${{ runner.temp }}/not-a-restore
      - uses: ./.github/actions/bazel-test
        env:
          GOCACHE: ${{ runner.temp }}/go-build-darwin
        with:
          job: lint
          unit: lint
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
      - uses: actions/cache/restore@0123456789abcdef
        with:
          path: ${{ runner.temp }}/late-restore
YAML
run_effective "$root"
check "without --runner-temp only the literal restore path is exported, once" \
  "$(is "$effective_status/$(pair lint | jq -c .cache_restore_paths)" '0/["/shared/literal"]')"
run_effective "$root" -- --runner-temp '/some/dir with spaces'
check "with --runner-temp resolved positive paths are sorted and deduplicated, with no exclusions or unknown paths" \
  "$(is "$effective_status/$(pair lint | jq -c .cache_restore_paths)" \
    '0/["/shared/literal","/some/dir with spaces/ci-unit-openapi","/some/dir with spaces/go-build-darwin"]')"
check "a false or unknown restore gate, another cache action and a later restore contribute no paths" \
  "$(is "$(pair lint | jq -c '[.cache_restore_paths[] | select(test("false-restore|unknown-restore|not-a-restore|late-restore"))]')" '[]')"

echo "case: the bazel-test action's step runs its unit whole when changes did not succeed or left the leg no file, and fails a leg whose download failed while changes succeeded"
# .github/actions/bazel-test's run step, as the runner runs it (bash -eo pipefail), in a repository
# the rows above build, with GITHUB_ACTION_PATH at the action itself, so it calls this
# bazel-select.sh. Main's rule
# (.github/ci-notes/ci.md#the-fail-open-jobs-and-what-they-buy-while-changes-is-broken): a job
# whose `changes` did not succeed runs its unit whole. So a leg with a changes result other than
# success, a leg handed no changes whose download failed, and a leg whose artifact holds no file for
# it run their share of the unit's patterns, the share a leg of a unit the answer runs whole takes;
# a leg handed a changes that succeeded, whose download failed, fails and runs nothing. Bazel's
# queries go to the stand-in above; any other command logs its words and the targets it was handed.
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
[ -z "${RAN_ARGV:-}" ] || printf '%s\0' "$@" >> "$RAN_ARGV"
[ -z "${RAN_RUNTIME:-}" ] || printf '%s\n' "${LEGION_TEST_RUNTIME_ID-unset}" >> "$RAN_RUNTIME"
for word; do
  case $word in --target_pattern_file=*) cat "${word#--target_pattern_file=}" >> "$RAN_TARGETS" ;; esac
done
if [ -n "${GRAPH_AUDIT_RECORDS:-}" ]; then
  python3 - "$@" <<'PY' || exit $?
import json
import os
from pathlib import Path
import subprocess
import sys

run = Path(os.environ["RUNNER_TEMP"])
records = Path(os.environ["GRAPH_AUDIT_RECORDS"])
assert records == run / "bazel-test/daemon-go-legs-1.graph/records"
assert (records.parent / "prepare.exit").read_text() == "0\n"
assert not (records.parent / "native.exit").exists()
assert not (records.parent / "verify.exit").exists()
assert (run / "prepared-labels.txt").read_text() == "//bazel:test_inventory\n"
head = subprocess.check_output(["git", "rev-parse", "--verify", "HEAD"], text=True).strip()
assert os.environ["GRAPH_AUDIT_HEAD"] == head
requests = list((records / "test_inventory").glob("*/request"))
query = next(path for path in requests if json.loads(path.read_text())["tool"] == "bazel")
assert (query.parent / "stdout").read_text() == "//bazel:test_inventory\n"
assert any(json.loads(path.read_text())["tool"] == "git"
           and (path.parent / "stdout").read_text().strip() == head for path in requests)
for word in sys.argv[1:]:
    for name in ("--build_event_json_file", "--execution_log_compact_file", "--profile"):
        if word.startswith(name + "="):
            Path(word.split("=", 1)[1]).write_text("native fixture evidence\n")
(run / "graph-native.json").write_text(json.dumps({"records": str(records), "head": head}))
PY
fi
exit "${RAN_NATIVE_STATUS:-0}"
STUB
chmod +x "$action_bin/bazel"
action_root=$(repo action-step)
# The step hashes the calling workflow (its `workflow` input, the caller's
# job.workflow_file_path) and the two pin files into the test runtime identity.
for pins in ci-images ci-tools; do
  [ -s "$action_root/.github/$pins.yaml" ] || echo "# $pins fixture" > "$action_root/.github/$pins.yaml"
done
# run_action_step <run dir> <changes JSON> <leg> [<list-only> <download> <always-whole>
#   <graph-checker> <command> <native status>]: the step for daemon-go/legs (three legs, in the
# router above) on that leg, with RUNNER_TEMP at <run dir>. Defaults: list-only and always-whole
# false, download success, no graph checker, command test and native status 0. Sets action_status,
# action_out (its output), ran (the targets bazel test was handed) and labels (its labels output).
run_action_step() {
  local run=$1 changes=$2 leg=$3 list_only=${4:-false} download=${5:-success} always_whole=${6:-false} checker=${7:-} command=${8:-test}
  : > "$run/ran.log"
  : > "$run/ran.txt"
  : > "$run/ran.argv"
  : > "$run/output"
  action_status=0
  action_out=$(cd "$action_root" &&
    env PATH="$action_bin:$PATH" BAZEL="$action_bin/bazel" STAND_IN="$work/bazel" STUB_LOG="$run/queries.log" \
      STUB_TESTS="${action_tests:-$testdata/tests.txt}" RAN_LOG="$run/ran.log" RAN_TARGETS="$run/ran.txt" \
      RAN_ARGV="$run/ran.argv" RAN_NATIVE_STATUS="${9:-0}" RUNNER_TEMP="$run" \
      GITHUB_ACTION_PATH="$script_dir/../.github/actions/bazel-test" GITHUB_WORKSPACE="$action_root" \
      GITHUB_OUTPUT="$run/output" JOB=daemon-go UNIT=legs LEG="$leg" FLAGS= STARTUP_FLAGS= COMMAND="$command" WORKFLOW_FILE=.github/workflows/ci.yaml \
      GO_CPU_EXEC= GRAPH_CHECKER="$checker" LIST_ONLY="$list_only" ALWAYS_WHOLE="$always_whole" DOWNLOAD="$download" CHANGES="$changes" \
      bash --noprofile --norc -eo pipefail "$action_step" 2>&1) || action_status=$?
  ran=$(cat "$run/ran.txt")
  labels=$(sed -n 's/^labels=//p' "$run/output")
}
SUCCEEDED='{"result": "success", "outputs": {}}'
FAILED='{"result": "failure", "outputs": {}}'

echo "case: the graph-checker action prepares real records, binds native execution and gates afterward"
plain_action_root=$action_root
action_root=$(repo action-graph-step)
mkdir -p "$action_root/bazel"
cp "$script_dir/graph-records.sh" "$script_dir/graph_records.bzl" "$script_dir/bazel_patterns.py" "$action_root/bazel/"
for pins in ci-images ci-tools; do
  printf '# %s fixture\n' "$pins" > "$action_root/.github/$pins.yaml"
done
called "$action_root" ci-job-daemon-go.yaml daemon-go/legs //bazel:test_inventory
printf '//bazel:test_inventory\n' > "$action_root/tests.txt"
action_tests="$action_root/tests.txt"
cat > "$action_root/bazel/test-inventory.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[ -z "${GRAPH_AUDIT_RECORDS+x}" ] && [ -z "${GRAPH_AUDIT_HEAD+x}" ]
python3 bazel/bazel_patterns.py query -- '"//bazel:test_inventory"' > "$RUNNER_TEMP/prepared-labels.txt"
SH
git -C "$action_root" add -A
git -C "$action_root" commit -qm 'graph action fixture'
graph_head=$(git -C "$action_root" rev-parse --verify HEAD)
for native_status in 0 3; do
  run="$work/action-graph-native-$native_status"
  mkdir -p "$run"
  run_action_step "$run" "$SUCCEEDED" 1 false skipped true test_inventory test "$native_status"
  graph_out="$run/bazel-test/daemon-go-legs-1"
  check "graph-checker native exit $native_status: real preparation, native records and final gate with exit passthrough" \
    "$(is "$action_status/$ran/$(cat "$graph_out/graph/prepare.exit")/$(cat "$graph_out/graph/native.exit")/$(cat "$graph_out/graph/verify.exit")" "$native_status///bazel:test_inventory/0/$native_status/0")"
  check "graph-checker native exit $native_status: argv and native evidence requests stay in the leg directory" \
    "$(python3 - "$run" "$graph_head" <<'PY'
import json
from pathlib import Path
import sys

run, head = Path(sys.argv[1]), sys.argv[2]
out = run / "bazel-test/daemon-go-legs-1"
argv = (out / "argv").read_bytes()
words = argv.decode().split("\0")[:-1]
observed = json.loads((run / "graph-native.json").read_text())
print(str(argv.endswith(b"\0") and argv == (run / "ran.argv").read_bytes()
          and argv == (run / "bazel-test/daemon-go-legs-1.argv").read_bytes()
          and (out / "targets.txt").read_text() == "//bazel:test_inventory\n"
          and observed == {"head": head, "records": str(run / "bazel-test/daemon-go-legs-1.graph/records")}
          and all(words.count(f"{flag}={out / name}") == 1 and (out / name).stat().st_size
                  for flag, name in (("--build_event_json_file", "bep.json"),
                                     ("--execution_log_compact_file", "execution-log.binpb.zst"),
                                     ("--profile", "profile.json.gz")))
          and words.count(f"--target_pattern_file={out / 'targets.txt'}") == 1).lower())
PY
)"
done
action_root=$plain_action_root
unset action_tests
# changes failed before its upload step: no artifact, and every leg runs its share of the unit
# whole alike, so the legs together run every test of the unit once.
run="$work/action-no-artifact"
mkdir -p "$run"
every=""
for leg in 1 2 3; do
  run_action_step "$run" "$FAILED" "$leg" false failure
  check "changes failed and left no artifact, leg $leg of 3: exits 0" "$(is "$action_status" 0)"
  check "  runs bazel test once" "$(is "$(grep -c '^test --config=ci ' "$run/ran.log" || true)" 1)"
  check "  on the leg's share of the unit whole, as a whole file of the answer gives it" "$(is "$ran" "$(leg_share "$DAEMON_LEGS_WHOLE" 3 "$leg")")"
  [ "$leg" != 1 ] || no_artifact_out=$action_out
  every="$every$ran"$'\n'
done
check "  the three legs run each test of the unit's patterns once" \
  "$(is "$(sort <<<"${every%$'\n'}")" "$(grep -E '^//packages/daemon[:/]' "$testdata/tests.txt" | grep -v '^//packages/daemon/internal/daemon:' | grep -v '^//packages/daemon/cmd/legion:' | sort)")"
check "  and the step says why" \
  "$(contains "$no_artifact_out" "::warning::bazel-test: ci.yaml's first job (changes) ended failure, so daemon-go/legs runs whole")"
# changes succeeded and this leg's download failed: the other legs run their files, so a share of
# the unit whole here could leave a reached target unrun; the leg fails and runs nothing.
run_action_step "$run" "$SUCCEEDED" 1 false failure
check "the download failed, changes succeeded: exit 1, and no bazel test runs" \
  "$(is "$action_status/$(cat "$run/ran.log")" 1/)"
check "  naming the download" \
  "$(contains "$action_out" "::error::bazel-test: the download of the artifact bazel-reached ended failure")"
# No changes was handed in, as by browser-image.yaml's one-leg step: a failed download runs the
# leg's share of the unit whole, which for one leg is the whole unit.
run_action_step "$run" "" 1 false failure
check "the download failed, no changes handed in: exits 0, on its share of the unit whole" \
  "$(is "$action_status/$ran" "0/$(leg_share "$DAEMON_LEGS_WHOLE" 3 1)")"
check "  and says why" \
  "$(contains "$action_out" "::warning::bazel-test: no changes was handed in and the artifact bazel-reached did not download, so daemon-go/legs runs whole")"
run_action_step "$run" "$SUCCEEDED" 1 true failure
check "list-only, the download failed, changes succeeded: exit 1, and no labels" "$(is "$action_status/$labels" 1/)"
run="$work/action-always-whole"
mkdir -p "$run/bazel-reached/daemon-go"
for download in skipped failure; do
  run_action_step "$run" "$SUCCEEDED" 1 false "$download" true
  check "always-whole, download $download: exits 0 and runs its share of the whole unit" \
    "$(is "$action_status/$ran" "0/$(leg_share "$DAEMON_LEGS_WHOLE" 3 1)")"
  check "  without a fail-open warning" "$(is "$(contains "$action_out" '::warning::')" false)"
done
printf '//packages/daemon/internal/lookpath:lookpath_test\n' > "$run/bazel-reached/daemon-go/legs.1.txt"
run_action_step "$run" "$SUCCEEDED" 1 false success true
check "always-whole ignores the downloaded subset and runs its share of the whole unit" \
  "$(is "$action_status/$ran" "0/$(leg_share "$DAEMON_LEGS_WHOLE" 3 1)")"
check "  still without a fail-open warning" "$(is "$(contains "$action_out" '::warning::')" false)"

for invalid in command whole list labels; do
  run="$work/action-graph-$invalid"
  mkdir -p "$run"
  graph_command=test graph_whole=true graph_list=false
  case "$invalid" in
    command) graph_command=build ;;
    whole) graph_whole=false ;;
    list) graph_list=true ;;
  esac
  run_action_step "$run" "$SUCCEEDED" 1 "$graph_list" skipped "$graph_whole" test_inventory "$graph_command"
  check "graph-checker refuses $invalid before any native Bazel run" \
    "$(is "$action_status/$ran/$(contains "$action_out" '::error::bazel-test: graph-checker requires')" '1//true')"
done
# The download succeeded and holds no file for this leg, as for a leg of a fixed matrix wider than
# the legs the answer gave the unit: the other legs run every reached target, and this one its
# share of the unit whole.
run="$work/action-no-leg-file"
mkdir -p "$run/bazel-reached/daemon-go"
printf '//packages/daemon/internal/lookpath:lookpath_test\n' > "$run/bazel-reached/daemon-go/legs.1.txt"
run_action_step "$run" "$SUCCEEDED" 2
check "the download succeeded with no file for leg 2: exits 0, on its share of the unit whole" \
  "$(is "$action_status/$ran" "0/$(leg_share "$DAEMON_LEGS_WHOLE" 3 2)")"
check "  and says why" \
  "$(contains "$action_out" "::warning::bazel-test: the artifact bazel-reached holds no daemon-go/legs.2.txt, so daemon-go/legs runs whole")"
run="$work/action-failed"
mkdir -p "$run/bazel-reached/daemon-go"
printf '//packages/daemon/internal/lookpath:lookpath_test\n' > "$run/bazel-reached/daemon-go/legs.1.txt"
run_action_step "$run" "$FAILED" 1
check "changes failed, and the artifact names one test for the leg: exits 0" "$(is "$action_status" 0)"
check "  runs the leg's share of the unit whole, not the file's one test" "$(is "$ran" "$(leg_share "$DAEMON_LEGS_WHOLE" 3 1)")"
check "  and says why" \
  "$(contains "$action_out" "::warning::bazel-test: ci.yaml's first job (changes) ended failure, so daemon-go/legs runs whole")"
run_action_step "$run" "$SUCCEEDED" 1
check "changes succeeded, with that artifact: the leg runs the file's one test" \
  "$(is "$ran" //packages/daemon/internal/lookpath:lookpath_test)"
run_action_step "$run" "" 1
check "a step handed no changes reads the artifact alone: the leg runs the file's one test" \
  "$(is "$action_status/$ran" 0///packages/daemon/internal/lookpath:lookpath_test)"
# list-only, as a step before the leg's run reads the targets that run takes (an install one
# target needs): the same targets as its output, and no bazel test.
run_action_step "$run" "$SUCCEEDED" 1 true
check "list-only, changes succeeded, with that artifact: exits 0, its labels the file's one test" \
  "$(is "$action_status/$labels" '0/["//packages/daemon/internal/lookpath:lookpath_test"]')"
check "  and runs no bazel test" "$(is "$(cat "$run/ran.log")" "")"
# The leg's run after its list-only step runs the targets that step read, whatever its own
# download gave: here its download failed and the artifact's file for the leg is gone, either of
# which alone would fail the leg or run the unit whole.
rm "$run/bazel-reached/daemon-go/legs.1.txt"
run_action_step "$run" "$SUCCEEDED" 1 false failure
check "the run after a list-only step, its artifact gone, runs the targets that step read" \
  "$(is "$action_status/$ran" 0///packages/daemon/internal/lookpath:lookpath_test)"
check "  and says so" "$(contains "$action_out" "bazel-test: daemon-go/legs leg 1 runs the targets its list-only step read")"
run_action_step "$run" "$FAILED" 2 true
check "list-only, changes failed: its labels are the leg's share of the unit whole, as the run takes it" \
  "$(is "$action_status/$labels" "0/$(leg_share "$DAEMON_LEGS_WHOLE" 3 2 | jq -R . | jq -sc .)")"
check "  and runs no bazel test" "$(is "$(cat "$run/ran.log")" "")"
run_action_step "$run" "failure" 1
check "a step handed changes that are no toJSON(needs.changes): exit 1" "$(is "$action_status" 1)"
check "  naming the input, and running nothing" \
  "$(is "$(contains "$action_out" "::error::bazel-test: the input changes holds no toJSON(needs.changes) with a result")/$ran" true/)"

echo "case: resolve-leg is the action's rule: from the changes input, the download, bazel-reached and the leg's directory, the source, reason, legs and file the leg reads"
run="$work/resolve-leg"
mkdir -p "$run/bazel-reached/daemon-go" "$run/out"
# resolved_leg <leg> [<changes> <download outcome> <list-only> <always-whole>]: the resolver's answer for that leg
# of daemon-go/legs, over this run's bazel-reached, with this run's out as the leg's directory; the
# changes are $SUCCEEDED unless given ("" for none), the download succeeded unless given, and the
# step is not list-only unless given. The optional always-whole argument is omitted unless given.
resolved_leg() {
  local -a always_whole=()
  if [ "$#" -ge 5 ]; then always_whole=("$5"); fi
  (cd "$action_root" && "$select_script" resolve-leg "$run/bazel-reached" daemon-go legs "$1" "${2-$SUCCEEDED}" \
    "${3:-success}" "$run/out" "${4:-false}" "${always_whole[@]}")
}
printf '//packages/daemon/internal/lookpath:lookpath_test\n' > "$run/bazel-reached/daemon-go/legs.1.txt"
check "a leg file: listed, no reason, over the unit's one leg file, read where it is" \
  "$(is "$(resolved_leg 1)" "{\"source\":\"listed\",\"why\":null,\"legs\":1,\"file\":\"$run/bazel-reached/daemon-go/legs.1.txt\"}")"
check "an explicit ninth argument false gives the same listed leg as the eight-argument call" \
  "$(is "$(resolved_leg 1 "$SUCCEEDED" success false false)" "$(resolved_leg 1)")"
check "an explicit ninth argument true ignores the subset and a skipped download, with no warning reason" \
  "$(is "$(resolved_leg 1 "$SUCCEEDED" skipped false true)" \
    "{\"source\":\"whole\",\"why\":null,\"legs\":3,\"file\":\"$run/out/whole.txt\"}")"
check "  writing the whole unit's patterns, not the file's one target" \
  "$(file_is "$run/out/whole.txt" "$DAEMON_LEGS_WHOLE")"
check "always-whole also ignores a failed download" \
  "$(is "$(resolved_leg 1 "$SUCCEEDED" failure false true | jq -c '[.source, .why, .legs]')" '["whole",null,3]')"
resolved_status=0
resolved_err=$(cd "$action_root" && "$select_script" resolve-leg "$run/bazel-reached" daemon-go nosuch 1 \
  "$SUCCEEDED" skipped "$run/out" false true 2>&1 >/dev/null) || resolved_status=$?
check "always-whole still refuses an unknown unit through the action's error" \
  "$(is "$resolved_status/$resolved_err" \
    "1/::error::bazel-test: no BAZEL_UNIT of the workflows names daemon-go/nosuch, so this leg has no patterns to run whole")"
for n in 1 2 3; do printf '%s\n' "$DAEMON_LEGS_WHOLE" > "$run/bazel-reached/daemon-go/legs.$n.txt"; done
check "a whole file: whole, no reason, over the unit's 3 leg files, read where it is" \
  "$(is "$(resolved_leg 2)" "{\"source\":\"whole\",\"why\":null,\"legs\":3,\"file\":\"$run/bazel-reached/daemon-go/legs.2.txt\"}")"
rm "$run/bazel-reached/daemon-go/legs.3.txt"
check "no file for the leg: whole-unlisted, with its reason, over the unit's 3 legs, from the whole.txt it writes into the leg's directory" \
  "$(is "$(resolved_leg 3)" "{\"source\":\"whole-unlisted\",\"why\":\"the artifact bazel-reached holds no daemon-go/legs.3.txt\",\"legs\":3,\"file\":\"$run/out/whole.txt\"}")"
check "  which holds the line whole and the unit's patterns, as the first job writes a whole unit's file" \
  "$(printf '%s\n' "$DAEMON_LEGS_WHOLE" | cmp -s - "$run/out/whole.txt" && echo true || echo false)"
check "changes that failed: the unit whole, for that reason" \
  "$(is "$(resolved_leg 1 "$FAILED" | jq -c '[.source, .why]')" "[\"whole-unlisted\",\"ci.yaml's first job (changes) ended failure\"]")"
check "no changes handed in and the download failed: the unit whole, for that reason" \
  "$(is "$(resolved_leg 1 "" failure | jq -c '[.source, .why]')" '["whole-unlisted","no changes was handed in and the artifact bazel-reached did not download"]')"
resolved_status=0
resolved_err=$(resolved_leg 1 "$SUCCEEDED" failure 2>&1 >/dev/null) || resolved_status=$?
check "a failed download while changes succeeded: the resolver refuses, exit 1, with the action's error line" \
  "$(is "$resolved_status/$resolved_err" "1/::error::bazel-test: the download of the artifact bazel-reached ended failure while ci.yaml's first job succeeded, so this leg cannot read its targets, and its share of daemon-go/legs whole could leave out a target another leg does not run")"
resolved_status=0
resolved_err=$(resolved_leg 1 "$SUCCEEDED" failure false false 2>&1 >/dev/null) || resolved_status=$?
check "an explicit false preserves the failed-download refusal" \
  "$(is "$resolved_status/$(contains "$resolved_err" '::error::bazel-test: the download of the artifact bazel-reached ended failure')" 1/true)"
resolved_status=0
resolved_err=$(resolved_leg 1 failure 2>&1 >/dev/null) || resolved_status=$?
check "changes that hold no toJSON(needs.changes): the resolver refuses, exit 1, with the action's error line" \
  "$(is "$resolved_status/$resolved_err" "1/::error::bazel-test: the input changes holds no toJSON(needs.changes) with a result, so this leg cannot tell whether the first job succeeded")"
# The step after a list-only step of the leg, which read its targets into the leg's directory.
printf '//packages/daemon/internal/lookpath:lookpath_test\n' > "$run/out/listed.txt"
printf '3\n' > "$run/out/listed-legs.txt"
check "a leg whose list-only step read its targets, in a step that is not list-only: those targets, over the legs that step wrote" \
  "$(is "$(resolved_leg 1 "$SUCCEEDED" failure)" "{\"source\":\"list-only\",\"why\":null,\"legs\":3,\"file\":\"$run/out/listed.txt\"}")"
check "always-whole also preserves the targets a list-only step already read" \
  "$(is "$(resolved_leg 1 "$SUCCEEDED" skipped false true)" \
    "{\"source\":\"list-only\",\"why\":null,\"legs\":3,\"file\":\"$run/out/listed.txt\"}")"
check "  while a list-only step reads the leg again" \
  "$(is "$(resolved_leg 1 "$SUCCEEDED" success true | jq -c '[.source, .file]')" "[\"whole\",\"$run/bazel-reached/daemon-go/legs.1.txt\"]")"
resolved_status=0
resolved_err=$(resolved_leg 1 failure 2>&1 >/dev/null) || resolved_status=$?
check "  and changes that hold no toJSON(needs.changes) are refused before those targets are read" \
  "$(is "$resolved_status/$resolved_err" "1/::error::bazel-test: the input changes holds no toJSON(needs.changes) with a result, so this leg cannot tell whether the first job succeeded")"
resolved_status=0
resolved_err=$(resolved_leg 1 failure skipped false true 2>&1 >/dev/null) || resolved_status=$?
check "always-whole still refuses malformed changes before reading a saved list" \
  "$(is "$resolved_status/$resolved_err" "1/::error::bazel-test: the input changes holds no toJSON(needs.changes) with a result, so this leg cannot tell whether the first job succeeded")"

echo "case: the step gives what the step with its rule written inline gives: the same targets, argv, runtime identity, outputs, annotations and artifact, on every way a leg is read"
# inline_step: the action's step with the runtime identity, the leg's file and Bazel's argv
# computed in shell, not by the runtime-id, resolve-leg and invocation verbs. Its `leg` and `units`
# calls run this checkout's verbs, not main's. Each row below runs it and the step on the same
# inputs, each in its own copy of one RUNNER_TEMP, and holds the two to one record (step_record).
inline_step="$work/inline-step.sh"
cat > "$inline_step" <<'STEP'
set -euo pipefail
if [ ! -f "$WORKFLOW_FILE" ] || [ ! -s "$WORKFLOW_FILE" ]; then
  echo "::error::bazel-test: workflow must name a non-empty file: $WORKFLOW_FILE" >&2
  exit 1
fi
# The calling workflow and central image/tool pins identify its service runtime.
# Another workflow's setup must not invalidate this job's cached test results.
LEGION_TEST_RUNTIME_ID=$(sha256sum -- "$WORKFLOW_FILE" .github/ci-images.yaml .github/ci-tools.yaml | sha256sum)
LEGION_TEST_RUNTIME_ID=${LEGION_TEST_RUNTIME_ID%% *}
case "$COMMAND" in
  test | build) ;;
  *) echo "::error::bazel-test: command is $COMMAND, and a unit is run with test or build" >&2; exit 1 ;;
esac
select="$GITHUB_ACTION_PATH/../../../bazel/bazel-select.sh"
out="$RUNNER_TEMP/bazel-test/$JOB-$UNIT-$LEG"
mkdir -p "$out"
result=
if [ -n "$CHANGES" ] && ! result=$(jq -er '.result | strings' <<<"$CHANGES" 2>/dev/null); then
  echo "::error::bazel-test: the input changes holds no toJSON(needs.changes) with a result, so this leg cannot tell whether the first job succeeded" >&2
  exit 1
fi
listed="$out/listed.txt"
# extglob before the block below: bash parses a whole if before it runs any of it.
shopt -s extglob
if [ "$LIST_ONLY" != true ] && [ -f "$listed" ]; then
  # A list-only step of this leg read its targets, and the job decided from them: run those.
  cp "$listed" "$out/targets.txt"
  legs=$(cat "$out/listed-legs.txt")
  echo "bazel-test: $JOB/$UNIT leg $LEG runs the targets its list-only step read"
else
  reached="$RUNNER_TEMP/bazel-reached/$JOB"
  file="$reached/$UNIT.$LEG.txt"
  whole=
  if [ -n "$result" ] && [ "$result" != success ]; then
    whole="ci.yaml's first job (changes) ended $result"
  elif [ "$DOWNLOAD" != success ] && [ -n "$result" ]; then
    echo "::error::bazel-test: the download of the artifact bazel-reached ended ${DOWNLOAD:-unknown} while ci.yaml's first job succeeded, so this leg cannot read its targets, and its share of $JOB/$UNIT whole could leave out a target another leg does not run" >&2
    exit 1
  elif [ "$DOWNLOAD" != success ]; then
    whole="no changes was handed in and the artifact bazel-reached did not download"
  elif [ ! -f "$file" ]; then
    whole="the artifact bazel-reached holds no $JOB/$UNIT.$LEG.txt"
  fi
  # Every leg of the unit has a file, so the files say how many legs the unit spreads over.
  # The leg is a number, so the files of a unit named this one's name, a dot and more
  # (foo.bar beside foo) are not counted.
  shopt -s nullglob
  leg_files=("$reached/$UNIT".+([0-9]).txt)
  shopt -u nullglob
  legs=${#leg_files[@]}
  if [ -n "$whole" ]; then
    # Fail-open: the unit whole, as the first job writes a whole unit's file (the line
    # `whole` and the unit's patterns) over the unit's legs, both as the workflows write them.
    unit=$("$select" units | jq -c --arg job "$JOB" --arg unit "$UNIT" '.[$job][$unit] // empty')
    if [ -z "$unit" ]; then
      echo "::error::bazel-test: $whole, and no BAZEL_UNIT of the workflows names $JOB/$UNIT, so this leg has no patterns to run whole" >&2
      exit 1
    fi
    legs=$(jq -r .legs <<<"$unit")
    file="$out/whole.txt"
    { echo whole; jq -r '.patterns[]' <<<"$unit"; } > "$file"
    echo "::warning::bazel-test: $whole, so $JOB/$UNIT runs whole: leg $LEG takes its share of the unit's $legs leg(s)"
  fi
  "$select" leg "$file" "$legs" "$LEG" "$COMMAND" > "$out/targets.txt"
  if [ "$LIST_ONLY" = true ]; then
    cp "$out/targets.txt" "$listed"
    echo "$legs" > "$out/listed-legs.txt"
    labels=$(jq -R . "$out/targets.txt" | jq -sc .)
    echo "labels=$labels" >> "$GITHUB_OUTPUT"
    echo "bazel-test: $JOB/$UNIT leg $LEG of $legs takes $labels, and list-only runs none of them"
    exit 0
  fi
fi
shopt -u extglob
if [ ! -s "$out/targets.txt" ]; then
  echo "bazel-test: the unit's patterns expand to fewer targets than its $legs legs, and leg $LEG of $JOB/$UNIT takes none of them"
  exit 0
fi
echo "bazel-test: $JOB/$UNIT leg $LEG of $legs runs $(wc -l < "$out/targets.txt") target(s):"
cat "$out/targets.txt"
read -r -a startup <<<"$STARTUP_FLAGS"
read -r -a flags <<<"$FLAGS"
extra=()
[ "$COMMAND" != test ] || extra+=(--nozip_undeclared_test_outputs)
export LEGION_TEST_RUNTIME_ID
if [ "$COMMAND" = test ]; then
  evidence="$RUNNER_TEMP/go-test-events/bazel/$JOB-$UNIT-$LEG"
  mkdir -p "$evidence"
  cp "$out/targets.txt" "$evidence/targets.txt"
  : > "$evidence/executed.jsonl"
  jq -nc --arg name "$JOB-$UNIT-$LEG" '{name: $name}' >> "$RUNNER_TEMP/go-test-events/bazel/invocations.jsonl"
fi
if [ -n "$GO_CPU_EXEC" ]; then
  cpu="$RUNNER_TEMP/go-test-events/cpu"
  mkdir -p "$cpu"
  extra+=("--run_under=$GITHUB_WORKSPACE/$GO_CPU_EXEC --bazel" "--test_env=GO_CPU_DIR=$cpu" --test_env=GITHUB_JOB --test_env=GITHUB_ACTION "--sandbox_writable_path=$cpu")
fi
bazel "${startup[@]}" "$COMMAND" --config=ci "${flags[@]}" "${extra[@]}" \
  --build_event_json_file="$out/bep.json" \
  --target_pattern_file="$out/targets.txt"
STEP
# step_record <step> <run dir> <changes JSON> <leg> <list-only> <download> [env...]: that step for
# daemon-go/legs on that leg, with RUNNER_TEMP at <run dir>, as run_action_step runs it, and what it
# did: its exit status and output, the targets and argv Bazel was handed, the
# LEGION_TEST_RUNTIME_ID Bazel started with, its labels output, the go-test-events it left, and each
# file of each leg's directory the BEP artifact uploads, with its content, with <run dir> written as
# RUN.
step_record() {
  local step=$1 run=$2 changes=$3 leg=$4 list_only=$5 download=$6 status=0 out
  shift 6
  : > "$run/ran.log"
  : > "$run/ran.txt"
  : > "$run/ran.argv"
  : > "$run/ran.runtime"
  : > "$run/output"
  out=$(cd "$action_root" &&
    env PATH="$action_bin:$PATH" BAZEL="$action_bin/bazel" STAND_IN="$work/bazel" STUB_LOG="$run/queries.log" \
      STUB_TESTS="$testdata/tests.txt" RAN_LOG="$run/ran.log" RAN_TARGETS="$run/ran.txt" RAN_ARGV="$run/ran.argv" \
      RAN_RUNTIME="$run/ran.runtime" RUNNER_TEMP="$run" \
      GITHUB_ACTION_PATH="$script_dir/../.github/actions/bazel-test" GITHUB_WORKSPACE="$action_root" \
      GITHUB_OUTPUT="$run/output" JOB=daemon-go UNIT=legs LEG="$leg" FLAGS= STARTUP_FLAGS= COMMAND=test \
      WORKFLOW_FILE=.github/workflows/ci.yaml GO_CPU_EXEC= LIST_ONLY="$list_only" ALWAYS_WHOLE=false DOWNLOAD="$download" CHANGES="$changes" \
      "$@" bash --noprofile --norc -eo pipefail "$step" 2>&1) || status=$?
  {
    printf 'status %s\n%s\n' "$status" "$out"
    echo "targets:"
    cat "$run/ran.txt"
    echo "argv:"
    tr '\0' '\n' < "$run/ran.argv"
    echo "runtime:"
    cat "$run/ran.runtime"
    echo "labels:"
    cat "$run/output"
    echo "evidence:"
    if [ -d "$run/go-test-events" ]; then
      (cd "$run" && find go-test-events | LC_ALL=C sort)
      cat "$run/go-test-events/bazel/invocations.jsonl" 2>/dev/null || true
    fi
    echo "artifact:"
    if [ -d "$run/bazel-test" ]; then
      (cd "$run/bazel-test" && find . -mindepth 2 -type f | LC_ALL=C sort | while IFS= read -r file; do
        echo "$file:"
        tr '\0' '\n' < "$file"
      done)
    fi
  } | sed "s|$run|RUN|g"
}
parity_root="$work/step-parity"
# parity_fresh <template dir>: two copies of a RUNNER_TEMP, one for the step and one for inline_step.
parity_fresh() {
  rm -rf "$parity_root.now" "$parity_root.inline"
  cp -R "$1" "$parity_root.now"
  cp -R "$1" "$parity_root.inline"
}
# parity_run <changes JSON> <leg> <list-only> <download> [env...]: both steps on those inputs, each in
# its own copy; sets now_record and inline_record.
parity_run() {
  now_record=$(step_record "$action_step" "$parity_root.now" "$@")
  inline_record=$(step_record "$inline_step" "$parity_root.inline" "$@")
}
# same_as_inline <description>: the check that the two records are one; their difference goes to
# stderr where they are not.
same_as_inline() {
  if [ "$now_record" = "$inline_record" ]; then
    check "$1" true
  else
    diff <(printf '%s\n' "$inline_record") <(printf '%s\n' "$now_record") >&2 || true
    check "$1" false
  fi
}
templates="$work/step-templates"
mkdir -p "$templates/none" "$templates/no-job/bazel-reached" "$templates/listed/bazel-reached/daemon-go" \
  "$templates/whole/bazel-reached/daemon-go" "$templates/empty/bazel-reached/daemon-go"
printf '//packages/daemon/internal/lookpath:lookpath_test\n' > "$templates/listed/bazel-reached/daemon-go/legs.1.txt"
for n in 1 2 3; do printf '%s\n' "$DAEMON_LEGS_WHOLE" > "$templates/whole/bazel-reached/daemon-go/legs.$n.txt"; done
# Files no leg of the unit counts: another unit named this one's name and more, and a non-number leg.
printf '//a:b_test\n' > "$templates/whole/bazel-reached/daemon-go/legs.more.1.txt"
printf '//a:b_test\n' > "$templates/whole/bazel-reached/daemon-go/legs.x.txt"
# Leg files of no label: an empty one and a blank one.
: > "$templates/empty/bazel-reached/daemon-go/legs.1.txt"
printf ' \n\t\n' > "$templates/empty/bazel-reached/daemon-go/legs.2.txt"
parity_fresh "$templates/none"
for leg in 1 2 3; do
  parity_run "$FAILED" "$leg" false failure
  same_as_inline "changes failed and left no artifact, leg $leg of 3: its share of the unit whole, as inline"
done
parity_run "$SUCCEEDED" 1 false failure
same_as_inline "the download failed while changes succeeded: the same refusal, and no Bazel"
check "  which ends the step, exit 1" "$(contains "$now_record" '^status 1$')"
parity_run "" 1 false failure
same_as_inline "no changes handed in and the download failed: the unit whole, as inline"
parity_fresh "$templates/no-job"
parity_run "$SUCCEEDED" 2 false success
same_as_inline "the artifact holds no file of the job: the unit whole, as inline"
parity_fresh "$templates/listed"
parity_run "$SUCCEEDED" 1 false success
same_as_inline "a listed leg: its file's targets, Bazel's argv, the runtime identity and the test evidence, as inline"
check "  Bazel ran the file's one test, under a runtime identity" \
  "$(is "$(contains "$now_record" '^//packages/daemon/internal/lookpath:lookpath_test$')/$(contains "$now_record" '^[0-9a-f]\{64\}$')" true/true)"
parity_run "$SUCCEEDED" 2 false success
same_as_inline "no file for the leg: its share of the unit whole, as inline"
parity_run "$FAILED" 1 false success
same_as_inline "changes failed, with the artifact: the unit whole, not the file, as inline"
parity_run "" 1 false success
same_as_inline "no changes handed in: the artifact alone, as inline"
parity_run "$SUCCEEDED" 1 false success WORKFLOW_FILE=.github/workflows/ci-job-daemon-go.yaml
same_as_inline "another calling workflow: its own runtime identity, as inline"
parity_run "$SUCCEEDED" 1 false success COMMAND=build STARTUP_FLAGS=--host_jvm_args=-Xmx1g \
  FLAGS='--config=race  --test_timeout=60' GO_CPU_EXEC=.github/scripts/go-cpu-exec.py
same_as_inline "build, with startup flags, flags and the CPU wrapper: the same argv and CPU directory, and no test evidence"
parity_run "$SUCCEEDED" 1 false success STARTUP_FLAGS=$'--host_jvm_args=-Xmx1g\t--server_javabase=/jdk' \
  FLAGS='--test_env=EXAMPLE=value --test_arg=* --test_arg=\literal' GO_CPU_EXEC=.github/scripts/go-cpu-exec.py
same_as_inline "test, with the CPU wrapper and literal flag words: the same argv, CPU directory and test evidence"
check "  whose argv holds the wrapper as one word" \
  "$(contains "$now_record" "^--run_under=$action_root/.github/scripts/go-cpu-exec.py --bazel\$")"
parity_run "$SUCCEEDED" 1 false success STARTUP_FLAGS=$'--host_jvm_args=-Xmx1g\r\n--batch' \
  FLAGS=$' --config=race\f--test_timeout=60\r --test_env=EXAMPLE\t\n--second-line --test_timeout=1'
same_as_inline "flags and startup flags of two lines, with a carriage return and a form feed: the first line's words, split on spaces and tabs alone, as inline"
parity_run "$SUCCEEDED" 1 false success COMMAND=run
same_as_inline "a command other than test or build: the same refusal"
parity_run "failure" 1 false success
same_as_inline "changes that are no toJSON(needs.changes): the same refusal"
parity_run "$FAILED" 1 false success UNIT=nosuch
same_as_inline "a unit run whole that no BAZEL_UNIT names: the same refusal"
parity_run "$SUCCEEDED" 1 true success
same_as_inline "list-only on a listed leg: the same labels output, and no Bazel"
rm "$parity_root.now/bazel-reached/daemon-go/legs.1.txt" "$parity_root.inline/bazel-reached/daemon-go/legs.1.txt"
parity_run "$SUCCEEDED" 1 false failure
same_as_inline "  the run after it, its artifact gone and its download failed: the targets the list-only step read"
parity_run "failure" 1 false success
same_as_inline "  a run after it handed changes that are no toJSON(needs.changes): the same refusal, before the targets that step read"
parity_fresh "$templates/whole"
parity_run "$SUCCEEDED" 2 false success
same_as_inline "a whole file over the unit's three leg files, others beside them: leg 2's share, as inline"
parity_run "$FAILED" 3 true success
same_as_inline "list-only, changes failed: the share of the unit whole as labels, as inline"
parity_run "$SUCCEEDED" 1 false success COMMAND=build
same_as_inline "a whole file built: its patterns on leg 1, as inline"
parity_run "$SUCCEEDED" 2 false success COMMAND=build
same_as_inline "  and nothing on leg 2, as inline"
parity_run "$SUCCEEDED" 2 false success STUB_FAIL=1
same_as_inline "a whole file whose query fails: the leg verb's refusal, after the same empty targets file, as inline"
check "  which names that verb" "$(contains "$now_record" '^::error::bazel-select leg: ')"
parity_run "$FAILED" 1 false success STUB_FAIL=1
same_as_inline "the unit run whole, its query failing: the warning, the whole file and the leg verb's refusal, as inline"
parity_fresh "$templates/empty"
parity_run "$SUCCEEDED" 1 false success
same_as_inline "an empty leg file: Bazel handed one empty line as its pattern file, as inline"
check "  so Bazel ran on it" "$(contains "$now_record" '^--target_pattern_file=RUN/bazel-test/daemon-go-legs-1/targets.txt$')"
parity_run "$SUCCEEDED" 2 false success
same_as_inline "  and a blank one, as inline"
parity_run "$SUCCEEDED" 2 true success
same_as_inline "  whose list-only labels are that one empty line, as inline"
# Units that cannot be read, in the workflows of the step's checkout: a leg run whole reads them.
daemon_go_workflow="$action_root/.github/workflows/ci-job-daemon-go.yaml"
cp "$daemon_go_workflow" "$work/ci-job-daemon-go.yaml"
cat >> "$daemon_go_workflow" <<'YAML'
  daemon-go-unreadable:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: daemon-go/no unit
      BAZEL_TARGETS: //packages/daemon/...
    steps:
      - run: "true"
YAML
parity_fresh "$templates/none"
parity_run "$FAILED" 1 false failure
same_as_inline "units that cannot be read, on a leg run whole: the units verb's refusal, as inline"
check "  which names that verb" "$(contains "$now_record" '^::error::bazel-select units: the units cannot be read: ')"
cp "$work/ci-job-daemon-go.yaml" "$daemon_go_workflow"

summary "bazel/bazel-select.sh"
