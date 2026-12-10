#!/usr/bin/env bash
# Tests for the label terms of `.github/workflows/ci.yaml#changes` outputs, through ci_router_outputs.py, which
# evaluates this repository's own ci.yaml as GitHub would, over the tool's answer (the outputs of
# the changes job's select step, bazel/bazel-select.sh): on a pull request the slow suites' outputs
# are false without their label. A `lane:<output>` label turns on its own output; modelled suites
# also need graph reach, while complete native fallbacks do not. Every other label, `full-ci` among them,
# turns on nothing, since a pull-request push no longer honours `full-ci`
# (.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request). On an
# approval's pull_request_review run, the event .github/workflows/large-pr-lanes.yaml calls
# ci.yaml under, every output reads as a merge group's with the same answer, whatever the labels
# (.github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head).
#
# The held-back set is read from each output's text, by the label read in its term (held_of,
# ci_router_outputs.py --held-back), so a broken term cannot drop an output from it.
# Each one is checked on for a merge group and a push and off on an
# unlabelled pull request, the tool answering yes for every one. Copies of ci.yaml, each with one
# label literal broken, show that a broken term fails its case rather than leaving the set.
#
# It holds a dispatched run's selection and the workflow's cancel key the same way, through the
# changes job's own steps and the workflow's own `concurrency:`
# (.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job):
# a dispatch of main selects every job whatever the tool answers, a dispatch of a branch selects
# what a merge group with the same answer selects, the plan step measures a branch's dispatch
# against its merge base with main as it measures a merge group against main's commit under it,
# never the event's base_sha, the head of the group ahead, and is handed
# that base only because the base step runs before it (the runner evaluates a step's env when the
# step starts), a dispatch of a branch that names migration-base hands that commit to the base
# step, which measures the dispatch against it, `every-job` selects every job on a branch, and a
# newer dispatch of a branch cancels that branch's older one while a dispatch of main is never
# cancelled. A dispatch that names
# two-builds-previous selects the two-build job and its Go step alone, at a tag or a branch, and
# is refused on main and beside every-job
# (.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone).
# A dispatch that names formal-models-deep selects no fast job through an output, and the
# formal-models-deep job's own if: runs it there and on a scheduled run, on no other run
# (ci_router_outputs.py --ci-jobs), with copies whose if: lacks either term
# (.github/ci-notes/ci.md#a-dispatch-can-run-the-formal-models-at-deep-depth).
# A scheduled run selects every job whatever the tool answers, is a group of its own, keyed on its
# run id, never cancelled
# (.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip), and runs
# no Bazel step, nor does any run that selects every job or the two-build job alone, whatever the
# plan step wrote. What the select step answers on each of those runs is
# bazel/bazel-select.test.sh's, which runs that step's script.
#
# A dispatch of a branch naming as-pull-request-labels selects as a pull request with those labels
# (.github/ci-notes/ci.md#a-dispatch-that-selects-as-a-pull-request), through the changes job's
# event step, which these cases run (it runs bazel/bazel-select.sh event-fields over the payload
# the evaluator writes): ["lane:envoy_go"] runs envoy-go's lane alone of the slow suites, [] holds
# them all back, an empty input selects what the dispatch without it does, and no label list makes
# the dispatch run a slow suite the plain dispatch would not, change any other output, or start any
# job but the two only a pull request runs, each of which starts as on that pull request (with
# dispatch-browser-pr's reference rows), and lint runs the pull request's steps there. The input
# is refused where no pull request selects so. Job and step comparisons evaluate the gates
# on both the dispatch and the pull request it selects as.
#
# It also holds the two step gates, go_notices and dispatch_two_builds_go, through the steps of
# the called workflows they gate (--steps), the fail-open term of daemon-go's and text-checks'
# sub-jobs, which run, on every leg, when `changes` did not succeed (--jobs and --steps), and the
# statement step's lines
# (.github/scripts/lane-verdicts.py) to the outputs they are about. Copies with one term broken
# show each case fails on what it guards. Every copy is made by copy_with, which stops the
# harness, naming the text, when the text it is to change is not in the file exactly once.
#
# It holds the worker-image job across the events ci.yaml runs on and the tool's answers for its
# unit. On a merge group the workflow it calls runs its build and its report step, not its attest,
# and its Bazel steps only where the answer lists the job's unit. Each row is one run: the tool's
# answer for worker_image, the output the changes job computes from it, whether the job's own if:
# runs it (ci_router_outputs.py --ci-jobs), and
# ci-ok.sh's verdict over that run as the ci-ok job reaches it: the EVENT ci.yaml's verdict step
# hands it, the classes ci-ok-classes.sh reads off ci.yaml, under the names the verdict step hands
# them by, changes' outputs as computed, worker-image's result as its if: gave it, and success for
# every other job ci-ok needs, so the verdict turns on worker-image alone. A merge group whose
# change reaches the image's target runs the job, and ci-ok fails a skip or a failure of it there;
# every other run, a dispatch that selects as a pull request among them, skips it, and ci-ok
# passes. One case holds that the job's if: skips it on that merge group's second attempt, and one
# reads ci.yaml for the job's needs: changes alone, and no job but ci-ok needing it.
#
# The browser and pgvector-textsearch image jobs are native whole-job checks instead: their
# policy-only outputs admit both on a merge group even when no target was reached or the
# selector failed, and ci-ok refuses a skip, failure or cancellation of either admitted job.
# Both specialized alone dispatches exclude the images, and ci-ok accepts those policy skips.
#
# Run from anywhere: .github/scripts/ci-router-outputs.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# outputs_of <workflow> <argument>...: every output as `name=value`, sorted, for one event and set
# of labels; outputs <argument>... reads this repository's own ci.yaml.
outputs_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" "$@" | sort
}
outputs() { outputs_of "$repo/.github/workflows/ci.yaml" "$@"; }
# value <outputs text> <name>: one output's value.
value() { sed -n "s/^$2=//p" <<<"$1"; }
# others_equal <outputs> <baseline> <name>...: true when every output but those named reads as
# in the baseline.
others_equal() {
  local got=$1 base=$2
  shift 2
  local pattern
  pattern=$(printf '^%s=|' "$@")
  pattern=${pattern%|}
  [ "$(grep -Ev "$pattern" <<<"$got")" = "$(grep -Ev "$pattern" <<<"$base")" ] && echo true || echo false
}
# held_of <workflow>: the outputs a pull request holds back without a label, one per line, found
# by the label read in each expression's text (ci_router_outputs.py --held-back), so no broken
# term of an output can take it out of the set the cases below test.
held_of() { "$script_dir/ci_router_outputs.py" "$1" --held-back; }
not_value() {
  local workflow=$1 want=$2 name got
  shift 2
  got=$(outputs_of "$workflow" "$@")
  while read -r name; do
    [ "$(value "$got" "$name")" = "$want" ] || echo "$name"
  done < <(held_of "$workflow")
}
off_under() {
  local workflow=$1 label
  local args=()
  shift
  for label in "$@"; do args+=(--label "$label"); done
  not_value "$workflow" true --event pull_request "${args[@]}"
}

baseline=$(outputs --event pull_request)
mapfile -t held < <(held_of "$repo/.github/workflows/ci.yaml")

