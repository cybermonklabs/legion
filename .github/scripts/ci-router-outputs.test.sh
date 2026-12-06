#!/usr/bin/env bash
# Tests for `.github/workflows/ci.yaml#changes` outputs, jobs, run-name, concurrency and step
# gates, through ci_router_outputs.py, which evaluates this repository's own ci.yaml as GitHub
# would: on a pull-request push the eighteen held-back outputs (the sixteen slow suites' and the two
# browser subsets', dispatch_browser_pr and dispatch_references) are false whatever their paths or
# labels say (no `lane:` label and no `full-ci` label turns any of them on). On an approval's
# pull_request_review run (large-pr-lanes.yaml), every output reads as a merge group's with the
# same paths verdicts. On a workflow_dispatch off refs/heads/main, a request names one job in `job`
# and starts that job, its `needs:`, its wait-in-place producers, `changes` and `ci-ok`, and zero
# unrelated jobs; `every-job` is removed; a dispatch never fails open; non-dispatch runs keep
# today's fail-open sets at every fault point; and dispatch-browser-pr and dispatch-references start
# only on a request of them, while dispatch-browser keeps its full lane wherever its filter selects
# it (the R1 cases at the end).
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
# by, changes' outputs as computed, worker-image's result as its if: gave it, each request-only
# job skipped, and success for every other job ci-ok needs, so the verdict turns on worker-image
# alone. A merge group whose change reaches the build runs the job, and ci-ok fails a skip or a
# failure of it there; every other run skips it, and ci-ok passes. A dispatch of a branch that
# names no job is refused (R1) and runs no worker-image. One case holds that the job's if: skips it
# on that merge group's second attempt, one reads ci.yaml for the job's needs: changes alone, and
# no job but ci-ok needing it, and one holds the queue's replacement of a lost build: it runs the
# job, and worker-image.yaml pushes, records and attests nothing there.
#
# Run from anywhere: .github/scripts/ci-router-outputs.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)
export PYTHONPATH="$script_dir${PYTHONPATH:+:$PYTHONPATH}"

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
import re, sys
from workflow_paths import router
workflow = sys.argv[1]
job = router(workflow).job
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
  local workflow=$1 out rc=0
  shift
  out=$("$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" "$@") || rc=$?
  [ "$rc" -eq 0 ] && printf '%s\n' "$out" | sort || echo "ERROR(exit $rc)"
}
outputs() { outputs_of "$repo/.github/workflows/ci.yaml" "$@"; }
# host: the file ci.yaml's changes job calls, which holds that job's steps and outputs; host_of
# <ci.yaml>: that file beside a ci.yaml, as each tree a case builds holds it.
host="$repo/.github/workflows/ci-job-ci-filters.yaml"
host_of() { echo "${1%/ci.yaml}/ci-job-ci-filters.yaml"; }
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
# held_of <workflow>: the outputs a pull request holds back, one per line, found by the bare hold
# term in each expression's text (ci_router_outputs.py --held-back), so no broken term elsewhere
# can take it out of the set the cases below test.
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

echo "case: exactly the eighteen held-back outputs are held back"
# A count and the names, so an output whose label term is deleted outright fails here by name
# rather than leaving the set. The sixteen slow suites, and the two browser subsets R1 of
# INFRA-7844 holds to a request (dispatch_browser_pr and dispatch_references). A nineteenth adds its
# name to this list. The case's own reading beside it: each output of changes whose expression
# holds the hold term, read with yq, not with ci_router_outputs.py.
gated='daemon_go_tests dispatch_browser dispatch_browser_pr dispatch_memory dispatch_multiprocess dispatch_references dispatch_two_builds envoy_go envoy_go_checks envoy_go_claim_model envoy_go_race envoy_go_race_api envoy_go_race_docs envoy_infra_go envoy_smoke pi_legion step_models_chain test'
held_read=$(yq '.jobs.changes.outputs | to_entries | .[] | select(.value | test("github\.event_name != .pull_request. && steps\.filter\.outputs\.")) | .key' \
  "$host" | sort | tr '\n' ' ')
check "the reader finds ${#held[@]}: ${held[*]}" "$(is "${#held[@]}" 18)"
check "and they are the eighteen" "$(is "$(printf '%s\n' "${held[@]}" | sort | tr '\n' ' ')" "$gated ")"
check "and they are the outputs whose expression holds the hold term, read with yq" \
  "$(is "$(printf '%s\n' "${held[@]}" | sort | tr '\n' ' ')" "$held_read")"
check "dispatch_browser_pr and dispatch_references are among them" \
  "$(is "$(printf '%s\n' "${held[@]}" | grep -cxE 'dispatch_browser_pr|dispatch_references')" 2)"

echo "case: each of them is on for a merge group and for a push, where no label is read"
check "a merge group leaves none off" \
  "$(is "$(not_value "$repo/.github/workflows/ci.yaml" true --event merge_group | tr '\n' ' ')" "")"
check "a push leaves none off" \
  "$(is "$(not_value "$repo/.github/workflows/ci.yaml" true --event push | tr '\n' ' ')" "")"

echo "case: each of them is held off on an unlabelled pull request"
check "none is on" "$(is "$(not_value "$repo/.github/workflows/ci.yaml" false --event pull_request | tr '\n' ' ')" "")"

echo "case: a pull request carrying every lane label and full-ci turns on no held-back output"
all_lane_labels=(--label full-ci)
for name in "${held[@]}"; do all_lane_labels+=(--label "lane:$name"); done
got=$(outputs --event pull_request "${all_lane_labels[@]}")
check "every one of the ${#held[@]} stays off under every lane label and full-ci" \
  "$(is "$(not_value "$repo/.github/workflows/ci.yaml" false --event pull_request "${all_lane_labels[@]}" | tr '\n' ' ')" "")"
check "and every output reads as an unlabelled pull request has it" "$(is "$got" "$baseline")"

echo "case: dispatch_browser_pr and dispatch_references are held off on a pull request, labels or not"
# R1 of INFRA-7844: each takes the pull-request hold term, so ci-ok reads it as not run at this
# head on a pull request, and a merge group reads its filter's own verdict.
for label in lane:dispatch_browser LANE:DISPATCH_BROWSER lane:dispatch_ui full-ci; do
  got=$(outputs --event pull_request --label "$label")
  check "$label leaves dispatch_browser off" "$(is "$(value "$got" dispatch_browser)" false)"
  check "$label leaves dispatch_browser_pr off though its filter matches" "$(is "$(value "$got" dispatch_browser_pr)" false)"
  check "$label leaves dispatch_references off though its filter matches" "$(is "$(value "$got" dispatch_references)" false)"
done
got=$(outputs --event merge_group)
check "a merge group whose filters match turns dispatch_browser_pr on" "$(is "$(value "$got" dispatch_browser_pr)" true)"
check "  and dispatch_references" "$(is "$(value "$got" dispatch_references)" true)"
got=$(outputs --event merge_group --verdict dispatch_browser_pr=false)
check "dispatch_browser_pr is false on a merge group when its own filter does not match" "$(is "$(value "$got" dispatch_browser_pr)" false)"
echo "case: a verdict for a filter the computed filters do not hold is refused, naming their file"
set +e
err=$("$script_dir/ci_router_outputs.py" "$repo/.github/workflows/ci.yaml" --filters "$filters" \
  --event pull_request --verdict no_such_filter=false 2>&1 >/dev/null)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names the verdict and the file" "$(contains "$err" "--verdict no_such_filter=false names no filter of $filters\$")"

# replace_once <name> <file> <text> <replacement> [<text> <replacement>]...: <file> with each <text>
# replaced by its <replacement>, in order, for the copy function <name>. A <text> that the file does
# not hold exactly once, after the pairs before it, and a replacement that is its own text fail,
# naming <name>, the file and the text, since a case run over an unchanged copy would test the file
# as it is.
replace_once() {
  python3 - "$@" <<'PY'
import sys
from pathlib import Path
from workflow_paths import router
name, path, pairs = sys.argv[1], Path(sys.argv[2]), sys.argv[3:]
if not pairs or len(pairs) % 2:
    sys.exit(f"{name}: {path}: give <text> <replacement> pairs, not {len(pairs)} argument(s)")
paths = [path]
if path.name == "ci.yaml":
    hosted = router(path).path
    if hosted != path.resolve():
        paths.append(hosted)
bodies = {p: p.read_text() for p in paths}
for text, replacement in zip(pairs[::2], pairs[1::2]):
    found = [p for p, body in bodies.items() if body.count(text) == 1]
    if len(found) != 1 or replacement == text:
        sys.exit(f"{name}: {path} and its router must hold {text!r} exactly once and change it")
    bodies[found[0]] = bodies[found[0]].replace(text, replacement)
for p, body in bodies.items():
    p.write_text(body)
PY
}

# copy_with <dir> <file> <text> <replacement> [<text> <replacement>]...: a copy of this repository's
# workflows under <dir>, the one named <file> with each <text> replaced by its <replacement>, in
# order (replace_once); echoes the copy's ci.yaml. The changes job's text is ci-job-ci-filters.yaml's,
# the file ci.yaml's changes job calls. It is the one way a case here changes a workflow. A <text>
# that the file does not hold exactly once, after the pairs before it, a replacement that is its own
# text, and a <file> that is no workflow stop the harness, naming the file and the text, since a
# case run over an unchanged copy would test the workflows as they are.
copy_with() {
  local dir=$1 file=$2
  shift 2
  mkdir -p "$dir/.github/workflows"
  [ -e "$dir/.github/workflows/ci.yaml" ] || cp "$repo/.github/workflows/"*.yaml "$dir/.github/workflows/"
  if [ ! -f "$dir/.github/workflows/$file" ]; then
    echo "copy_with: $file is no workflow under .github/workflows, so there is nothing to change" >&2
    return 1
  fi
  replace_once copy_with "$dir/.github/workflows/$file" "$@" || return 1
  echo "$dir/.github/workflows/ci.yaml"
}
# yq_copy <dir> <file> <yq expression>: a copy of the workflows under <dir>, <file> changed by the
# expression (reading strenv() from this shell's exported variables); echoes the copy's <file>.
yq_copy() {
  local file=$2
  mkdir -p "$1/.github/workflows"
  cp "$repo/.github/workflows/"*.yaml "$1/.github/workflows/"
  if [ "$file" = ci.yaml ] && [[ $3 == *".jobs.changes.steps"* || $3 == *".jobs.changes.outputs"* ]]; then
    file=ci-job-ci-filters.yaml
  fi
  yq -i "$3" "$1/.github/workflows/$file" || return 1
  echo "$1/.github/workflows/$2"
}

echo "case: a copy of ci-job-ci-filters.yaml that keeps lane:test on test fails the labelled pull-request case"
if broken=$(copy_with "$work/lane-test-back" ci-job-ci-filters.yaml \
  "test: \${{ steps.scope.outputs.test && 'true' || github.event_name != 'pull_request' && steps.filter.outputs.test || 'false' }}" \
  "test: \${{ steps.scope.outputs.test && 'true' || (github.event_name != 'pull_request' || contains(github.event.pull_request.labels.*.name, 'lane:test')) && steps.filter.outputs.test || 'false' }}"); then
  check "the copy differs from ci-job-ci-filters.yaml" "$(is "$(cmp -s "$(host_of "$broken")" "$host" && echo same)" "")"
  check "the set keeps all ${#held[@]}" "$(is "$(held_of "$broken" | wc -l)" "${#held[@]}")"
  check "lane:test turns test on in the broken copy" \
    "$(is "$(not_value "$broken" false --event pull_request --label lane:test | tr '\n' ' ')" "test ")"
else
  check "copy_with found the new test output expression" false
fi

echo "case: control, a copy whose dispatch_browser_pr has no hold term fails the eighteen"
if broken=$(copy_with "$work/r1-no-pr-hold" ci.yaml \
  "github.event_name != 'pull_request' && steps.filter.outputs.dispatch_browser_pr || 'false'" \
  "steps.filter.outputs.dispatch_browser_pr"); then
  check "the copy's set is 17, not 18" "$(is "$(held_of "$broken" | wc -l)" 17)"
else
  check "copy_with found dispatch_browser_pr's hold term" false
fi
# The changes job's step "Say what decided each slow suite on this run" prints one line for each
# gated output (.github/ci-notes/ci.md#the-changes-job-says-what-decided-each-slow-suite). Whether a
# line says its suite runs is the output's own expression, evaluated over what the step is handed,
# so these cases hand .github/scripts/lane-verdicts.py the env a workflow's step evaluates to
# (--step-env), and hold every line - all eighteen held-back outputs, not one - to the output it is
# about, on a pull request with no label and with labels that turn nothing on, a merge group, a
# dispatch of main, a scheduled run, and filters that say no. A job R1 of INFRA-7844 starts only on
# a request of it (request_only below) is held to a line that never says it runs, since only a
# request of it starts it and the statement step skips on a request. Each case but one runs the
# script once through statement_of, which keeps its exit status and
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
request_only = json.loads(sys.argv[4])
for output, job in request_only.items():
    if job not in jobs.setdefault(output, []):
        jobs[output].append(job)
lines = said.splitlines()
for line in lines:
    if line.startswith("::error::"):
        print(line)
for name in sys.argv[5:]:
    job = ", ".join(jobs[name])
    mine = [l for l in lines if l.startswith(job + ": ")]
    if len(mine) != 1:
        print(f"{job}: {len(mine)} lines")
        continue
    runs = mine[0].startswith(job + ": runs")
    if runs != (outputs.get(name) == "true" and name not in request_only):
        print(f"{job}: the line says {mine[0][len(job) + 2:]!r} and output {name} is {outputs.get(name)}")
' "$said" "$1" "$selected_by" "$request_only" "${held[@]}"
}
lines_with() { grep -cF -- "$1" <<<"$said" || true; }
ci_yaml="$repo/.github/workflows/ci.yaml"
# Each gated job's output as ci-ok reads it off the jobs' if:s, the map lines_hold names each
# output's jobs by.
selected_by=$("$script_dir/ci-ok-classes.sh" "$ci_yaml" | jq -c .selected_by)
# request_only_read <workflow>: the jobs that start only on a request of them, read here off each
# job's `if:`, never off ci-ok's classes: an `if:` that holds the request term with the job's own
# id, `contains(needs.changes.outputs.requested_jobs, '"<id>"')`, as a conjunct of its own (not the
# right side of a dispatch term's `||`, which every run but a request passes), and tests one output
# for 'true'; printed as {output: job}.
request_only_read() {
  python3 - "$1" <<'PY'
import json, re, sys
import yaml
jobs = yaml.safe_load(open(sys.argv[1])).get("jobs") or {}
found = {}
for job_id, job in jobs.items():
    cond = str((job or {}).get("if", ""))
    term = r"(?<!\|\| )contains\(needs\.changes\.outputs\.requested_jobs, '\"" + re.escape(job_id) + r"\"'\)"
    tested = re.findall(r"needs\.changes\.outputs\.([A-Za-z0-9_]+) == 'true'", cond)
    if re.search(term, cond) and len(tested) == 1:
        found[tested[0]] = job_id
print(json.dumps(found, sort_keys=True))
PY
}
request_only=$(request_only_read "$ci_yaml")
# How many held-back outputs select a job that starts only on a request: their lines say so, and
# the other outputs' lines say what they always did.
n_request_only=$(jq -r '. as $ro | [$ARGS.positional[] | select($ro[.] != null)] | length' --args "${held[@]}" <<<"$request_only")
n_plain=$((${#held[@]} - n_request_only))
# The outputs the cases below hold the lines to, beside $baseline: a merge group's.
merge_group_outputs=$(outputs --event merge_group)
held_back_text=", so changes holds it back on pull-request pushes (request it at this head with \`gh workflow run ci.yaml --ref <branch> -f job="
queue_text="; the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection"
# The words of a request-only job's lines: on a pull request after the request command, on another
# run whose output is true, and on a run that selects every job.
request_text="; only a request naming it starts it, never a merge group, a scheduled run or a dispatch of main"
request_elsewhere=", but only a request naming it starts it"
request_every=": does not run, though this run selects every job: only a request naming it starts it"

echo "case: each suite's line is its output, on each run this file starts"
statement_of "$ci_yaml" pull_request
check "a pull request with no label: the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$baseline")" "")"
check "  and all ${#held[@]} say their paths matched and name the request command" \
  "$(is "$(lines_with ": does not run on this head: its paths matched$held_back_text")" "${#held[@]}")"
check "  in the queue's own words, the $n_plain that the queue runs" "$(is "$(lines_with "$queue_text")" "$n_plain")"
check "  and the $n_request_only that start only on a request say so" "$(is "$(lines_with "$request_text")" "$n_request_only")"
check "  naming lane: nowhere" "$(is "$(lines_with 'lane:')" 0)"
check "  naming full-ci nowhere" "$(is "$(lines_with 'full-ci')" 0)"
check "  and it writes no annotation" "$(is "$(grep -c '^::' <<<"$said" || true)" 0)"
statement_of "$ci_yaml" pull_request --label lane:envoy_go_race --label full-ci
check "a pull request with lane:envoy_go_race and full-ci: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event pull_request --label lane:envoy_go_race --label full-ci)")" "")"
check "  and all ${#held[@]} still say they do not run on this head, as without labels" \
  "$(is "$(lines_with ": does not run on this head: its paths matched$held_back_text")" "${#held[@]}")"
statement_of "$ci_yaml" merge_group
check "a merge group: every line is its output" "$(is "$(lines_hold "$merge_group_outputs")" "")"
check "  and the $n_plain that are no request's run there" \
  "$(is "$(lines_with ': runs on this merge_group run: its paths matched')" "$n_plain")"
check "  and the $n_request_only that start only on a request do not" \
  "$(is "$(lines_with ": does not run on this merge_group run: its paths matched$request_elsewhere")" "$n_request_only")"
check "  among them dispatch-browser-pr and dispatch-references, whose paths matched (R1)" \
  "$(is "$(grep -cxE "dispatch-(browser-pr|references): does not run on this merge_group run: its paths matched$request_elsewhere" <<<"$said" || true)" 2)"
statement_of "$ci_yaml" pull_request_review
check "an approval's run: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event pull_request_review)")" "")"
check "  and the $n_plain that are no request's run there" \
  "$(is "$(lines_with ': runs on this pull_request_review run: its paths matched')" "$n_plain")"
check "  and the $n_request_only that start only on a request do not" \
  "$(is "$(lines_with ": does not run on this pull_request_review run: its paths matched$request_elsewhere")" "$n_request_only")"
statement_of "$ci_yaml" pull_request --verdicts false
check "a pull request whose filters say no: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event pull_request --verdicts false)")" "")"
check "  and all ${#held[@]} are not selected" "$(is "$(lines_with ': not selected: its paths did not match')" "${#held[@]}")"
statement_of "$ci_yaml" workflow_dispatch --ref refs/heads/main --verdicts false
check "a dispatch of main: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event workflow_dispatch --ref refs/heads/main --verdicts false)")" "")"
check "  and the $n_plain that are no request's run since the run selects every job" \
  "$(is "$(lines_with ': runs, since this run selects every job')" "$n_plain")"
check "  and the $n_request_only that start only on a request do not" "$(is "$(lines_with "$request_every")" "$n_request_only")"
statement_of "$ci_yaml" schedule --verdicts false
check "a scheduled run: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event schedule --verdicts false)")" "")"
check "  and the $n_plain that are no request's run since the run selects every job" \
  "$(is "$(lines_with ': runs, since this run selects every job')" "$n_plain")"
check "  and the $n_request_only that start only on a request do not" "$(is "$(lines_with "$request_every")" "$n_request_only")"
statement_of "$ci_yaml" workflow_dispatch --ref refs/heads/feature --input job=text-checks
check "a request skips the statement step" "$(is "$said_status" 2)"
check "  naming it skipped" "$(contains "$said_err" 'is skipped, so it is handed no env')"
statement_of "$ci_yaml" workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous=1111111111111111111111111111111111111111
check "the release comparison skips the statement step" "$(is "$said_status" 2)"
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
  check "  no suite's line says its paths matched" "$(is "$(lines_with 'its paths matched,')" 0)"
  check "  all ${#held[@]} say the widening is UNKNOWN" "$(is "$(lines_with 'whether that filter was widened to every path is UNKNOWN')" "${#held[@]}")"
  check "  and each still says what its output does" \
    "$(is "$(lines_hold "$baseline" | grep -c 'the line says' || true)" 0)"
done

echo "case: a statement step that reads another file than the paths filter is refused by the case"
broken=$(copy_with "$work/statement-other-file" ci-job-ci-filters.yaml \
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
  "$(is "$(lines_with ": does not run on this head: its paths matched$held_back_text")" "${#held[@]}")"

echo "case: a step handed the wrong facts says what the outputs do not, and the case fails on it"
broken=$(copy_with "$work/statement-wrong-step" ci-job-ci-filters.yaml \
  'FILTER: ${{ toJSON(steps.filter.outputs) }}' 'FILTER: ${{ toJSON(steps.scope.outputs) }}')
statement_of "$broken" merge_group
check "a step reading another step's outputs: lines that are not their outputs are named" \
  "$(contains "$(lines_hold "$merge_group_outputs")" '^envoy-go-race: the line says')"
if broken=$(copy_with "$work/statement-every-job" ci-job-ci-filters.yaml \
  'SCOPE: ${{ toJSON(steps.scope.outputs) }}' 'SCOPE: '\''{"every_job":"true","envoy_go_race":"true"}'\'''); then
  statement_of "$broken" pull_request
  check "a step told every job runs on a pull request: lines that are not their outputs are named" \
    "$(contains "$(lines_hold "$baseline")" '^envoy-go-race: the line says')"
else
  check "copy_with found SCOPE in the statement step" false
fi
if broken=$(copy_with "$work/statement-pr-runs" ci-job-ci-filters.yaml \
  "envoy_smoke: \${{ steps.scope.outputs.envoy_smoke && 'true' || github.event_name != 'pull_request' && steps.filter.outputs.envoy_smoke || 'false' }}" \
  "envoy_smoke: \${{ steps.scope.outputs.envoy_smoke && 'true' || (github.event_name != 'pull_request' || github.event_name == 'pull_request') && steps.filter.outputs.envoy_smoke || 'false' }}"); then
  statement_of "$broken" pull_request
  check "an output that stays true on a pull request: its line is an ::error::" \
    "$(contains "$said" '^::error::envoy-smoke: output envoy_smoke is true on this pull request, where changes holds slow suites back')"
  check "  and the script exits non-zero on it" "$(is "$said_status" 1)"
else
  check "copy_with found the new envoy_smoke output expression" false
fi
printf 'not json' > "$work/bad-scope"
said_by=script
set +e
said=$(GITHUB_EVENT_NAME=pull_request SCOPE="$(cat "$work/bad-scope")" FILTERS_FILE="$filters" \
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
cp "$ci_yaml" "$host" "$bytecode_tree/.github/workflows/"
left=$(unset PYTHONDONTWRITEBYTECODE
  statement_of "$bytecode_tree/.github/workflows/ci.yaml" pull_request
  echo "exit $said_status, $([ -e "$bytecode_tree/.github/scripts/__pycache__" ] && echo a || echo no) __pycache__")
check "a run in a fresh copy with PYTHONDONTWRITEBYTECODE unset: the script exits 0 and leaves no __pycache__ beside it" \
  "$(is "$left" "exit 0, no __pycache__")"

echo "case: an output whose event term is broken stays in the set and fails the merge-group case"
if broken=$(copy_with "$work/no-event" ci-job-ci-filters.yaml \
  "github.event_name != 'pull_request' && steps.filter.outputs.envoy_go_race || 'false'" \
  "github.event_name != 'pull_request' && github.event_name != 'merge_group' && steps.filter.outputs.envoy_go_race || 'false'"); then
  check "the copy differs from ci-job-ci-filters.yaml" "$(is "$(cmp -s "$(host_of "$broken")" "$host" && echo same)" "")"
  check "the set keeps all ${#held[@]}" "$(is "$(held_of "$broken" | wc -l)" "${#held[@]}")"
  check "a merge group leaves exactly envoy_go_race off" \
    "$(is "$(not_value "$broken" true --event merge_group | tr '\n' ' ')" "envoy_go_race ")"
else
  check "copy_with found envoy_go_race hold term" false
fi

echo "case: an output that reads the labels through the whole pull request is refused, never missed"
broken=$(copy_with "$work/whole-pr" ci-job-ci-filters.yaml \
  "steps.filter.outputs.envoy_smoke" \
  "contains(toJSON(github.event.pull_request), 'envoy_smoke')")
check "the copy differs from ci-job-ci-filters.yaml" "$(is "$(cmp -s "$(host_of "$broken")" "$host" && echo same)" "")"
set +e
err=$("$script_dir/ci_router_outputs.py" "$broken" --filters "$filters" --event pull_request 2>&1 >/dev/null)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names envoy_smoke and the read" \
  "$(contains "$err" 'output envoy_smoke: context github.event.pull_request is outside the modelled contexts')"

ci="$repo/.github/workflows/ci.yaml"
# selecting <outputs>: the outputs that select a job, as `name=value`, one per line: every output
# but filter_verdicts, matched_filters, ref_is_main, requested_jobs, refusal, same_head_run and the
# replacement run's two bases, merge_group_base and merge_group_event_base.
selecting() { grep -E '^[a-z0-9_]+=' <<<"$1" | grep -Ev '^(base|filter_verdicts|matched_filters|ref_is_main|requested_jobs|refusal|same_head_run|merge_group_base|merge_group_event_base)=' || true; }
# on_of / off_of <outputs>: the selecting outputs that are 'true' / not 'true', space-separated.
on_of() { selecting "$1" | sed -n 's/=true$//p' | tr '\n' ' '; }
off_of() { selecting "$1" | grep -v '=true$' | cut -d= -f1 | tr '\n' ' ' || true; }
# How many outputs select a job, read from the file itself, so a case that reads fewer fails.
n_selecting=$(python3 -c 'import sys,yaml; outs=yaml.safe_load(open(sys.argv[1]))["jobs"]["changes"]["outputs"]; print(len(set(outs)-{"base","filter_verdicts","matched_filters","ref_is_main","requested_jobs","refusal","same_head_run","merge_group_base","merge_group_event_base"}))' "$host")
mapfile -t names < <(python3 -c 'import sys, yaml; print("\n".join(yaml.safe_load(open(sys.argv[1]))))' "$filters")

echo "case: a dispatch of main selects every job, whatever each filter says"
got=$(outputs --event workflow_dispatch --ref refs/heads/main --verdicts false)
check "it reads all $n_selecting outputs that select a job" "$(is "$(selecting "$got" | wc -l)" "$n_selecting")"
check "every one of them is true" "$(is "$(off_of "$got")" "")"
check "ref_is_main is true" "$(is "$(value "$got" ref_is_main)" true)"
check "filter_verdicts is {}, the filter step skipped" "$(is "$(value "$got" filter_verdicts)" "{}")"
check "requested_jobs is empty" "$(is "$(value "$got" requested_jobs)" "")"
check "refusal is empty" "$(is "$(value "$got" refusal)" "")"

echo "case: a scheduled run selects every job, whatever each filter says"
# GitHub starts it at main's tip with no input
# (.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).
got=$(outputs --event schedule --verdicts false)
check "it reads all $n_selecting outputs that select a job" "$(is "$(selecting "$got" | wc -l)" "$n_selecting")"
check "every one of them is true" "$(is "$(off_of "$got")" "")"
check "ref_is_main is true" "$(is "$(value "$got" ref_is_main)" true)"
check "filter_verdicts is {}, the filter step skipped" "$(is "$(value "$got" filter_verdicts)" "{}")"
check "requested_jobs is empty" "$(is "$(value "$got" requested_jobs)" "")"

echo "case: a merge group selects each output by its filter"
check "the computed filters hold filters to try" "$(is "$([ "${#names[@]}" -gt 1 ] && echo yes)" yes)"
for parity in 0 1 all none; do
  args=(--verdicts false)
  case $parity in
    all) args=(--verdicts true) ;;
    none) ;;
    *) for i in "${!names[@]}"; do [ $((i % 2)) -ne "$parity" ] || args+=(--verdict "${names[$i]}=true"); done ;;
  esac
  queued=$(outputs --event merge_group "${args[@]}")
  check "filters $parity: all $n_selecting read" "$(is "$(selecting "$queued" | wc -l)" "$n_selecting")"
  case $parity in
    0 | 1) check "filters $parity: some jobs selected and some left off" \
      "$(is "$([ -n "$(on_of "$queued")" ] && [ -n "$(off_of "$queued")" ] && echo both)" both)" ;;
    all) check "filters all: every output that selects a job is true" "$(is "$(off_of "$queued")" "")" ;;
    none) check "filters none: no output that selects a job is true" "$(is "$(on_of "$queued")" "")" ;;
  esac
done

echo "case: ci.yaml declares no every-job input"
set +e
err=$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" --event workflow_dispatch --ref refs/heads/feature \
  --input every-job=true 2>&1 >/dev/null)
status=$?
set -e
check "--input every-job=true exits 2" "$(is "$status" 2)"
check "names every-job as undeclared" "$(contains "$err" 'every-job=true names no workflow_dispatch input this workflow declares')"

echo "case: a round-trips mode changes no router output"
# A dispatch on a branch names one job, so the modes are compared on a request of envoy-go, the
# job ci.yaml hands the input to.
declare -A default_outputs=()
for verdicts in true false; do
  # As in the comparison below, use stdout and leave stderr visible even if outputs fails.
  printf -v "default_outputs[$verdicts]" '%s' \
    "$(outputs --event workflow_dispatch --ref refs/heads/feature --input job=envoy-go --verdicts "$verdicts")"
done
for mode in default plain delay-0.5ms delay-1ms sample-alone; do
  for verdicts in true false; do
    args=(--event workflow_dispatch --ref refs/heads/feature --input job=envoy-go --verdicts "$verdicts")
    check "$mode with filters $verdicts keeps the default outputs" \
      "$(is "$(outputs "${args[@]}" --input round-trips="$mode")" "${default_outputs[$verdicts]}")"
  done
done

echo "case: a dispatch off refs/heads/main without job is refused, turning on no selection output"
for ref in refs/heads/feature refs/heads/Main refs/tags/main refs/tags/v1; do
  got=$(outputs --event workflow_dispatch --ref "$ref" --verdicts true)
  check "$ref: no selecting output is true" "$(is "$(on_of "$got")" "")"
  check "$ref: requested_jobs is []" "$(is "$(value "$got" requested_jobs)" '[]')"
  check "$ref: refusal names no job" "$(contains "$(value "$got" refusal)" 'no job')"
  check "$ref: ref_is_main is false" "$(is "$(value "$got" ref_is_main)" false)"
  check "$ref: matched_filters is empty" "$(is "$(value "$got" matched_filters)" "")"
done

# The commit the base step finds: the merge base with main on a merge group and on a release
# comparison of a branch, the merge commit's first parent on a pull request.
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
  local workflow=$1 out rc=0
  shift
  out=$("$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --filter-step "$@") || rc=$?
  [ "$rc" -eq 0 ] && { grep -v '^filters=' <<<"$out" | tr '\n' ' '; } || echo "ERROR(exit $rc) "
}
filter_step() { filter_step_of "$ci" "$@"; }
# generate_step_of <workflow> <argument>...: the CI_FILTERS_BASE the filter generation is handed,
# its env as the runner evaluates it when that step starts.
generate_step_of() {
  local workflow=$1 out rc=0
  shift
  out=$("$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --generate-step "$@") || rc=$?
  [ "$rc" -eq 0 ] && printf '%s\n' "$out" || echo "ERROR(exit $rc)"
}
echo "case: the filter step runs on a merge group, pull request and approval call, and skips every dispatch and schedule"
check "a dispatch of main skips the step" "$(contains "$(filter_step --event workflow_dispatch --ref refs/heads/main)" '^runs=false ')"
check "an accepted request skips the step" \
  "$(contains "$(filter_step --event workflow_dispatch --ref refs/heads/feature --input job=text-checks)" '^runs=false ')"
check "a refused dispatch of a branch skips the step" \
  "$(contains "$(filter_step --event workflow_dispatch --ref refs/heads/feature)" '^runs=false ')"
check "a refused dispatch of a tag skips the step" "$(contains "$(filter_step --event workflow_dispatch --ref refs/tags/main)" '^runs=false ')"
check "a scheduled run skips the step" "$(contains "$(filter_step --event schedule)" '^runs=false ')"
check "a merge group: base main's commit under it, which the base step finds, never the head of the group ahead; no ref, so its own head_sha" \
  "$(is "$(filter_step --event merge_group --base "$merge_base" --group-base "$group_ahead")" "runs=true base=$merge_base ref= ")"
check "a pull request: neither input, so the API's file list" "$(is "$(filter_step --event pull_request)" "runs=true base= ref= ")"
check "an approval's run: neither input, so the API's file list" "$(is "$(filter_step --event pull_request_review)" "runs=true base= ref= ")"

# A dispatch that names two-builds-previous runs the two-build job alone
# (.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone):
# release-envoy-listener.yaml's at a release's tag, and one of a branch, whichever way the filters
# would say. The scope step exits 1 on main and refuses it beside job.
echo "case: a dispatch that names two-builds-previous selects the two-build job and its Go step alone"
for ref in refs/tags/legion-envoy-v1.2.3 refs/heads/feature; do
  for verdicts in true false; do
    got=$(outputs --event workflow_dispatch --ref "$ref" --input two-builds-previous="$old" --verdicts "$verdicts")
    check "$ref, filters $verdicts: exactly the two" "$(is "$(on_of "$got")" "dispatch_two_builds dispatch_two_builds_go ")"
    check "$ref, filters $verdicts: all $n_selecting read" "$(is "$(selecting "$got" | wc -l)" "$n_selecting")"
    check "$ref, filters $verdicts: requested_jobs is empty" "$(is "$(value "$got" requested_jobs)" "")"
  done
done
check "the filter step is skipped" \
  "$(contains "$(filter_step --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")" '^runs=false ')"
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous= --verdicts true)
check "an empty two-builds-previous with no job is refused" "$(is "$(on_of "$got")|$(value "$got" requested_jobs)" "|[]")"
got=$(outputs --event workflow_dispatch --ref refs/tags/v1 --input two-builds-previous="$old" --input job=text-checks --verdicts true)
check "two-builds-previous beside job is refused" "$(is "$(on_of "$got")|$(value "$got" requested_jobs)" "|[]")"
check "  naming two-builds-previous" "$(contains "$(value "$got" refusal)" 'two-builds-previous')"
status=0
said=$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" --event workflow_dispatch --ref refs/heads/main \
  --input two-builds-previous="$old" 2>&1) || status=$?
check "two-builds-previous on main: scope exits 1" "$(is "$status" 2)"
check "  naming why" "$(contains "$said" 'step scope exited 1: ::error::two-builds-previous runs the two-build job alone')"

echo "case: a two-build output without its flag term, or a filter step that runs, fails the two-build case"
if broken=$(copy_with "$work/two-builds-no-go-term" ci-job-ci-filters.yaml \
  "steps.scope.outputs.dispatch_two_builds_go && 'true' || steps.filter.outputs.dispatch_two_builds_go" \
  "steps.filter.outputs.dispatch_two_builds_go"); then
  got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old" --verdicts false)
  check "no term on the Go output: the Go step's output is off" "$(is "$(on_of "$got")" "dispatch_two_builds ")"
else
  check "copy_with found dispatch_two_builds_go flag term" false
fi
if broken=$(copy_with "$work/two-builds-filter-runs" ci.yaml \
  "if: \${{ !steps.scope.outputs.every_job && !steps.scope.outputs.two_builds_alone && !steps.scope.outputs.requested_jobs && !steps.scope.outputs.same_head_run }}" \
  "if: \${{ !steps.scope.outputs.every_job && !steps.scope.outputs.requested_jobs && !steps.scope.outputs.same_head_run }}"); then
  got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous="$old" --verdicts true)
  check "a filter step that runs: a branch whose filters all say yes then selects all $n_selecting" \
    "$(is "$(on_of "$got" | wc -w)" "$n_selecting")"
