#!/usr/bin/env bash
# Tests for the label terms of `.github/workflows/ci.yaml#changes` outputs, through ci_router_outputs.py, which
# evaluates this repository's own ci.yaml as GitHub would: on a pull request the slow suites'
# outputs are false whatever their paths say, a `lane:<output>` label turns on that one output
# and no other, still only where its paths matched, and every other label, `full-ci` among them,
# turns on nothing, since a pull-request push no longer honours `full-ci`
# (.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request). On an
# approval's pull_request_review run, the event .github/workflows/large-pr-lanes.yaml calls
# ci.yaml under, every output reads as a merge group's with the same paths verdicts, whatever the
# labels (.github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head).
#
# The held-back set is read, not listed here, and read apart from the label terms it tests: the
# outputs a merge group turns on and an unlabelled pull request holds false, every paths filter
# saying yes in both. A read that finds none fails, since every case below would then pass over
# nothing. Two copies of ci.yaml, each with one label literal broken, show that a broken term
# fails its case rather than leaving the set.
#
# It holds a dispatched run's selection and the workflow's cancel key the same way, through the
# changes job's own steps and the workflow's own `concurrency:`
# (.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job):
# a dispatch of main selects every job whatever the filters say, a dispatch of a branch selects
# what a merge group with the same verdicts selects and diffs its own commit with main, the filter
# generation measures a branch's dispatch against its merge base with main as it measures a merge
# group against its base, and is handed that base only because the base step runs before it (the
# runner evaluates a step's env when the step starts), `every-job` selects every job on a branch,
# and a newer dispatch of a branch cancels that branch's older one while a dispatch of main is
# never cancelled. A dispatch that names two-builds-previous selects the two-build job and its Go
# step alone, at a tag or a branch, and is refused on main and beside every-job
# (.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone).
# A scheduled run selects every job whatever the filters say, and is a group of its own, keyed on
# its run id, never cancelled
# (.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).
# Copies of ci.yaml with one of those terms broken, or the two steps swapped, show
# that each case fails without it.
#
# The filter names the outputs read verdicts of are the changes job's filters, which no file of the
# repository holds: the job computes them when it runs. The script reads them from the file
# CI_FILTERS_FILE names - the test job hands it the file this run's changes job computed - and,
# with none given, from this tree's, computed here with `check-ci-filters.sh generate`.
#
# It also holds the test job's step gates, which read one output, the paths filter's own list of
# the filters that matched: a step whose filter matched runs, one whose filter did not is skipped,
# even where another filter's name holds its own, a dispatch of a branch runs the steps its own
# diff's filters matched, and every one runs on a run that selects every job, when the filters
# fell open and when changes did not succeed. Copies with one read misspelt, unquoted, never `all`
# or `all` on every dispatch show each case fails on what it guards. Every copy is made by
# copy_with, which stops the harness, naming the text, when the text it is to change is not in the
# file exactly once.
#
# Replacement titles and keys, the cancel step, the changes-output record and the probe's place
# are read through the same evaluator. Scratch copies hold the sibling request-title expression
# and broken token placements; none of these cases reaches GitHub.
#
# It holds the worker-image job across the events ci.yaml runs on and the changes that do and do
# not reach the image's build. Each row is one changed file on one event: the worker_image
# filter's verdict on that file, read from the computed filters as paths-filter reads them, the
# output the changes job computes from it, whether the job's own if: runs it
# (ci_router_outputs.py --job-if), and ci-ok.sh's verdict over that run as the ci-ok job reaches
# it: the classes ci-ok-classes.sh reads off ci.yaml, under the names the verdict step hands them
# by, changes' outputs as computed, worker-image's result as its if: gave it, and success for
# every other job ci-ok needs, so the verdict turns on worker-image alone. A merge group whose
# change reaches the build runs the job, and ci-ok fails a skip or a failure of it there; every
# other run skips it, and ci-ok passes. One case holds that the job's if: skips it on that merge
# group's second attempt, and one reads ci.yaml for the job's needs: changes alone, and no job but
# ci-ok needing it.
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

filters=${CI_FILTERS_FILE:-}
if [ -z "$filters" ]; then
  filters=$work/computed-filters.yaml
  if ! "$script_dir/check-ci-filters.sh" generate "$filters" > "$work/generate.log" 2>&1; then
    tail -20 "$work/generate.log" >&2
    echo "ci-router-outputs.test.sh: no CI_FILTERS_FILE is given, and \`check-ci-filters.sh generate\` could not compute the changes job's filters" >&2
    exit 1
  fi
fi

# token_reach <workflow>: every fault in the token row, empty when it holds. Ordering and the
# checkout's credential rule are part of the same boundary: the step's env is not the job's env.
token_reach() {
  python3 - "$1" <<'PY'
import re, sys, yaml
workflow = sys.argv[1]
job = yaml.safe_load(open(workflow))["jobs"]["changes"]
token = re.compile(r"\b(?:github\s*\.\s*token|secrets\s*\.\s*GITHUB_TOKEN)\b", re.I)
def names_token(value):
    if isinstance(value, dict):
        return any(names_token(v) for v in value.values())
    if isinstance(value, list):
        return any(names_token(v) for v in value)
    return bool(token.search(str(value)))
if names_token(job.get("env", {})):
    print("changes names the token in its job env")
steps = job.get("steps") or []
installs = [i for i, s in enumerate(steps) if s.get("name") in (
    "Install the Go packages/daemon/go.mod names", "Setup Bun", "Install dependencies")]
if not installs:
    print("changes has no install step to bound the token's placement")
for i, step in enumerate(steps):
    uses = str(step.get("uses", ""))
    if uses.startswith("actions/checkout@") and (step.get("with") or {}).get("persist-credentials") is not False:
        print("the checkout keeps a credential")
    if not any(names_token(step.get(field, {})) for field in ("env", "with", "run")):
        continue
    name = str(step.get("name") or step.get("uses") or f"step {i + 1}")
    if re.search(r"@[0-9a-fA-F]{40}$", uses):
        continue
    if installs and i >= min(installs):
        print(f"{name}: names the token at or after the first install step")
PY
}
# The probe step of ci-job-test.yaml's test job, by its name; two commits a case names; and the
# dispatch of a replacement run of the work test on a merge group's branch.
probe='End this runner when the group adds the probe line'
old=1111111111111111111111111111111111111111
new=2222222222222222222222222222222222222222
replacement=(--event workflow_dispatch --ref "refs/heads/gh-readonly-queue/main/pr-1-$old"
  --sha "$old" --input replaces-run=47251097814 --input job=test --input attempt=1)
# step_if_of <workflow> <step name> <argument>...: the step's `if:`, evaluated for the event the
# arguments give.
step_if_of() {
  local workflow=$1 name=$2
  shift 2
  "$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --step-if "$name" "$@"
}
# probe_skip_rows <workflow> <replacement workflow>: the rows that a pull request skips the probe
# step on the workflow, and a replacement run on the replacement workflow, one whose ci.yaml
# declares the replacement's inputs.
probe_skip_rows() {
  echo "case: probe: a pull request skips the step"
  check "pull_request" "$(is "$(step_if_of "$1" "$probe" --caller test --event pull_request)" false)"
  echo "case: probe: a replacement run skips the step"
  check "workflow_dispatch" "$(is "$(step_if_of "$2" "$probe" --caller test "${replacement[@]}")" false)"
}
# CI_ROUTER_TOKEN_ONLY=1 runs the token row alone, on the ci.yaml that CI_YAML names, and
# CI_ROUTER_PROBE_ONLY=1 the probe's two skip rows alone, on the ci.yaml that CI_YAML names and the
# one that CI_REPLACEMENT_YAML names. The negative controls below run these same rows on broken
# copies, and either mode reruns a red row without the rest of the suite.
if [ "${CI_ROUTER_TOKEN_ONLY:-}" = 1 ]; then
  echo "case: ci.yaml: each step of changes that names the token is a pinned action or precedes the first install step"
  faults=$(token_reach "${CI_YAML:-$repo/.github/workflows/ci.yaml}")
  [ -z "$faults" ] || printf '%s\n' "$faults"
  check "the token's reach is bounded" "$(is "$faults" "")"
  summary "the token's reach in changes"
  exit
fi
if [ "${CI_ROUTER_PROBE_ONLY:-}" = 1 ]; then
  probe_skip_rows "${CI_YAML:?}" "${CI_REPLACEMENT_YAML:?}"
  summary "the probe's event guard"
  exit
fi
# outputs_of <workflow> <argument>...: every output as `name=value`, sorted, for one event and set
# of labels, the filter names read from the computed filters; outputs <argument>... reads this
# repository's own ci.yaml.
outputs_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" "$@" | sort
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