native_outputs=(test envoy_go envoy_go_race_docs)
# A held-back output whose admission really reads the select step, unlike native fallbacks.
graph_held=daemon_go_tests
modelled_held=$((${#held[@]} - ${#native_outputs[@]}))

echo "case: each of them is on for a merge group and for a push, where no label is read"
check "a merge group leaves none off" \
  "$(is "$(not_value "$repo/.github/workflows/ci.yaml" true --event merge_group | tr '\n' ' ')" "")"
check "a push leaves none off" \
  "$(is "$(not_value "$repo/.github/workflows/ci.yaml" true --event push | tr '\n' ' ')" "")"

echo "case: each of them is held off on an unlabelled pull request"
check "none is on" "$(is "$(not_value "$repo/.github/workflows/ci.yaml" false --event pull_request | tr '\n' ' ')" "")"

echo "case: full-ci turns none of them on, since a pull-request push no longer honours it"
check "every one of them stays off under full-ci" \
  "$(is "$(off_under "$repo/.github/workflows/ci.yaml" full-ci | tr '\n' ' ')" "$(printf '%s ' "${held[@]}")")"
check "and every output reads as an unlabelled pull request has it" \
  "$(is "$(outputs --event pull_request --label full-ci)" "$baseline")"

echo "case: a lane label turns on its own output and no other"
for name in "${held[@]}"; do
  got=$(outputs --event pull_request --label "lane:$name")
  check "lane:$name turns $name on" "$(is "$(value "$got" "$name")" true)"
  allowed=("$name")
  [ "$name" != dispatch_browser ] || allowed+=(dispatch_browser_pr)
  check "lane:$name leaves every unrelated output as an unlabelled pull request has it" \
    "$(others_equal "$got" "$baseline" "${allowed[@]}")"
done

echo "case: two lane labels turn on their two outputs"
got=$(outputs --event pull_request --label "lane:${held[0]}" --label "lane:${held[-1]}")
check "${held[0]} is true" "$(is "$(value "$got" "${held[0]}")" true)"
check "${held[-1]} is true" "$(is "$(value "$got" "${held[-1]}")" true)"
check "and nothing else moves" "$(others_equal "$got" "$baseline" "${held[0]}" "${held[-1]}")"

echo "case: a graph-backed lane label still needs the tool to reach its job"
got=$(outputs --event pull_request --label "lane:$graph_held" --verdict "$graph_held=false")
check "$graph_held stays false when the tool reached none of its targets" "$(is "$(value "$got" "$graph_held")" false)"

echo "case: a label that names no held-back output turns on nothing"
for label in lane:no_such_output lane:typecheck lane:envoy-go "lane:${held[0]}x" "${held[0]}" lane: full-ci; do
  got=$(outputs --event pull_request --label "$label")
  check "$label leaves every output as an unlabelled pull request has it" "$(is "$got" "$baseline")"
done

echo "case: the full browser lane replaces its pull-request subset on the same head"
for label in lane:dispatch_browser LANE:DISPATCH_BROWSER; do
  got=$(outputs --event pull_request --label "$label")
  check "$label selects the full lane" "$(is "$(value "$got" dispatch_browser)" true)"
  check "$label does not run the pull-request subset twice" "$(is "$(value "$got" dispatch_browser_pr)" false)"
  got=$(outputs --event pull_request --label "$label" --verdict dispatch_browser=false)
  check "$label keeps the subset when the tool did not reach the full lane" \
    "$(is "$(value "$got" dispatch_browser_pr)" true)"
done
for label in lane:dispatch_ui lane:dispatch_browser_pr lane:dispatch_browser_extra full-ci; do
  got=$(outputs --event pull_request --label "$label")
  check "$label keeps the ordinary pull-request lane" "$(is "$(value "$got" dispatch_browser_pr)" true)"
done
got=$(outputs --event pull_request --label lane:dispatch_browser --verdicts false)
check "the full lane still needs a reached target" "$(is "$(value "$got" dispatch_browser)" false)"
check "the native ask-card caller does not need a reached target" "$(is "$(value "$got" dispatch_browser_pr)" true)"

echo "case: an answer for an output the select step does not write is refused"
for name in no_such_output test browser_image pgvector_textsearch_image; do
  set +e
  err=$("$script_dir/ci_router_outputs.py" "$repo/.github/workflows/ci.yaml" \
    --event pull_request --verdict "$name=false" 2>&1 >/dev/null)
  status=$?
  set -e
  check "$name: exits 2" "$(is "$status" 2)"
  check "names the answer" \
    "$(contains "$err" "--verdict $name=false names no output the changes job reads from its select step\$")"
done

echo "case: bazel_units and selector_failed are the select step's own, on every event"
for event in pull_request merge_group schedule; do
  got=$(outputs --event "$event" --verdict 'bazel_units={"test":{"test":[1]}}' --verdict selector_failed=true)
  check "$event: bazel_units passes through" "$(is "$(value "$got" bazel_units)" '{"test":{"test":[1]}}')"
  check "$event: selector_failed passes through" "$(is "$(value "$got" selector_failed)" true)"
done
got=$(outputs --event merge_group)
check "by default bazel_units is {} and selector_failed false" \
  "$(is "$(value "$got" bazel_units)/$(value "$got" selector_failed)" "{}/false")"

# copy_with <dir> <file> <text> <replacement> [<text> <replacement>]...: a copy of this repository's
# ci.yaml, the two workflows whose steps the step gates gate (ci-job-lint.yaml,
# ci-job-dispatch-two-builds.yaml) and the two whose sub-jobs carry the fail-open term
# (ci-job-daemon-go.yaml, ci-job-text-checks.yaml) under <dir>, the one named <file> with each
# <text> replaced by its <replacement>, in order; echoes the copy's ci.yaml. It is the one way a
# case here changes a workflow. A <text> that the file does not hold exactly once, after the pairs
# before it, a replacement that is its own text, and a <file> that is none of the five stop the
# harness, naming the file and the text, since a case run over an unchanged copy would test
# ci.yaml as it is.
copy_with() {
  local dir=$1 file=$2
  shift 2
  mkdir -p "$dir/.github/workflows"
  cp "$repo/.github/workflows/ci.yaml" "$repo/.github/workflows/ci-job-lint.yaml" \
    "$repo/.github/workflows/ci-job-dispatch-two-builds.yaml" "$repo/.github/workflows/ci-job-daemon-go.yaml" \
    "$repo/.github/workflows/ci-job-text-checks.yaml" "$repo/.github/workflows/ci-job-models.yaml" \
    "$dir/.github/workflows/"
  if [ ! -f "$dir/.github/workflows/$file" ]; then
    echo "copy_with: $file is none of ci.yaml, ci-job-lint.yaml, ci-job-dispatch-two-builds.yaml, ci-job-daemon-go.yaml, ci-job-text-checks.yaml and ci-job-models.yaml, so there is nothing to change" >&2
    return 1
  fi
  python3 - "$dir/.github/workflows/$file" "$@" <<'PY'
import sys
path, pairs = sys.argv[1], sys.argv[2:]
if not pairs or len(pairs) % 2:
    sys.exit(f"copy_with: {path}: give <text> <replacement> pairs, not {len(pairs)} argument(s)")
body = open(path).read()
for text, replacement in zip(pairs[::2], pairs[1::2]):
    if body.count(text) != 1:
        sys.exit(f"copy_with: {path} holds {text!r} {body.count(text)} times, not once")
    if replacement == text:
        sys.exit(f"copy_with: {path}: {text!r} is replaced by itself, which changes nothing")
    body = body.replace(text, replacement)
open(path, "w").write(body)
PY
  echo "$dir/.github/workflows/ci.yaml"
}

echo "case: an output that carries a full-ci term again fails the full-ci case"
broken=$(copy_with "$work/full-ci-back" ci.yaml \
  "contains(fromJSON(steps.event.outputs.labels), 'lane:envoy_go_race_api')" \
  "contains(fromJSON(steps.event.outputs.labels), 'full-ci') || contains(fromJSON(steps.event.outputs.labels), 'lane:envoy_go_race_api')")
check "full-ci leaves every one of them off but envoy_go_race_api" \
  "$(is "$(off_under "$broken" full-ci | tr '\n' ' ')" "$(printf '%s ' "${held[@]}" | sed 's/envoy_go_race_api //')")"

echo "case: an output whose lane literal is broken fails its lane row"
broken=$(copy_with "$work/no-lane" ci.yaml "'lane:envoy_smoke'" "'lane:envoy_smokx'")
check "lane:envoy_smoke leaves it off" "$(is "$(off_under "$broken" lane:envoy_smoke | grep -c '^envoy_smoke$')" 1)"
check "every other lane label still turns its own output on" \
  "$(is "$(off_under "$broken" lane:envoy_go | grep -c '^envoy_go$')" 0)"

# The changes job's step "Say what decided each slow suite on this run" prints one line for each
# gated output (.github/ci-notes/ci.md#the-changes-job-says-what-decided-each-slow-suite). Whether a
# line says its suite runs is the output's own expression, evaluated over what the step is handed,
# so these cases hand .github/scripts/lane-verdicts.py the env a workflow's step evaluates to
# (--step-env), and hold every line to the output it is about, on a
# pull request with no label, with one lane label and with full-ci, a merge group, a dispatch of
# main, a scheduled run, a dispatch of a branch with and without every-job, and an answer that
# reached nothing. Each case but one runs the script once through statement_of, which keeps its
# exit status and stderr; the unreadable-labels case runs it directly, since no env a step
# evaluates to can hand it bad JSON. lines_hold reports a non-zero exit and every ::error:: as lines
# that do not hold, naming the harness, not the script, when statement_of stopped the case itself.
# The answer file a case hands the script is in the shape bazel/bazel-select.sh writes
# (answer.json, whose writer bazel-select.test.sh holds): one that runs no job whole by default,
# one that runs every job whole, and, in the refusal cases, a file no answer step writes.
statement='Say what decided each slow suite on this run'
# The scripts a copied tree runs lane-verdicts.py with: it, every module of this directory it
# imports, directly or through another, and the jq program ci_ok_classes.py runs.
verdicts_modules=(lane-verdicts.py ci_ok_classes.py ci-ok-classes.jq ci_router_outputs.py)
# The file the answer step writes, at the runner's temporary directory the evaluator models:
# bazel-select.sh writes answer.json under $BAZEL_SELECT_DIR, $RUNNER_TEMP/bazel-select by default.
answer_path=/home/runner/work/_temp/bazel-select/answer.json
printf '{"mode": "query", "whole": {}}\n' > "$work/answer-reached.json"
answer=$work/answer-reached.json
# statement_of <workflow> <event> [--answer-file <file>] <argument>...: lane-verdicts.py run once
# over the env that workflow's statement step is handed on that run. The step's SELECT must be
# the select step's outputs and its ANSWER_FILE the file the answer step writes; a case whose step
# reads another stops there, before the script runs, with said_status 3 and both in said_err. The
# script is then handed <file> in that file's place: $answer unless the case names one. Sets said
# (its lines), said_status, said_err and said_by: `harness` when statement_of stopped the case
# (status 2 or 3), `script` when lane-verdicts.py ran.
statement_of() {
  local workflow=$1 event=$2 file=$answer spec
  shift 2
  if [ "${1:-}" = --answer-file ]; then
    file=$2
    shift 2
  fi
  # lane-verdicts.py reads the ci.yaml beside it, so a copied workflow gets the script copied
  # beside it too, and a case that breaks an output reads the broken output.
  local verdicts="$script_dir/lane-verdicts.py"
  if [ "$workflow" != "$repo/.github/workflows/ci.yaml" ]; then
    verdicts="${workflow%/workflows/*}/scripts/lane-verdicts.py"
    if [ ! -e "$verdicts" ]; then
      mkdir -p "${verdicts%/*}"
      cp "${verdicts_modules[@]/#/$script_dir/}" "${verdicts%/*}/"
    fi
  fi
  said_by=harness
  if ! spec=$("$script_dir/ci_router_outputs.py" "$workflow" --event "$event" \
      --step-env "$statement" "$@" 2>"$work/said.err"); then
    said="" said_status=2 said_err=$(cat "$work/said.err")
    return
  fi
  local got_select want_select got_answer
  got_select=$(python3 -c 'import json, sys; print(json.dumps(json.loads(json.loads(sys.argv[1]).get("SELECT") or "null"), sort_keys=True))' "$spec")
  want_select=$("$script_dir/ci_router_outputs.py" "$workflow" --event "$event" "$@" 2>/dev/null |
    python3 -c 'import json, sys, yaml
outputs = yaml.safe_load(open(sys.argv[1]))["jobs"]["changes"]["outputs"]
values = dict(line.rstrip("\n").split("=", 1) for line in sys.stdin if "=" in line)
import re
names = sorted({n for e in outputs.values() for n in re.findall(r"steps\.select\.outputs\.([A-Za-z0-9_-]+)", str(e))})
print(json.dumps({n: None for n in names}, sort_keys=True))' "$workflow")
  got_answer=$(python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get("ANSWER_FILE", ""))' "$spec")
  if [ "$got_answer" != "$answer_path" ] ||
    [ "$(python3 -c 'import json, sys; print(sorted(json.loads(sys.argv[1]) or {}))' "$got_select")" != \
      "$(python3 -c 'import json, sys; print(sorted(json.loads(sys.argv[1])))' "$want_select")" ]; then
    said="" said_status=3
    said_err="the statement step reads ANSWER_FILE='$got_answer' and SELECT with the outputs $(python3 -c 'import json, sys; print(sorted(json.loads(sys.argv[1]) or {}))' "$got_select"), where the answer step writes '$answer_path' and the outputs $(python3 -c 'import json, sys; print(sorted(json.loads(sys.argv[1])))' "$want_select")"
    return
  fi
  said_by=script
  set +e
  said=$(python3 -c '
import json, os, subprocess, sys
spec, event, verdicts, file = sys.argv[1:5]
env = dict(os.environ, GITHUB_EVENT_NAME=event, **json.loads(spec))
env["ANSWER_FILE"] = file
sys.exit(subprocess.run([verdicts], env=env).returncode)
' "$spec" "$event" "$verdicts" "$file" 2>"$work/said.err")
  said_status=$?
  set -e
  said_err=$(cat "$work/said.err")
}
lines_hold() {
  if [ "$said_status" -ne 0 ]; then
    if [ "$said_by" = harness ]; then
      echo "the harness stopped the case (status $said_status) before lane-verdicts.py ran: $said_err"
    else
      echo "lane-verdicts.py exited $said_status: $said_err"
    fi
  fi
  python3 -c '
import json, sys
said, outputs = sys.argv[1], dict(l.split("=", 1) for l in sys.argv[2].splitlines() if "=" in l)
jobs = {}
for job, output in json.loads(sys.argv[3]).items():
    jobs.setdefault(output, []).append(job)
lines = said.splitlines()
for line in lines:
    if line.startswith("::error::"):
        print(line)
for name in sys.argv[4:]:
    job = ", ".join(jobs[name])
    mine = [l for l in lines if l.startswith(job + ": ")]
    if len(mine) != 1:
        print(f"{job}: {len(mine)} lines")
        continue
    runs = mine[0].startswith(job + ": runs")
    if runs != (outputs.get(name) == "true"):
        print(f"{job}: the line says {mine[0][len(job) + 2:]!r} and output {name} is {outputs.get(name)}")
' "$said" "$1" "$selected_by" "${held[@]}"
}
lines_with() { grep -cF -- "$1" <<<"$said" || true; }
ci_yaml="$repo/.github/workflows/ci.yaml"
# Each gated job's output as ci-ok reads it off the jobs' if:s, the map lines_hold names each
# output's jobs by.
selected_by=$("$script_dir/ci-ok-classes.sh" "$ci_yaml" | jq -c .selected_by)
# The outputs the cases below hold the lines to, beside $baseline: a merge group's, and a pull
# request's with lane:envoy_go_race.
merge_group_outputs=$(outputs --event merge_group)
race_outputs=$(outputs --event pull_request --label lane:envoy_go_race)
queue_text=", so changes holds it back; the merge queue runs the suites bazel-diff reaches from its own base, which may be fewer than this head's selection"

echo "case: each suite's line is its output, on each run this file starts"
statement_of "$ci_yaml" pull_request
check "a pull request with no label: the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$baseline")" "")"
check "  every modelled suite names its reached targets and lane hold" \
  "$(is "$(lines_with ": does not run on this head: the tool reached its targets, and the pull request does not carry lane:")" "$modelled_held")"
check "  modelled suites retain the queue's selection wording" "$(is "$(lines_with "$queue_text")" "$modelled_held")"
check "  native suites name their complete merge-queue execution" \
  "$(is "$(lines_with 'the merge queue runs this complete native suite')" "${#native_outputs[@]}")"
check "  naming full-ci nowhere, since it runs nothing" "$(is "$(lines_with 'full-ci')" 0)"
check "  and it writes no annotation" "$(is "$(grep -c '^::' <<<"$said" || true)" 0)"
statement_of "$ci_yaml" pull_request --label lane:envoy_go_race
check "a pull request with lane:envoy_go_race: every line is its output" \
  "$(is "$(lines_hold "$race_outputs")" "")"
check "  and the race suite's says it runs under that label" \
  "$(contains "$said" '^envoy-go-race: runs on this head: the tool reached its targets, and the pull request carries lane:envoy_go_race$')"
statement_of "$ci_yaml" pull_request --label full-ci
check "a pull request with full-ci: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event pull_request --label full-ci)")" "")"
check "  every modelled suite stays held back, as without it" \
  "$(is "$(lines_with ": does not run on this head: the tool reached its targets, and the pull request does not carry lane:")" "$modelled_held")"
check "  every native suite stays held back too" \
  "$(is "$(lines_with 'the merge queue runs this complete native suite')" "${#native_outputs[@]}")"
check "  naming full-ci nowhere" "$(is "$(lines_with 'full-ci')" 0)"
statement_of "$ci_yaml" merge_group
check "a merge group: every line is its output" "$(is "$(lines_hold "$merge_group_outputs")" "")"
check "  every modelled suite names its reached targets" "$(is "$(lines_with ': runs on this merge_group run: the tool reached its targets')" "$modelled_held")"
check "  every native suite names its graph-independent execution" \
  "$(is "$(lines_with ': runs on this merge_group run: it runs the complete native suite independently of graph reach')" "${#native_outputs[@]}")"
statement_of "$ci_yaml" pull_request --verdicts false
check "a pull request the tool reached nothing of: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event pull_request --verdicts false)")" "")"
check "  every modelled suite is not selected" "$(is "$(lines_with ': not selected: the tool reached none of its targets')" "$modelled_held")"
check "  native suites retain their label hold, not a graph hold" \
  "$(is "$(lines_with 'the merge queue runs this complete native suite')" "${#native_outputs[@]}")"
statement_of "$ci_yaml" workflow_dispatch --ref refs/heads/main --verdicts false
check "a dispatch of main: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event workflow_dispatch --ref refs/heads/main --verdicts false)")" "")"
check "  and all ${#held[@]} run since the run selects every job" \
  "$(is "$(lines_with ': runs, since this run selects every job')" "${#held[@]}")"
statement_of "$ci_yaml" schedule --verdicts false
check "a scheduled run: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event schedule --verdicts false)")" "")"
check "  and all ${#held[@]} run since the run selects every job" \
  "$(is "$(lines_with ': runs, since this run selects every job')" "${#held[@]}")"
statement_of "$ci_yaml" workflow_dispatch --ref refs/heads/feature --input every-job=true --verdicts false
check "a dispatch of a branch given every-job: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event workflow_dispatch --ref refs/heads/feature --input every-job=true --verdicts false)")" "")"
statement_of "$ci_yaml" workflow_dispatch --ref refs/heads/feature
check "a dispatch of a branch the tool reached: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event workflow_dispatch --ref refs/heads/feature)")" "")"
statement_of "$ci_yaml" workflow_dispatch --ref refs/heads/feature --verdicts false
check "a dispatch of a branch the tool reached nothing of: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event workflow_dispatch --ref refs/heads/feature --verdicts false)")" "")"

echo "case: a job the answer runs whole says why, on the run that runs it"
# The answer's `whole` as bazel-select.sh writes it on a merge group that changed a workflow file,
# one reason for every job.
jq -n --argjson map "$selected_by" \
  '{mode: "workflow", whole: ($map | keys | map({key: ., value: "this merge group changes .github/workflows/release.yaml under .github/workflows/"}) | from_entries)}' \
  > "$work/answer-whole.json"
statement_of "$ci_yaml" merge_group --answer-file "$work/answer-whole.json"
check "the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$merge_group_outputs")" "")"
check "  every modelled suite says it runs whole, and why" \
  "$(is "$(lines_with ': runs on this merge_group run: it runs whole: this merge group changes .github/workflows/release.yaml')" "$modelled_held")"
statement_of "$ci_yaml" pull_request --answer-file "$work/answer-whole.json"
check "on a pull request every modelled suite says it runs whole and is held back" \
  "$(is "$(lines_with ': does not run on this head: it runs whole: ')" "$modelled_held")"

echo "case: an answer that says the first job could not answer is named once"
printf '{"mode": "failed", "whole": {}}\n' > "$work/answer-failed.json"
statement_of "$ci_yaml" merge_group --answer-file "$work/answer-failed.json" --verdict selector_failed=true
check "the script exits 0" "$(is "$said_status" 0)"
check "  and says selector_failed fails the run" \
  "$(is "$(lines_with 'The first job could not answer which targets this change reaches, so it runs every job whole and ci-ok fails this run (selector_failed=true).')" 1)"

echo "case: an answer file that cannot be read is an ::error::, never a reached suite"
printf 'not json\n' > "$work/answer-not-json.json"
printf '{"mode": "query"}\n' > "$work/answer-no-whole.json"
for pair in "no file:$work/no-such-answer.json" "a directory:$work" "a file that is not JSON:$work/answer-not-json.json" \
  "a file with no whole:$work/answer-no-whole.json"; do
  label=${pair%%:*} refused=${pair#*:}
  statement_of "$ci_yaml" pull_request --answer-file "$refused"
  check "$label: the script exits 1" "$(is "$said_status" 1)"
  check "  with one ::error:: naming the file" "$(is "$(grep -c "^::error::lane-verdicts.py: ANSWER_FILE $refused" <<<"$said" || true)" 1)"
  check "  modelled suites say whether they run whole is UNKNOWN" \
    "$(is "$(lines_with 'whether it runs whole is UNKNOWN')" "$modelled_held")"
  check "  native suites still name their complete execution" \
    "$(is "$(lines_with 'the merge queue runs this complete native suite')" "${#native_outputs[@]}")"
  check "  and each still says what its output does" \
    "$(is "$(lines_hold "$baseline" | grep -c 'the line says' || true)" 0)"
done

echo "case: a statement step that reads another file, or other outputs, than the answer step writes is refused by the case"
broken=$(copy_with "$work/statement-other-file" ci.yaml \
  'ANSWER_FILE: ${{ runner.temp }}/bazel-select/answer.json' 'ANSWER_FILE: ${{ runner.temp }}/bazel-select/plan.json')
statement_of "$broken" pull_request
check "another answer file: statement_of stops with 3" "$(is "$said_status" 3)"
check "  naming both files" "$(contains "$said_err" "reads ANSWER_FILE='/home/runner/work/_temp/bazel-select/plan.json'")"
stopped=$(lines_hold "$baseline")
check "  which lines_hold reports as the harness's" \
  "$(contains "$stopped" '^the harness stopped the case (status 3) before lane-verdicts.py ran')"
check "  and not as the script's" "$(is "$(grep -c '^lane-verdicts.py exited' <<<"$stopped" || true)" 0)"
broken=$(copy_with "$work/statement-wrong-step" ci.yaml \
  'SELECT: ${{ toJSON(steps.select.outputs) }}' 'SELECT: ${{ toJSON(steps.scope.outputs) }}')
statement_of "$broken" pull_request --label lane:envoy_go_race
check "another step's outputs: statement_of stops with 3" "$(is "$said_status" 3)"

echo "case: a step handed the wrong facts says what the outputs do not, and the case fails on it"
broken=$(copy_with "$work/statement-every-job" ci.yaml \
  $'EVERY_JOB: ${{ steps.scope.outputs.every_job }}\n          LABELS:' $'EVERY_JOB: \'true\'\n          LABELS:')
statement_of "$broken" pull_request
check "a step told every job runs on a pull request: lines that are not their outputs are named" \
  "$(contains "$(lines_hold "$baseline")" '^envoy-go-race: the line says')"
broken=$(copy_with "$work/statement-misspelt-label" ci.yaml "'lane:envoy_smoke'" "'lane:envoy_smok'")
statement_of "$broken" pull_request --label lane:envoy_smoke
check "an output whose label term is misspelt: the line its label then cannot turn on is an ::error::" \
  "$(contains "$said" '^::error::envoy-smoke: the tool reached its targets and the pull request carries lane:envoy_smoke, and output envoy_smoke is false')"
check "  and the script exits non-zero on it" "$(is "$said_status" 1)"
said_by=script
set +e
said=$(GITHUB_EVENT_NAME=pull_request LABELS='not json' ANSWER_FILE="$answer" \
  "$script_dir/lane-verdicts.py" 2>"$work/said.err")
said_status=$?
set -e
said_err=$(cat "$work/said.err")
check "a script that cannot read its input exits non-zero" "$(is "$([ "$said_status" -ne 0 ] && echo nonzero)" nonzero)"
check "  and says why" "$(contains "$said_err" 'JSONDecodeError')"
check "  which lines_hold reads as a line that does not hold" \
  "$(contains "$(lines_hold "$baseline")" "^lane-verdicts.py exited $said_status")"

echo "case: a run leaves no bytecode beside the script"
# Python opens a valid .pyc in its source's place, so a __pycache__ left by lane-verdicts.py's
# imports would be a file in the tree no change made; the script turns bytecode off itself. The run
# is in a fresh copy, which holds no bytecode yet, with PYTHONDONTWRITEBYTECODE unset for it alone,
# so a harness started with bytecode off cannot pass the check for the script.
bytecode_tree="$work/statement-no-bytecode"
mkdir -p "$bytecode_tree/.github/workflows"
cp "$ci_yaml" "$bytecode_tree/.github/workflows/"
left=$(unset PYTHONDONTWRITEBYTECODE
  statement_of "$bytecode_tree/.github/workflows/ci.yaml" pull_request
  echo "exit $said_status, $([ -e "$bytecode_tree/.github/scripts/__pycache__" ] && echo a || echo no) __pycache__")
check "a run in a fresh copy with PYTHONDONTWRITEBYTECODE unset: the script exits 0 and leaves no __pycache__ beside it" \
  "$(is "$left" "exit 0, no __pycache__")"

echo "case: an output whose pull-request term is broken fails the merge-group case"
broken=$(copy_with "$work/no-event" ci.yaml \
  "(!steps.event.outputs.pull_request || contains(fromJSON(steps.event.outputs.labels), 'lane:envoy_go_race'))" \
  "(steps.event.outputs.pull_request || contains(fromJSON(steps.event.outputs.labels), 'lane:envoy_go_race'))")
check "a merge group leaves exactly envoy_go_race off" \
  "$(is "$(not_value "$broken" true --event merge_group | tr '\n' ' ')" "envoy_go_race ")"

echo "case: an output that reads the labels through the whole pull request is refused, never missed"
broken=$(copy_with "$work/whole-pr" ci.yaml \
  "contains(fromJSON(steps.event.outputs.labels), 'lane:envoy_smoke')" \
  "contains(toJSON(github.event.pull_request), 'lane:envoy_smoke')")
set +e
err=$("$script_dir/ci_router_outputs.py" "$broken" --event pull_request 2>&1 >/dev/null)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names envoy_smoke and the read" \
  "$(contains "$err" 'output envoy_smoke: context github.event.pull_request is outside the modelled contexts')"

ci="$repo/.github/workflows/ci.yaml"
# selecting <outputs>: the outputs that select a job or gate a step, as `name=value`, one per line:
# every output but bazel_units and selector_failed, the select step's own machinery, ref_is_main,
# and pull_request and base, which say how the run selects and against what.
selecting() { grep -E '^[a-z0-9_]+=' <<<"$1" | grep -Ev '^(bazel_units|selector_failed|ref_is_main|pull_request|base)=' || true; }
# on_of / off_of <outputs>: the selecting outputs that are 'true' / not 'true', space-separated.
on_of() { selecting "$1" | sed -n 's/=true$//p' | tr '\n' ' '; }
off_of() { selecting "$1" | grep -v '=true$' | cut -d= -f1 | tr '\n' ' ' || true; }
# The outputs the select step answers, one per line, read from the file's expressions.
mapfile -t names < <(python3 -c '
import re, sys, yaml
outputs = yaml.safe_load(open(sys.argv[1]))["jobs"]["changes"]["outputs"]
seen = []
for expression in outputs.values():
    for name in re.findall(r"\bsteps\.select\.outputs\.([A-Za-z0-9_-]+)", str(expression)):
        if name not in seen and name not in ("bazel_units", "selector_failed"):
            seen.append(name)
print("\n".join(seen))' "$ci")
# With no graph reach, native outputs still follow event policy. Comparisons below keep that
# baseline instead of treating the selector's empty answer as an instruction to skip native work.
native_baseline=$(outputs --event merge_group --verdicts false)
old=1111111111111111111111111111111111111111
new=2222222222222222222222222222222222222222

echo "case: a dispatch of main selects every job, whatever the tool answers"
got=$(outputs --event workflow_dispatch --ref refs/heads/main --verdicts false)
check "every one of them is true" "$(is "$(off_of "$got")" "")"
check "ref_is_main is true" "$(is "$(value "$got" ref_is_main)" true)"

echo "case: a scheduled run selects every job, whatever the tool answers"
# GitHub starts it at main's tip with no input
# (.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).
got=$(outputs --event schedule --verdicts false)
check "every one of them is true" "$(is "$(off_of "$got")" "")"
check "ref_is_main is true" "$(is "$(value "$got" ref_is_main)" true)"

echo "case: a dispatch of a branch with no graph reach retains native policy"
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --verdicts false)
check "it selects the same native work as a merge group with no graph reach" \
  "$(is "$(selecting "$got")" "$(selecting "$native_baseline")")"

echo "case: a dispatch of a branch selects what a merge group with the same answer selects"
for parity in 0 1 all none; do
  args=(--verdicts false)
  case $parity in
    all) args=(--verdicts true) ;;
    none) ;;
    *) for i in "${!names[@]}"; do [ $((i % 2)) -ne "$parity" ] || args+=(--verdict "${names[$i]}=true"); done ;;
  esac
  dispatched=$(outputs --event workflow_dispatch --ref refs/heads/feature "${args[@]}")
  queued=$(outputs --event merge_group "${args[@]}")
  check "answer $parity: the same outputs, value for value" "$(is "$(selecting "$dispatched")" "$(selecting "$queued")")"
  case $parity in
    0 | 1) check "answer $parity: some jobs selected and some left off" \
      "$(is "$([ -n "$(on_of "$dispatched")" ] && [ -n "$(off_of "$dispatched")" ] && echo both)" both)" ;;
    # Equality alone would pass an output that lost its answer on both events at once.
    all) check "answer all: every output that selects a job is true on the branch" "$(is "$(off_of "$dispatched")" "")" ;;
  esac