else
  check "copy_with found filter step if: with requested_jobs" false
fi

echo "case: the filter generation measures a change against the commit it lands onto"
# The generation holds a change to how the filters are computed against the base tree's filters
# only when it is handed a base (.github/ci-notes/ci.md#the-changes-job-computes-its-filters-when-it-runs):
# a branch's dispatch handed none would select by its own engine alone, where its merge group does not.
# A pull request's base is the first parent of its merge commit, which the base step finds, and never
# the event's base.sha; a merge group's is main's commit under it, which the base step finds too, and
# never the event's base_sha, the head of the group ahead
# (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).
check "a merge group: main's commit under it, which the base step finds, not the event's base_sha, the head of the group ahead" \
  "$(is "$(generate_step_of "$ci" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "filters-base=$merge_base")"
check "a pull request: the first parent the base step finds, not the event's own base" \
  "$(is "$(generate_step_of "$ci" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=$merge_base")"
check "an approval's run (pull_request_review, large-pr-lanes.yaml's call): the same first parent" \
  "$(is "$(generate_step_of "$ci" --event pull_request_review --base "$merge_base" --pull-base "$event_base")" "filters-base=$merge_base")"
check "a dispatch of main: none, since it selects every job" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/main --base "$merge_base")" "filters-base=")"
check "an accepted request: none" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input job=text-checks --base "$merge_base")" "filters-base=")"
check "a refused dispatch of a branch: none" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "filters-base=")"
check "a release comparison on a branch: the merge base the base step finds" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous="$old" --base "$merge_base")" "filters-base=$merge_base")"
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
  "$(is "$(step_if_of "$ci" "$keep_base" --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous="$old" --step-outputs base="$work/base.out")" true)"
check "a merge group whose base step wrote none skips it" \
  "$(is "$(step_if_of "$ci" "$keep_base" --event merge_group --step-outputs base="$work/no-base.out")" false)"
check "a dispatch whose base step wrote none skips it" \
  "$(is "$(step_if_of "$ci" "$keep_base" --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous="$old" --step-outputs base="$work/no-base.out")" false)"
check "a pull request skips it" \
  "$(is "$(step_if_of "$ci" "$keep_base" --event pull_request --step-outputs base="$work/base.out")" false)"
check "an approval's run (pull_request_review) skips it" \
  "$(is "$(step_if_of "$ci" "$keep_base" --event pull_request_review --step-outputs base="$work/base.out")" false)"
check "it is the step right after the base step" "$(is "$(python3 - "$host" "$keep_base" <<'PY'
import sys, yaml
steps = yaml.safe_load(open(sys.argv[1]))["jobs"]["changes"]["steps"]
at = next(i for i, step in enumerate(steps) if step.get("id") == "base")
print(str(steps[at + 1].get("name") == sys.argv[2]).lower())
PY
)" true)"

echo "case: the output base is the base step's commit on a merge group and a dispatch, and empty where that step is skipped"
# A merge group's verdict keeps it as the base_sha of the record of the group's work
# (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against): main's commit under the group,
# which the base step finds, and never the event's base_sha, the head of the group ahead.
check "a merge group: main's commit under it, which the base step finds, not the event's base_sha" \
  "$(is "$(value "$(outputs --event merge_group --base "$merge_base" --group-base "$group_ahead")" base)" "$merge_base")"
check "a dispatch of a branch: the merge base the base step finds" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous="$old" --base "$merge_base")" base)" "$merge_base")"
for skipped in "--event workflow_dispatch --ref refs/heads/main" "--event schedule" \
  "--event workflow_dispatch --ref refs/heads/feature --input job=text-checks"; do
  # shellcheck disable=SC2086 # $skipped is the argument list, split on purpose
  check "$skipped, whose base step is skipped: base is there and empty" \
    "$(is "$(outputs $skipped --base "$merge_base" | grep -c -x 'base=')" 1)"
done

# concurrency_of <workflow> <argument>...: the run's concurrency group and cancel-in-progress.
concurrency_of() {
  local workflow=$1 out rc=0
  shift
  out=$("$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --concurrency "$@") || rc=$?
  [ "$rc" -eq 0 ] && { tr '\n' ' ' <<<"$out"; } || echo "ERROR(exit $rc) "
}
echo "case: a newer dispatch of a branch cancels the older one; a dispatch of main never is"
# Every run but a pull request's queues single, GitHub's default; a pull request's group is R3's
# below ("a pull_request run's group is ci-<number>-<head sha> ...").
check "a pull request keys on its number and its head (forty 2s), never cancels and queues max" \
  "$(is "$(concurrency_of "$ci" --event pull_request)" "group=ci-1-$new cancel-in-progress=false queue=max ")"
check "a merge group keys on its commit and is never cancelled" \
  "$(is "$(concurrency_of "$ci" --event merge_group --sha "$old")" "group=ci-$old cancel-in-progress=false queue=single ")"
check "a dispatch of main keys on its commit and is never cancelled" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/main --sha "$old")" "group=ci-$old cancel-in-progress=false queue=single ")"
check "  so a second dispatch of main at another commit is a group of its own" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/main --sha "$new")" "group=ci-$new cancel-in-progress=false queue=single ")"
check "a dispatch of a branch keys on the branch and cancels" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$old")" "group=ci-refs/heads/feature cancel-in-progress=true queue=single ")"
check "  and a newer dispatch of it at another commit joins that group" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$new")" "group=ci-refs/heads/feature cancel-in-progress=true queue=single ")"
check "  while another branch is another group" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/other)" "group=ci-refs/heads/other cancel-in-progress=true queue=single ")"
check "a branch spelled Main keys on its commit, since the expression ignores case, and is never cancelled" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/Main --sha "$old")" "group=ci-$old cancel-in-progress=false queue=single ")"

echo "case: a scheduled run is a group of its own, keyed on its run id, and is never cancelled"
check "a scheduled run keys on its run id" \
  "$(is "$(concurrency_of "$ci" --event schedule --sha "$old" --run-id 46000000001)" "group=ci-schedule-46000000001 cancel-in-progress=false queue=single ")"
check "  so a second scheduled run at the same commit is another group" \
  "$(is "$(concurrency_of "$ci" --event schedule --sha "$old" --run-id 46000000002)" "group=ci-schedule-46000000002 cancel-in-progress=false queue=single ")"

echo "case: two-build dispatches share a group only with the same ref and previous build"
for ref in refs/tags/legion-envoy-v1.2.3 refs/heads/feature; do
  check "$ref without a previous build keeps its group" \
    "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --sha "$old")" "group=ci-$ref cancel-in-progress=true queue=single ")"
  check "$ref with an empty previous build keeps its group" \
    "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --input two-builds-previous=)" "group=ci-$ref cancel-in-progress=true queue=single ")"
  for sha in "$old" "$new"; do
    check "$ref with previous $old at $sha uses the same separate group" \
      "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --sha "$sha" --input two-builds-previous="$old")" "group=ci-$ref-$old cancel-in-progress=true queue=single ")"
  done
  check "$ref with another previous build uses another group" \
    "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --input two-builds-previous="$new")" "group=ci-$ref-$new cancel-in-progress=true queue=single ")"
done
check "a dispatch of main that names a previous build, which the scope step refuses, is a group of its own at its commit, never cancelled" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/main --sha "$old" --input two-builds-previous="$new")" "group=ci-$old-$new cancel-in-progress=false queue=single ")"
if broken=$(copy_with "$work/concurrency-no-previous" ci.yaml \
  ", inputs.two-builds-previous && '-' || '', inputs.two-builds-previous)" ", '', '')"); then
  check "a group that reads no previous build fails it: a tag's two-build run and one beside another release then share the tag's group" \
    "$(is "$(concurrency_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$new")" "group=ci-refs/tags/legion-envoy-v1.2.3 cancel-in-progress=true queue=single ")"
else
  check "copy_with found two-builds-previous concurrency term" false
fi
echo "case: an output that lost its filter fails the all-filters merge-group case"
if broken=$(copy_with "$work/output-no-filter" ci-job-ci-filters.yaml "typecheck: \${{ steps.scope.outputs.typecheck && 'true' || steps.filter.outputs.typecheck }}" "typecheck: \${{ steps.scope.outputs.typecheck }}"); then
  queued=$(outputs_of "$broken" --event merge_group --verdicts true)
  check "every filter true: a merge group then leaves exactly typecheck off" "$(is "$(off_of "$queued")" "typecheck ")"
else
  check "copy_with found typecheck flag term" false
fi

echo "case: an output still forced on every dispatch fails the refusal case"
if broken=$(copy_with "$work/output-every-dispatch" ci-job-ci-filters.yaml "typecheck: \${{ steps.scope.outputs.typecheck" "typecheck: \${{ github.event_name == 'workflow_dispatch'"); then
  got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts false)
  check "a refused dispatch of a branch then selects exactly typecheck" "$(is "$(on_of "$got")" "typecheck ")"
  check "  which a merge group with the same verdicts does not" \
    "$(is "$(on_of "$(outputs_of "$broken" --event merge_group --verdicts false)")" "")"
else
  check "copy_with found typecheck scope output" false
fi

echo "case: a cancel key without the dispatch arm fails the branch case"
broken=$(copy_with "$work/no-dispatch-key" ci.yaml "github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main' && github.ref || " "")
check "a dispatch of a branch then keys on its commit" \
  "$(contains "$(concurrency_of "$broken" --event workflow_dispatch --ref refs/heads/feature --sha "$old")" "^group=ci-$old ")"

echo "case: a cancel key without the schedule arm fails the scheduled-run case"
broken=$(copy_with "$work/no-schedule-key" ci.yaml "github.event_name == 'schedule' && format('schedule-{0}', github.run_id) || " "")
check "a scheduled run then keys on its commit, the group a dispatch of main at that commit joins" \
  "$(is "$(concurrency_of "$broken" --event schedule --sha "$old" --run-id 46000000001)" "group=ci-$old cancel-in-progress=false queue=single ")"

echo "case: a generation step handed no merge base fails the branch, pull-request and merge-group cases"
# The generation step's own line: the restore of the base's cached filters names the same
# expression in its `if:` and its key. The copy is a generation step that reads the merge group
# event's own base_sha and no step's commit.
broken=$(copy_with "$work/no-merge-base" ci-job-ci-filters.yaml \
  'CI_FILTERS_BASE: ${{ steps.filter-base.outputs.sha }}' \
  'CI_FILTERS_BASE: ${{ github.event.merge_group.base_sha }}')
check "a release comparison on a branch then hands the generation no base" \
  "$(is "$(generate_step_of "$broken" --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous="$old" --base "$merge_base")" "filters-base=")"
check "  nor does a pull request" \
  "$(is "$(generate_step_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=")"
check "  and a merge group hands it the head of the group ahead" \
  "$(is "$(generate_step_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "filters-base=$group_ahead")"

echo "case: a generation step that reads the merge group event's base first fails the merge-group case"
# The copy is a generation step that reads the merge group event's own base_sha first.
broken=$(copy_with "$work/group-event-base" ci-job-ci-filters.yaml \
  'CI_FILTERS_BASE: ${{ steps.filter-base.outputs.sha }}' \
  'CI_FILTERS_BASE: ${{ github.event.merge_group.base_sha || steps.base.outputs.sha }}')
check "a merge group then hands the generation the head of the group ahead" \
  "$(is "$(generate_step_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "filters-base=$group_ahead")"
check "  while a release comparison on a branch still hands the merge base" \
  "$(is "$(generate_step_of "$broken" --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous="$old" --base "$merge_base")" "filters-base=$merge_base")"

echo "case: a filter step that takes no base on a merge group fails the merge-group case"
# paths-filter then reads the event's base_sha, the head of the group ahead.
broken=$(copy_with "$work/filter-group-event-base" ci-job-ci-filters.yaml \
  "(github.event_name == 'merge_group' || steps.scope.outputs.merge_group_base) && steps.filter-base.outputs.sha || ''" "''")
check "a merge group's filter step is then handed no base" \
  "$(is "$(filter_step_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "runs=true base= ref= ")"

echo "case: a generation step that reads the pull request event's base fails the pull-request case"
broken=$(copy_with "$work/event-base" ci-job-ci-filters.yaml \
  'CI_FILTERS_BASE: ${{ steps.filter-base.outputs.sha }}' \
  'CI_FILTERS_BASE: ${{ github.event.pull_request.base.sha || steps.base.outputs.sha }}')
check "a pull request then hands the generation the event's older base" \
  "$(is "$(generate_step_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=$event_base")"

# The base step's condition as the workflow holds it, which the copies below change.
base_if="if: \${{ github.event_name == 'pull_request' || github.event_name == 'pull_request_review' || github.event_name == 'merge_group' || (github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job && !steps.scope.outputs.requested_jobs && !steps.scope.outputs.merge_group_base) }}"
echo "case: a base step that runs on no pull request fails the pull-request case"
if broken=$(copy_with "$work/base-no-pull-request" ci-job-ci-filters.yaml "$base_if" "${base_if/"github.event_name == 'pull_request' || "/}"); then
  check "a pull request then hands the generation no base" \
    "$(is "$(generate_step_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=")"
else
  check "copy_with found base step if:" false
fi

echo "case: a base step that runs on no approval's run fails the approval case"
if broken=$(copy_with "$work/base-no-review" ci-job-ci-filters.yaml "$base_if" "${base_if/"github.event_name == 'pull_request_review' || "/}"); then
  check "an approval's run then hands the generation no base" \
    "$(is "$(generate_step_of "$broken" --event pull_request_review --base "$merge_base" --pull-base "$event_base")" "filters-base=")"
else
  check "copy_with found base step if:" false
fi

echo "case: a base step that runs on no merge group fails the merge-group case"
broken=$(copy_with "$work/base-no-merge-group" ci-job-ci-filters.yaml "$base_if" "${base_if/"github.event_name == 'merge_group' || "/}")
check "a merge group then hands the generation no base" \
  "$(is "$(generate_step_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "filters-base=")"

echo "case: a base step that runs on every dispatch fails the dispatch-of-main case"
# edited-migrations-base.sh exits 2 on a dispatch of main that names no migration-base, which would
# fail the changes job of every bypass check.
if broken=$(copy_with "$work/base-every-dispatch" ci-job-ci-filters.yaml "github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job && !steps.scope.outputs.requested_jobs" \
  "github.event_name == 'workflow_dispatch'"); then
  check "a dispatch of main then runs the base step" \
    "$(is "$(generate_step_of "$broken" --event workflow_dispatch --ref refs/heads/main --base "$merge_base")" "filters-base=$merge_base")"
else
  check "copy_with found base step dispatch guard" false
fi

echo "case: a generation step that starts before the base step is handed no merge base"
# The runner evaluates a step's env: when that step starts, over the outputs of the steps before it
# alone. In this copy the base step comes after the generation step, so on a pull request and on a
# merge group the generation starts while steps.base.outputs.sha is still unwritten, and is handed
# no base, though the base step runs later. A reader that evaluated the env after every step had
# run would hand it the merge base here as in ci-job-ci-filters.yaml's own order; this case fails
# that reader.
base_step=$(cat <<YAML
      # why: ci.md#the-commit-a-change-is-measured-against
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
if broken=$(copy_with "$work/base-after-generation" ci-job-ci-filters.yaml "$base_step"$'\n' "" \
  "$generate_run"$'\n' "$generate_run"$'\n'"$base_step"$'\n'); then
  check "ci-job-ci-filters.yaml's order: a pull request hands the generation the base" \
    "$(is "$(generate_step_of "$ci" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=$merge_base")"
  check "the base step after the generation: a pull request hands it no base" \
    "$(is "$(generate_step_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=")"
  check "  nor does a merge group" \
    "$(is "$(generate_step_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "filters-base=")"
else
  check "copy_with found base step block" false
fi

# step_limits_of <workflow> <argument>...: the changes job's timeout-minutes and
# JOB_TIMEOUT_MINUTES, each step that runs with its own timeout-minutes, and their sum, one line
# each, as --step-limits evaluates them for that event.
step_limits_of() {
  local workflow=$1 out rc=0
  shift
  out=$("$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --step-limits "$@") || rc=$?
  [ "$rc" -eq 0 ] && printf '%s\n' "$out" || echo "ERROR(exit $rc)"
}
# steps_of <--step-limits lines>: the label of each step that runs, each followed by `|`, then
# whether the sum line is those steps' limits added up. The rows read the steps and not the sums,
# so a later change of one step's limit changes the printed sum and fails no row.
steps_of() {
  sed -n 's/^step \(.*\): timeout-minutes=.*/\1|/p' <<<"$1" | tr -d '\n'
  awk -F'timeout-minutes=' '/^step /{split($2, a, " "); s += a[1]} /^sum=/{t = substr($0, 5)}
    END{print (t != "" && s == t + 0) ? "sum adds up" : "sum " t " is not " s}' <<<"$1"
}
echo "case: the changes job keeps main's 40 minutes"
check "changes' timeout-minutes and JOB_TIMEOUT_MINUTES are 40" \
  "$(is "$(step_limits_of "$ci" --event pull_request | sed -n 1p)" "job changes: timeout-minutes=40 JOB_TIMEOUT_MINUTES=40")"
if broken=$(copy_with "$work/changes-45" ci-job-ci-filters.yaml \
  "    timeout-minutes: 40"$'\n' "    timeout-minutes: 45"$'\n' \
  "JOB_TIMEOUT_MINUTES: 40 " "JOB_TIMEOUT_MINUTES: 45 "); then
  check "a ci-job-ci-filters.yaml copy whose changes limit is 45 fails the row" \
    "$(is "$(step_limits_of "$broken" --event pull_request | sed -n 1p)" "job changes: timeout-minutes=45 JOB_TIMEOUT_MINUTES=45")"
else
  check "copy_with found changes' 40 minutes" false
fi

echo "case: --step-limits prints the steps each event runs, and their limits added up"
# The steps every event runs, the cancel act on a queue branch, then the base where one is
# computed, the named filter base, the restore of its cached filters where a base is known, the
# generation and its upload, the paths filter and the statement where the filters decide, and the
# record of the outputs on every run that is no pull request's
# (.github/ci-notes/ci-job-changes.md#the-changes-jobs-timeout-below-the-sum-of-its-steps-own).
limits_checkout='ref|schedule|actions/cache/restore|actions/checkout|'
limits_install='scope|Install the Go packages/daemon/go.mod names|Setup Bun|Install dependencies|'
limits_start=$limits_checkout$limits_install
limits_queue="${limits_checkout}Cancel replaced runs|$limits_install"
limits_generate='generate|Keep the filters this run computed|'
limits_record='./.github/actions/changes-outputs|'
# sum_of <--step-limits lines>: the printed sum alone.
sum_of() { sed -n 's/^sum=//p' <<<"$1"; }
check "a pull request: every step but the cancel act and the record, 45 minutes" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event pull_request)") $(sum_of "$(step_limits_of "$ci" --event pull_request)")" \
    "${limits_start}base|filter-base|actions/cache/restore|${limits_generate}filter|$statement|sum adds up 45")"
check "an approval's call: the same steps and the record, 46 minutes" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event pull_request_review)") $(sum_of "$(step_limits_of "$ci" --event pull_request_review)")" \
    "${limits_start}base|filter-base|actions/cache/restore|${limits_generate}filter|$statement|${limits_record}sum adds up 46")"
queue_ref=refs/heads/gh-readonly-queue/main/pr-1-$old
check "a merge group: every step, the cancel act and base capture among them, 49 minutes" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event merge_group --ref "$queue_ref")") $(sum_of "$(step_limits_of "$ci" --event merge_group --ref "$queue_ref")")" \
    "${limits_queue}base|$keep_base|filter-base|actions/cache/restore|${limits_generate}filter|$statement|${limits_record}sum adds up 49")"
check "the release comparison: all but the paths filter and the statement, with base capture, 43 minutes" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")") $(sum_of "$(step_limits_of "$ci" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")")" \
    "${limits_start}base|$keep_base|filter-base|actions/cache/restore|${limits_generate}${limits_record}sum adds up 43")"
check "a scheduled run: no base, no cached filters and no paths filter, 37 minutes" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event schedule)") $(sum_of "$(step_limits_of "$ci" --event schedule)")" \
    "${limits_start}filter-base|${limits_generate}$statement|${limits_record}sum adds up 37")"
check "the dispatch of main: the same steps, 37 minutes" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event workflow_dispatch --ref refs/heads/main)") $(sum_of "$(step_limits_of "$ci" --event workflow_dispatch --ref refs/heads/main)")" \
    "${limits_start}filter-base|${limits_generate}$statement|${limits_record}sum adds up 37")"
check "a request: no statement either, 36 minutes" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input job=text-checks)") $(sum_of "$(step_limits_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input job=text-checks)")" \
    "${limits_start}filter-base|${limits_generate}${limits_record}sum adds up 36")"
check "a refusal: the same steps, 36 minutes" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event workflow_dispatch --ref refs/heads/feature)") $(sum_of "$(step_limits_of "$ci" --event workflow_dispatch --ref refs/heads/feature)")" \
    "${limits_start}filter-base|${limits_generate}${limits_record}sum adds up 36")"
# A replacement's scope step hands on the recorded bases (and, for job=<id>, the closure), so the
# merge base is skipped and the recorded base's filters are restored.
printf 'merge_group_base=%s\nmerge_group_event_base=%s\n' "$new" "$old" > "$work/limits-replace-changes"
printf 'merge_group_base=%s\nmerge_group_event_base=%s\nrequested_jobs=["test"]\nmatched_filters=all\ntest=true\n' "$new" "$old" \
  > "$work/limits-replace-job"
limits_replacement=(--event workflow_dispatch --ref "$queue_ref" --actor 'github-actions[bot]' --input replaces-run=47251097814 --input attempt=1)
got=$(step_limits_of "$ci" "${limits_replacement[@]}" --input job=changes --step-outputs scope="$work/limits-replace-changes")
check "a replacement of changes: no merge base, the recorded base's filters, 45 minutes" \
  "$(is "$(steps_of "$got") $(sum_of "$got")" \
    "${limits_queue}filter-base|actions/cache/restore|${limits_generate}filter|$statement|${limits_record}sum adds up 45")"
got=$(step_limits_of "$ci" "${limits_replacement[@]}" --input job=test --step-outputs scope="$work/limits-replace-job")
check "a replacement of another job: no merge base, paths filter or statement, 41 minutes" \
  "$(is "$(steps_of "$got") $(sum_of "$got")" \
    "${limits_queue}filter-base|actions/cache/restore|${limits_generate}${limits_record}sum adds up 41")"
# Component accounting only: producer/capture proof remains the unchanged real-writer rows below.
printf 'merge_group_base=%s\nmerge_group_event_base=%s\nevery_job=true\nmatched_filters=all\n' "$new" "$old" \
  > "$work/limits-replace-none"
got=$(step_limits_of "$ci" "${limits_replacement[@]}" --input job=changes --step-outputs scope="$work/limits-replace-none")
check "explicit-none full work: frozen base, no diff filter, sum 42 minutes with a 40-minute job ceiling" \
  "$(is "$(steps_of "$got") $(sum_of "$got")" \
    "${limits_queue}filter-base|actions/cache/restore|${limits_generate}$statement|${limits_record}sum adds up 42")"

echo "case: the router's API leaf identity is read off ci.yaml's caller and the job it calls"
# GitHub names a called job `<caller's name or id> / <called job's name or id>`, so the router's
# check runs are `changes / changes`; the flat `changes` stays for runs made before the move. The
# other leaf of the same file, `changes / ci-filters`, is never named. Negative control: a copy
# whose called changes job carries a name of its own reads that name as the leaf.
check "workflow_paths.py names changes and changes / changes alone" \
  "$(is "$(python3 "$script_dir/workflow_paths.py" "$ci" | jq -c .names)" '["changes","changes / changes"]')"
if leaf_copy=$(yq_copy "$work/leaf-named" ci-job-ci-filters.yaml '.jobs.changes.name = "router"'); then
  check "negative control: a called job named router is the leaf changes / router" \
    "$(is "$(python3 "$script_dir/workflow_paths.py" "${leaf_copy%/*}/ci.yaml" | jq -c .names)" '["changes","changes / router"]')"
else
  check "yq_copy named the called changes job" false
fi

# router_tree <dir> <job> [<jobs>]: a tree under <dir> in this repository's shape: its ci.yaml's
# changes job calls ci-job-ci-filters.yaml beside it, as `job: changes`, and <jobs> follow it (more
# jobs of ci.yaml, at their indent); that file's changes job is `if: inputs.job == 'changes'` and
# <job>, the job's keys at their indent, and the file hands on each output of the job as the
# workflow_call output of the same name. Echoes the tree's ci.yaml.
router_tree() {
  local dir=$1 job=$2 jobs=${3:-}
  mkdir -p "$dir/.github/workflows"
  printf 'jobs:\n  changes:\n    uses: ./.github/workflows/ci-job-ci-filters.yaml\n    with:\n      job: changes\n%s' "$jobs" \
    > "$dir/.github/workflows/ci.yaml"
  python3 - "$dir/.github/workflows/ci-job-ci-filters.yaml" "$job" <<'PY'
import sys

import yaml

path, job = sys.argv[1:3]
outputs = list((yaml.safe_load("changes:\n" + job)["changes"] or {}).get("outputs") or {})
handed = "".join(f"      {name}:\n        value: ${{{{ jobs.changes.outputs.{name} }}}}\n" for name in outputs)
open(path, "w").write("on:\n  workflow_call:\n    inputs:\n      job:\n        type: string\n        required: true\n"
                      + "    outputs:" + ("\n" + handed if outputs else " {}\n")
                      + "jobs:\n  changes:\n    if: inputs.job == 'changes'\n" + job.rstrip("\n") + "\n")
PY
  echo "$dir/.github/workflows/ci.yaml"
}

echo "case: an expression this reader does not model is refused, never read as false"
printf 'f: []\n' > "$work/filters.yaml"
unmodelled_wf=$(router_tree "$work" "$(cat <<'YAML'
    outputs:
      x: ${{ github.actor == 'someone' && 'true' || 'false' }}
YAML
)")
set +e
err=$("$script_dir/ci_router_outputs.py" "$unmodelled_wf" --filters "$work/filters.yaml" --event pull_request 2>&1 >/dev/null)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names the output and the context" "$(contains "$err" 'output x: context github.actor is outside the modelled contexts')"

echo "case: format() writes its values in, reads a doubled brace as one, and refuses a brace it cannot read"
format_wf=$(router_tree "$work/format" "$(cat <<'YAML'
    outputs:
      x: ${{ format('{{{0}}}-{1}-{0}', github.event_name, 2) }}
YAML
)")
check "each value written in, each doubled brace one brace" \
  "$(is "$("$script_dir/ci_router_outputs.py" "$format_wf" --filters "$work/filters.yaml" --event schedule)" "x={schedule}-2-schedule")"
format_brace_wf=$(router_tree "$work/format-brace" "$(cat <<'YAML'
    outputs:
      x: ${{ format('{0}-{1}', github.event_name) }}
YAML
)")
set +e
err=$("$script_dir/ci_router_outputs.py" "$format_brace_wf" --filters "$work/filters.yaml" --event schedule 2>&1 >/dev/null)
status=$?
set -e
check "a number past the values given exits 2" "$(is "$status" 2)"
check "  naming the output and the brace" "$(contains "$err" "output x: format of '{0}-{1}' holds '{1}'")"

# The model's own reading of $GITHUB_OUTPUT and of a failed step, which every case that runs a
# step of the changes job (the scope step among them) relies on. Each case below runs a small
# workflow whose one step writes the records under test, through ci_router_outputs.py itself, and
# reads the outputs back: `whole` is toJSON of the output x, so a CR or a newline in it shows on one
# line as \r or \n. A case that must fail on a broken model runs a copy of it with one exact text
# changed (model_copy), and holds that copy to the exact wrong answer it then gives, so a copy that
# merely crashes passes none of them.
# record_workflow <dir> <run>: a tree under <dir> whose changes job (router_tree) has one step, id w,
# that runs <run>, and three outputs: whole (toJSON of w's x), before (w's y) and later (w's z);
# echoes its ci.yaml.
record_workflow() {
  local dir=$1 run=$2
  router_tree "$dir" "$(
    cat <<'YAML'
    outputs:
      whole: ${{ toJSON(steps.w.outputs.x) }}
      before: ${{ steps.w.outputs.y }}
      later: ${{ steps.w.outputs.z }}
    steps:
      - id: w
        run: |
YAML
    sed 's/^/          /' <<<"$run"
  )"
}
# read_records <model> <workflow> <argument>...: the outputs of that workflow as <model> reads them
# for a pull request, empty when it refuses (its stderr goes to $work/records.err).
read_records() {
  local model=$1 workflow=$2
  shift 2
  "$model" "$workflow" --filters "$work/filters.yaml" --event pull_request "$@" 2>>"$work/records.err" || true
}
# model_copy <dir> <text> <replacement>...: a copy of ci_router_outputs.py under <dir>/.github/scripts
# with what it imports and the stand-in gh beside it, each <text> replaced by its <replacement> in
# order (replace_once); echoes the copy. A <text> that the model does not hold exactly once, and a
# replacement that is its own text, stop the harness, naming the text, as copy_with does for a workflow.
model_copy() {
  local dir=$1
  shift
  mkdir -p "$dir/.github/scripts/testdata"
  cp "$script_dir/ci_router_outputs.py" "$script_dir/ci_ok_classes.py" "$script_dir/ci-ok-classes.jq" \
    "$script_dir/workflow_paths.py" "$dir/.github/scripts/"
  cp -r "$script_dir/testdata/ci-scope" "$dir/.github/scripts/testdata/"
  replace_once model_copy "$dir/.github/scripts/ci_router_outputs.py" "$@"
  echo "$dir/.github/scripts/ci_router_outputs.py"
}
self_model="$script_dir/ci_router_outputs.py"
: > "$work/records.err"

echo "case: a delimiter-form value holding =, a CR or a newline reads back whole"
whole_run=$(cat <<'SH'
printf 'y=first\nx<<DELIM_7\na=b\r\nsecond\rthird\nlast\nDELIM_7\nz=a<<b\n' >> "$GITHUB_OUTPUT"
SH
)
whole_wf=$(record_workflow "$work/record-whole" "$whole_run")
whole_want=$'whole="a=b\\r\\nsecond\\rthird\\nlast"\nbefore=first\nlater=a<<b'
check "the value reads back whole, and the name=value records around it" \
  "$(is "$(read_records "$self_model" "$whole_wf")" "$whole_want")"
broken=$(model_copy "$work/model-no-cr" 'value_lines.append(candidate)' 'value_lines.append(candidate.rstrip("\r"))')
check "a copy that drops the CR ending a line of the value gives that value without it" \
  "$(is "$(read_records "$broken" "$whole_wf")" $'whole="a=b\\nsecond\\rthird\\nlast"\nbefore=first\nlater=a<<b')"
broken=$(model_copy "$work/model-one-line" '"\n".join(value_lines)' '"".join(value_lines)')
check "a copy that joins the lines of the value with nothing gives it on one line" \
  "$(is "$(read_records "$broken" "$whole_wf")" $'whole="a=b\\rsecond\\rthirdlast"\nbefore=first\nlater=a<<b')"
broken=$(model_copy "$work/model-delimiter-first" 'if heredoc_pos != -1 and (eq_pos == -1 or heredoc_pos < eq_pos):' 'if heredoc_pos != -1:')
check "a copy that reads a << after the = as a delimiter reads z as no output" \
  "$(is "$(read_records "$broken" "$whole_wf")" $'whole="a=b\\r\\nsecond\\rthird\\nlast"\nbefore=first\nlater=')"

echo "case: a record cut before its delimiter is dropped"
cut_run=$(cat <<'SH'
printf 'y=kept\nx<<DELIM_7\nunfinished\nvalue\n' >> "$GITHUB_OUTPUT"
SH
)
cut_wf=$(record_workflow "$work/record-cut" "$cut_run")
cut_want=$'whole=""\nbefore=kept\nlater='
check "it is no output, and the complete record before it is kept" \
  "$(is "$(read_records "$self_model" "$cut_wf")" "$cut_want")"
cut_failing_wf=$(record_workflow "$work/record-cut-fails" "$cut_run"$'\nexit 1')
check "a step that fails after writing it has it dropped too, and the record before it kept" \
  "$(is "$(read_records "$self_model" "$cut_failing_wf" --fail-step w)" "$cut_want")"
broken=$(model_copy "$work/model-keeps-cut" 'if closed:' 'if True:')
check "a copy that keeps the lines it read of a cut record gives them as its value" \
  "$(is "$(read_records "$broken" "$cut_wf")" $'whole="unfinished\\nvalue"\nbefore=kept\nlater=')"

echo "case: --fail-step keeps the partial write of a step that fails"
partial_run=$(cat <<'SH'
echo y=1 >> "$GITHUB_OUTPUT"
echo x=2 >> "$GITHUB_OUTPUT"
exit 1
SH
)
partial_wf=$(record_workflow "$work/record-partial" "$partial_run")
check "every record it wrote before it exited reads back" \
  "$(is "$(read_records "$self_model" "$partial_wf" --fail-step w)" $'whole="2"\nbefore=1\nlater=')"
check "and --kept-outputs keeps only the names it lists" \
  "$(is "$(read_records "$self_model" "$partial_wf" --fail-step w --kept-outputs y)" $'whole=""\nbefore=1\nlater=')"
broken=$(model_copy "$work/model-drops-partial" 'allow_nonzero=is_fail' 'allow_nonzero=False')
check "a copy that refuses the failed step as it refuses any other reads nothing" \
  "$(is "$(read_records "$broken" "$partial_wf" --fail-step w)" "")"

echo "case: --kept-outputs none keeps none of what a failed step wrote"
check "the step's records read as unwritten" \
  "$(is "$(read_records "$self_model" "$partial_wf" --fail-step w --kept-outputs none)" $'whole=""\nbefore=\nlater=')"