echo "case: exactly the sixteen slow suites' outputs are held back"
# A count and the names, so an output whose label term is deleted outright fails here by name
# rather than leaving the set. A seventeenth gated suite adds its name to this list.
gated='daemon_go_tests dispatch_browser dispatch_memory dispatch_multiprocess dispatch_two_builds envoy_go envoy_go_checks envoy_go_claim_model envoy_go_race envoy_go_race_api envoy_go_race_docs envoy_infra_go envoy_smoke pi_legion step_models_chain test'
check "the reader finds ${#held[@]}: ${held[*]}" "$(is "${#held[@]}" 16)"
check "and they are the sixteen" "$(is "$(printf '%s\n' "${held[@]}" | sort | tr '\n' ' ')" "$gated ")"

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

echo "case: a lane label still needs its paths"
got=$(outputs --event pull_request --label "lane:${held[0]}" --verdict "${held[0]}=false")
check "${held[0]} stays false when its filter says no" "$(is "$(value "$got" "${held[0]}")" false)"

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
  check "$label keeps the subset when the full lane's filter did not match" \
    "$(is "$(value "$got" dispatch_browser_pr)" true)"
done
for label in lane:dispatch_ui lane:dispatch_browser_pr lane:dispatch_browser_extra full-ci; do
  got=$(outputs --event pull_request --label "$label")
  check "$label keeps the ordinary pull-request lane" "$(is "$(value "$got" dispatch_browser_pr)" true)"
done
got=$(outputs --event pull_request --label lane:dispatch_browser --verdict dispatch_browser_pr=false)
check "the full lane does not need the subset's filter" "$(is "$(value "$got" dispatch_browser)" true)"
got=$(outputs --event pull_request --label lane:dispatch_browser --verdict dispatch_browser=false --verdict dispatch_browser_pr=false)
check "neither lane runs when neither filter matches" "$(is "$(value "$got" dispatch_browser)" false)"
check "nor does the subset" "$(is "$(value "$got" dispatch_browser_pr)" false)"

echo "case: a verdict for a filter the computed filters do not hold is refused, naming their file"
set +e
err=$("$script_dir/ci_router_outputs.py" "$repo/.github/workflows/ci.yaml" --filters "$filters" \
  --event pull_request --verdict no_such_filter=false 2>&1 >/dev/null)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names the verdict and the file" "$(contains "$err" "--verdict no_such_filter=false names no filter of $filters\$")"

# copy_with <dir> <file> <text> <replacement> [<text> <replacement>]...: a copy of this repository's
# ci.yaml and ci-job-test.yaml under <dir>, the one named <file> with each <text> replaced by its
# <replacement>, in order; echoes the copy's ci.yaml. The copy is made on the first call for a
# <dir>, so a second call changes the other file of the same copy. It is the one way a case here
# changes a workflow. A <text> that the file does not hold exactly once, after the pairs before it,
# a replacement that is its own text, and a <file> that is neither workflow stop the harness,
# naming the file and the text, since a case run over an unchanged copy would test ci.yaml as it
# is.
copy_with() {
  local dir=$1 file=$2
  shift 2
  mkdir -p "$dir/.github/workflows"
  [ -e "$dir/.github/workflows/ci.yaml" ] ||
    cp "$repo/.github/workflows/ci.yaml" "$repo/.github/workflows/ci-job-test.yaml" "$dir/.github/workflows/"
  if [ ! -f "$dir/.github/workflows/$file" ]; then
    echo "copy_with: $file is neither ci.yaml nor ci-job-test.yaml, so there is nothing to change" >&2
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

echo "case: an output that carries a full-ci term again stays in the set and fails the full-ci case"
broken=$(copy_with "$work/full-ci-back" ci.yaml \
  "contains(github.event.pull_request.labels.*.name, 'lane:envoy_go_race_api')" \
  "contains(github.event.pull_request.labels.*.name, 'full-ci') || contains(github.event.pull_request.labels.*.name, 'lane:envoy_go_race_api')")
check "the copy differs from ci.yaml" "$(is "$(cmp -s "$broken" "$repo/.github/workflows/ci.yaml" && echo same)" "")"
check "the set keeps all ${#held[@]}" "$(is "$(held_of "$broken" | wc -l)" "${#held[@]}")"
check "full-ci leaves every one of them off but envoy_go_race_api" \
  "$(is "$(off_under "$broken" full-ci | tr '\n' ' ')" "$(printf '%s ' "${held[@]}" | sed 's/envoy_go_race_api //')")"

echo "case: an output whose lane literal is broken fails its lane row"
broken=$(copy_with "$work/no-lane" ci.yaml "'lane:envoy_smoke'" "'lane:envoy_smokx'")
check "the set keeps all ${#held[@]}" "$(is "$(held_of "$broken" | wc -l)" "${#held[@]}")"
check "lane:envoy_smoke leaves it off" "$(is "$(off_under "$broken" lane:envoy_smoke | grep -c '^envoy_smoke$')" 1)"
check "every other lane label still turns its own output on" \
  "$(is "$(off_under "$broken" lane:envoy_go | grep -c '^envoy_go$')" 0)"

# The changes job's step "Say what decided each slow suite on this run" prints one line for each
# gated output (.github/ci-notes/ci.md#the-changes-job-says-what-decided-each-slow-suite). Whether a
# line says its suite runs is the output's own expression, evaluated over what the step is handed,
# so these cases hand .github/scripts/lane-verdicts.py the env a workflow's step evaluates to
# (--step-env), and hold every line - all fifteen suites, not one - to the output it is about, on a
# pull request with no label, with one lane label and with full-ci, a merge group, a dispatch of
# main, a scheduled run, a dispatch of a branch with and without every-job, and filters that say
# no. Each case but one runs the script once through statement_of, which keeps its exit status and
# stderr; the unreadable-labels case runs it directly, since no env a step evaluates to can hand
# it bad JSON.
# lines_hold reports a non-zero exit and every ::error:: as lines that do not hold, naming the
# harness, not the script, when statement_of stopped the case itself; each case below reads the
# exit, lines_hold, or both, as its checks name. The filters file a case hands the script is one
# ci-filters-generate.sh wrote: this run's computed filters by default, and, in the widened cases
# near the end, the generator's own fail-open file and the files it writes for a base it cannot read
# and for a base whose filters differ. Only the refusal cases and the later-byte case (this run's
# computed filters with one line added by hand, which must still be accepted) hand it a file no
# generator wrote.
statement='Say what decided each slow suite on this run'
# The scripts a copied tree runs lane-verdicts.py with: it, every module of this directory it
# imports, directly or through another (ci_filter_coverage.py imports the last three), and the jq
# program ci_ok_classes.py runs.
verdicts_modules=(lane-verdicts.py ci_ok_classes.py ci-ok-classes.jq ci_router_outputs.py ci_filter_coverage.py audited_scripts.py
  go_build_tags.py workflow_paths.py)
# statement_of <workflow> <event> [--filters-file <file>] <argument>...: lane-verdicts.py run once over
# the env that workflow's statement step is handed on that run. The step's FILTERS_FILE must be the
# file the workflow's paths-filter step reads (--filter-step's `filters`); a case whose step reads
# another file stops there, before the script runs, with said_status 3 and both paths in said_err.
# The script is then handed <file> in that file's place: $filters, this run's computed filters,
# unless the case names one. Sets said (its lines), said_status, said_err and said_by: `harness`
# when statement_of stopped the case (status 2 or 3), `script` when lane-verdicts.py ran.
statement_of() {
  local workflow=$1 event=$2 file=$filters spec reads
  shift 2
  if [ "${1:-}" = --filters-file ]; then
    file=$2
    shift 2
  fi
  # lane-verdicts.py reads the ci.yaml beside it, so a copied workflow gets the script copied
  # beside it too, and a case that breaks an output reads the broken output.
  local verdicts="$script_dir/lane-verdicts.py"
  # A copy is made once per tree, so a case may change a copied module before it runs the script.
  if [ "$workflow" != "$repo/.github/workflows/ci.yaml" ]; then
    verdicts="${workflow%/workflows/*}/scripts/lane-verdicts.py"
    if [ ! -e "$verdicts" ]; then
      mkdir -p "${verdicts%/*}"
      cp "${verdicts_modules[@]/#/$script_dir/}" "${verdicts%/*}/"
    fi
  fi
  said_by=harness
  if ! spec=$("$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --event "$event" \
      --step-env "$statement" "$@" 2>"$work/said.err") ||
    ! reads=$("$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --event "$event" \
      --filter-step "$@" 2>>"$work/said.err"); then
    said="" said_status=2 said_err=$(cat "$work/said.err")
    return
  fi
  reads=$(sed -n 's/^filters=//p' <<<"$reads")
  local got
  got=$(python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get("FILTERS_FILE", ""))' "$spec")
  if [ "$got" != "$reads" ]; then
    said="" said_status=3
    said_err="the statement step reads FILTERS_FILE='$got' and the paths-filter step reads '$reads'"
    return
  fi
  said_by=script
  set +e
  said=$(python3 -c '
import json, os, subprocess, sys
spec, event, verdicts, file = sys.argv[1:5]
env = dict(os.environ, GITHUB_EVENT_NAME=event, **json.loads(spec))
env["FILTERS_FILE"] = file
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
queue_text=", so changes holds it back; the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection"

echo "case: each suite's line is its output, on each run this file starts"
statement_of "$ci_yaml" pull_request
check "a pull request with no label: the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$baseline")" "")"
check "  and all ${#held[@]} say their paths matched and that they do not run on this head" \
  "$(is "$(lines_with ": does not run on this head: its paths matched and the pull request does not carry lane:")" "${#held[@]}")"
check "  in the queue's own words" "$(is "$(lines_with "$queue_text")" "${#held[@]}")"
check "  naming full-ci nowhere, since it runs nothing" "$(is "$(lines_with 'full-ci')" 0)"
check "  and it writes no annotation" "$(is "$(grep -c '^::' <<<"$said" || true)" 0)"
statement_of "$ci_yaml" pull_request --label lane:envoy_go_race
check "a pull request with lane:envoy_go_race: every line is its output" \
  "$(is "$(lines_hold "$race_outputs")" "")"
check "  and the race suite's says it runs under that label" \
  "$(contains "$said" '^envoy-go-race: runs on this head: its paths matched and the pull request carries lane:envoy_go_race$')"
statement_of "$ci_yaml" pull_request --label full-ci
check "a pull request with full-ci: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event pull_request --label full-ci)")" "")"
check "  and all ${#held[@]} say they do not run on this head, as without it" \
  "$(is "$(lines_with ": does not run on this head: its paths matched and the pull request does not carry lane:")" "${#held[@]}")"
check "  naming full-ci nowhere" "$(is "$(lines_with 'full-ci')" 0)"
statement_of "$ci_yaml" merge_group
check "a merge group: every line is its output" "$(is "$(lines_hold "$merge_group_outputs")" "")"
check "  and all ${#held[@]} run there" "$(is "$(lines_with ': runs on this merge_group run: its paths matched')" "${#held[@]}")"
statement_of "$ci_yaml" pull_request --verdicts false
check "a pull request whose filters say no: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event pull_request --verdicts false)")" "")"
check "  and all ${#held[@]} are not selected" "$(is "$(lines_with ': not selected: its paths did not match')" "${#held[@]}")"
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
check "a dispatch of a branch whose filters match: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event workflow_dispatch --ref refs/heads/feature)")" "")"
statement_of "$ci_yaml" workflow_dispatch --ref refs/heads/feature --verdicts false
check "a dispatch of a branch whose filters say no: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event workflow_dispatch --ref refs/heads/feature --verdicts false)")" "")"

echo "case: a filters file whose widening cannot be read is an ::error::, never paths that matched"
# The refusals, each with a file no generator writes: none, a directory, and two first lines that
# name the forms ci-filters-generate.sh writes in other words.
printf '# FORCED: envoy_go_race differ from main%ss filters, so each matches every path.\nx: []\n' "'" > "$work/forced-other-words.yaml"
printf '# FORCED: each filter matches every path: x.\nx: []\n' > "$work/forced-each.yaml"
# The computed filters' own header with its tail changed.
{ head -1 "$filters" | sed 's/computed by .*/computed by hand/'; echo 'x: []'; } > "$work/computed-by-hand.yaml"
printf '\377\376# not UTF-8\nx: []\n' > "$work/not-utf8.yaml"
for pair in "no file:$work/no-such-filters.yaml" "a directory:$work" \
  "a FORCED line in other words:$work/forced-other-words.yaml" "an every-filter FORCED line in other words:$work/forced-each.yaml" \
  "the computed header with its tail changed:$work/computed-by-hand.yaml" "a first line that starts with bytes that are not UTF-8:$work/not-utf8.yaml"; do
  label=${pair%%:*} refused=${pair#*:}
  statement_of "$ci_yaml" pull_request --filters-file "$refused"
  check "$label: the script exits 1" "$(is "$said_status" 1)"
  check "  with one ::error:: naming the file" "$(is "$(grep -c "^::error::lane-verdicts.py: .*FILTERS_FILE $refused" <<<"$said" || true)" 1)"
  check "  no suite's line says its paths matched" "$(is "$(lines_with 'its paths matched and')" 0)"
  check "  all ${#held[@]} say the widening is UNKNOWN" "$(is "$(lines_with 'whether that filter was widened to every path is UNKNOWN')" "${#held[@]}")"
  check "  and each still says what its output does" \
    "$(is "$(lines_hold "$baseline" | grep -c 'the line says' || true)" 0)"
done

echo "case: a statement step that reads another file than the paths filter is refused by the case"
broken=$(copy_with "$work/statement-other-file" ci.yaml \
  'FILTERS_FILE: ${{ runner.temp }}/ci-filters.yaml' 'FILTERS_FILE: ${{ runner.temp }}/ci-filters.computed.yaml')
statement_of "$broken" pull_request
check "statement_of stops with 3" "$(is "$said_status" 3)"
check "  naming both files" "$(contains "$said_err" "reads FILTERS_FILE='/home/runner/work/_temp/ci-filters.computed.yaml' and the paths-filter step reads '/home/runner/work/_temp/ci-filters.yaml'")"
stopped=$(lines_hold "$baseline")
check "  which lines_hold reports as the harness's" \
  "$(contains "$stopped" '^the harness stopped the case (status 3) before lane-verdicts.py ran')"
check "  and not as the script's" "$(is "$(grep -c '^lane-verdicts.py exited' <<<"$stopped" || true)" 0)"

echo "case: a byte that is not UTF-8 after a good first line does not refuse it"
# Text-mode readline decodes a buffered chunk, not one line.
{ head -5 "$filters"; printf '# \351 is not UTF-8\n'; tail -n +6 "$filters"; } > "$work/later-byte.yaml"
statement_of "$ci_yaml" pull_request --filters-file "$work/later-byte.yaml"
check "the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$baseline")" "")"
check "  and all ${#held[@]} say their paths matched" \
  "$(is "$(lines_with ": does not run on this head: its paths matched and the pull request does not carry lane:")" "${#held[@]}")"

echo "case: a step handed the wrong facts says what the outputs do not, and the case fails on it"
broken=$(copy_with "$work/statement-wrong-step" ci.yaml \
  'FILTER: ${{ toJSON(steps.filter.outputs) }}' 'FILTER: ${{ toJSON(steps.scope.outputs) }}')
statement_of "$broken" pull_request --label lane:envoy_go_race
check "a step reading another step's outputs: lines that are not their outputs are named" \
  "$(contains "$(lines_hold "$race_outputs")" '^envoy-go-race: the line says')"
broken=$(copy_with "$work/statement-every-job" ci.yaml \
  'EVERY_JOB: ${{ steps.scope.outputs.every_job }}' "EVERY_JOB: 'true'")
statement_of "$broken" pull_request
check "a step told every job runs on a pull request: lines that are not their outputs are named" \
  "$(contains "$(lines_hold "$baseline")" '^envoy-go-race: the line says')"
broken=$(copy_with "$work/statement-misspelt-label" ci.yaml "'lane:envoy_smoke'" "'lane:envoy_smok'")
statement_of "$broken" pull_request --label lane:envoy_smoke
check "an output whose label term is misspelt: the line its label then cannot turn on is an ::error::" \
  "$(contains "$said" '^::error::envoy-smoke: its paths matched and the pull request carries lane:envoy_smoke, and output envoy_smoke is false')"
check "  and the script exits non-zero on it" "$(is "$said_status" 1)"
printf 'not json' > "$work/bad-labels"
said_by=script
set +e
said=$(GITHUB_EVENT_NAME=pull_request LABELS="$(cat "$work/bad-labels")" FILTERS_FILE="$filters" \
  "$script_dir/lane-verdicts.py" 2>"$work/said.err")
said_status=$?
set -e
said_err=$(cat "$work/said.err")
check "a script that cannot read its input exits non-zero" "$(is "$([ "$said_status" -ne 0 ] && echo nonzero)" nonzero)"
check "  and says why" "$(contains "$said_err" 'JSONDecodeError')"
check "  which lines_hold reads as a line that does not hold" \
  "$(contains "$(lines_hold "$baseline")" "^lane-verdicts.py exited $said_status")"

echo "case: a run over the computed header leaves no bytecode beside the script"
# ci_filter_coverage.engine_inputs lists every file Python opened, and Python opens a valid .pyc in
# its source's place, so a __pycache__ left by lane-verdicts.py's imports would put .pyc paths in a
# later `check-ci-filters.sh generate` of the same tree; the script turns bytecode off itself. The
# run is in a fresh copy, which holds no bytecode yet, over this run's computed filters, whose
# header the script imports ci_filter_coverage to check, and with PYTHONDONTWRITEBYTECODE unset for
# it alone, so a harness started with bytecode off cannot pass the check for the script.
bytecode_tree="$work/statement-no-bytecode"
mkdir -p "$bytecode_tree/.github/workflows"
cp "$ci_yaml" "$bytecode_tree/.github/workflows/"
left=$(unset PYTHONDONTWRITEBYTECODE
  statement_of "$bytecode_tree/.github/workflows/ci.yaml" pull_request
  echo "exit $said_status, $([ -e "$bytecode_tree/.github/scripts/__pycache__" ] && echo a || echo no) __pycache__")
check "a run in a fresh copy with PYTHONDONTWRITEBYTECODE unset: the script exits 0 and leaves no __pycache__ beside it" \
  "$(is "$left" "exit 0, no __pycache__")"

echo "case: an output whose event term is broken stays in the set and fails the merge-group case"
broken=$(copy_with "$work/no-event" ci.yaml \
  "(github.event_name != 'pull_request' || contains(github.event.pull_request.labels.*.name, 'lane:envoy_go_race'))" \
  "(github.event_name == 'workflow_dispatch' || contains(github.event.pull_request.labels.*.name, 'lane:envoy_go_race'))")
check "the copy differs from ci.yaml" "$(is "$(cmp -s "$broken" "$repo/.github/workflows/ci.yaml" && echo same)" "")"
check "the set keeps all ${#held[@]}" "$(is "$(held_of "$broken" | wc -l)" "${#held[@]}")"
check "a merge group leaves exactly envoy_go_race off" \
  "$(is "$(not_value "$broken" true --event merge_group | tr '\n' ' ')" "envoy_go_race ")"

echo "case: an output that reads the labels through the whole pull request is refused, never missed"
broken=$(copy_with "$work/whole-pr" ci.yaml \
  "contains(github.event.pull_request.labels.*.name, 'lane:envoy_smoke')" \
  "contains(toJSON(github.event.pull_request), 'lane:envoy_smoke')")
check "the copy differs from ci.yaml" "$(is "$(cmp -s "$broken" "$repo/.github/workflows/ci.yaml" && echo same)" "")"
set +e
err=$("$script_dir/ci_router_outputs.py" "$broken" --filters "$filters" --event pull_request 2>&1 >/dev/null)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names envoy_smoke and the read" \
  "$(contains "$err" 'output envoy_smoke: context github.event.pull_request is outside the modelled contexts')"

ci="$repo/.github/workflows/ci.yaml"
# selecting <outputs>: the outputs that select a job, as `name=value`, one per line: every output
# but filter_verdicts, the filter's own verdicts as JSON over several lines, matched_filters, the
# list the test job's steps read their gates out of (the cases further down hold it), ref_is_main,
# and base, the base step's commit, a sha that selects no job (its case below holds it).
selecting() { grep -E '^[a-z0-9_]+=' <<<"$1" | grep -Ev '^(filter_verdicts|matched_filters|ref_is_main|base)=' || true; }
# on_of / off_of <outputs>: the selecting outputs that are 'true' / not 'true', space-separated.
on_of() { selecting "$1" | sed -n 's/=true$//p' | tr '\n' ' '; }
off_of() { selecting "$1" | grep -v '=true$' | cut -d= -f1 | tr '\n' ' ' || true; }
# How many outputs select a job, read from the file itself, so a case that reads fewer fails.
n_selecting=$(python3 -c 'import sys, yaml; print(len(yaml.safe_load(open(sys.argv[1]))["jobs"]["changes"]["outputs"]) - 4)' "$ci")
mapfile -t names < <(python3 -c 'import sys, yaml; print("\n".join(yaml.safe_load(open(sys.argv[1]))))' "$filters")

echo "case: a dispatch of main selects every job, whatever each filter says"
got=$(outputs --event workflow_dispatch --ref refs/heads/main --verdicts false)
check "it reads all $n_selecting outputs that select a job" "$(is "$(selecting "$got" | wc -l)" "$n_selecting")"
check "every one of them is true" "$(is "$(off_of "$got")" "")"
check "ref_is_main is true" "$(is "$(value "$got" ref_is_main)" true)"
check "filter_verdicts is {}, the filter step skipped" "$(is "$(value "$got" filter_verdicts)" "{}")"

echo "case: a scheduled run selects every job, whatever each filter says"
# GitHub starts it at main's tip with no input
# (.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).
got=$(outputs --event schedule --verdicts false)
check "it reads all $n_selecting outputs that select a job" "$(is "$(selecting "$got" | wc -l)" "$n_selecting")"
check "every one of them is true" "$(is "$(off_of "$got")" "")"
check "ref_is_main is true" "$(is "$(value "$got" ref_is_main)" true)"
check "filter_verdicts is {}, the filter step skipped" "$(is "$(value "$got" filter_verdicts)" "{}")"

echo "case: a dispatch of a branch selects nothing when no filter matches"
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --verdicts false)
check "it reads all $n_selecting outputs that select a job" "$(is "$(selecting "$got" | wc -l)" "$n_selecting")"
check "none of them is true" "$(is "$(on_of "$got")" "")"

echo "case: a dispatch of a branch selects what a merge group with the same verdicts selects"
check "the computed filters hold filters to try" "$(is "$([ "${#names[@]}" -gt 1 ] && echo yes)" yes)"
for parity in 0 1 all none; do
  args=(--verdicts false)
  case $parity in
    all) args=(--verdicts true) ;;
    none) ;;
    *) for i in "${!names[@]}"; do [ $((i % 2)) -ne "$parity" ] || args+=(--verdict "${names[$i]}=true"); done ;;
  esac
  dispatched=$(outputs --event workflow_dispatch --ref refs/heads/feature "${args[@]}")
  queued=$(outputs --event merge_group "${args[@]}")
  check "filters $parity: the same outputs, value for value" "$(is "$(selecting "$dispatched")" "$(selecting "$queued")")"
  check "filters $parity: all $n_selecting read" "$(is "$(selecting "$dispatched" | wc -l)" "$n_selecting")"
  case $parity in
    0 | 1) check "filters $parity: some jobs selected and some left off" \
      "$(is "$([ -n "$(on_of "$dispatched")" ] && [ -n "$(off_of "$dispatched")" ] && echo both)" both)" ;;
    # Equality alone would pass an output that lost its filter on both events at once.
    all) check "filters all: every output that selects a job is true on the branch" "$(is "$(off_of "$dispatched")" "")" ;;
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
check "every-job=false selects by the diff" "$(is "$(on_of "$got")" "")"

echo "case: a dispatch of a ref that is no branch selects every job"
# Its checkout can hold a tag named main, which paths-filter would read as its base.
got=$(outputs --event workflow_dispatch --ref refs/tags/main --verdicts false)
check "a tag named main: every one of them is true" "$(is "$(off_of "$got")" "")"
check "  and ref_is_main is false" "$(is "$(value "$got" ref_is_main)" false)"
got=$(outputs --event workflow_dispatch --ref refs/tags/v1 --verdicts false)
check "another tag: every one of them is true" "$(is "$(off_of "$got")" "")"

# The commit the base step finds: the merge base with main on a dispatch of a branch and on a
# merge group, the merge commit's first parent on a pull request.
merge_base=3333333333333333333333333333333333333333
# A pull request event's own base.sha, older than the merge commit's first parent once main has moved.
event_base=4444444444444444444444444444444444444444
# A merge group event's own base_sha: the head of the group ahead of it, for any group behind the
# queue's front (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).
group_ahead=5555555555555555555555555555555555555555

# filter_step_of <workflow> <argument>...: whether the filter step runs, and the base and ref it is
# handed (the filters file it reads is held by the statement cases, through statement_of);
# filter_step <argument>... reads this repository's own ci.yaml.
filter_step_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --filter-step "$@" | grep -v '^filters=' | tr '\n' ' '
}
filter_step() { filter_step_of "$ci" "$@"; }
# generate_step_of <workflow> <argument>...: the CI_FILTERS_BASE the filter generation is handed,
# its env as the runner evaluates it when that step starts.
generate_step_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --generate-step "$@"
}
echo "case: the filter step diffs a dispatched branch's own commit and a merge group's head with main, and reads a pull request's own event"
check "a dispatch of a branch: base main, ref its commit" \
  "$(is "$(filter_step --event workflow_dispatch --ref refs/heads/feature --sha "$old")" "runs=true base=main ref=$old ")"
check "a dispatch of main skips the step" "$(contains "$(filter_step --event workflow_dispatch --ref refs/heads/main)" '^runs=false ')"
check "every-job skips the step" \
  "$(contains "$(filter_step --event workflow_dispatch --ref refs/heads/feature --input every-job=true)" '^runs=false ')"
check "a dispatch of a tag skips the step" "$(contains "$(filter_step --event workflow_dispatch --ref refs/tags/main)" '^runs=false ')"
check "a merge group: base main's commit under it, which the base step finds, never the head of the group ahead; no ref, so its own head_sha" \
  "$(is "$(filter_step --event merge_group --base "$merge_base" --group-base "$group_ahead")" "runs=true base=$merge_base ref= ")"
check "a pull request: neither input, so the API's file list" "$(is "$(filter_step --event pull_request)" "runs=true base= ref= ")"

# A dispatch that names two-builds-previous runs the two-build job alone
# (.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone):
# release-envoy-listener.yaml's at a release's tag, which selects every job without the input, and
# one of a branch, whichever way the filters would say. The scope step refuses it beside a dispatch
# of main or every-job.
echo "case: a dispatch that names two-builds-previous selects the two-build job and its Go step alone"
for ref in refs/tags/legion-envoy-v1.2.3 refs/heads/feature; do
  for verdicts in true false; do
    got=$(outputs --event workflow_dispatch --ref "$ref" --input two-builds-previous="$old" --verdicts "$verdicts")
    check "$ref, filters $verdicts: exactly the two" "$(is "$(on_of "$got")" "dispatch_two_builds dispatch_two_builds_go ")"
    check "$ref, filters $verdicts: all $n_selecting read" "$(is "$(selecting "$got" | wc -l)" "$n_selecting")"
  done
done
check "the filter step is skipped" \
  "$(contains "$(filter_step --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")" '^runs=false ')"
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous= --verdicts false)
check "an empty two-builds-previous selects by the diff" "$(is "$(on_of "$got")" "")"
got=$(outputs --event workflow_dispatch --ref refs/tags/v1 --input two-builds-previous= --verdicts false)
check "  and a tag then still selects every job" "$(is "$(off_of "$got")" "")"
for refused in "--ref refs/heads/main" "--ref refs/heads/feature --input every-job=true"; do
  status=0
  # shellcheck disable=SC2086 # $refused is the argument list, split on purpose
  said=$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" --event workflow_dispatch $refused \
    --input two-builds-previous="$old" 2>&1) || status=$?
  check "$refused: refused" "$(is "$status" 2)"
  check "$refused: naming why" "$(contains "$said" 'step scope exited 1: ::error::two-builds-previous runs the two-build job alone')"
done

echo "case: a two-build output without its term, a scope step that selects every job beside it, or a filter step that runs, fails the two-build case"
broken=$(copy_with "$work/two-builds-no-go-term" ci.yaml \
  "steps.scope.outputs.two_builds_alone && 'true' || steps.filter.outputs.dispatch_two_builds_go" \
  "steps.filter.outputs.dispatch_two_builds_go")
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old" --verdicts false)
check "no term on the Go output: the Go step's output is off" "$(is "$(on_of "$got")" "dispatch_two_builds ")"
broken=$(copy_with "$work/two-builds-every-job" ci.yaml '[ -z "$t" ] && [ "$GITHUB_EVENT_NAME"' '[ "$GITHUB_EVENT_NAME"')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old" --verdicts false)
check "a scope step that selects every job beside it: a release's tag then selects every job" "$(is "$(off_of "$got")" "")"
broken=$(copy_with "$work/two-builds-filter-runs" ci.yaml \
  "if: \${{ !steps.scope.outputs.every_job && !steps.scope.outputs.two_builds_alone }}" "if: \${{ !steps.scope.outputs.every_job }}")
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous="$old" --verdicts true)
check "a filter step that runs: a branch whose filters all say yes then selects all $n_selecting" \
  "$(is "$(on_of "$got" | wc -w)" "$n_selecting")"

echo "case: the filter generation measures a change against the commit it lands onto"
# The generation holds a change to how the filters are computed against the base tree's filters
# only when it is handed a base (.github/ci-notes/ci.md#the-changes-job-computes-its-filters-when-it-runs):
# a branch's dispatch handed none would select by its own engine alone, where its merge group does not.
# A pull request's base is the first parent of its merge commit, which the base step finds, and never
# the event's base.sha; a merge group's is main's commit under it, which the base step finds too, and
# never the event's base_sha, the head of the group ahead
# (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).
check "a dispatch of a branch: the merge base the base step finds" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "filters-base=$merge_base")"
check "a merge group: main's commit under it, which the base step finds, not the event's base_sha, the head of the group ahead" \
  "$(is "$(generate_step_of "$ci" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "filters-base=$merge_base")"