done

echo "case: a round-trips mode changes no router output"
declare -A default_outputs=()
for verdicts in true false; do
  # As in the comparison below, use stdout and leave stderr visible even if outputs fails.
  printf -v "default_outputs[$verdicts]" '%s' \
    "$(outputs --event workflow_dispatch --ref refs/heads/feature --verdicts "$verdicts")"
done
for mode in default plain delay-0.5ms delay-1ms sample-alone; do
  for verdicts in true false; do
    args=(--event workflow_dispatch --ref refs/heads/feature --verdicts "$verdicts")
    check "$mode with filters $verdicts keeps the default outputs" \
      "$(is "$(outputs "${args[@]}" --input round-trips="$mode")" "${default_outputs[$verdicts]}")"
  done
done

echo "case: every-job selects every job on a branch"
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --input every-job=true --verdicts false)
check "every one of them is true" "$(is "$(off_of "$got")" "")"
check "ref_is_main stays false" "$(is "$(value "$got" ref_is_main)" false)"
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --input every-job=false --verdicts false)
check "every-job=false retains the graph answer and native policy" \
  "$(is "$(selecting "$got")" "$(selecting "$native_baseline")")"

echo "case: a dispatch of a ref that is no branch selects every job"
got=$(outputs --event workflow_dispatch --ref refs/tags/main --verdicts false)
check "a tag named main: every one of them is true" "$(is "$(off_of "$got")" "")"
check "  and ref_is_main is false" "$(is "$(value "$got" ref_is_main)" false)"
got=$(outputs --event workflow_dispatch --ref refs/tags/v1 --verdicts false)
check "another tag: every one of them is true" "$(is "$(off_of "$got")" "")"

# step_runs <workflow> <step name> <argument>...: `runs` when that step of the changes job runs on
# that run, `skipped` when it does not (ci_router_outputs.py --step-env refuses a skipped step).
step_runs() {
  local workflow=$1 step=$2 err
  shift 2
  if err=$("$script_dir/ci_router_outputs.py" "$workflow" --step-env "$step" "$@" 2>&1 >/dev/null); then
    echo runs
  elif grep -q 'is skipped, so it is handed no env' <<<"$err"; then
    echo skipped
  else
    echo "refused: $err"
  fi
}
# A plan step that planned the query, so each Bazel step's `if:` reads the scope step's terms
# alone.
printf 'mode=query\nquery=true\n' > "$work/plan-query.out"
query_step="Ask bazel-diff which tests the change reaches"
echo "case: no Bazel step runs on a run that selects every job, the two-build job or the deep model job alone, whatever the plan says"
check "$query_step: runs on a merge group the plan queries" \
  "$(is "$(step_runs "$ci" "$query_step" --event merge_group --step-outputs plan="$work/plan-query.out")" runs)"
check "$query_step: skipped on a scheduled run" \
  "$(is "$(step_runs "$ci" "$query_step" --event schedule --step-outputs plan="$work/plan-query.out")" skipped)"
check "$query_step: skipped on a dispatch of main" \
  "$(is "$(step_runs "$ci" "$query_step" --event workflow_dispatch --ref refs/heads/main --step-outputs plan="$work/plan-query.out")" skipped)"
check "$query_step: skipped on a two-build dispatch" \
  "$(is "$(step_runs "$ci" "$query_step" --event workflow_dispatch --ref refs/tags/v1 --input two-builds-previous="$old" --step-outputs plan="$work/plan-query.out")" skipped)"
check "$query_step: skipped on a formal-models-deep dispatch" \
  "$(is "$(step_runs "$ci" "$query_step" --event workflow_dispatch --ref refs/heads/feature --input formal-models-deep=true --step-outputs plan="$work/plan-query.out")" skipped)"
check "and the query is skipped where the plan does not query" \
  "$(is "$(step_runs "$ci" "$query_step" --event merge_group)" skipped)"
broken=$(copy_with "$work/bazel-step-no-scope" ci.yaml \
  "id: affected
        if: \${{ !steps.scope.outputs.every_job && !steps.scope.outputs.two_builds_alone && !steps.scope.outputs.formal_models_deep && steps.plan.outputs.query == 'true' }}" \
  "id: affected
        if: \${{ steps.plan.outputs.query == 'true' }}")
check "a query step without the scope terms runs on a scheduled run the plan said to query" \
  "$(is "$(step_runs "$broken" "$query_step" --event schedule --step-outputs plan="$work/plan-query.out")" runs)"

echo "case: the answer step is told how each step it reads ended"
got=$("$script_dir/ci_router_outputs.py" "$ci" --event merge_group --step-outputs plan="$work/plan-query.out" \
  --step-env "Answer which jobs and units run, and on which targets")
check "on a merge group the plan queries: every step it reads ran" \
  "$(is "$got" '{"OUTCOMES": "plan=success setup=success affected=success"}')"
got=$("$script_dir/ci_router_outputs.py" "$ci" --event schedule \
  --step-env "Answer which jobs and units run, and on which targets")
check "on a scheduled run: the plan ran and every Bazel step was skipped" \
  "$(is "$got" '{"OUTCOMES": "plan=success setup=skipped affected=skipped"}')"

# A dispatch that names two-builds-previous runs the two-build job alone
# (.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone):
# release-envoy-listener.yaml's at a release's tag, which selects every job without the input, and
# one of a branch. The scope step refuses it beside a dispatch of main or every-job. What the select
# step answers there is bazel-select.test.sh's two-build row (the two-build job alone, whole), so
# these cases hand it an answer that reached nothing.
echo "case: a dispatch that names two-builds-previous selects the two-build job and its Go step alone"
for ref in refs/tags/legion-envoy-v1.2.3 refs/heads/feature; do
  got=$(outputs --event workflow_dispatch --ref "$ref" --input two-builds-previous="$old" --verdicts false)
  check "$ref: exactly the two" "$(is "$(on_of "$got")" "dispatch_two_builds dispatch_two_builds_go ")"
done
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous= --verdicts false)
check "an empty two-builds-previous retains the graph answer and native policy" \
  "$(is "$(selecting "$got")" "$(selecting "$native_baseline")")"
got=$(outputs --event workflow_dispatch --ref refs/tags/v1 --input two-builds-previous= --verdicts false)
check "  and a tag then still selects every job" "$(is "$(off_of "$got")" "")"
for refused in "--ref refs/heads/main" "--ref refs/heads/feature --input every-job=true"; do
  status=0
  # shellcheck disable=SC2086 # $refused is the argument list, split on purpose
  said=$("$script_dir/ci_router_outputs.py" "$ci" --event workflow_dispatch $refused \
    --input two-builds-previous="$old" 2>&1) || status=$?
  check "$refused: refused" "$(is "$status" 2)"
  check "$refused: naming why" "$(contains "$said" 'step scope exited 1: ::error::two-builds-previous runs the two-build job alone')"
done

echo "case: a two-build output without its term, or a scope step that selects every job beside it, fails the two-build case"
broken=$(copy_with "$work/two-builds-no-go-term" ci.yaml \
  "steps.scope.outputs.two_builds_alone && 'true' || steps.select.outputs.dispatch_two_builds_go" \
  "steps.select.outputs.dispatch_two_builds_go")
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old" --verdicts false)
check "no term on the Go output: the Go step's output is off" "$(is "$(on_of "$got")" "dispatch_two_builds ")"
broken=$(copy_with "$work/two-builds-every-job" ci.yaml '[ -z "$t" ] && [ -z "$d" ] && [ "$GITHUB_EVENT_NAME"' '[ "$GITHUB_EVENT_NAME"')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old" --verdicts false)
check "a scope step that selects every job beside it: a release's tag then selects every job" "$(is "$(off_of "$got")" "")"

# A deep dispatch runs only formal-models-deep, by its job's own if:, and never the fast jobs.
# What the select step answers there is bazel-select.test.sh's formal-models-deep row (every
# output false, no Bazel step), so these cases hand it an answer that reached nothing.
echo "case: a branch dispatch with formal-models-deep selects no job through an output and consults no query"
for branch in feature main; do
  got=$(outputs --event workflow_dispatch --ref "refs/heads/$branch" --input formal-models-deep=true --verdicts false)
  check "$branch: no job" "$(is "$(on_of "$got")" "")"
done
for refused in "--ref refs/tags/v1" \
  "--ref refs/heads/feature --input every-job=true" "--ref refs/heads/feature --input two-builds-previous=$old"; do
  status=0
  # shellcheck disable=SC2086 # $refused is the argument list, split on purpose
  said=$("$script_dir/ci_router_outputs.py" "$ci" --event workflow_dispatch $refused \
    --input formal-models-deep=true 2>&1) || status=$?
  check "$refused: refused" "$(is "$status" 2)"
  check "$refused: naming why" "$(contains "$said" 'step scope exited 1: ::error::formal-models-deep runs alone')"
done
for ref in refs/heads/feature refs/heads/main; do
  status=0
  said=$("$script_dir/ci_router_outputs.py" "$ci" --event workflow_dispatch --ref "$ref" \
    --input formal-models-shards=true 2>&1) || status=$?
  check "formal-models-shards without formal-models-deep on $ref: refused" "$(is "$status" 2)"
  check "  naming why" "$(contains "$said" 'step scope exited 1: ::error::formal-models-shards requires formal-models-deep')"
done

echo "case: formal-models-deep runs on a scheduled run and on a deep dispatch, and on no other run"
# The job's if: (.github/ci-notes/ci.md#a-dispatch-can-run-the-formal-models-at-deep-depth): the
# schedule's every-job term, or the dispatch's own input, with changes succeeded.
# <event>|<ref, or - for the event's own>|<input, or ->|<every filter's verdict>|<changes' result>|<runs>
deep_job_if() {
  local workflow=$1 row=$2 event ref given verdicts result
  IFS='|' read -r event ref given verdicts result _ <<<"$row"
  local args=(--event "$event" --verdicts "$verdicts" --changes-result "$result")
  [ "$ref" = - ] || args+=(--ref "$ref")
  [ "$given" = - ] || args+=(--input "$given")
  "$script_dir/ci_router_outputs.py" "$workflow" "${args[@]}" --ci-jobs | sed -n 's/^formal-models-deep=/runs=/p'
}
for row in "schedule|-|-|false|success|true" \
  "workflow_dispatch|refs/heads/feature|formal-models-deep=true|false|success|true" \
  "workflow_dispatch|refs/heads/main|formal-models-deep=true|false|success|true" \
  "workflow_dispatch|refs/heads/feature|formal-models-deep=true|false|failure|false" \
  "workflow_dispatch|refs/heads/main|-|true|success|false" \
  "workflow_dispatch|refs/heads/feature|every-job=true|true|success|false" \
  "pull_request|-|-|true|success|false" \
  "pull_request_review|-|-|true|success|false" \
  "merge_group|-|-|true|success|false"; do
  check "$row" "$(is "$(deep_job_if "$ci" "$row")" "runs=${row##*|}")"
done
broken=$(copy_with "$work/deep-no-schedule-term" ci.yaml \
  "(github.event_name == 'schedule' && (needs.changes.outputs.formal_models_deep == 'true' || github.event.schedule == '7 0 * * 1') || inputs.formal-models-deep)" \
  "(needs.changes.outputs.formal_models_deep == 'true' || inputs.formal-models-deep)")
check "a copy without the schedule term runs it on a pull request whose filters say yes" \
  "$(is "$(deep_job_if "$broken" "pull_request|-|-|true|success|true")" runs=true)"
broken=$(copy_with "$work/deep-no-input-term" ci.yaml \
  "(github.event_name == 'schedule' && (needs.changes.outputs.formal_models_deep == 'true' || github.event.schedule == '7 0 * * 1') || inputs.formal-models-deep)" \
  "(github.event_name == 'schedule' && (needs.changes.outputs.formal_models_deep == 'true' || github.event.schedule == '7 0 * * 1'))")
check "a copy without the input term skips it on a deep dispatch" \
  "$(is "$(deep_job_if "$broken" "workflow_dispatch|refs/heads/feature|formal-models-deep=true|false|success|false")" runs=false)"

# plan_base_of <workflow> <argument>...: the BASE the plan step is handed, its env as the runner
# evaluates it when that step starts.
plan_base_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --step-env "Decide how this run answers" "$@" |
    python3 -c 'import json, sys; print("base=" + json.load(sys.stdin).get("BASE", ""))'
}
merge_base=3333333333333333333333333333333333333333
# A pull request event's own base.sha, older than the merge commit's first parent once main has moved.
event_base=4444444444444444444444444444444444444444
# A merge group event's own base_sha: the head of the group ahead of it, for any group behind the
# queue's front (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).
group_ahead=6666666666666666666666666666666666666666
echo "case: the plan step measures a change against the commit it lands onto"
# The query compares the head with the base it is handed: a branch's dispatch handed none
# could not ask, where its merge group does. A pull request's base is the first parent of its merge
# commit, which the base step finds, and never the event's base.sha; a merge group's is main's
# commit under it, which the base step finds too, and never the event's base_sha, the head of the
# group ahead (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).
check "a dispatch of a branch: the merge base the base step finds" \
  "$(is "$(plan_base_of "$ci" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "base=$merge_base")"