broken=$(model_copy "$work/model-keeps-all" 'kept_outputs = set()' 'kept_outputs = None')
check "a copy that ignores none keeps all of them" \
  "$(is "$(read_records "$broken" "$partial_wf" --fail-step w --kept-outputs none)" $'whole="2"\nbefore=1\nlater=')"

echo "case: a step that exits non-zero with no --fail-step naming it is refused, and a --fail-step that names no step is"
set +e
err=$("$self_model" "$partial_wf" --filters "$work/filters.yaml" --event pull_request 2>&1 >/dev/null)
status=$?
set -e
check "the step is refused with exit 2" "$(is "$status" 2)"
check "  naming it and its status" "$(contains "$err" '^ci_router_outputs: step w exited 1')"
set +e
err=$("$self_model" "$partial_wf" --filters "$work/filters.yaml" --event pull_request --fail-step no-such-step 2>&1 >/dev/null)
status=$?
set -e
check "a name that matches no step exits 2" "$(is "$status" 2)"
check "  naming it" "$(contains "$err" '^ci_router_outputs: --fail-step no-such-step matches 0 steps of the changes job, not one')"
set +e
err=$("$self_model" "$partial_wf" --filters "$work/filters.yaml" --event pull_request --fail-step w --changes-result failure 2>&1 >/dev/null)
status=$?
set -e
check "--fail-step beside --changes-result exits 2" "$(is "$status" 2)"
check "  saying so" "$(contains "$err" '^ci_router_outputs: --fail-step cannot be used beside --changes-result')"

echo "case: after a failed step, each later step is skipped unless its if: holds a status function that admits a failed job"
later_wf=$(router_tree "$work/record-later" "$(cat <<'YAML'
    outputs:
      plain: ${{ steps.plain.outputs.v }}
      always: ${{ steps.always.outputs.v }}
      failure: ${{ steps.failure.outputs.v }}
      success: ${{ steps.success.outputs.v }}
    steps:
      - id: first
        run: exit 1
      - id: plain
        run: echo v=ran >> "$GITHUB_OUTPUT"
      - id: always
        if: ${{ always() }}
        run: echo v=ran >> "$GITHUB_OUTPUT"
      - id: failure
        if: ${{ failure() }}
        run: echo v=ran >> "$GITHUB_OUTPUT"
      - id: success
        if: ${{ success() }}
        run: echo v=ran >> "$GITHUB_OUTPUT"
YAML
)")
check "a step with no if:, and one with success(), are skipped; one with always(), and one with failure(), run" \
  "$(is "$(read_records "$self_model" "$later_wf" --fail-step first)" \
    $'plain=\nalways=ran\nfailure=ran\nsuccess=')"

# steps_of <workflow> <argument>...: each step of the test job gated on what the changes job hands
# it, as `step=true|false`, sorted, for one event and set of verdicts (ci_router_outputs.py
# --steps), the filter names read from the computed filters; steps <argument>... reads this
# repository's own ci.yaml and ci-job-test.yaml.
steps_of() {
  local workflow=$1 out rc=0
  shift
  out=$("$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --steps test "$@") || rc=$?
  [ "$rc" -eq 0 ] && printf '%s\n' "$out" | sort || echo "ERROR(exit $rc)"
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

echo "case: every gated step runs on a run that selects every job, on a request of test and when changes did not succeed"
got=$(steps --event workflow_dispatch --ref refs/heads/main --verdicts false)
check "a dispatch of main runs all $gated" "$(is "$(running "$got" | grep -c . || true)" "$gated")"
got=$(steps --event workflow_dispatch --ref refs/heads/feature --input job=test --verdicts false)
check "a request of test runs all $gated" "$(is "$(running "$got" | grep -c . || true)" "$gated")"
got=$(steps --event schedule --verdicts false)
check "a scheduled run runs all $gated" "$(is "$(running "$got" | grep -c . || true)" "$gated")"
got=$(steps --event pull_request --verdicts false --changes-result failure)
check "a run whose changes failed runs all $gated" "$(is "$(running "$got" | grep -c . || true)" "$gated")"

echo "case: a merge group hands on the filter step's list; a dispatch of main, a request and a scheduled run hand on all; a refusal hands on none"
two=(--verdicts false --verdict test=true --verdict release_push_test=true --verdict ci_tools_test=true)
queued=$(outputs --event merge_group "${two[@]}")
check "a merge group names the filters that matched, test, release_push_test and ci_tools_test" \
  "$(is "$(python3 -c 'import json, sys; print(" ".join(sorted(json.loads(sys.argv[1]))))' "$(value "$queued" matched_filters)")" \
    "ci_tools_test release_push_test test")"
got=$(steps --event merge_group --verdicts false --verdict test=true --verdict release_push_test=true)
check "  and the test job runs that filter's step alone" "$(is "$(running "$got")" "Test release scripts")"
check "a dispatch of main: all" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/heads/main "${two[@]}")" matched_filters)" all)"
check "a request of test: all" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/heads/feature --input job=test "${two[@]}")" matched_filters)" all)"
check "a scheduled run: all" \
  "$(is "$(value "$(outputs --event schedule "${two[@]}")" matched_filters)" all)"
check "a refused dispatch: empty" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/heads/feature "${two[@]}")" matched_filters)" "")"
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
if broken=$(copy_with "$work/no-all" ci-job-ci-filters.yaml \
  "matched_filters: \${{ steps.scope.outputs.matched_filters ||" \
  "matched_filters: \${{ steps.scope.outputs.matched_filters && '[]' ||"); then
  got=$(steps_of "$broken" --event workflow_dispatch --ref refs/heads/main --verdicts false)
  check "a dispatch of main then runs none of them" "$(is "$(running "$got")" "")"
  got=$(steps_of "$broken" --event workflow_dispatch --ref refs/heads/feature --input job=test --verdicts false)
  check "a request of test then runs none of them" "$(is "$(running "$got")" "")"
else
  check "copy_with found matched_filters scope term" false
fi

echo "case: a list still all on every dispatch fails the refusal case"
if broken=$(copy_with "$work/list-every-dispatch" ci-job-ci-filters.yaml \
  "matched_filters: \${{ steps.scope.outputs.matched_filters" \
  "matched_filters: \${{ github.event_name == 'workflow_dispatch' && 'all' || steps.scope.outputs.matched_filters"); then
  got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature "${two[@]}")
  check "a refused dispatch of a branch then hands on all" "$(is "$(value "$got" matched_filters)" all)"
else
  check "copy_with found matched_filters expression" false
fi
# When the filters cannot be computed, ci-filters-generate.sh hands the paths filter a fallback
# file whose every filter is '**', named from the changes job's outputs. No step's filter read out
# of the list is among them, so the list must be `all` there, which the script's every_filter output
# makes it. The fallback here is the real script's, over this repository's ci.yaml and the file its
# changes job calls, in a tree whose check-ci-filters.sh fails on purpose, as one whose go cannot
# run does.
fallback_tree="$work/fallback-tree"
mkdir -p "$fallback_tree/.github/scripts" "$fallback_tree/.github/workflows"
cp "$script_dir/ci-filters-generate.sh" "$fallback_tree/.github/scripts/"
printf '#!/bin/sh\necho "check-ci-filters.sh: failing on purpose" >&2\nexit 1\n' > "$fallback_tree/.github/scripts/check-ci-filters.sh"
chmod +x "$fallback_tree/.github/scripts/check-ci-filters.sh"
cp "$repo/.github/workflows/ci.yaml" "$host" "$fallback_tree/.github/workflows/"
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
# The filters a fallback file must name: every steps.filter.outputs.<name> the changes job reads, in
# the file ci.yaml's changes job calls, but changes, the action's own list. ci.yaml itself reads
# none since the job's steps moved, so a ci-filters-generate.sh that took the names from it would
# write no file on a failed computation and keep the computed filters on a FORCED run.
host_filter_names=$(python3 -c '
import json, re, sys, yaml
job = yaml.safe_load(open(sys.argv[1]))["jobs"]["changes"]
print("\n".join(sorted(set(re.findall(r"steps\.filter\.outputs\.([A-Za-z0-9_-]+)", json.dumps(job))) - {"changes"})))' "$host")
# every_path_names <filters file>: the names of the file's filters, one a line, sorted, when each
# filter is exactly '**'; `unreadable`, or `not every path: <name>` for the first that is not, else.
every_path_names() {
  python3 -c '
import sys, yaml
try:
    filters = yaml.safe_load(open(sys.argv[1])) or {}
except (OSError, yaml.YAMLError):
    sys.exit(print("unreadable"))
wide = [name for name in sorted(filters) if filters[name] != ["**"]]
print(f"not every path: {wide[0]}" if wide else "\n".join(sorted(filters)))' "$1"
}
echo "case: a computation that fails falls open over every filter the changes job reads, in the file it calls"
check "the changes job reads filters (it reads $(grep -c . <<<"$host_filter_names"))" \
  "$(is "$(($(grep -c . <<<"$host_filter_names") > 40))" 1)"
check "the fail-open file names each of them, every one matching every path" \
  "$(is "$(every_path_names "$work/fallback.yaml")" "$host_filter_names")"
check "  and its step output says every_filter=true" "$(is "$(cat "$work/fallback.out")" "every_filter=true")"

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
got=$(fallen "$repo/.github/workflows/ci.yaml" --event pull_request)
check "a pull request whose filters fell open still holds back every slow suite" \
  "$(is "$(not_value "$repo/.github/workflows/ci.yaml" false --event pull_request --step-outputs generate="$work/fallback.out" | tr '\n' ' ')" "")"
check "  while matched_filters is all" "$(is "$(value "$got" matched_filters)" all)"
got=$(fallen "$repo/.github/workflows/ci.yaml" --event workflow_dispatch --ref refs/heads/feature)
check "a refusal whose filter generation fell back publishes no matched_filters" \
  "$(is "$(value "$got" matched_filters)" "")"

echo "case: a list that reads no fall-open term skips every step it gates on a fallback file, and one without the refusal term publishes all on a refusal"
if broken=$(copy_with "$work/no-fall-open" ci-job-ci-filters.yaml " || !steps.scope.outputs.refusal && steps.generate.outputs.every_filter == 'true' && 'all'" ""); then
  got=$(fallen "$broken" --event merge_group --steps test)
  check "without the fall-open term: none of them runs" "$(is "$(running "$got")" "")"
else
  check "copy_with found matched_filters fall-open term" false
fi
if broken=$(copy_with "$work/no-refusal-guard" ci-job-ci-filters.yaml "!steps.scope.outputs.refusal && steps.generate.outputs.every_filter == 'true' && 'all'" "steps.generate.outputs.every_filter == 'true' && 'all'"); then
  got=$(fallen "$broken" --event workflow_dispatch --ref refs/heads/feature)
  check "without the refusal term: a refusal whose generation fell back publishes all" "$(is "$(value "$got" matched_filters)" all)"
else
  check "copy_with found matched_filters refusal guard" false
fi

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

echo "case: an output whose event term also excludes pull_request_review fails the approval case"
if broken=$(copy_with "$work/merge-group-only" ci-job-ci-filters.yaml \
  "github.event_name != 'pull_request' && steps.filter.outputs.pi_legion" \
  "github.event_name != 'pull_request' && github.event_name != 'pull_request_review' && steps.filter.outputs.pi_legion"); then
  check "the copy differs from ci-job-ci-filters.yaml" "$(is "$(cmp -s "$(host_of "$broken")" "$host" && echo same)" "")"
  check "a merge group still turns it on" "$(is "$(not_value "$broken" true --event merge_group | tr '\n' ' ')" "")"
  check "an approval's run differs from the merge group's on exactly pi_legion" \
    "$(is "$(review_differs "$broken" --verdicts true)" "pi_legion=false ")"
else
  check "copy_with found pi_legion hold term" false
fi
# The statement step's widened lines, read from files ci-filters-generate.sh itself wrote: the
# fail-open file above, and two runs of the real script below, one over a base it cannot read and
# one over a base whose filters differ in envoy_go_race. A change to the words the script writes
# then changes what these cases feed lane-verdicts.py, which names an unknown first line an error.
echo "case: a filter the generator widened is named as widened, never as paths that matched"
statement_of "$ci_yaml" merge_group --filters-file "$work/fallback.yaml"
check "filters that fell open (the generator's fail-open file): the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$merge_group_outputs")" "")"
check "  and all ${#held[@]} say their filter was widened, the $n_plain that are no request's running there" \
  "$(is "$(lines_with ': runs on this merge_group run: its filter was widened to every path')|$(lines_with ": does not run on this merge_group run: its filter was widened to every path, since the filters could not be computed or the change may alter them$request_elsewhere")" "$n_plain|$n_request_only")"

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
cp "$repo/.github/workflows/ci.yaml" "$host" "$engine/.github/workflows/"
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
check "  and all ${#held[@]} say their filter was widened, the $n_plain that are no request's running there" \
  "$(is "$(lines_with ': runs on this merge_group run: its filter was widened to every path')|$(lines_with ": does not run on this merge_group run: its filter was widened to every path, since the filters could not be computed or the change may alter them$request_elsewhere")" "$n_plain|$n_request_only")"
statement_of "$engine/.github/workflows/ci.yaml" pull_request
check "  on the computed header, which it cannot check, the script exits 1" "$(is "$said_status" 1)"
check "  with one ::error:: naming the import" \
  "$(is "$(grep -c '^::error::lane-verdicts.py: .*importing ci_filter_coverage failed (SyntaxError' <<<"$said" || true)" 1)"
check "  no suite's line says its paths matched" "$(is "$(lines_with 'its paths matched,')" 0)"
check "  and all ${#held[@]} say the widening is UNKNOWN" \
  "$(is "$(lines_with 'whether that filter was widened to every path is UNKNOWN')" "${#held[@]}")"

# generated_tree <dir>: a tree holding the real ci-filters-generate.sh, ci.yaml and the file its
# changes job calls, whose check-ci-filters.sh writes this run's computed filters, so the script
# goes on to read its base.
generated_tree() {
  mkdir -p "$1/.github/scripts" "$1/.github/workflows"
  cp "$script_dir/ci-filters-generate.sh" "$1/.github/scripts/"
  cp "$repo/.github/workflows/ci.yaml" "$host" "$1/.github/workflows/"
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
check "  every filter the changes job reads, in the file it calls, matching every path in the file the filter step reads" \
  "$(is "$(every_path_names "$work/forced-all.yaml")" "$host_filter_names")"
check "  while the computed filters stand beside it" "$(is "$(cmp -s "$work/forced-all.computed.yaml" "$filters" && echo same)" same)"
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

# The run name, the concurrency of a request and of browser-image's build, the schedule step, and
# the outputs of each cause of a refusal.
fixtures="$script_dir/testdata/ci-scope"
pr_head=c5688d89eabe6b1b133a0c78401f01656784650c
pr_other=0951aead1a29e342d0fdade721ceaf64cdd9a35c
# The head commit of the open pull request #7207 (commit-pulls-head.json), at which a request on
# another branch names all four values.
pr_tip=d7afa79aa389ee8d3b777275ec956f802ad385a3

run_name_of() {
  local workflow=$1 out rc=0
  shift
  out=$("$script_dir/ci_router_outputs.py" "$workflow" --run-name "$@") || rc=$?
  [ "$rc" -eq 0 ] && printf '%s' "$out" || echo "ERROR(exit $rc)"
}
jobs_of() {
  local workflow=$1 out rc=0
  shift
  out=$("$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --jobs "$@") || rc=$?
  [ "$rc" -eq 0 ] && { printf '%s\n' "$out" | sort | tr '\n' ' '; } || echo "ERROR(exit $rc) "
}
jobs_ci() { jobs_of "$ci" "$@"; }

# scripts_model_copy <dir> <script_file> <text> <replacement>...: a copy of .github/scripts under
# <dir>/.github/scripts with <script_file> changed (replace_once), echoing its ci_router_outputs.py
# so RunRoot uses the changed script.
scripts_model_copy() {
  local dir=$1 file=$2
  shift 2
  mkdir -p "$dir/.github/scripts"
  cp -a "$script_dir/." "$dir/.github/scripts/"
  replace_once scripts_model_copy "$dir/.github/scripts/$file" "$@"
  echo "$dir/.github/scripts/ci_router_outputs.py"
}

echo "case: run-name records the job and the four values on every dispatch that names job, and is empty otherwise"
check "a request's run name holds the job and the four values" \
  "$(is "$(run_name_of "$ci" --event workflow_dispatch --ref refs/heads/legion/INFRA-7684 \
    --input job=test --input pull-request=7154 --input head-sha="$pr_head" --input issue=INFRA-7843 --input check=c-test-at-head)" \
    "CI request job=test pull-request=7154 head-sha=$pr_head issue=INFRA-7843 check=c-test-at-head")"
check "a request with check=q:1 keeps q:1 in its run name" \
  "$(is "$(run_name_of "$ci" --event workflow_dispatch --ref refs/heads/feature \
    --input job=test --input pull-request=7154 --input head-sha="$pr_head" --input issue=INFRA-7843 --input check=q:1)" \
    "CI request job=test pull-request=7154 head-sha=$pr_head issue=INFRA-7843 check=q:1")"
check300=$(printf 'c%.0s' {1..300})
check "a request with a 300-character check id keeps it in its run name" \
  "$(is "$(run_name_of "$ci" --event workflow_dispatch --ref refs/heads/feature \
    --input job=test --input pull-request=7154 --input head-sha="$pr_head" --input issue=INFRA-7843 --input check="$check300")" \
    "CI request job=test pull-request=7154 head-sha=$pr_head issue=INFRA-7843 check=$check300")"
check "a dispatch of exactly refs/heads/main with job=text-checks is titled as a request" \
  "$(is "$(run_name_of "$ci" --event workflow_dispatch --ref refs/heads/main --input job=text-checks)" \
    "CI request job=text-checks pull-request= head-sha= issue= check=")"
check "a request on refs/heads/Main is titled as a request" \
  "$(is "$(run_name_of "$ci" --event workflow_dispatch --ref refs/heads/Main --input job=text-checks)" \
    "CI request job=text-checks pull-request= head-sha= issue= check=")"
check "a dispatch of a branch without job has an empty run name" \
  "$(is "$(run_name_of "$ci" --event workflow_dispatch --ref refs/heads/feature)" "")"
check "a dispatch of main without job has an empty run name" \
  "$(is "$(run_name_of "$ci" --event workflow_dispatch --ref refs/heads/main --input migration-base="$old")" "")"
check "the release comparison has an empty run name" \
  "$(is "$(run_name_of "$ci" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")" "")"
for ev in pull_request merge_group pull_request_review schedule; do
  check "$ev has an empty run name" "$(is "$(run_name_of "$ci" --event "$ev")" "")"
done

echo "case: concurrency gives each dispatch that names a job its own run-id group and cancel-in-progress false"
g1=$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$old" --run-id 47000000001 --input job=test)
g2=$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$old" --run-id 47000000002 --input job=test)
g3=$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$new" --run-id 47000000003 --input job=test)
g4=$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/other --sha "$old" --run-id 47000000004 --input job=test)
g5=$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/Main --sha "$old" --run-id 47000000005 --input job=test)
g6=$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/MAIN --sha "$old" --run-id 47000000006 --input job=test)
check "request 1 keys by its run id and never cancels" "$(is "$g1" "group=ci-request-47000000001 cancel-in-progress=false queue=single ")"
check "two requests of one job at one head never share a group" "$(is "$([ "$g1" != "$g2" ] && echo diff)" diff)"
check "two requests at two heads never share a group" "$(is "$([ "$g1" != "$g3" ] && echo diff)" diff)"
check "two requests on two branches never share a group" "$(is "$([ "$g1" != "$g4" ] && echo diff)" diff)"
check "requests on refs/heads/Main and refs/heads/MAIN never share a group" "$(is "$([ "$g5" != "$g6" ] && echo diff)" diff)"
check "a dispatch of exactly main that names a job keys by its run id and never cancels" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/main --sha "$old" --run-id 47000000007 --input job=text-checks)" \
    "group=ci-request-47000000007 cancel-in-progress=false queue=single ")"
check "a refusal with no job keys as today's dispatch of its ref" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$old" --run-id 47000000008)" \
    "group=ci-refs/heads/feature cancel-in-progress=true queue=single ")"

echo "case: three dispatches of test at one ref and SHA, and two of tool-fallback, never block or cancel each other"
c_running=$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$pr_head" --run-id 48000000001 --input job=test --input head-sha="$pr_head")
c_valid=$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$pr_head" --run-id 48000000002 --input job=test --input head-sha="$pr_head")
c_stale=$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$pr_head" --run-id 48000000003 --input job=test --input head-sha="$pr_other")
check "the three dispatches of test have three groups, none cancelling" \
  "$(is "$(printf '%s\n%s\n%s\n' "$c_running" "$c_valid" "$c_stale" | sort -u | wc -l)|$(grep -c 'cancel-in-progress=false' <<<"$c_running"$'\n'"$c_valid"$'\n'"$c_stale")" "3|3")"
check "the valid request runs test" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/heads/feature --sha "$pr_head" --input job=test --input head-sha="$pr_head")" "changes ci-ok test ")"
check "the stale dispatch is refused and starts no work job" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/heads/feature --sha "$pr_head" --input job=test --input head-sha="$pr_other")" "changes ci-ok ")"
c_fb_valid=$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$pr_head" --run-id 48000000011 --input job=tool-fallback --input head-sha="$pr_head")
c_fb_stale=$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$pr_head" --run-id 48000000012 --input job=tool-fallback --input head-sha="$pr_other")
check "accepted and stale tool-fallback dispatches have two groups" "$(is "$([ "$c_fb_valid" != "$c_fb_stale" ] && echo diff)" diff)"
check "the accepted tool-fallback run starts tool-fallback after ci-images" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/heads/feature --sha "$pr_head" --input job=tool-fallback --input head-sha="$pr_head")" "changes ci-images ci-ok tool-fallback ")"

echo "case: concurrency negative controls fail on broken request group or cancel-in-progress"
if broken=$(copy_with "$work/conc-ref-sha-job" ci.yaml \
  "format('ci-request-{0}', github.run_id)" \
  "format('ci-request-{0}-{1}-{2}', github.ref, github.sha, inputs.job)"); then
  b1=$(concurrency_of "$broken" --event workflow_dispatch --ref refs/heads/feature --sha "$pr_head" --run-id 48000000021 --input job=test --input head-sha="$pr_head")
  b2=$(concurrency_of "$broken" --event workflow_dispatch --ref refs/heads/feature --sha "$pr_head" --run-id 48000000022 --input job=test --input head-sha="$pr_other")
  check "a request keyed by ref, SHA and job puts an accepted request and a stale dispatch in one group" "$(is "$b1" "$b2")"
else
  check "copy_with found request group expression" false
fi
if broken=$(copy_with "$work/conc-request-cancels" ci.yaml \
  "inputs.job == '' && " ""); then
  check "a request whose cancel-in-progress is not guarded cancels in progress" \
    "$(contains "$(concurrency_of "$broken" --event workflow_dispatch --ref refs/heads/feature --sha "$old" --run-id 48000000023 --input job=test)" 'cancel-in-progress=true')"
else
  check "copy_with found request cancel-in-progress guard" false
fi

echo "case: each called job with a concurrency group of its own gives three requests at one SHA three groups"
# Discover with yq every job with a concurrency block in workflows called by requestable jobs.
called_conc_jobs=$(python3 - "$ci" "$repo/.github/workflows" <<'PY'
import subprocess, json, sys
from pathlib import Path
ci = json.loads(subprocess.check_output(["yq", "-o=json", ".", sys.argv[1]], text=True))
wf_dir = Path(sys.argv[2])
excluded = {"changes", "ci-ok", "private-names", "changelog-fragments",
            "worker-image", "pr-title"}
found = []
for jid, job in (ci.get("jobs") or {}).items():
    if jid in excluded or not isinstance(job, dict):
        continue
    uses = str(job.get("uses", ""))
    if not uses.startswith("./.github/workflows/"):
        continue
    called = json.loads(subprocess.check_output(["yq", "-o=json", ".", str(wf_dir / Path(uses).name)], text=True))
    for cjid, cjob in (called.get("jobs") or {}).items():
        if isinstance(cjob, dict) and "concurrency" in cjob:
            found.append(f"{jid}:{cjid}")
print(" ".join(sorted(found)))
PY
)
check "yq finds browser-image:build as the called job with a concurrency of its own" "$(is "$called_conc_jobs" "browser-image:build")"
bg1=$(concurrency_of "$ci" --job browser-image --event workflow_dispatch --ref refs/heads/feature --sha "$old" --run-id 49000000001 --input job=browser-image)
bg2=$(concurrency_of "$ci" --job browser-image --event workflow_dispatch --ref refs/heads/feature --sha "$old" --run-id 49000000002 --input job=browser-image)
bg3=$(concurrency_of "$ci" --job browser-image --event workflow_dispatch --ref refs/heads/feature --sha "$old" --run-id 49000000003 --input job=browser-image)
check "three accepted requests of browser-image at one SHA get three build groups" \
  "$(is "$(printf '%s\n%s\n%s\n' "$bg1" "$bg2" "$bg3" | sed -n 's/.*job\.build\.group=\([^ ]*\).*/\1/p' | sort -u | wc -l)" 3)"
check "browser-image build keeps today's group on a pull request" \
  "$(contains "$(concurrency_of "$ci" --job browser-image --event pull_request --sha "$old")" "job.build.group=browser-image-1 job.build.cancel-in-progress=true")"
check "browser-image build keeps today's group on a merge group" \
  "$(contains "$(concurrency_of "$ci" --job browser-image --event merge_group --sha "$old")" "job.build.group=browser-image-$old job.build.cancel-in-progress=false")"
check "browser-image build keeps today's group on a scheduled run" \
  "$(contains "$(concurrency_of "$ci" --job browser-image --event schedule --sha "$old" --run-id 49000000004)" "job.build.group=browser-image-schedule-49000000004 job.build.cancel-in-progress=false")"
check "browser-image build keeps today's group on the bypass dispatch of main" \
  "$(contains "$(concurrency_of "$ci" --job browser-image --event workflow_dispatch --ref refs/heads/main --sha "$old" --run-id 49000000005)" "job.build.group=browser-image-$old job.build.cancel-in-progress=false")"
check "browser-image build keeps today's group on the release comparison" \
  "$(contains "$(concurrency_of "$ci" --job browser-image --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --sha "$old" --input two-builds-previous="$new")" "job.build.group=browser-image-$old job.build.cancel-in-progress=false")"
bm1=$(concurrency_of "$ci" --job browser-image --event workflow_dispatch --ref refs/heads/main --sha "$old" --run-id 49000000006 --input job=browser-image)
bm2=$(concurrency_of "$ci" --job browser-image --event workflow_dispatch --ref refs/heads/main --sha "$old" --run-id 49000000007 --input job=browser-image)
bmb=$(concurrency_of "$ci" --job browser-image --event workflow_dispatch --ref refs/heads/main --sha "$old" --run-id 49000000008 --input migration-base="$new")
check "two dispatches of main naming job=browser-image and the bypass dispatch at one SHA have three build groups" \
  "$(is "$(printf '%s\n%s\n%s\n' "$bm1" "$bm2" "$bmb" | sed -n 's/.*job\.build\.group=\([^ ]*\).*/\1/p' | sort -u | wc -l)" 3)"
check "  and the bypass keeps today's" "$(contains "$bmb" "job.build.group=browser-image-$old ")"
if broken=$(copy_with "$work/browser-no-dispatch-job" ci.yaml \
  "      dispatch-job: \${{ github.event_name == 'workflow_dispatch' && inputs.job || '' }}"$'\n' ""); then
  bb1=$(concurrency_of "$broken" --job browser-image --event workflow_dispatch --ref refs/heads/feature --sha "$old" --run-id 49000000011 --input job=browser-image)
  bb2=$(concurrency_of "$broken" --job browser-image --event workflow_dispatch --ref refs/heads/feature --sha "$old" --run-id 49000000012 --input job=browser-image)
  bb3=$(concurrency_of "$broken" --job browser-image --event workflow_dispatch --ref refs/heads/feature --sha "$old" --run-id 49000000013 --input job=browser-image)
  check "a copy whose browser-image passes no dispatch-job puts all three builds in one group" \
    "$(is "$(printf '%s\n%s\n%s\n' "$bb1" "$bb2" "$bb3" | sed -n 's/.*job\.build\.group=\([^ ]*\).*/\1/p' | sort -u | wc -l)" 1)"
else
  check "copy_with found browser-image dispatch-job input" false
fi
if broken=$(copy_with "$work/browser-requested-jobs" ci.yaml \
  "dispatch-job: \${{ github.event_name == 'workflow_dispatch' && inputs.job || '' }}" \
  "dispatch-job: \${{ needs.changes.outputs.requested_jobs }}"); then
  br1=$(concurrency_of "$broken" --job browser-image --event workflow_dispatch --ref refs/heads/main --sha "$old" --run-id 49000000021 --input job=browser-image)
  brb=$(concurrency_of "$broken" --job browser-image --event workflow_dispatch --ref refs/heads/main --sha "$old" --run-id 49000000022 --input migration-base="$new")
  check "a copy that passes requested_jobs puts a named dispatch of main in the bypass dispatch's build group" \
    "$(is "$(sed -n 's/.*job\.build\.group=\([^ ]*\).*/\1/p' <<<"$br1")" "$(sed -n 's/.*job\.build\.group=\([^ ]*\).*/\1/p' <<<"$brb")")"
else
  check "copy_with found browser-image dispatch-job line" false
fi

echo "case: requested_jobs is empty wherever scope wrote none, and the schedule step writes every_job=true on schedule alone"
for ev in pull_request pull_request_review merge_group schedule; do
  check "$ev leaves requested_jobs empty" "$(is "$(value "$(outputs --event "$ev")" requested_jobs)" "")"
done
check "dispatch of main leaves requested_jobs empty" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/heads/main)" requested_jobs)" "")"
check "release comparison leaves requested_jobs empty" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")" requested_jobs)" "")"
check "failed ref step on a request leaves requested_jobs empty" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/heads/feature --input job=text-checks --fail-step ref)" requested_jobs)" "")"
check "schedule step sets tool_fallback=true before checkout on schedule" \
  "$(is "$(value "$(outputs --event schedule --verdicts false --fail-step checkout)" tool_fallback)" true)"
for ev in pull_request pull_request_review merge_group; do
  check "schedule step leaves tool_fallback empty before checkout on $ev" \
    "$(is "$(value "$(outputs --event "$ev" --verdicts false --fail-step checkout)" tool_fallback)" "")"
done
check "schedule step leaves tool_fallback empty before checkout on workflow_dispatch" \
  "$(is "$(value "$(outputs --event workflow_dispatch --ref refs/heads/main --verdicts false --fail-step checkout)" tool_fallback)" "")"

echo "case: a refused dispatch turns no selection output on and names the refusal for each refusal cause"
check_refusal_outputs() {
  local label=$1 needle=$2
  shift 2
  local got
  got=$(outputs --event workflow_dispatch --verdicts true "$@")
  check "$label: no selection output on, requested_jobs=[], refusal names '$needle'" \
    "$(is "$(on_of "$got")|$(value "$got" requested_jobs)|$(grep -qF -- "$needle" <<<"$(value "$got" refusal)" && echo yes || echo no)" "|[]|yes")"
}
check_refusal_outputs "no job on branch" "no job" --ref refs/heads/feature
check_refusal_outputs "job beside two-builds-previous" "two-builds-previous" --ref refs/tags/v1 --input job=text-checks --input two-builds-previous="$old"
check_refusal_outputs "unknown job" "no-such-job is no job of ci.yaml" --ref refs/heads/feature --input job=no-such-job
check_refusal_outputs "bad pull-request" "positive integer" --ref refs/heads/feature --input job=text-checks --input pull-request=abc
check_refusal_outputs "bad head-sha" "40 lower-case hexadecimal" --ref refs/heads/feature --input job=text-checks --input head-sha=short
check_refusal_outputs "bad issue" "Dispatch issue key" --ref refs/heads/feature --input job=text-checks --input issue=infra-7843
check_refusal_outputs "mismatched head-sha" "not this run's commit" --ref refs/heads/feature --sha "$pr_head" --input job=text-checks --input head-sha="$pr_other"
check_refusal_outputs "open PR missing values" "names no" --ref refs/heads/legion/INFRA-7684 --sha "$pr_head" --pulls "$fixtures/pulls-one.json" --input job=text-checks
check_refusal_outputs "closed PR" "closed, not open" --ref refs/heads/legion/INFRA-7684 --sha "$pr_head" \
  --pulls "$fixtures/pulls-one.json" --pull "$fixtures/pull-closed.json" \
  --input job=text-checks --input pull-request=7151 --input head-sha="$pr_head" --input issue=INFRA-7843 --input check=c-1
check_refusal_outputs "failed pulls read" "failed" --ref refs/heads/legion/INFRA-7684 --sha "$pr_head" --pulls-fail --input job=text-checks
CI_SCOPE_GH_COMMIT_PULLS="$fixtures/commit-pulls-head.json" check_refusal_outputs "no values at an open PR's head commit" \
  "is the head of open pull request #7207" --ref refs/heads/feature --sha "$pr_tip" --input job=text-checks

# The jobs each run starts: the events whose selection this change keeps, against their baselines,
# a request of each job of ci.yaml and of the fixture copy, the fallbacks on both graphs, and the
# hazards rule 29 refuses.