check "a pull request: the first parent the base step finds, not the event's own base" \
  "$(is "$(generate_step_of "$ci" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=$merge_base")"
check "an approval's run (pull_request_review, large-pr-lanes.yaml's call): the same first parent" \
  "$(is "$(generate_step_of "$ci" --event pull_request_review --base "$merge_base" --pull-base "$event_base")" "filters-base=$merge_base")"
check "a dispatch of main: none, since it selects every job" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/main --base "$merge_base")" "filters-base=")"
check "every-job: none" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input every-job=true --base "$merge_base")" "filters-base=")"
check "a dispatch of a tag: none" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/tags/main --base "$merge_base")" "filters-base=")"

echo "case: the output base is the base step's commit on a merge group and a dispatch, and empty where that step is skipped"
# A merge group's verdict keeps it as the base_sha of the record of the group's work
# (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against): main's commit under the group,
# which the base step finds, and never the event's base_sha, the head of the group ahead.
check "a merge group: main's commit under it, which the base step finds, not the event's base_sha" \
  "$(is "$(value "$(outputs --event merge_group --base "$merge_base" --group-base "$group_ahead")" base)" "$merge_base")"
check "a dispatch of a branch: the merge base the base step finds" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" base)" "$merge_base")"
for skipped in "--event workflow_dispatch --ref refs/heads/main" "--event schedule" \
  "--event workflow_dispatch --ref refs/heads/feature --input every-job=true"; do
  # shellcheck disable=SC2086 # $skipped is the argument list, split on purpose
  check "$skipped, whose base step is skipped: base is there and empty" \
    "$(is "$(outputs $skipped --base "$merge_base" | grep -c -x 'base=')" 1)"
