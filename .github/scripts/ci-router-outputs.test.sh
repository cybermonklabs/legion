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
# every other ordinary event skips it, and ci-ok passes. One case holds that the job's if:
# skips it on that merge group's second attempt, and one
# reads ci.yaml for the job's needs: changes alone, and no job but ci-ok needing it.
#
# Browser preview and both CI image jobs read the existing graph answer. Unrelated changes skip
# them, reached work retains its producers, and ci-ok refuses any selected caller that did not
# succeed.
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
# Complete-value readers need the producer's record order, before scalar comparisons sort it.
raw_outputs() { "$script_dir/ci_router_outputs.py" "$repo/.github/workflows/ci.yaml" "$@"; }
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
check "the preview lane also needs a reached target" "$(is "$(value "$got" dispatch_browser_pr)" false)"

echo "case: an answer for an output the select step does not write is refused"
for name in no_such_output test; do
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

# copy_with <dir> <file> <text> <replacement> [<text> <replacement>]...: a copy of ci.yaml and
# the called workflows these cases evaluate, with each pair replaced in the named file.
# It echoes the copied ci.yaml. Each text must occur exactly once and change the file, so a
# mutation that no longer applies stops the harness instead of testing an unchanged copy.
copy_with() {
  local dir=$1 file=$2
  shift 2
  mkdir -p "$dir/.github/workflows"
  cp "$repo/.github/workflows/ci.yaml" "$repo/.github/workflows/ci-job-lint.yaml" \
    "$repo/.github/workflows/ci-job-dispatch-two-builds.yaml" "$repo/.github/workflows/ci-job-daemon-go.yaml" \
    "$repo/.github/workflows/ci-job-text-checks.yaml" "$repo/.github/workflows/dispatch-browser.yaml" \
    "$dir/.github/workflows/"
  if [ ! -f "$dir/.github/workflows/$file" ]; then
    echo "copy_with: $file is not one of the copied workflows, so there is nothing to change" >&2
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
# (--step-env), and hold every line to the output it is about, on a pull request with no label,
# with one lane label and with full-ci, a merge group, and an answer that reached nothing.
# Each case but one runs the script once through statement_of, which keeps its exit status and
# stderr; the unreadable-labels case runs it directly, since no evaluated env can hand it bad JSON.
# lines_hold reports non-zero exits and every ::error:: line.
# The answer file a case hands the script is in the shape bazel/bazel-select.sh writes
# (answer.json, whose writer bazel-select.test.sh holds): one that runs no job whole by default,
# one that runs every job whole, and, in the refusal cases, a file no answer step writes.
statement='Say what decided each slow suite on this run'
# The scripts a copied tree runs lane-verdicts.py with: it, every module of this directory it
# imports, directly or through another, and the jq program ci_ok_classes.py runs.
verdicts_modules=(lane-verdicts.py ci_ok_classes.py ci-ok-classes.jq ci_router_outputs.py)
printf '{"mode": "query", "whole": {}}\n' > "$work/answer-reached.json"
answer=$work/answer-reached.json
# statement_of <workflow> <event> [--answer-file <file>] <argument>...: lane-verdicts.py run once
# over the env that workflow's statement step is handed. The consumer gets <file> as ANSWER_FILE
# ($answer by default). Sets said, said_status and said_err; said_by distinguishes an input
# evaluation failure from the consumer's own exit.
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
printf 'mode=query\nquery=true\n' > "$work/plan-query.out"
old=1111111111111111111111111111111111111111
native_baseline=$(outputs --event merge_group --verdicts false)
selecting() { grep -E '^[a-z0-9_]+=' <<<"$1" | grep -Ev '^(bazel_units|selector_failed|refusal|same_head_run|ref_is_main|pull_request|base)=' || true; }
mapfile -t names < <(python3 -c '
import re, sys, yaml
outputs = yaml.safe_load(open(sys.argv[1]))["jobs"]["changes"]["outputs"]
print("\n".join(sorted({n for v in outputs.values() for n in re.findall(r"steps\.select\.outputs\.([A-Za-z0-9_-]+)", str(v))
    if n not in {"bazel_units", "selector_failed", "refusal", "test", "envoy_go", "envoy_go_race_docs", "browser_image", "pgvector_textsearch_image", "dispatch_browser_pr"}})))' "$ci")

echo "case: the answer step is told how each step it reads ended"
got=$("$script_dir/ci_router_outputs.py" "$ci" --event merge_group --step-outputs plan="$work/plan-query.out" \
  --step-env "Answer which jobs and units run, and on which targets")
check "on a merge group the plan queries: every step it reads ran" \
  "$(is "$got" '{"OUTCOMES": "plan=success setup=success affected=success"}')"
got=$("$script_dir/ci_router_outputs.py" "$ci" --event schedule \
  --step-env "Answer which jobs and units run, and on which targets")
check "on a scheduled run: the plan ran and every Bazel step was skipped" \
  "$(is "$got" '{"OUTCOMES": "plan=success setup=skipped affected=skipped"}')"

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
check "a merge group: main's commit under it, which the base step finds, not the event's base_sha, the head of the group ahead" \
  "$(is "$(plan_base_of "$ci" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "base=$merge_base")"
check "a pull request: the first parent the base step finds, not the event's own base" \
  "$(is "$(plan_base_of "$ci" --event pull_request --base "$merge_base" --pull-base "$event_base")" "base=$merge_base")"
check "an approval's run (pull_request_review, large-pr-lanes.yaml's call): the same first parent" \
  "$(is "$(plan_base_of "$ci" --event pull_request_review --base "$merge_base" --pull-base "$event_base")" "base=$merge_base")"
check "a dispatch of main: none, since it selects every job" \
  "$(is "$(plan_base_of "$ci" --event workflow_dispatch --ref refs/heads/main --base "$merge_base")" "base=")"


# concurrency_of <workflow> <argument>...: the run's concurrency group and cancel-in-progress.
concurrency_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --concurrency "$@" | tr '\n' ' '
}
echo "case: a scheduled run is a group of its own, keyed on its run id, and is never cancelled"
check "a scheduled run keys on its run id" \
  "$(is "$(concurrency_of "$ci" --event schedule --sha "$old" --run-id 46000000001)" "group=ci-schedule-46000000001 cancel-in-progress=false ")"
check "  so a second scheduled run at the same commit is another group" \
  "$(is "$(concurrency_of "$ci" --event schedule --sha "$old" --run-id 46000000002)" "group=ci-schedule-46000000002 cancel-in-progress=false ")"


echo "case: a cancel key without the schedule arm fails the scheduled-run case"
broken=$(copy_with "$work/no-schedule-key" ci.yaml "github.event_name == 'schedule' && format('schedule-{0}', github.run_id) || " "")
check "a scheduled run then keys on its commit, the group a dispatch of main at that commit joins" \
  "$(is "$(concurrency_of "$broken" --event schedule --sha "$old" --run-id 46000000001)" "group=ci-$old cancel-in-progress=false ")"

echo "case: a plan step handed no merge base fails the branch, pull-request and merge-group cases"
# The copy is a plan step that reads the merge group event's own base_sha and no step's commit.
broken=$(copy_with "$work/no-merge-base" ci.yaml \
  'BASE: ${{ steps.base.outputs.sha }}' \
  'BASE: ${{ github.event.merge_group.base_sha }}')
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

echo "case: a plan step that reads the pull request event's base fails the pull-request case"
broken=$(copy_with "$work/event-base" ci.yaml \
  'BASE: ${{ steps.base.outputs.sha }}' \
  'BASE: ${{ github.event.pull_request.base.sha || steps.base.outputs.sha }}')
check "a pull request then hands the plan the event's older base" \
  "$(is "$(plan_base_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "base=$event_base")"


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
two=$(steps_of "$ci" dispatch-two-builds --event merge_group --verdicts false --verdict dispatch_two_builds=true --verdict dispatch_two_builds_go=true)
check "dispatch_two_builds_go true: the two-build job's Go test step runs" \
  "$(is "$(running "$two" | grep -c '^Two-build tests of the Dispatch server$' || true)" 1)"
check "dispatch_two_builds_go false: it does not" \
  "$(is "$(running "$(steps_of "$ci" dispatch-two-builds --event merge_group --verdicts false --verdict dispatch_two_builds=true)" | grep -c '^Two-build tests of the Dispatch server$' || true)" 0)"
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


# The worker-image job across events and the tool's answers, through the job's own if: and ci-ok's
# verdict.
# outputs_json <workflow> <raw outputs text>: the complete strings that
# toJSON(needs.changes.outputs) carries, framed by that workflow's declared output names.
outputs_json() {
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 -c '
import json, sys
from ci_router_outputs_test_lib import declared_outputs, read_outputs
print(json.dumps(read_outputs(sys.argv[2], declared_outputs(sys.argv[1]))))
' "$1" "$2"
}

echo "case: the changes-output reader retains complete raw records and their declared order"
reader_units=$'{\n  "worker-image": {\n    "worker-image": [1]\n  }\n}'
reader_raw=$(raw_outputs --event merge_group --ref refs/heads/gh-read-reader-fixture \
  --base 3333333333333333333333333333333333333333 \
  --verdicts false --verdict "bazel_units=$reader_units")
reader_rows=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" \
  python3 "$script_dir/ci_router_outputs_test_lib.py" reader "$ci" "$reader_raw")
while IFS=$'\t' read -r description result; do
  check "$description" "$result"
done <<<"$reader_rows"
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
# verdict_for_needs <EVENT> <NEEDS JSON>: the verdict step's real environment and command, with
# its outputs retained for assertions. image_verdict supplies the usual one-job result fixture.
verdict_for_needs() {
  : > "$work/verdict-summary"
  set +e
  verdict_out=$(env "${verdict_env[@]}" PATH="$work/verdict-bin:$PATH" NEEDS="$2" \
    EVENT="$1" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GH_RETRY_SECONDS=0 \
    HEAD_SHA=abc123 GITHUB_STEP_SUMMARY="$work/verdict-summary" "$script_dir/ci-ok.sh" 2>&1)
  verdict_status=$?
  set -e
}
image_verdict() {
  verdict_for_needs "$1" "$(verdict_needs "$2" "$3" "${4:-worker-image}")"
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
)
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
  got_json=$(outputs_json "$ci" "$got")
  check "$label: worker_image's output is $want_output" "$(is "$(value "$got" worker_image)" "$want_output")"
  image_runs=$(value "$("$script_dir/ci_router_outputs.py" "$ci" "${args[@]}" --ci-jobs)" worker-image)
  check "$label: the job's if: $([ "$want_runs" = true ] && echo runs it || echo skips it)" \
    "$(is "$image_runs" "$want_runs")"
  row_event=$(verdict_event "$event" "$got_json")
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

echo "case: the worker-image job does not run on a merge group's second attempt"
# A re-run attempt hands the job changes' outputs again, so the job's run_attempt term alone holds
# it back there; the first attempt above runs it.
check "a second attempt of a merge group whose change reaches the image's target skips it" \
  "$(is "$(value "$("$script_dir/ci_router_outputs.py" "$ci" --event merge_group --verdicts false \
    --verdict worker_image=true --run-attempt 2 --ci-jobs)" worker-image)" false)"

echo "case: unrelated changes skip browser preview and both image callers without failing ci-ok"
graph_jobs=(dispatch-browser-pr browser-image pgvector-textsearch-image)
graph_jobs_json=$(printf '%s\n' "${graph_jobs[@]}" | jq -R . | jq -sc .)
for event in pull_request merge_group; do
  args=(--event "$event" --verdicts false)
  got=$(raw_outputs "${args[@]}")
  callers=$(outputs "${args[@]}" --ci-jobs)
  for job in "${graph_jobs[@]}"; do
    check "$event: $job's graph output is false" "$(is "$(value "$got" "${job//-/_}")" false)"
    check "$event: $job's caller skips" "$(is "$(value "$callers" "$job")" false)"
  done
  got_json=$(outputs_json "$ci" "$got")
  skipped_needs=$(verdict_needs "$got_json" success | jq -c --argjson jobs "$graph_jobs_json" \
    'reduce $jobs[] as $job (. ; .[$job].result = "skipped")')
  verdict_for_needs "$event" "$skipped_needs"
  check "$event: ci-ok accepts all three unselected skips together" "$(is "$verdict_status" 0)"
  check "  no skipped caller is blamed" "$(is "$(contains "$verdict_out" '^::error::')" false)"

  failed_outputs=$(outputs_json "$ci" "$(raw_outputs "${args[@]}" --verdict typecheck=true)")
  failed_needs=$(jq -c --argjson outputs "$failed_outputs" \
    '.changes.outputs = $outputs | .typecheck.result = "failure"' <<<"$skipped_needs")
  verdict_for_needs "$event" "$failed_needs"
  check "$event: an unrelated selected failure still fails ci-ok" "$(is "$verdict_status" 1)"
  check "  typecheck is named, not any of the three unselected jobs" \
    "$(is "$(grep '^::error::' <<<"$verdict_out" | grep -vc '^::error::typecheck ' || true)" 0)"
  check "  typecheck's selected failure is reported" \
    "$(contains "$verdict_out" '^::error::typecheck ended failure, but changes selected it')"
done

echo "case: each reached browser or image caller alone is selected and must succeed"
for event in pull_request merge_group; do
  for job in "${graph_jobs[@]}"; do
    [ "$event/$job" != merge_group/dispatch-browser-pr ] || continue
    args=(--event "$event" --verdicts false --verdict "${job//-/_}=true")
    got=$(raw_outputs "${args[@]}")
    callers=$(outputs "${args[@]}" --ci-jobs)
    for other in "${graph_jobs[@]}"; do
      want=false
      [ "$other" != "$job" ] || want=true
      check "$event selecting $job: $other's output is $want" \
        "$(is "$(value "$got" "${other//-/_}")" "$want")"
      check "  its caller is $want" "$(is "$(value "$callers" "$other")" "$want")"
    done
    got_json=$(outputs_json "$ci" "$got")
    image_verdict "$event" "$got_json" success "$job"
    check "$event: selected $job succeeds" "$(is "$verdict_status" 0)"
    for result in skipped failure cancelled absent; do
      image_verdict "$event" "$got_json" "$result" "$job"
      check "$event: selected $job cannot be $result" "$(is "$verdict_status" 1)"
      error="ended $result, but changes selected it"
      [ "$result" != absent ] || error="is absent from NEEDS"
      check "  the error names $job $result" "$(contains "$verdict_out" "^::error::$job $error")"
      check "  no other job is blamed" \
        "$(is "$(grep '^::error::' <<<"$verdict_out" | grep -vc "^::error::$job " || true)" 0)"
    done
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
  got_json=$(outputs_json "$ci" "$(raw_outputs --event merge_group --verdicts false)")
  image_verdict merge_group "$got_json" success "$job"
  check "$job: success satisfies ci-ok without any graph unit" "$(is "$verdict_status" 0)"
  for result in skipped failure cancelled absent; do
    image_verdict merge_group "$got_json" "$result" "$job"
    check "$job: $result cannot satisfy ci-ok" "$(is "$verdict_status" 1)"
  done
  got=$(outputs --event pull_request --verdicts false)
  check "$job retains the unlabelled PR hold" "$(is "$(value "$got" "$output")" false)"
  image_verdict pull_request "$(outputs_json "$ci" "$(raw_outputs --event pull_request --verdicts false)")" skipped "$job"
  check "$job's policy-held skip is accepted" "$(is "$verdict_status" 0)"
  got=$(outputs --event pull_request --verdicts false --label "lane:$output")
  check "$job's lane label admits the native suite with no reached target" \
    "$(is "$(value "$got" "$output")" true)"
  statement_of "$ci_yaml" pull_request --verdicts false --label "lane:$output"
  check "$job's statement retains the real native reason" \
    "$(contains "$said" "^$job: runs on this head: it runs the complete native suite independently of graph reach,")"
  check "the statement succeeds" "$(is "$said_status" 0)"
done

echo "case: browser producers follow each selected consumer and its lane"
browser_jobs=(binaries dashboard shard alone multiprocess embedder ask-card visual merge merge-references)
# <lane>|<only selected unit, or none>|<jobs that must run>
browser_rows=(
  "pull-request|none|"
  "pull-request|ask-card|dashboard ask-card"
  "pull-request|embedder|dashboard embedder"
  "pull-request|shard|binaries dashboard shard merge"
  "pull-request|references|binaries dashboard shard merge-references"
  "full|visual|dashboard visual"
  "full|multiprocess|dashboard multiprocess"
  "full|alone|binaries dashboard alone merge"
  "full|shard|binaries dashboard shard merge"
  "full|embedder|dashboard embedder"
  "full|references|"
  "full|ask-card|"
  "pull-request|alone|"
)
for row in "${browser_rows[@]}"; do
  IFS='|' read -r lane unit wanted <<<"$row"
  caller=dispatch-browser event=merge_group
  [ "$lane" != pull-request ] || { caller=dispatch-browser-pr; event=pull_request; }
  units='{}'
  [ "$unit" = none ] || units=$(jq -cn --arg caller "$caller" --arg unit "$unit" \
    '{($caller): {($unit): [1]}}')
  got=$(jobs_of "$ci" "$caller" --event "$event" --verdicts false --verdict "bazel_units=$units")
  for sub in "${browser_jobs[@]}"; do
    want=false
    [[ " $wanted " != *" $sub "* ]] || want=true
    check "$lane with only $unit: $sub is $want" "$(is "$(value "$got" "$sub")" "$want")"
  done
done

echo "case: references-only work runs no normal shard step or normal artifacts"
references_unit='bazel_units={"dispatch-browser-pr":{"references":[1]}}'
refs=$(steps_of "$ci" dispatch-browser-pr --event pull_request --verdicts false --verdict "$references_unit")
check "the references browser step runs" \
  "$(is "$(running "$refs" | grep -c '^Browser-test the reference rows' || true)" 1)"
check "neither normal Bazel shard step runs" \
  "$(is "$(grep -c '^Browser-test dispatch dashboard .*of.*=true$' <<<"$refs" || true)" 0)"
check "both normal Bazel shard steps are skipped" \
  "$(is "$(grep -c '^Browser-test dispatch dashboard .*of.*)=false$' <<<"$refs" || true)" 2)"
check "all three normal shard blob, record and trace uploads are skipped" \
  "$(is "$(grep -c '^actions/upload-artifact@.*=false$' <<<"$refs" || true)" 3)"
check "the normal shard record is not collected" \
  "$(contains "$refs" '^What the run left behind=false$')"
shards=$(steps_of "$ci" dispatch-browser-pr --event pull_request --verdicts false \
  --verdict 'bazel_units={"dispatch-browser-pr":{"shard":[1]}}')
check "selected normal shard work runs its browser step" \
  "$(is "$(running "$shards" | grep -c '^Browser-test dispatch dashboard .*of.*)$' || true)" 1)"
check "selected normal shard work retains its three uploads" \
  "$(is "$(grep -c '^actions/upload-artifact@.*=true$' <<<"$shards" || true)" 3)"

browser_units="fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')[inputs.job]"
broken=$(copy_with "$work/browser-no-ask-card-producer" dispatch-browser.yaml \
  "${browser_units}['references'] != null || ${browser_units}['ask-card'] != null" \
  "${browser_units}['references'] != null")
got=$(jobs_of "$broken" dispatch-browser-pr --event pull_request --verdicts false \
  --verdict 'bazel_units={"dispatch-browser-pr":{"ask-card":[1]}}')
check "a dashboard gate missing ask-card loses its producer" "$(is "$(value "$got" dashboard)" false)"
check "  while ask-card itself is still admitted" "$(is "$(value "$got" ask-card)" true)"
broken=$(copy_with "$work/browser-merge-without-shard" dispatch-browser.yaml \
  "(needs.shard.result != 'skipped' && (inputs.ci-ok-changes == '' || ${browser_units}['shard'] != null))" \
  "needs.shard.result != 'skipped'")
got=$(jobs_of "$broken" dispatch-browser-pr --event pull_request --verdicts false --verdict "$references_unit")
check "a merge gate missing shard selection wrongly admits references-only work" "$(is "$(value "$got" merge)" true)"

echo "case: direct browser calls with empty changes still run their lane"
for lane in pull-request full; do
  caller=dispatch-browser event=merge_group
  wanted="binaries dashboard shard alone multiprocess embedder visual merge"
  if [ "$lane" = pull-request ]; then
    caller=dispatch-browser-pr event=pull_request
    wanted="binaries dashboard shard embedder ask-card merge"
  fi
  direct=$(copy_with "$work/browser-direct-$lane" ci.yaml \
    "job: $caller"$'\n'"      ci-ok-changes: \${{ toJSON(needs.changes) }}" \
    "job: $caller"$'\n'"      ci-ok-changes: ''")
  got=$(jobs_of "$direct" "$caller" --event "$event" --verdicts false)
  for sub in "${browser_jobs[@]}"; do
    want=false
    [[ " $wanted " != *" $sub "* ]] || want=true
    check "direct $lane call: $sub is $want" "$(is "$(value "$got" "$sub")" "$want")"
  done
done

echo "case: selected standalone browser failures still fail ci-ok when merging is skipped"
for unit in ask-card embedder; do
  args=(--event pull_request --verdicts false --verdict dispatch_browser_pr=true \
    --verdict "bazel_units={\"dispatch-browser-pr\":{\"$unit\":[1]}}")
  got=$(jobs_of "$ci" dispatch-browser-pr "${args[@]}")
  check "$unit alone: the selected job runs" "$(is "$(value "$got" "$unit")" true)"
  check "  shard and merge are skipped" "$(is "$(value "$got" shard)/$(value "$got" merge)" false/false)"
  got_json=$(outputs_json "$ci" "$(raw_outputs "${args[@]}")")
  for result in failure cancelled; do
    image_verdict pull_request "$got_json" "$result" dispatch-browser-pr
    check "$unit's caller $result still fails ci-ok without a merge job" "$(is "$verdict_status" 1)"
    check "  the error names the selected caller" \
      "$(contains "$verdict_out" "^::error::dispatch-browser-pr ended $result, but changes selected it")"
  done
done

summary "ci.yaml's ordinary output, lane, base, concurrency, step, fail-open and image behavior"