# Restored verbatim from 85a3cc52's recorded f3f6e061 inventories, not computed from the subject.
# The only job-id deletion in the supplied later-main/sibling graph is cancel-started
# (INFRA-7845 moves cancellation into changes). R1's request-only subsets are removed from the
# PR row below; the other recorded rows already exclude them. Retain every other historical id.
base_pr_jobs="airlock-lean broker-client broker-multiprocess browser-image changelog-fragments changes ci-filters ci-images ci-ok claude-envoy conflicts-script contracts dispatch-browser-pr dispatch-browser-pr-report dispatch-references dispatch-references-report dispatch-ui docs envoy-client envoy-e2e-local envoy-go-build envoy-infra-build envoy-refill envoy-session-stall lint listener-server-change merge-window-image pi-envoy pi-legion-build pi-shared plugin-pack pr-title priority-conflicts private-names-port proof-sdk-offline sessions-script test-fixtures text-checks tool-fallback tool-fallback-arm tooling-checks typecheck worker-image "
base_review_jobs="airlock-lean broker-client broker-multiprocess browser-image changes ci-filters ci-images ci-ok claude-envoy conflicts-script contracts daemon-go dispatch-browser dispatch-browser-report dispatch-memory dispatch-multiprocess dispatch-two-builds dispatch-ui docs envoy-client envoy-e2e-local envoy-go envoy-go-build envoy-go-checks envoy-go-claim-model envoy-go-race envoy-go-race-api envoy-go-race-docs envoy-infra-build envoy-infra-go envoy-refill envoy-session-stall envoy-smoke lint listener-server-change merge-window-image pi-envoy pi-legion pi-legion-build pi-shared plugin-pack pr-title priority-conflicts private-names-port proof-sdk-offline sessions-script step-models-chain test test-fixtures text-checks tool-fallback tool-fallback-arm tooling-checks typecheck "
base_mg_jobs="airlock-lean broker-client broker-multiprocess browser-image changes ci-filters ci-images ci-ok claude-envoy conflicts-script contracts daemon-go dispatch-browser dispatch-browser-report dispatch-memory dispatch-multiprocess dispatch-two-builds dispatch-ui docs envoy-client envoy-e2e-local envoy-go envoy-go-build envoy-go-checks envoy-go-claim-model envoy-go-race envoy-go-race-api envoy-go-race-docs envoy-infra-build envoy-infra-go envoy-refill envoy-session-stall envoy-smoke lint listener-server-change merge-window-image pi-envoy pi-legion pi-legion-build pi-shared plugin-pack pr-title priority-conflicts private-names private-names-port proof-sdk-offline sessions-script step-models-chain test test-fixtures text-checks tool-fallback tool-fallback-arm tooling-checks typecheck "
base_sched_jobs="airlock-lean broker-client broker-multiprocess browser-image changes ci-filters ci-images ci-ok claude-envoy conflicts-script contracts daemon-go dispatch-browser dispatch-browser-report dispatch-memory dispatch-multiprocess dispatch-two-builds dispatch-ui docs envoy-client envoy-e2e-local envoy-go envoy-go-build envoy-go-checks envoy-go-claim-model envoy-go-race envoy-go-race-api envoy-go-race-docs envoy-infra-build envoy-infra-go envoy-refill envoy-session-stall envoy-smoke lint listener-server-change merge-window-image pi-envoy pi-legion pi-legion-build pi-shared plugin-pack pr-title priority-conflicts private-names private-names-port proof-sdk-offline sessions-script step-models-chain test test-fixtures text-checks tool-fallback tool-fallback-arm tooling-checks typecheck "
base_main_jobs="$base_review_jobs"
base_release_jobs="changes ci-ok dispatch-two-builds lint pr-title priority-conflicts "
# #7366 (INFRA-7989, main 1b5ea0a0) moved worker-image from the pull request to the merge group, a
# change of main's selection that this issue does not make: the recorded pull-request row loses
# worker-image and the recorded merge-group row gains it. Every other recorded id stays.
base_pr_jobs=$(tr ' ' '\n' <<<"$base_pr_jobs" | sed '/^$/d' | grep -vxF worker-image | tr '\n' ' ')
base_mg_jobs=$(tr ' ' '\n' <<<"$base_mg_jobs worker-image" | sed '/^$/d' | sort -u | tr '\n' ' ')

echo "case: a labelled pull request with every filter true starts no held-back job"
# R1: only an explicit request starts either browser subset or its report.
r1_pr_less='dispatch-browser-pr dispatch-browser-pr-report dispatch-references dispatch-references-report'
r1_pr_jobs=$(tr ' ' '\n' <<<"$base_pr_jobs" | sed '/^$/d' | grep -vxF -f <(tr ' ' '\n' <<<"$r1_pr_less") | tr '\n' ' ')
got_pr_jobs=$(jobs_ci --event pull_request "${all_lane_labels[@]}")
check "starts the exact pull-request baseline set, zero held-back suites and no browser subset" \
  "$(is "$got_pr_jobs" "$r1_pr_jobs")"

echo "case: preservation mode-table rows match the f3f6e061 baselines"
check "pull_request_review (approval call) starts its baseline set" \
  "$(is "$(jobs_ci --event pull_request_review)" "$base_review_jobs")"
check "merge_group attempt 1 starts its baseline set, without the removed cancel-started job" \
  "$(is "$(jobs_ci --event merge_group)" "$base_mg_jobs")"
check "schedule starts its baseline set" \
  "$(is "$(jobs_ci --event schedule)" "$base_sched_jobs")"
check "dispatch of refs/heads/main with migration-base starts its baseline set" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/heads/main --input migration-base="$old")" "$base_main_jobs")"
check "release comparison on a tag starts the exact jobs of run 47314027746" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")" "$base_release_jobs")"


echo "case: dispatch of main naming job runs every job; open PR request and Main/tag requests start their closure"
check "dispatch of refs/heads/main with job=text-checks starts the full main baseline set" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/heads/main --input job=text-checks)" "$base_main_jobs")"
check "dispatch on an open pull request's head branch with all four values right starts the closure" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/heads/legion/INFRA-7684 --sha "$pr_head" \
    --pulls "$fixtures/pulls-one.json" --pull "$fixtures/pull-one.json" \
    --input job=test --input pull-request=7154 --input head-sha="$pr_head" --input issue=INFRA-7843 --input check=c-test-at-head)" \
    "changes ci-ok test ")"
check "dispatch on refs/heads/Main with job=text-checks is a request" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/heads/Main --input job=text-checks)" "changes ci-ok text-checks ")"
check "dispatch on refs/tags/main with job=text-checks is a request" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/tags/main --input job=text-checks)" "changes ci-ok text-checks ")"
check "a refused dispatch starts only changes and ci-ok: job=test with no values on another branch at an open pull request's head commit" \
  "$(is "$(CI_SCOPE_GH_COMMIT_PULLS="$fixtures/commit-pulls-head.json" jobs_ci --event workflow_dispatch --ref refs/heads/feature \
    --sha "$pr_tip" --input job=test)" "changes ci-ok ")"

# The request inventory: expected outcomes computed from this harness's own yq walk of `needs:`
# and the producers file, plus the hard-coded refused set below, never from ci-job-graph.jq.
yq_inventory_plan() {
  python3 - "$1" "$2" <<'PY'
import json, subprocess, sys
wf = json.loads(subprocess.check_output(["yq", "-o=json", ".", sys.argv[1]], text=True))
prod = json.loads(subprocess.check_output(["yq", "-o=json", ".", sys.argv[2]], text=True)) or {}
jobs = wf.get("jobs") or {}
for jid in sorted(jobs):
    if jid in ("changes", "ci-ok"):
        continue
    closure = {jid}
    frontier = [jid]
    while frontier:
        cur = frontier.pop()
        raw_needs = (jobs.get(cur) or {}).get("needs")
        deps = ([raw_needs] if isinstance(raw_needs, str) else list(raw_needs or []))
        deps += list(prod.get(cur) or [])
        for dep in deps:
            if dep != "changes" and dep not in closure:
                closure.add(dep)
                frontier.append(dep)
    print(f"{jid}\t{' '.join(sorted(closure))}")
PY
}

# The scope step reads the dispatch's job through the caller's `with:` (dispatch-job), since inside
# the called file `inputs.job` is that file's own selector, `changes`, wherever the dispatch names
# one: a request of text-checks on an open pull request's branch, naming all four values, selects
# text-checks' closure (this harness's own walk), and a copy whose scope step reads inputs.job
# refuses it, the request then naming the router.
echo "case: a request on an open pull request's branch reaches the scope step as the dispatch's job, not the file's selector"
on_pr_request=(--event workflow_dispatch --ref refs/heads/legion/INFRA-7684 --sha "$pr_head"
  --pulls "$fixtures/pulls-one.json" --pull "$fixtures/pull-one.json" --input job=text-checks
  --input pull-request=7154 --input head-sha="$pr_head" --input issue=INFRA-7843 --input check=c-text-checks-at-head)
text_checks_closure=$(yq_inventory_plan "$ci" "$repo/.github/wait-in-place-producers.yaml" | awk -F'\t' '$1 == "text-checks" { print $2 " " }')
got=$(outputs "${on_pr_request[@]}")
check "the walk gives text-checks a closure ($text_checks_closure)" "$(is "$([ -n "$text_checks_closure" ] && echo yes)" yes)"
check "requested_jobs is text-checks' closure" \
  "$(is "$(jq -r '.[]' <<<"$(value "$got" requested_jobs)" 2>/dev/null | sort | tr '\n' ' ')" "$text_checks_closure")"
check "  and refusal is empty" "$(is "$(value "$got" refusal)" "")"
if broken=$(copy_with "$work/scope-reads-selector" ci-job-ci-filters.yaml \
  'JOB: ${{ inputs.dispatch-job }}' 'JOB: ${{ inputs.job }}'); then
  got=$(outputs_of "$broken" "${on_pr_request[@]}")
  check "a scope step reading inputs.job refuses the request: requested_jobs is []" "$(is "$(value "$got" requested_jobs)" '[]')"
  check "  naming changes, the file's selector, as the job requested" \
    "$(contains "$(value "$got" refusal)" '^job changes cannot be requested: it is the router, which every run has$')"
else
  check "copy_with found the scope step's JOB" false
fi

# A change to the file ci.yaml's changes job calls that touches none of that job's lines selects
# what a change to ci.yaml alone selects, since every gate that names ci.yaml names that file too
# (CI_SELF). The verdicts of each one-file diff are read off this run's computed filters with the
# paths filter's own model (workflow_paths.PathsFilter, under the filter step's
# some-with-excludes): both match every filter but dispatch_references, kept by hand, and give the
# same outputs and the same jobs on a pull request, the slow suites held back, and on a merge
# group. A CI_SELF that left the file out would match fewer filters for it, and start fewer jobs.
# diff_verdicts <file>: `--verdict` and `<filter>=<true|false>`, one a line, for each filter of the
# computed filters, true where the filter matches <file>.
diff_verdicts() {
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 - "$filters" "$1" <<'PY'
import sys

import yaml
from workflow_paths import PathsFilter

filters = yaml.safe_load(open(sys.argv[1]))
for name, patterns in filters.items():
    print(f"--verdict\n{name}={str(PathsFilter(patterns, 'some-with-excludes').covers(sys.argv[2])).lower()}")
PY
}
# matched_of <verdict argument>...: the filters those arguments say true, sorted, a space after each.
matched_of() { printf '%s\n' "$@" | sed -n 's/=true$//p' | sort | tr '\n' ' '; }
# same_read <a> <b>: true when the two texts are equal and neither is a refusal of the reader.
same_read() { [ "$1" = "$2" ] && [[ $1 != *ERROR* ]] && echo true || echo false; }
echo "case: a change to the changes job's file alone selects what a change to ci.yaml alone selects"
mapfile -t host_diff < <(diff_verdicts .github/workflows/ci-job-ci-filters.yaml)
mapfile -t ci_diff < <(diff_verdicts .github/workflows/ci.yaml)
check "ci.yaml alone matches every filter but dispatch_references" \
  "$(is "$(matched_of "${ci_diff[@]}")" "$(printf '%s\n' "${names[@]}" | grep -vx dispatch_references | sort | tr '\n' ' ')")"
check "ci-job-ci-filters.yaml alone matches the same filters" "$(is "$(matched_of "${host_diff[@]}")" "$(matched_of "${ci_diff[@]}")")"
for event in pull_request merge_group; do
  check "$event: the two diffs give the same outputs" \
    "$(same_read "$(outputs --event "$event" "${host_diff[@]}")" "$(outputs --event "$event" "${ci_diff[@]}")")"
  check "$event: and start the same jobs" \
    "$(same_read "$(jobs_ci --event "$event" "${host_diff[@]}")" "$(jobs_ci --event "$event" "${ci_diff[@]}")")"
done
check "a pull request changing the changes job's file alone holds every slow suite back" \
  "$(is "$(not_value "$ci" false --event pull_request "${host_diff[@]}" | tr '\n' ' ')" "")"

no_dispatch_reason='its `if:` admits no workflow_dispatch'
run_jobs_inventory() {
  local workflow=$1 producers=$2
  shift 2
  local -A refused_map=()
  local pair jid closure member first bad="" count=0
  for pair in "$@"; do refused_map[${pair%%=*}]=${pair#*=}; done
  while IFS=$'\t' read -r jid closure; do
    count=$((count + 1))
    first=""
    if [ -n "${refused_map[$jid]:-}" ]; then
      first=$jid
    else
      for member in $closure; do
        if [ -n "${refused_map[$member]:-}" ]; then first=$member; break; fi
      done
    fi
    got=$(jobs_of "$workflow" --producers "$producers" --event workflow_dispatch --ref refs/heads/feature --verdicts true --input "job=$jid" 2>/dev/null || echo "ERROR")
    if [ -n "$first" ]; then
      want="changes ci-ok "
      if [ "$got" != "$want" ]; then
        bad+="$jid: expected refused ($want), got ($got); "
      else
        outs=$(outputs_of "$workflow" --producers "$producers" --event workflow_dispatch --ref refs/heads/feature --verdicts true --input "job=$jid")
        refusal=$(value "$outs" refusal)
        if [ "$first" = "$jid" ]; then
          need="$jid cannot be requested: ${refused_map[$jid]}"
        else
          need="job $jid needs $first, which cannot be requested: ${refused_map[$first]}"
        fi
        grep -qF -- "$need" <<<"$refusal" || bad+="$jid: refusal '$refusal' missed '$need'; "
      fi
    else
      want=$(printf '%s\n' changes ci-ok $closure | sort -u | tr '\n' ' ')
      [ "$got" = "$want" ] || bad+="$jid: expected ($want), got ($got); "
    fi
  done < <(yq_inventory_plan "$workflow" "$producers")
  echo "${count}|${bad}"
}

# The jobs a request may not name by their `if:`, and pr-title by its name: dispatch-browser-pr and
# dispatch-references left this list with R1 of INFRA-7844, which makes a request of each the one
# run that starts it.
ci_refused_spec=(
  "private-names=$no_dispatch_reason"
  "changelog-fragments=$no_dispatch_reason"
  "worker-image=$no_dispatch_reason"
  "pr-title=it starts on a workflow_dispatch, but its steps skip on one"
)

echo "case: a request of each job of ci.yaml starts its closure alone, and each of the four jobs refused is refused with its reason"
inv_res=$(run_jobs_inventory "$ci" "$repo/.github/wait-in-place-producers.yaml" "${ci_refused_spec[@]}")
inv_count=${inv_res%%|*}
inv_bad=${inv_res#*|}
check "the inventory walks ci.yaml's work jobs" "$(is "$((inv_count > 0))" 1)"
check "every job matches its yq-walked closure or refusal reason${inv_bad:+ ($inv_bad)}" "$(is "$inv_bad" "")"

echo "case: tool-fallback and tool-fallback-arm start ci-images on both graphs (needs: and producers file)"
check "today's graph: job=tool-fallback starts changes, ci-images, ci-ok and tool-fallback" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/heads/feature --input job=tool-fallback)" "changes ci-images ci-ok tool-fallback ")"
check "today's graph: job=tool-fallback-arm starts changes, ci-images, ci-ok and tool-fallback-arm" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/heads/feature --input job=tool-fallback-arm)" "changes ci-images ci-ok tool-fallback-arm ")"
# The checkout uses the producers graph. A copy with those producer edges on needs alone has the
# same closure; neither representation may lose ci-images.
if needs_only=$(copy_with "$work/fb-needs" ci.yaml \
  $'  tool-fallback:\n    needs: changes\n' $'  tool-fallback:\n    needs: [changes, ci-images]\n' \
  $'  tool-fallback-arm:\n    needs: changes\n' $'  tool-fallback-arm:\n    needs: [changes, ci-images]\n'); then
  printf '{}\n' > "$work/fb-no-producers.yaml"
  check "needs-only graph: job=tool-fallback starts ci-images" \
    "$(is "$(jobs_of "$needs_only" --producers "$work/fb-no-producers.yaml" --event workflow_dispatch --ref refs/heads/feature --input job=tool-fallback)" "changes ci-images ci-ok tool-fallback ")"
  check "needs-only graph: job=tool-fallback-arm starts ci-images" \
    "$(is "$(jobs_of "$needs_only" --producers "$work/fb-no-producers.yaml" --event workflow_dispatch --ref refs/heads/feature --input job=tool-fallback-arm)" "changes ci-images ci-ok tool-fallback-arm ")"
  bad_graph=$(scripts_model_copy "$work/graph-no-prod" ci-job-graph.jq \
    'def _producers($job): (.producers // {})[$job] | _list;' 'def _producers($job): [];')
  check "negative: ci-job-graph.jq ignoring producers starts tool-fallback without ci-images" \
    "$(is "$("$bad_graph" "$ci" --filters "$filters" --producers "$repo/.github/wait-in-place-producers.yaml" --event workflow_dispatch --ref refs/heads/feature --jobs --input job=tool-fallback | sort | tr '\n' ' ')" \
      "changes ci-ok tool-fallback ")"
else
  check "copy_with built needs-only tool-fallback copy" false
fi

echo "case: negative controls on dispatch terms in ci.yaml fail the zero-unrelated-jobs requirement"
if broken=$(copy_with "$work/arm-no-id" ci.yaml \
  '(!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '\''"tool-fallback-arm"'\''))' \
  '(!needs.changes.outputs.requested_jobs || true)'); then
  check "tool-fallback-arm without its id starts both fallbacks on job=tool-fallback" \
    "$(is "$(jobs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --input job=tool-fallback)" "changes ci-images ci-ok tool-fallback tool-fallback-arm ")"
else
  check "copy_with found tool-fallback-arm dispatch term" false
fi
if broken=$(copy_with "$work/lint-no-dispatch-term" ci.yaml \
  " && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '\"lint\"')))" ""); then
  check "lint without its dispatch term starts on job=text-checks" \
    "$(is "$(jobs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --input job=text-checks)" "changes ci-ok lint text-checks ")"
else
  check "copy_with found lint dispatch term" false
fi
if broken=$(copy_with "$work/pc-names-lint" ci.yaml \
  "contains(needs.changes.outputs.requested_jobs, '\"priority-conflicts\"')" \
  "contains(needs.changes.outputs.requested_jobs, '\"lint\"')"); then
  check "priority-conflicts naming lint starts priority-conflicts on job=lint" \
    "$(is "$(jobs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --input job=lint)" "changes ci-ok lint priority-conflicts ")"
else
  check "copy_with found priority-conflicts dispatch term" false
fi

# Build the router fixture copy: adds exempt-report, own-report, flag-cancelled, image-report,
# names-report, pr-only, no-dispatch, after-no-dispatch to a copy of ci.yaml. image-report and
# names-report each hold `!cancelled()` and a skip guard on a need whose `if:` admits no
# workflow_dispatch (worker-image by a conjunct, private-names by its whole condition), so the list
# does not reach them and GitHub skips them on every dispatch.
router_fixture_copy() {
  local dir=$1
  mkdir -p "$dir/.github/workflows"
  cp "$repo/.github/workflows/"*.yaml "$dir/.github/workflows/"
  python3 - "$host" "$(host_of "$dir/.github/workflows/ci.yaml")" <<'PY' || return 1
import sys
body = open(sys.argv[1]).read()
job_needle = "    outputs: &changes_outputs\n      # why: ci.md#requesting-a-held-back-slow-suite-on-a-pull-request"
job_add = (
    "    outputs: &changes_outputs\n"
    "      own_report: ${{ steps.scope.outputs.own_report && 'true' || steps.filter.outputs.own_report }}\n"
    "      flag_cancelled: ${{ steps.scope.outputs.flag_cancelled && 'true' || steps.filter.outputs.flag_cancelled }}\n"
    "      # why: ci.md#requesting-a-held-back-slow-suite-on-a-pull-request"
)
call_needle = "    outputs:\n      typecheck:\n"
call_add = (
    "    outputs:\n"
    "      own_report:\n        value: ${{ jobs.changes.outputs.own_report }}\n"
    "      flag_cancelled:\n        value: ${{ jobs.changes.outputs.flag_cancelled }}\n"
    "      typecheck:\n"
)
for needle, repl in ((job_needle, job_add), (call_needle, call_add)):
    if body.count(needle) != 1:
        sys.exit(f"router_fixture_copy: ci-job-ci-filters.yaml holds {needle!r} {body.count(needle)} times")
    body = body.replace(needle, repl)
open(sys.argv[2], "w").write(body)
PY
  python3 - "$ci" "$dir/.github/workflows/ci.yaml" <<'PY'
import sys
body = open(sys.argv[1]).read()
exempt_needle = '      "dispatch-references",\n'
exempt_add = (
    '      "dispatch-references",\n'
    '      "exempt-report",\n'
    '      "own-report",\n'
    '      "image-report",\n'
    '      "names-report",\n'
)
if body.count(exempt_needle) != 1:
    sys.exit(f"router_fixture_copy: ci.yaml holds {exempt_needle!r} {body.count(exempt_needle)} times")
body = body.replace(exempt_needle, exempt_add)
lines = body.splitlines(keepends=True)
at = lines.index("  ci-ok:\n")
while lines[at - 1].startswith("  #"):
    at -= 1
fixture_jobs = """  exempt-report:
    needs: [changes, dispatch-browser]
    if: ${{ github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '"exempt-report"')) }}
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo exempt-report
  own-report:
    needs: changes
    if: needs.changes.outputs.own_report == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo own-report
  flag-cancelled:
    needs: changes
    if: ${{ !cancelled() && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success') && needs.changes.outputs.flag_cancelled == 'true' }}
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo flag-cancelled
  image-report:
    needs: [changes, worker-image]
    if: ${{ !cancelled() && needs.worker-image.result != 'skipped' && (github.event_name != 'merge_group' || github.run_attempt == '1') }}
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo image-report
  names-report:
    needs: [changes, private-names]
    if: ${{ !cancelled() && needs.private-names.result != 'skipped' && (github.event_name != 'merge_group' || github.run_attempt == '1') }}
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo names-report
  pr-only:
    needs: changes
    if: github.event_name == 'pull_request' && needs.changes.outputs.typecheck == 'true'
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo pr-only
  no-dispatch:
    needs: changes
    if: github.event_name != 'workflow_dispatch' && needs.changes.outputs.typecheck == 'true'
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo no-dispatch
  after-no-dispatch:
    needs: [changes, no-dispatch]
    if: ${{ !cancelled() && needs.no-dispatch.result != 'skipped' }}
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo after-no-dispatch

"""
lines[at:at] = fixture_jobs.splitlines(keepends=True)
open(sys.argv[2], "w").write("".join(lines))
PY
  echo "$dir/.github/workflows/ci.yaml"
}

echo "case: a request of each job of the fixture copy, and the fixture rows over it"
if rfix=$(router_fixture_copy "$work/router-fixture"); then
  fix_res=$(run_jobs_inventory "$rfix" "$repo/.github/wait-in-place-producers.yaml" \
    "${ci_refused_spec[@]}" "pr-only=$no_dispatch_reason" "no-dispatch=$no_dispatch_reason")
  fix_count=${fix_res%%|*}
  fix_bad=${fix_res#*|}
  check "walked all $fix_count jobs of the fixture copy" "$(is "$fix_count" "$((inv_count + 8))")"
  check "every fixture-copy job matches its yq-walked closure or refusal reason${fix_bad:+ ($fix_bad)}" "$(is "$fix_bad" "")"
  check "request of exempt-report starts exempt-report and dispatch-browser with changes and ci-ok" \
    "$(is "$(jobs_of "$rfix" --event workflow_dispatch --ref refs/heads/feature --input job=exempt-report)" "changes ci-ok dispatch-browser exempt-report ")"
  check "request of own-report starts own-report with changes and ci-ok" \
    "$(is "$(jobs_of "$rfix" --event workflow_dispatch --ref refs/heads/feature --input job=own-report)" "changes ci-ok own-report ")"
  check "request of text-checks starts neither exempt-report nor own-report" \
    "$(is "$(jobs_of "$rfix" --event workflow_dispatch --ref refs/heads/feature --input job=text-checks)" "changes ci-ok text-checks ")"
  check "dispatch of main whose scope published flag_cancelled and then failed does not start flag-cancelled" \
    "$(is "$(jobs_of "$rfix" --event workflow_dispatch --ref refs/heads/main --fail-step scope)" "changes ci-ok ")"
  main_fix=$(jobs_of "$rfix" --event workflow_dispatch --ref refs/heads/main)
  check "dispatch of main starts neither image-report, names-report nor after-no-dispatch" \
    "$(is "$(grep -Eo '\b(image-report|names-report|after-no-dispatch)\b' <<<"$main_fix" | tr '\n' ' ')" "")"
  check "release comparison over fixture copy starts the same jobs as the real tree" \
    "$(is "$(jobs_of "$rfix" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")" "$(jobs_ci --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")")"
  # Selector / fixture negative controls
  bad_exempt=$(scripts_model_copy "$work/scope-uses-exempt" ci-scope.sh \
    "if ! jq -e --arg job \"\$JOB\" '.jobs | has(\$job)' <<<\"\$workflow\" > /dev/null; then" \
    "if ! jq -e --arg job \"\$JOB\" '(.jobs | has(\$job)) and ((.env.CI_OK_EXEMPT // \"[]\" | fromjson | index(\$job)) == null)' <<<\"\$workflow\" > /dev/null; then")
  check "negative: selector excluding CI_OK_EXEMPT refuses exempt-report" \
    "$(is "$("$bad_exempt" "$rfix" --filters "$filters" --event workflow_dispatch --ref refs/heads/feature --jobs --input job=exempt-report | sort | tr '\n' ' ')" "changes ci-ok ")"
  bad_selected=$(scripts_model_copy "$work/scope-uses-selected-by" ci-scope.sh \
    '([.workflow.jobs[] | .if | read_flags($flags)] | add // [] | unique) as $tested' \
    '((.workflow.env.CI_OK_EXEMPT // "[]" | fromjson) as $ex | [.workflow.jobs | to_entries[] | select((.key | IN($ex[])) | not) | .value.if | read_flags($flags)] | add // [] | unique) as $tested')
  check "negative: selector reading flags off non-exempt jobs alone starts own-report on job=text-checks" \
    "$(is "$("$bad_selected" "$rfix" --filters "$filters" --event workflow_dispatch --ref refs/heads/feature --jobs --input job=text-checks | sort | tr '\n' ' ')" "changes ci-ok own-report text-checks ")"
  no_term_fix="$work/exempt-no-term/.github/workflows/ci.yaml"
  mkdir -p "${no_term_fix%/ci.yaml}"
  python3 - "$rfix" "$no_term_fix" <<'PY'
import sys
body = open(sys.argv[1]).read()
line = "    if: ${{ github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '\"exempt-report\"')) }}\n"
assert body.count(line) == 1
open(sys.argv[2], "w").write(body.replace(line, ""))
PY
  cp "$(host_of "$rfix")" "${no_term_fix%/ci.yaml}/"
  check "negative: exempt-report without the dispatch term starts on a request of dispatch-browser" \
    "$(is "$(jobs_of "$no_term_fix" --event workflow_dispatch --ref refs/heads/feature --input job=dispatch-browser)" "changes ci-ok dispatch-browser exempt-report ")"
else
  check "router_fixture_copy built the fixture copy" false
fi

# Hazard copies (the five hazards rule 29 refuses, each shown in a copy of its own).
add_hazard_job() {
  local dir=$1 block=$2
  mkdir -p "$dir/.github/workflows"
  cp "$repo/.github/workflows/"*.yaml "$dir/.github/workflows/"
  python3 - "$ci" "$dir/.github/workflows/ci.yaml" "$block" <<'PY'
import sys
lines = open(sys.argv[1]).read().splitlines(keepends=True)
at = lines.index("  ci-ok:\n")
while lines[at - 1].startswith("  #"):
    at -= 1
lines[at:at] = sys.argv[3].splitlines(keepends=True) + ["\n"]
open(sys.argv[2], "w").write("".join(lines))
PY
  echo "$dir/.github/workflows/ci.yaml"
}

echo "case: hazard copies prove each dispatch hazard rule 29 refuses"
hz_ug=$(add_hazard_job "$work/hz-unguarded-exempt" "$(cat <<'YAML'
  unguarded-exempt:
    needs: [changes, dispatch-browser]
    if: ${{ !cancelled() && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '"unguarded-exempt"'))) }}
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo unguarded-exempt
YAML
)")
check "unguarded-exempt: the release comparison starts unguarded-exempt" \
  "$(contains "$(jobs_of "$hz_ug" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")" '\bunguarded-exempt\b')"

hz_rr=$(add_hazard_job "$work/hz-release-report" "$(cat <<'YAML'
  release-report:
    needs: [changes, dispatch-two-builds]
    if: ${{ github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '"release-report"')) }}
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo release-report
YAML
)")
check "release-report: the release comparison starts release-report" \
  "$(contains "$(jobs_of "$hz_rr" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")" '\brelease-report\b')"

hz_rc=$(add_hazard_job "$work/hz-release-cancelled" "$(cat <<'YAML'
  release-cancelled:
    needs: [changes, dispatch-browser]
    if: ${{ !cancelled() && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '"release-cancelled"'))) && needs.changes.outputs.dispatch_two_builds == 'true' }}
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo release-cancelled
YAML
)")
check "release-cancelled: the release comparison starts its job beside a skipped dispatch-browser" \
  "$(is "$(grep -Eo '\b(dispatch-browser|release-cancelled)\b' <<<"$(jobs_of "$hz_rc" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")" | tr '\n' ' ')" "release-cancelled ")"

hz_fr=$(add_hazard_job "$work/hz-failure-report" "$(cat <<'YAML'
  failure-report:
    needs: [changes, dispatch-browser-pr]
    if: ${{ failure() && (github.event_name != 'merge_group' || github.run_attempt == '1') }}
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo failure-report
YAML
)")
check "failure-report: a dispatch whose changes failed starts failure-report" \
  "$(contains "$(jobs_of "$hz_fr" --event workflow_dispatch --ref refs/heads/feature --input job=text-checks --fail-step ref)" '\bfailure-report\b')"

hz_sf=$(add_hazard_job "$work/hz-step-flag" "$(cat <<'YAML'
  step-flag:
    needs: changes
    if: needs.changes.outputs.dispatch_two_builds_go == 'true'
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo step-flag
YAML
)")
check "step-flag: a request of dispatch-two-builds writes dispatch_two_builds_go and starts step-flag" \
  "$(contains "$(jobs_of "$hz_sf" --event workflow_dispatch --ref refs/heads/feature --input job=dispatch-two-builds)" '\bstep-flag\b')"
check "step-flag: a request of text-checks starts step-flag" \
  "$(contains "$(jobs_of "$hz_sf" --event workflow_dispatch --ref refs/heads/feature --input job=text-checks)" '\bstep-flag\b')"

# A dispatch never fails open, at any fault point; every other event keeps its fail-open set; and
# the controls that fail each of these.
echo "case: a workflow_dispatch never fails open at any fault point, for any ref or mode"
check_dispatch_faults() {
  local label=$1
  shift
  local f_label got
  for f_label in "fail-step scope" "fail-step generate" "fail-step ref" "fail-step checkout" "no-outputs"; do
    case $f_label in
      "fail-step scope") got=$(jobs_ci --event workflow_dispatch "$@" --fail-step scope) ;;
      "fail-step generate") got=$(jobs_ci --event workflow_dispatch "$@" --fail-step generate) ;;
      "fail-step ref") got=$(jobs_ci --event workflow_dispatch "$@" --fail-step ref) ;;
      "fail-step checkout") got=$(jobs_ci --event workflow_dispatch "$@" --fail-step checkout) ;;
      "no-outputs") got=$(jobs_ci --event workflow_dispatch "$@" --no-outputs --changes-result failure) ;;
    esac
    check "$label ($f_label): zero work jobs start, only changes and ci-ok" "$(is "$got" "changes ci-ok ")"
  done
}
check_dispatch_faults "request job=text-checks" --ref refs/heads/feature --input job=text-checks
check_dispatch_faults "request job=tool-fallback" --ref refs/heads/feature --input job=tool-fallback
check_dispatch_faults "request job=dispatch-two-builds" --ref refs/heads/feature --input job=dispatch-two-builds
check_dispatch_faults "refusal (no job)" --ref refs/heads/feature
check_dispatch_faults "dispatch of main" --ref refs/heads/main --input migration-base="$old"
check_dispatch_faults "release comparison" --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old"
check "request on refs/heads/Main whose ref step failed starts zero work jobs" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/heads/Main --input job=text-checks --fail-step ref)" "changes ci-ok ")"

# Restored f3f6e061 fault inventories from 85a3cc52. INFRA-7845 removes cancel-started from
# merge_group; R1 adds no request-only browser job on faults. All other historical ids remain.
base_pr_fault="changelog-fragments changes ci-ok daemon-go lint plugin-pack pr-title priority-conflicts private-names-port sessions-script step-models-chain test text-checks tooling-checks typecheck "
base_pr_fault_fb="changelog-fragments changes ci-ok daemon-go lint plugin-pack pr-title priority-conflicts private-names-port sessions-script step-models-chain test text-checks tool-fallback tool-fallback-arm tooling-checks typecheck "
base_review_fault="changes ci-ok daemon-go lint plugin-pack pr-title priority-conflicts private-names-port sessions-script step-models-chain test text-checks tooling-checks typecheck "
base_review_fault_fb="changes ci-ok daemon-go lint plugin-pack pr-title priority-conflicts private-names-port sessions-script step-models-chain test text-checks tool-fallback tool-fallback-arm tooling-checks typecheck "
base_mg_fault="changes ci-ok daemon-go lint plugin-pack pr-title priority-conflicts private-names private-names-port sessions-script step-models-chain test text-checks tooling-checks typecheck "
base_mg_fault_fb="changes ci-ok daemon-go lint plugin-pack pr-title priority-conflicts private-names private-names-port sessions-script step-models-chain test text-checks tool-fallback tool-fallback-arm tooling-checks typecheck "
base_sched_fault="changes ci-ok daemon-go lint plugin-pack pr-title priority-conflicts private-names private-names-port sessions-script step-models-chain test text-checks tooling-checks typecheck "
base_sched_fault_fb="changes ci-ok daemon-go lint plugin-pack pr-title priority-conflicts private-names private-names-port sessions-script step-models-chain test text-checks tool-fallback tool-fallback-arm tooling-checks typecheck "

echo "case: non-dispatch runs keep the exact f3f6e061 fail-open set at every fault point"
check_nondispatch_faults() {
  local ev=$1 want=$2 want_fb=$3
  check "$ev (fail-step ref, write kept)" "$(is "$(jobs_ci --event "$ev" --fail-step ref)" "$want")"
  check "$ev (fail-step ref, kept-outputs none)" "$(is "$(jobs_ci --event "$ev" --fail-step ref --kept-outputs none)" "$want")"
  check "$ev (fail-step checkout)" "$(is "$(jobs_ci --event "$ev" --fail-step checkout)" "$want")"
  check "$ev (fail-step generate)" "$(is "$(jobs_ci --event "$ev" --fail-step generate)" "$want")"
  check "$ev (fail-step filter, kept-outputs tool_fallback)" "$(is "$(jobs_ci --event "$ev" --fail-step filter --kept-outputs tool_fallback)" "$want_fb")"
  check "$ev (fail-step filter, kept-outputs none)" "$(is "$(jobs_ci --event "$ev" --fail-step filter --kept-outputs none)" "$want")"
  check "$ev (no-outputs)" "$(is "$(jobs_ci --event "$ev" --no-outputs --changes-result failure)" "$want")"
}
check_nondispatch_faults pull_request "$base_pr_fault" "$base_pr_fault_fb"
check_nondispatch_faults pull_request_review "$base_review_fault" "$base_review_fault_fb"
check_nondispatch_faults merge_group "$base_mg_fault" "$base_mg_fault_fb"
check "schedule (fail-step ref, write kept)" "$(is "$(jobs_ci --event schedule --fail-step ref)" "$base_sched_fault")"
check "schedule (fail-step ref, kept-outputs none)" "$(is "$(jobs_ci --event schedule --fail-step ref --kept-outputs none)" "$base_sched_fault")"
check "schedule (fail-step checkout)" "$(is "$(jobs_ci --event schedule --fail-step checkout)" "$base_sched_fault_fb")"
check "schedule (fail-step generate)" "$(is "$(jobs_ci --event schedule --fail-step generate)" "$base_sched_fault_fb")"
check "schedule (no-outputs)" "$(is "$(jobs_ci --event schedule --no-outputs --changes-result failure)" "$base_sched_fault")"