done

echo "case: changes-base: the step after the base step keeps its commit on a merge group and a dispatch that found one, and on no pull request or review"
# A merge group's verdict takes the record's base_sha from that artifact where changes did not
# succeed (.github/ci-notes/ci-job-changes.md#keep-the-base-this-run-measures-against), so the
# step runs on a merge group and on a dispatch whose base step wrote a sha, right after that step
# and so before every step that selects on it; a merge group or a dispatch whose base step wrote
# none, a pull request and an approval's run (pull_request_review) upload nothing.
keep_base="Keep the base this run measures against"
printf 'sha=%s\n' "$merge_base" > "$work/base.out"
printf 'sha=\n' > "$work/no-base.out"
check "a merge group whose base step wrote a sha runs it" \
  "$(is "$(step_if_of "$ci" "$keep_base" --event merge_group --step-outputs base="$work/base.out")" true)"
check "a dispatch whose base step wrote a sha runs it" \
  "$(is "$(step_if_of "$ci" "$keep_base" --event workflow_dispatch --ref refs/heads/feature --step-outputs base="$work/base.out")" true)"
check "a merge group whose base step wrote none skips it" \
  "$(is "$(step_if_of "$ci" "$keep_base" --event merge_group --step-outputs base="$work/no-base.out")" false)"
check "a dispatch whose base step wrote none skips it" \
  "$(is "$(step_if_of "$ci" "$keep_base" --event workflow_dispatch --ref refs/heads/feature --step-outputs base="$work/no-base.out")" false)"
check "a pull request skips it" \
  "$(is "$(step_if_of "$ci" "$keep_base" --event pull_request --step-outputs base="$work/base.out")" false)"
check "an approval's run (pull_request_review) skips it" \
  "$(is "$(step_if_of "$ci" "$keep_base" --event pull_request_review --step-outputs base="$work/base.out")" false)"
check "it is the step right after the base step" "$(is "$(python3 - "$ci" "$keep_base" <<'PY'
import sys, yaml
steps = yaml.safe_load(open(sys.argv[1]))["jobs"]["changes"]["steps"]
at = next(i for i, step in enumerate(steps) if step.get("id") == "base")
print(str(steps[at + 1].get("name") == sys.argv[2]).lower())
PY
)" true)"

# concurrency_of <workflow> <argument>...: the run's concurrency group and cancel-in-progress.
concurrency_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --concurrency "$@" | tr '\n' ' '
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
broken=$(copy_with "$work/concurrency-no-previous" ci.yaml "}}\${{ !fromJSON(toJSON(github.event.inputs)).job && inputs.two-builds-previous && '-' || '' }}\${{ !fromJSON(toJSON(github.event.inputs)).job && inputs.two-builds-previous || '' }}" '}}')
check "a group that reads no previous build fails it: a tag's two-build run and one beside another release then share the tag's group" \
  "$(is "$(concurrency_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$new")" "group=ci-refs/tags/legion-envoy-v1.2.3 cancel-in-progress=true ")"

echo "case: a scope step that reads no main fails the dispatch-of-main case"
broken=$(copy_with "$work/scope-no-main" ci.yaml '[ "$IS_MAIN" = true ] || ' '')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/main --verdicts false)
check "a dispatch of main then selects nothing" "$(is "$(on_of "$got")" "")"

echo "case: a scope step without its schedule arm fails the scheduled-run case"
broken=$(copy_with "$work/scope-no-schedule" ci.yaml $'\n          [ "$GITHUB_EVENT_NAME" != schedule ] || v=true' '')
got=$(outputs_of "$broken" --event schedule --verdicts false)
check "a scheduled run then selects nothing" "$(is "$(on_of "$got")" "")"

echo "case: a scope step that reads no branch test fails the tag case"
broken=$(copy_with "$work/scope-no-branch" ci.yaml ' || [[ $GITHUB_REF != refs/heads/* ]]' '')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/tags/main --verdicts false)
check "a dispatch of a tag named main then selects nothing" "$(is "$(on_of "$got")" "")"

echo "case: a scope step that writes every_job=false fails the branch case"
# 'false' is a non-empty string, which an expression reads as true, so every output would turn on.
broken=$(copy_with "$work/scope-writes-false" ci.yaml '&& v=true || v=' '&& v=true || v=false')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts false)
check "a dispatch of a branch then selects every job" "$(is "$(off_of "$got")" "")"
got=$(outputs_of "$broken" --event pull_request --verdicts false)
check "  and so does a pull request with every filter saying no" "$(is "$(on_of "$got" | grep -c typecheck)" 1)"

echo "case: an output that lost its filter fails the all-filters case, which equality alone misses"
broken=$(copy_with "$work/output-no-filter" ci.yaml "typecheck: \${{ steps.scope.outputs.every_job && 'true' || steps.filter.outputs.typecheck }}" "typecheck: \${{ steps.scope.outputs.every_job }}")
dispatched=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts true)
check "every filter true: the branch then leaves exactly typecheck off" "$(is "$(off_of "$dispatched")" "typecheck ")"
check "  while a merge group leaves it off too, so the two still agree" \
  "$(is "$(selecting "$dispatched")" "$(selecting "$(outputs_of "$broken" --event merge_group --verdicts true)")")"

echo "case: an output still forced on every dispatch fails the branch case"
broken=$(copy_with "$work/output-every-dispatch" ci.yaml "typecheck: \${{ steps.scope.outputs.every_job" "typecheck: \${{ github.event_name == 'workflow_dispatch'")
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts false)
check "a dispatch of a branch then selects exactly typecheck" "$(is "$(on_of "$got")" "typecheck ")"
check "  which a merge group with the same verdicts does not" \
  "$(is "$(on_of "$(outputs_of "$broken" --event merge_group --verdicts false)")" "")"

echo "case: a cancel key without the dispatch arm fails the branch case"
broken=$(copy_with "$work/no-dispatch-key" ci.yaml "github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main' && github.ref || " "")
check "a dispatch of a branch then keys on its commit" \
  "$(contains "$(concurrency_of "$broken" --event workflow_dispatch --ref refs/heads/feature --sha "$old")" "^group=ci-$old ")"

echo "case: a cancel key without the schedule arm fails the scheduled-run case"
broken=$(copy_with "$work/no-schedule-key" ci.yaml "github.event_name == 'schedule' && format('schedule-{0}', github.run_id) || " "")
check "a scheduled run then keys on its commit, the group a dispatch of main at that commit joins" \
  "$(is "$(concurrency_of "$broken" --event schedule --sha "$old" --run-id 46000000001)" "group=ci-$old cancel-in-progress=false ")"

echo "case: a generation step handed no merge base fails the branch, pull-request and merge-group cases"
# The generation step's own line: the restore of the base's cached filters names the same
# expression in its `if:` and its key. The copy is a generation step that reads the merge group
# event's own base_sha and no step's commit.
broken=$(copy_with "$work/no-merge-base" ci.yaml \
  'CI_FILTERS_BASE: ${{ steps.base.outputs.sha }}' \
  'CI_FILTERS_BASE: ${{ github.event.merge_group.base_sha }}')
check "a dispatch of a branch then hands the generation no base" \
  "$(is "$(generate_step_of "$broken" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "filters-base=")"
