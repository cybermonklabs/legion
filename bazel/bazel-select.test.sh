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
# Captured bazel-diff answers are bazel/testdata/select/<change>.bazel-diff.txt and
# <change>.reached.txt, its raw answer and bazel/affected.sh's stdout, captured in the pod over
# scratch commits of this repository, each changing one file. Rows that isolate one unit write
# synthetic answer pairs under work instead. Bazel is a stand-in that answers `bazel query` over
# the test targets the real query listed at that commit (bazel/testdata/select/tests.txt, and the
# two binaries this file names), and logs each query, so a row can say that no query ran.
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
#   browser-image, pgvector-textsearch-image  modelled image units declared by one prepare job
#                  in a shared called workflow
#   dispatch-browser-pr  the preview lane's shard, references, embedder and ask-card units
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
      browser_image: ${{ steps.scope.outputs.every_job && 'true' || steps.select.outputs.browser_image }}
      pgvector_textsearch_image: ${{ steps.scope.outputs.every_job && 'true' || steps.select.outputs.pgvector_textsearch_image }}
      dispatch_browser_pr: ${{ steps.scope.outputs.every_job && 'true' || steps.select.outputs.dispatch_browser_pr }}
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
  browser-image:
    needs: changes
    if: needs.changes.result != 'success' || needs.changes.outputs.browser_image == 'true'
    uses: ./.github/workflows/ci-image-build.yaml
  pgvector-textsearch-image:
    needs: changes
    if: needs.changes.result != 'success' || needs.changes.outputs.pgvector_textsearch_image == 'true'
    uses: ./.github/workflows/ci-image-build.yaml
  dispatch-browser-pr:
    needs: changes
    if: needs.changes.outputs.pull_request == 'true' && needs.changes.outputs.dispatch_browser_pr == 'true'
    uses: ./.github/workflows/dispatch-browser.yaml
    with:
      job: dispatch-browser-pr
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
  cat > "$root/.github/workflows/ci-image-build.yaml" <<'YAML'
on: workflow_call
jobs:
  prepare:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: browser-image/browser-image
      BAZEL_TARGETS: //:browser_image //.github/ci/jobs:browser-image_steps
      BAZEL_UNIT_2: pgvector-textsearch-image/pgvector-textsearch-image
      BAZEL_TARGETS_2: //:pgvector_textsearch_image //.github/ci/jobs:pgvector-textsearch-image_steps
    steps:
      - run: "true"
YAML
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
  ask-card:
    if: inputs.job == 'dispatch-browser-pr'
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: dispatch-browser-pr/ask-card
      BAZEL_TARGETS: //packages/dispatch:e2e_ask_card
    steps:
      - run: "true"
  embedder:
    if: inputs.job == 'dispatch-browser-pr'
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: dispatch-browser-pr/embedder
      BAZEL_TARGETS: //packages/dispatch:e2e_embedder
    steps:
      - run: "true"
  references:
    if: inputs.job == 'dispatch-browser-pr'
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: dispatch-browser-pr/references
      BAZEL_TARGETS: //packages/dispatch:e2e_references_shard_1 //packages/dispatch:e2e_references_shard_2
    steps:
      - run: "true"
  shard:
    if: inputs.job == 'dispatch-browser-pr'
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: dispatch-browser-pr/shard[2]
      BAZEL_TARGETS: //packages/dispatch:e2e_pull_request_shard_1 //packages/dispatch:e2e_pull_request_shard_2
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