echo "case: a scheduled run whose schedule step failed before its write matches the pre-write baseline"
check "schedule (fail-step schedule, kept-outputs none)" \
  "$(is "$(jobs_ci --event schedule --fail-step schedule --kept-outputs none 2>/dev/null || echo ERROR)" "$base_sched_fault")"


# The steps whose faults these cases plant are the called file's, and the jobs and the verdict's
# name that read their outputs are ci.yaml's: each fault reaches ci.yaml through the call as it did
# when the steps stood in ci.yaml. The verdict's name is its `name:`, which reads ref_is_main.
echo "case: a fault of a step of the changes job, in the file it calls, reaches ci.yaml as at the base"
check "a scheduled run whose checkout fails still starts tool-fallback and tool-fallback-arm" \
  "$(is "$(tr ' ' '\n' <<<"$(jobs_ci --event schedule --fail-step checkout)" | grep -Ex 'tool-fallback(-arm)?' | tr '\n' ' ')" \
    "tool-fallback tool-fallback-arm ")"
ciok_name="\${{ github.event_name == 'workflow_dispatch' && needs.changes.outputs.ref_is_main != 'true' && 'ci-ok (dispatch)' || 'ci-ok' }}"
check "ci.yaml names its verdict by ref_is_main" "$(is "$(yq '.jobs["ci-ok"].name' "$ci")" "$ciok_name")"
# verdict_name <outputs>: the verdict's name on a workflow_dispatch with those outputs.
verdict_name() { if [ "$(value "$1" ref_is_main)" = true ]; then echo ci-ok; else echo 'ci-ok (dispatch)'; fi; }
for step in schedule checkout scope; do
  check "a dispatch of main whose step $step fails after the ref step still names its verdict ci-ok" \
    "$(is "$(verdict_name "$(outputs --event workflow_dispatch --ref refs/heads/main --fail-step "$step")")" ci-ok)"
done
if broken=$(copy_with "$work/ref-never-main" ci-job-ci-filters.yaml \
  'then echo is_main=true; else' 'then echo is_main=false; else'); then
  check "a ref step that never writes is_main=true names that verdict ci-ok (dispatch)" \
    "$(is "$(verdict_name "$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/main --fail-step checkout)")" 'ci-ok (dispatch)')"
else
  check "copy_with found the ref step's test" false
fi
check "a request off main whose changes fails at its checkout starts no work job" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/heads/feature --input job=text-checks --fail-step checkout)" "changes ci-ok ")"

echo "case: negative controls on the schedule step and dispatch fault guards fail their cases"
if broken=$(copy_with "$work/tf-no-schedule" ci-job-ci-filters.yaml \
  "tool_fallback: \${{ (steps.scope.outputs.tool_fallback || steps.schedule.outputs.every_job) && 'true' || steps.filter.outputs.tool_fallback }}" \
  "tool_fallback: \${{ steps.scope.outputs.tool_fallback && 'true' || steps.filter.outputs.tool_fallback }}"); then
  check "tool_fallback not reading schedule starts neither fallback when checkout fails on schedule" \
    "$(is "$(jobs_of "$broken" --event schedule --fail-step checkout)" "$base_sched_fault")"
else
  check "copy_with found tool_fallback schedule term" false
fi
if broken=$(copy_with "$work/tf-reads-ref-outcome" ci-job-ci-filters.yaml \
  "steps.schedule.outputs.every_job" "(github.event_name == 'schedule' && steps.ref.outcome == 'success')"); then
  check "tool_fallback reading steps.ref.outcome starts both fallbacks when schedule failed before its write" \
    "$(is "$(jobs_of "$broken" --event schedule --fail-step schedule --kept-outputs none)" "$base_sched_fault_fb")"
else
  check "copy_with found steps.schedule.outputs.every_job" false
fi
if broken=$(copy_with "$work/test-no-dispatch-guard" ci.yaml \
  " && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success') && (needs.changes.result != 'success' || needs.changes.outputs.test == 'true')" \
  " && (needs.changes.result != 'success' || needs.changes.outputs.test == 'true')"); then
  check "test without its bare dispatch term starts on a dispatch of main whose scope published flags and failed" \
    "$(contains "$(jobs_of "$broken" --event workflow_dispatch --ref refs/heads/main --fail-step scope)" '\btest\b')"
else
  check "copy_with found test dispatch guard" false
fi
if broken=$(copy_with "$work/tf-no-dispatch-guard" ci.yaml \
  " && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '\"tool-fallback\"')))" ""); then
  check "tool-fallback without its dispatch term starts on a dispatch of main whose scope published flags and failed" \
    "$(contains "$(jobs_of "$broken" --event workflow_dispatch --ref refs/heads/main --fail-step scope)" '\btool-fallback\b')"
else
  check "copy_with found tool-fallback dispatch guard" false
fi
if broken=$(copy_with "$work/lint-no-success-guard" ci.yaml \
  "(github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '\"lint\"')))" \
  "(github.event_name != 'workflow_dispatch' || !needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '\"lint\"'))"); then
  check "lint lacking needs.changes.result == 'success' starts on a dispatch of main with no outputs" \
    "$(contains "$(jobs_of "$broken" --event workflow_dispatch --ref refs/heads/main --no-outputs --changes-result failure)" '\blint\b')"
else
  check "copy_with found lint success guard" false
fi
if broken=$(copy_with "$work/pr-title-no-success-guard" ci.yaml \
  "(github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && !needs.changes.outputs.requested_jobs)" \
  "(github.event_name != 'workflow_dispatch' || !needs.changes.outputs.requested_jobs)"); then
  check "pr-title lacking needs.changes.result == 'success' starts on a dispatch of main with no outputs" \
    "$(contains "$(jobs_of "$broken" --event workflow_dispatch --ref refs/heads/main --no-outputs --changes-result failure)" '\bpr-title\b')"
else
  check "copy_with found pr-title success guard" false
fi

# The steps a request runs: dispatch-two-builds' and lint's, and every step and called job of each
# job a request may name against a merge group's, with their preservation cases and controls.
echo "case: --steps for dispatch-two-builds and lint under a request and the release comparison"
steps_job() {
  local job=$1 out rc=0
  shift
  out=$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" --steps "$job" "$@") || rc=$?
  [ "$rc" -eq 0 ] && printf '%s\n' "$out" | sort || echo "ERROR(exit $rc)"
}
dtb_req=$(steps_job dispatch-two-builds --event workflow_dispatch --ref refs/heads/feature --input job=dispatch-two-builds --verdicts false)
check "request of dispatch-two-builds: dispatch-two-builds-same admits the run" \
  "$(contains "$dtb_req" '^job dispatch-two-builds-same=true$')"
check "request of dispatch-two-builds: Go step runs" \
  "$(contains "$dtb_req" '^Two-build tests of the Dispatch server=true$')"