check "  nor does a pull request" \
  "$(is "$(generate_step_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=")"
check "  and a merge group hands it the head of the group ahead" \
  "$(is "$(generate_step_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "filters-base=$group_ahead")"

echo "case: a generation step that reads the merge group event's base first fails the merge-group case"
# The copy is a generation step that reads the merge group event's own base_sha first.
broken=$(copy_with "$work/group-event-base" ci.yaml \
  'CI_FILTERS_BASE: ${{ steps.base.outputs.sha }}' \
  'CI_FILTERS_BASE: ${{ github.event.merge_group.base_sha || steps.base.outputs.sha }}')
check "a merge group then hands the generation the head of the group ahead" \
  "$(is "$(generate_step_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "filters-base=$group_ahead")"
check "  while a dispatch of a branch still hands the merge base" \
  "$(is "$(generate_step_of "$broken" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "filters-base=$merge_base")"

echo "case: a filter step that takes no base on a merge group fails the merge-group case"
# paths-filter then reads the event's base_sha, the head of the group ahead.
broken=$(copy_with "$work/filter-group-event-base" ci.yaml \
  "github.event_name == 'merge_group' && steps.base.outputs.sha || ''" "''")
check "a merge group's filter step is then handed no base" \
  "$(is "$(filter_step_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "runs=true base= ref= ")"

echo "case: a generation step that reads the pull request event's base fails the pull-request case"
broken=$(copy_with "$work/event-base" ci.yaml \
  'CI_FILTERS_BASE: ${{ steps.base.outputs.sha }}' \
  'CI_FILTERS_BASE: ${{ github.event.pull_request.base.sha || steps.base.outputs.sha }}')
check "a pull request then hands the generation the event's older base" \
  "$(is "$(generate_step_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=$event_base")"

# The base step's condition as the workflow holds it, which the copies below change.
base_if="if: \${{ github.event_name == 'pull_request' || github.event_name == 'pull_request_review' || github.event_name == 'merge_group' || (github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job) }}"
echo "case: a base step that runs on no pull request fails the pull-request case"
broken=$(copy_with "$work/base-no-pull-request" ci.yaml "$base_if" "${base_if/"github.event_name == 'pull_request' || "/}")
check "a pull request then hands the generation no base" \
  "$(is "$(generate_step_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=")"

echo "case: a base step that runs on no approval's run fails the approval case"
broken=$(copy_with "$work/base-no-review" ci.yaml "$base_if" "${base_if/"github.event_name == 'pull_request_review' || "/}")
check "an approval's run then hands the generation no base" \
  "$(is "$(generate_step_of "$broken" --event pull_request_review --base "$merge_base" --pull-base "$event_base")" "filters-base=")"

echo "case: a base step that runs on no merge group fails the merge-group case"
broken=$(copy_with "$work/base-no-merge-group" ci.yaml "$base_if" "${base_if/"github.event_name == 'merge_group' || "/}")
check "a merge group then hands the generation no base" \
  "$(is "$(generate_step_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "filters-base=")"

echo "case: a base step that runs on every dispatch fails the dispatch-of-main case"
# edited-migrations-base.sh exits 2 on a dispatch of main that names no migration-base, which would
# fail the changes job of every bypass check.
broken=$(copy_with "$work/base-every-dispatch" ci.yaml "github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job" \
  "github.event_name == 'workflow_dispatch'")
check "a dispatch of main then runs the base step" \
  "$(is "$(generate_step_of "$broken" --event workflow_dispatch --ref refs/heads/main --base "$merge_base")" "filters-base=$merge_base")"

echo "case: a generation step that starts before the base step is handed no merge base"
# The runner evaluates a step's env: when that step starts, over the outputs of the steps before it
# alone. In this copy the base step comes after the generation step, so on a dispatch of a branch
# and on a merge group the generation starts while steps.base.outputs.sha is still unwritten, and
# is handed no base, though the base step runs later. A reader that evaluated the env after every
# step had run would hand it the merge base here as in ci.yaml's own order; this case fails that
# reader.
base_step=$(cat <<YAML
      # why: .github/ci-notes/ci.md#the-commit-a-change-is-measured-against
      - name: Find the commit this run's change is measured against
        id: base
        $base_if
        timeout-minutes: 3
        run: |
          sha=\$(.github/scripts/edited-migrations-base.sh)
          echo "sha=\$sha" >> "\$GITHUB_OUTPUT"
          echo "\$sha" > "\$RUNNER_TEMP/changes-base.txt"
YAML
)
generate_run='        run: .github/scripts/ci-filters-generate.sh "$RUNNER_TEMP/ci-filters.yaml"'
broken=$(copy_with "$work/base-after-generation" ci.yaml "$base_step"$'\n' "" \
  "$generate_run"$'\n' "$generate_run"$'\n'"$base_step"$'\n')
check "ci.yaml's order: a dispatch of a branch hands the generation the merge base" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "filters-base=$merge_base")"
check "the base step after the generation: a dispatch of a branch hands it no base" \
  "$(is "$(generate_step_of "$broken" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "filters-base=")"
check "  nor does a merge group" \
  "$(is "$(generate_step_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "filters-base=")"

echo "case: an expression this reader does not model is refused, never read as false"
mkdir -p "$work/.github/workflows"
printf 'f: []\n' > "$work/filters.yaml"
cat > "$work/.github/workflows/ci.yaml" <<'YAML'
jobs:
  changes:
    outputs:
      x: ${{ github.actor == 'someone' && 'true' || 'false' }}
YAML
set +e
err=$("$script_dir/ci_router_outputs.py" "$work/.github/workflows/ci.yaml" --filters "$work/filters.yaml" --event pull_request 2>&1 >/dev/null)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names the output and the context" "$(contains "$err" 'output x: context github.actor is outside the modelled contexts')"

echo "case: format() writes its values in, reads a doubled brace as one, and refuses a brace it cannot read"
mkdir -p "$work/format/.github/workflows" "$work/format-brace/.github/workflows"
cat > "$work/format/.github/workflows/ci.yaml" <<'YAML'
jobs:
  changes:
    outputs:
      x: ${{ format('{{{0}}}-{1}-{0}', github.event_name, 2) }}
YAML
check "each value written in, each doubled brace one brace" \
  "$(is "$("$script_dir/ci_router_outputs.py" "$work/format/.github/workflows/ci.yaml" --filters "$work/filters.yaml" --event schedule)" "x={schedule}-2-schedule")"
cat > "$work/format-brace/.github/workflows/ci.yaml" <<'YAML'
jobs:
  changes:
    outputs:
      x: ${{ format('{0}-{1}', github.event_name) }}
YAML
set +e
err=$("$script_dir/ci_router_outputs.py" "$work/format-brace/.github/workflows/ci.yaml" --filters "$work/filters.yaml" --event schedule 2>&1 >/dev/null)
status=$?
set -e
check "a number past the values given exits 2" "$(is "$status" 2)"
check "  naming the output and the brace" "$(contains "$err" "output x: format of '{0}-{1}' holds '{1}'")"

# steps_of <workflow> <argument>...: each step of the test job gated on what the changes job hands
# it, as `step=true|false`, sorted, for one event and set of verdicts (ci_router_outputs.py
# --steps), the filter names read from the computed filters; steps <argument>... reads this
# repository's own ci.yaml and ci-job-test.yaml.
steps_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --steps test "$@" | sort
}
steps() { steps_of "$repo/.github/workflows/ci.yaml" "$@"; }
# running <steps text>: the steps that run, one per line.
running() { sed -n 's/=true$//p' <<<"$1"; }

# The test job's harness steps read their gates out of one output, the paths filter's own list
# of the filters that matched (.github/ci-notes/ci.md#one-list-for-the-test-jobs-step-gates). The
# cases below read each step's `if:` through the `with:` that ci.yaml's calling job passes, as
# GitHub would, so a list that skipped a matched harness, or ran an unmatched one, fails here by
# step name.
echo "case: the test job's step gates are read out of the one list"
none=$(steps --event pull_request --verdicts false --verdict test=true)
gated=$(grep -c . <<<"$none" || true)
# Each step of the test job whose `if:` names the list in any spelling, once per filter its
# quoted `contains` terms name (the step that fetches the computed filters names two), read from
# ci-job-test.yaml's text and not by the evaluator under test, so a step the evaluator passed over
# fails the count below by name.
gates_of_text=$(python3 -c '
import re, sys, yaml
jobs = yaml.safe_load(open(sys.argv[1]))["jobs"]
for step in jobs["test"].get("steps") or []:
    condition = str(step.get("if", ""))
    if re.search(r"matched[_-]filters", condition, re.I):
        for name in re.findall(r"\x27\"([A-Za-z0-9_-]+)\"\x27", condition) or ["?"]:
            print(step["name"] + "\t" + name)
' "$repo/.github/workflows/ci-job-test.yaml")
gated_of_text=$(cut -f1 <<<"$gates_of_text" | sort -u | grep -c . || true)
check "it finds every step whose if: names the list ($gated_of_text)" "$(is "$gated" "$gated_of_text")"
check "each of them names a filter" "$(is "$(grep -c $'\t?$' <<<"$gates_of_text" || true)" 0)"
check "with no step's filter matched, none of them runs" "$(is "$(running "$none")" "")"

echo "case: each filter, matched alone, runs exactly the steps it gates"
# Every filter of the list, one at a time: the steps that run must be the steps whose `if:` names
# that filter, so a step that runs on no match (a `!` before its `contains`) or never (an `&&
# false` after it) fails here by name.
wrong=""
while IFS= read -r filter; do
  want=$(awk -F'\t' -v f="$filter" '$2 == f { print $1 }' <<<"$gates_of_text" | sort)
  got=$(running "$(steps --event pull_request --verdicts false --verdict test=true --verdict "$filter=true")")
  [ "$got" = "$want" ] || wrong+="$filter: ran [${got//$'\n'/, }] where [${want//$'\n'/, }]; "
done < <(cut -f2 <<<"$gates_of_text" | sort -u)
check "all $(cut -f2 <<<"$gates_of_text" | sort -u | grep -c .) filters run their own steps and no other" "$(is "$wrong" "")"

echo "case: the step that fetches the computed filters runs for either harness that reads them"
got=$(steps --event pull_request --verdicts false --verdict test=true --verdict check_ci_filters_test=true)
check "check_ci_filters_test matched: the fetch runs" \
  "$(is "$(running "$got" | grep -cx "Fetch the filters the changes job selected this run's jobs by" || true)" 1)"
got=$(steps --event pull_request --verdicts false --verdict test=true --verdict ci_router_outputs_test=true)
check "ci_router_outputs_test matched: the fetch runs" \
  "$(is "$(running "$got" | grep -cx "Fetch the filters the changes job selected this run's jobs by" || true)" 1)"

echo "case: a harness whose filter matched runs, and one whose filter did not is skipped"
got=$(steps --event pull_request --verdicts false --verdict test=true --verdict release_push_test=true)
check "release_push_test matched: its step alone runs" "$(is "$(running "$got")" "Test release scripts")"
got=$(steps --event pull_request --verdicts false --verdict test=true --verdict ci_tools_test=true)
check "ci_tools_test matched: its step alone runs" "$(is "$(running "$got")" "Test the tool fetch helper")"
got=$(steps --event pull_request --verdicts false --verdict test=true --verdict mirror_ci_tools_test=true)
check "mirror_ci_tools_test matched: its step alone runs, not ci_tools_test's, whose name its own holds" \
  "$(is "$(running "$got")" "Test the tool copy filler")"

echo "case: every gated step runs on a run that selects every job and when changes did not succeed"
got=$(steps --event workflow_dispatch --ref refs/heads/main --verdicts false)
check "a dispatch of main runs all $gated" "$(is "$(running "$got" | grep -c . || true)" "$gated")"
got=$(steps --event workflow_dispatch --ref refs/heads/feature --input every-job=true --verdicts false)
check "a dispatch of a branch given every-job runs all $gated" "$(is "$(running "$got" | grep -c . || true)" "$gated")"
got=$(steps --event schedule --verdicts false)
check "a scheduled run runs all $gated" "$(is "$(running "$got" | grep -c . || true)" "$gated")"
got=$(steps --event pull_request --verdicts false --changes-result failure)
check "a run whose changes failed runs all $gated" "$(is "$(running "$got" | grep -c . || true)" "$gated")"

# A dispatch of a branch runs its filter step over its diff with its merge base with main
# (.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job),
# so the list it hands on is that step's, as a merge group's is; every run that selects every job
# skips the step and hands on `all`.
echo "case: a dispatch of a branch hands on the filter step's list; a dispatch of main, a tag, every-job and a scheduled run hand on all"
two=(--verdicts false --verdict test=true --verdict release_push_test=true --verdict ci_tools_test=true)
got=$(outputs --event workflow_dispatch --ref refs/heads/feature "${two[@]}")
queued=$(outputs --event merge_group "${two[@]}")
check "a dispatch of a branch: the list a merge group with the same verdicts hands on" \
  "$(is "$(value "$got" matched_filters)" "$(value "$queued" matched_filters)")"
check "  which names the filters that matched, test, release_push_test and ci_tools_test" \
  "$(is "$(python3 -c 'import json, sys; print(" ".join(sorted(json.loads(sys.argv[1]))))' "$(value "$got" matched_filters)")" \
    "ci_tools_test release_push_test test")"
got=$(steps --event workflow_dispatch --ref refs/heads/feature --verdicts false --verdict test=true --verdict release_push_test=true)
check "  and the test job runs that filter's step alone" "$(is "$(running "$got")" "Test release scripts")"
check "a dispatch of main: all" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/heads/main "${two[@]}")" matched_filters)" all)"
check "a dispatch of a branch given every-job: all" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/heads/feature --input every-job=true "${two[@]}")" matched_filters)" all)"
check "a dispatch of a tag: all" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/tags/v1 "${two[@]}")" matched_filters)" all)"
check "a scheduled run: all" \
  "$(is "$(value "$(outputs --event schedule "${two[@]}")" matched_filters)" all)"

echo "case: a step whose list read drops its quotes runs on a filter whose name holds its own"
broken=$(copy_with "$work/no-quotes" ci-job-test.yaml "contains(inputs.matched-filters, '\"ci_tools_test\"')" \
  "contains(inputs.matched-filters, 'ci_tools_test')")
got=$(steps_of "$broken" --event pull_request --verdicts false --verdict test=true --verdict mirror_ci_tools_test=true)
check "ci_tools_test's step runs on mirror_ci_tools_test alone" \
  "$(is "$(running "$got" | grep -cx 'Test the tool fetch helper' || true)" 1)"

echo "case: a step whose list read names another filter is skipped when its own matched"
broken=$(copy_with "$work/misnamed" ci-job-test.yaml "'\"release_push_test\"'" "'\"release_push_tset\"'")
got=$(steps_of "$broken" --event pull_request --verdicts false --verdict test=true --verdict release_push_test=true)
check "Test release scripts stays skipped" "$(is "$(running "$got")" "")"

echo "case: tooling-checks, the file's other caller, runs its guides step on guide_layout alone"
# The file holds one job per caller, each `if: inputs.job == '<id>'`: each caller is read for its
# own job's steps, and the test job's harness gates are none of tooling-checks'.
tooling=$("$script_dir/ci_router_outputs.py" "$repo/.github/workflows/ci.yaml" --filters "$filters" --steps tooling-checks \
  --event pull_request --verdicts false --verdict tooling_checks=true | sort)
check "it reads one gated step" "$(is "$(grep -c . <<<"$tooling")" 1)"
check "skipped when guide_layout did not match" "$(is "$(running "$tooling")" "")"
tooling=$("$script_dir/ci_router_outputs.py" "$repo/.github/workflows/ci.yaml" --filters "$filters" --steps tooling-checks \
  --event pull_request --verdicts false --verdict tooling_checks=true --verdict guide_layout=true | sort)
check "and run when it did" "$(is "$(running "$tooling")" "Check the guides' semantic line breaks")"
got=$(steps --event pull_request --verdicts false --verdict test=true --verdict guide_layout=true)
check "while the test job runs none of its harnesses on guide_layout" "$(is "$(running "$got")" "")"

echo "case: a list that is not all on a run that selects every job skips every step it gates there"
broken=$(copy_with "$work/no-all" ci.yaml "steps.scope.outputs.every_job && 'all'" "steps.scope.outputs.every_job && '[]'")
got=$(steps_of "$broken" --event workflow_dispatch --ref refs/heads/main --verdicts false)
check "a dispatch of main then runs none of them" "$(is "$(running "$got")" "")"

echo "case: a list still all on every dispatch fails the branch case"
# The term before the every-job one: a dispatch of a branch would run every harness its diff
# does not reach, where the merge group runs only those it reaches.
broken=$(copy_with "$work/list-every-dispatch" ci.yaml "matched_filters: \${{ steps.scope.outputs.every_job && 'all'" \
  "matched_filters: \${{ github.event_name == 'workflow_dispatch' && 'all'")
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature "${two[@]}")
check "a dispatch of a branch then hands on all" "$(is "$(value "$got" matched_filters)" all)"
got=$(steps_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts false --verdict test=true --verdict release_push_test=true)
check "  and runs all $gated gated steps, not its filter's alone" "$(is "$(running "$got" | grep -c . || true)" "$gated")"

# When the filters cannot be computed, ci-filters-generate.sh hands the paths filter a fallback
# file whose every filter is '**', named from the changes job's outputs. No step's filter read out
# of the list is among them, so the list must be `all` there, which the script's every_filter output
# makes it. The fallback here is the real script's, over this repository's ci.yaml, in a tree whose
# check-ci-filters.sh fails on purpose, as one whose go cannot run does.
fallback_tree="$work/fallback-tree"
mkdir -p "$fallback_tree/.github/scripts" "$fallback_tree/.github/workflows"
cp "$script_dir/ci-filters-generate.sh" "$fallback_tree/.github/scripts/"
printf '#!/bin/sh\necho "check-ci-filters.sh: failing on purpose" >&2\nexit 1\n' > "$fallback_tree/.github/scripts/check-ci-filters.sh"
chmod +x "$fallback_tree/.github/scripts/check-ci-filters.sh"
cp "$repo/.github/workflows/ci.yaml" "$fallback_tree/.github/workflows/ci.yaml"
: > "$work/fallback.out"
GITHUB_OUTPUT="$work/fallback.out" CI_FILTERS_BASE='' \
  "$fallback_tree/.github/scripts/ci-filters-generate.sh" "$work/fallback.yaml" >/dev/null 2>&1 || true