check "a merge group: main's commit under it, which the base step finds, not the event's base_sha, the head of the group ahead" \
  "$(is "$(plan_base_of "$ci" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "base=$merge_base")"
check "a pull request: the first parent the base step finds, not the event's own base" \
  "$(is "$(plan_base_of "$ci" --event pull_request --base "$merge_base" --pull-base "$event_base")" "base=$merge_base")"
check "an approval's run (pull_request_review, large-pr-lanes.yaml's call): the same first parent" \
  "$(is "$(plan_base_of "$ci" --event pull_request_review --base "$merge_base" --pull-base "$event_base")" "base=$merge_base")"
check "a dispatch of main: none, since it selects every job" \
  "$(is "$(plan_base_of "$ci" --event workflow_dispatch --ref refs/heads/main --base "$merge_base")" "base=")"
check "a deep dispatch of main or of a branch: none, since it runs the deep model job alone" \
  "$(is "$(plan_base_of "$ci" --event workflow_dispatch --ref refs/heads/main --input formal-models-deep=true --base "$merge_base")$(plan_base_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input formal-models-deep=true --base "$merge_base")" "base=base=")"
check "every-job: none" \
  "$(is "$(plan_base_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input every-job=true --base "$merge_base")" "base=")"
check "a dispatch of a tag: none" \
  "$(is "$(plan_base_of "$ci" --event workflow_dispatch --ref refs/tags/main --base "$merge_base")" "base=")"

# base_env_of <workflow> <argument>...: the MIGRATION_BASE the base step hands
# edited-migrations-base.sh, its env as the runner evaluates it when that step starts (<unset> when
# the step's env holds no such name).
base_env_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --step-env "Find the commit this run's change is measured against" "$@" |
    python3 -c 'import json, sys; print("MIGRATION_BASE=" + json.load(sys.stdin).get("MIGRATION_BASE", "<unset>"))'
}
named_base=5555555555555555555555555555555555555555
echo "case: a dispatch of a branch that names migration-base is measured against that commit"
# This reads the base step's env as ci.yaml writes it. edited-migrations-base.sh reads the input
# from MIGRATION_BASE alone and then prints that commit (edited-migrations-base.test.sh, "a
# migration-base named on a branch's dispatch is the base, over the merge base"), and the plan step
# is handed what the base step prints (the case above). Without the variable, a dispatch that names
# a base is measured against the merge base with main, whose diff holds every file the branch
# changed.
check "a dispatch of a branch that names migration-base hands the base step that commit" \
  "$(is "$(base_env_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input migration-base="$named_base")" "MIGRATION_BASE=$named_base")"
check "  one that names none hands it nothing, so the script takes the merge base with main" \
  "$(is "$(base_env_of "$ci" --event workflow_dispatch --ref refs/heads/feature)" "MIGRATION_BASE=")"
check "  a pull request hands it nothing, so the script takes the merge commit's first parent" \
  "$(is "$(base_env_of "$ci" --event pull_request)" "MIGRATION_BASE=")"
broken=$(copy_with "$work/base-no-migration-base" ci.yaml \
  $'        env:\n          MIGRATION_BASE: ${{ inputs.migration-base }}\n        run: |\n          sha=$(.github/scripts/edited-migrations-base.sh)' \
  $'        run: |\n          sha=$(.github/scripts/edited-migrations-base.sh)')
check "a base step that passes no MIGRATION_BASE fails it: the named commit never reaches the script" \
  "$(is "$(base_env_of "$broken" --event workflow_dispatch --ref refs/heads/feature --input migration-base="$named_base")" "MIGRATION_BASE=<unset>")"

# concurrency_of <workflow> <argument>...: the run's concurrency group and cancel-in-progress.
concurrency_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --concurrency "$@" | tr '\n' ' '
}
echo "case: a newer dispatch of a branch cancels the older one; a dispatch of main never is"
check "a pull request keys on its number and cancels" \
  "$(is "$(concurrency_of "$ci" --event pull_request)" "group=ci-1 cancel-in-progress=true ")"
check "a merge group keys on its commit and is never cancelled" \
  "$(is "$(concurrency_of "$ci" --event merge_group --sha "$old")" "group=ci-$old cancel-in-progress=false ")"
check "a dispatch of main keys on its commit and is never cancelled" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/main --sha "$old")" "group=ci-$old cancel-in-progress=false ")"
check "  so a second dispatch of main at another commit is a group of its own" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/main --sha "$new")" "group=ci-$new cancel-in-progress=false ")"
check "a dispatch of a branch keys on the branch and cancels" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$old")" "group=ci-refs/heads/feature cancel-in-progress=true ")"
check "  and a newer dispatch of it at another commit joins that group" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$new")" "group=ci-refs/heads/feature cancel-in-progress=true ")"
check "  while another branch is another group" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/other)" "group=ci-refs/heads/other cancel-in-progress=true ")"
check "a branch spelled Main keys on its commit, since the expression ignores case, and is never cancelled" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/Main --sha "$old")" "group=ci-$old cancel-in-progress=false ")"
check "a branch's deep dispatch does not cancel and has its own run-level group" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$old" --run-id 7654321 --input formal-models-deep=true)" \
    "group=ci-formal-models-deep-7654321 cancel-in-progress=false ")"

echo "case: a scheduled run is a group of its own, keyed on its run id, and is never cancelled"
check "a scheduled run keys on its run id" \
  "$(is "$(concurrency_of "$ci" --event schedule --sha "$old" --run-id 46000000001)" "group=ci-schedule-46000000001 cancel-in-progress=false ")"
check "  so a second scheduled run at the same commit is another group" \
  "$(is "$(concurrency_of "$ci" --event schedule --sha "$old" --run-id 46000000002)" "group=ci-schedule-46000000002 cancel-in-progress=false ")"

echo "case: two-build dispatches share a group only with the same ref and previous build"
for ref in refs/tags/legion-envoy-v1.2.3 refs/heads/feature; do
  check "$ref without a previous build keeps its group" \
    "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --sha "$old")" "group=ci-$ref cancel-in-progress=true ")"
  check "$ref with an empty previous build keeps its group" \
    "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --input two-builds-previous=)" "group=ci-$ref cancel-in-progress=true ")"
  for sha in "$old" "$new"; do
    check "$ref with previous $old at $sha uses the same separate group" \
      "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --sha "$sha" --input two-builds-previous="$old")" "group=ci-$ref-$old cancel-in-progress=true ")"
  done
  check "$ref with another previous build uses another group" \
    "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --input two-builds-previous="$new")" "group=ci-$ref-$new cancel-in-progress=true ")"
done
check "a dispatch of main that names a previous build, which the scope step refuses, is a group of its own at its commit, never cancelled" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/main --sha "$old" --input two-builds-previous="$new")" "group=ci-$old-$new cancel-in-progress=false ")"
broken=$(copy_with "$work/concurrency-no-previous" ci.yaml "}}\${{ inputs.two-builds-previous && '-' || '' }}\${{ inputs.two-builds-previous }}" '}}')
check "a group that reads no previous build fails it: a tag's two-build run and one beside another release then share the tag's group" \
  "$(is "$(concurrency_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$new")" "group=ci-refs/tags/legion-envoy-v1.2.3 cancel-in-progress=true ")"

echo "case: a scope step that reads no main fails the dispatch-of-main case"
broken=$(copy_with "$work/scope-no-main" ci.yaml '[ "$IS_MAIN" = true ] || ' '')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/main --verdicts false)
check "a dispatch of main then selects only its native baseline" \
  "$(is "$(selecting "$got")" "$(selecting "$native_baseline")")"

echo "case: a scope step without its schedule arm fails the scheduled-run case"
broken=$(copy_with "$work/scope-no-schedule" ci.yaml $'\n          if [ "$GITHUB_EVENT_NAME" = schedule ]; then\n            if [ "$SCHEDULE" = "7 0 * * 1" ]; then d=true; else v=true; fi\n          fi' '')
got=$(outputs_of "$broken" --event schedule --verdicts false)
check "a scheduled run then selects only its native baseline" \
  "$(is "$(selecting "$got")" "$(selecting "$native_baseline")")"

echo "case: a scope step that reads no branch test fails the tag case"
broken=$(copy_with "$work/scope-no-branch" ci.yaml ' || [[ $GITHUB_REF != refs/heads/* ]]' '')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/tags/main --verdicts false)
check "a dispatch of a tag named main then selects only its native baseline" \
  "$(is "$(selecting "$got")" "$(selecting "$native_baseline")")"

echo "case: a scope step that writes every_job=false fails the branch case"
# 'false' is a non-empty string, which an expression reads as true, so every output would turn on.
broken=$(copy_with "$work/scope-writes-false" ci.yaml '&& v=true || v=' '&& v=true || v=false')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts false)
check "a dispatch of a branch then selects every job" "$(is "$(off_of "$got")" "")"
got=$(outputs_of "$broken" --event pull_request --verdicts false)
check "  and so does a pull request the tool reached nothing of" "$(is "$(on_of "$got" | grep -c typecheck)" 1)"

echo "case: an output that lost its answer fails the all-answers case, which equality alone misses"
broken=$(copy_with "$work/output-no-answer" ci.yaml "typecheck: \${{ steps.scope.outputs.every_job && 'true' || steps.select.outputs.typecheck }}" "typecheck: \${{ steps.scope.outputs.every_job }}")
dispatched=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts true)
check "every answer true: the branch then leaves exactly typecheck off" "$(is "$(off_of "$dispatched")" "typecheck ")"
check "  while a merge group leaves it off too, so the two still agree" \
  "$(is "$(selecting "$dispatched")" "$(selecting "$(outputs_of "$broken" --event merge_group --verdicts true)")")"

echo "case: an output still forced on every dispatch fails the branch case"
broken=$(copy_with "$work/output-every-dispatch" ci.yaml "typecheck: \${{ steps.scope.outputs.every_job" "typecheck: \${{ github.event_name == 'workflow_dispatch'")
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts false)
check "a dispatch of a branch then selects typecheck despite no graph reach" "$(is "$(value "$got" typecheck)" true)"
check "  and leaves every unrelated output at its native baseline" \
  "$(others_equal "$(selecting "$got")" "$(selecting "$native_baseline")" typecheck)"
check "  while a merge group with the same answer keeps its native baseline" \
  "$(is "$(selecting "$(outputs_of "$broken" --event merge_group --verdicts false)")" "$(selecting "$native_baseline")")"

echo "case: a cancel key without the dispatch arm fails the branch case"
broken=$(copy_with "$work/no-dispatch-key" ci.yaml "github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main' && github.ref || " "")
check "a dispatch of a branch then keys on its commit" \
  "$(contains "$(concurrency_of "$broken" --event workflow_dispatch --ref refs/heads/feature --sha "$old")" "^group=ci-$old ")"

echo "case: a cancel key without the schedule arm fails the scheduled-run case"
broken=$(copy_with "$work/no-schedule-key" ci.yaml "github.event_name == 'schedule' && format('schedule-{0}', github.run_id) || " "")
check "a scheduled run then keys on its commit, the group a dispatch of main at that commit joins" \
  "$(is "$(concurrency_of "$broken" --event schedule --sha "$old" --run-id 46000000001)" "group=ci-$old cancel-in-progress=false ")"

echo "case: a plan step handed no merge base fails the branch, pull-request and merge-group cases"
# The copy is a plan step that reads the merge group event's own base_sha and no step's commit.
broken=$(copy_with "$work/no-merge-base" ci.yaml \
  'BASE: ${{ steps.base.outputs.sha }}' \
  'BASE: ${{ github.event.merge_group.base_sha }}')
check "a dispatch of a branch then hands the plan no base" \
  "$(is "$(plan_base_of "$broken" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "base=")"
check "  nor does a pull request" \
  "$(is "$(plan_base_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "base=")"
check "  and a merge group hands it the head of the group ahead" \
  "$(is "$(plan_base_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "base=$group_ahead")"

echo "case: a plan step that reads the merge group event's base first fails the merge-group case"
# The copy is a plan step that reads the merge group event's own base_sha first.
broken=$(copy_with "$work/group-event-base" ci.yaml \
  'BASE: ${{ steps.base.outputs.sha }}' \
  'BASE: ${{ github.event.merge_group.base_sha || steps.base.outputs.sha }}')
check "a merge group then hands the plan the head of the group ahead" \
  "$(is "$(plan_base_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "base=$group_ahead")"
check "  while a dispatch of a branch still hands the merge base" \
  "$(is "$(plan_base_of "$broken" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "base=$merge_base")"

echo "case: a plan step that reads the pull request event's base fails the pull-request case"
broken=$(copy_with "$work/event-base" ci.yaml \
  'BASE: ${{ steps.base.outputs.sha }}' \
  'BASE: ${{ github.event.pull_request.base.sha || steps.base.outputs.sha }}')
check "a pull request then hands the plan the event's older base" \
  "$(is "$(plan_base_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "base=$event_base")"

# The base step's condition as the workflow holds it, which the copies below change.
base_if="if: \${{ github.event_name == 'pull_request' || github.event_name == 'pull_request_review' || github.event_name == 'merge_group' || (github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job && !steps.scope.outputs.formal_models_deep) }}"
echo "case: a base step that runs on no pull request fails the pull-request case"
broken=$(copy_with "$work/base-no-pull-request" ci.yaml "$base_if" "${base_if/"github.event_name == 'pull_request' || "/}")
check "a pull request then hands the plan no base" \
  "$(is "$(plan_base_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "base=")"

echo "case: a base step that runs on no approval's run fails the approval case"
broken=$(copy_with "$work/base-no-review" ci.yaml "$base_if" "${base_if/"github.event_name == 'pull_request_review' || "/}")
check "an approval's run then hands the plan no base" \
  "$(is "$(plan_base_of "$broken" --event pull_request_review --base "$merge_base" --pull-base "$event_base")" "base=")"

echo "case: a base step that runs on no merge group fails the merge-group case"
broken=$(copy_with "$work/base-no-merge-group" ci.yaml "$base_if" "${base_if/"github.event_name == 'merge_group' || "/}")
check "a merge group then hands the plan no base" \
  "$(is "$(plan_base_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "base=")"

echo "case: a base step that runs on every dispatch fails the dispatch-of-main case"
# edited-migrations-base.sh exits 2 on a dispatch of main that names no migration-base, which would
# fail the changes job of every bypass check.
broken=$(copy_with "$work/base-every-dispatch" ci.yaml "github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job" \
  "github.event_name == 'workflow_dispatch'")
check "a dispatch of main then runs the base step" \
  "$(is "$(plan_base_of "$broken" --event workflow_dispatch --ref refs/heads/main --base "$merge_base")" "base=$merge_base")"