dtb_rel=$(steps_job dispatch-two-builds --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old" --verdicts false)
check "release comparison: dispatch-two-builds-same does not admit the run, as today" \
  "$(contains "$dtb_rel" '^job dispatch-two-builds-same=false$')"
check "release comparison: Go step still runs" \
  "$(contains "$dtb_rel" '^Two-build tests of the Dispatch server=true$')"
lint_req=$(steps_job lint --event workflow_dispatch --ref refs/heads/feature --input job=lint --verdicts false)
# --steps prints each step whose if: reads an input: the go_notices steps, and lint's three
# merge-group steps whose if: admits the merge queue's replacement run through merge-group-base,
# which a request does not set, so those three alone are skipped: the step that finds main's
# commit under the merge group (INFRA-6699) and the two pull-request and merge-group checks.
check "request of lint: both go_notices steps run, and only lint's base step and its two merge-group checks are skipped" \
  "$(is "$(grep -cF 'Check the legion release'\''s version paths cover every package the binary links=true' <<<"$lint_req")|$(grep -cF 'Check every Go release archive'\''s third-party notices can be written and the cross-built commands compile=true' <<<"$lint_req")|$(grep '=false$' <<<"$lint_req" | tr '\n' '|')" \
    "1|1|Check every shell file the change adds or edits with ShellCheck at error severity=false|Check the daemon API contract: no numbered entry is added or renumbered, an entry and its fixture stay, and no file commits a number=false|Find main's commit under this merge group=false|")"
# all_steps_diff <model> <workflow> <job>: step/called-job labels (without the [assignment] tail)
# where a passing merge_group run with every filter true evaluates true and an accepted request of
# <job> does not, one per line, sorted unique.
all_steps_diff() {
  local model=$1 workflow=$2 job=$3 out rc=0
  out=$(python3 - "$model" "$workflow" "$filters" "$job" <<'PY'
import subprocess, sys
model, workflow, filters, job = sys.argv[1:5]
def run(args):
    r = subprocess.run([sys.executable, model, workflow, "--filters", filters, "--verdicts", "true", "--all-steps", job, *args],
                       capture_output=True, text=True)
    if r.returncode != 0:
        sys.stderr.write(r.stderr)
        sys.exit(r.returncode)
    return dict(line.rsplit("=", 1) for line in r.stdout.splitlines() if "=" in line)
mg = run(["--event", "merge_group"])
rq = run(["--event", "workflow_dispatch", "--ref", "refs/heads/feature", "--input", f"job={job}"])
missing = set()
for key, val in mg.items():
    if val == "true" and rq.get(key) != "true":
        missing.add(key.rsplit("[", 1)[0])
for item in sorted(missing):
    print(item)
PY
) || rc=$?
  if [ "$rc" -ne 0 ]; then echo "ERROR(exit $rc)"; return 0; fi
  [ -z "$out" ] || printf '%s\n' "$out"
}

echo "case: step inventory (--all-steps): every step and called job a merge group runs runs on a request, but lint's pull-request and merge-group steps, tool-fallback's merge-group base and the probe"
# The one literal exception list. Lint's pull-request and merge-group steps (lint is no held-back
# suite, and every pull-request push runs them), with the step that finds main's commit under a
# merge group for lint's two merge-group steps. And tool-fallback's step that finds main's commit
# under a merge group: a request has no merge group, so its negative control installs from the
# request's own head, github.sha, as every dispatch did before that step (tool-fallback is no
# held-back suite either). And INFRA-7845's probe, the test job's step that ends its runner on a
# merge group alone (rule 30's named exception, ci_workflow_rules.GROUP_TERM_PROBE).
step_exceptions=(
  "lint/lint/Check the daemon API contract: no numbered entry is added or renumbered, an entry and its fixture stay, and no file commits a number"
  "lint/lint/Check every shell file the change adds or edits with ShellCheck at error severity"
  "lint/lint/Build the quality report"
  "lint/lint/Find main's commit under this merge group"
  "tool-fallback/tool-fallback/Find main's commit under this merge group"
  "test/test/End this runner when the group adds the probe line"
)
step_inv_unexpected=""
step_inv_count=0
while IFS=$'\t' read -r jid closure; do
  case $jid in private-names | changelog-fragments | worker-image | pr-title) continue ;; esac
  step_inv_count=$((step_inv_count + 1))
  diff_out=$(all_steps_diff "$self_model" "$ci" "$jid" 2>"$work/all-steps.err") || {
    step_inv_unexpected+="$jid: ERROR $(cat "$work/all-steps.err"); "
    continue
  }
  while IFS= read -r item; do
    [ -n "$item" ] || continue
    allowed=no
    for ex in "${step_exceptions[@]}"; do
      [ "$jid/$item" != "$ex" ] || allowed=yes
    done
    [ "$allowed" = yes ] || step_inv_unexpected+="$jid:$item; "
  done <<<"$diff_out"
done < <(yq_inventory_plan "$ci" "$repo/.github/wait-in-place-producers.yaml")
check "checked all $step_inv_count requestable jobs with --all-steps" "$(is "$((step_inv_count >= 50))" 1)"
check "zero steps or called jobs missed outside the exception list${step_inv_unexpected:+ ($step_inv_unexpected)}" \
  "$(is "$step_inv_unexpected" "")"

echo "case: --all-steps preservation and negative controls catch event, free-read, course, cancelled and step-gate skips"
mem_step="      - name: Memory tests of the CI store"
if pres=$(copy_with "$work/mem-free-read-only" ci-job-dispatch-memory.yaml \
  "$mem_step" "$mem_step"$'\n'"        if: steps.service-address.outputs.address != ''"); then
  check "preservation: a step gated on steps.service-address.outputs.address != '' alone runs on a request wherever it runs on a merge group" \
    "$(is "$(all_steps_diff "$self_model" "$pres" dispatch-memory)" "")"
else
  check "copy_with added free-read guard to dispatch-memory" false
fi
if neg=$(copy_with "$work/mem-skip-dispatch" ci-job-dispatch-memory.yaml \
  "$mem_step" "$mem_step"$'\n'"        if: github.event_name != 'workflow_dispatch'"); then
  check "negative (event): dispatch-memory itself still starts on its request" \
    "$(is "$(jobs_of "$neg" --event workflow_dispatch --ref refs/heads/feature --input job=dispatch-memory)" "changes ci-ok dispatch-memory ")"
  check "  and --all-steps fails naming Memory tests of the CI store" \
    "$(contains "$(all_steps_diff "$self_model" "$neg" dispatch-memory)" 'Memory tests of the CI store')"
else
  check "copy_with added dispatch skip to dispatch-memory" false
fi
if neg=$(copy_with "$work/mem-free-read-skip" ci-job-dispatch-memory.yaml \
  "$mem_step" "$mem_step"$'\n'"        if: steps.service-address.outputs.address != '' && github.event_name != 'workflow_dispatch'"); then
  check "negative (free read): --all-steps fails naming Memory tests of the CI store" \
    "$(contains "$(all_steps_diff "$self_model" "$neg" dispatch-memory)" 'Memory tests of the CI store')"
else
  check "copy_with added free-read + dispatch skip to dispatch-memory" false
fi
if neg=$(copy_with "$work/mem-course-skip" ci-job-dispatch-memory.yaml \
  "$mem_step" "$mem_step"$'\n'"        if: failure() || github.event_name != 'workflow_dispatch'"); then
  check "negative (course): --all-steps fails naming Memory tests of the CI store" \
    "$(contains "$(all_steps_diff "$self_model" "$neg" dispatch-memory)" 'Memory tests of the CI store')"
else
  check "copy_with added failure || dispatch skip to dispatch-memory" false
fi
if neg=$(copy_with "$work/test-cancel-skip" ci-job-test.yaml \
  "if: cancelled() && steps.harness-wait.outcome == 'skipped'" \
  "if: cancelled() && steps.harness-wait.outcome == 'skipped' && github.event_name != 'workflow_dispatch'"); then
  check "negative (cancelled course): --all-steps fails naming Name the script harnesses a cancelled job left" \
    "$(contains "$(all_steps_diff "$self_model" "$neg" test)" 'Name the script harnesses a cancelled job left')"
else
  check "copy_with added dispatch skip to cancelled step in ci-job-test.yaml" false
fi
if neg=$(copy_with "$work/dtb-no-request-term" ci-job-dispatch-two-builds.yaml \
  " || inputs.request != ''" ""); then
  check "negative (request term): dropping inputs.request != '' fails naming dispatch-two-builds-same" \
    "$(contains "$(all_steps_diff "$self_model" "$neg" dispatch-two-builds)" 'dispatch-two-builds-same')"
else
  check "copy_with found inputs.request term in ci-job-dispatch-two-builds.yaml" false
fi
bad_gates=$(scripts_model_copy "$work/scope-no-step-gates" ci-scope.sh \
  '$own + $gates + ($flags - $tested) | unique | .[]' \
  '$own + ($flags - $tested - $gates) | unique | .[]')
lint_no_gates=$(all_steps_diff "$bad_gates" "$ci" lint)
check "negative (step gates off): lint diff names the two go_notices steps" \
  "$(is "$(grep -cF 'Check the legion release'\''s version paths' <<<"$lint_no_gates")|$(grep -cF 'Check every Go release archive'\''s third-party notices' <<<"$lint_no_gates")" "1|1")"
dtb_no_gates=$(all_steps_diff "$bad_gates" "$ci" dispatch-two-builds)
check "negative (step gates off): dispatch-two-builds diff names the Go step and dispatch-two-builds-same" \
  "$(is "$(grep -cFx 'dispatch-two-builds/Two-build tests of the Dispatch server' <<<"$dtb_no_gates")|$(grep -cFx 'dispatch-two-builds-same/<job>' <<<"$dtb_no_gates")" "1|1")"

echo "case: --all-steps refuses a non-literal strategy.matrix and an unmodelled context"
matrix_wf=$(router_tree "$work/all-steps-expr-matrix" "    outputs: {}" "$(cat <<'YAML'
  sample:
    strategy:
      matrix: ${{ fromJSON('{"a":[1]}') }}
    steps:
      - name: s
        run: echo hi
YAML
)")
set +e
err=$("$self_model" "$matrix_wf" --filters "$work/filters.yaml" --event merge_group --all-steps sample 2>&1 >/dev/null)
status=$?
set -e
check "non-literal strategy.matrix exits 2" "$(is "$status" 2)"
check "  naming non-literal strategy.matrix" "$(contains "$err" 'non-literal strategy\.matrix')"
bad_ctx_wf=$(router_tree "$work/all-steps-bad-ctx" "    outputs: {}" "$(cat <<'YAML'
  sample:
    steps:
      - name: s
        if: github.actor == 'bot'
        run: echo hi
YAML
)")
set +e
err=$("$self_model" "$bad_ctx_wf" --filters "$work/filters.yaml" --event merge_group --all-steps sample 2>&1 >/dev/null)
status=$?
set -e
check "unmodelled context under --all-steps exits 2" "$(is "$status" 2)"
check "  naming github.actor" "$(contains "$err" 'context github\.actor is outside the modelled contexts')"

# R3 (plan of INFRA-7844, D3, and its Trace rows): a pull_request run's group is its pull request
# and head, so a second event at that head waits for the first and a newer head's run starts beside
# the older one, whose run the cancel step of changelog-fragments cancels
# (ci-pull-request-runs.test.sh holds that script); a run whose scope step found the work done at
# its head (same_head_run) starts no work job and never runs the reconcile step. The heads are pull
# request #7307's head and its parent (testdata/ci-pull-request-runs/pull-7307.json and
# event-synchronize.json); every pull request the model evaluates is number 1.
prr_fixtures="$script_dir/testdata/ci-pull-request-runs"
r3_head=a8cd52e24e851015ee8ff157d8ab0912f159fe17
r3_other=9c5733ac64829e3ada81f92efbfc2856b91b7d05
r3_closed="$repo/.github/workflows/tests-closed.yaml"
r3_cancel_step="Cancel the runs of this pull request's older heads"
r3_warn_step="Warn about added changelog fragments"
r3_reconcile_step="Set every other ci-ok on this head to this job's conclusion"
# field_of <what concurrency_of printed> <name>: one of its fields.
field_of() { tr ' ' '\n' <<<"$1" | sed -n "s/^$2=//p"; }
# r3_all <value>...: true when every value is true; r3_held <on ci.yaml> <on the copy>: the case
# passes on the workflow as it is and fails on its control's copy.
r3_all() {
  local value
  for value in "$@"; do
    [ "$value" = true ] || { echo false; return 0; }
  done
  echo true
}
r3_held() { r3_all "$1" "$([ "$2" = false ] && echo true || echo false)"; }
r3_at() { date -u -d "@$(($(date -u +%s) + $1))" +%Y-%m-%dT%H:%M:%SZ; }
# r3_term_dropped <dir> <job> [<step name>]: a copy of the workflows under <dir> whose ci.yaml has
# the skip term `!needs.changes.outputs.same_head_run` taken out of the `if:` of <job>, or of its
# step <step name>, with the `&&` beside it; echoes the copy's ci.yaml, or fails naming the `if:`
# that holds no such term.
r3_term_dropped() {
  mkdir -p "$1/.github/workflows"
  cp "$repo/.github/workflows/"*.yaml "$1/.github/workflows/"
  python3 - "$1/.github/workflows/ci.yaml" "$2" "${3:-}" <<'PY' || return 1
import re
import sys

path, job, step = sys.argv[1:]
lines = open(path).read().split("\n")
start = lines.index(f"  {job}:")
end = next((i for i in range(start + 1, len(lines)) if re.fullmatch(r"  [A-Za-z0-9_-]+:\s*", lines[i])), len(lines))
if step:
    named = next(i for i in range(start, end) if lines[i].strip() == f"- name: {step}")
    after = next((i for i in range(named + 1, end) if re.match(r"\s{6}- ", lines[i])), end)
    target = next((i for i in range(named + 1, after) if re.match(r"\s+if:", lines[i])), None)
else:
    target = next((i for i in range(start + 1, end) if lines[i].startswith("    if: ")), None)
term = r"!needs\.changes\.outputs\.same_head_run"
new, n = re.subn(rf"{term}\s*&&\s*|\s*&&\s*{term}", "", lines[target] if target is not None else "", count=1)
if n != 1:
    sys.exit(f"r3_term_dropped: the if: of {job}{' step ' + step if step else ''} holds no {term}")
lines[target] = new
open(path, "w").write("\n".join(lines))
PY
  echo "$1/.github/workflows/ci.yaml"
}
# The concurrency block of this branch's base, INFRA-7843's head (9dd541ae and 4c4b5987 hold it
# alike): a pull request's group is its number alone, and a newer event cancels the run in
# progress. ci.yaml with this block is the negative control of the group rows.
r3_base_group=$(cat <<'EXPR'
${{ github.event_name == 'workflow_dispatch' && inputs.job && format('ci-request-{0}', github.run_id) || format('ci-{0}{1}{2}', github.event_name == 'pull_request' && github.event.pull_request.number || github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main' && github.ref || github.event_name == 'schedule' && format('schedule-{0}', github.run_id) || github.sha, inputs.two-builds-previous && '-' || '', inputs.two-builds-previous) }}
EXPR
)
r3_base_cancel=$(cat <<'EXPR'
${{ !(github.event_name == 'workflow_dispatch' && inputs.job != '') && (github.event_name == 'pull_request' || github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main') }}
EXPR
)
r3_base_copy=$(export R3_GROUP=$r3_base_group R3_CANCEL=$r3_base_cancel &&
  yq_copy "$work/r3-base-group" ci.yaml '.concurrency = {"group": strenv(R3_GROUP), "cancel-in-progress": strenv(R3_CANCEL)}') ||
  r3_base_copy=

echo "case: a pull_request run's group is ci-<number>-<head sha>, it never cancels and queues max; a second event at that head joins that group, another head is another group"
# Negative control: ci.yaml with the base's concurrency block (ci-<number>, cancel on).
r3_group_row() {
  local first second other
  first=$(concurrency_of "$1" --event pull_request --pull-head "$r3_head" --run-id 47600000001)
  second=$(concurrency_of "$1" --event pull_request --pull-head "$r3_head" --run-id 47600000002 --draft)
  other=$(concurrency_of "$1" --event pull_request --pull-head "$r3_other" --run-id 47600000003)
  r3_all "$(is "$(field_of "$first" group)" "ci-1-$r3_head")" "$(is "$(field_of "$first" cancel-in-progress)" false)" \
    "$(is "$(field_of "$first" queue)" max)" "$(is "$second" "$first")" "$(is "$(field_of "$other" group)" "ci-1-$r3_other")"
}
r3_first=$(concurrency_of "$ci" --event pull_request --pull-head "$r3_head" --run-id 47600000001)
r3_second=$(concurrency_of "$ci" --event pull_request --pull-head "$r3_head" --run-id 47600000002 --draft)
r3_two=$(concurrency_of "$ci" --event pull_request --pull-head "$r3_other" --run-id 47600000003)
check "a pull_request run at H keys on its number and its head: ci-1-<H>" "$(is "$(field_of "$r3_first" group)" "ci-1-$r3_head")"
check "  and never cancels the run in progress" "$(is "$(field_of "$r3_first" cancel-in-progress)" false)"
check "  and queues max, so a third event at that head does not replace the one that waits" \
  "$(is "$(field_of "$r3_first" queue)" max)"
check "a second pull_request event at the same head, a draft's among them, joins that group with cancel-in-progress false" \
  "$(r3_all "$(is "$r3_second" "$r3_first")" "$(is "$(field_of "$r3_second" cancel-in-progress)" false)")"
check "two heads of one pull request have two groups" \
  "$(r3_all "$(is "$(field_of "$r3_two" group)" "ci-1-$r3_other")" "$([ "$r3_two" != "$r3_first" ] && echo true || echo false)")"
check "negative control: the base's group (ci-<number>, cancel on) fails this row" \
  "$(r3_held "$(r3_group_row "$ci")" "$([ -n "$r3_base_copy" ] && r3_group_row "$r3_base_copy" || echo true)")"

echo "case: no event gets queue max with cancel-in-progress true, which GitHub refuses"
# Every kind of run ci.yaml starts on. Negative control: a copy with queue max on every event,
# which a dispatch of a branch, whose cancel-in-progress is true, then holds beside it.
r3_events=(
  "a pull request|--event pull_request --pull-head $r3_head"
  "a draft pull request|--event pull_request --draft --pull-head $r3_head"
  "an approval's call|--event pull_request_review"
  "a merge group|--event merge_group --sha $old"
  "a scheduled run|--event schedule --run-id 46000000001"
  "a dispatch of main|--event workflow_dispatch --ref refs/heads/main --sha $old"
  "a dispatch of main naming a job|--event workflow_dispatch --ref refs/heads/main --input job=text-checks"
  "a dispatch of main naming a previous build|--event workflow_dispatch --ref refs/heads/main --input two-builds-previous=$new"
  "a refused dispatch of a branch|--event workflow_dispatch --ref refs/heads/feature --sha $old"
  "a request|--event workflow_dispatch --ref refs/heads/feature --input job=test --run-id 47600000004"
  "the release comparison on a tag|--event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous=$old"
  "the release comparison on a branch|--event workflow_dispatch --ref refs/heads/feature --input two-builds-previous=$old"
)
# r3_max_beside_cancel <workflow>: the events of r3_events whose run gets queue max beside
# cancel-in-progress true, or that the model cannot evaluate, joined by `; `.
r3_max_beside_cancel() {
  local entry got bad=''
  for entry in "${r3_events[@]}"; do
    # shellcheck disable=SC2086 # the arguments are words with no space in them
    got=$(concurrency_of "$1" ${entry#*|})
    if [[ $got == ERROR* ]]; then
      bad+="${entry%%|*} (${got% }); "
    elif [ "$(field_of "$got" queue)" = max ] && [ "$(field_of "$got" cancel-in-progress)" = true ]; then
      bad+="${entry%%|*}; "
    fi
  done
  printf '%s' "$bad"
}
r3_bad=$(r3_max_beside_cancel "$ci")
check "none of the ${#r3_events[@]} kinds of run${r3_bad:+ (but: $r3_bad)}" "$(is "$r3_bad" "")"
if r3_copy=$(yq_copy "$work/r3-queue-max" ci.yaml '.concurrency.queue = "max"'); then
  r3_copy_bad=$(r3_max_beside_cancel "$r3_copy")
  check "negative control: a copy with queue max on every event fails it, on a refused dispatch of a branch among others" \
    "$(r3_all "$(r3_held "$(is "$r3_bad" "")" "$(is "$r3_copy_bad" "")")" "$(contains "$r3_copy_bad" "a refused dispatch of a branch")")"
else
  check "yq_copy set queue max on every event" false
fi

echo "case: tests-closed.yaml's group equals ci.yaml's for that pull request and head, with cancel-in-progress true"
# A close cancels the live run of its head, and each run that waits behind it, and no other head's.
# Negative control: a tests-closed.yaml copy keyed on the number alone.
r3_closed_row() {
  local closed=$1 workflow=$2 head results=() at_head at_other
  for head in "$r3_head" "$r3_other"; do
    at_head=$(concurrency_of "$closed" --event pull_request --pull-head "$head")
    results+=("$(is "$(field_of "$at_head" group)" "$(field_of "$(concurrency_of "$workflow" --event pull_request --pull-head "$head")" group)")"
      "$(is "$(field_of "$at_head" cancel-in-progress)" true)")
  done
  at_head=$(field_of "$(concurrency_of "$closed" --event pull_request --pull-head "$r3_head")" group)
  at_other=$(field_of "$(concurrency_of "$closed" --event pull_request --pull-head "$r3_other")" group)
  results+=("$([ -n "$at_head" ] && [ "$at_head" != "$at_other" ] && echo true || echo false)")
  r3_all "${results[@]}"
}
r3_close=$(concurrency_of "$r3_closed" --event pull_request --pull-head "$r3_head")
check "a close at H joins the group of ci.yaml's run at H" \
  "$(is "$(field_of "$r3_close" group)" "$(field_of "$r3_first" group)")"
check "  and cancels in progress" "$(is "$(field_of "$r3_close" cancel-in-progress)" true)"
check "a close at another head joins that head's group, not H's" \
  "$(r3_all "$(is "$(field_of "$(concurrency_of "$r3_closed" --event pull_request --pull-head "$r3_other")" group)" \
    "$(field_of "$r3_two" group)")" "$([ "$(field_of "$r3_close" group)" != "$(field_of "$r3_two" group)" ] && echo true || echo false)")"
if r3_copy=$(yq_copy "$work/r3-closed-number" tests-closed.yaml '.concurrency.group = "ci-${{ github.event.pull_request.number }}"'); then
  check "negative control: a tests-closed.yaml copy keyed on the number alone fails this row" \
    "$(r3_held "$(r3_closed_row "$r3_closed" "$ci")" "$(r3_closed_row "$r3_copy" "$ci")")"
else
  check "yq_copy keyed tests-closed.yaml on the number alone" false
fi

echo "case: a request, and a replacement, keep the group of their own run id"
# A request that names a pull request at its head is no pull_request run, so it never joins that
# head's group. The replacement's inputs replaces-run and attempt are R2's (T3): its check reads
# them where ci.yaml declares them. Negative control: a copy without the request's arm, whose
# request then keys on its branch and cancels.
r3_request_row() {
  local got
  got=$(concurrency_of "$1" --event workflow_dispatch --ref refs/heads/legion/INFRA-7838 --sha "$r3_head" --run-id 47600000011 \
    --input job=test --input pull-request=7307 --input head-sha="$r3_head" --input issue=INFRA-7844 --input check=c-test-at-head)
  r3_all "$(is "$(field_of "$got" group)" ci-request-47600000011)" "$(is "$(field_of "$got" cancel-in-progress)" false)"
}
r3_request=$(r3_request_row "$ci")
check "a request at pull request #7307's head keys on its run id and never cancels" "$r3_request"
r3_queue_branch=$(jq -r .head_branch "$script_dir/testdata/ci-replacement/run-47251097814.json")
r3_queue_head=$(jq -r .head_sha "$script_dir/testdata/ci-replacement/run-47251097814.json")
r3_replacement=$(concurrency_of "$ci" --event workflow_dispatch --ref "refs/heads/$r3_queue_branch" --sha "$r3_queue_head" \
  --run-id 47600000012 --input job=changes --input replaces-run=47251097814 --input attempt=1)
check "a replacement (job=changes, replaces-run, attempt) keys on its run id and never cancels" \
  "$(r3_all "$(is "$(field_of "$r3_replacement" group)" ci-request-47600000012)" "$(is "$(field_of "$r3_replacement" cancel-in-progress)" false)")"
if r3_copy=$(copy_with "$work/r3-no-request-arm" ci.yaml \
  "github.event_name == 'workflow_dispatch' && inputs.job && format('ci-request-{0}', github.run_id) || " ""); then
  check "negative control: a copy without the request's arm fails the request's check" "$(r3_held "$r3_request" "$(r3_request_row "$r3_copy")")"
else
  check "copy_with found the request's arm of the group" false
fi

# r3_runs_at_head <dir> <run>...: a directory of answers for testdata/ci-replacement/gh (its header
# gives the layout) on pull request 1 at r3_head: the runs at that head, each run's own read, and
# the pull request's read, created two hours before. Each <run> is `<id>:<status>:<conclusion>:<age
# in seconds>`, a run of runs-in_progress.json's shape at r3_head; run 47562656293's jobs are
# jobs-ready.json's, whose work jobs ran, or jobs-cancelled.json's where it ended cancelled.
r3_runs_at_head() {
  local dir=$1 spec id status conclusion age
  shift
  mkdir -p "$dir"
  : > "$dir/head.jsonl"
  for spec in "$@"; do
    IFS=: read -r id status conclusion age <<<"$spec"
    jq -c --argjson id "$id" --arg status "$status" --argjson conclusion "$conclusion" --arg created "$(r3_at "-$age")" \
      --arg head "$r3_head" '.workflow_runs[0] | .id = $id | .status = $status | .conclusion = $conclusion
        | .head_sha = $head | .head_commit.id = $head | .created_at = $created | .run_started_at = $created
        | .updated_at = $created | .run_attempt = 1 | .head_branch = "legion/INFRA-7838"
        | .pull_requests = [.pull_requests[0] | .number = 1 | .head.ref = "legion/INFRA-7838" | .head.sha = $head]' \
      "$prr_fixtures/runs-in_progress.json" | tee "$dir/run-$id.json" >> "$dir/head.jsonl"
  done
  jq -s '{total_count: length, workflow_runs: .}' "$dir/head.jsonl" > "$dir/head.json"
  rm "$dir/head.jsonl"
  jq --arg head "$r3_head" --arg created "$(r3_at -7200)" '.number = 1 | .head.sha = $head | .created_at = $created' \
    "$prr_fixtures/pull-7307.json" > "$dir/pull.json"
  if [ -e "$dir/run-47562656293.json" ]; then
    if [ "$(jq -r .conclusion "$dir/run-47562656293.json")" = cancelled ]; then
      jq 'map(.run_id = 47562656293)' "$prr_fixtures/jobs-cancelled.json" > "$dir/jobs-47562656293.json"
    else
      jq 'map(.run_id = 47562656293)' "$prr_fixtures/jobs-ready.json" > "$dir/jobs-47562656293.json"
    fi
  fi
}
# This run (47600000100, in progress, created five minutes before) and run 47562656293 at its head,
# created fifteen minutes before, completed failure with its work jobs run: S1's state, under which
# the scope step writes same_head_run=47562656293.
r3_runs_at_head "$work/r3-found" 47600000100:in_progress:null:300 '47562656293:completed:"failure":900'
printf 'same_head_run=47562656293\n' > "$work/r3-skip-scope.out"

echo "case: a run with same_head_run set starts changes, pr-title, changelog-fragments and ci-ok, and no other job of ci.yaml"
# Over every job of ci.yaml (yq's list), with every filter true and every lane label, so that only
# the skip holds a job back. Negative control: a copy without the term on lint, which then starts.
r3_skip_jobs() {
  jobs_of "$1" --event pull_request --pull-head "$r3_head" "${all_lane_labels[@]}" --step-outputs scope="$work/r3-skip-scope.out"
}
# The four, sorted as jobs_of prints the jobs that start.
r3_four=$(printf '%s\n' changes pr-title changelog-fragments ci-ok | sort | tr '\n' ' ')
r3_all_jobs=$(yq -r '.jobs | keys | .[]' "$ci" | sort | tr '\n' ' ')
r3_got=$(r3_skip_jobs "$ci")
r3_started_else='' r3_missing=''
for r3_job in $r3_all_jobs; do
  if [[ " $r3_four" == *" $r3_job "* ]]; then
    [[ " $r3_got" == *" $r3_job "* ]] || r3_missing+="$r3_job "
  else
    [[ " $r3_got" != *" $r3_job "* ]] || r3_started_else+="$r3_job "
  fi
done
check "the four are jobs of ci.yaml" \
  "$(is "$(for r3_job in $r3_four; do [[ " $r3_all_jobs" == *" $r3_job "* ]] || echo "$r3_job"; done)" "")"
check "of the $(wc -w <<<"$r3_all_jobs") jobs of ci.yaml it starts the four${r3_missing:+ (missing: $r3_missing)}, and no other${r3_started_else:+ (but: $r3_started_else)}" \
  "$(is "$r3_got" "$r3_four")"
check "the same with the scope step run over a run at its head that did the work (S1), which writes same_head_run itself" \
  "$(is "$(jobs_of "$ci" --event pull_request --pull-head "$r3_head" --run-id 47600000100 "${all_lane_labels[@]}" \
    --pull-request-runs "$work/r3-found")" "$r3_four")"
if r3_copy=$(r3_term_dropped "$work/r3-lint-no-skip" lint); then
  check "negative control: a copy without the term on lint starts lint too" "$(r3_held "$(is "$r3_got" "$r3_four")" "$(is "$(r3_skip_jobs "$r3_copy")" "$r3_four")")"
else
  check "r3_term_dropped found the skip term on lint" false
fi

echo "case: a run whose scope step writes no same_head_run starts its work as a run does today"
# The scope step runs over the runs at its head: a read GitHub refuses at every attempt (S6), no
# other run, and a run that ended cancelled (S3). Each starts what a pull request starts today, with
# every filter true and every lane label, compared with the independently recorded PR baseline.
# Negative controls: a scope step that writes same_head_run on a refused read (given as its
# outputs), and one that fails (--fail-step scope).
r3_runs_at_head "$work/r3-refused" 47600000100:in_progress:null:300
rm "$work/r3-refused/head.json"
: > "$work/r3-refused/head.refused"
r3_runs_at_head "$work/r3-alone" 47600000100:in_progress:null:300
r3_runs_at_head "$work/r3-cancelled" 47600000100:in_progress:null:300 '47562656293:completed:"cancelled":900'
r3_today() { jobs_ci --event pull_request --pull-head "$r3_head" --run-id 47600000100 "${all_lane_labels[@]}" "$@"; }
for r3_answers in refused alone cancelled; do
  check "the runs at its head $r3_answers: the jobs a pull request starts today" \
    "$(is "$(r3_today --pull-request-runs "$work/r3-$r3_answers")" "$r1_pr_jobs")"
done
r3_refused_today=$(is "$(r3_today --pull-request-runs "$work/r3-refused")" "$r1_pr_jobs")
check "negative control: a scope step that writes same_head_run on a refused read starts less" \
  "$(r3_held "$r3_refused_today" "$(is "$(r3_today --pull-request-runs "$work/r3-refused" --step-outputs scope="$work/r3-skip-scope.out")" "$r1_pr_jobs")")"
check "negative control: a scope step that fails on a refused read starts less" \
  "$(r3_held "$r3_refused_today" "$(is "$(r3_today --pull-request-runs "$work/r3-refused" --fail-step scope 2>/dev/null)" "$r1_pr_jobs")")"

echo "case: the cancel step runs on every pull_request run, a draft's included, before the warning step, and on no other event"
# Negative control: a copy whose cancel step stands after the warning step.
r3_steps_in_order() {
  "$self_model" "$1" --filters "$filters" --steps changelog-fragments "${@:2}" || echo "ERROR(exit $?)"
}
# r3_before_warning <--steps output>: the cancel step runs, and its line comes before the warning
# step's.
r3_before_warning() {
  local cancel warn
  cancel=$({ grep -nFx "$r3_cancel_step=true" <<<"$1" || echo 0:; } | head -1 | cut -d: -f1)
  warn=$({ grep -nF "$r3_warn_step=" <<<"$1" || echo 0:; } | head -1 | cut -d: -f1)
  [ "$cancel" -gt 0 ] && [ "$warn" -gt "$cancel" ] && echo true || echo false
}
check "changelog-fragments holds the step cancel-older-heads, named as the jobs API and the checks read it" \
  "$(is "$(yq -r '.jobs["changelog-fragments"].steps[] | select(.id == "cancel-older-heads") | .name' "$ci")" "$r3_cancel_step")"
check "  and actions: write, which a force-cancel needs" \
  "$(is "$(yq -r '.jobs["changelog-fragments"].permissions.actions' "$ci")" write)"
r3_pr_steps=$(r3_steps_in_order "$ci" --event pull_request --pull-head "$r3_head")
check "a pull_request run: the job runs, and the cancel step runs before the warning step" \
  "$(r3_all "$(contains "$r3_pr_steps" '^job changelog-fragments=true$')" "$(r3_before_warning "$r3_pr_steps")")"
check "a draft's pull_request run: the same" \
  "$(r3_all "$(contains "$(r3_steps_in_order "$ci" --event pull_request --draft)" '^job changelog-fragments=true$')" \
    "$(r3_before_warning "$(r3_steps_in_order "$ci" --event pull_request --draft)")")"
for r3_entry in "${r3_events[@]:2}"; do
  # A dispatch of main that names a previous build fails its scope step (ci-scope.sh exits 1 there),
  # so its changes job fails there.
  r3_failing=()
  [[ $r3_entry != "a dispatch of main naming a previous build|"* ]] || r3_failing=(--fail-step scope)
  # shellcheck disable=SC2086 # the arguments are words with no space in them
  r3_other_steps=$(r3_steps_in_order "$ci" ${r3_entry#*|} "${r3_failing[@]}" 2>/dev/null)
  check "${r3_entry%%|*}: the cancel step does not run" \
    "$(r3_all "$(contains "$r3_other_steps" '^job changelog-fragments=false$')" \
      "$([ "$(grep -cFx "$r3_cancel_step=true" <<<"$r3_other_steps" || true)" = 0 ] && echo true || echo false)")"
done
if r3_copy=$(yq_copy "$work/r3-cancel-after" ci.yaml \
  '.jobs["changelog-fragments"].steps |= ([.[] | select(.id != "cancel-older-heads")] + [.[] | select(.id == "cancel-older-heads")])'); then
  check "negative control: a copy whose cancel step stands after the warning step fails it" \
    "$(r3_held "$(r3_before_warning "$r3_pr_steps")" "$(r3_before_warning "$(r3_steps_in_order "$r3_copy" --event pull_request)")")"
else
  check "yq_copy moved the cancel step" false
fi

echo "case: the warning step runs in the courses pass and fail, and not in cancel"
# The fail course is a cancel step that failed: the warning still runs. Negative control: a copy
# without the warning step's !cancelled(), whose warning step runs in the pass course alone.
r3_warning_courses() {
  local got
  got=$("$self_model" "$1" --filters "$filters" --verdicts true --all-steps changelog-fragments --event pull_request) || got=ERROR
  r3_all "$(contains "$got" "^changelog-fragments/$r3_warn_step\[pass\]=true\$")" \
    "$(contains "$got" "^changelog-fragments/$r3_warn_step\[fail\]=true\$")" \
    "$(contains "$got" "^changelog-fragments/$r3_warn_step\[cancel\]=false\$")" \
    "$(contains "$got" "^changelog-fragments/$r3_cancel_step\[pass\]=true\$")"
}
r3_courses=$(r3_warning_courses "$ci")
check "the cancel step runs in pass; the warning step in pass and fail, not in cancel" "$r3_courses"
if r3_copy=$(export R3_WARN=$r3_warn_step &&
  yq_copy "$work/r3-warn-no-cancelled" ci.yaml 'del(.jobs["changelog-fragments"].steps[] | select(.name == strenv(R3_WARN)) | .if)'); then
  check "negative control: a copy without the warning step's !cancelled() fails it" \
    "$(r3_held "$r3_courses" "$(r3_warning_courses "$r3_copy")")"
else
  check "yq_copy took the warning step's if: out" false
fi

echo "case: the reconcile step does not run on a run with same_head_run set"
# So a skip run never sets the first run's ci-ok; it runs on a pull_request run as today otherwise.
# Negative control: a copy without the skip term on that step.
r3_reconcile() {
  "$self_model" "$1" --filters "$filters" --steps ci-ok --event pull_request --pull-head "$r3_head" "${@:2}" || echo "ERROR(exit $?)"
}
r3_reconcile_held=$(contains "$(r3_reconcile "$ci" --step-outputs scope="$work/r3-skip-scope.out")" "^$r3_reconcile_step=false\$")
check "with same_head_run set the reconcile step does not run" "$r3_reconcile_held"
check "without it, it runs, as today" "$(contains "$(r3_reconcile "$ci")" "^$r3_reconcile_step=true\$")"
if r3_copy=$(r3_term_dropped "$work/r3-reconcile-no-skip" ci-ok "$r3_reconcile_step"); then
  check "negative control: a copy without the term on the reconcile step runs it" \
    "$(r3_held "$r3_reconcile_held" "$(contains "$(r3_reconcile "$r3_copy" --step-outputs scope="$work/r3-skip-scope.out")" "^$r3_reconcile_step=false\$")")"
else
  check "r3_term_dropped found the skip term on the reconcile step" false
fi

echo "case: the group the scope step prints equals the group ci.yaml evaluates for a pull_request run at that head"
# The scope step (id scope) runs as the runner runs it: its env: as the model evaluates it, its run:
# by bash -e from a root holding this repository's .github, on a synchronize of pull request 1 at
# r3_head, over the runs at its head of S1, whose run it also names. Negative control: ci.yaml with
# the base's group (ci-1), which the step's line does not name.
r3_scope_says() {
  local answers=$1 root name run env_json
  root=$(mktemp -d "$work/r3-scope.XXXXXX")
  name=$(yq -r '.jobs.changes.steps[] | select(.id == "scope") | .name' "$host")
  run=$(yq -r '.jobs.changes.steps[] | select(.id == "scope") | .run' "$host")
  env_json=$("$self_model" "$ci" --filters "$filters" --event pull_request --pull-head "$r3_head" --run-id 47600000100 \
    --pull-request-runs "$answers" --step-env "$name") || { echo "ERROR: --step-env $name"; return 0; }
  mkdir -p "$root/bin" "$root/state" "$root/tmp"
  ln -s "$repo/.github" "$root/.github"
  ln -s "$script_dir/testdata/ci-replacement/gh" "$root/bin/gh"
  jq --arg head "$r3_head" --arg created "$(r3_at -7200)" '.number = 1 | .pull_request.number = 1 | .after = $head
    | .pull_request.head.sha = $head | .pull_request.created_at = $created' "$prr_fixtures/event-synchronize.json" > "$root/event.json"
  local -a env_args=()
  mapfile -t env_args < <(jq -r 'to_entries[] | "\(.key)=\(.value)"' <<<"$env_json")
  (cd "$root" && env "${env_args[@]}" PATH="$root/bin:$PATH" GITHUB_EVENT_NAME=pull_request GITHUB_EVENT_PATH="$root/event.json" \
    GITHUB_REF=refs/pull/1/merge GITHUB_SHA="$old" GITHUB_REPOSITORY=cybermonklabs/legion GITHUB_REPOSITORY_OWNER=cybermonklabs \
    GITHUB_RUN_ID=47600000100 GITHUB_RUN_ATTEMPT=1 GITHUB_OUTPUT="$root/output" GITHUB_STEP_SUMMARY="$root/summary" \
    RUNNER_TEMP="$root/tmp" GH_RETRY_SECONDS=0 CI_RUNS_GH_PULL_REQUEST_RUNS="$answers" CI_RUNS_GH_STATE="$root/state" \
    bash -e -c "$run" 2>&1) || true
}
# r3_names_group <log> <group>: a line of the log names the group, whole, after the word group.
r3_names_group() {
  [ -n "$2" ] && grep -Eq -- "group.*(^|[^[:alnum:]_./-])${2//./\\.}([^[:alnum:]_./-]|\$)" <<<"$1" && echo true || echo false
}
r3_says=$(r3_scope_says "$work/r3-found")
r3_group=$(field_of "$r3_first" group)
r3_says_group=$(r3_names_group "$r3_says" "$r3_group")
check "the scope step's log names the group ci.yaml evaluates, $r3_group" "$r3_says_group"
check "  and the run whose work it found, 47562656293" "$(contains "$r3_says" '\b47562656293\b')"
if [ -n "$r3_base_copy" ]; then
  check "negative control: ci.yaml with the base's group fails it" \
    "$(r3_held "$r3_says_group" "$(r3_names_group "$r3_says" "$(field_of "$(concurrency_of "$r3_base_copy" --event pull_request --pull-head "$r3_head")" group)")")"
else
  check "yq_copy gave ci.yaml the base's concurrency" false
fi

# R2 (plan of INFRA-7844, D2, and its Trace rows): the merge queue's replacement run. Its scope step
# runs the replacement selector (ci-replacement.test.sh holds what it accepts and refuses) over the
# stand-in gh of testdata/ci-replacement, serving the replaced run 47251097814, a jobs file and a
# merge-group-work record, and the stand-in classifier (--classifier). An accepted job=<J> starts J
# and its consumers and no other job, each flag and step gate as the record gives it, the recorded
# matched_filters and no new selection; an accepted job=changes runs the paths filter over the
# record's base_sha..head_sha, so its jobs and steps are a merge group's over that range. Every step
# that reads the group's base reads what a merge_group run at this head gives that step for that
# record: the record's base_sha for a step that checks the change, the event base (event_base_sha)
# for priority-conflicts' read of the group's own entry (decision 9). Each record a case needs is
# built in $work from the hand-made one (testdata/ci-replacement/README.md). What each case expects
# is read here: the consumers and the flags with this harness's own walk of ci.yaml (r2_facts), the
# jobs and steps of a merge group by the model's merge_group run. Until T3 declares replaces-run
# and attempt, the model refuses each replacement's inputs as undeclared, so these cases fail.
r2_fixtures="$script_dir/testdata/ci-replacement"
r2_run_file="$r2_fixtures/run-47251097814.json"
r2_branch=$(jq -r .head_branch "$r2_run_file")
r2_head=$(jq -r .head_sha "$r2_run_file")
r2_bot='github-actions[bot]'
# The two bases of a record in which they differ, as they will once INFRA-6699 lands: base_sha, the
# group's selector's base (run 47251097814's), and the event's merge_group.base_sha.
r2_base=$(jq -r .base_sha "$r2_fixtures/zip-15805860071/merge-group-work.json")
r2_event_base=4c4b5987a486877e83a03d4c0b89911be30f8096
yq -o=json '.' "$ci" > "$work/r2-ci.json"
yq -o=json '.' "$repo/.github/wait-in-place-producers.yaml" > "$work/r2-producers.json"
# The changes job's outputs, off the file ci.yaml's changes job calls (workflow_paths.router).
python3 "$script_dir/workflow_paths.py" "$ci" | jq .outputs > "$work/r2-router-outputs.json"
# r2_facts <job> [<workflow JSON> <producers JSON>]: this harness's reading of the graph, as
# ci-replacement.test.sh reads it: {members: the job and its consumers (each job whose needs: names
# a member, or whose producers entry does, until nothing is added, ci-ok aside), flags: the flags
# the if: of a member tests, gates: the step gates, all: every flag of changes}.
r2_facts() {
  python3 - "${2:-$work/r2-ci.json}" "${3:-$work/r2-producers.json}" "$1" "$work/r2-router-outputs.json" <<'PY'
import json
import re
import sys

ci = json.load(open(sys.argv[1]))
producers = json.load(open(sys.argv[2])) or {}
job = sys.argv[3]
jobs = ci.get("jobs") or {}


def listed(value):
    return [] if value is None else [value] if isinstance(value, str) else list(value)


# The changes job's own outputs, as the router reading finds them in the file ci.yaml calls.
flags = [name for name, text in (json.load(open(sys.argv[4])) or {}).items()
         if re.search(r"steps\.filter\.outputs\." + re.escape(name) + r"(?![A-Za-z0-9_-])", str(text))]


def named(text):
    return {m for m in re.findall(r"needs\.changes\.outputs\.([A-Za-z0-9_-]+)", text) if m in flags}


members = {job}
grown = True
while grown:
    grown = False
    for other, body in jobs.items():
        if other in members or other == "ci-ok":
            continue
        if set(listed((body or {}).get("needs"))) & members or set(listed(producers.get(other))) & members:
            members.add(other)
            grown = True
tested = set()
for member in members:
    tested |= named(str((jobs.get(member) or {}).get("if", "")))
gates = set()
for body in jobs.values():
    gates |= named(json.dumps({key: value for key, value in (body or {}).items() if key != "if"}))
print(json.dumps({"members": sorted(members), "flags": sorted(tested), "gates": sorted(gates), "all": flags}))
PY
}
r2_flags=$(r2_facts changes | jq -c .all)
# r2_words <text>: its words, sorted and unique, a space after each.
r2_words() { tr ' ' '\n' <<<"$1" | grep -v '^$' | sort -u | tr '\n' ' ' || true; }
# r2_record <name> <jq update>: an artifacts list beside a zip-15805860071 directory whose
# merge-group-work.json is the hand-made record with <jq update> made, in which $flags is every flag
# of changes and $base and $event_base the two bases above; echoes the list's path.
r2_record() {
  local dir=$work/r2-records/$1
  mkdir -p "$dir/zip-15805860071"
  cp "$r2_fixtures/artifacts-one.json" "$dir/artifacts.json"
  jq --argjson flags "$r2_flags" --arg base "$r2_base" --arg event_base "$r2_event_base" "$2" \
    "$r2_fixtures/zip-15805860071/merge-group-work.json" > "$dir/zip-15805860071/merge-group-work.json"
  echo "$dir/artifacts.json"
}
# The record of a group whose changes selected every job, its base_sha and event base apart; and of
# a group whose changes was cancelled, which holds no outputs.
r2_all_true='.base_sha = $base | .event_base_sha = $event_base
  | .changes.outputs |= with_entries(if (.key | IN($flags[])) then .value = "true" else . end)'
r2_all_record=$(r2_record all-true "$r2_all_true")
# The cancelled record is in the shape the real writer gives a lost changes that committed its base
# (ci-ok-replace-capture-cases.sh's after-capture rows): base_source changes-base, no outputs.
r2_cancelled_record=$(r2_record cancelled '.base_sha = $base | .event_base_sha = $event_base | .base_source = "changes-base" | .changes = {result: "cancelled"}')
r2_mf=$(jq -r .changes.outputs.matched_filters "$r2_fixtures/zip-15805860071/merge-group-work.json")
# r2_lost <name> <job name>...: a jobs file of those jobs of run 47251097814, each cancelled, and a
# classes map that classes each outside; sets r2_jobs_file and r2_classes_file.
r2_lost() {
  local name=$1
  shift
  r2_jobs_file=$work/r2-jobs-$name.json
  r2_classes_file=$work/r2-classes-$name.json
  jq -n '[$ARGS.positional | to_entries[] | {id: (146000000000 + .key), run_id: 47251097814, name: .value,
    status: "completed", conclusion: "cancelled", steps: []}]' --args "$@" > "$r2_jobs_file"
  jq -n '[$ARGS.positional[] | {key: ., value: "outside"}] | from_entries' --args "$@" > "$r2_classes_file"
}
# r2_args <job> <artifacts list> <jobs file> <classes file>: sets r2_argv, the model's arguments of
# the queue's replacement of <job>: github-actions[bot] on run 47251097814's queue branch at its
# commit, naming that run, attempt 1, the record that list serves, that jobs file and that map.
r2_args() {
  r2_argv=(--event workflow_dispatch --ref "refs/heads/$r2_branch" --sha "$r2_head" --actor "$r2_bot"
    --run-id 47600000300 --replaced-run "$r2_run_file" --replaced-jobs "$3" --work-record "$2" --classifier "$4"
    --input "job=$1" --input replaces-run=47251097814 --input attempt=1)
}
# r2_replacement <job> [<artifacts list>]: r2_args for a job lost alone (r2_lost), over the record
# of every flag true unless another is given.
r2_replacement() {
  r2_lost "$1" "$1"
  r2_args "$1" "${2:-$r2_all_record}" "$r2_jobs_file" "$r2_classes_file"
}
r2_changes_replacement() {
  r2_lost changes changes
  r2_args changes "${1:-$r2_cancelled_record}" "$r2_jobs_file" "$r2_classes_file"
}
# r2_scope_wrapped <dir> <lines>: a copy of .github/scripts under <dir> whose ci-scope.sh runs the
# real one (as ci-scope.real.sh beside it) and then writes <lines> to GITHUB_OUTPUT, as a selector
# that writes those outputs too; echoes the copy's ci_router_outputs.py.
r2_scope_wrapped() {
  mkdir -p "$1/.github/scripts"
  cp -a "$script_dir/." "$1/.github/scripts/"
  mv "$1/.github/scripts/ci-scope.sh" "$1/.github/scripts/ci-scope.real.sh"
  printf '#!/usr/bin/env bash\nstatus=0\n"$(dirname "$0")/ci-scope.real.sh" || status=$?\nprintf %%s %q >> "$GITHUB_OUTPUT"\nexit "$status"\n' \
    "$2" > "$1/.github/scripts/ci-scope.sh"
  chmod +x "$1/.github/scripts/ci-scope.sh"
  echo "$1/.github/scripts/ci_router_outputs.py"
}
# r2_graph_appended <dir> <text>: a copy of .github/scripts under <dir> whose ci-job-graph.jq ends
# with <text>, a definition that shadows the library's own for a program that includes it; echoes
# the copy's ci_router_outputs.py.
r2_graph_appended() {
  mkdir -p "$1/.github/scripts"
  cp -a "$script_dir/." "$1/.github/scripts/"
  printf '\n%s\n' "$2" >> "$1/.github/scripts/ci-job-graph.jq"
  echo "$1/.github/scripts/ci_router_outputs.py"
}
# r2_model_jobs <model> <workflow> <argument>...: the jobs that start, as jobs_of prints them.
r2_model_jobs() {
  local out rc=0
  out=$("$1" "$2" --filters "$filters" --jobs "${@:3}") || rc=$?
  [ "$rc" -eq 0 ] && { printf '%s\n' "$out" | sort | tr '\n' ' '; } || echo "ERROR(exit $rc) "
}
# r2_eval <model> <mode> <step name> <workflow> <argument>...: ci_router_outputs.py run as its main()
# runs, through its own evaluator, with one reader pointed elsewhere, printing one JSON object:
#   with:<caller>  the `with:` of the step of the job of the file <caller> calls, where --caller with
#                  --step-env reads its `env:` (the fallback checkout's ref);
#   inline:<job>   the `env:` of the step of <job>, a job of the workflow that calls none, its job's
#                  `env:` under it, the job's needs and `if:` read as --jobs reads them and its
#                  earlier steps as --steps reads them (priority-conflicts' MERGE_GROUP_BASE);
#   cache          {key: ...}: the key of the changes job's restore of the base's filters, each
#                  runner.* expression in it read as RUNNER, which the model does not model.
r2_eval() {
  python3 - "$@" <<'PY' 2>&1 || true
import importlib.util
import json
import re
import sys

model, mode, step_name, *argv = sys.argv[1:]
# No bytecode beside the script, as the case "a run over the computed header" holds of every run.
sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("ci_router_outputs_r2", model)
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
original = m.caller_step


def with_of(*args):
    step, at_start, ran = original(*args)
    return dict(step, env=step.get("with") or {}), at_start, ran


def inline_of(workflow, document, caller_id, outputs, context, result, name, *unused):
    job = (document.get("jobs") or {}).get(caller_id) or {}
    if "uses" in job:
        raise m.Refused(f"job {caller_id} calls a workflow: read its step with --caller")
    needs, job_ran = m.inline_needs(document, caller_id, context, True, result, outputs)

    def named(step):
        return str((step or {}).get("name", "")).strip() == name

    walked = m.walk_steps(job, dict(context, needs=needs), job_ran, f"job {caller_id}", stop=named)
    if not walked or not named(walked[-1][0]):
        raise m.Refused(f"job {caller_id} holds no step named {name!r}")
    step, at_start, ran = walked[-1]
    env = dict(job.get("env") or {})
    env.update(step.get("env") or {})
    return dict(step, env=env), at_start, ran


# The changes job's restore of the base's filters, for --step-env through the model's own reader
# of a changes step (started_step), whose key print_cache prints.
def cache_entry(started, chosen, what):
    found = [entry for entry in started if str(entry[0].get("uses", "")).startswith("actions/cache/restore")
             and "ci-filters-base" in str((entry[0].get("with") or {}).get("path", ""))]
    if len(found) != 1:
        raise m.Refused(f"the changes job holds {len(found)} restores of the base's filters, not one")
    return found[0]


def print_cache(step, evaluator, ran, step_if, what):
    if not ran:
        raise m.Refused("the restore of the base's filters is skipped")
    key = re.sub(r"\$\{\{(.*?)\}\}", lambda found: "RUNNER" if "runner." in found.group(1)
                 else m.text_of(evaluator.evaluate(found.group(1))), str(step["with"]["key"]))
    print(json.dumps({"key": key}))


if mode.startswith("with:"):
    m.caller_step = with_of
    extra = ["--caller", mode[5:], "--step-env", step_name]
elif mode.startswith("inline:"):
    m.caller_step = inline_of
    extra = ["--caller", mode[7:], "--step-env", step_name]
else:
    m.started_step = cache_entry
    m.print_step = print_cache
    extra = ["--step-env", step_name]
sys.argv = [model, argv[0], *extra, *argv[1:]]
sys.exit(m.main())
PY
}
# r2_json_field <JSON or error text> <name>: one field of the object, or ERROR and the text.
r2_json_field() { jq -r --arg name "$2" '.[$name] // empty' <<<"$1" 2>/dev/null || echo "ERROR ${1:0:200}"; }
r2_exempt=$(yq -r '.env.CI_OK_EXEMPT' "$ci" | jq -r '.[]' | tr '\n' ' ')

echo "case: an accepted job=ci-images replacement starts ci-images, tool-fallback and tool-fallback-arm"
# The queue's replacement is the one dispatch off main that runs more than one job: ci-images and
# its consumers, which need it. Negative control: a ci-job-graph.jq copy whose consumers finds
# none, which starts ci-images alone.
r2_replacement ci-images
r2_images=$(jobs_ci "${r2_argv[@]}")
r2_images_held=$(is "$r2_images" "changes ci-images ci-ok tool-fallback tool-fallback-arm ")
check "it starts changes, ci-images, ci-ok, tool-fallback and tool-fallback-arm${r2_images:+ (got: $r2_images)}" "$r2_images_held"
r2_copy=$(r2_graph_appended "$work/r2-graph-no-consumers" 'def consumers($job): [];')
check "negative control: the copy whose consumers finds none fails it" \
  "$(r3_held "$r2_images_held" "$(is "$(r2_model_jobs "$r2_copy" "$ci" "${r2_argv[@]}")" "changes ci-images ci-ok tool-fallback tool-fallback-arm ")")"

echo "case: job=J starts J and its consumers and no other job, each with its recorded flag value and the recorded matched_filters"
# For every job this tree's merge group starts that ci-ok judges, changes aside: a record whose
# every flag is true, a jobs file in which J was cancelled
# from outside. It starts changes, ci-ok, J and J's consumers (r2_facts' walk); it writes true
# exactly the flags the if: of those jobs tests and the step gates; matched_filters is the recorded
# one and merge_group_base the record's base_sha. Negative control: the copy that selects anew from
# the head's verdicts, a filter step that runs on the replacement, whose every verdict here is true,
# which starts another job beside test.
r2_inventory_bad='' r2_inventory_count=0
for r2_job in $base_mg_jobs; do
  case " changes ci-ok $r2_exempt" in *" $r2_job "*) continue ;; esac
  r2_inventory_count=$((r2_inventory_count + 1))
  r2_replacement "$r2_job"
  r2_job_facts=$(r2_facts "$r2_job")
  r2_want_jobs=$(r2_words "changes ci-ok $(jq -r '.members | join(" ")' <<<"$r2_job_facts")")
  r2_got_jobs=$(r2_words "$(jobs_ci "${r2_argv[@]}")")
  [ "$r2_got_jobs" = "$r2_want_jobs" ] || r2_inventory_bad+="$r2_job starts ($r2_got_jobs), want ($r2_want_jobs); "
  r2_got=$(outputs "${r2_argv[@]}")
  r2_want_on=$(r2_words "$(jq -r '.flags + .gates | join(" ")' <<<"$r2_job_facts")")
  r2_got_on=$(r2_words "$(on_of "$r2_got")")
  [ "$r2_got_on" = "$r2_want_on" ] || r2_inventory_bad+="$r2_job writes true ($r2_got_on), want ($r2_want_on); "
  [ "$(value "$r2_got" matched_filters)" = "$r2_mf" ] || r2_inventory_bad+="$r2_job: matched_filters is not the recorded one; "
  [ "$(value "$r2_got" merge_group_base)" = "$r2_base" ] || r2_inventory_bad+="$r2_job: merge_group_base is not the record's base_sha; "
done
check "walked all $r2_inventory_count jobs a merge group starts that ci-ok judges" "$(is "$((r2_inventory_count >= 40))" 1)"
check "each starts itself and its consumers alone, with its recorded flags, matched_filters and base${r2_inventory_bad:+ (but: $r2_inventory_bad)}" \
  "$(is "$r2_inventory_bad" "")"
r2_replacement test
r2_test_jobs=$(r2_words "changes ci-ok $(r2_facts test | jq -r '.members | join(" ")')")
if r2_copy=$(copy_with "$work/r2-selects-anew" ci.yaml "!steps.scope.outputs.two_builds_alone && !steps.scope.outputs.requested_jobs && " \
  "!steps.scope.outputs.two_builds_alone && "); then
  check "negative control: the copy that selects anew from the head's verdicts fails job=test" \
    "$(r3_held "$(is "$(r2_words "$(jobs_ci "${r2_argv[@]}")")" "$r2_test_jobs")" \
      "$(is "$(r2_words "$(jobs_of "$r2_copy" "${r2_argv[@]}")")" "$r2_test_jobs")")"
else
  check "copy_with found the requested_jobs term of the filter step" false
fi

echo "case: a recorded false flag of a consumer is not written, nor a step gate recorded false"
# job=ci-images over a record whose ci_images is true and whose tool_fallback, go_notices and
# dispatch_two_builds_go are false: ci_images alone is written true, and the fallbacks do not start.
# Negative controls: the copy that writes every flag no if: tests (the step gates, as a request's
# selector writes them), and the copy that writes each tested flag true whatever the record says.
r2_false_record=$(r2_record false-flags "$r2_all_true"' | .changes.outputs.tool_fallback = "false"
  | .changes.outputs.go_notices = "false" | .changes.outputs.dispatch_two_builds_go = "false"')
r2_replacement ci-images "$r2_false_record"
r2_false_holds() {
  r3_all "$(is "$(r2_words "$(on_of "$(outputs_of "$ci" "${r2_argv[@]}" 2>/dev/null)")")" "ci_images ")" \
    "$(is "$(jobs_ci "${r2_argv[@]}")" "changes ci-images ci-ok ")"
}
r2_false_with() {
  local out rc=0
  out=$("$1" "$ci" --filters "$filters" "${r2_argv[@]}") || rc=$?
  [ "$rc" -eq 0 ] || out="ERROR(exit $rc)"
  r3_all "$(is "$(r2_words "$(on_of "$(sort <<<"$out")")")" "ci_images ")" \
    "$(is "$(r2_model_jobs "$1" "$ci" "${r2_argv[@]}")" "changes ci-images ci-ok ")"
}
r2_false=$(r2_false_holds)
check "ci_images alone is written true, and ci-images starts alone" "$r2_false"
check "negative control: the copy that writes the step gates whatever the record says fails it" \
  "$(r3_held "$r2_false" "$(r2_false_with "$(r2_scope_wrapped "$work/r2-gates-written" $'go_notices=true\ndispatch_two_builds_go=true\n')")")"
check "negative control: the copy that writes each tested flag true fails it" \
  "$(r3_held "$r2_false" "$(r2_false_with "$(r2_scope_wrapped "$work/r2-tested-written" $'tool_fallback=true\n')")")"

echo "case: the filter step does not run on a job=J replacement"
# Negative control: a copy whose filter step runs on a replacement (no requested_jobs term).
r2_replacement test
r2_filter_of() { "$self_model" "$1" --filters "$filters" --filter-step "${r2_argv[@]}" 2>&1 | grep -v '^filters=' | tr '\n' ' '; }
r2_skipped=$(contains "$(r2_filter_of "$ci")" '^runs=false ')
check "a job=test replacement skips the filter step" "$r2_skipped"
if [ -n "${r2_copy:-}" ] && [ -f "$work/r2-selects-anew/.github/workflows/ci.yaml" ]; then
  check "negative control: the copy whose filter step runs on a replacement fails it" \
    "$(r3_held "$r2_skipped" "$(contains "$(r2_filter_of "$work/r2-selects-anew/.github/workflows/ci.yaml")" '^runs=false ')")"
fi

echo "case: job=ci-images starts both fallbacks through the producers file alone (ci.yaml) or through needs: alone (a copy)"
# INFRA-7838 moved the fallbacks' edge to ci-images from needs: to the producers file, so ci.yaml's
# fallbacks need changes alone. A copy whose fallbacks need ci-images again, beside an empty
# producers file, holds the needs: route. Negative control: a consumers copy that ignores the
# producers file, run on ci.yaml.
r2_replacement ci-images
r2_producers=$(jobs_of "$ci" --producers "$repo/.github/wait-in-place-producers.yaml" "${r2_argv[@]}")
r2_producers_held=$(is "$r2_producers" "changes ci-images ci-ok tool-fallback tool-fallback-arm ")
check "ci.yaml: it starts ci-images, tool-fallback and tool-fallback-arm${r2_producers:+ (got: $r2_producers)}" "$r2_producers_held"
r2_copy=$(r2_graph_appended "$work/r2-graph-needs-only" 'def consumers($job):
  . as $g
  | def grow: . as $m | (. + [$g.workflow.jobs | to_entries[] | select(.key != "ci-ok")
      | select([(.value.needs // []) | if type == "string" then . else .[] end] | any(.[]; IN($m[]))) | .key]) | unique;
    [$job] | until(grow == .; grow) | . - [$job];')
check "negative control: the consumers copy that ignores the producers file fails it" \
  "$(r3_held "$r2_producers_held" "$(is "$(r2_model_jobs "$r2_copy" "$ci" --producers "$repo/.github/wait-in-place-producers.yaml" "${r2_argv[@]}")" \
    "changes ci-images ci-ok tool-fallback tool-fallback-arm ")")"
if r2_needs_copy=$(copy_with "$work/r2-fb-needs" ci.yaml \
  $'  tool-fallback:\n    needs: changes\n' $'  tool-fallback:\n    needs: [changes, ci-images]\n' \
  $'  tool-fallback-arm:\n    needs: changes\n' $'  tool-fallback-arm:\n    needs: [changes, ci-images]\n'); then
  printf '{}\n' > "$work/r2-fb-no-producers.yaml"
  check "a copy whose fallbacks need ci-images, with an empty producers file, starts both fallbacks" \
    "$(is "$(jobs_of "$r2_needs_copy" --producers "$work/r2-fb-no-producers.yaml" "${r2_argv[@]}")" "changes ci-images ci-ok tool-fallback tool-fallback-arm ")"
else
  check "copy_with built the copy whose fallbacks need ci-images" false
fi

echo "case: job=dispatch-browser starts dispatch-browser alone, its whole called workflow, lane full"
# Run 46755306161's jobs and classes: dispatch-browser / shard (3) classed outside. It starts
# dispatch-browser and its consumers, no other browser job, and every job of dispatch-browser.yaml
# with an if: runs (lane full). Negative control: a copy whose dispatch-browser passes lane
# pull-request, whose alone, multiprocess and visual jobs then do not run.
r2_args dispatch-browser "$r2_all_record" "$repo/tests/ci/ci-ok-replace/jobs-46755306161.json" "$r2_fixtures/classes-46755306161.json"
r2_browser_jobs=$(r2_words "$(jobs_ci "${r2_argv[@]}")")
check "it starts changes, ci-ok, dispatch-browser and its consumers alone (got: $r2_browser_jobs)" \
  "$(is "$r2_browser_jobs" "$(r2_words "changes ci-ok $(r2_facts dispatch-browser | jq -r '.members | join(" ")')")")"
r2_called_ifs=$(yq -r '.jobs | to_entries[] | select(.value.if != null) | .key' "$repo/.github/workflows/dispatch-browser.yaml")
# r2_whole <workflow>: each job of dispatch-browser.yaml with an if: runs under the caller.
r2_whole() {
  local got job missing=''
  got=$("$self_model" "$1" --filters "$filters" --all-steps dispatch-browser "${r2_argv[@]}" 2>&1) || got="ERROR $got"
  for job in $r2_called_ifs; do
    grep -Eq "^$job/<job>\[.*\]=true\$" <<<"$got" || missing+="$job "
  done
  [ -n "$r2_called_ifs" ] && [ -z "$missing" ] && echo true || echo false
}
r2_browser_whole=$(r2_whole "$ci")
check "every job of dispatch-browser.yaml with an if: runs: $(tr '\n' ' ' <<<"$r2_called_ifs")" "$r2_browser_whole"
if r2_copy=$(copy_with "$work/r2-browser-lane" ci.yaml $'      lane: full\n      job: dispatch-browser\n' \
  $'      lane: pull-request\n      job: dispatch-browser\n'); then
  check "negative control: the copy that passes lane pull-request fails it" "$(r3_held "$r2_browser_whole" "$(r2_whole "$r2_copy")")"
else
  check "copy_with found dispatch-browser's lane" false
fi

# The fixture history B, H1, H2: B holds a file of the docs filter (the file of the computed
# filters' docs patterns the fewest filters match), H1 edits it, H2 restores it, so H2's tree is
# B's; main stands at B, and the queue's branch gh-readonly-queue/main/pr-1-<B> at H2. The run
# object is run 47251097814's at that branch and head.
r2_x=$(python3 - "$filters" "$repo" "$script_dir" <<'PY'
import subprocess
import sys

import yaml

sys.path.insert(0, sys.argv[3])
from ci_filter_coverage import PathsFilter  # noqa: E402

filters = yaml.safe_load(open(sys.argv[1]))
files = subprocess.run(["git", "-C", sys.argv[2], "ls-files"], capture_output=True, text=True).stdout.split()
matchers = {name: PathsFilter(patterns, "some-with-excludes") for name, patterns in filters.items() if isinstance(patterns, list)}
best = None
for path in files:
    if "docs" in matchers and matchers["docs"].covers(path):
        count = sum(1 for matcher in matchers.values() if matcher.covers(path))
        if best is None or count < best[0]:
            best = (count, path)
print(best[1] if best else "")
PY
)
r2_hist=$work/r2-history
r2_git() { git -C "$r2_hist" -c user.name=t -c user.email=t@example.com -c commit.gpgsign=false "$@"; }
mkdir -p "$r2_hist"
r2_git init -q -b main
mkdir -p "$(dirname "$r2_hist/${r2_x:-docs-file}")"
printf 'b\n' > "$r2_hist/${r2_x:-docs-file}"
r2_git add -A
r2_git commit -q -m B
r2_B=$(r2_git rev-parse HEAD)
printf 'h1\n' > "$r2_hist/${r2_x:-docs-file}"
r2_git commit -q -am H1
r2_H1=$(r2_git rev-parse HEAD)
printf 'b\n' > "$r2_hist/${r2_x:-docs-file}"
r2_git commit -q -am H2
r2_H2=$(r2_git rev-parse HEAD)
r2_git checkout -q --detach
r2_git branch -f main "$r2_B"
r2_git branch "gh-readonly-queue/main/pr-1-$r2_B" "$r2_H2"
r2_hist_branch="gh-readonly-queue/main/pr-1-$r2_B"
jq --arg sha "$r2_H2" --arg branch "$r2_hist_branch" '.head_sha = $sha | .head_branch = $branch' "$r2_run_file" > "$work/r2-history-run.json"
check "the history's docs file, $r2_x, is one the docs filter of the computed filters matches" "$(is "$([ -n "$r2_x" ] && echo yes)" yes)"
# r2_history_args <base_sha> <event base>: r2_argv of a job=changes replacement at H2 over a record
# of a cancelled changes with those bases, the verdicts from the history (--history).
r2_history_args() {
  local list
  list=$(r2_record "history-$1-$2" ".base_sha = \"$1\" | .event_base_sha = \"$2\" | .head_sha = \"$r2_H2\" | .base_source = \"changes-base\" | .changes = {result: \"cancelled\"}")
  r2_lost history changes
  r2_argv=(--event workflow_dispatch --ref "refs/heads/$r2_hist_branch" --sha "$r2_H2" --actor "$r2_bot" --run-id 47600000301
    --replaced-run "$work/r2-history-run.json" --replaced-jobs "$r2_jobs_file" --work-record "$list" --classifier "$r2_classes_file"
    --history "$r2_hist" --input job=changes --input replaces-run=47251097814 --input attempt=1)
}
# The job a job=changes replacement and a merge group of the same range may start apart:
# private-names posts its check only on a merge group. CI_OK_EXEMPT names it.
r2_mg_only='private-names'
# r2_selecting <outputs>: the outputs a merge group of the range also writes, compared whole: every
# output but ref_is_main, requested_jobs, refusal, same_head_run and the two the replacement alone
# sets, the record's bases merge_group_base and merge_group_event_base.
r2_selecting() { grep -Ev "^(ref_is_main|requested_jobs|refusal|same_head_run|merge_group_base|merge_group_event_base)=" <<<"$1" || true; }

echo "case: when changes was cancelled, job=changes diffs the record's base_sha..head_sha, never a merge base with main"
# The record's base_sha is H1 and so is its event base: the filter step's base is H1 and its ref the
# run's commit H2; CI_FILTERS_BASE and the base-cache key are H1; the verdicts that git diff H1 H2
# gives through PathsFilter select docs; the outputs and the jobs equal a merge_group run's over
# H1..H2 (r2_mg_only aside). Negative control: a copy whose filter step diffs H2 from its merge base
# with main (base main), B, which selects no job of the docs filter.
r2_history_args "$r2_H1" "$r2_H1"
check "the filter step runs with base H1 and ref H2" \
  "$(is "$("$self_model" "$ci" --filters "$filters" --filter-step "${r2_argv[@]}" 2>&1 | grep -v '^filters=' | tr '\n' ' ')" \
    "runs=true base=$r2_H1 ref=$r2_H2 ")"
check "CI_FILTERS_BASE is H1" "$(is "$(generate_step_of "$ci" "${r2_argv[@]}")" "filters-base=$r2_H1")"
check "the base-cache key ends with H1" \
  "$(contains "$(r2_json_field "$(r2_eval "$self_model" cache unused "$ci" --filters "$filters" "${r2_argv[@]}")" key)" "-$r2_H1\$")"
r2_h1_outputs=$(outputs "${r2_argv[@]}")
r2_h1_docs=$(is "$(value "$r2_h1_outputs" docs)" true)
check "docs is selected" "$r2_h1_docs"
r2_mg_h1=$(outputs --event merge_group --base "$r2_H1" --sha "$r2_H2" --history "$r2_hist")
check "the outputs equal a merge_group run's over H1..H2" "$(is "$(r2_selecting "$r2_h1_outputs")" "$(r2_selecting "$r2_mg_h1")")"
r2_mg_h1_jobs=$(r2_words "$(jobs_ci --event merge_group --base "$r2_H1" --sha "$r2_H2" --history "$r2_hist")")
check "the jobs equal a merge_group run's over H1..H2, $r2_mg_only aside" \
  "$(is "$(r2_words "$(jobs_ci "${r2_argv[@]}") $r2_mg_only")" "$(r2_words "$r2_mg_h1_jobs $r2_mg_only")")"
if r2_copy=$(yq_copy "$work/r2-merge-base" ci.yaml '(.jobs.changes.steps[] | select(.id == "filter") | .with) |= (.base = "main" | .ref = "")'); then
  check "negative control: the copy that diffs from the merge base with main selects no docs" \
    "$(r3_held "$r2_h1_docs" "$(is "$(value "$(outputs_of "$r2_copy" "${r2_argv[@]}")" docs)" true)")"
else
  check "yq_copy set the filter step's base to main" false
fi

echo "case: a record whose base_sha is B and whose event base is H1 diffs B..H2, as a merge group of that range"
# As the record reads once the selection against main lands: the filter step's base and
# CI_FILTERS_BASE are B, nothing of B..H2 selects docs, and the outputs equal a merge_group run's
# over B..H2. Negative control: a copy whose filter step diffs from the event base, H1, selects docs.
r2_history_args "$r2_B" "$r2_H1"
check "the filter step runs with base B and ref H2" \
  "$(is "$("$self_model" "$ci" --filters "$filters" --filter-step "${r2_argv[@]}" 2>&1 | grep -v '^filters=' | tr '\n' ' ')" \
    "runs=true base=$r2_B ref=$r2_H2 ")"
check "CI_FILTERS_BASE is B" "$(is "$(generate_step_of "$ci" "${r2_argv[@]}")" "filters-base=$r2_B")"
r2_b_key=$(r2_json_field "$(r2_eval "$self_model" cache unused "$ci" --filters "$filters" "${r2_argv[@]}")" key)
check "the base-cache key ends with B, never with the event base H1 (got $r2_b_key)" \
  "$(is "$(contains "$r2_b_key" "-$r2_B\$") $(contains "$r2_b_key" "-$r2_H1\$")" 'true false')"
# The fill on main saves each commit's filters under the very key text the restore reads, both
# through a step of id filter-base, so B's own entry is the one this replacement restores.
check "the fill of ci-caches-changes.yaml saves under the restore's key text, word for word" \
  "$(is "$(python3 - "$ci" "$repo/.github/workflows/ci-caches-changes.yaml" <<'PY'
import sys
import yaml
from workflow_paths import router
restore = [s["with"]["key"] for s in router(sys.argv[1]).job["steps"]
           if str(s.get("uses", "")).startswith("actions/cache/restore@") and "ci-filters-base" in str(s["with"].get("path"))]
fill = [s["with"]["key"] for s in yaml.safe_load(open(sys.argv[2]))["jobs"]["fill"]["steps"] if s.get("id") == "ci-filters"]
print("equal" if len(restore) == 1 and restore == fill else f"restore {restore} fill {fill}")
PY
)" equal)"
r2_b_outputs=$(outputs "${r2_argv[@]}")
r2_b_docs=$(is "$(value "$r2_b_outputs" docs)" false)
check "docs is not selected" "$r2_b_docs"
check "the outputs equal a merge_group run's over B..H2" \
  "$(is "$(r2_selecting "$r2_b_outputs")" "$(r2_selecting "$(outputs --event merge_group --base "$r2_B" --sha "$r2_H2" --history "$r2_hist")")")"
if r2_copy=$(export R2_H1=$r2_H1 && yq_copy "$work/r2-event-base-filter" ci.yaml \
  '(.jobs.changes.steps[] | select(.id == "filter") | .with) |= (.base = strenv(R2_H1) | .ref = "")'); then
  check "negative control: the copy that diffs from the event base fails it" \
    "$(r3_held "$r2_b_docs" "$(is "$(value "$(outputs_of "$r2_copy" "${r2_argv[@]}")" docs)" false)")"
else
  check "yq_copy set the filter step's base to H1" false
fi

echo "case: --all-steps: every job and step a merge group runs runs on a job=changes replacement, but the named exceptions"
# Over every job a merge group starts that ci-ok judges, changes aside (its own steps run the
# selector's course: the scope step, the merge-base step skipped), with every verdict true and the
# record's base_sha the merge group's base. The exceptions, each with its reason: the jobs
# CI_OK_EXEMPT names (ci-ok, whose merge-group steps judge and post the group's verdict; pr-title,
# whose text check reads a pull request; private-names; the report jobs, which post a report),
# skipped whole; and
# the step INFRA-7845 adds to the test job, which ends its runner on a merge group alone and is
# rule 30's named exception. A step that runs on a dispatch alone is no exception here, since only
# the steps a merge group runs are read. Negative control: ci-job-dispatch-two-builds.yaml with
# dispatch-two-builds-same's if: as it stands at the base, with no replacement term.
r2_step_exceptions=("test/End this runner when the group adds the probe line")
# r2_missing_steps <workflow> <job>: the rows of --all-steps <job> true on a merge group and not on
# the replacement, their assignments cut, one a line.
r2_missing_steps() {
  python3 - "$self_model" "$1" "$filters" "$2" "$r2_base" "${r2_argv[@]}" <<'PY' 2>&1
import subprocess
import sys

model, workflow, filters, job, base, *replacement = sys.argv[1:]


def rows(args):
    done = subprocess.run([sys.executable, model, workflow, "--filters", filters, "--verdicts", "true", "--all-steps", job,
                           *args], capture_output=True, text=True)
    if done.returncode != 0:
        print(f"ERROR {done.stderr.strip()[:300]}")
        sys.exit()
    return dict(line.rsplit("=", 1) for line in done.stdout.splitlines() if "=" in line)


group = rows(["--event", "merge_group", "--base", base])
mine = rows(replacement)
for row in sorted({key.rsplit("[", 1)[0] for key, value in group.items() if value == "true" and mine.get(key) != "true"}):
    print(row)
PY
}
r2_changes_replacement
r2_steps_bad='' r2_steps_count=0
for r2_job in $base_mg_jobs; do
  case " changes ci-ok $r2_exempt" in *" $r2_job "*) continue ;; esac
  r2_steps_count=$((r2_steps_count + 1))
  while IFS= read -r r2_row; do
    [ -n "$r2_row" ] || continue
    r2_allowed=no
    for r2_exception in "${r2_step_exceptions[@]}"; do [ "$r2_row" != "$r2_exception" ] || r2_allowed=yes; done
    [ "$r2_allowed" = yes ] || r2_steps_bad+="$r2_job:$r2_row; "
  done <<<"$(r2_missing_steps "$ci" "$r2_job")"
done
check "read all $r2_steps_count jobs a merge group starts that ci-ok judges" "$(is "$((r2_steps_count >= 40))" 1)"
check "no job or step a merge group runs is missed, the named exceptions aside${r2_steps_bad:+ (but: $r2_steps_bad)}" \
  "$(is "$r2_steps_bad" "")"
check "the jobs equal a merge group's, $r2_mg_only aside" \
  "$(is "$(r2_words "$(jobs_ci "${r2_argv[@]}" --verdicts true) $r2_mg_only")" \
    "$(r2_words "$(jobs_ci --event merge_group --base "$r2_base" --verdicts true) $r2_mg_only")")"
r2_dtb_base_if="(github.event_name == 'merge_group' || github.event_name == 'pull_request_review' || github.event_name == 'schedule' || inputs.request != '') && inputs.dispatch_two_builds_go == 'true'"
if r2_dtb_copy=$(export R2_IF=$r2_dtb_base_if && yq_copy "$work/r2-dtb-base" ci-job-dispatch-two-builds.yaml \
  '.jobs["dispatch-two-builds-same"].if = strenv(R2_IF)'); then
  r2_dtb_copy=${r2_dtb_copy%/*}/ci.yaml
  check "negative control: dispatch-two-builds-same with no replacement term fails it, naming that job" \
    "$(r3_held "$(is "$(r2_missing_steps "$ci" dispatch-two-builds)" "")" "$(is "$(r2_missing_steps "$r2_dtb_copy" dispatch-two-builds)" "")")"
else
  check "yq_copy set dispatch-two-builds-same's if" false
fi

echo "case: the recorded dispatch_two_builds_go decides dispatch-two-builds-same, on job=dispatch-two-builds and on job=changes"
# job=dispatch-two-builds over a record whose dispatch_two_builds_go is true, and over one where it
# is false; job=changes with the verdict of dispatch_two_builds_go true, and false. Negative
# controls: the copy that writes the step gate true whatever the record says, which fails the false
# row of job=dispatch-two-builds; and dispatch-two-builds-same with its if: as it stands at the
# base, which fails the true row of job=changes.
r2_same() { "$1" "$2" --filters "$filters" --steps dispatch-two-builds "${@:3}" 2>&1 | grep '^job dispatch-two-builds-same=' || echo none; }
r2_go_false=$(r2_record go-false "$r2_all_true"' | .changes.outputs.dispatch_two_builds_go = "false"')
r2_replacement dispatch-two-builds
r2_same_true=$(is "$(r2_same "$self_model" "$ci" "${r2_argv[@]}")" "job dispatch-two-builds-same=true")
check "job=dispatch-two-builds, recorded true: it runs" "$r2_same_true"
r2_replacement dispatch-two-builds "$r2_go_false"
r2_same_false=$(is "$(r2_same "$self_model" "$ci" "${r2_argv[@]}")" "job dispatch-two-builds-same=false")
check "job=dispatch-two-builds, recorded false: it does not" "$r2_same_false"
check "negative control: the copy that writes the step gate true fails the false row" \
  "$(r3_held "$r2_same_false" "$(is "$(r2_same "$(r2_scope_wrapped "$work/r2-go-written" $'dispatch_two_builds_go=true\n')" "$ci" "${r2_argv[@]}")" \
    "job dispatch-two-builds-same=false")")"
r2_changes_replacement
r2_changes_true=$(is "$(r2_same "$self_model" "$ci" "${r2_argv[@]}" --verdicts true)" "job dispatch-two-builds-same=true")
check "job=changes, the verdict true: it runs" "$r2_changes_true"
check "job=changes, the verdict false: it does not" \
  "$(is "$(r2_same "$self_model" "$ci" "${r2_argv[@]}" --verdicts true --verdict dispatch_two_builds_go=false)" "job dispatch-two-builds-same=false")"
if [ -n "${r2_dtb_copy:-}" ]; then
  check "negative control: dispatch-two-builds-same with no replacement term fails the true row" \
    "$(r3_held "$r2_changes_true" "$(is "$(r2_same "$self_model" "$r2_dtb_copy" "${r2_argv[@]}" --verdicts true)" "job dispatch-two-builds-same=true")")"
fi

# The steps that read the group's base, each with its name, the job of ci.yaml that runs it, and
# the env name it reads the base in.
r2_shellcheck='Check every shell file the change adds or edits with ShellCheck at error severity'
r2_contract="Check the daemon API contract: no numbered entry is added or renumbered, an entry and its fixture stay, and no file commits a number"
r2_migrations='Check that no migration a database may have run is edited without its replaces line'
r2_origin_main="Point origin/main at the commit this run's tree lands onto"
r2_priority='Check this change against every approved or queued priority pull request'
r2_checkout='Check out the merge base the negative control installs from'
# r2_env_of <workflow> <caller> <step> <env name> <argument>...: the value that step reads in that
# env name, through --caller --step-env; ERROR and the model's words when it cannot read it.
r2_env_of() {
  local out rc=0
  out=$("$self_model" "$1" --filters "$filters" --caller "$2" --step-env "$3" "${@:5}" 2>&1) || rc=$?
  [ "$rc" -eq 0 ] && r2_json_field "$out" "$4" || echo "ERROR ${out:0:200}"
}

echo "case: the recorded base reaches each step that reads the group's base, the record's base_sha where it checks the change, its event base in priority-conflicts"
# A record whose base_sha (B) and event base (E) differ, on the replacement of the job that runs each
# step: ShellCheck's BASE and DAEMON_API_CONTRACT_BASE (lint), both migration checks'
# MIGRATION_BASE (envoy-go-build, text-checks), the fallback checkout's ref, read through the
# model's evaluator (tool-fallback), all B; priority-conflicts' MERGE_GROUP_BASE, E. Negative
# controls: each step, or its caller's with:, as it stands at the base (no replacement term, no
# fallback), and a priority-conflicts that reads the record's base_sha.
r2_replacement lint
r2_lint_base=$(r2_env_of "$ci" lint "$r2_shellcheck" BASE "${r2_argv[@]}")
check "ShellCheck's BASE is the record's base_sha${r2_lint_base:+ (got $r2_lint_base)}" "$(is "$r2_lint_base" "$r2_base")"
# INFRA-6699 gives lint a step that finds main's commit under a merge group, or fetches the
# merge-group-base input when one is passed, and the contract check reads that step's output. The
# model reads a called job's step outputs as empty, so the chain is held here (the step runs, its
# MERGE_GROUP_BASE is the record's base_sha, the contract reads its sha) and the real step's fetch of
# that base is run by ci-replacement-component.test.py.
r2_lint_base_step="Find main's commit under this merge group"
# r2_contract_held_on <workflows dir>: true when, on the replacement r2_argv names, lint's base
# step runs with the record's base_sha and the contract check runs and reads that step's sha.
r2_contract_held_on() {
  r3_all "$(is "$(r2_env_of "$1/ci.yaml" lint "$r2_lint_base_step" MERGE_GROUP_BASE "${r2_argv[@]}")" "$r2_base")" \
    "$(is "$("$self_model" "$1/ci.yaml" --filters "$filters" --caller lint --step-if "$r2_contract" "${r2_argv[@]}" 2>&1 || true)" true)" \
    "$(is "$(R2_STEP=$r2_contract yq -r '.jobs.lint.steps[] | select(.name == strenv(R2_STEP)) | .env.DAEMON_API_CONTRACT_BASE' "$1/ci-job-lint.yaml")" \
      "\${{ steps.base.outputs.sha }}")"
}
r2_contract_held=$(r2_contract_held_on "$repo/.github/workflows")
check "the daemon API contract check runs and reads lint's base step, which fetches the record's base_sha" "$r2_contract_held"
r2_lint_base_copy=$(export R2_STEP=$r2_shellcheck R2_IF="\${{ !cancelled() && (github.event_name == 'pull_request' || github.event_name == 'merge_group') }}" \
  R2_BASE="\${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha }}" &&
  yq_copy "$work/r2-shellcheck-base" ci-job-lint.yaml \
    '(.jobs[].steps[] | select(.name == strenv(R2_STEP))) |= (.if = strenv(R2_IF) | .env.BASE = strenv(R2_BASE))') || r2_lint_base_copy=
if [ -n "$r2_lint_base_copy" ]; then
  check "negative control: ShellCheck's step as it stands at the base fails it" \
    "$(r3_held "$(is "$r2_lint_base" "$r2_base")" "$(is "$(r2_env_of "${r2_lint_base_copy%/*}/ci.yaml" lint "$r2_shellcheck" BASE "${r2_argv[@]}")" "$r2_base")")"
fi
r2_contract_copy=$(export R2_STEP=$r2_contract R2_IF="github.event_name == 'pull_request' || github.event_name == 'merge_group'" &&
  yq_copy "$work/r2-contract-base" ci-job-lint.yaml \
    '(.jobs[].steps[] | select(.name == strenv(R2_STEP))) |= (.if = strenv(R2_IF) | del(.env))') || r2_contract_copy=
if [ -n "$r2_contract_copy" ]; then
  check "negative control: the contract step as it stands at the base fails it" \
    "$(r3_held "$r2_contract_held" "$(r2_contract_held_on "${r2_contract_copy%/*}")")"
fi
for r2_entry in "envoy-go-build|$r2_migrations" "text-checks|$r2_origin_main"; do
  r2_job=${r2_entry%%|*}
  r2_replacement "$r2_job"
  r2_got_base=$(r2_env_of "$ci" "$r2_job" "${r2_entry#*|}" MIGRATION_BASE "${r2_argv[@]}")
  check "$r2_job's step \"${r2_entry#*|}\" reads MIGRATION_BASE, the record's base_sha${r2_got_base:+ (got $r2_got_base)}" \
    "$(is "$r2_got_base" "$r2_base")"
  if r2_copy=$(export R2_JOB=$r2_job && yq_copy "$work/r2-migration-$r2_job" ci.yaml \
    '.jobs[strenv(R2_JOB)].with["migration-base"] = "${{ inputs.migration-base }}"'); then
    check "negative control: $r2_job's with: as it stands at the base fails it" \
      "$(r3_held "$(is "$r2_got_base" "$r2_base")" "$(is "$(r2_env_of "$r2_copy" "$r2_job" "${r2_entry#*|}" MIGRATION_BASE "${r2_argv[@]}")" "$r2_base")")"
  else
    check "yq_copy set $r2_job's migration-base" false
  fi
done
r2_replacement tool-fallback
r2_ref=$(r2_json_field "$(r2_eval "$self_model" with:tool-fallback "$r2_checkout" "$ci" --filters "$filters" "${r2_argv[@]}")" ref)
check "the fallback checkout's ref is the record's base_sha${r2_ref:+ (got $r2_ref)}" "$(is "$r2_ref" "$r2_base")"
if r2_copy=$(export R2_STEP=$r2_checkout R2_REF="\${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha || github.sha }}" &&
  yq_copy "$work/r2-checkout-base" ci-job-tool-fallback.yaml \
    '(.jobs[].steps[] | select(.name == strenv(R2_STEP)) | .with.ref) = strenv(R2_REF)'); then
  check "negative control: the checkout's ref as it stands at the base fails it" \
    "$(r3_held "$(is "$r2_ref" "$r2_base")" "$(is "$(r2_json_field "$(r2_eval "$self_model" with:tool-fallback "$r2_checkout" "${r2_copy%/*}/ci.yaml" \
      --filters "$filters" "${r2_argv[@]}")" ref)" "$r2_base")")"
else
  check "yq_copy set the checkout's ref" false
fi
r2_replacement priority-conflicts
r2_priority_of() { r2_json_field "$(r2_eval "$self_model" inline:priority-conflicts "$r2_priority" "$1" --filters "$filters" "${@:2}")" MERGE_GROUP_BASE; }
r2_priority_base=$(r2_priority_of "$ci" "${r2_argv[@]}")
r2_priority_held=$(is "$r2_priority_base" "$r2_event_base")
check "priority-conflicts reads MERGE_GROUP_BASE, the record's event base${r2_priority_base:+ (got $r2_priority_base)}" "$r2_priority_held"
if r2_copy=$(yq_copy "$work/r2-priority-none" ci.yaml 'del(.jobs["priority-conflicts"].env.MERGE_GROUP_BASE)
  | del(.jobs["priority-conflicts"].steps[].env.MERGE_GROUP_BASE)'); then
  check "negative control: a priority-conflicts with no MERGE_GROUP_BASE fails it" \
    "$(r3_held "$r2_priority_held" "$(is "$(r2_priority_of "$r2_copy" "${r2_argv[@]}")" "$r2_event_base")")"
fi
if r2_copy=$(export R2_STEP=$r2_priority && yq_copy "$work/r2-priority-base-sha" ci.yaml 'del(.jobs["priority-conflicts"].env.MERGE_GROUP_BASE)
  | (.jobs["priority-conflicts"].steps[] | select(.name == strenv(R2_STEP)) | .env.MERGE_GROUP_BASE) = "${{ needs.changes.outputs.merge_group_base }}"'); then
  check "negative control: a priority-conflicts that reads the record's base_sha fails it" \
    "$(r3_held "$r2_priority_held" "$(is "$(r2_priority_of "$r2_copy" "${r2_argv[@]}")" "$r2_event_base")")"
fi
# The same bases on a job=changes replacement, whose lint and priority-conflicts run as a merge
# group's do.
r2_changes_replacement
check "job=changes: ShellCheck's BASE is the record's base_sha" \
  "$(is "$(r2_env_of "$ci" lint "$r2_shellcheck" BASE "${r2_argv[@]}" --verdicts true)" "$r2_base")"
check "job=changes: priority-conflicts' MERGE_GROUP_BASE is the record's event base" \
  "$(is "$(r2_priority_of "$ci" "${r2_argv[@]}" --verdicts true)" "$r2_event_base")"

echo "case: with no replacement, each of those steps reads what it reads today (the empty default)"
# A merge group (its event base E), a pull request (its base), and an ordinary request of each job,
# whose merge-group base is the empty default: ShellCheck's BASE and the checkout's ref the pull
# request's base or, on a merge group, the called job's own base step (main's commit under the
# group, INFRA-6699); the contract check, the migration checks and priority-conflicts handed no
# recorded base; the checkout's ref the run's commit on a request.
# INFRA-6699: on a merge group lint's base step runs with no MERGE_GROUP_BASE, so it finds main's
# commit under the group itself; ShellCheck's BASE and the contract check read that step, never the
# event's base_sha (which the model would give if either still read it).
check "a merge group: lint's base step runs with no recorded base, and ShellCheck and the contract check read it, not the event's base" \
  "$(r3_all "$(is "$("$self_model" "$ci" --filters "$filters" --caller lint --step-if "$r2_lint_base_step" --event merge_group --base "$r2_event_base" 2>&1 || true)" true)" \
    "$(is "$(r2_env_of "$ci" lint "$r2_lint_base_step" MERGE_GROUP_BASE --event merge_group --base "$r2_event_base")" "")" \
    "$([ "$(r2_env_of "$ci" lint "$r2_shellcheck" BASE --event merge_group --base "$r2_event_base")" != "$r2_event_base" ] && echo true || echo false)" \
    "$(is "$(r2_env_of "$ci" lint "$r2_contract" DAEMON_API_CONTRACT_BASE --event merge_group --base "$r2_event_base")" "")")"
check "a pull request: ShellCheck's BASE is its base" \
  "$(is "$(r2_env_of "$ci" lint "$r2_shellcheck" BASE --event pull_request --pull-base "$r2_event_base")" "$r2_event_base")"
for r2_entry in "envoy-go-build|$r2_migrations" "text-checks|$r2_origin_main"; do
  check "a merge group: ${r2_entry%%|*}'s MIGRATION_BASE is empty" \
    "$(is "$(r2_env_of "$ci" "${r2_entry%%|*}" "${r2_entry#*|}" MIGRATION_BASE --event merge_group --base "$r2_event_base")" "")"
  check "a request of ${r2_entry%%|*}: MIGRATION_BASE is empty" \
    "$(is "$(r2_env_of "$ci" "${r2_entry%%|*}" "${r2_entry#*|}" MIGRATION_BASE --event workflow_dispatch --ref refs/heads/feature --input "job=${r2_entry%%|*}")" "")"
done
check "a merge group: priority-conflicts' MERGE_GROUP_BASE is empty" \
  "$(is "$(r2_priority_of "$ci" --event merge_group --base "$r2_event_base")" "")"
check "a merge group: the fallback's base step runs with no recorded base, and the checkout's ref reads it, not the event's base" \
  "$(r3_all "$(is "$("$self_model" "$ci" --filters "$filters" --caller tool-fallback --step-if "$r2_lint_base_step" --event merge_group --base "$r2_event_base" 2>&1 || true)" true)" \
    "$(is "$(r2_env_of "$ci" tool-fallback "$r2_lint_base_step" MERGE_GROUP_BASE --event merge_group --base "$r2_event_base")" "")" \
    "$([ "$(r2_json_field "$(r2_eval "$self_model" with:tool-fallback "$r2_checkout" "$ci" --filters "$filters" --event merge_group --base "$r2_event_base")" ref)" != "$r2_event_base" ] && echo true || echo false)")"
check "a pull request: the checkout's ref is its base" \
  "$(is "$(r2_json_field "$(r2_eval "$self_model" with:tool-fallback "$r2_checkout" "$ci" --filters "$filters" --event pull_request --pull-base "$r2_event_base")" ref)" "$r2_event_base")"
check "a request of tool-fallback: the checkout's ref is the run's commit" \
  "$(is "$(r2_json_field "$(r2_eval "$self_model" with:tool-fallback "$r2_checkout" "$ci" --filters "$filters" --event workflow_dispatch \
    --ref refs/heads/feature --sha "$r2_head" --input job=tool-fallback)" ref)" "$r2_head")"

echo "case: a replacement's run name is CI replacement: run <id>, work <job>, attempt <n>, head <sha>"
# Word for word as INFRA-7845 writes it (its plan, "The run name, the key and the input attempt"),
# first in the expression, so it is the replacement's though it names job; a request keeps
# INFRA-7843's run name and a pull request none. Negative control: ci.yaml's run-name as it stands
# at the base, which titles a replacement as a request.
r2_title() {
  run_name_of "$1" --event workflow_dispatch --ref "refs/heads/$r2_branch" --sha "$r2_head" \
    --input "job=$2" --input replaces-run=47251097814 --input "attempt=$3"
}
r2_titled=$(is "$(r2_title "$ci" test 1)" "CI replacement: run 47251097814, work test, attempt 1, head $r2_head")
check "job=test, attempt 1" "$r2_titled"
check "job=changes, attempt 2" \
  "$(is "$(r2_title "$ci" changes 2)" "CI replacement: run 47251097814, work changes, attempt 2, head $r2_head")"
check "a request keeps INFRA-7843's run name" \
  "$(is "$(run_name_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input job=test --input pull-request=7154 \
    --input head-sha="$pr_head" --input issue=INFRA-7843 --input check=c-test-at-head)" \
    "CI request job=test pull-request=7154 head-sha=$pr_head issue=INFRA-7843 check=c-test-at-head")"
check "a pull request keeps none" "$(is "$(run_name_of "$ci" --event pull_request)" "")"
r2_base_title="\${{ github.event_name == 'workflow_dispatch' && inputs.job && format('CI request job={0} pull-request={1} head-sha={2} issue={3} check={4}', inputs.job, inputs.pull-request, inputs.head-sha, inputs.issue, inputs.check) || '' }}"
if r2_copy=$(export R2_TITLE=$r2_base_title && yq_copy "$work/r2-title-base" ci.yaml '.["run-name"] = strenv(R2_TITLE)'); then
  check "negative control: the run-name as it stands at the base fails it" "$(r3_held "$r2_titled" "$(is "$(r2_title "$r2_copy" test 1)" \
    "CI replacement: run 47251097814, work test, attempt 1, head $r2_head")")"
else
  check "yq_copy set the base's run-name" false
fi

echo "case: a replacement's group is its own run id, and two replacements with the same inputs have two groups"
# Two replacements of test with the same inputs, and one of attempt 2, each never cancelling.
# Negative control: a copy without the request's arm of the group (r3-no-request-arm, above), whose
# replacements key on their branch.
r2_group() {
  concurrency_of "$1" --event workflow_dispatch --ref "refs/heads/$r2_branch" --sha "$r2_head" --run-id "$2" \
    --input job=test --input replaces-run=47251097814 --input "attempt=$3"
}
# r2_groups_held <workflow>: the three groups each hold their own run id, differ, and never cancel.
r2_groups_held() {
  local one two three
  one=$(r2_group "$1" 47600000311 1)
  two=$(r2_group "$1" 47600000312 1)
  three=$(r2_group "$1" 47600000313 2)
  r3_all "$(contains "$(field_of "$one" group)" '47600000311')" "$(contains "$(field_of "$two" group)" '47600000312')" \
    "$(contains "$(field_of "$three" group)" '47600000313')" "$([ "$(field_of "$one" group)" != "$(field_of "$two" group)" ] && echo true || echo false)" \
    "$(is "$(field_of "$one" cancel-in-progress)|$(field_of "$two" cancel-in-progress)|$(field_of "$three" cancel-in-progress)" "false|false|false")"
}
r2_groups=$(r2_groups_held "$ci")
check "each replacement's group holds its own run id, the two with one set of inputs have two groups, and none cancels" "$r2_groups"
if [ -f "$work/r3-no-request-arm/.github/workflows/ci.yaml" ]; then
  check "negative control: the copy without the request's arm fails it" \
    "$(r3_held "$r2_groups" "$(r2_groups_held "$work/r3-no-request-arm/.github/workflows/ci.yaml")")"
fi

echo "case: the merge-base step is skipped on an accepted replacement, and still runs on a pull request and on an ordinary dispatch"
# Decision 7: a merge base with main is the wrong base for a replacement, which uses the record's
# base_sha. It runs on a pull request and on the release comparison of a branch, the dispatch that
# measures its change, as today. Negative control: the step's if: as it stands at the base, which
# runs it on a job=changes replacement.
r2_base_step="Find the commit this run's change is measured against"
r2_step_if() { "$self_model" "$1" --filters "$filters" --step-if "$r2_base_step" "${@:2}" 2>&1 || true; }
r2_changes_replacement
r2_skips=$(is "$(r2_step_if "$ci" "${r2_argv[@]}")" false)
check "a job=changes replacement skips it" "$r2_skips"
r2_changes_argv=("${r2_argv[@]}")
r2_replacement test
check "a job=test replacement skips it" "$(is "$(r2_step_if "$ci" "${r2_argv[@]}")" false)"
check "a pull request runs it" "$(is "$(r2_step_if "$ci" --event pull_request)" true)"
check "the release comparison of a branch runs it" \
  "$(is "$(r2_step_if "$ci" --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous="$old")" true)"
r2_base_if="\${{ github.event_name == 'pull_request' || github.event_name == 'pull_request_review' || (github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job && !steps.scope.outputs.requested_jobs) }}"
if r2_copy=$(export R2_STEP=$r2_base_step R2_IF=$r2_base_if && yq_copy "$work/r2-base-step" ci.yaml \
  '(.jobs.changes.steps[] | select(.name == strenv(R2_STEP)) | .if) = strenv(R2_IF)'); then
  check "negative control: the step's if: as it stands at the base fails it" \
    "$(r3_held "$r2_skips" "$(is "$(r2_step_if "$r2_copy" "${r2_changes_argv[@]}")" false)")"
else
  check "yq_copy set the merge-base step's if" false
fi

# ------------------------------------------------------------------------------------------------
# R1 of INFRA-7844 (its plan's D1): dispatch-browser-pr and dispatch-references start only on a
# request of them at the exact head, and dispatch-browser keeps its full lane wherever its filter
# selects it. What each run should start is this harness's own reading of the requirement, written
# below, never ci-job-graph.jq's or ci-ok's; each control is a copy of the workflows with one
# condition or one input changed (yq_copy).
r1_feature=(--event workflow_dispatch --ref refs/heads/feature)
# r1_jobs <workflow> <argument>...: the browser jobs (the three callers of dispatch-browser.yaml)
# that start on that run, every filter selecting unless an argument says otherwise, sorted, a space
# after each.
r1_jobs() {
  local got
  got=$(jobs_of "$1" --verdicts true "${@:2}")
  case $got in ERROR*) echo "$got"; return 0 ;; esac
  tr ' ' '\n' <<<"$got" | grep -xE 'dispatch-browser|dispatch-browser-pr|dispatch-references' | tr '\n' ' ' || true
}
# r1_steps <workflow> <job> <argument>...: --all-steps <job> on that run, every filter selecting.
r1_steps() { "$self_model" "$1" --filters "$filters" --verdicts true --all-steps "$2" "${@:3}" 2>&1 || true; }
# r1_row <rows> <row>: true when the --all-steps rows hold that row, as a whole line.
r1_row() { grep -qxF -- "$2" <<<"$1" && echo true || echo false; }
# r1_has <text> <fixed text>: true when the text holds it.
r1_has() { grep -qF -- "$2" <<<"$1" && echo true || echo false; }
rerun_term="(github.event_name != 'merge_group' || github.run_attempt == '1')"

# The truth table of the plan's inventory ("The four kinds that name their list first"): a
# pull-request push, with and without lane:dispatch_browser, a merge group, a scheduled run, a
# dispatch of main, an approval's call, a request of each browser job and a request of test, each
# with what it starts of the three, written from R1.
r1_rows=(
  "a pull-request push||--event pull_request"
  "a pull-request push labelled lane:dispatch_browser||--event pull_request --label lane:dispatch_browser"
  "a merge group|dispatch-browser |--event merge_group"
  "a scheduled run|dispatch-browser |--event schedule"
  "a dispatch of main|dispatch-browser |--event workflow_dispatch --ref refs/heads/main"
  "an approval's call|dispatch-browser |--event pull_request_review"
  "a request of dispatch-browser-pr|dispatch-browser-pr |${r1_feature[*]} --input job=dispatch-browser-pr"
  "a request of dispatch-references|dispatch-references |${r1_feature[*]} --input job=dispatch-references"
  "a request of dispatch-browser|dispatch-browser |${r1_feature[*]} --input job=dispatch-browser"
  "a request of test||${r1_feature[*]} --input job=test"
)
# r1_table <workflow>: each row of r1_rows whose starts differ on that workflow, as
# `<row>: started '<got>', not '<want>'; `, or nothing.
r1_table() {
  local row label want argv got bad=""
  local -a args
  for row in "${r1_rows[@]}"; do
    IFS='|' read -r label want argv <<<"$row"
    read -ra args <<<"$argv"
    got=$(r1_jobs "$1" "${args[@]}")
    [ "$got" = "$want" ] || bad+="$label: started '$got', not '$want'; "
  done
  printf '%s' "$bad"
}

echo "case: R1, a request of each browser job starts it, and an ordinary pull-request push starts neither subset"
# Negative control: the two jobs' if: and outputs as they stood at the base (9dd541ae), the event
# test and no hold term, which start both subsets on every pull-request push their paths select and
# refuse a request of either.
r1_table_ci=$(r1_table "$ci")
check "every row of the table starts what R1 says${r1_table_ci:+ ($r1_table_ci)}" "$(is "$r1_table_ci" "")"
r1_base_pr_if="github.event_name == 'pull_request' && needs.changes.outputs.dispatch_browser_pr == 'true' && $rerun_term"
r1_base_ref_if="github.event_name == 'pull_request' && needs.changes.outputs.dispatch_references == 'true' && needs.changes.outputs.dispatch_browser != 'true' && $rerun_term"
r1_base_pr_out="\${{ steps.scope.outputs.dispatch_browser_pr && 'true' || steps.filter.outputs.dispatch_browser_pr }}"
r1_base_ref_out="\${{ steps.scope.outputs.dispatch_references && 'true' || steps.filter.outputs.dispatch_references }}"
# The jobs' if: are ci.yaml's and the outputs the called changes job's; yq_copy changes one file,
# so the second edit goes to the same copy's ci-job-ci-filters.yaml.
if r1_copy=$(export R1_A=$r1_base_pr_if R1_B=$r1_base_ref_if &&
  yq_copy "$work/r1-base" ci.yaml '.jobs["dispatch-browser-pr"].if = strenv(R1_A) | .jobs["dispatch-references"].if = strenv(R1_B)') &&
  R1_C=$r1_base_pr_out R1_D=$r1_base_ref_out yq -i '.jobs.changes.outputs.dispatch_browser_pr = strenv(R1_C)
    | .jobs.changes.outputs.dispatch_references = strenv(R1_D)' "$work/r1-base/.github/workflows/ci-job-ci-filters.yaml"; then
  r1_base_table=$(r1_table "$r1_copy")
  check "negative control: the base's if: and outputs start both subsets on a pull-request push" \
    "$(r1_has "$r1_base_table" "a pull-request push: started 'dispatch-browser-pr dispatch-references ', not ''")"
  check "  labelled or not" \
    "$(r1_has "$r1_base_table" "a pull-request push labelled lane:dispatch_browser: started 'dispatch-browser-pr dispatch-references ', not ''")"
  check "  and start neither on a request of it" \
    "$(r3_all "$(r1_has "$r1_base_table" "a request of dispatch-browser-pr: started '', not")" \
      "$(r1_has "$r1_base_table" "a request of dispatch-references: started '', not")")"
else
  check "yq_copy set the base's if: and outputs of the two jobs" false
fi

echo "case: R1, a request of dispatch-references starts dispatch-references and not dispatch-browser"
# The request writes the flags its closure's if: tests, so a term on dispatch_browser would turn the
# full lane on and hold dispatch-references back. Negative control: the copy that keeps
# `needs.changes.outputs.dispatch_browser != 'true'` beside the request term.
check "the request starts changes, ci-ok and dispatch-references alone" \
  "$(is "$(jobs_of "$ci" --verdicts true "${r1_feature[@]}" --input job=dispatch-references)" "changes ci-ok dispatch-references ")"
r1_keeps_term="needs.changes.outputs.dispatch_references == 'true' && contains(needs.changes.outputs.requested_jobs, '\"dispatch-references\"') && needs.changes.outputs.dispatch_browser != 'true' && $rerun_term"
if r1_copy=$(export R1_A=$r1_keeps_term && yq_copy "$work/r1-keeps-not-browser" ci.yaml '.jobs["dispatch-references"].if = strenv(R1_A)'); then
  check "negative control: the copy that keeps dispatch_browser != 'true' starts dispatch-browser on that request, and not dispatch-references" \
    "$(is "$(r1_jobs "$r1_copy" "${r1_feature[@]}" --input job=dispatch-references)" "dispatch-browser ")"
else
  check "yq_copy set dispatch-references' if:" false
fi

echo "case: R1, a request of dispatch-browser-pr starts it alone"
# Negative control: a copy whose request term names another job's id (dispatch-browser), which the
# request of dispatch-browser-pr does not name, so that request starts no browser job.
check "the request starts changes, ci-ok and dispatch-browser-pr alone" \
  "$(is "$(jobs_of "$ci" --verdicts true "${r1_feature[@]}" --input job=dispatch-browser-pr)" "changes ci-ok dispatch-browser-pr ")"
r1_other_id="needs.changes.outputs.dispatch_browser_pr == 'true' && contains(needs.changes.outputs.requested_jobs, '\"dispatch-browser\"') && $rerun_term"
if r1_copy=$(export R1_A=$r1_other_id && yq_copy "$work/r1-other-id" ci.yaml '.jobs["dispatch-browser-pr"].if = strenv(R1_A)'); then
  check "negative control: the copy whose request term names dispatch-browser starts no browser job on that request" \
    "$(is "$(r1_jobs "$r1_copy" "${r1_feature[@]}" --input job=dispatch-browser-pr)" "")"
else
  check "yq_copy set dispatch-browser-pr's if:" false
fi

# The jobs of dispatch-browser.yaml that run on the full lane alone, read here off their if:, and
# the copy whose dispatch-browser passes the pull-request lane, the negative control of the two
# lane cases below.
r1_full_only=$(yq '.jobs | to_entries | .[] | select((.value.if // "") | test("inputs\.lane == .full.")) | select((.value.if // "") | test("pull-request") | not) | .key' \
  "$repo/.github/workflows/dispatch-browser.yaml" | tr '\n' ' ')
check "the full lane's own jobs, read off dispatch-browser.yaml, are alone, multiprocess and visual" \
  "$(is "$r1_full_only" "alone multiprocess visual ")"
# r1_full <all-steps rows>: true when every full-lane job of dispatch-browser.yaml runs.
r1_full() {
  local job
  for job in $r1_full_only; do
    [ "$(r1_row "$1" "$job/<job>[pass]=true")" = true ] || { echo false; return 0; }
  done
  echo true
}
r1_pr_lane=$(export R1_A=pull-request && yq_copy "$work/r1-browser-pr-lane" ci.yaml '.jobs["dispatch-browser"].with.lane = strenv(R1_A)') || r1_pr_lane=

echo "case: R1, a request of dispatch-browser starts it alone in lane full, and neither subset"
# The full lane runs every project of both subsets over every row, so it supplies both subsets'
# rows without starting either. Negative control: the copy whose dispatch-browser passes the
# pull-request lane, which runs no full-lane job.
check "the request starts changes, ci-ok and dispatch-browser alone" \
  "$(is "$(jobs_of "$ci" --verdicts true "${r1_feature[@]}" --input job=dispatch-browser)" "changes ci-ok dispatch-browser ")"
r1_full_req=$(r1_full "$(r1_steps "$ci" dispatch-browser "${r1_feature[@]}" --input job=dispatch-browser)")
check "and every full-lane job of its called workflow runs: $r1_full_only" "$r1_full_req"
if [ -n "$r1_pr_lane" ]; then
  check "negative control: the copy on the pull-request lane runs none of them" \
    "$(r3_held "$r1_full_req" "$(r1_full "$(r1_steps "$r1_pr_lane" dispatch-browser "${r1_feature[@]}" --input job=dispatch-browser)")")"
else
  check "yq_copy set dispatch-browser's lane" false
fi

echo "case: R1, a merge group, a scheduled run, a dispatch of main and an approval's call start neither subset, and start dispatch-browser where its filter selects it"
# The rows of the table above with every filter selecting, and the same runs with dispatch_browser's
# filter not selecting: a merge group and an approval's call then start no browser job, and a
# scheduled run and a dispatch of main, which select every job whatever each filter says (every
# flag true, dispatch_browser_pr's and dispatch_references' among them), start dispatch-browser
# alone still. Negative control: a copy whose two jobs carry the dispatch term with their own id,
# `(github.event_name != 'workflow_dispatch' || ... (!requested_jobs || contains(...)))`, in place of
# the request term: that term holds on every run that is no dispatch, and on a dispatch that names
# no job, so it starts both subsets wherever their flags are on. (The plan names a copy whose
# request term names another id; requested_jobs is empty on each of these runs, so no id starts a
# subset there, and that copy is the control of the request case above.)
r1_unrequested=(
  "a merge group||--event merge_group"
  "a scheduled run|dispatch-browser |--event schedule"
  "a dispatch of main|dispatch-browser |--event workflow_dispatch --ref refs/heads/main"
  "an approval's call||--event pull_request_review"
)
r1_off_bad=""
for row in "${r1_unrequested[@]}"; do
  IFS='|' read -r label want argv <<<"$row"
  read -ra args <<<"$argv"
  got=$(r1_jobs "$ci" "${args[@]}" --verdict dispatch_browser=false)
  [ "$got" = "$want" ] || r1_off_bad+="$label: started '$got', not '$want'; "
done
check "with dispatch_browser's filter not selecting, a merge group and an approval's call start no browser job, and the two runs of every job dispatch-browser alone${r1_off_bad:+ ($r1_off_bad)}" \
  "$(is "$r1_off_bad" "")"
r1_id_pr="needs.changes.outputs.dispatch_browser_pr == 'true' && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '\"dispatch-browser-pr\"'))) && $rerun_term"
r1_id_ref="needs.changes.outputs.dispatch_references == 'true' && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '\"dispatch-references\"'))) && $rerun_term"
if r1_copy=$(export R1_A=$r1_id_pr R1_B=$r1_id_ref &&
  yq_copy "$work/r1-dispatch-term" ci.yaml '.jobs["dispatch-browser-pr"].if = strenv(R1_A) | .jobs["dispatch-references"].if = strenv(R1_B)'); then
  r1_id_table=$(r1_table "$r1_copy")
  r1_id_bad=""
  for label in "a merge group" "a scheduled run" "a dispatch of main" "an approval's call"; do
    [ "$(r1_has "$r1_id_table" "$label: started 'dispatch-browser dispatch-browser-pr dispatch-references ', not 'dispatch-browser '")" = true ] ||
      r1_id_bad+="$label; "
  done
  check "negative control: the copy with the dispatch term starts both subsets on each of the four${r1_id_bad:+ (not on: $r1_id_bad)}" \
    "$(is "$r1_id_bad" "")"
else
  check "yq_copy set the dispatch term on the two jobs" false
fi

echo "case: R1, a merge group whose filter selects dispatch_browser starts it with lane full"
# The full lane stays in the merge group. Negative control: the copy on the pull-request lane.
check "a merge group starts dispatch-browser" "$(is "$(r1_jobs "$ci" --event merge_group)" "dispatch-browser ")"
r1_full_mg=$(r1_full "$(r1_steps "$ci" dispatch-browser --event merge_group)")
check "and every full-lane job of its called workflow runs: $r1_full_only" "$r1_full_mg"
if [ -n "$r1_pr_lane" ]; then
  check "negative control: the copy on the pull-request lane runs none of them" \
    "$(r3_held "$r1_full_mg" "$(r1_full "$(r1_steps "$r1_pr_lane" dispatch-browser --event merge_group)")")"
fi

echo "case: R1, under a request of dispatch-browser-pr each shard leg's two check steps and the embedder's browser step run"
# The legs' proofs are INFRA-7837's: in each shard leg the step that checks the leg's own blob
# report and row lists and the step that compares the shard legs' row ids, and the embedder's
# browser step, whose list reporter's log is its proof. The legs are read off dispatch-browser.yaml's
# shard matrix, the embedder's browser step off its name. Negative control: a copy whose
# dispatch-browser-pr passes the references lane, which runs no embedder.
r1_shards=$(yq '.jobs.shard.strategy.matrix.shard[]' "$repo/.github/workflows/dispatch-browser.yaml" | tr '\n' ' ')
r1_embedder_step=$(yq '.jobs.embedder.steps[] | select((.name // "") | test("^Browser-test")) | .name' "$repo/.github/workflows/dispatch-browser.yaml")
check "the shard legs are 1 to 6, and the embedder has one browser step" \
  "$(is "$r1_shards|$(grep -c . <<<"$r1_embedder_step")" "1 2 3 4 5 6 |1")"
# r1_proofs <workflow>: the proof rows of dispatch-browser-pr under its request that do not run.
r1_proofs() {
  local rows shard step missing=""
  rows=$(r1_steps "$1" dispatch-browser-pr "${r1_feature[@]}" --input job=dispatch-browser-pr)
  for shard in $r1_shards; do
    for step in "Check this leg's own blob report and row lists" "Compare the shard legs' row ids"; do
      # INFRA-7838's wait (id wait) runs before each leg's checks, which run where it succeeded.
      [ "$(r1_row "$rows" "shard[shard=$shard]/${step}[pass,steps.wait.outcome=success]=true")" = true ] || missing+="shard $shard: $step; "
    done
  done
  [ "$(r1_row "$rows" "embedder/${r1_embedder_step}[pass]=true")" = true ] || missing+="embedder: $r1_embedder_step; "
  printf '%s' "$missing"
}
check "the request starts dispatch-browser-pr" \
  "$(is "$(r1_jobs "$ci" "${r1_feature[@]}" --input job=dispatch-browser-pr)" "dispatch-browser-pr ")"
r1_missing=$(r1_proofs "$ci")
check "and each proof step runs${r1_missing:+ (not: $r1_missing)}" "$(is "$r1_missing" "")"
if r1_copy=$(export R1_A=references && yq_copy "$work/r1-pr-references-lane" ci.yaml '.jobs["dispatch-browser-pr"].with.lane = strenv(R1_A)'); then
  check "negative control: on the references lane the embedder's browser step does not run" \
    "$(r1_has "$(r1_proofs "$r1_copy")" "embedder: $r1_embedder_step")"
else
  check "yq_copy set dispatch-browser-pr's lane" false
fi

# The sibling's expression is copied from the read-only head of pull request #7207, not fetched
# by the harness. The replacement branch precedes it, including when all its proof inputs exist.
proof_title="github.event_name == 'workflow_dispatch' && inputs.job && format('CI request job={0} pull-request={1} head-sha={2} issue={3} check={4}', inputs.job, inputs.pull-request, inputs.head-sha, inputs.issue, inputs.check) || ''"
# All request/replacement inputs and the request title are now in the integrated workflow.
# The same rows exercise their precedence directly, rather than adding duplicate YAML inputs.
extra_inputs=''
declared=$ci
proof=$ci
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
check "the request title at the combined head" "$(is "$(run_name_of "$ci" --event workflow_dispatch --input job=test)" "CI request job=test pull-request= head-sha= issue= check=")"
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
check "attempt 1 uses its run id" "$(contains "$first" '^group=ci-request-100 ')"
check "attempt 2 uses its run id" "$(contains "$second" '^group=ci-request-101 ')"
echo "case: replacement: two works of one run have two keys"
check "the second work uses its own run id" \
  "$(contains "$(concurrency_of "$declared" "${replacement[@]}" --input job=daemon-go --run-id 102)" '^group=ci-request-102 ')"
echo "case: replacement: two dispatches with the same inputs have two keys"
check "identical inputs never share a key" \
  "$(contains "$(concurrency_of "$declared" "${replacement[@]}" --run-id 103)" '^group=ci-request-103 ')"
echo "case: replacement: a dispatch that names job and two-builds-previous is keyed on its run id alone"
check "no previous-build suffix" \
  "$(contains "$(concurrency_of "$declared" "${replacement[@]}" --input two-builds-previous="$new" --run-id 104)" '^group=ci-request-104 cancel-in-progress=')"
echo "case: replacement: no key is the merge group's"
merge_key=$(concurrency_of "$declared" --event merge_group --sha "$old")
check "the merge group uses its head" "$(is "$merge_key" "group=ci-$old cancel-in-progress=false queue=single ")"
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
    "group=ci-refs/heads/feature-$new cancel-in-progress=true queue=single ")"
check "an ordinary branch dispatch keeps its group" \
  "$(is "$(concurrency_of "$declared" --event workflow_dispatch --ref refs/heads/feature)" \
    "group=ci-refs/heads/feature cancel-in-progress=true queue=single ")"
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
unguarded_declared=$unguarded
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
import sys
from workflow_paths import router
job = router(sys.argv[1]).job
step = next(s for s in job["steps"] if s.get("name") == "Cancel replaced runs")
record = next(s for s in job["steps"] if s.get("uses") == "./.github/actions/changes-outputs")
print(job["timeout-minutes"], job["env"]["JOB_TIMEOUT_MINUTES"], step["timeout-minutes"],
      step["env"]["STEP_TIMEOUT_MINUTES"], record["timeout-minutes"])
PY
)" "40 40 2 2 1")"
echo "case: cancel: without its replaces-run term, a queue dispatch that names attempt alone runs the cancel step"
# The guard the attempt-only case above holds: taken out of a copy, that dispatch runs the step.
broken=$(copy_with "$work/queue-attempt-guard" ci-job-ci-filters.yaml \
  " && inputs.replaces-run != ''" "")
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
cancel_text=$(python3 - "$host" <<'PY'
import sys
text = open(sys.argv[1]).read()
start = text.index("      - name: Cancel replaced runs\n")
end = text.index("\n      - name: Read what a scheduled run or a dispatch selects", start)
print(text[start:end])
PY
)
late=$(copy_with "$work/token-late" ci-job-ci-filters.yaml "$cancel_text"$'\n' "" \
  "$generate_run" "$generate_run"$'\n'"$cancel_text")
job_token=$(copy_with "$work/token-job" ci-job-ci-filters.yaml $'    env:\n      JOB_TIMEOUT_MINUTES: 40' \
  $'    env:\n      GH_TOKEN: ${{ github.token }}\n      JOB_TIMEOUT_MINUTES: 40' \
  $'          GH_TOKEN: ${{ github.token }}\n          STEP_TIMEOUT_MINUTES: 2' '          STEP_TIMEOUT_MINUTES: 2')
token_step=$'      - name: Read a token\n        env:\n          GH_TOKEN: ${{ github.token }}\n        run: echo token\n'
dependency_run='        run: bun install --frozen-lockfile'
read_token=$(copy_with "$work/token-run" ci-job-ci-filters.yaml "$dependency_run" "$dependency_run"$'\n'"$token_step")
before_token=$(copy_with "$work/token-before-install" ci-job-ci-filters.yaml '      - name: Install the Go packages/daemon/go.mod names' \
  "${token_step}      - name: Install the Go packages/daemon/go.mod names")
secret_step=${token_step/github.token/secrets.GITHUB_TOKEN}
read_secret=$(copy_with "$work/token-secret" ci-job-ci-filters.yaml "$dependency_run" "$dependency_run"$'\n'"$secret_step")
before_secret=$(copy_with "$work/secret-before-install" ci-job-ci-filters.yaml '      - name: Install the Go packages/daemon/go.mod names' \
  "${secret_step}      - name: Install the Go packages/daemon/go.mod names")
echo "case: ci.yaml: a token reference before the first install is allowed without a pull-request guard"
check "github.token before install" "$(is "$(token_reach "$before_token")" "")"
check "secrets.GITHUB_TOKEN before install" "$(is "$(token_reach "$before_secret")" "")"
checkout_text=$'        with:\n          persist-credentials: false\n      # why: ci.md#what-a-dispatched-run-selects-one-job-off-main-and-the-mode-table'
kept=$(copy_with "$work/token-credential" ci-job-ci-filters.yaml "$checkout_text" \
  '      # why: ci.md#what-a-dispatched-run-selects-one-job-off-main-and-the-mode-table')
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
# those outputs, worker-image ended with the result given, each job that starts only on a request
# naming it (request_only_jobs, read below) skipped, since no run these rows judge is a request, and
# every other job succeeded. ci-ok accepts a success whether changes selected the job or not, and
# the daily run and a dispatch of main select every job, so a skip for the others would fail those
# runs on them; with their success the verdict turns on worker-image alone.
verdict_needs() {
  jq -cn --argjson needs "$ci_ok_needs" --argjson request_only "$request_only_jobs" --argjson outputs "$1" --arg image "$2" '
    {changes: {result: "success", outputs: $outputs}}
    + ([$needs[] | select(. != "changes")
        | {key: ., value: {result: (if . == "worker-image" then $image
                                    elif IN($request_only[]) then "skipped" else "success" end), outputs: {}}}]
       | from_entries)'
}
# The jobs that start only on a request naming them (R1 of INFRA-7844), read off ci.yaml here, by
# the request term with each job's own id in its if:, as a JSON array.
request_only_jobs=$(yq -o=json '.jobs' "$ci" | jq -c 'to_entries | map(.key as $id
  | select(.value.if // "" | tostring | test("(?<![|][|] )contains[(]needs[.]changes[.]outputs[.]requested_jobs, \u0027\"" + $id + "\"\u0027[)]")) | .key)')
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
# image_verdict <event> <outputs JSON> <worker-image result>: ci-ok.sh run as ci.yaml's verdict
# step runs it on that event, over verdict_needs; sets verdict_out and verdict_status.
image_verdict() {
  local needs_json
  needs_json=$(verdict_needs "$2" "$3")
  : > "$work/verdict-summary"
  set +e
  verdict_out=$(env "${verdict_env[@]}" PATH="$work/verdict-bin:$PATH" NEEDS="$needs_json" EVENT="$1" \
    GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GH_RETRY_SECONDS=0 HEAD_SHA=abc123 \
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
  "workflow_dispatch|refs/heads/main|-|-|true|false|")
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

echo "case: a dispatch of a branch that names no job is refused, and runs no worker-image"
# R1 of INFRA-7844: a dispatch off main names one job, so one that names none is refused, its
# requested_jobs [] beside the refusal, and its worker_image output is not true. #7366's row of
# that dispatch, an output of true and a passing ci-ok, read the dispatch before R1.
branch_args=(--event workflow_dispatch --ref refs/heads/feature --verdicts false --verdict worker_image=true)
branch_out=$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" "${branch_args[@]}")
check "its worker_image output is not true" "$(is "$([ "$(value "$branch_out" worker_image)" != true ] && echo yes)" yes)"
check "  it writes the refusal" "$(contains "$(value "$branch_out" refusal)" '^no job is named')"
check "  and the job's if: skips worker-image" \
  "$(is "$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" "${branch_args[@]}" --job-if worker-image)" runs=false)"

echo "case: the worker-image job does not run on a merge group's second attempt"
# A re-run attempt hands the job changes' outputs again, so the job's run_attempt term alone holds
# it back there; the first attempt above runs it.
check "a second attempt of a merge group whose change reaches the build skips it" \
  "$(is "$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" --event merge_group --verdicts false \
    --verdict worker_image=true --run-attempt 2 --job-if worker-image)" runs=false)"

echo "case: the queue's replacement of a group's lost worker-image build runs it, and pushes, records and attests nothing"
# job=worker-image from the merge queue (r2_replacement: github-actions[bot] on the group's queue
# branch, naming the replaced run, whose record holds worker_image true). The replacement term of
# the job's if: runs it there, and the merge-group-base the job hands worker-image.yaml turns off
# the build step's push, the Record digest step and the attest job, as on the group's own run. A
# call that is neither, read on a pull_request event the way release.yaml's push call reads it,
# keeps all three on. Negative controls: a ci.yaml whose worker-image if: drops the replacement
# term skips the job on the replacement, and a worker-image.yaml whose guards read the event alone
# pushes, records and attests there.
# image_reads <ci.yaml> <argument>...: what the called worker-image.yaml does as the job of that
# ci.yaml calls it on that run, printed as `push=<value> record=<true|false> attest=<true|false>`:
# the build step's push, as its with: evaluates; the Record digest step, on the course on which the
# build job's steps before it passed; and the attest job, its need, the build, having succeeded
# (--all-steps rows, which read needs.build.result as a free read).
image_reads() {
  local rows push
  rows=$("$script_dir/ci_router_outputs.py" "$1" --filters "$filters" "${@:2}" --all-steps worker-image 2>&1 || true)
  push=$(r2_json_field "$(r2_eval "$script_dir/ci_router_outputs.py" with:worker-image "Build and push" "$1" --filters "$filters" "${@:2}")" push)
  printf 'push=%s record=%s attest=%s' "$push" "$(sed -n 's/^build\/Record digest\[pass\]=//p' <<<"$rows")" \
    "$(sed -n 's/^attest\/<job>\[pass,needs\.build\.result=success\]=//p' <<<"$rows")"
}
r2_replacement worker-image
check "the replacement's if: runs worker-image" \
  "$(is "$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" "${r2_argv[@]}" --job-if worker-image)" runs=true)"
check "  and the replacement starts changes, ci-ok and worker-image alone" "$(is "$(jobs_ci "${r2_argv[@]}")" "changes ci-ok worker-image ")"
replacement_reads=$(image_reads "$ci" "${r2_argv[@]}")
check "  and worker-image.yaml pushes, records and attests nothing there (got: $replacement_reads)" \
  "$(is "$replacement_reads" "push=false record=false attest=false")"
pull_reads=$(image_reads "$ci" --event pull_request --verdicts false --verdict worker_image=true)
check "a call that is no merge group and no replacement keeps the push, the record and the attest (got: $pull_reads)" \
  "$(is "$pull_reads" "push=true record=true attest=true")"
if image_copy=$(copy_with "$work/image-no-replacement-term" ci.yaml \
  "(github.event_name == 'merge_group' || needs.changes.outputs.merge_group_base != '') && github.run_attempt == '1' && needs.changes.outputs.worker_image" \
  "github.event_name == 'merge_group' && github.run_attempt == '1' && needs.changes.outputs.worker_image"); then
  check "negative control: the ci.yaml without the replacement term skips worker-image on the replacement" \
    "$(is "$("$script_dir/ci_router_outputs.py" "$image_copy" --filters "$filters" "${r2_argv[@]}" --job-if worker-image)" runs=false)"
else
  check "copy_with found worker-image's replacement term" false
fi
if image_copy=$(copy_with "$work/image-event-guards" worker-image.yaml \
  "push: \${{ github.event_name != 'merge_group' && inputs.merge-group-base == '' }}" "push: \${{ github.event_name != 'merge_group' }}" \
  "if: github.event_name != 'merge_group' && inputs.merge-group-base == ''" "if: github.event_name != 'merge_group'" \
  "github.event_name != 'merge_group' && inputs.merge-group-base == '' && !inputs.skip_attest" "github.event_name != 'merge_group' && !inputs.skip_attest"); then
  control_reads=$(image_reads "$image_copy" "${r2_argv[@]}")
  check "negative control: guards that read the event alone push, record and attest on the replacement (got: $control_reads)" \
    "$(is "$control_reads" "push=true record=true attest=true")"
else
  check "copy_with found worker-image.yaml's three replacement guards" false
fi

summary "ci.yaml's changes outputs turn on what the lane labels and a dispatch's ref and diff name, the statement step says what decided each slow suite, its filter generation is measured against each diff's base, its cancel key cancels only a branch's older dispatch, the test job's steps run on what their filters name, and the worker-image job runs on a merge group whose change reaches its build, and on the queue's replacement of its lost build, alone, pushing nothing there"