# fallen <workflow> <argument>...: steps_of over the fallback file and the outputs the script wrote.
fallen() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --filters "$work/fallback.yaml" \
    --step-outputs generate="$work/fallback.out" "$@" | sort
}

echo "case: on a merge group whose filters fell open, every step gated on the list runs"
check "the script wrote a fail-open file" "$(contains "$(head -1 "$work/fallback.yaml")" '^# FAIL-OPEN: ')"
check "it holds no filter named changes, under which the paths filter writes no list" \
  "$(is "$(grep -c '^changes:$' "$work/fallback.yaml" || true)" 0)"
check "and its step output says so" "$(is "$(cat "$work/fallback.out")" "every_filter=true")"
got=$(fallen "$repo/.github/workflows/ci.yaml" --event merge_group)
check "the list is all" "$(is "$(value "$got" matched_filters)" all)"
check "the test job is selected" "$(is "$(value "$got" test)" true)"
got=$(fallen "$repo/.github/workflows/ci.yaml" --event merge_group --steps test)
check "the test job runs all $gated of its gated steps" "$(is "$(running "$got" | grep -c . || true)" "$gated")"
got=$(fallen "$repo/.github/workflows/ci.yaml" --event merge_group --steps tooling-checks)
check "and tooling-checks its guides step" "$(is "$(running "$got")" "Check the guides' semantic line breaks")"
got=$(fallen "$repo/.github/workflows/ci.yaml" --event workflow_dispatch --ref refs/heads/feature --steps test)
check "and so does a dispatch of a branch whose filters fell open" "$(is "$(running "$got" | grep -c . || true)" "$gated")"

echo "case: a list that reads no fall-open term skips every step it gates on a fallback file"
broken=$(copy_with "$work/no-fall-open" ci.yaml " || steps.generate.outputs.every_filter == 'true' && 'all'" "")
got=$(fallen "$broken" --event merge_group --steps test)
check "none of them runs" "$(is "$(running "$got")" "")"

echo "case: an approval's run evaluates every output"
# The comparisons below diff two lists; two empty lists would compare equal, so this reads the
# review run's list on its own first.
review_lines=$(outputs --event pull_request_review | wc -l)
check "as many outputs as a merge group's" \
  "$(is "$review_lines" "$(outputs --event merge_group | wc -l)")"
check "and more than fifty" "$(is "$((review_lines > 50))" 1)"

# verdicts_half <0|1>: a --verdict argument for every filter of the computed filters, every
# other one true (starting at the first for 0, the second for 1), so the comparisons below cover
# each filter both ways.
verdicts_half() {
  local at=0 name
  for name in "${names[@]}"; do
    if [ $(((at + $1) % 2)) -eq 0 ]; then echo "--verdict $name=true"; else echo "--verdict $name=false"; fi
    at=$((at + 1))
  done
}
# review_differs <workflow> <argument>...: each output a pull_request_review run, the event
# .github/workflows/large-pr-lanes.yaml calls ci.yaml under, holds differently from a merge
# group with the same paths verdicts, as the review run's `name=value`, on one line.
review_differs() {
  local workflow=$1
  shift
  { diff <(outputs_of "$workflow" --event pull_request_review "$@") \
    <(outputs_of "$workflow" --event merge_group "$@") || true; } | sed -n 's/^< //p' | tr '\n' ' '
}