echo "case: a plan step that starts before the base step is handed no merge base"
# The runner evaluates a step's env: when that step starts, over the outputs of the steps before it
# alone. In this copy the base step comes after the plan step, so on a dispatch of a branch and on a
# merge group the plan starts while steps.base.outputs.sha is still unwritten, and is handed no
# base, though the base step runs later. A reader that evaluated the env after every step had run
# would hand it the merge base here as in ci.yaml's own order; this case fails that reader.
base_step=$(cat <<YAML
      # why: .github/ci-notes/ci.md#the-commit-a-change-is-measured-against
      - name: Find the commit this run's change is measured against
        id: base
        $base_if
        timeout-minutes: 3
        env:
          MIGRATION_BASE: \${{ inputs.migration-base }}
        run: |
          sha=\$(.github/scripts/edited-migrations-base.sh)
          echo "sha=\$sha" >> "\$GITHUB_OUTPUT"
YAML
)
plan_run='        run: bazel/bazel-select.sh plan'
broken=$(copy_with "$work/base-after-plan" ci.yaml "$base_step"$'\n' "" \
  "$plan_run"$'\n' "$plan_run"$'\n'"$base_step"$'\n')
check "ci.yaml's order: a dispatch of a branch hands the plan the merge base" \
  "$(is "$(plan_base_of "$ci" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "base=$merge_base")"
check "the base step after the plan: a dispatch of a branch hands it no base" \
  "$(is "$(plan_base_of "$broken" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "base=")"
check "  nor does a merge group" \
  "$(is "$(plan_base_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "base=")"

echo "case: an expression this reader does not model is refused, never read as false"
mkdir -p "$work/.github/workflows"
cat > "$work/.github/workflows/ci.yaml" <<'YAML'
jobs:
  changes:
    outputs:
      x: ${{ github.actor == 'someone' && 'true' || 'false' }}
YAML
set +e
err=$("$script_dir/ci_router_outputs.py" "$work/.github/workflows/ci.yaml" --event pull_request 2>&1 >/dev/null)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names the output and the context" "$(contains "$err" 'output x: context github.actor is outside the modelled contexts')"

echo "case: interpolation keeps whole-expression types and joins embedded expressions as text"
interpolated=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$repo/.github/actions/bazel-test/action.yml" <<'PY'
import json
from pathlib import Path
import sys
import yaml
sys.path.insert(0, sys.argv[1])
from ci_router_outputs import Evaluator, Refused, evaluated_env, interpolate

evaluator = Evaluator({
    "runner": {"temp": "/runner/temp"},
    "inputs": {"job": "daemon-go", "unit": "legs", "leg": "2"},
})
action = yaml.safe_load(Path(sys.argv[2]).read_text())
step = next(step for step in action["runs"]["steps"]
            if step.get("name") == "Keep each Go test target's test2json events")
values = {
    "env": evaluated_env(step, evaluator),
    "adjacent": interpolate("${{ false }}${{ 0 }}${{ null }}", evaluator),
    "mixed": interpolate("before-${{ 'a}}''b' }}-${{ true }}-after", evaluator),
    "literal": interpolate("literal }} text", evaluator),
}
for name, expression in {
    "boolean": "${{ false }}",
    "number": "${{ 2.5 }}",
    "null": "${{ null }}",
    "array": "${{ fromJSON('[1,2]') }}",
    "object": """${{ fromJSON('{"legs":[1,2]}') }}""",
    "quoted": "${{ 'left}}''${{right' }}",
    "format": "${{ format('{{{0}}}', 'item') }}",
}.items():
    values[name] = interpolate(expression, evaluator)
try:
    interpolate("prefix-${{ 'not closed }}", evaluator)
    values["malformed_refused"] = False
except Refused:
    values["malformed_refused"] = True
for name, result in values.items():
    print(name + "=" + json.dumps(result, separators=(",", ":"), sort_keys=True))
PY
)
check "the real Go-event step receives its complete OUT, UNIT and LEG" \
  "$(is "$(value "$interpolated" env)" '{"LEG":"2","OUT":"/runner/temp/bazel-test/daemon-go-legs-2","UNIT":"legs"}')"
check "adjacent expressions use GitHub's boolean, number and null text" "$(is "$(value "$interpolated" adjacent)" '"false0"')"
check "mixed text preserves quoted closing delimiters and doubled quotes" "$(is "$(value "$interpolated" mixed)" "\"before-a}}'b-true-after\"")"
check "literal closing braces stay literal" "$(is "$(value "$interpolated" literal)" '"literal }} text"')"
check "a whole boolean stays a boolean" "$(is "$(value "$interpolated" boolean)" false)"
check "a whole number stays a number" "$(is "$(value "$interpolated" number)" 2.5)"
check "a whole null stays null" "$(is "$(value "$interpolated" null)" null)"
check "a whole array stays an array" "$(is "$(value "$interpolated" array)" '[1,2]')"
check "a whole object stays an object" "$(is "$(value "$interpolated" object)" '{"legs":[1,2]}')"
check "quoted delimiters and expression openers stay inside one expression" "$(is "$(value "$interpolated" quoted)" "\"left}}'\${{right\"")"
check "format still reads quoted doubled braces" "$(is "$(value "$interpolated" format)" '"{item}"')"
check "a malformed embedded expression is refused, not left as literal text" "$(is "$(value "$interpolated" malformed_refused)" true)"

echo "case: matrix properties and composite cache switches use the shared evaluator's native values"
switches=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import json, sys
sys.path.insert(0, sys.argv[1])
from ci_router_outputs import Evaluator, input_enabled, interpolate
print("matrix=" + interpolate("${{ matrix.job }}-${{ matrix.leg }}", Evaluator({"matrix": {"job": "lint", "leg": 2}})))
print("switches=" + json.dumps([input_enabled(value) for value in
                               (False, "false", "FALSE", True, "true", "", None, " false ")],
                              separators=(",", ":")))
print("default=" + str(input_enabled()).lower())
PY
)
check "matrix properties share interpolation and scalar conversion" "$(is "$(value "$switches" matrix)" lint-2)"
check "only false, in either scalar spelling, disables a composite cache switch" \
  "$(is "$(value "$switches" switches)" '[false,false,false,true,true,true,true,true]')"
check "an omitted switch is enabled" "$(is "$(value "$switches" default)" true)"

echo "case: format() writes its values in, reads a doubled brace as one, and refuses a brace it cannot read"
mkdir -p "$work/format/.github/workflows" "$work/format-brace/.github/workflows"
cat > "$work/format/.github/workflows/ci.yaml" <<'YAML'
jobs:
  changes:
    outputs:
      x: ${{ format('{{{0}}}-{1}-{0}', github.event_name, 2) }}
YAML
check "each value written in, each doubled brace one brace" \
  "$(is "$("$script_dir/ci_router_outputs.py" "$work/format/.github/workflows/ci.yaml" --event schedule)" "x={schedule}-2-schedule")"
cat > "$work/format-brace/.github/workflows/ci.yaml" <<'YAML'
jobs:
  changes:
    outputs:
      x: ${{ format('{0}-{1}', github.event_name) }}
YAML
set +e
err=$("$script_dir/ci_router_outputs.py" "$work/format-brace/.github/workflows/ci.yaml" --event schedule 2>&1 >/dev/null)
status=$?
set -e
check "a number past the values given exits 2" "$(is "$status" 2)"
check "  naming the output and the brace" "$(contains "$err" "output x: format of '{0}-{1}' holds '{1}'")"

# steps_of <workflow> <job> <argument>...: each step of the workflow that job calls whose `if:`
# reads an input the job fills from the changes job, as `step=true|false`, sorted
# (ci_router_outputs.py --steps).
steps_of() {
  local workflow=$1 job=$2
  shift 2
  "$script_dir/ci_router_outputs.py" "$workflow" --steps "$job" "$@" | sort
}
# running <steps text>: the steps that run, one per line.
running() { sed -n 's/=true$//p' <<<"$1"; }
# notices_of <steps text>: the lines of the steps go_notices gates, those whose if: reads
# inputs.go_notices. The lint job's other steps that read what the changes job hands it, through
# ci-ok-changes, are the pull-request steps, which the dispatch-as-a-pull-request case holds.
mapfile -t notice_steps < <(python3 -c '
import sys, yaml
for job in (yaml.safe_load(open(sys.argv[1]))["jobs"] or {}).values():
    for step in (job or {}).get("steps") or []:
        if "inputs.go_notices" in str(step.get("if", "")):
            print(str(step.get("name") or step.get("id") or step.get("run") or step.get("uses") or "").strip())
' "$repo/.github/workflows/ci-job-lint.yaml")
notices_of() {
  local line name
  while IFS= read -r line; do
    for name in "${notice_steps[@]}"; do
      if [ "${line%=*}" = "$name" ]; then echo "$line"; fi
    done
  done <<<"$1"
}
echo "case: the two step gates run their steps on the tool's answer for the unit each names"
# go_notices gates the notices steps of the lint job (.github/workflows/ci-job-lint.yaml), and
# dispatch_two_builds_go the Go step of the two-build job; each is the select step's answer for
# the unit named after it (bazel/bazel-select.sh), held to the steps it gates here.
notices=$(notices_of "$(steps_of "$ci" lint --event merge_group --verdicts false --verdict go_notices=true)")
check "go_notices true: the lint job's notices steps run" "$(is "$(running "$notices" | grep -c . || true)" "$(grep -c . <<<"$notices")")"
check "  and there are some to run" "$(is "$([ "$(grep -c . <<<"$notices")" -gt 0 ] && echo yes)" yes)"
check "  all ${#notice_steps[@]} of them" "$(is "$(grep -c . <<<"$notices")" "${#notice_steps[@]}")"
check "go_notices false: none of them runs" \
  "$(is "$(running "$(notices_of "$(steps_of "$ci" lint --event merge_group --verdicts false)")")" "")"
check "a scheduled run runs them whatever the tool answers" \
  "$(is "$(running "$(notices_of "$(steps_of "$ci" lint --event schedule --verdicts false)")" | grep -c . || true)" "$(grep -c . <<<"$notices")")"
two=$(steps_of "$ci" dispatch-two-builds --event merge_group --verdicts false --verdict dispatch_two_builds=true --verdict dispatch_two_builds_go=true)
check "dispatch_two_builds_go true: the two-build job's Go test step runs" \
  "$(is "$(running "$two" | grep -c '^Two-build tests of the Dispatch server$' || true)" 1)"
check "dispatch_two_builds_go false: it does not" \
  "$(is "$(running "$(steps_of "$ci" dispatch-two-builds --event merge_group --verdicts false --verdict dispatch_two_builds=true)" | grep -c '^Two-build tests of the Dispatch server$' || true)" 0)"
check "a two-build dispatch runs it, whatever the tool answers" \
  "$(is "$(running "$(steps_of "$ci" dispatch-two-builds --event workflow_dispatch --ref refs/tags/v1 --input two-builds-previous="$old" --verdicts false)" | grep -c '^Two-build tests of the Dispatch server$' || true)" 1)"
broken=$(copy_with "$work/gate-negated" ci-job-dispatch-two-builds.yaml \
  "      - name: Two-build tests of the Dispatch server"$'\n'"        if: inputs.dispatch_two_builds_go == 'true'" \
  "      - name: Two-build tests of the Dispatch server"$'\n'"        if: inputs.dispatch_two_builds_go != 'true'")
check "a step whose gate is turned around runs where the gate is false" \
  "$(is "$(running "$(steps_of "$broken" dispatch-two-builds --event merge_group --verdicts false --verdict dispatch_two_builds=true)" | grep -c '^Two-build tests of the Dispatch server$' || true)" 1)"

# jobs_of <workflow> <job> <argument>...: each job of the workflow that job calls, as
# `job=true|false`, and for each that runs, `job.matrix.<key>=<JSON>` of each matrix key an
# expression gives (ci_router_outputs.py --jobs).
jobs_of() {
  local workflow=$1 job=$2
  shift 2
  "$script_dir/ci_router_outputs.py" "$workflow" --jobs "$job" "$@"
}
# sub_jobs <jobs text>: its job lines, without the matrices.
sub_jobs() { grep -v '\.matrix\.' <<<"$1" || true; }
# unit_legs <file> <sub-job>: the legs that sub-job's BAZEL_UNIT names, as a matrix lists them.
unit_legs() {
  python3 - "$repo/.github/workflows/$1" "$2" <<'PY'
import json, re, sys, yaml
unit = str(yaml.safe_load(open(sys.argv[1]))["jobs"][sys.argv[2]]["env"]["BAZEL_UNIT"])
legs = re.fullmatch(r"[^/]+/[^\[]+(?:\[([0-9]+)\])?", unit).group(1)
print(json.dumps(list(range(1, int(legs or 1) + 1)), separators=(",", ":")))
PY
}
echo "case: when changes did not succeed, the fail-open jobs' sub-jobs run, on every leg"
# .github/ci-notes/ci.md#the-fail-open-jobs-and-what-they-buy-while-changes-is-broken: ci.yaml
# starts daemon-go and text-checks when changes did not succeed, and each of their sub-jobs and
# gated steps tests its unit in bazel_units, which such a changes did not write; so each carries
# the same term, and .github/actions/bazel-test then runs the unit whole (bazel/bazel-select.test.sh).
failed=$(jobs_of "$ci" daemon-go --event merge_group --verdicts false --changes-result failure)
check "daemon-go: all three of its sub-jobs run" \
  "$(is "$(sub_jobs "$failed" | tr '\n' ' ')" "daemon-go-legs=true daemon-go-race-legs=true daemon-go-race-rest=true ")"
for sub in daemon-go-legs daemon-go-race-legs; do
  check "  $sub's matrix lists every leg its BAZEL_UNIT names" \
    "$(is "$(value "$failed" "$sub.matrix.leg")" "$(unit_legs ci-job-daemon-go.yaml "$sub")")"
done
gated=$(steps_of "$ci" daemon-go --event merge_group --verdicts false --changes-result failure)
check "  every step its units gate runs" "$(is "$(grep -cv '=true$' <<<"$gated" || true)" 0)"
check "  and there are some to run" "$(is "$(($(running "$gated" | grep -c . || true) > 0))" 1)"
check "text-checks: its sub-job runs" \
  "$(is "$(jobs_of "$ci" text-checks --event merge_group --verdicts false --changes-result failure)" text-checks=true)"
check "with changes succeeded and no unit of theirs in bazel_units, no sub-job of either runs" \
  "$(is "$( { sub_jobs "$(jobs_of "$ci" daemon-go --event merge_group --verdicts false)"; jobs_of "$ci" text-checks --event merge_group --verdicts false; } | grep -c '=true$' || true)" 0)"
broken=$(copy_with "$work/no-fail-open" ci-job-text-checks.yaml \
  "    if: fromJSON(inputs.ci-ok-changes || '{}').result != 'success' || fromJSON(" "    if: fromJSON(")
check "a sub-job whose term is gone skips when changes failed" \
  "$(is "$(jobs_of "$broken" text-checks --event merge_group --verdicts false --changes-result failure)" text-checks=false)"
broken=$(copy_with "$work/no-fail-open-legs" ci-job-daemon-go.yaml \
  "leg: \${{ fromJSON(inputs.ci-ok-changes || '{}').result != 'success' && fromJSON('[1, 2, 3]') || fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['daemon-go']['legs'] }}" \
  "leg: \${{ fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['daemon-go']['legs'] }}")
check "a legs matrix whose term is gone lists no leg when changes failed" \
  "$(is "$(value "$(jobs_of "$broken" daemon-go --event merge_group --verdicts false --changes-result failure)" daemon-go-legs.matrix.leg)" null)"

# answer_half <0|1>: a --verdict argument for every output the select step answers, every other
# one true (starting at the first for 0, the second for 1), so the comparisons below cover each
# output both ways.
answer_half() {
  local at=0 name
  for name in "${names[@]}"; do
    if [ $(((at + $1) % 2)) -eq 0 ]; then echo "--verdict $name=true"; else echo "--verdict $name=false"; fi
    at=$((at + 1))
  done
}
# review_differs <workflow> <argument>...: each output a pull_request_review run, the event
# .github/workflows/large-pr-lanes.yaml calls ci.yaml under, holds differently from a merge
# group with the same answer, as the review run's `name=value`, on one line.
review_differs() {
  local workflow=$1
  shift
  { diff <(selecting "$(outputs_of "$workflow" --event pull_request_review "$@")") \
    <(selecting "$(outputs_of "$workflow" --event merge_group "$@")") || true; } | sed -n 's/^< //p' | tr '\n' ' '
}

echo "case: an approval's run selects, value for value, what a merge group selects"
# .github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head: the
# approval-time run of a large pull request is ci.yaml called on pull_request_review. It must
# select the same graph-backed work and native policy as the merge group.
check "every answer yes" "$(is "$(review_differs "$repo/.github/workflows/ci.yaml" --verdicts true)" "")"
check "every answer no" "$(is "$(review_differs "$repo/.github/workflows/ci.yaml" --verdicts false)" "")"
mapfile -t half0 < <(answer_half 0)
mapfile -t half1 < <(answer_half 1)
# shellcheck disable=SC2068 # each element is `--verdict name=value`, split on purpose
check "every other answer yes" "$(is "$(review_differs "$repo/.github/workflows/ci.yaml" ${half0[@]})" "")"
# shellcheck disable=SC2068 # as above
check "the other half yes" "$(is "$(review_differs "$repo/.github/workflows/ci.yaml" ${half1[@]})" "")"
got=$(outputs --event pull_request_review --verdicts false --verdict "$graph_held=true")
check "one slow suite the tool reached turns on that suite" "$(is "$(value "$got" "$graph_held")" true)"
check "and every unrelated output retains the no-graph native baseline" \
  "$(others_equal "$(selecting "$got")" "$(selecting "$native_baseline")" "$graph_held")"
check "full-ci on the approval's run changes neither graph reach nor native policy" \
  "$(is "$(selecting "$(outputs --event pull_request_review --verdicts false --label full-ci)")" "$(selecting "$native_baseline")")"

echo "case: an output whose event term admits only the merge group fails the approval case"
broken=$(copy_with "$work/merge-group-only" ci.yaml \
  "(!steps.event.outputs.pull_request || contains(fromJSON(steps.event.outputs.labels), 'lane:pi_legion'))" \
  "(github.event_name == 'merge_group' || contains(fromJSON(steps.event.outputs.labels), 'lane:pi_legion'))")
check "a merge group still turns it on" "$(is "$(not_value "$broken" true --event merge_group | tr '\n' ' ')" "")"
check "an approval's run differs from the merge group's on exactly pi_legion" \
  "$(is "$(review_differs "$broken" --verdicts true)" "pi_legion=false ")"

# .github/ci-notes/ci.md#a-dispatch-that-selects-as-a-pull-request: a dispatch of a branch that
# names as-pull-request-labels selects as a pull request of that branch with those labels, which
# only holds slow suites back and adds the jobs only a pull request runs.
# as_pr_args <labels JSON>: the arguments of a dispatch of a branch naming those labels.
as_pr_args() { printf '%s\n' --event workflow_dispatch --ref refs/heads/feature --input "as-pull-request-labels=$1"; }
# pr_args <labels JSON>: the arguments of a pull request carrying those labels.
pr_args() { printf '%s\n' --event pull_request; jq -r '.[] | "--label", .' <<<"$1"; }
plain_args=(--event workflow_dispatch --ref refs/heads/feature)

echo "case: a dispatch naming [\"lane:envoy_go\"] runs envoy-go's lane and holds every other slow lane back"
mapfile -t args < <(as_pr_args '["lane:envoy_go"]')
got=$(outputs "${args[@]}")
check "envoy_go is on" "$(is "$(value "$got" envoy_go)" true)"
check "  and no other slow suite" "$(is "$(not_value "$ci" false "${args[@]}" | tr '\n' ' ')" "envoy_go ")"
check "  and it says it selects as a pull request" "$(is "$(value "$got" pull_request)" true)"
mapfile -t pr < <(pr_args '["lane:envoy_go"]')
check "  selecting, output for output, what a pull request with that label selects" \
  "$(is "$(selecting "$got")" "$(selecting "$(outputs "${pr[@]}")")")"

echo "case: a dispatch naming [] holds every slow lane back"
mapfile -t args < <(as_pr_args '[]')
got=$(outputs "${args[@]}")
check "none of the ${#held[@]} is on" "$(is "$(not_value "$ci" false "${args[@]}" | tr '\n' ' ')" "")"
check "  selecting, output for output, what an unlabelled pull request selects" \
  "$(is "$(selecting "$got")" "$(selecting "$baseline")")"

echo "case: a dispatch without the input selects as before"
plain=$(outputs "${plain_args[@]}")
check "every slow suite the tool reached is on" "$(is "$(not_value "$ci" true "${plain_args[@]}" | tr '\n' ' ')" "")"
check "  and it does not select as a pull request" "$(is "$(value "$plain" pull_request)" "")"
for blank in "" "  "; do
  check "an input of '$blank' selects what the dispatch without it does" \
    "$(is "$(outputs "${plain_args[@]}" --input "as-pull-request-labels=$blank")" "$plain")"
done

echo "case: no label list makes a dispatch run a slow suite the same dispatch without it would not"
# The input holds suites back and adds the jobs only a pull request runs, and nothing else.
# limit_breaches <workflow> <mode>...: for each answer (true, false, or half0 and half1, every
# other output true) and each label list, a line for each breach: `widened` a slow suite on under
# the input that is off without it, `others` an output but the slow suites, the pull-request
# subset's and pull_request that reads otherwise than without it, `extra` a job it starts that the
# plain dispatch does not and that is none of the two only a pull request runs, and `unlike` a
# selection that is not what a pull request with those labels selects.
all_lanes=$(printf 'lane:%s\n' "${held[@]}" | jq -R . | jq -sc .)
pull_request_jobs='changelog-fragments dispatch-browser-pr '
limit_breaches() {
  local workflow=$1 mode list name got plain plain_jobs added
  local -a answer_args args pr
  shift
  for mode in "$@"; do
    case $mode in
      true | false) answer_args=(--verdicts "$mode") ;;
      half0) mapfile -t answer_args < <(answer_half 0 | tr ' ' '\n') ;;
      half1) mapfile -t answer_args < <(answer_half 1 | tr ' ' '\n') ;;
    esac
    plain=$(outputs_of "$workflow" "${plain_args[@]}" "${answer_args[@]}")
    plain_jobs=$("$script_dir/ci_router_outputs.py" "$workflow" "${plain_args[@]}" "${answer_args[@]}" --ci-jobs)
    for list in '[]' '["lane:envoy_go"]' '["full-ci"]' '["LANE:ENVOY_GO_RACE","lane:test"]' "$all_lanes" \
      '["lane:dispatch_browser","lane:dispatch_browser_pr","large-pr","lane:no_such_output"]' '["lane:envoy_smoke"]'; do
      mapfile -t args < <(as_pr_args "$list")
      mapfile -t pr < <(pr_args "$list")
      got=$(outputs_of "$workflow" "${args[@]}" "${answer_args[@]}")
      for name in "${held[@]}"; do
        if [ "$(value "$got" "$name")" = true ] && [ "$(value "$plain" "$name")" != true ]; then
          echo "widened $mode $list: $name"
        fi
      done
      [ "$(others_equal "$got" "$plain" "${held[@]}" dispatch_browser_pr pull_request)" = true ] || echo "others $mode $list"
      added=$(comm -23 <("$script_dir/ci_router_outputs.py" "$workflow" "${args[@]}" "${answer_args[@]}" --ci-jobs | sed -n 's/=true$//p' | sort) \
        <(sed -n 's/=true$//p' <<<"$plain_jobs" | sort) | tr '\n' ' ')
      [ -z "$(comm -23 <(tr ' ' '\n' <<<"$added" | grep . | sort) <(tr ' ' '\n' <<<"$pull_request_jobs" | grep . | sort))" ] ||
        echo "extra $mode $list: $added"
      [ "$(selecting "$got")" = "$(selecting "$(outputs_of "$workflow" "${pr[@]}" "${answer_args[@]}")")" ] || echo "unlike $mode $list"
    done
  done
}
breaches=$(limit_breaches "$ci" true false half0 half1)
check "no slow suite is on under a label list where the plain dispatch leaves it off" \
  "$(is "$(grep '^widened' <<<"$breaches" || true)" "")"