# run_select <root> <event> <payload json> <change fixture, absolute fixture prefix, or -> [env...]:
# the three verbs a run of the first job makes, in order, in that repository.
# EVERY_JOB, TWO_BUILDS_ALONE, FORMAL_MODELS_ALONE,
# OUTCOMES and STUB_FAIL may be given as env words, and BASE, the plan's base, which is the
# repository's `base` tag otherwise. Sets `out` (both verbs' output), `outputs`
# (the answer's name=value lines), `event_out` (the event-fields verb's), `status`, `queries` (how
# many Bazel calls the stand-in logged) and `reached` (the bazel-reached directory).
run_select() {
  local root=$1 event=$2 json=$3 fixture=$4
  shift 4
  local run="$root.run"
  rm -rf "$run"
  mkdir -p "$run/affected"
  payload "$run/event.json" "$event" "$json"
  if [ "$fixture" != - ]; then
    if [[ $fixture != /* ]]; then fixture="$testdata/$fixture"; fi
    cp "$fixture.reached.txt" "$run/affected/reached.txt"
    cp "$fixture.bazel-diff.txt" "$run/affected/bazel-diff.txt"
  fi
  : > "$run/queries.log"
  set +e
  out=$(
    cd "$root" &&
      export GITHUB_EVENT_PATH="$run/event.json" GITHUB_EVENT_NAME="$event" GITHUB_REF=refs/heads/x GITHUB_SHA="$(git rev-parse head)" &&
      GITHUB_OUTPUT="$run/event.out" "$select_script" event-fields > "$run/event-fields.json" &&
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

ALL_TRUE="daemon_go_tests=true text_checks=true pi_shared=true envoy_go_build=true envoy_go_checks=true tool_fallback=true worker_image=true browser_image=true pgvector_textsearch_image=true dispatch_browser_pr=true dispatch_browser=true preview=true dispatch_two_builds=true dispatch_two_builds_go=true formal_models=true go_notices=true"
every_output_true() {
  local word
  for word in $ALL_TRUE; do
    [ "$(value "${word%%=*}")" = true ] || { echo false; return; }
  done
  echo true
}
WHOLE_UNITS='{"browser-image":{"browser-image":[1]},"daemon-go":{"daemon":[1],"legs":[1,2,3]},"dispatch-browser":{"full":[1,2]},"dispatch-browser-pr":{"ask-card":[1],"embedder":[1],"references":[1],"shard":[1,2]},"dispatch-two-builds":{"dispatch-two-builds":[1],"dispatch-two-builds-go":[1]},"envoy-go-build":{"envoy-go-build":[1],"services":[1]},"envoy-go-checks":{"envoy-go-checks":[1]},"formal-models":{"formal-models":[1]},"lint":{"go-notices":[1]},"pgvector-textsearch-image":{"pgvector-textsearch-image":[1]},"pi-shared":{"pi-shared":[1]},"preview":{"preview":[1]},"text-checks":{"text-checks":[1]},"tool-fallback":{"tool-fallback":[1]},"tool-fallback-arm":{"tool-fallback-arm":[1]},"worker-image":{"worker-image":[1]}}'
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
check "the unrelated Go leaf selects neither the preview lane nor either image" \
  "$(is "$(value dispatch_browser_pr)/$(value browser_image)/$(value pgvector_textsearch_image)" false/false/false)"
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

echo "case: merge_group with .github/workflows/release.yaml changed: the query, and no job whole, since no job runs release.yaml"
root=$(repo mg-workflow)
change "$root" .github/workflows/release.yaml
run_select "$root" merge_group "$MERGE_GROUP" release-yaml
check "exits 0" "$(is "$status" 0)"
check "plans the query: release.yaml is no workflow ci.yaml calls" "$(is "$(plan_value mode)/$(plan_value query)" query/true)"
check "  and says so" "$(contains "$out" '^bazel-select plan: query: bazel-diff between the base and the head$')"
check "  plan.json records the query, the file it changed, and no job whole" \
  "$(is "$(jq -c '[.mode, .changed_workflows, .whole_jobs]' "$root.run/select/plan.json")" '["query",[".github/workflows/release.yaml"],{}]')"
check "  and the plan prints no job that runs whole" "$(is "$(contains "$out" '^bazel-select plan: .* runs whole: ')" false)"
check "the answer runs no job whole" "$(is "$(jq -c .whole "$root.run/select/answer.json")" '{}')"
check "daemon-go runs the cmd/legion test through its daemon unit" \
  "$(file_is "$reached/daemon-go/daemon.1.txt" //packages/daemon/cmd/legion:legion_test)"
check "and its legs unit runs the textcheck test the change reached" \
  "$(is "$(contains "$(units)" '"daemon-go":{"daemon":\[1\],"legs":\[1\]}')/$(file_is "$reached/daemon-go/legs.1.txt" //packages/daemon/internal/textcheck:textcheck_test)" true/true)"
check "pi-shared runs: release.yaml is data of its Bun test" "$(is "$(value pi_shared)" true)"
check "worker_image is the query's answer, false, since release.yaml is no data of the image target" \
  "$(is "$(value worker_image)/$([ -e "$reached/worker-image/worker-image.1.txt" ] && echo listed || echo unlisted)" false/unlisted)"
check "and no selector_failed" "$(is "$(value selector_failed)" false)"

echo "case: merge_group with a called workflow changed: the job that calls it whole, the query for the rest"
root=$(repo mg-called)
change "$root" .github/workflows/ci-job-daemon-go.yaml
run_select "$root" merge_group "$MERGE_GROUP" bun-lock
check "exits 0" "$(is "$status" 0)"
check "plans the query" "$(is "$(plan_value mode)/$(plan_value query)" query/true)"
check "  and says so" "$(contains "$out" '^bazel-select plan: query: bazel-diff between the base and the head$')"
check "plan.json runs daemon-go alone whole, naming the file that changed" \
  "$(is "$(jq -c .whole_jobs "$root.run/select/plan.json")" '{"daemon-go":".github/workflows/ci-job-daemon-go.yaml, which runs this job, changed"}')"
check "  and the plan prints it" \
  "$(contains "$out" '^bazel-select plan: daemon-go runs whole: .github/workflows/ci-job-daemon-go.yaml, which runs this job, changed$')"
check "the answer runs daemon-go alone whole, for that file" \
  "$(is "$(jq -c .whole "$root.run/select/answer.json")" '{"daemon-go":".github/workflows/ci-job-daemon-go.yaml, which runs this job, changed"}')"
check "daemon-go runs whole, its legs on every leg" "$(file_is "$reached/daemon-go/legs.3.txt" "$DAEMON_LEGS_WHOLE")"
check "  and its daemon unit whole" "$(contains "$(units)" '"daemon-go":{"daemon":\[1\],"legs":\[1,2,3\]}')"
check "pi-shared runs on the Bun targets the lock change reached" "$(file_is "$reached/pi-shared/pi-shared.1.txt" '//packages/pi-shared:bun_test
//packages/pi-shared:typecheck')"
check "and tool-fallback, which the lock change does not reach, stays false" "$(is "$(value tool_fallback)" false)"
check "and no selector_failed" "$(is "$(value selector_failed)" false)"

echo "case: merge_group with a workflow changed that two called workflows call: each job that runs it whole, and no other"
# tool-install.yaml is no file ci.yaml calls: both tool-fallback workflows call it, and the plan
# finds it among the files each of their jobs runs. bazel-diff's answer for a change to
# release.yaml, another workflow file, stands for the tool's answer here.
root=$(repo mg-called-twice)
cat > "$root/.github/workflows/tool-install.yaml" <<'YAML'
on: workflow_call
jobs:
  install:
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
YAML
for caller in ci-job-tool-fallback.yaml ci-job-tool-fallback-arm.yaml; do
  printf '  install:\n    uses: ./.github/workflows/tool-install.yaml\n' >> "$root/.github/workflows/$caller"
done
git -C "$root" add -A && git -C "$root" commit -qm 'call tool-install.yaml from both tool-fallback workflows' && git -C "$root" tag -f base >/dev/null
change "$root" .github/workflows/tool-install.yaml
run_select "$root" merge_group "$MERGE_GROUP" release-yaml
tool_whole='{"tool-fallback":".github/workflows/tool-install.yaml, which runs this job, changed","tool-fallback-arm":".github/workflows/tool-install.yaml, which runs this job, changed"}'
check "exits 0" "$(is "$status" 0)"
check "plans the query" "$(is "$(plan_value mode)/$(plan_value query)" query/true)"
check "  and says so" "$(contains "$out" '^bazel-select plan: query: bazel-diff between the base and the head$')"
check "plan.json runs tool-fallback and tool-fallback-arm whole, each for the inner file, and no other job" \
  "$(is "$(jq -cS .whole_jobs "$root.run/select/plan.json")" "$tool_whole")"
check "  and the plan prints a line for each, and for no other job" \
  "$(is "$(grep '^bazel-select plan: .* runs whole: ' <<<"$out" || true)" 'bazel-select plan: tool-fallback runs whole: .github/workflows/tool-install.yaml, which runs this job, changed
bazel-select plan: tool-fallback-arm runs whole: .github/workflows/tool-install.yaml, which runs this job, changed')"
check "the answer runs those two whole, for that file, and no other job" \
  "$(is "$(jq -cS .whole "$root.run/select/answer.json")" "$tool_whole")"
check "tool_fallback, which both jobs read, is true" "$(is "$(value tool_fallback)" true)"
check "each runs its unit whole" \
  "$(is "$(file_is "$reached/tool-fallback/tool-fallback.1.txt" 'whole
//.github/ci/jobs:tool-fallback_steps')/$(file_is "$reached/tool-fallback-arm/tool-fallback-arm.1.txt" 'whole
//.github/ci/jobs:tool-fallback-arm_steps')" true/true)"
check "daemon-go runs the cmd/legion test the tool reached, not whole" \
  "$(file_is "$reached/daemon-go/daemon.1.txt" //packages/daemon/cmd/legion:legion_test)"
check "worker_image is the query's answer, false" \
  "$(is "$(value worker_image)/$([ -e "$reached/worker-image/worker-image.1.txt" ] && echo listed || echo unlisted)" false/unlisted)"
check "and no selector_failed" "$(is "$(value selector_failed)" false)"

echo "case: merge_group with ci.yaml changed: every job, whole, no query"
root=$(repo mg-ci)
change "$root" .github/workflows/ci.yaml
run_select "$root" merge_group "$MERGE_GROUP" go-leaf OUTCOMES="plan=success setup=skipped affected=skipped"
check "exits 0" "$(is "$status" 0)"
check "plans no query" "$(is "$(plan_value mode)/$(plan_value query)" workflow/)"
check "  and says why: the group changes ci.yaml, which every job reads" \
  "$(contains "$out" '^bazel-select plan: workflow: this merge group changes .github/workflows/ci.yaml under .github/workflows/$')"
check "  plan.json records the mode and the why, and runs no job whole apart from the mode" \
  "$(is "$(jq -c '[.mode, .why, .whole_jobs]' "$root.run/select/plan.json")" '["workflow","this merge group changes .github/workflows/ci.yaml under .github/workflows/",{}]')"
check "the answer runs every job whole, for that reason" \
  "$(is "$(jq -c '[(.whole | keys), ([.whole[]] | unique)]' "$root.run/select/answer.json")" "[$(jq -c keys <<<"$WHOLE_UNITS"),[\"this merge group changes .github/workflows/ci.yaml under .github/workflows/\"]]")"
check "every output is true" "$(every_output_true)"
check "every unit runs whole, on every leg" "$(is "$(units)" "$WHOLE_UNITS")"
check "  worker-image, the job a merge group's first attempt alone runs, among them: the workflow mode starts it whole" \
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

echo "case: merge_group behind a group that changes a workflow no job runs: the query from main's commit, and no job whole"
# A workflow is no input of the targets that run the job it defines, so the plan runs whole each
# job whose own workflow changed; it diffs from the plan's base, so the entry ahead's workflow file
# counts. The entry ahead changes release.yaml, which no job of ci.yaml runs, so no job runs whole,
# and the daemon's job runs the tests the group's own entry, the Go leaf, reached.
queue mg-behind-workflow .github/workflows/release.yaml packages/daemon/internal/lookpath/lookpath.go
base_step "$root"
check "the base step prints main's commit under the group, not E1" "$(is "$base_sha" "$(git -C "$root" rev-parse base)")"
run_select "$root" merge_group "$GROUP_BEHIND" go-leaf BASE="$base_sha"
check "exits 0" "$(is "$status" 0)"
check "plans the query" "$(is "$(plan_value mode)/$(plan_value query)" query/true)"
check "  from main's commit" \
  "$(is "$(plan_value base)/$(jq -r .base "$root.run/select/plan.json")" "$base_sha/$base_sha")"
check "  and says so" "$(contains "$out" '^bazel-select plan: query: bazel-diff between the base and the head$')"
check "  naming the file the entry ahead changed" \
  "$(is "$(jq -c .changed_workflows "$root.run/select/plan.json")" '[".github/workflows/release.yaml"]')"
check "no job runs whole: not in plan.json, and not in the answer" \
  "$(is "$(jq -c .whole_jobs "$root.run/select/plan.json")/$(jq -c .whole "$root.run/select/answer.json")" '{}/{}')"
check "the daemon's job runs: its three legs hold the tests the leaf reached, not the unit whole" \
  "$(is "$(cat "$reached/daemon-go/legs.1.txt" "$reached/daemon-go/legs.2.txt" "$reached/daemon-go/legs.3.txt" 2>/dev/null)" "$expected")"
check "  daemon_go_tests is true, and selector_failed is false" "$(is "$(value daemon_go_tests)/$(value selector_failed)" true/false)"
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
check "release.yaml runs no job whole: worker_image is the query's answer, false, since release.yaml is no data of the image target" \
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

echo "case: pull_request_review with release.yaml changed: the pull request's workflow rule, which a merge group takes too"
root=$(repo review-release)
change "$root" .github/workflows/release.yaml
run_select "$root" pull_request_review "$PULL_REQUEST" release-yaml
check "plans the query" "$(is "$(plan_value mode)" query)"
check "and starts no job whole" "$(is "$(jq '.whole | length' "$root.run/select/answer.json")" 0)"

echo "case: workflow_dispatch of a branch, without every-job, with ci.yaml changed: the workflow mode, and every job whole"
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
check "the preview lane and both images stay false in two-builds-alone mode" \
  "$(is "$(value dispatch_browser_pr)/$(value browser_image)/$(value pgvector_textsearch_image)" false/false/false)"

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
check "the preview lane and both images stay false in formal-models-alone mode" \
  "$(is "$(value dispatch_browser_pr)/$(value browser_image)/$(value pgvector_textsearch_image)" false/false/false)"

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

echo "case: an unrelated pull request or merge group selects neither preview nor image work"
root=$(repo preview-images-unrelated)
change "$root" README.md
fixture="$work/unrelated"
: > "$fixture.reached.txt"
: > "$fixture.bazel-diff.txt"
for event in pull_request merge_group; do
  if [ "$event" = pull_request ]; then event_json=$PULL_REQUEST; else event_json=$MERGE_GROUP; fi
  run_select "$root" "$event" "$event_json" "$fixture"
  check "$event: exits 0 in query mode without selector_failed" \
    "$(is "$status/$(plan_value mode)/$(value selector_failed)" 0/query/false)"
  check "  preview and both image outputs are false" \
    "$(is "$(value dispatch_browser_pr)/$(value browser_image)/$(value pgvector_textsearch_image)" false/false/false)"
  check "  no unit is listed" "$(is "$(units)" '{}')"
done

echo "case: a reached ask-card target selects its modelled preview unit without its siblings or images"
root=$(repo preview-ask-card)
change "$root" README.md
fixture="$work/ask-card"
printf '//packages/dispatch:e2e_ask_card\n' > "$fixture.reached.txt"
cp "$fixture.reached.txt" "$fixture.bazel-diff.txt"
run_select "$root" pull_request "$PULL_REQUEST" "$fixture"
check "exits 0 in query mode without selector_failed" \
  "$(is "$status/$(plan_value mode)/$(value selector_failed)" 0/query/false)"
check "dispatch_browser_pr is true" "$(is "$(value dispatch_browser_pr)" true)"
check "only ask-card is listed among the preview lane's units" \
  "$(is "$(jq -c '.["dispatch-browser-pr"]' <<<"$(units)")" '{"ask-card":[1]}')"
check "its reached file holds the ask-card test, not a whole-unit marker" \
  "$(file_is "$reached/dispatch-browser-pr/ask-card.1.txt" //packages/dispatch:e2e_ask_card)"
check "neither image is selected" "$(is "$(value browser_image)/$(value pgvector_textsearch_image)" false/false)"

echo "case: each reached image target selects only its own modelled image unit"
root=$(repo image-targets)
change "$root" README.md
fixture="$work/image-target"
for image in browser pgvector_textsearch; do
  target="//:${image}_image"
  job="${image//_/-}-image"
  printf '%s\n' "$target" > "$fixture.reached.txt"
  cp "$fixture.reached.txt" "$fixture.bazel-diff.txt"
  for event in pull_request merge_group; do
    if [ "$event" = pull_request ]; then event_json=$PULL_REQUEST; else event_json=$MERGE_GROUP; fi
    run_select "$root" "$event" "$event_json" "$fixture"
    check "$event, $target: exits 0 in query mode without selector_failed" \
      "$(is "$status/$(plan_value mode)/$(value selector_failed)" 0/query/false)"
    check "  only $job is listed" "$(is "$(units)" "{\"$job\":{\"$job\":[1]}}")"
    check "  its own output is true" "$(is "$(value "${image}_image")" true)"
    check "  exactly one image output is true" \
      "$(is "$(value browser_image) $(value pgvector_textsearch_image)" "$([ "$image" = browser ] && echo 'true false' || echo 'false true')")"
    check "  the image file holds only the reached target" "$(file_is "$reached/$job/$job.1.txt" "$target")"
    check "  the preview lane stays false" "$(is "$(value dispatch_browser_pr)" false)"
  done
done

echo "case: preview and image step-context targets select their caller whole without selecting the other callers"
root=$(repo preview-image-steps)
change "$root" README.md
fixture="$work/preview-image-steps"
for job in dispatch-browser-pr browser-image pgvector-textsearch-image; do
  printf '//.github/ci/jobs:%s_steps\n' "$job" > "$fixture.reached.txt"
  cp "$fixture.reached.txt" "$fixture.bazel-diff.txt"
  run_select "$root" pull_request "$PULL_REQUEST" "$fixture"
  check "$job: exits 0 without selector_failed" "$(is "$status/$(value selector_failed)" 0/false)"
  check "  only its own caller is whole" \
    "$(is "$(jq -c '.whole | keys' "$root.run/select/answer.json")" "[\"$job\"]")"
  check "  its output is true" "$(is "$(value "${job//-/_}")" true)"
  if [ "$job" = dispatch-browser-pr ]; then
    check "  every preview unit and shard leg is listed" \
      "$(is "$(units)" '{"dispatch-browser-pr":{"ask-card":[1],"embedder":[1],"references":[1],"shard":[1,2]}}')"
    check "  ask-card runs its test whole" "$(file_is "$reached/$job/ask-card.1.txt" 'whole
//packages/dispatch:e2e_ask_card')"
    check "  the last shard leg runs its patterns whole" "$(file_is "$reached/$job/shard.2.txt" 'whole
//packages/dispatch:e2e_pull_request_shard_1
//packages/dispatch:e2e_pull_request_shard_2')"
    check "  neither image output is true" "$(is "$(value browser_image)/$(value pgvector_textsearch_image)" false/false)"
  else
    check "  only its own image unit is listed" "$(is "$(units)" "{\"$job\":{\"$job\":[1]}}")"
    check "  the image unit runs the image target and step context whole" \
      "$(file_is "$reached/$job/$job.1.txt" "whole
//:${job//-/_}
//.github/ci/jobs:${job}_steps")"
    check "  the preview lane stays false" "$(is "$(value dispatch_browser_pr)" false)"
  fi
done

echo "case: shared image setup reaches both step-context targets, and neither preview lane unit"
root=$(repo shared-image-steps)
change "$root" README.md
fixture="$work/shared-image-steps"
printf '//.github/ci/jobs:browser-image_steps\n//.github/ci/jobs:pgvector-textsearch-image_steps\n' > "$fixture.reached.txt"
cp "$fixture.reached.txt" "$fixture.bazel-diff.txt"
run_select "$root" pull_request "$PULL_REQUEST" "$fixture"
check "exits 0 without selector_failed" "$(is "$status/$(value selector_failed)" 0/false)"
check "both image units are listed, and no other job" \
  "$(is "$(units)" '{"browser-image":{"browser-image":[1]},"pgvector-textsearch-image":{"pgvector-textsearch-image":[1]}}')"
check "both image callers run whole" \
  "$(is "$(jq -c '.whole | keys' "$root.run/select/answer.json")" '["browser-image","pgvector-textsearch-image"]')"
check "both image outputs are true and the preview output false" \
  "$(is "$(value browser_image)/$(value pgvector_textsearch_image)/$(value dispatch_browser_pr)" true/true/false)"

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
check "ask-card is inventoried as a modelled preview unit with its own target" \
  "$(is "$(jq -c '.["dispatch-browser-pr"]["ask-card"].patterns' <<<"$units_out")" '["//packages/dispatch:e2e_ask_card"]')"
check "both image units retain the same prepare job in their shared workflow" \
  "$(is "$(jq -c '[.["browser-image"]["browser-image"], .["pgvector-textsearch-image"]["pgvector-textsearch-image"]] | map(.runs | map([.workflow, .job]))' <<<"$units_out")" '[[[".github/workflows/ci-image-build.yaml","prepare"]],[[".github/workflows/ci-image-build.yaml","prepare"]]]')"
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
check "runs two whole-graph queries for all units (tests + build unit)" "$(is "$queries" 2)"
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
# step_script <name>: the run script of the bazel-test action's step of that name.
step_script() {
  python3 - "$script_dir/../.github/actions/bazel-test/action.yml" "$1" <<'PY'
import sys
import yaml
steps = yaml.safe_load(open(sys.argv[1]))["runs"]["steps"]
print(next(step["run"] for step in steps if step.get("name") == sys.argv[2]))
PY
}
action_step="$work/bazel-test-step.sh"
step_script "Run the leg's targets with Bazel" > "$action_step"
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
# The step hashes the calling workflow (its `workflow` input, the caller's
# job.workflow_file_path) and the two pin files into the test runtime identity.
for pins in ci-images ci-tools; do
  [ -s "$action_root/.github/$pins.yaml" ] || echo "# $pins fixture" > "$action_root/.github/$pins.yaml"
done
# run_action_step <run dir> <changes JSON> <leg> [<list-only> [<download>]]: the step for
# daemon-go/legs (three legs, in the router above) on that leg, with RUNNER_TEMP at <run dir>,
# list-only 'false' and the download step's outcome success unless given; sets action_status,
# action_out (its output), ran (the targets bazel test was handed) and labels (the labels output it
# wrote, empty if none).
run_action_step() {
  local run=$1 changes=$2 leg=$3 list_only=${4:-false} download=${5:-success}
  : > "$run/ran.log"
  : > "$run/ran.txt"
  : > "$run/output"
  action_status=0
  action_out=$(cd "$action_root" &&
    env PATH="$action_bin:$PATH" BAZEL="$action_bin/bazel" STAND_IN="$work/bazel" STUB_LOG="$run/queries.log" \
      STUB_TESTS="$testdata/tests.txt" RAN_LOG="$run/ran.log" RAN_TARGETS="$run/ran.txt" RUNNER_TEMP="$run" \
      GITHUB_ACTION_PATH="$script_dir/../.github/actions/bazel-test" GITHUB_WORKSPACE="$action_root" \
      GITHUB_OUTPUT="$run/output" JOB=daemon-go UNIT=legs LEG="$leg" FLAGS= STARTUP_FLAGS= COMMAND=test WORKFLOW_FILE=.github/workflows/ci.yaml \
      GO_CPU_EXEC= LIST_ONLY="$list_only" DOWNLOAD="$download" CHANGES="$changes" \
      bash --noprofile --norc -eo pipefail "$action_step" 2>&1) || action_status=$?
  ran=$(cat "$run/ran.txt")
  labels=$(sed -n 's/^labels=//p' "$run/output")
}
# whole_share <leg>: the targets that leg of daemon-go/legs takes when the answer runs it whole.
whole_share() {
  printf '%s\n' "$DAEMON_LEGS_WHOLE" > "$work/action-whole.txt"
  BAZEL="$work/bazel" STUB_LOG="$work/action-queries.log" STUB_TESTS="$testdata/tests.txt" \
    "$select_script" leg "$work/action-whole.txt" 3 "$1" test
}
SUCCEEDED='{"result": "success", "outputs": {}}'
FAILED='{"result": "failure", "outputs": {}}'
# changes failed before its upload step: no artifact, and every leg runs its share of the unit
# whole alike, so the legs together run every test of the unit once.
run="$work/action-no-artifact"
mkdir -p "$run"
every=""
for leg in 1 2 3; do
  run_action_step "$run" "$FAILED" "$leg" false failure
  check "changes failed and left no artifact, leg $leg of 3: exits 0" "$(is "$action_status" 0)"
  check "  runs bazel test once" "$(is "$(grep -c '^test --config=ci ' "$run/ran.log" || true)" 1)"
  check "  on the leg's share of the unit whole, as a whole file of the answer gives it" "$(is "$ran" "$(whole_share "$leg")")"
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
  "$(is "$action_status/$ran" "0/$(whole_share 1)")"
check "  and says why" \
  "$(contains "$action_out" "::warning::bazel-test: no changes was handed in and the artifact bazel-reached did not download, so daemon-go/legs runs whole")"
run_action_step "$run" "$SUCCEEDED" 1 true failure
check "list-only, the download failed, changes succeeded: exit 1, and no labels" "$(is "$action_status/$labels" 1/)"
# The download succeeded and holds no file for this leg, as for a leg of a fixed matrix wider than
# the legs the answer gave the unit: the other legs run every reached target, and this one its
# share of the unit whole.
run="$work/action-no-leg-file"
mkdir -p "$run/bazel-reached/daemon-go"
printf '//packages/daemon/internal/lookpath:lookpath_test\n' > "$run/bazel-reached/daemon-go/legs.1.txt"
run_action_step "$run" "$SUCCEEDED" 2
check "the download succeeded with no file for leg 2: exits 0, on its share of the unit whole" \
  "$(is "$action_status/$ran" "0/$(whole_share 2)")"
check "  and says why" \
  "$(contains "$action_out" "::warning::bazel-test: the artifact bazel-reached holds no daemon-go/legs.2.txt, so daemon-go/legs runs whole")"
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
  "$(is "$action_status/$labels" "0/$(whole_share 2 | jq -R . | jq -sc .)")"
check "  and runs no bazel test" "$(is "$(cat "$run/ran.log")" "")"
run_action_step "$run" "failure" 1
check "a step handed changes that are no toJSON(needs.changes): exit 1" "$(is "$action_status" 1)"
check "  naming the input, and running nothing" \
  "$(is "$(contains "$action_out" "::error::bazel-test: the input changes holds no toJSON(needs.changes) with a result")/$ran" true/)"

echo "case: the bazel-test action keeps a selected test's partial files apart, by configuration, and makes no result, where the BEP file holds no result for it"
# The step that keeps each target's testlogs, as the runner runs it, after a leg whose run was
# cut: the BEP file, in the shape Bazel 8 writes it, holds the invocation's start, the workspace's
# localExecRoot, three configurations, each test's targetConfigured event, two results and the
# aborted event Bazel writes under a result id it announced and did not post. cut_test is cut in
# two configurations, and split_test finished in one and was cut in the other. On disk, under
# that execroot, are the testlogs of those runs, a decoy of cut_test in the configuration no
# event names for it, an earlier invocation's file of a selected test, and the directory of a
# configured test the leg did not select; absent_test is selected and wrote nothing.
keep_step="$work/bazel-test-keep.sh"
step_script "Keep each target's test.xml, test.log and outputs beside the BEP file" > "$keep_step"
keep="$work/action-keep"
execroot="$keep/output-base/execroot/_main"
fast="$execroot/bazel-out/fixture-fastbuild/testlogs/pkg"
second="$execroot/bazel-out/fixture-second/testlogs/pkg"
leg_out="$keep/bazel-test/demo-demo-1"
mkdir -p "$leg_out"
# put <file> <line>: the file, holding that line, written ten seconds after the invocation's
# start at 1797018954.260.
put() { mkdir -p "$(dirname "$1")" && printf '%s\n' "$2" > "$1" && touch -d @1797018964 "$1"; }
put "$fast/done_test/test.log" 'done log'
put "$fast/done_test/test.xml" '<testsuites/>'
put "$fast/split_test/test.log" 'split done log'
put "$fast/split_test/test.xml" '<testsuites/>'
put "$fast/cut_test/test.log" 'partial log'
put "$fast/cut_test/test.outputs/part.txt" 'partial output'
put "$second/cut_test/test.log" 'second partial log'
put "$second/split_test/test.log" 'split partial log'
put "$execroot/bazel-out/fixture-exec/testlogs/pkg/cut_test/test.log" 'decoy log'
put "$fast/other_test/test.log" 'other log'
put "$fast/stale_test/test.log" 'earlier log'
touch -d @1797018000 "$fast/stale_test/test.log"
printf '//pkg:%s\n' done_test cut_test split_test stale_test absent_test > "$leg_out/targets.txt"
{
  jq -nc --arg root "$execroot" '
    {id: {started: {}}, started: {startTimeMillis: "1797018954260", command: "test"}},
    {id: {workspace: {}}, workspaceInfo: {localExecRoot: $root}},
    {id: {configuration: {id: "target"}}, configuration: {mnemonic: "fixture-fastbuild"}},
    {id: {configuration: {id: "second"}}, configuration: {mnemonic: "fixture-second"}},
    {id: {configuration: {id: "exec"}}, configuration: {mnemonic: "fixture-exec"}}'
  for row in done_test=target cut_test=target,second split_test=target,second stale_test=target absent_test=target other_test=target; do
    jq -nc --arg label "//pkg:${row%%=*}" --arg configurations "${row#*=}" '
      {id: {targetConfigured: {label: $label}}, configured: {targetKind: "sh_test rule", testSize: "MEDIUM"},
       children: [$configurations | split(",")[] | {targetCompleted: {label: $label, configuration: {id: .}}}]}'
  done
  for name in done_test split_test; do
    jq -nc --arg label "//pkg:$name" --arg dir "file://$fast/$name" '
      {id: {testResult: {label: $label, run: 1, shard: 1, attempt: 1, configuration: {id: "target"}}},
       testResult: {status: "PASSED", testActionOutput: [{name: "test.log", uri: "\($dir)/test.log"}, {name: "test.xml", uri: "\($dir)/test.xml"}]}}'
  done
  jq -nc '{id: {testResult: {label: "//pkg:cut_test", run: 1, shard: 1, attempt: 1, configuration: {id: "target"}}},
    aborted: {reason: "INCOMPLETE", description: "the build stopped before the test ended"}}'
} > "$leg_out/bep.json"
# kept <dir>: every path under it, sorted, then each file's lines after its path; nothing when it
# does not exist.
kept() {
  [ ! -d "$1" ] || (cd "$1" && find . -mindepth 1 | LC_ALL=C sort && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 -r grep -H '')
}
# run_keep_step <command>: the step over the leg; sets keep_status and keep_out.
run_keep_step() {
  rm -rf "$leg_out/testlogs" "$leg_out/unfinished" "$leg_out/test-results.jsonl"
  keep_status=0
  keep_out=$(env OUT="$leg_out" COMMAND="$1" RUNNER_TEMP="$keep" bash --noprofile --norc -eo pipefail "$keep_step" 2>&1) || keep_status=$?
}
run_keep_step test
check "a leg with cut tests: the step exits 0" "$(is "$keep_status" 0)"
[ "$keep_status" = 0 ] || printf '%s\n' "$keep_out"
check "  test-results.jsonl holds the two results alone, and no line for the aborted event" \
  "$(is "$(cat "$leg_out/test-results.jsonl")" '{"id":{"label":"//pkg:done_test","run":1,"shard":1,"attempt":1,"configuration":{"id":"target"}},"status":"PASSED","execution":"executed"}
{"id":{"label":"//pkg:split_test","run":1,"shard":1,"attempt":1,"configuration":{"id":"target"}},"status":"PASSED","execution":"executed"}')"
check "  testlogs/ holds the results' files alone, as Bazel wrote them" \
  "$(is "$(kept "$leg_out/testlogs")" './pkg
./pkg/done_test
./pkg/done_test/test.log
./pkg/done_test/test.xml
./pkg/split_test
./pkg/split_test/test.log
./pkg/split_test/test.xml
./pkg/done_test/test.log:done log
./pkg/done_test/test.xml:<testsuites/>
./pkg/split_test/test.log:split done log
./pkg/split_test/test.xml:<testsuites/>')"
check "  a test cut in two configurations keeps each configuration's bytes under its mnemonic" \
  "$(is "$(cat "$leg_out/unfinished/fixture-fastbuild/pkg/cut_test/test.log" "$leg_out/unfinished/fixture-second/pkg/cut_test/test.log")" \
    "$(printf 'partial log\nsecond partial log')")"
check "  a test finished in one configuration and cut in the other keeps the cut run's bytes apart from its result's" \
  "$(is "$(cat "$leg_out/testlogs/pkg/split_test/test.log" "$leg_out/unfinished/fixture-second/pkg/split_test/test.log")/$(kept "$leg_out/unfinished/fixture-fastbuild/pkg/split_test")" \
    "$(printf 'split done log\nsplit partial log')/")"
check "  unfinished/ holds those files alone: no test.xml, no decoy, and nothing of an unselected, earlier or silent test" \
  "$(is "$(kept "$leg_out/unfinished")" './fixture-fastbuild
./fixture-fastbuild/pkg
./fixture-fastbuild/pkg/cut_test
./fixture-fastbuild/pkg/cut_test/test.log
./fixture-fastbuild/pkg/cut_test/test.outputs
./fixture-fastbuild/pkg/cut_test/test.outputs/part.txt
./fixture-second
./fixture-second/pkg
./fixture-second/pkg/cut_test
./fixture-second/pkg/cut_test/test.log
./fixture-second/pkg/split_test
./fixture-second/pkg/split_test/test.log
./fixture-fastbuild/pkg/cut_test/test.log:partial log
./fixture-fastbuild/pkg/cut_test/test.outputs/part.txt:partial output
./fixture-second/pkg/cut_test/test.log:second partial log
./fixture-second/pkg/split_test/test.log:split partial log')"
whole_kept="$(cat "$leg_out/test-results.jsonl")/$(kept "$leg_out/testlogs")/$(kept "$leg_out/unfinished")"
# The same leg run as a build: no test ran, so nothing is unfinished.
run_keep_step build
check "the same leg run as a build: exits 0 and keeps nothing under unfinished/" \
  "$(is "$keep_status/$(kept "$leg_out/unfinished")" 0/)"
# The BEP file of a run killed while Bazel wrote an event: its last line is cut off.
printf '{"id":{"progress":{"opaqueCount":9}},"children":[{"progress"' >> "$leg_out/bep.json"
run_keep_step test
check "a BEP file whose last line is cut off: the step fails" "$(is "$keep_status" 1)"
check "  after it keeps the same results and files, from the whole lines before that one" \
  "$(is "$(cat "$leg_out/test-results.jsonl")/$(kept "$leg_out/testlogs")/$(kept "$leg_out/unfinished")" "$whole_kept")"

summary "bazel/bazel-select.sh"