echo "case: an approval's run selects, value for value, what a merge group selects"
# .github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head: the
# approval-time run of a large pull request is ci.yaml called on pull_request_review, and it
# must run exactly the slow suites the change's paths select, beside every fast job.
check "every filter yes" "$(is "$(review_differs "$repo/.github/workflows/ci.yaml" --verdicts true)" "")"
check "every filter no" "$(is "$(review_differs "$repo/.github/workflows/ci.yaml" --verdicts false)" "")"
mapfile -t half0 < <(verdicts_half 0)
mapfile -t half1 < <(verdicts_half 1)
check "the halves name every filter" "$(is "$((${#half0[@]} > 50))" 1)"
# shellcheck disable=SC2068 # each element is `--verdict name=value`, split on purpose
check "every other filter yes" "$(is "$(review_differs "$repo/.github/workflows/ci.yaml" ${half0[@]})" "")"
# shellcheck disable=SC2068 # as above
check "the other half yes" "$(is "$(review_differs "$repo/.github/workflows/ci.yaml" ${half1[@]})" "")"
got=$(outputs --event pull_request_review --verdicts false --verdict "${held[0]}=true")
check "one slow suite's paths alone turn on that suite" "$(is "$(value "$got" "${held[0]}")" true)"
check "and no other slow suite" \
  "$(is "$(not_value "$repo/.github/workflows/ci.yaml" false --event pull_request_review --verdicts false --verdict "${held[0]}=true" | tr '\n' ' ')" "${held[0]} ")"
check "full-ci on the pull request turns on no suite its paths did not select" \
  "$(is "$(not_value "$repo/.github/workflows/ci.yaml" false --event pull_request_review --verdicts false --label full-ci | tr '\n' ' ')" "")"

echo "case: an output whose event term admits only the merge group fails the approval case"
broken=$(copy_with "$work/merge-group-only" ci.yaml \
  "(github.event_name != 'pull_request' || contains(github.event.pull_request.labels.*.name, 'lane:pi_legion'))" \
  "(github.event_name == 'merge_group' || contains(github.event.pull_request.labels.*.name, 'lane:pi_legion'))")
check "the copy differs from ci.yaml" "$(is "$(cmp -s "$broken" "$repo/.github/workflows/ci.yaml" && echo same)" "")"
check "a merge group still turns it on" "$(is "$(not_value "$broken" true --event merge_group | tr '\n' ' ')" "")"
check "an approval's run differs from the merge group's on exactly pi_legion" \
  "$(is "$(review_differs "$broken" --verdicts true)" "pi_legion=false ")"

# The statement step's widened lines, read from files ci-filters-generate.sh itself wrote: the
# fail-open file above, and two runs of the real script below, one over a base it cannot read and
# one over a base whose filters differ in envoy_go_race. A change to the words the script writes
# then changes what these cases feed lane-verdicts.py, which names an unknown first line an error.
echo "case: a filter the generator widened is named as widened, never as paths that matched"
statement_of "$ci_yaml" merge_group --filters-file "$work/fallback.yaml"
check "filters that fell open (the generator's fail-open file): the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$merge_group_outputs")" "")"
check "  and all ${#held[@]} say their filter was widened" \
  "$(is "$(lines_with ': runs on this merge_group run: its filter was widened to every path')" "${#held[@]}")"

echo "case: an engine that does not import still has its fail-open file read, and its header is refused"
# The fail-open file is what the generator writes when the filter engine fails, and then the
# engine may not import. The script reads that line without it, and imports the engine only to
# check a computed header, which it then refuses rather than trusts.
# import_error <dir>: `import ci_filter_coverage` run from <dir>: empty when it imports, else its
# failure as lane-verdicts.py names it, `<type>: <message>`, whose message a SyntaxError ends with
# the file and line it names.
import_error() {
  (cd "$1" && python3 -c '
try:
    import ci_filter_coverage
except Exception as error:
    print(f"{type(error).__name__}: {error}")')
}
engine="$work/engine-does-not-import"
mkdir -p "$engine/.github/workflows" "$engine/.github/scripts"
cp "$repo/.github/workflows/ci.yaml" "$engine/.github/workflows/"
cp "${verdicts_modules[@]/#/$script_dir/}" "$engine/.github/scripts/"
# The copy imports before the break is planted, so a module verdicts_modules leaves out fails
# here, by name, rather than as the break.
fresh=$(import_error "$engine/.github/scripts")
check "the fresh copy imports ci_filter_coverage${fresh:+ (it fails: $fresh)}" "$(is "$fresh" "")"
printf '\ndef broken(:\n' >> "$engine/.github/scripts/go_build_tags.py"
check "the copied engine does not import" \
  "$(contains "$(import_error "$engine/.github/scripts")" '^SyntaxError: .*(go_build_tags\.py, line ')"
statement_of "$engine/.github/workflows/ci.yaml" merge_group --filters-file "$work/fallback.yaml"
check "  on its fail-open file the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$merge_group_outputs")" "")"
check "  and all ${#held[@]} say their filter was widened" \
  "$(is "$(lines_with ': runs on this merge_group run: its filter was widened to every path')" "${#held[@]}")"
statement_of "$engine/.github/workflows/ci.yaml" pull_request
check "  on the computed header, which it cannot check, the script exits 1" "$(is "$said_status" 1)"
check "  with one ::error:: naming the import" \
  "$(is "$(grep -c '^::error::lane-verdicts.py: .*importing ci_filter_coverage failed (SyntaxError' <<<"$said" || true)" 1)"
check "  no suite's line says its paths matched" "$(is "$(lines_with 'its paths matched and')" 0)"
check "  and all ${#held[@]} say the widening is UNKNOWN" \
  "$(is "$(lines_with 'whether that filter was widened to every path is UNKNOWN')" "${#held[@]}")"

# generated_tree <dir>: a tree holding the real ci-filters-generate.sh and ci.yaml, whose
# check-ci-filters.sh writes this run's computed filters, so the script goes on to read its base.
generated_tree() {
  mkdir -p "$1/.github/scripts" "$1/.github/workflows"
  cp "$script_dir/ci-filters-generate.sh" "$1/.github/scripts/"
  cp "$repo/.github/workflows/ci.yaml" "$1/.github/workflows/ci.yaml"
  printf '#!/bin/sh\ncp "%s" "$2" && : > "$2.inputs"\n' "$filters" > "$1/.github/scripts/check-ci-filters.sh"
  chmod +x "$1/.github/scripts/check-ci-filters.sh"
}
generated_tree "$work/forced-all-tree"
# No repository at all, so the base commit can be neither read nor fetched.
GIT_DIR="$work/no-such-repository" GITHUB_OUTPUT="$work/forced-all.out" GITHUB_STEP_SUMMARY='' \
  CI_FILTERS_BASE=0123456789abcdef0123456789abcdef01234567 \
  "$work/forced-all-tree/.github/scripts/ci-filters-generate.sh" "$work/forced-all.yaml" >/dev/null 2>&1 || true
check "the script wrote an every-filter FORCED file for a base it cannot read" \
  "$(contains "$(head -1 "$work/forced-all.yaml")" '^# FORCED: every filter matches every path: the base commit 0123456789abcdef0123456789abcdef01234567 cannot be read')"
statement_of "$ci_yaml" pull_request --filters-file "$work/forced-all.yaml"
check "  on it the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$baseline")" "")"
check "  and all ${#held[@]} say their filter was widened and that they do not run on this head" \
  "$(is "$(lines_with ': does not run on this head: its filter was widened to every path')" "${#held[@]}")"

generated_tree "$work/forced-names-tree"
printf '{}\n' > "$work/forced-names-tree/package.json"
gt() { git -C "$work/forced-names-tree" -c user.name=t -c user.email=t@example.com -c commit.gpgsign=false "$@"; }
gt init -q
gt add -A
gt commit -q -m base
forced_base=$(gt rev-parse HEAD)
printf '{"changed": true}\n' > "$work/forced-names-tree/package.json"
gt commit -q -am "a change to a file the filters are computed with"
# The base tree's filters as a push of the base computed them: this run's, with envoy_go_race moved.
mkdir -p "$work/forced-names-base"
echo "$forced_base" > "$work/forced-names-base/commit"
python3 -c '
import sys, yaml
filters = yaml.safe_load(open(sys.argv[1]))
filters["envoy_go_race"] = list(filters["envoy_go_race"]) + ["packages/no-such-package/**"]
yaml.safe_dump(filters, open(sys.argv[2], "w"))' "$filters" "$work/forced-names-base/ci-filters.yaml"
GITHUB_OUTPUT="$work/forced-names.out" GITHUB_STEP_SUMMARY='' CI_FILTERS_BASE="$forced_base" CI_FILTERS_BASE_COMPUTED="$work/forced-names-base" \
  "$work/forced-names-tree/.github/scripts/ci-filters-generate.sh" "$work/forced-names.yaml" >/dev/null 2>&1 || true
check "the script wrote a FORCED file naming envoy_go_race, whose base differs" \
  "$(is "$(head -1 "$work/forced-names.yaml")" "# FORCED: envoy_go_race differ from the base tree's filters, so each matches every path.")"
statement_of "$ci_yaml" pull_request --filters-file "$work/forced-names.yaml"
check "  on it the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$baseline")" "")"
check "  the race suite's line says its filter was widened" \
  "$(contains "$said" '^envoy-go-race: does not run on this head: its filter was widened to every path')"
check "  and the other $((${#held[@]} - 1)) say their paths matched" "$(is "$(lines_with ': does not run on this head: its paths matched')" "$((${#held[@]} - 1))")"

# The sibling's expression is copied from the read-only head of pull request #7207, not fetched
# by the harness. The replacement branch precedes it, including when all its proof inputs exist.
proof_title="github.event_name == 'workflow_dispatch' && inputs.job && format('CI request job={0} pull-request={1} head-sha={2} issue={3} check={4}', inputs.job, inputs.pull-request, inputs.head-sha, inputs.issue, inputs.check) || ''"
extra_inputs=$'      replaces-run:\n        type: string\n      job:\n        type: string\n'
declared=$(copy_with "$work/replacement-inputs" ci.yaml '      attempt:' "${extra_inputs}      attempt:")
proof_inputs="$extra_inputs"
for input in pull-request head-sha issue check; do
  proof_inputs+="      $input:"$'\n        type: string\n'
done
proof=$(copy_with "$work/request-title" ci.yaml '      attempt:' "${proof_inputs}      attempt:" \
  "github.sha) || '' }}\"" "github.sha) || $proof_title }}\"")
proof_args=(--input pull-request=123 --input head-sha="$old" --input issue=ACME-1 --input check=c-proof)
run_name_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --run-name "$@"
}
title="CI replacement: run 47251097814, work test, attempt 1, head $old"
echo "case: title: a replacement run's title is the replacement title whatever else the dispatch names"
check "the tree's expression reads the event inputs" "$(is "$(run_name_of "$ci" "${replacement[@]}")" "$title")"
check "the replacement branch precedes the sibling's request title" \
  "$(is "$(run_name_of "$proof" "${replacement[@]}" "${proof_args[@]}")" "$title")"
echo "case: title: a dispatch with no replaces-run keeps the tree's own run name"
check "none at this head" "$(is "$(run_name_of "$ci" --event workflow_dispatch --input job=test)" "")"
check "the sibling's title on that copy" \
  "$(is "$(run_name_of "$proof" --event workflow_dispatch --input job=test "${proof_args[@]}")" \
    "CI request job=test pull-request=123 head-sha=$old issue=ACME-1 check=c-proof")"
echo "case: title: a pull request keeps no run name"
for workflow in "$ci" "$proof"; do
  check "$workflow" "$(is "$(run_name_of "$workflow" --event pull_request)" "")"
done

echo "case: replacement: two attempts of one work have two keys"
first=$(concurrency_of "$declared" "${replacement[@]}" --run-id 100)
second=$(concurrency_of "$declared" "${replacement[@]}" --input attempt=2 --run-id 101)
check "attempt 1 uses its run id" "$(contains "$first" '^group=ci-run-100 ')"
check "attempt 2 uses its run id" "$(contains "$second" '^group=ci-run-101 ')"
echo "case: replacement: two works of one run have two keys"
check "the second work uses its own run id" \
  "$(contains "$(concurrency_of "$declared" "${replacement[@]}" --input job=daemon-go --run-id 102)" '^group=ci-run-102 ')"
echo "case: replacement: two dispatches with the same inputs have two keys"
check "identical inputs never share a key" \
  "$(contains "$(concurrency_of "$declared" "${replacement[@]}" --run-id 103)" '^group=ci-run-103 ')"
echo "case: replacement: a dispatch that names job and two-builds-previous is keyed on its run id alone"
check "no previous-build suffix" \
  "$(contains "$(concurrency_of "$declared" "${replacement[@]}" --input two-builds-previous="$new" --run-id 104)" '^group=ci-run-104 cancel-in-progress=')"
echo "case: replacement: no key is the merge group's"
merge_key=$(concurrency_of "$declared" --event merge_group --sha "$old")
check "the merge group uses its head" "$(is "$merge_key" "group=ci-$old cancel-in-progress=false ")"
echo "case: replacement: the run name names the run, the work, the attempt and the head"
check "attempt 2 and another work and head are written whole" \
  "$(is "$(run_name_of "$declared" "${replacement[@]}" --input replaces-run=42 --input job=daemon-go --input attempt=2 --sha "$new")" \
    "CI replacement: run 42, work daemon-go, attempt 2, head $new")"
echo "case: replacement: a run that names no job keeps today's key"
for event in pull_request push schedule workflow_dispatch; do
  check "$event" "$(is "$(concurrency_of "$declared" --event "$event" --sha "$old" --run-id 105)" \
    "$(concurrency_of "$ci" --event "$event" --sha "$old" --run-id 105)")"
done
check "a previous build keeps its suffix" \
  "$(is "$(concurrency_of "$declared" --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous="$new")" \
    "group=ci-refs/heads/feature-$new cancel-in-progress=true ")"
check "an ordinary branch dispatch keeps its group" \
  "$(is "$(concurrency_of "$declared" --event workflow_dispatch --ref refs/heads/feature)" \
    "group=ci-refs/heads/feature cancel-in-progress=true ")"
echo "case: replacement: a run that names no replaced run keeps today's run name"
for event in pull_request push schedule workflow_dispatch; do
  check "$event keeps no run name" "$(is "$(run_name_of "$declared" --event "$event")" "")"
done
check "a previous build keeps no run name" \
  "$(is "$(run_name_of "$declared" --event workflow_dispatch --input two-builds-previous="$old")" "")"

echo "case: cancel: the cancel step runs on merge groups and replacements, and skips a pull request, review, schedule or ordinary dispatch"
for event in merge_group schedule workflow_dispatch pull_request pull_request_review; do
  want=false
  [ "$event" != merge_group ] || want=true
  check "$event" "$(is "$(step_if_of "$ci" 'Cancel replaced runs' --event "$event")" "$want")"
done
check "an ordinary queue dispatch with no attempt skips the step" \
  "$(is "$(step_if_of "$ci" 'Cancel replaced runs' --event workflow_dispatch --ref "refs/heads/gh-readonly-queue/main/pr-1-$old")" false)"
check "attempt alone on a queue branch skips the step" \
  "$(is "$(step_if_of "$ci" 'Cancel replaced runs' --event workflow_dispatch --ref "refs/heads/gh-readonly-queue/main/pr-1-$old" --input attempt=1)" false)"
check "replaces-run alone on a queue branch skips the step" \
  "$(is "$(step_if_of "$ci" 'Cancel replaced runs' --event workflow_dispatch --ref "refs/heads/gh-readonly-queue/main/pr-1-$old" --input replaces-run=42)" false)"
check "a replacement run" "$(is "$(step_if_of "$ci" 'Cancel replaced runs' "${replacement[@]}")" true)"
echo "case: cancel: a replacement run runs the cancel step and skips the probe"
check "the cancel step runs" "$(is "$(step_if_of "$declared" 'Cancel replaced runs' "${replacement[@]}")" true)"
check "the probe does not" "$(is "$(step_if_of "$declared" "$probe" --caller test "${replacement[@]}")" false)"
echo "case: cancel: evaluating the cancel step calls nothing"
mkdir -p "$work/no-gh"
cat > "$work/no-gh/gh" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$GH_CALLS"
exit 0
SH
chmod +x "$work/no-gh/gh"
GH_CALLS="$work/gh.calls" PATH="$work/no-gh:$PATH" gh witness
check "the stand-in records a call" "$(is "$(cat "$work/gh.calls")" witness)"
: > "$work/gh.calls"
GH_CALLS="$work/gh.calls" PATH="$work/no-gh:$PATH" outputs --event merge_group > "$work/no-gh-outputs"
check "changes evaluated without running the cancel script" "$(is "$(cat "$work/gh.calls")" "")"

echo "case: probe: the step is the second step of test, after the checkout"
check "its index and the preceding checkout" "$(is "$(python3 - "$repo/.github/workflows/ci-job-test.yaml" "$probe" <<'PY'
import sys, yaml
steps = yaml.safe_load(open(sys.argv[1]))["jobs"]["test"]["steps"]
print(next(i for i, s in enumerate(steps) if s.get("name") == sys.argv[2]) == 1
      and steps[0]["uses"].startswith("actions/checkout@"))
PY
)" True)"
echo "case: probe: the step gives the script the merge group's base and head and no token"
probe_env=$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" --event merge_group --sha "$old" --base "$new" \
  --caller test --step-env "$probe")
check "exactly the base and head; no token or PROBE_PROC" \
  "$(is "$(jq -Sc . <<<"$probe_env")" "$(jq -Scn --arg old "$old" --arg new "$new" \
    '{PROBE_BASE:$new, PROBE_HEAD:$old}')")"
echo "case: probe: a merge group runs the step"
check "merge_group" "$(is "$(step_if_of "$ci" "$probe" --caller test --event merge_group)" true)"
probe_skip_rows "$ci" "$declared"
echo "case: probe: the step's condition reads the merge-group event alone"
check "one event term" "$(is "$(PROBE=$probe yq -r '.jobs.test.steps[] | select(.name == strenv(PROBE)).if' \
  "$repo/.github/workflows/ci-job-test.yaml")" "github.event_name == 'merge_group'")"
echo "case: probe: a diff of .github/ci-probe alone selects test"
mapfile -t probe_verdicts < <(PYTHONPATH="$script_dir" python3 - "$filters" <<'PY'
import sys, yaml
from workflow_paths import PathsFilter
for name, patterns in yaml.safe_load(open(sys.argv[1])).items():
    print(f"{name}={'true' if PathsFilter(patterns, 'some-with-excludes').covers('.github/ci-probe') else 'false'}")
PY
)
args=()
for verdict in "${probe_verdicts[@]}"; do args+=(--verdict "$verdict"); done
check "computed filters select test from that path" \
  "$(is "$(value "$(outputs --event merge_group --verdicts false "${args[@]}")" test)" true)"
echo "case: probe: removing the event guard makes a pull request and a replacement run the step"
# The two rows above, run as they are on copies with the step's guard taken out: one of ci.yaml,
# and one of the declared ci.yaml, for the replacement run.
guard="        if: github.event_name == 'merge_group'"
unguarded=$(copy_with "$work/probe-no-guard" ci-job-test.yaml "$guard" "")
copy_with "$work/probe-no-guard-declared" ci.yaml '      attempt:' "${extra_inputs}      attempt:" > /dev/null
unguarded_declared=$(copy_with "$work/probe-no-guard-declared" ci-job-test.yaml "$guard" "")
status=0
red=$(CI_ROUTER_PROBE_ONLY=1 CI_YAML="$unguarded" CI_REPLACEMENT_YAML="$unguarded_declared" CI_FILTERS_FILE="$filters" bash "$0") ||
  status=$?
printf '%s\n' "$red"
check "the unchanged skip rows are red" \
  "$(is "$status $(contains "$red" '^  FAIL: pull_request$') $(contains "$red" '^  FAIL: workflow_dispatch$')" '1 true true')"

echo "case: changes-outputs: the record step's env equals the job's outputs"
for variant in ordinary fall-open empty; do
  args=(--event merge_group)
  case $variant in
    fall-open) args+=(--step-outputs generate="$work/fallback.out") ;;
    empty) args+=(--verdict typecheck=) ;;
  esac
  expected=$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" "${args[@]}")
  recorded=$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" "${args[@]}" \
    --step-env ./.github/actions/changes-outputs)
  rendered=$(python3 -c 'import json,sys; print("\n".join(k+"="+v for k,v in json.loads(sys.argv[1]).items()))' "$recorded")
  check "$variant: every key and value, empty strings included" "$(is "$rendered" "$expected")"
done

echo "case: ci.yaml: each step of changes that names the token is a pinned action or precedes the first install step"
check "the job, checkout, placement and each token-naming step" "$(is "$(token_reach "$ci")" "")"
echo "case: ci.yaml: changes keeps its 40-minute limit without shortening the cancel"
check "the job limit and its gh-read budget, the cancel limit and its gh-read budget, and the record limit" \
  "$(is "$(python3 - "$ci" <<'PY'
import sys, yaml
job = yaml.safe_load(open(sys.argv[1]))["jobs"]["changes"]
step = next(s for s in job["steps"] if s.get("name") == "Cancel replaced runs")
record = next(s for s in job["steps"] if s.get("uses") == "./.github/actions/changes-outputs")
print(job["timeout-minutes"], job["env"]["JOB_TIMEOUT_MINUTES"], step["timeout-minutes"],
      step["env"]["STEP_TIMEOUT_MINUTES"], record["timeout-minutes"])
PY
)" "40 40 2 2 1")"
echo "case: cancel: without its replaces-run term, a queue dispatch that names attempt alone runs the cancel step"
# The guard the attempt-only case above holds: taken out of a copy, that dispatch runs the step.
broken=$(copy_with "$work/queue-attempt-guard" ci.yaml \
  " && fromJSON(toJSON(github.event.inputs))['replaces-run'] != ''" "")
check "attempt alone on a queue branch then runs it" \
  "$(is "$(step_if_of "$broken" 'Cancel replaced runs' --event workflow_dispatch --ref "refs/heads/gh-readonly-queue/main/pr-1-$old" --input attempt=1)" true)"
echo "case: evaluator: the payload JSON round trip preserves missing and declared replacement inputs"
check "both property spellings retain values and missing properties remain null" \
  "$(is "$(PYTHONPATH="$script_dir" python3 - <<'PY'
from ci_router_outputs import Evaluator
for payload in (None, {}, {"job": "test", "replaces-run": "42", "attempt": "2"}):
    evaluator = Evaluator({"github": {"event": {"inputs": payload}}})
    for name in ("job", "replaces-run", "attempt", "missing"):
        expected = (payload or {}).get(name)
        assert evaluator.evaluate(f"fromJSON(toJSON(github.event.inputs))['{name}']") == expected
        assert evaluator.evaluate(f"fromJSON(toJSON(github.event.inputs)).{name}") == expected
print("true")
PY
)" true)"
echo "case: evaluator: startsWith is modelled"
check "case insensitive, casts scalar values, and keeps null equal to an empty payload input" \
  "$(is "$(PYTHONPATH="$script_dir" python3 - <<'PY'
from ci_router_outputs import Evaluator
e = Evaluator({})
print([e.evaluate(s) for s in ("startsWith('PULL_REQUEST_review', 'pull_request')",
      "startsWith('merge_group', 'pull_request')", "startsWith(123, '12')", "null == ''")])
PY
)" '[True, False, True, True]')"
echo "case: inventory: the job-level concurrency groups of ci.yaml's called workflows are the two that this reading names"
inventory=$(python3 - "$ci" "$repo" <<'PY'
from pathlib import Path
import sys, yaml
ci, root = sys.argv[1:]
document = yaml.safe_load(open(ci))
paths = {j["uses"][2:] for j in document["jobs"].values() if str(j.get("uses", "")).startswith("./")}
for path in sorted(paths):
    for job_id, job in (yaml.safe_load((Path(root) / path).read_text()).get("jobs") or {}).items():
        if "concurrency" in job:
            print(f"{Path(path).name} {job_id}")
PY
)
check "no other job-level group was added" "$(is "$inventory" $'browser-image.yaml build\nworker-image.yaml build')"

# The token row's controls: a token reference before the first install step passes it; one after
# the first install step, a token in the job's env and a checkout that keeps its credential each
# make that same row red.
cancel_text=$(python3 - "$ci" <<'PY'
import sys
text = open(sys.argv[1]).read()
start = text.index("      - name: Cancel replaced runs\n")
end = text.index("\n      # why:", start)
print(text[start:end])
PY
)
late=$(copy_with "$work/token-late" ci.yaml "$cancel_text"$'\n' "" \
  "$generate_run" "$generate_run"$'\n'"$cancel_text")
job_token=$(copy_with "$work/token-job" ci.yaml $'      JOB_TIMEOUT_MINUTES: 40\n' \
  $'      JOB_TIMEOUT_MINUTES: 40\n      GH_TOKEN: ${{ github.token }}\n' \
  $'          GH_TOKEN: ${{ github.token }}\n          STEP_TIMEOUT_MINUTES: 2' '          STEP_TIMEOUT_MINUTES: 2')
token_step=$'      - name: Read a token\n        env:\n          GH_TOKEN: ${{ github.token }}\n        run: echo token\n'
dependency_run='        run: bun install --frozen-lockfile'
read_token=$(copy_with "$work/token-run" ci.yaml "$dependency_run" "$dependency_run"$'\n'"$token_step")
before_token=$(copy_with "$work/token-before-install" ci.yaml '      - name: Install the Go packages/daemon/go.mod names' \
  "${token_step}      - name: Install the Go packages/daemon/go.mod names")
secret_step=${token_step/github.token/secrets.GITHUB_TOKEN}
read_secret=$(copy_with "$work/token-secret" ci.yaml "$dependency_run" "$dependency_run"$'\n'"$secret_step")
before_secret=$(copy_with "$work/secret-before-install" ci.yaml '      - name: Install the Go packages/daemon/go.mod names' \
  "${secret_step}      - name: Install the Go packages/daemon/go.mod names")
echo "case: ci.yaml: a token reference before the first install is allowed without a pull-request guard"
check "github.token before install" "$(is "$(token_reach "$before_token")" "")"
check "secrets.GITHUB_TOKEN before install" "$(is "$(token_reach "$before_secret")" "")"
checkout_text=$'        with:\n          persist-credentials: false\n      # why: .github/ci-notes/ci-job-changes.md#cancel-replaced-runs'
kept=$(copy_with "$work/token-credential" ci.yaml "$checkout_text" \
  '      # why: .github/ci-notes/ci-job-changes.md#cancel-replaced-runs')
for pair in "late:$late" "job-env:$job_token" "github.token:$read_token" "secrets.GITHUB_TOKEN:$read_secret" "credential:$kept"; do
  echo "case: token row negative control ${pair%%:*}: the token row is red"
  status=0
  red=$(CI_ROUTER_TOKEN_ONLY=1 CI_YAML="${pair#*:}" CI_FILTERS_FILE="$filters" bash "$0") || status=$?
  printf '%s\n' "$red"
  check "the unchanged token row fails, and exits 1" \
    "$(is "$status $(contains "$red" "^  FAIL: the token's reach is bounded\$")" '1 true')"
done

# The worker-image job across events and changes, through the job's own if: and ci-ok's verdict.
# outputs_json <outputs text>: what ci_router_outputs.py printed, in its order, as the JSON object
# toJSON(needs.changes.outputs) is. A line that starts `<name>=` begins an output, and any other
# line goes on the value before it, as the filter's own verdicts, JSON over several lines, do.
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
# verdict_needs <outputs JSON> <worker-image result>: the NEEDS the ci-ok job hands ci-ok.sh with
# toJSON(needs), over the jobs its needs: names (ci_ok_needs, read below): changes succeeded with
# those outputs, worker-image ended with the result given, and every other job succeeded. ci-ok
# accepts a success whether changes selected the job or not, and the daily run and a dispatch of
# main select every job, so a skip for the others would fail those runs on them; with their
# success the verdict turns on worker-image alone.
verdict_needs() {
  jq -cn --argjson needs "$ci_ok_needs" --argjson outputs "$1" --arg image "$2" '
    {changes: {result: "success", outputs: $outputs}}
    + ([$needs[] | select(. != "changes")
        | {key: ., value: {result: (if . == "worker-image" then $image else "success" end), outputs: {}}}]
       | from_entries)'
}
# The classes ci-ok-classes.sh reads off ci.yaml, as its --outputs lines, each handed to ci-ok.sh
# under the name ci.yaml's verdict step gives the step output that carries it, one NAME=value
# element each: a class that step hands on under no name reaches no verdict here either.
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
' "$ci" "$("$script_dir/ci-ok-classes.sh" "$ci" --outputs)")
# ci-ok's needs:, read off ci.yaml once, as a JSON array.
ci_ok_needs=$(python3 -c '
import json, sys, yaml
print(json.dumps(yaml.safe_load(open(sys.argv[1]))["jobs"]["ci-ok"]["needs"]))
' "$ci")
# The stand-in GitHub of the verdict runs, which answers the two reads runner-shutdown.sh makes of
# a failed job as gh prints them (ci-ok.test.sh's stand-in holds each route's shape): this run's
# jobs, in which worker-image's build job failed in its own step "Build and push", and that job's
# annotations, none of them a lost runner's line. So a failure of worker-image is read as a
# failure of the job and never as a runner shutdown, and any other call is refused.
mkdir "$work/verdict-bin"
cat > "$work/verdict-bin/gh" <<'GH'
#!/usr/bin/env bash
case "$*" in
  *"repos/o/r/actions/runs/41/jobs?filter=latest&per_page=30"*)
    echo '{"id": 1, "run_id": 41, "name": "worker-image / build", "status": "completed", "conclusion": "failure", "started_at": "2026-12-04T10:00:00Z", "completed_at": "2026-12-04T10:00:09Z", "steps": [{"number": 1, "name": "Set up job", "status": "completed", "conclusion": "success", "started_at": "2026-12-04T10:00:00Z", "completed_at": "2026-12-04T10:00:01Z"}, {"number": 2, "name": "Build and push", "status": "completed", "conclusion": "failure", "started_at": "2026-12-04T10:00:01Z", "completed_at": "2026-12-04T10:00:05Z"}]}' ;;
  *"repos/o/r/check-runs/1/annotations"*) ;;
  *) echo "unexpected gh $*" >&2; exit 2 ;;
esac
GH
chmod +x "$work/verdict-bin/gh"
# image_verdict <event> <outputs JSON> <worker-image result>: ci-ok.sh run as ci.yaml's verdict
# step runs it on that event, over verdict_needs; sets verdict_out and verdict_status. RUNNER_TEMP
# is a directory of this harness's own that holds no replacement file, as a run with no
# replacement is judged.
image_verdict() {
  local needs_json
  needs_json=$(verdict_needs "$2" "$3")
  : > "$work/verdict-summary"
  set +e
  verdict_out=$(env "${verdict_env[@]}" PATH="$work/verdict-bin:$PATH" NEEDS="$needs_json" EVENT="$1" \
    GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GH_RETRY_SECONDS=0 RUNNER_TEMP="$work/verdict-temp" \
    GITHUB_STEP_SUMMARY="$work/verdict-summary" "$script_dir/ci-ok.sh" 2>&1)
  verdict_status=$?
  set -e
}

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

echo "case: the worker-image job runs on a merge group whose change reaches its build, and ci-ok holds it there alone"
# <event>|<ref, or - for the event's own>|<the changed file, or - where every job is selected>|
# <the filter's verdict>|<worker_image's output>|<whether the job's if: runs it>|<the results of
# worker-image ci-ok must fail, beside the one the if: gives>
image_rows=()
for row in "packages/daemon/docker/worker.Dockerfile|true|skipped failure" \
  ".github/workflows/worker-image.yaml|true|" \
  "packages/daemon/internal/prompts/roles/planner.md|true|" \
  ".github/workflows/ci.yaml|true|skipped" \
  ".github/ci-gates/worker-image.py|true|skipped" \
  "packages/daemon/internal/api/acceptance_status_test.go|false|" \
  "packages/daemon/internal/api/testdata/entry-fixtures/20990303030303_pair-add.json|false|"; do
  IFS='|' read -r change verdict fails <<<"$row"
  image_rows+=("merge_group|-|$change|$verdict|$verdict|$verdict|$fails")
  image_rows+=("pull_request|-|$change|$verdict|$verdict|false|")
done
image_rows+=("pull_request_review|-|packages/daemon/docker/worker.Dockerfile|true|true|false|"
  "schedule|-|-|-|true|false|"
  "workflow_dispatch|refs/heads/main|-|-|true|false|"
  "workflow_dispatch|refs/heads/feature|packages/daemon/docker/worker.Dockerfile|true|true|false|")
# The worker_image filter's verdict on each path a row changes, worked out once per path, as the
# changes job's paths-filter step reads it (predicate-quantifier: some-with-excludes).
declare -A image_verdicts=()
while IFS= read -r line; do
  image_verdicts[${line%=*}]=${line##*=}
done < <(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 -c '
import sys, yaml
from workflow_paths import PathsFilter
covers = PathsFilter(yaml.safe_load(open(sys.argv[1]))["worker_image"], "some-with-excludes").covers
for path in dict.fromkeys(row.split("|")[2] for row in sys.argv[2:]):
    if path != "-":
        print(f"{path}={str(covers(path)).lower()}")
' "$filters" "${image_rows[@]}")
for row in "${image_rows[@]}"; do
  IFS='|' read -r event ref change want_verdict want_output want_runs fails <<<"$row"
  args=(--event "$event" --verdicts false)
  label=$event
  if [ "$ref" != - ]; then
    args+=(--ref "$ref")
    label+=" of $ref"
  fi
  if [ "$change" != - ]; then
    verdict=${image_verdicts[$change]-}
    check "$label ($change): the filter's verdict is $want_verdict" "$(is "$verdict" "$want_verdict")"
    args+=(--verdict "worker_image=$verdict")
    label+=" ($change)"
  else
    label+=", every job selected"
  fi
  got=$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" "${args[@]}")
  got_json=$(outputs_json "$got")
  check "$label: worker_image's output is $want_output" "$(is "$(value "$got" worker_image)" "$want_output")"
  job_if=$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" "${args[@]}" --job-if worker-image)
  check "$label: the job's if: $([ "$want_runs" = true ] && echo runs it || echo skips it)" \
    "$(is "$job_if" "runs=$want_runs")"
  image_result=skipped
  [ "$job_if" != runs=true ] || image_result=success
  image_verdict "$event" "$got_json" "$image_result"
  check "$label: ci-ok passes with worker-image $image_result" "$(is "$verdict_status" 0)"
  check "$label:   with no ::error:: line" "$(is "$(contains "$verdict_out" '^::error::')" false)"
  check "$label:   and no job named as not run at this head" "$(is "$(contains "$verdict_out" 'not run at this head')" false)"
  read -r -a fail_results <<<"$fails"
  for image_result in "${fail_results[@]}"; do
    image_verdict "$event" "$got_json" "$image_result"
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
check "a second attempt of a merge group whose change reaches the build skips it" \
  "$(is "$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" --event merge_group --verdicts false \
    --verdict worker_image=true --run-attempt 2 --job-if worker-image)" runs=false)"

summary "ci.yaml's changes outputs turn on what the lane labels and a dispatch's ref and diff name, the statement step says what decided each slow suite, its filter generation is measured against each diff's base, its cancel key cancels only a branch's older dispatch, the test job's steps run on what their filters name, and the worker-image job runs on a merge group whose change reaches its build alone"