check "  every other output but the pull-request subset's reads as on the plain dispatch" \
  "$(is "$(grep '^others' <<<"$breaches" || true)" "")"
check "  the jobs it adds are among the two only a pull request runs" "$(is "$(grep '^extra' <<<"$breaches" || true)" "")"
check "  and it selects what a pull request with those labels selects" "$(is "$(grep '^unlike' <<<"$breaches" || true)" "")"
broken=$(copy_with "$work/label-starts" ci.yaml \
  "envoy_smoke: \${{ steps.scope.outputs.every_job && 'true' ||" \
  "envoy_smoke: \${{ steps.scope.outputs.every_job && 'true' || contains(fromJSON(steps.event.outputs.labels), 'lane:envoy_smoke') && 'true' ||")
check "a label term that starts its suite where the tool reached nothing fails it, naming that suite alone" \
  "$(is "$(limit_breaches "$broken" false | sed -n 's/^widened .*: //p' | sort -u)" envoy_smoke)"

echo "case: the jobs only a pull request runs start on such a dispatch exactly as on that pull request"
# changelog-fragments, and dispatch-browser-pr, whose shard legs run the reference rows (the unit
# dispatch-browser-pr/references) where the answer lists them.
units='bazel_units={"dispatch-browser-pr": {"shard": [1, 2], "references": [1, 2]}}'
for list in '[]' '["lane:dispatch_browser"]' '["lane:envoy_go"]'; do
  mapfile -t args < <(as_pr_args "$list")
  mapfile -t pr < <(pr_args "$list")
  for mode in true false; do
    check "$list, answer $mode: every job of ci.yaml starts as on the pull request" \
      "$(is "$(outputs "${args[@]}" --verdicts "$mode" --ci-jobs)" "$(outputs "${pr[@]}" --verdicts "$mode" --ci-jobs)")"
  done
done
mapfile -t args < <(as_pr_args '[]')
jobs=$(outputs "${args[@]}" --ci-jobs)
for job in changelog-fragments dispatch-browser-pr; do
  check "$job starts on the dispatch naming []" "$(is "$(value "$jobs" "$job")" true)"
  check "  and not on the same dispatch without it" "$(is "$(value "$(outputs "${plain_args[@]}" --ci-jobs)" "$job")" false)"
done
check "worker-image, which a merge group alone runs, starts on neither the dispatch nor the pull request" \
  "$(is "$(value "$jobs" worker-image)/$(value "$(outputs --event pull_request --ci-jobs)" worker-image)" false/false)"
refs=$(steps_of "$ci" dispatch-browser-pr "${args[@]}" --verdict "$units")
check "dispatch-browser-pr's legs run the reference rows the answer lists" \
  "$(is "$(running "$refs" | grep -c '^Browser-test the reference rows' || true)" 1)"
check "  as on the pull request" \
  "$(is "$refs" "$(steps_of "$ci" dispatch-browser-pr --event pull_request --verdict "$units")")"
check "lint runs the pull request's steps" \
  "$(is "$(steps_of "$ci" lint "${args[@]}")" "$(steps_of "$ci" lint --event pull_request)")"
check "  which the plain dispatch does not" \
  "$(is "$(running "$(steps_of "$ci" lint "${plain_args[@]}")" | grep -c -e '^Build the quality report$' -e '^Check the daemon API contract' -e '^Check every shell file' || true)" 0)"

echo "case: on a pull request whose changes job wrote no pull_request, lint still runs the pull request's steps"
# A changes job that failed before it wrote pull_request: lint runs fail-open and reads the
# event, as ci-ok's EVENT does. The tool evaluates every output of the changes job, which reads
# the labels the event step writes, so the labels are given; lint's steps read none of them.
printf 'labels=[]\n' > "$work/event-labels-only"
unwritten=(--event pull_request --changes-result failure --step-outputs "event=$work/event-labels-only")
check "the pull request's three steps run as on a pull request whose changes job succeeded" \
  "$(is "$(steps_of "$ci" lint "${unwritten[@]}")" "$(steps_of "$ci" lint --event pull_request)")"
# The contract step's condition is the fetch step's too, so a copy that changes the contract
# step's alone names the lines after it, which are the contract step's own.
contract_env=$'\n        env:\n          JOB_STATUS'
broken=$(copy_with "$work/lint-no-event-term" ci-job-lint.yaml \
  "(github.event_name == 'merge_group' || github.event_name == 'pull_request' || fromJSON(inputs.ci-ok-changes).outputs.pull_request == 'true') }}$contract_env" \
  "(github.event_name == 'merge_group' || fromJSON(inputs.ci-ok-changes).outputs.pull_request == 'true') }}$contract_env")
check "  and a step whose event term is gone skips there" \
  "$(is "$(steps_of "$broken" lint "${unwritten[@]}" | grep -c '^Check the daemon API contract.*=false$' || true)" 1)"

echo "case: the statement step says what decided each slow suite on such a dispatch"
statement_of "$ci_yaml" workflow_dispatch --ref refs/heads/feature --input 'as-pull-request-labels=["lane:envoy_go"]'
check "every line is its output" "$(is "$(lines_hold "$(outputs "${plain_args[@]}" --input 'as-pull-request-labels=["lane:envoy_go"]')")" "")"
check "  and envoy-go's says the labels run it" \
  "$(contains "$said" '^envoy-go: runs on this head: it runs the complete native suite independently of graph reach, and the pull request this run selects as carries lane:envoy_go$')"

echo "case: the input is refused where no pull request selects so, and where it names no list of labels"
for refused in "--ref refs/heads/main" "--ref refs/tags/v1" "--ref refs/heads/feature --input every-job=true" \
  "--ref refs/heads/feature --input two-builds-previous=$old"; do
  status=0
  # shellcheck disable=SC2086 # $refused is the argument list, split on purpose
  err=$("$script_dir/ci_router_outputs.py" "$ci" --event workflow_dispatch $refused --input 'as-pull-request-labels=[]' 2>&1 >/dev/null) || status=$?
  check "$refused: exits 2" "$(is "$status" 2)"
  check "  naming the input" "$(contains "$err" 'step event exited 1: ::error::bazel/bazel-select.sh event-fields: as-pull-request-labels ')"
done
for bad in 'lane:envoy_go' '[1]' '{"lane:envoy_go": true}' '"lane:envoy_go"'; do
  status=0
  err=$("$script_dir/ci_router_outputs.py" "$ci" "${plain_args[@]}" --input "as-pull-request-labels=$bad" 2>&1 >/dev/null) || status=$?
  check "$bad: exits 2" "$(is "$status" 2)"
  check "  saying it is no JSON array of label names" "$(contains "$err" 'which is no JSON array of label names')"
done

echo "case: a lint gate that ignores pull-request selection misses its dispatch"
broken=$(copy_with "$work/event-term-alone" ci-job-lint.yaml \
  "(github.event_name == 'merge_group' || github.event_name == 'pull_request' || fromJSON(inputs.ci-ok-changes).outputs.pull_request == 'true') }}$contract_env" \
  "(github.event_name == 'merge_group' || github.event_name == 'pull_request' || fromJSON(inputs.ci-ok-changes).outputs.pull_request == 'false') }}$contract_env")
mapfile -t args < <(as_pr_args '[]')
check "the altered gate still runs the ordinary pull request's steps" \
  "$(is "$(steps_of "$broken" lint --event pull_request)" "$(steps_of "$ci" lint --event pull_request)")"
check "but no longer runs the same steps on the dispatch selecting as that pull request" \
  "$(is "$(is "$(steps_of "$broken" lint "${args[@]}")" "$(steps_of "$ci" lint --event pull_request)")" false)"

# The worker-image job across events and the tool's answers, through the job's own if: and ci-ok's
# verdict.
# outputs_json <outputs text>: what ci_router_outputs.py printed, in its order, as the JSON object
# toJSON(needs.changes.outputs) is. A line that starts `<name>=` begins an output, and any other
# line goes on the value before it.
outputs_json() {
  python3 -c '
import json, re, sys
out, name = {}, None
for line in sys.argv[1].split("\n"):
    match = re.match(r"([a-z0-9_]+)=(.*)$", line)
    if match:
        name = match.group(1)
        out[name] = match.group(2)
    elif name is not None:
        out[name] += "\n" + line
print(json.dumps(out))
' "$1"
}
# verdict_needs <outputs JSON> <image result> [job]: the NEEDS the ci-ok job hands ci-ok.sh with
# toJSON(needs), over the jobs its needs: names (ci_ok_needs, read below): changes succeeded with
# those outputs, the named job (worker-image by default) ended with the result given, and every
# other job succeeded, so the verdict turns on that image job alone.
verdict_needs() {
  jq -cn --argjson needs "$ci_ok_needs" --argjson outputs "$1" --arg image "$2" --arg job "${3:-worker-image}" '
    {changes: {result: "success", outputs: $outputs}}
    + ([$needs[] | select(. != "changes")
        | {key: ., value: {result: (if . == $job then $image else "success" end), outputs: {}}}]
       | from_entries)'
}
# The classes ci-ok-classes.sh reads off ci.yaml, as its --outputs lines, each handed to ci-ok.sh
# under the name ci.yaml's verdict step gives the step output that carries it, one NAME=value
# element each: a class that step hands on under no name reaches no verdict here either.
ci_classes=$("$script_dir/ci-ok-classes.sh" "$ci" --outputs)
mapfile -t verdict_env < <(python3 -c '
import re, sys, yaml
classes = dict(line.split("=", 1) for line in sys.argv[2].splitlines() if "=" in line)
steps = yaml.safe_load(open(sys.argv[1]))["jobs"]["ci-ok"]["steps"]
verdict = [step for step in steps if str(step.get("run", "")).strip() == ".github/scripts/ci-ok.sh"]
if len(verdict) != 1:
    sys.exit(f"the ci-ok job holds {len(verdict)} steps that run .github/scripts/ci-ok.sh, not one")
for name, value in (verdict[0].get("env") or {}).items():
    read = re.fullmatch(r"\$\{\{\s*steps\.classes\.outputs\.([A-Za-z0-9_]+)\s*\}\}", str(value).strip())
    if read:
        value = classes.get(read.group(1), "")
        print(f"{name}={value}")
' "$ci" "$ci_classes")
# ci-ok's needs:, read off ci.yaml once, as a JSON array.
ci_ok_needs=$(python3 -c '
import json, sys, yaml
print(json.dumps(yaml.safe_load(open(sys.argv[1]))["jobs"]["ci-ok"]["needs"]))
' "$ci")
# verdict_event <event> <outputs JSON>: the EVENT ci.yaml's verdict step hands ci-ok.sh on a run of
# that event whose changes job wrote those outputs, its expression read off ci.yaml and
# evaluated as the runner evaluates it (ci_router_outputs.py --verdict-event): pull_request where
# the run selects as a pull request, the event's own name otherwise.
verdict_event() {
  "$script_dir/ci_router_outputs.py" "$ci" --event "$1" --changes-outputs "$2" --verdict-event
}
# The stand-in GitHub of the verdict runs: the head carries no check run, so a failure is read as
# a failure and never as a runner shutdown (runner-shutdown.sh), and any other call is refused.
mkdir "$work/verdict-bin"
cat > "$work/verdict-bin/gh" <<'GH'
#!/usr/bin/env bash
case "$*" in
  *"/commits/abc123/check-runs"*) ;;
  *) echo "unexpected gh $*" >&2; exit 2 ;;
esac
GH
chmod +x "$work/verdict-bin/gh"
# image_verdict <EVENT> <outputs JSON> <image result> [job]: ci-ok.sh run as ci.yaml's verdict
# step runs it with that EVENT (verdict_event's for the run), over verdict_needs; sets verdict_out
# and verdict_status. The job defaults to worker-image.
image_verdict() {
  local needs_json
  needs_json=$(verdict_needs "$2" "$3" "${4:-worker-image}")
  : > "$work/verdict-summary"
  set +e
  verdict_out=$(env "${verdict_env[@]}" PATH="$work/verdict-bin:$PATH" NEEDS="$needs_json" \
    EVENT="$1" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GH_RETRY_SECONDS=0 \
    HEAD_SHA=abc123 GITHUB_STEP_SUMMARY="$work/verdict-summary" "$script_dir/ci-ok.sh" 2>&1)
  verdict_status=$?
  set -e
}

echo "case: on a merge group, worker-image's build and report step run, and its Bazel steps where the answer lists its unit"
check "on a merge group, worker-image's build runs and its attest does not" \
  "$(is "$(jobs_of "$ci" worker-image --event merge_group | tr '\n' ' ')" "build=true attest=false ")"
check "  its report step runs" \
  "$(is "$(running "$(steps_of "$ci" worker-image --event merge_group)" | grep -c '^Report ci-ok when this job decides a merge-group run$' || true)" 1)"
image_unit='bazel_units={"worker-image": {"worker-image": [1]}}'
check "  and its Bazel steps run where the answer lists its unit, and on no other" \
  "$(is "$(running "$(steps_of "$ci" worker-image --event merge_group --verdict "$image_unit")" | grep -c -e '^Set up Bazel$' -e '^Build the image target with Bazel$' || true)/$(running "$(steps_of "$ci" worker-image --event merge_group)" | grep -c -e '^Set up Bazel$' -e '^Build the image target with Bazel$' || true)" 2/0)"

echo "case: worker-image needs changes alone, and no job but ci-ok needs it"
# The image job stands beside the suites: it waits for nothing but changes, and no work job waits
# for it, so the build adds nothing to the time before the verdict but its own.
needs_facts=$(python3 -c '
import sys, yaml
jobs = yaml.safe_load(open(sys.argv[1]))["jobs"]
def needs(job):
    value = (jobs[job] or {}).get("needs") or []
    return [value] if isinstance(value, str) else [str(need) for need in value]
print(" ".join(needs("worker-image")) + "|" + " ".join(sorted(job for job in jobs if "worker-image" in needs(job))))
' "$ci")
check "worker-image needs changes alone" "$(is "${needs_facts%%|*}" changes)"
check "no job but ci-ok needs worker-image" "$(is "${needs_facts#*|}" ci-ok)"

echo "case: the worker-image job runs on a merge group whose change reaches its target, and ci-ok holds it there alone"
# <event>|<ref, or - for the event's own>|<an input, or ->|<the tool's answer for worker_image, or -
# where every job is selected>|<worker_image's output>|<whether the job's if: runs it>|<the results
# of worker-image ci-ok must fail, beside the one the if: gives>
image_rows=(
  "merge_group|-|-|true|true|true|skipped failure"
  "merge_group|-|-|false|false|false|"
  "pull_request|-|-|true|true|false|"
  "pull_request|-|-|false|false|false|"
  "pull_request_review|-|-|true|true|false|"
  "schedule|-|-|-|true|false|"
  "workflow_dispatch|refs/heads/main|-|-|true|false|"
  "workflow_dispatch|refs/heads/feature|-|true|true|false|"
  "workflow_dispatch|refs/heads/feature|as-pull-request-labels=[]|true|true|false|"
)
# The EVENT of the row that names as-pull-request-labels, which the check after the rows reads.
as_pr_event=
for row in "${image_rows[@]}"; do
  IFS='|' read -r event ref input row_answer want_output want_runs fails <<<"$row"
  args=(--event "$event" --verdicts false)
  label=$event
  if [ "$ref" != - ]; then
    args+=(--ref "$ref")
    label+=" of $ref"
  fi
  if [ "$input" != - ]; then
    args+=(--input "$input")
    label+=" naming $input"
  fi
  if [ "$row_answer" != - ]; then
    args+=(--verdict "worker_image=$row_answer")
    label+=" (the tool's answer $row_answer)"
  else
    label+=", every job selected"
  fi
  got=$("$script_dir/ci_router_outputs.py" "$ci" "${args[@]}")
  got_json=$(outputs_json "$got")
  check "$label: worker_image's output is $want_output" "$(is "$(value "$got" worker_image)" "$want_output")"
  image_runs=$(value "$("$script_dir/ci_router_outputs.py" "$ci" "${args[@]}" --ci-jobs)" worker-image)
  check "$label: the job's if: $([ "$want_runs" = true ] && echo runs it || echo skips it)" \
    "$(is "$image_runs" "$want_runs")"
  row_event=$(verdict_event "$event" "$got_json")
  [ "$input" = - ] || as_pr_event=$row_event
  image_result=skipped
  [ "$image_runs" != true ] || image_result=success
  image_verdict "$row_event" "$got_json" "$image_result"
  check "$label: ci-ok passes with worker-image $image_result" "$(is "$verdict_status" 0)"
  check "$label:   with no ::error:: line" "$(is "$(contains "$verdict_out" '^::error::')" false)"
  check "$label:   and no job named as not run at this head" "$(is "$(contains "$verdict_out" 'not run at this head')" false)"
  read -r -a fail_results <<<"$fails"
  for image_result in "${fail_results[@]}"; do
    image_verdict "$row_event" "$got_json" "$image_result"
    check "$label: ci-ok fails with worker-image $image_result" "$(is "$verdict_status" 1)"
    check "$label:   its ::error:: naming worker-image $image_result, which changes selected" \
      "$(contains "$verdict_out" "^::error::worker-image ended $image_result, but changes selected it")"
    check "$label:   and no ::error:: line naming another job beside worker-image $image_result" \
      "$(is "$(grep '^::error::' <<<"$verdict_out" | grep -vc '^::error::worker-image ' || true)" 0)"
  done
done
check "a dispatch naming as-pull-request-labels is handed EVENT pull_request" "$(is "$as_pr_event" pull_request)"

echo "case: the worker-image job does not run on a merge group's second attempt"
# A re-run attempt hands the job changes' outputs again, so the job's run_attempt term alone holds
# it back there; the first attempt above runs it.
check "a second attempt of a merge group whose change reaches the image's target skips it" \
  "$(is "$(value "$("$script_dir/ci_router_outputs.py" "$ci" --event merge_group --verdicts false \
    --verdict worker_image=true --run-attempt 2 --ci-jobs)" worker-image)" false)"

echo "case: native CI image jobs run whole on admitted events and ci-ok requires their success"
native_image_jobs=(browser-image pgvector-textsearch-image)
for failed in false true; do
  args=(--event merge_group --verdicts false --verdict "selector_failed=$failed")
  got=$(outputs "${args[@]}")
  native_jobs=$(outputs "${args[@]}" --ci-jobs)
  check "selector_failed=$failed: no graph unit is selected" "$(is "$(value "$got" bazel_units)" "{}")"
  check "  both native image policy outputs are true" \
    "$(is "$(value "$got" browser_image)/$(value "$got" pgvector_textsearch_image)" "true/true")"
  for job in "${native_image_jobs[@]}"; do
    check "  $job still runs" "$(is "$(value "$native_jobs" "$job")" true)"
  done
done
got_json=$(outputs_json "$(outputs --event merge_group --verdicts false)")
for job in "${native_image_jobs[@]}"; do
  image_verdict merge_group "$got_json" success "$job"
  check "$job: ci-ok passes with no graph unit and a successful native job" "$(is "$verdict_status" 0)"
  for result in skipped failure cancelled; do
    image_verdict merge_group "$got_json" "$result" "$job"
    check "$job: ci-ok fails with the native job $result" "$(is "$verdict_status" 1)"
  done
done

echo "case: complete native fallbacks are admitted independently of graph reach"
for output in "${native_outputs[@]}"; do
  job=$(jq -r --arg output "$output" 'to_entries[] | select(.value == $output) | .key' <<<"$selected_by")
  for reach in false true; do
    got=$(outputs --event merge_group --verdicts "$reach")
    check "$job runs on a merge group with graph answer $reach" \
      "$(is "$(value "$(outputs --event merge_group --verdicts "$reach" --ci-jobs)" "$job")" true)"
    check "$output preserves native admission" "$(is "$(value "$got" "$output")" true)"
  done
  got_json=$(outputs_json "$(outputs --event merge_group --verdicts false)")
  image_verdict merge_group "$got_json" success "$job"
  check "$job: success satisfies ci-ok without any graph unit" "$(is "$verdict_status" 0)"
  for result in skipped failure cancelled absent; do
    image_verdict merge_group "$got_json" "$result" "$job"
    check "$job: $result cannot satisfy ci-ok" "$(is "$verdict_status" 1)"
  done
  got=$(outputs --event pull_request --verdicts false)
  check "$job retains the unlabelled PR hold" "$(is "$(value "$got" "$output")" false)"
  image_verdict pull_request "$(outputs_json "$got")" skipped "$job"
  check "$job's policy-held skip is accepted" "$(is "$verdict_status" 0)"
  got=$(outputs --event pull_request --verdicts false --label "lane:$output")
  check "$job's lane label admits the native suite with no reached target" \
    "$(is "$(value "$got" "$output")" true)"
  statement_of "$ci_yaml" pull_request --verdicts false --label "lane:$output"
  check "$job's statement retains the real native reason" \
    "$(contains "$said" "^$job: runs on this head: it runs the complete native suite independently of graph reach,")"
  check "the statement succeeds" "$(is "$said_status" 0)"
done

echo "case: native ask-card keeps the PR lane's event policy without its graph gate"
check "an unrelated PR starts the caller" \
  "$(is "$(value "$(outputs --event pull_request --verdicts false --ci-jobs)" dispatch-browser-pr)" true)"
check "a merge group does not start the PR-only caller" \
  "$(is "$(value "$(outputs --event merge_group --verdicts false --ci-jobs)" dispatch-browser-pr)" false)"
check "the native ask-card job runs on that PR" \
  "$(is "$(value "$(jobs_of "$ci" dispatch-browser-pr --event pull_request --verdicts false)" ask-card)" true)"
got_json=$(outputs_json "$(outputs --event pull_request --verdicts false)")
for result in skipped failure cancelled absent; do
  image_verdict pull_request "$got_json" "$result" dispatch-browser-pr
  check "the required native caller cannot be $result" "$(is "$verdict_status" 1)"
done
image_verdict merge_group "$(outputs_json "$(outputs --event merge_group --verdicts false)")" skipped dispatch-browser-pr
check "ci-ok accepts its non-PR event skip" "$(is "$verdict_status" 0)"

echo "case: formal-models-deep four-mode truth table (daily, weekly 7 0 * * 1, dispatch, dispatch+shards) and weekly schedule controls"
daily_parts='["plan-workflow-setups-approved","plan-workflow-corpus-INFRA-4681-normal-approved","plan-workflow-corpus-INFRA-3193-normal-approved","plan-workflow-corpus-INFRA-3585-normal-approved","plan-workflow-simulator-approved"]'
weekly_parts='["plan-workflow-equal-shard-approved-0","plan-workflow-equal-corpus-INFRA-1232-normal-approved"]'
all_parts='["plan-workflow-setups-approved","plan-workflow-corpus-INFRA-4681-normal-approved","plan-workflow-corpus-INFRA-3193-normal-approved","plan-workflow-corpus-INFRA-3585-normal-approved","plan-workflow-simulator-approved","plan-workflow-equal-shard-approved-0","plan-workflow-equal-corpus-INFRA-1232-normal-approved"]'

# Daily schedule (default and explicit 37 16 * * *): every ordinary job, fixture/airlock + 5 daily plan-workflow parts, NO shards.
for sched_args in "" "--schedule|37 16 * * *"; do
  args=(--event schedule)
  if [ -n "$sched_args" ]; then
    args+=(--schedule "${sched_args#*|}")
  fi
  daily_out=$(outputs "${args[@]}" --verdicts false)
  check "daily (${sched_args:-default}): every ordinary output is true" "$(is "$(off_of "$daily_out")" "")"
  daily_ci=$(outputs "${args[@]}" --verdicts false --ci-jobs)
  check "daily (${sched_args:-default}): formal-models-deep, lint, priority-conflicts, pr-title, private-names and ci-ok all run" \
    "$(is "$(value "$daily_ci" formal-models-deep)/$(value "$daily_ci" lint)/$(value "$daily_ci" priority-conflicts)/$(value "$daily_ci" pr-title)/$(value "$daily_ci" private-names)/$(value "$daily_ci" ci-ok)" "true/true/true/true/true/true")"
  daily_models=$(jobs_of "$ci" formal-models-deep "${args[@]}" --verdicts false)
  check "daily (${sched_args:-default}): fixture/airlock and compile+tlc run, shards skipped" \
    "$(is "$(value "$daily_models" formal-models-deep)/$(value "$daily_models" plan-workflow-compile)/$(value "$daily_models" plan-workflow-tlc)/$(value "$daily_models" plan-workflow-shards-0)/$(value "$daily_models" plan-workflow-shards-256)" "true/true/true/false/false")"
  check "daily (${sched_args:-default}): plan-workflow-tlc runs exactly the 5 daily parts (no equality)" \
    "$(is "$(value "$daily_models" plan-workflow-tlc.matrix.part)" "$daily_parts")"
done

# The weekly run (7 0 * * 1) starts the changes job and formal-models-deep alone: plan-workflow's compile, its two
# equality parts and both shard jobs. No other job starts where the answer step answers false, answers true or
# fails, or where the changes job fails.
weekly_args=(--event schedule --schedule "7 0 * * 1")
weekly_out=$(outputs "${weekly_args[@]}" --verdicts false)
check "weekly: selects no ordinary output and no native fallback" "$(is "$(on_of "$weekly_out")" "")"
check "weekly: ref_is_main is true" "$(is "$(value "$weekly_out" ref_is_main)" true)"
check "weekly: skips the Bazel query step even if plan says query" \
  "$(is "$(step_runs "$ci" "$query_step" "${weekly_args[@]}" --step-outputs plan="$work/plan-query.out")" skipped)"
check "weekly: skips the slow-suite statement step" \
  "$(is "$(step_runs "$ci" "$statement" "${weekly_args[@]}")" skipped)"
for scenario in "verdicts-false|--verdicts|false" \
  "verdicts-true|--verdicts|true" \
  "selector-failed|--verdicts|true|--verdict|selector_failed=true"; do
  IFS='|' read -r label a1 a2 a3 a4 <<<"$scenario"
  sargs=("${weekly_args[@]}" "$a1" "$a2")
  [ -z "${a3:-}" ] || sargs+=("$a3" "$a4")
  started_jobs=$(outputs "${sargs[@]}" --ci-jobs | sed -n 's/=true$//p' | sort | tr '\n' ' ')
  check "weekly ($label): only changes and formal-models-deep execute" \
    "$(is "$started_jobs" "changes formal-models-deep ")"
done
weekly_fail_jobs=$(outputs "${weekly_args[@]}" --verdicts true --changes-result failure --ci-jobs | sed -n 's/=true$//p' | sort | tr '\n' ' ')
check "weekly (changes failure): only changes executes; no fail-open, always-run, or required-check job runs" \
  "$(is "$weekly_fail_jobs" "changes ")"
weekly_models=$(jobs_of "$ci" formal-models-deep "${weekly_args[@]}" --verdicts false)
check "weekly: skips fixture/airlock and runs compile, tlc and both shard jobs" \
  "$(is "$(value "$weekly_models" formal-models-deep)/$(value "$weekly_models" plan-workflow-compile)/$(value "$weekly_models" plan-workflow-tlc)/$(value "$weekly_models" plan-workflow-shards-0)/$(value "$weekly_models" plan-workflow-shards-256)" "false/true/true/true/true")"
check "weekly: plan-workflow-tlc runs exactly the 2 equality parts (no setups/corpus/simulator)" \
  "$(is "$(value "$weekly_models" plan-workflow-tlc.matrix.part)" "$weekly_parts")"

# Deep dispatch default (formal-models-shards=false): 7 plan-workflow-tlc parts, NO shards; honors formal-models-models.
disp_models=$(jobs_of "$ci" formal-models-deep --event workflow_dispatch --ref refs/heads/feature --input formal-models-deep=true --verdicts false)
check "deep dispatch default (all models): fixture/airlock and compile+tlc run, shards skipped" \
  "$(is "$(value "$disp_models" formal-models-deep)/$(value "$disp_models" plan-workflow-compile)/$(value "$disp_models" plan-workflow-tlc)/$(value "$disp_models" plan-workflow-shards-0)/$(value "$disp_models" plan-workflow-shards-256)" "true/true/true/false/false")"
check "deep dispatch default: plan-workflow-tlc runs all 7 parts (5 daily + 2 equality)" \
  "$(is "$(value "$disp_models" plan-workflow-tlc.matrix.part)" "$all_parts")"
disp_pw=$(jobs_of "$ci" formal-models-deep --event workflow_dispatch --ref refs/heads/feature --input formal-models-deep=true --input formal-models-models=plan-workflow --verdicts false)
check "deep dispatch default (models=plan-workflow): skips fixture/airlock, runs compile+tlc (7 parts), skips shards" \
  "$(is "$(value "$disp_pw" formal-models-deep)/$(value "$disp_pw" plan-workflow-compile)/$(value "$disp_pw" plan-workflow-tlc)/$(value "$disp_pw" plan-workflow-shards-0)/$(value "$disp_pw" plan-workflow-shards-256)" "false/true/true/false/false")"
disp_fix=$(jobs_of "$ci" formal-models-deep --event workflow_dispatch --ref refs/heads/feature --input formal-models-deep=true --input formal-models-models=fixture --verdicts false)
check "deep dispatch default (models=fixture): runs fixture/airlock only, skips plan-workflow jobs" \
  "$(is "$(value "$disp_fix" formal-models-deep)/$(value "$disp_fix" plan-workflow-compile)/$(value "$disp_fix" plan-workflow-tlc)/$(value "$disp_fix" plan-workflow-shards-0)/$(value "$disp_fix" plan-workflow-shards-256)" "true/false/false/false/false")"

# Deep dispatch with shards (formal-models-shards=true): 7 plan-workflow-tlc parts + BOTH shard jobs when plan-workflow is selected.
shards_models=$(jobs_of "$ci" formal-models-deep --event workflow_dispatch --ref refs/heads/feature --input formal-models-deep=true --input formal-models-shards=true --verdicts false)
check "deep dispatch+shards (all models): runs fixture/airlock, compile, tlc and both shard jobs" \
  "$(is "$(value "$shards_models" formal-models-deep)/$(value "$shards_models" plan-workflow-compile)/$(value "$shards_models" plan-workflow-tlc)/$(value "$shards_models" plan-workflow-shards-0)/$(value "$shards_models" plan-workflow-shards-256)" "true/true/true/true/true")"
check "deep dispatch+shards: plan-workflow-tlc runs all 7 parts" \
  "$(is "$(value "$shards_models" plan-workflow-tlc.matrix.part)" "$all_parts")"
shards_pw=$(jobs_of "$ci" formal-models-deep --event workflow_dispatch --ref refs/heads/feature --input formal-models-deep=true --input formal-models-shards=true --input formal-models-models=plan-workflow --verdicts false)
check "deep dispatch+shards (models=plan-workflow): skips fixture/airlock, runs compile+tlc+shards" \
  "$(is "$(value "$shards_pw" formal-models-deep)/$(value "$shards_pw" plan-workflow-compile)/$(value "$shards_pw" plan-workflow-tlc)/$(value "$shards_pw" plan-workflow-shards-0)/$(value "$shards_pw" plan-workflow-shards-256)" "false/true/true/true/true")"
shards_air=$(jobs_of "$ci" formal-models-deep --event workflow_dispatch --ref refs/heads/feature --input formal-models-deep=true --input formal-models-shards=true --input formal-models-models=airlock --verdicts false)
check "deep dispatch+shards (models=airlock): runs fixture/airlock only, skips compile/tlc/shards" \
  "$(is "$(value "$shards_air" formal-models-deep)/$(value "$shards_air" plan-workflow-compile)/$(value "$shards_air" plan-workflow-tlc)/$(value "$shards_air" plan-workflow-shards-0)/$(value "$shards_air" plan-workflow-shards-256)" "true/false/false/false/false")"

# Shard cardinality (512 legs, 0..511) and max-parallel sum <= 32, plus weekly schedule negative controls.
shard_budget() {
  python3 - "$1" <<'PY'
import sys, yaml
doc = yaml.safe_load(open(sys.argv[1]))
jobs = doc["jobs"]
ids, cap = [], 0
for name in ("plan-workflow-shards-0", "plan-workflow-shards-256"):
    strat = jobs[name]["strategy"]
    cap += int(strat["max-parallel"])
    m = strat["matrix"]
    for f in m["first"]:
        for x in m["x"]:
            for y in m["y"]:
                ids.append(int(f) + int(x) + int(y))
print(f"count={len(ids)} exact={ids == list(range(512))} cap={cap} within_32={cap <= 32}")
PY
}
check "shard matrices cover shards 0..511 (512 legs) with max-parallel sum 32 (<= 32)" \
  "$(is "$(shard_budget "$repo/.github/workflows/ci-job-models.yaml")" "count=512 exact=True cap=32 within_32=True")"
broken=$(copy_with "$work/daily-admits-shards" ci-job-models.yaml \
  "(inputs.deep-scope == 'weekly' || inputs.deep-scope == 'all')" \
  "(inputs.deep-scope == 'daily' || inputs.deep-scope == 'weekly' || inputs.deep-scope == 'all')")
broken_daily=$(jobs_of "$broken" formal-models-deep --event schedule --schedule "37 16 * * *" --verdicts false)
check "negative control: daily schedule admitting shards is caught" \
  "$(is "$(value "$broken_daily" plan-workflow-shards-0)/$(value "$broken_daily" plan-workflow-shards-256)" "true/true")"
broken=$(copy_with "$work/shards-over-32" ci-job-models.yaml \
  "max-parallel: &shard-parallel 16" \
  "max-parallel: &shard-parallel 17")
check "negative control: shard max-parallel sum > 32 is caught" \
  "$(is "$(shard_budget "${broken%/ci.yaml}/ci-job-models.yaml")" "count=512 exact=True cap=34 within_32=False")"

echo "case: compiled-family cache simulation (not an Actions cache run)"
status=0
cache_simulation=$(python3 -B - "$script_dir" "$work/compile-cache" <<'PY'
import os, re, subprocess, sys
from pathlib import Path
import yaml
sys.path.insert(0, sys.argv[1])
from ci_router_outputs import Evaluator, interpolate, runs

scripts = Path(sys.argv[1])
action = yaml.safe_load((scripts.parent / "actions/plan-workflow-compile/action.yml").read_text())
work = Path(sys.argv[2])
source = work / "source"
source.mkdir(parents=True)
inputs = [
    "tests/models/plan-workflow/family_data.qnt",
    "tests/models/plan-workflow/workflow.qnt",
    "tests/models/plan-workflow/faults/nested/fault.qnt",
    ".github/ci-tools.yaml",
    ".github/actions/install-model-tools/action.yml",
    ".github/actions/install-model-tools/install.sh",
    ".github/actions/install-model-tools/compiler.patch",
    ".github/actions/install-model-tools/patched-files.sha256",
    ".github/actions/install-model-tools/package-lock.json",
    ".github/actions/plan-workflow-compile/action.yml",
    ".github/scripts/ci-tools.sh",
    ".github/scripts/quint-check.sh",
    ".github/scripts/start-apalache-server.sh",
    ".github/workflows/ci-job-models.yaml",
]
for name in inputs:
    path = source / name
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text("input\n")
server = source / ".github/scripts/start-apalache-server.sh"
server.write_text('#!/bin/bash\nprintf "server\\n" >> "$RUNNER_TEMP/calls"\n')
compiler = source / ".github/scripts/quint-check.sh"
compiler.write_text('''#!/bin/bash
set -euo pipefail
printf "compile\\n" >> "$RUNNER_TEMP/calls"
mkdir -p "$(dirname "$3")"
printf '%s\\n' '---- MODULE family_data ----' '====' > "$3"
(cd "$(dirname "$3")" && sha256sum family_data.tla > family_data.tla.sha256)
''')
server.chmod(0o755)
compiler.chmod(0o755)

def simulate(event, main, cache, arch="ARM64"):
    import tempfile
    directory = Path(tempfile.mkdtemp(dir=work))
    context = {"github": {"event_name": event, "ref": "refs/heads/main" if main else "refs/heads/feature"},
               "runner": {"temp": str(directory), "os": "Linux", "arch": arch}, "steps": {}}
    evaluator = Evaluator(context)
    # Runner values are native action context, outside the router evaluator's modelled contexts.
    def render(value):
        for name, actual in context["runner"].items():
            value = re.sub(r"\$\{\{\s*runner\." + name + r"\s*\}\}", str(actual), str(value))
        return interpolate(value, evaluator)

    restored = saved = installed = 0
    key = ""
    for number, step in enumerate(action["runs"]["steps"]):
        sid = step.get("id", f"step{number}")
        context["steps"][sid] = {"outputs": {}}
        if not runs(step, evaluator, sid):
            continue
        outputs = context["steps"][sid]["outputs"]
        used = step.get("uses", "").split("@")[0]
        if used.startswith("actions/cache/"):
            key = render(step["with"]["key"])
            target = Path(render(step["with"]["path"]))
            if used.endswith("/restore"):
                restored += 1
                outputs["cache-hit"] = str(key in cache).lower()
                if key in cache:
                    target.mkdir(parents=True)
                    for name, data in cache[key].items():
                        (target / name).write_bytes(data)
            else:
                saved += 1
                cache.setdefault(key, {p.name: p.read_bytes() for p in target.iterdir()})
            continue
        if used:
            assert used == "./.github/actions/install-model-tools", used
            installed += 1
            continue
        output = directory / "output"
        output.write_text("")
        env = {**os.environ, "RUNNER_TEMP": str(directory), "GITHUB_WORKSPACE": str(source),
               "GITHUB_OUTPUT": str(output)}
        env.update({name: str(render(value)) for name, value in step.get("env", {}).items()})
        done = subprocess.run(["bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", step["run"]],
                              cwd=source / step.get("working-directory", ""), env=env,
                              text=True, capture_output=True)
        if done.returncode:
            return {"status": done.returncode, "error": done.stdout + done.stderr,
                    "restored": restored, "saved": saved, "outputs": outputs, "key": key}
        outputs.update(line.split("=", 1) for line in output.read_text().splitlines())
    calls = (directory / "calls").read_text().splitlines() if (directory / "calls").exists() else []
    sha = interpolate(action["outputs"]["sha256"]["value"], evaluator)
    assert re.fullmatch("[0-9a-f]{64}", sha), sha
    return {"status": 0, "restored": restored, "saved": saved, "installed": installed,
            "compiles": calls.count("compile"), "sha": sha, "key": key}

cache = {}
miss = simulate("workflow_dispatch", True, cache)
assert (miss["status"], miss["restored"], miss["compiles"], miss["saved"]) == (0, 1, 1, 1), miss
hit = simulate("workflow_dispatch", False, cache)
assert (hit["status"], hit["restored"], hit["compiles"], hit["installed"], hit["saved"]) == (0, 1, 0, 0, 0), hit
assert hit["sha"] == miss["sha"]
print("simulation: dispatch miss compiles and saves; dispatch hit verifies and publishes the same SHA-256")
for schedule in ("daily", "weekly"):
    result = simulate("schedule", True, cache)
    assert (result["status"], result["restored"], result["compiles"], result["saved"]) == (0, 0, 1, 1), result
    print(f"simulation: {schedule} schedule compiles with zero cache reads")
branch_cache = {}
branch = simulate("workflow_dispatch", False, branch_cache)
assert branch["compiles"] == 1 and branch["saved"] == 1, branch
next_head = simulate("workflow_dispatch", False, branch_cache)
assert next_head["compiles"] == 0 and next_head["saved"] == 0 and next_head["sha"] == branch["sha"], next_head
print("simulation: a branch dispatch miss seeds the same branch's later head without caching a verdict")
for event in ("pull_request", "merge_group"):
    result = simulate(event, False, {})
    assert result["saved"] == 0, result
print("simulation: pull-request and merge-group events never save")
for name in inputs:
    path = source / name
    original = path.read_bytes()
    path.write_bytes(original + b"\n# changed input\n")
    result = simulate("workflow_dispatch", False, dict(cache))
    path.write_bytes(original)
    assert result["status"] == 0 and result["compiles"] == 1 and result["key"] != hit["key"], (name, result)
for name in ("tests/models/plan-workflow/new.qnt", "tests/models/plan-workflow/faults/nested/new.qnt",
             ".github/actions/install-model-tools/new-pin"):
    path = source / name
    path.write_text("new input\n")
    result = simulate("workflow_dispatch", False, dict(cache))
    path.unlink()
    assert result["status"] == 0 and result["compiles"] == 1 and result["key"] != hit["key"], (name, result)
path = source / "tests/models/plan-workflow/workflow.qnt"
renamed = path.with_name("renamed.qnt")
path.rename(renamed)
result = simulate("workflow_dispatch", False, dict(cache))
renamed.rename(path)
assert result["compiles"] == 1 and result["key"] != hit["key"], result
other_arch = simulate("workflow_dispatch", False, cache, arch="X64")
assert other_arch["compiles"] == 1 and other_arch["key"] != hit["key"], other_arch
print("simulation: every required input, new recursive inputs, renamed inputs and runner architecture invalidate the key")
for fault in ("missing-module", "missing-sidecar", "bad-sidecar", "corrupt-module"):
    broken = {name: data for name, data in cache[hit["key"]].items()}
    if fault == "missing-module":
        del broken["family_data.tla"]
    elif fault == "missing-sidecar":
        del broken["family_data.tla.sha256"]
    elif fault == "bad-sidecar":
        broken["family_data.tla.sha256"] = b"not a digest\n"
    else:
        broken["family_data.tla"] += b"corrupt\n"
    result = simulate("workflow_dispatch", True, {hit["key"]: broken})
    assert result["status"] != 0 and result["saved"] == 0 and "sha256" not in result["outputs"], result
    assert "::error::" in result["error"], result
    print(f"simulation: {fault} fails clearly, publishes no SHA-256 and saves nothing")
PY
) || status=$?
printf '%s\n' "$cache_simulation"
check "compiled-family cache simulation passes hit, miss, schedule, key-change and refusal cases" "$(is "$status" 0)"

summary "ci.yaml's changes outputs turn on what the lane labels and a dispatch's ref name over the tool's answer, a dispatch naming as-pull-request-labels selects as that pull request and runs no slow suite the plain dispatch would not, the statement step says what decided each slow suite, the plan is measured against each diff's base, no Bazel step runs on a run that selects every job, the cancel key cancels only a branch's older dispatch, the two step gates run their steps, the fail-open jobs' sub-jobs run on every leg when changes did not succeed, and the worker-image job runs on a merge group whose change reaches its target alone"
