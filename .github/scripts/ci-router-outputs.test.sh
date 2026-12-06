#!/usr/bin/env bash
# Tests for `.github/workflows/ci.yaml#changes` outputs, jobs, run-name, concurrency and step
# gates, through ci_router_outputs.py, which evaluates this repository's own ci.yaml, and the file
# its changes job calls for its steps (.github/workflows/ci-job-ci-filters.yaml), as GitHub
# would: on a pull-request push the held-back suites and browser previews are false whatever their paths or
# labels say (no `lane:` label and no `full-ci` label turns any of them on). On an approval's
# pull_request_review run (large-pr-lanes.yaml), every output reads as a merge group's with the
# same paths verdicts. On a workflow_dispatch off refs/heads/main, a request names one job in `job`
# and starts that job, its `needs:`, its wait-in-place producers, `changes` and `ci-ok`, and zero
# unrelated jobs; a deep run of the formal models (formal-models-deep) is a request of
# formal-models there, and formal-models alone on main; `every-job` is removed; a dispatch never
# fails open; and non-dispatch runs keep today's fail-open sets at every fault point.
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

echo "case: the named slow suites and browser previews are held back"
# The expected set is independent of the expressions, so deleting a hold fails by name.
gated='daemon_go_tests dispatch_browser dispatch_browser_pr dispatch_memory dispatch_multiprocess dispatch_references dispatch_two_builds envoy_go envoy_go_checks envoy_go_claim_model envoy_go_race envoy_go_race_api envoy_go_race_docs envoy_infra_go envoy_smoke pi_legion step_models_chain test'
check "the reader finds the named held-back set" "$(is "$(printf '%s\n' "${held[@]}" | sort | tr '\n' ' ')" "$gated ")"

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

echo "case: every stale browser label leaves all three browser outputs held back"
for label in lane:dispatch_browser LANE:DISPATCH_BROWSER lane:dispatch_browser_pr lane:dispatch_references full-ci; do
  got=$(outputs --event pull_request --label "$label")
  for name in dispatch_browser dispatch_browser_pr dispatch_references; do
    check "$label leaves $name off even when its filter matches" "$(is "$(value "$got" "$name")" false)"
  done
done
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
name, path, pairs = sys.argv[1], sys.argv[2], sys.argv[3:]
if not pairs or len(pairs) % 2:
    sys.exit(f"{name}: {path}: give <text> <replacement> pairs, not {len(pairs)} argument(s)")
body = open(path).read()
for text, replacement in zip(pairs[::2], pairs[1::2]):
    if body.count(text) != 1:
        sys.exit(f"{name}: {path} holds {text!r} {body.count(text)} times, not once")
    if replacement == text:
        sys.exit(f"{name}: {path}: {text!r} is replaced by itself, which changes nothing")
    body = body.replace(text, replacement)
open(path, "w").write(body)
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
  cp "$repo/.github/workflows/"*.yaml "$dir/.github/workflows/"
  if [ ! -f "$dir/.github/workflows/$file" ]; then
    echo "copy_with: $file is no workflow under .github/workflows, so there is nothing to change" >&2
    return 1
  fi
  replace_once copy_with "$dir/.github/workflows/$file" "$@" || return 1
  echo "$dir/.github/workflows/ci.yaml"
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
# The changes job's step "Say what decided each slow suite on this run" prints one line for each
# gated output (.github/ci-notes/ci.md#the-changes-job-says-what-decided-each-slow-suite). Whether a
# line says its suite runs is the output's own expression, evaluated over what the step is handed,
# so these cases hand .github/scripts/lane-verdicts.py the env a workflow's step evaluates to
# (--step-env), and hold every held suite to the output it is about, and each browser preview, whose
# job starts on a pull request alone, off a pull request to the full lane's output, on a
# pull request with no label and with labels that turn nothing on, a merge group, a dispatch of
# main, a scheduled run, and filters that say no. Each case but one runs the script once through
# statement_of, which keeps its exit status and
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
# unless the case names one. Sets said (its lines), said_status, said_err, said_event (<event>, which
# lines_hold reads) and said_by: `harness` when statement_of stopped the case (status 2 or 3),
# `script` when lane-verdicts.py ran.
statement_of() {
  local workflow=$1 event=$2 file=$filters spec reads
  shift 2
  said_event=$event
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
said, outputs, event = sys.argv[1], dict(l.split("=", 1) for l in sys.argv[2].splitlines() if "=" in l), sys.argv[4]
jobs = {}
for job, output in json.loads(sys.argv[3]).items():
    jobs.setdefault(output, []).append(job)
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
    # A preview job starts on a pull request alone; on any other event its rows run in the full
    # lane where that lane runs.
    if name in ("dispatch_browser_pr", "dispatch_references") and event != "pull_request":
        if outputs.get("dispatch_browser") == "true":
            want = f"{job}: rows run in the full dispatch-browser lane on this {event} run"
        else:
            want = f"{job}: does not run on this {event} run: its job starts on a pull request alone"
        if mine[0] != want:
            print(f"{job}: the line says {mine[0][len(job) + 2:]!r}, not {want[len(job) + 2:]!r}")
        continue
    runs = mine[0].startswith(job + ": runs")
    if runs != (outputs.get(name) == "true"):
        print(f"{job}: the line says {mine[0][len(job) + 2:]!r} and output {name} is {outputs.get(name)}")
' "$said" "$1" "$selected_by" "$said_event" "${held[@]}"
}
lines_with() { grep -cF -- "$1" <<<"$said" || true; }
# provenance_holds <reason> <preview reason>: on the run statement_of last ran, names each held
# output whose one line, its jobs joined by ", " as lines_hold joins them, does not start with
# "<jobs>: <reason>", or, for the two browser previews, "<job>: <preview reason>"; `{job}` in either
# stands for those jobs. Empty when every line gives that provenance, which lines_hold, reading only
# whether a line says its suite runs, does not check.
provenance_holds() {
  python3 -c '
import json, sys
lines, reason, preview = sys.argv[1].splitlines(), sys.argv[3], sys.argv[4]
jobs = {}
for job, output in json.loads(sys.argv[2]).items():
    jobs.setdefault(output, []).append(job)
for name in sys.argv[5:]:
    if name not in jobs:
        print(f"{name}: no job is named for it")
        continue
    job = ", ".join(jobs[name])
    said = preview if name in ("dispatch_browser_pr", "dispatch_references") else reason
    want = f"{job}: " + said.replace("{job}", job)
    mine = [line for line in lines if line.startswith(job + ": ")]
    if len(mine) != 1 or not mine[0].startswith(want):
        print(f"{job}: {mine!r} does not start with {want!r}")
' "$said" "$selected_by" "$1" "$2" "${held[@]}"
}
ci_yaml="$repo/.github/workflows/ci.yaml"
# verdicts_copy <dir> <text> <replacement>: a tree under <dir> holding this repository's ci.yaml,
# the file its changes job calls beside it, and verdicts_modules, its lane-verdicts.py with <text>
# replaced (replace_once); echoes the copy's ci.yaml, beside which statement_of runs that
# lane-verdicts.py. A control runs in a copy of its own, so no case after it reads the changed
# script.
verdicts_copy() {
  local dir=$1
  shift
  mkdir -p "$dir/.github/workflows" "$dir/.github/scripts"
  cp "$ci_yaml" "$host" "$dir/.github/workflows/"
  cp "${verdicts_modules[@]/#/$script_dir/}" "$dir/.github/scripts/"
  replace_once verdicts_copy "$dir/.github/scripts/lane-verdicts.py" "$@" || return 1
  echo "$dir/.github/workflows/ci.yaml"
}
# Each gated job's output as ci-ok reads it off the jobs' if:s, the map lines_hold names each
# output's jobs by.
selected_by=$("$script_dir/ci-ok-classes.sh" "$ci_yaml" | jq -c '.selected_by + {"dispatch-references": "dispatch_references"}')
# The outputs the cases below hold the lines to, beside $baseline: a merge group's.
merge_group_outputs=$(outputs --event merge_group)
queue_text="; the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection"
# The provenance of a held suite's line on a pull request whose paths matched: the request of its
# own job. A browser preview's names dispatch-browser, whose full lane supplies its rows.
held_back_reason="does not run on this head: its paths matched, so changes holds it back on pull-request pushes (request it at this head with \`gh workflow run ci.yaml --ref <branch> -f job={job} -f pull-request=<n> -f head-sha=<sha> -f issue=<key> -f check=<id>\`)$queue_text"
preview_reason="does not run on this head: its paths matched, so changes holds it back on pull-request pushes (\`gh workflow run ci.yaml --ref <branch> -f job=dispatch-browser -f pull-request=<n> -f head-sha=<sha> -f issue=<key> -f check=<id>\` at this head runs the full lane, which supplies its rows, for a check that names \`dispatch-browser / <leg>\`)$queue_text"
# A preview's line off a pull request where the full lane runs, before the event's name.
full_lane="rows run in the full dispatch-browser lane on this"

echo "case: each suite's line is its output, on each run this file starts"
statement_of "$ci_yaml" pull_request
check "a pull request with no label: the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$baseline")" "")"
check "  each held suite's line but the previews' says its paths matched and requests its own job, and each preview's requests dispatch-browser" \
  "$(is "$(provenance_holds "$held_back_reason" "$preview_reason")" "")"
check "  in the queue's own words" "$(is "$(lines_with "$queue_text")" "${#held[@]}")"
check "  naming lane: nowhere" "$(is "$(lines_with 'lane:')" 0)"
check "  naming full-ci nowhere" "$(is "$(lines_with 'full-ci')" 0)"
check "  and it writes no annotation" "$(is "$(grep -c '^::' <<<"$said" || true)" 0)"
statement_of "$ci_yaml" pull_request --label lane:envoy_go_race --label full-ci
check "a pull request with lane:envoy_go_race and full-ci: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event pull_request --label lane:envoy_go_race --label full-ci)")" "")"
check "  and each line gives that provenance, as without labels" \
  "$(is "$(provenance_holds "$held_back_reason" "$preview_reason")" "")"
statement_of "$ci_yaml" merge_group
check "a merge group: every line is its output" "$(is "$(lines_hold "$merge_group_outputs")" "")"
check "  each held suite's line but the previews' says it runs since its paths matched, and each preview's that its rows run in the full lane" \
  "$(is "$(provenance_holds 'runs on this merge_group run: its paths matched' "$full_lane merge_group run")" "")"
statement_of "$ci_yaml" pull_request_review
check "an approval's run: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event pull_request_review)")" "")"
check "  each held suite's line but the previews' says it runs since its paths matched, and each preview's that its rows run in the full lane" \
  "$(is "$(provenance_holds 'runs on this pull_request_review run: its paths matched' "$full_lane pull_request_review run")" "")"
statement_of "$ci_yaml" pull_request --verdicts false
check "a pull request whose filters say no: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event pull_request --verdicts false)")" "")"
check "  and all ${#held[@]} are not selected" "$(is "$(lines_with ': not selected: its paths did not match')" "${#held[@]}")"
statement_of "$ci_yaml" workflow_dispatch --ref refs/heads/main --verdicts false
check "a dispatch of main: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event workflow_dispatch --ref refs/heads/main --verdicts false)")" "")"
check "  each held suite's line but the previews' says it runs since the run selects every job, and each preview's that its rows run in the full lane" \
  "$(is "$(provenance_holds 'runs, since this run selects every job' "$full_lane workflow_dispatch run")" "")"
statement_of "$ci_yaml" schedule --verdicts false
check "a scheduled run: every line is its output" \
  "$(is "$(lines_hold "$(outputs --event schedule --verdicts false)")" "")"
check "  each held suite's line but the previews' says it runs since the run selects every job, and each preview's that its rows run in the full lane" \
  "$(is "$(provenance_holds 'runs, since this run selects every job' "$full_lane schedule run")" "")"
if broken=$(verdicts_copy "$work/every-job-reason-control" \
  'return f"{job}: runs, since this run selects every job", False' \
  'return f"{job}: runs on this {event} run: {matched}", False'); then
  statement_of "$broken" schedule --verdicts false
  check "negative control: a reporter that gives a run selecting every job a merge group's reason still holds each line to its output" \
    "$(is "$(lines_hold "$(outputs --event schedule --verdicts false)")" "")"
  check "  and the provenance check refuses it" \
    "$(is "$(is "$(provenance_holds 'runs, since this run selects every job' "$full_lane schedule run")" "")" false)"
else
  check "verdicts_copy found the every-job reason" false
fi
statement_of "$ci_yaml" workflow_dispatch --ref refs/heads/feature --input job=text-checks
check "a request skips the statement step" "$(is "$said_status" 2)"
check "  naming it skipped" "$(contains "$said_err" 'is skipped, so it is handed no env')"
statement_of "$ci_yaml" workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous=1111111111111111111111111111111111111111
check "the release comparison skips the statement step" "$(is "$said_status" 2)"

echo "case: a merge group that selects both previews and not the full lane says neither preview runs"
# Both previews' jobs admit a pull request alone, so no other event starts them whatever their
# outputs say, and with dispatch_browser false no full lane runs their rows. Its control is a
# lane-verdicts.py that sends a preview through its output's line off a pull request.
previews_alone=(--verdict dispatch_browser=false --verdict dispatch_browser_pr=true --verdict dispatch_references=true)
previews_alone_outputs=$(outputs --event merge_group "${previews_alone[@]}")
check "the outputs: the full lane's false, both previews' true" \
  "$(is "$(value "$previews_alone_outputs" dispatch_browser) $(value "$previews_alone_outputs" dispatch_browser_pr) $(value "$previews_alone_outputs" dispatch_references)" "false true true")"
statement_of "$ci_yaml" merge_group "${previews_alone[@]}"
check "  the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$previews_alone_outputs")" "")"
for job in dispatch-browser-pr dispatch-references; do
  check "  $job says it does not run, since its job starts on a pull request alone" \
    "$(is "$(grep -cxF -- "$job: does not run on this merge_group run: its job starts on a pull request alone" <<<"$said" || true)" 1)"
done
if broken=$(verdicts_copy "$work/preview-follows-output" \
  'if name in PREVIEWS and event != "pull_request":' 'if name in PREVIEWS and decided.get("dispatch_browser"):'); then
  statement_of "$broken" merge_group "${previews_alone[@]}"
  check "negative control: a reporter that follows a preview's output off a pull request prints no such line" \
    "$(is "$(lines_with ': does not run on this merge_group run: its job starts on a pull request alone')" 0)"
  check "  and lines_hold names both previews' lines" \
    "$(is "$(lines_hold "$previews_alone_outputs" | grep -c '^dispatch-browser-pr: the line says\|^dispatch-references: the line says' || true)" 2)"
else
  check "verdicts_copy found the previews' event test" false
fi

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
check "  and each line gives the pull request's provenance" \
  "$(is "$(provenance_holds "$held_back_reason" "$preview_reason")" "")"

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
# but filter_verdicts, matched_filters, ref_is_main, requested_jobs and refusal.
selecting() { grep -E '^[a-z0-9_]+=' <<<"$1" | grep -Ev '^(filter_verdicts|matched_filters|ref_is_main|requested_jobs|refusal)=' || true; }
# on_of / off_of <outputs>: the selecting outputs that are 'true' / not 'true', space-separated.
on_of() { selecting "$1" | sed -n 's/=true$//p' | tr '\n' ' '; }
off_of() { selecting "$1" | grep -v '=true$' | cut -d= -f1 | tr '\n' ' ' || true; }
# How many outputs select a job, read from the changes job's own file, so a case that reads fewer
# fails.
n_selecting=$(python3 -c 'import sys, yaml; outs = yaml.safe_load(open(sys.argv[1]))["jobs"]["changes"]["outputs"]; print(len([k for k in outs if k not in ("filter_verdicts", "matched_filters", "ref_is_main", "requested_jobs", "refusal")]))' "$host")
mapfile -t names < <(python3 -c 'import sys, yaml; print("\n".join(yaml.safe_load(open(sys.argv[1]))))' "$filters")
old=1111111111111111111111111111111111111111
new=2222222222222222222222222222222222222222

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
if broken=$(copy_with "$work/two-builds-filter-runs" ci-job-ci-filters.yaml \
  "if: \${{ !steps.scope.outputs.every_job && !steps.scope.outputs.two_builds_alone && !steps.scope.outputs.requested_jobs && !steps.scope.outputs.formal_models_deep }}" \
  "if: \${{ !steps.scope.outputs.every_job && !steps.scope.outputs.requested_jobs && !steps.scope.outputs.formal_models_deep }}"); then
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
check "a deep dispatch of main: none, since it runs formal-models alone and no migration base is needed" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/main --input formal-models-deep=true --base "$merge_base")" "filters-base=")"
check "an accepted request: none" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input job=text-checks --base "$merge_base")" "filters-base=")"
check "a refused dispatch of a branch: none" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "filters-base=")"
check "a release comparison on a branch: the merge base the base step finds" \
  "$(is "$(generate_step_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous="$old" --base "$merge_base")" "filters-base=$merge_base")"

# concurrency_of <workflow> <argument>...: the run's concurrency group and cancel-in-progress.
concurrency_of() {
  local workflow=$1 out rc=0
  shift
  out=$("$script_dir/ci_router_outputs.py" "$workflow" --filters "$filters" --concurrency "$@") || rc=$?
  [ "$rc" -eq 0 ] && { tr '\n' ' ' <<<"$out"; } || echo "ERROR(exit $rc) "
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
check "a branch's deep request keys on its own run id, as every request does, and never cancels" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$old" --run-id 7654321 --input job=formal-models --input formal-models-deep=true)" \
    "group=ci-request-7654321 cancel-in-progress=false ")"
for ref in refs/heads/main refs/heads/feature; do
  check "a deep dispatch of $ref naming no job keys on its own run id and never cancels" \
    "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --sha "$old" --run-id 7654321 --input formal-models-deep=true)" \
      "group=ci-formal-models-deep-7654321 cancel-in-progress=false ")"
done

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
if broken=$(copy_with "$work/concurrency-no-previous" ci.yaml \
  ", inputs.two-builds-previous && '-' || '', inputs.two-builds-previous)" ", '', '')"); then
  check "a group that reads no previous build fails it: a tag's two-build run and one beside another release then share the tag's group" \
    "$(is "$(concurrency_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$new")" "group=ci-refs/tags/legion-envoy-v1.2.3 cancel-in-progress=true ")"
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
  "$(is "$(concurrency_of "$broken" --event schedule --sha "$old" --run-id 46000000001)" "group=ci-$old cancel-in-progress=false ")"

echo "case: a generation step handed no merge base fails the branch, pull-request and merge-group cases"
# The generation step's own line: the restore of the base's cached filters names the same
# expression in its `if:` and its key. The copy is a generation step that reads the merge group
# event's own base_sha and no step's commit.
broken=$(copy_with "$work/no-merge-base" ci-job-ci-filters.yaml \
  'CI_FILTERS_BASE: ${{ steps.base.outputs.sha }}' \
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
  'CI_FILTERS_BASE: ${{ steps.base.outputs.sha }}' \
  'CI_FILTERS_BASE: ${{ github.event.merge_group.base_sha || steps.base.outputs.sha }}')
check "a merge group then hands the generation the head of the group ahead" \
  "$(is "$(generate_step_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "filters-base=$group_ahead")"
check "  while a release comparison on a branch still hands the merge base" \
  "$(is "$(generate_step_of "$broken" --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous="$old" --base "$merge_base")" "filters-base=$merge_base")"

echo "case: a filter step that takes no base on a merge group fails the merge-group case"
# paths-filter then reads the event's base_sha, the head of the group ahead.
broken=$(copy_with "$work/filter-group-event-base" ci-job-ci-filters.yaml \
  "github.event_name == 'merge_group' && steps.base.outputs.sha || ''" "''")
check "a merge group's filter step is then handed no base" \
  "$(is "$(filter_step_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "runs=true base= ref= ")"

echo "case: a generation step that reads the pull request event's base fails the pull-request case"
broken=$(copy_with "$work/event-base" ci-job-ci-filters.yaml \
  'CI_FILTERS_BASE: ${{ steps.base.outputs.sha }}' \
  'CI_FILTERS_BASE: ${{ github.event.pull_request.base.sha || steps.base.outputs.sha }}')
check "a pull request then hands the generation the event's older base" \
  "$(is "$(generate_step_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "filters-base=$event_base")"

# The base step's condition as the workflow holds it, which the copies below change.
base_if="if: \${{ github.event_name == 'pull_request' || github.event_name == 'pull_request_review' || github.event_name == 'merge_group' || (github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job && !steps.scope.outputs.requested_jobs && !steps.scope.outputs.formal_models_deep) }}"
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
# The steps every event runs, then the base and the restore of its cached filters where a base is
# known, the generation and its upload, the paths filter and the statement where the filters decide
# (.github/ci-notes/ci-job-changes.md#the-changes-jobs-timeout-below-the-sum-of-its-steps-own).
limits_start='ref|schedule|actions/cache/restore|actions/checkout|scope|Install the Go packages/daemon/go.mod names|Setup Bun|Install dependencies|'
limits_generate='generate|Keep the filters this run computed|'
check "a pull request: every step" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event pull_request)")" \
    "${limits_start}base|actions/cache/restore|${limits_generate}filter|$statement|sum adds up")"
check "an approval's call: every step" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event pull_request_review)")" \
    "${limits_start}base|actions/cache/restore|${limits_generate}filter|$statement|sum adds up")"
check "a merge group: every step" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event merge_group)")" \
    "${limits_start}base|actions/cache/restore|${limits_generate}filter|$statement|sum adds up")"
check "the release comparison: all but the paths filter and the statement" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")")" \
    "${limits_start}base|actions/cache/restore|${limits_generate}sum adds up")"
check "a scheduled run: no base, no cached filters and no paths filter" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event schedule)")" "${limits_start}${limits_generate}$statement|sum adds up")"
check "the dispatch of main: the same steps" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event workflow_dispatch --ref refs/heads/main)")" \
    "${limits_start}${limits_generate}$statement|sum adds up")"
check "a request: no statement either" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input job=text-checks)")" \
    "${limits_start}${limits_generate}sum adds up")"
check "a refusal: the same steps" \
  "$(is "$(steps_of "$(step_limits_of "$ci" --event workflow_dispatch --ref refs/heads/feature)")" "${limits_start}${limits_generate}sum adds up")"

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
widened_reason='runs on this merge_group run: its filter was widened to every path'
statement_of "$ci_yaml" merge_group --filters-file "$work/fallback.yaml"
check "filters that fell open (the generator's fail-open file): the script exits 0" "$(is "$said_status" 0)"
check "  every line is its output" "$(is "$(lines_hold "$merge_group_outputs")" "")"
check "  each held suite's line but the previews' says its filter was widened, never that its paths matched" \
  "$(is "$(provenance_holds "$widened_reason" "$full_lane merge_group run")" "")"
if broken=$(verdicts_copy "$work/widened-reason-control" \
  'True: "its filter was widened to every path, since the filters could not be computed or the change may alter them",' \
  'True: "its paths matched",'); then
  statement_of "$broken" merge_group --filters-file "$work/fallback.yaml"
  check "negative control: a reporter that calls widened filters matched paths still reads every output right" \
    "$(is "$(lines_hold "$merge_group_outputs")" "")"
  check "  and the provenance check refuses it" \
    "$(is "$(is "$(provenance_holds "$widened_reason" "$full_lane merge_group run")" "")" false)"
else
  check "verdicts_copy found the widened reason" false
fi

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
check "  each held suite's line but the previews' says its filter was widened, without the engine" \
  "$(is "$(provenance_holds "$widened_reason" "$full_lane merge_group run")" "")"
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
check "request 1 keys by its run id and never cancels" "$(is "$g1" "group=ci-request-47000000001 cancel-in-progress=false ")"
check "two requests of one job at one head never share a group" "$(is "$([ "$g1" != "$g2" ] && echo diff)" diff)"
check "two requests at two heads never share a group" "$(is "$([ "$g1" != "$g3" ] && echo diff)" diff)"
check "two requests on two branches never share a group" "$(is "$([ "$g1" != "$g4" ] && echo diff)" diff)"
check "requests on refs/heads/Main and refs/heads/MAIN never share a group" "$(is "$([ "$g5" != "$g6" ] && echo diff)" diff)"
check "a dispatch of exactly main that names a job keys by its run id and never cancels" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/main --sha "$old" --run-id 47000000007 --input job=text-checks)" \
    "group=ci-request-47000000007 cancel-in-progress=false ")"
check "a refusal with no job keys as today's dispatch of its ref" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$old" --run-id 47000000008)" \
    "group=ci-refs/heads/feature cancel-in-progress=true ")"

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
  "!(github.event_name == 'workflow_dispatch' && (inputs.job != '' || inputs.formal-models-deep)) && " ""); then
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
excluded = {"changes", "ci-ok", "cancel-started", "private-names", "changelog-fragments",
            "dispatch-references", "dispatch-browser-pr", "worker-image", "pr-title"}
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
check "yq finds browser-image:build and formal-models:formal-models-legs as the called jobs with concurrency" \
  "$(is "$called_conc_jobs" "browser-image:build formal-models:formal-models-legs")"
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
# The legs' group reads a runtime matrix entry. Fix only that entry's id in a copy, leaving the
# depth and run/ref terms as the workflow wrote them, so --concurrency can evaluate each run.
models_group=$(yq -r '.jobs.formal-models-legs.concurrency.group' "$repo/.github/workflows/ci-job-formal-models.yaml")
if model_groups=$(copy_with "$work/models-concurrency" ci-job-formal-models.yaml \
  "      group: $models_group" "      group: ${models_group//matrix.model.id/\'probe\'}"); then
  model_ci_groups=''
  for id in 49000000031 49000000032 49000000033; do
    group=$(concurrency_of "$model_groups" --job formal-models --event workflow_dispatch --ref refs/heads/feature \
      --sha "$old" --run-id "$id" --input job=formal-models)
    check "formal-models at ci depth, request $id: its leg keys on the run id and never cancels" \
      "$(contains "$group" "job.formal-models-legs.group=formal-models-ci-$id:probe job.formal-models-legs.cancel-in-progress=false")"
    model_ci_groups+="$group"$'\n'
  done
  check "three formal-models requests at ci depth have three leg groups" \
    "$(is "$(sed '/^$/d' <<<"$model_ci_groups" | sort -u | wc -l)" 3)"
  check "formal-models at deep depth keeps main's ref-and-model leg group, which never cancels a running leg" \
    "$(contains "$(concurrency_of "$model_groups" --job formal-models --event workflow_dispatch --ref refs/heads/feature \
      --input job=formal-models --input formal-models-deep=true)" \
      "job.formal-models-legs.group=formal-models-deep-refs/heads/feature:probe job.formal-models-legs.cancel-in-progress=false")"
else
  check "copy_with fixed the formal-models matrix id in its concurrency expression" false
fi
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

# The deep run of the formal models (formal-models-deep,
# .github/ci-notes/ci.md#a-dispatch-can-run-the-formal-models-at-deep-depth): off main a request of
# formal-models with every rule of a request, and on main formal-models alone, which is no request.
# Each case runs ci-scope.sh through the scope step of the file ci.yaml's changes job calls
# (ci-job-ci-filters.yaml), with every filter saying yes, and a copy of that file or of the selector
# without the rule it holds fails it.
deep_on=(--input formal-models-deep=true)
pr_branch=(--ref refs/heads/legion/INFRA-7684 --sha "$pr_head" --pulls "$fixtures/pulls-one.json" --pull "$fixtures/pull-one.json")
pr_four=(--input pull-request=7154 --input head-sha="$pr_head" --input issue=INFRA-7843 --input check=c-formal-models-deep)
deep_cause="formal-models-deep is a request of job formal-models off refs/heads/main, and this dispatch names"
both_cause="formal-models-deep and two-builds-previous are both named"
# run_of <model> <workflow> <argument>...: one dispatch with every filter saying yes, read by <model>
# (ci_router_outputs.py, or a copy of it beside a changed selector): "<the jobs it starts>|<the
# selecting outputs it turns on>|<requested_jobs>|<refusal>".
run_of() {
  local model=$1 workflow=$2 jobs outs
  shift 2
  jobs=$("$model" "$workflow" --filters "$filters" --jobs --event workflow_dispatch --verdicts true "$@") || jobs="ERROR(exit $?)"
  outs=$("$model" "$workflow" --filters "$filters" --event workflow_dispatch --verdicts true "$@") || outs="ERROR(exit $?)"
  printf '%s|%s|%s|%s' "$(sort <<<"$jobs" | tr '\n' ' ')" "$(on_of "$outs")" "$(value "$outs" requested_jobs)" "$(value "$outs" refusal)"
}
model=$script_dir/ci_router_outputs.py
# deep_request <model> <argument>...: true when the run is an accepted request of formal-models
# alone: it starts changes, formal-models and ci-ok, and requested_jobs is ["formal-models"].
deep_request() {
  local got
  got=$(run_of "$1" "$ci" "${@:2}")
  is "$(cut -d'|' -f1,3,4 <<<"$got")" "changes ci-ok formal-models |[\"formal-models\"]|"
}
# deep_refused <model> <cause> <argument>...: true when the run is a refusal: changes and ci-ok
# alone, no selecting output on, requested_jobs [] and a refusal that holds <cause>.
deep_refused() {
  local got
  got=$(run_of "$1" "$ci" "${@:3}")
  if [ "$(cut -d'|' -f1-3 <<<"$got")" = "changes ci-ok ||[]" ] && grep -qF -- "$2" <<<"$(cut -d'|' -f4 <<<"$got")"; then
    echo true
  else
    echo false
  fi
}

echo "case: a deep run of a branch is a request of formal-models, which starts formal-models alone"
check "job=formal-models with formal-models-deep on a branch with no pull request: changes, formal-models and ci-ok" \
  "$(deep_request "$model" --ref refs/heads/feature --input job=formal-models "${deep_on[@]}")"
check "on #7154's head branch with the four values right: the same" \
  "$(deep_request "$model" "${pr_branch[@]}" --input job=formal-models "${deep_on[@]}" "${pr_four[@]}")"
check "  its run name is a request's, naming the job and the four values" \
  "$(is "$(run_name_of "$ci" --event workflow_dispatch "${pr_branch[@]}" --input job=formal-models "${deep_on[@]}" "${pr_four[@]}")" \
    "CI request job=formal-models pull-request=7154 head-sha=$pr_head issue=INFRA-7843 check=c-formal-models-deep")"
check "  and the filter step is skipped" \
  "$(contains "$(filter_step --event workflow_dispatch --ref refs/heads/feature --input job=formal-models "${deep_on[@]}")" '^runs=false ')"
bad_model=$(scripts_model_copy "$work/deep-no-request" ci-scope.sh \
  'if [ -n "$deep" ] && [ "$IS_MAIN" = true ]; then' 'if [ -n "$deep" ]; then')
check "negative: a selector that runs a deep run of a branch as main's, no request, fails the case" \
  "$(is "$(deep_request "$bad_model" --ref refs/heads/feature --input job=formal-models "${deep_on[@]}")" false)"

echo "case: a deep run off main with no job, or with another job, is refused"
check "formal-models-deep and no job on a branch" "$(deep_refused "$model" "$deep_cause no job" --ref refs/heads/feature "${deep_on[@]}")"
check "formal-models-deep and no job on refs/heads/Main" \
  "$(deep_refused "$model" "$deep_cause no job" --ref refs/heads/Main "${deep_on[@]}")"
check "formal-models-deep beside job=text-checks" \
  "$(deep_refused "$model" "$deep_cause job text-checks" --ref refs/heads/feature --input job=text-checks "${deep_on[@]}")"
bad_model=$(scripts_model_copy "$work/deep-any-job" ci-scope.sh 'if [ "$JOB" != "$deep_job" ]; then' 'if false; then')
check "negative: a selector that admits a deep run beside another job starts that job, failing the case" \
  "$(is "$(deep_refused "$bad_model" "$deep_cause job text-checks" --ref refs/heads/feature --input job=text-checks "${deep_on[@]}")|$(
    run_of "$bad_model" "$ci" --ref refs/heads/feature --input job=text-checks "${deep_on[@]}" | cut -d'|' -f1)" "false|changes ci-ok text-checks ")"

echo "case: a deep run on an open pull request's head branch, or at its head commit, names the four values"
check "job=formal-models with formal-models-deep and none of the four on #7154's head branch" \
  "$(deep_refused "$model" "names no pull-request, head-sha, issue or check" "${pr_branch[@]}" --input job=formal-models "${deep_on[@]}")"
check "the same on another branch at #7207's head commit" \
  "$(CI_SCOPE_GH_COMMIT_PULLS="$fixtures/commit-pulls-head.json" deep_refused "$model" "is the head of open pull request #7207" \
    --ref refs/heads/feature --sha "$pr_tip" --input job=formal-models "${deep_on[@]}")"
bad_model=$(scripts_model_copy "$work/deep-no-values" ci-scope.sh \
  "if [ \"\$heads\" != '[]' ]; then" "if [ \"\$heads\" != '[]' ] && [ -z \"\$deep\" ]; then" \
  "[ \"\$at_commit\" = '[]' ] ||"$'\n' "[ \"\$at_commit\" = '[]' ] || [ -n \"\$deep\" ] ||"$'\n')
check "negative: a selector that exempts a deep run from the four values starts formal-models there, failing the case" \
  "$(is "$(deep_refused "$bad_model" "names no" "${pr_branch[@]}" --input job=formal-models "${deep_on[@]}")|$(
    deep_request "$bad_model" "${pr_branch[@]}" --input job=formal-models "${deep_on[@]}")" "false|true")"

echo "case: a deep run beside two-builds-previous, or on a tag, is refused"
for ref in refs/heads/feature refs/tags/legion-envoy-v1.2.3; do
  check "formal-models-deep beside two-builds-previous and no job on $ref: refused, no release comparison" \
    "$(deep_refused "$model" "$both_cause" --ref "$ref" --input two-builds-previous="$old" "${deep_on[@]}")"
done
check "job=formal-models, formal-models-deep and two-builds-previous" \
  "$(deep_refused "$model" "$both_cause" --ref refs/heads/feature --input job=formal-models --input two-builds-previous="$old" "${deep_on[@]}")"
for ref in refs/tags/legion-envoy-v1.2.3 refs/tags/main; do
  check "job=formal-models with formal-models-deep on $ref" \
    "$(deep_refused "$model" "formal-models-deep runs on a branch, and $ref is no branch" --ref "$ref" --input job=formal-models "${deep_on[@]}")"
done
status=0
said=$("$model" "$ci" --filters "$filters" --event workflow_dispatch --ref refs/heads/main \
  --input two-builds-previous="$old" "${deep_on[@]}" 2>&1) || status=$?
check "formal-models-deep beside two-builds-previous on main: scope exits 1, as two-builds-previous on main does" \
  "$(is "$status|$(contains "$said" 'step scope exited 1: ::error::two-builds-previous runs the two-build job alone')" "2|true")"
# The release comparison's own jobs (run 47314027746's, the baseline below).
release_jobs="changes ci-ok dispatch-two-builds lint pr-title priority-conflicts "
bad_model=$(scripts_model_copy "$work/deep-two-builds-tag" ci-scope.sh \
  'if [ -n "$deep" ]; then' 'if [ -n "$deep" ] && [ -z "$TWO_BUILDS_PREVIOUS" ]; then' \
  '[[ $GITHUB_REF == refs/heads/* ]] || refuse "formal-models-deep' 'true || refuse "formal-models-deep')
check "negative: a selector that lets two-builds-previous pass a deep run by, and admits one on a tag, fails the case" \
  "$(is "$(deep_refused "$bad_model" "$both_cause" --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old" "${deep_on[@]}")|$(
    run_of "$bad_model" "$ci" --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old" "${deep_on[@]}" | cut -d'|' -f1)|$(
    deep_request "$bad_model" --ref refs/tags/legion-envoy-v1.2.3 --input job=formal-models "${deep_on[@]}")" \
    "false|$release_jobs|true")"

echo "case: a deep dispatch of main selects formal_models alone, and is no request"
# deep_main <model> <workflow> <argument>...: true when a dispatch of refs/heads/main with
# formal-models-deep on, every filter saying yes, turns on formal_models alone, names no request
# and no refusal, and starts formal-models beside the jobs every dispatch that names no request
# and selects no other job starts (lint, priority-conflicts and pr-title, as on the release
# comparison) and no other.
deep_main_jobs="changes ci-ok formal-models lint pr-title priority-conflicts "
deep_main() {
  is "$(run_of "$1" "$2" --ref refs/heads/main "${deep_on[@]}" "${@:3}")" "$deep_main_jobs|formal_models ||"
}
check "formal-models-deep on refs/heads/main" "$(deep_main "$model" "$ci")"
check "beside job=text-checks, which main does not read" "$(deep_main "$model" "$ci" --input job=text-checks)"
check "  the filter step is skipped" \
  "$(contains "$(filter_step --event workflow_dispatch --ref refs/heads/main "${deep_on[@]}")" '^runs=false ')"
bad_model=$(scripts_model_copy "$work/deep-main-every" ci-scope.sh \
  'if [ -n "$deep" ] && [ "$IS_MAIN" = true ]; then' 'if false; then')
check "negative: a selector without the deep arm of main selects every job there, failing the case" \
  "$(is "$(deep_main "$bad_model" "$ci")" false)"
if broken=$(copy_with "$work/deep-main-filter-runs" ci-job-ci-filters.yaml \
  " && !steps.scope.outputs.requested_jobs && !steps.scope.outputs.formal_models_deep }}"$'\n'"        with:" \
  " && !steps.scope.outputs.requested_jobs }}"$'\n'"        with:"); then
  check "negative: a filter step that runs on the deep run of main turns on every filter's output there, failing the case" \
    "$(is "$(deep_main "$model" "$broken")|$(run_of "$model" "$broken" --ref refs/heads/main "${deep_on[@]}" | cut -d'|' -f2 | wc -w)" \
      "false|$n_selecting")"
else
  check "copy_with found the filter step's deep term" false
fi
if broken=$(copy_with "$work/deep-main-base-runs" ci-job-ci-filters.yaml \
  "!steps.scope.outputs.requested_jobs && !steps.scope.outputs.formal_models_deep) }}" "!steps.scope.outputs.requested_jobs) }}"); then
  check "negative: a base step that runs on the deep run of main hands its generation a base it cannot have there" \
    "$(is "$(generate_step_of "$broken" --event workflow_dispatch --ref refs/heads/main "${deep_on[@]}" --base "$merge_base")" "filters-base=$merge_base")"
else
  check "copy_with found the base step's deep term" false
fi

# The jobs each run starts: the events whose selection this change keeps, against their baselines,
# a request of each job of ci.yaml and of the fixture copy, the fallbacks on both graphs, and the
# hazards rule 29 refuses.

# The baselines are recorded from the repository alone: the model run with --jobs and --verdicts
# true over ci.yaml as commit f3f6e061f920ef824361ed5f8a89dcd0a8d0f435 holds it
# (`git show f3f6e061f920ef824361ed5f8a89dcd0a8d0f435:.github/workflows/ci.yaml`), with the filters
# `.github/scripts/check-ci-filters.sh generate` writes at that commit:
#   python3 .github/scripts/ci_router_outputs.py <that ci.yaml> --filters <those filters> --verdicts true --jobs --event <event> [args]
# One job has moved since, on main and not by this change: #7366 (INFRA-7989, main 1b5ea0a0) runs
# worker-image on a merge group's first attempt only, so it leaves the pull-request set and joins
# the merge group's. And one is renamed, on main: #7284 (main fa029afc4) renamed airlock-lean to
# formal-models, so each set names formal-models, in the order `sort` gives it, where it named
# airlock-lean.
base_pr_jobs="broker-client broker-multiprocess browser-image changelog-fragments changes ci-filters ci-images ci-ok claude-envoy conflicts-script contracts dispatch-browser-pr dispatch-references dispatch-ui docs envoy-client envoy-e2e-local envoy-go-build envoy-infra-build envoy-refill envoy-session-stall formal-models lint listener-server-change merge-window-image pi-envoy pi-legion-build pi-shared plugin-pack pr-title priority-conflicts private-names-port proof-sdk-offline sessions-script test-fixtures text-checks tool-fallback tool-fallback-arm tooling-checks typecheck "
base_review_jobs="broker-client broker-multiprocess browser-image changes ci-filters ci-images ci-ok claude-envoy conflicts-script contracts daemon-go dispatch-browser dispatch-memory dispatch-multiprocess dispatch-two-builds dispatch-ui docs envoy-client envoy-e2e-local envoy-go envoy-go-build envoy-go-checks envoy-go-claim-model envoy-go-race envoy-go-race-api envoy-go-race-docs envoy-infra-build envoy-infra-go envoy-refill envoy-session-stall envoy-smoke formal-models lint listener-server-change merge-window-image pi-envoy pi-legion pi-legion-build pi-shared plugin-pack pr-title priority-conflicts private-names-port proof-sdk-offline sessions-script step-models-chain test test-fixtures text-checks tool-fallback tool-fallback-arm tooling-checks typecheck "
base_mg_jobs="broker-client broker-multiprocess browser-image cancel-started changes ci-filters ci-images ci-ok claude-envoy conflicts-script contracts daemon-go dispatch-browser dispatch-memory dispatch-multiprocess dispatch-two-builds dispatch-ui docs envoy-client envoy-e2e-local envoy-go envoy-go-build envoy-go-checks envoy-go-claim-model envoy-go-race envoy-go-race-api envoy-go-race-docs envoy-infra-build envoy-infra-go envoy-refill envoy-session-stall envoy-smoke formal-models lint listener-server-change merge-window-image pi-envoy pi-legion pi-legion-build pi-shared plugin-pack pr-title priority-conflicts private-names private-names-port proof-sdk-offline sessions-script step-models-chain test test-fixtures text-checks tool-fallback tool-fallback-arm tooling-checks typecheck worker-image "
base_sched_jobs="broker-client broker-multiprocess browser-image changes ci-filters ci-images ci-ok claude-envoy conflicts-script contracts daemon-go dispatch-browser dispatch-memory dispatch-multiprocess dispatch-two-builds dispatch-ui docs envoy-client envoy-e2e-local envoy-go envoy-go-build envoy-go-checks envoy-go-claim-model envoy-go-race envoy-go-race-api envoy-go-race-docs envoy-infra-build envoy-infra-go envoy-refill envoy-session-stall envoy-smoke formal-models lint listener-server-change merge-window-image pi-envoy pi-legion pi-legion-build pi-shared plugin-pack pr-title priority-conflicts private-names private-names-port proof-sdk-offline sessions-script step-models-chain test test-fixtures text-checks tool-fallback tool-fallback-arm tooling-checks typecheck "
base_main_jobs="$base_review_jobs"
base_release_jobs="changes ci-ok dispatch-two-builds lint pr-title priority-conflicts "

echo "case: a labelled pull request with every filter true starts no held-back job"
# The f3f6e061 baseline less the two browser previews, which a pull-request push holds back.
cut_pr_jobs=${base_pr_jobs/dispatch-browser-pr dispatch-references /}
got_pr_jobs=$(jobs_ci --event pull_request "${all_lane_labels[@]}")
check "starts the exact pull-request set without either browser preview" "$(is "$got_pr_jobs" "$cut_pr_jobs")"

echo "case: preservation mode-table rows match the f3f6e061 baselines"
check "pull_request_review (approval call) starts its baseline set" \
  "$(is "$(jobs_ci --event pull_request_review)" "$base_review_jobs")"
check "merge_group attempt 1 starts its baseline set" \
  "$(is "$(jobs_ci --event merge_group)" "$base_mg_jobs")"
check "schedule starts its baseline set" \
  "$(is "$(jobs_ci --event schedule)" "$base_sched_jobs")"
check "dispatch of refs/heads/main with migration-base starts its baseline set" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/heads/main --input migration-base="$old")" "$base_main_jobs")"
check "release comparison on a tag starts the exact jobs of run 47314027746" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")" "$base_release_jobs")"

# Each expected set below is read from the job conditions: only the three browser filters say
# yes, apart from schedule, whose scope selects everything. The requests execute ci-scope.sh
# with its captured GitHub transport, not a replacement selector or supplied scope outputs.
echo "case: ordinary browser pushes start no browser job under every stale-label combination"
browser_paths=(--verdicts false --verdict dispatch_browser=true
  --verdict dispatch_browser_pr=true --verdict dispatch_references=true)
ordinary_jobs="changelog-fragments changes ci-ok lint pr-title priority-conflicts "
browser_labels=(lane:dispatch_browser lane:dispatch_browser_pr lane:dispatch_references)
for mask in {0..7}; do
  labels=()
  for bit in 0 1 2; do
    if ((mask & (1 << bit))); then labels+=(--label "${browser_labels[$bit]}"); fi
  done
  check "stale-label combination $mask starts no browser job" \
    "$(is "$(jobs_ci --event pull_request "${browser_paths[@]}" "${labels[@]}")" "$ordinary_jobs")"
done
if broken=$(copy_with "$work/browser-previews-ungated" ci-job-ci-filters.yaml \
  "dispatch_browser_pr: \${{ steps.scope.outputs.dispatch_browser_pr && 'true' || github.event_name != 'pull_request' && steps.filter.outputs.dispatch_browser_pr || 'false' }}" \
  "dispatch_browser_pr: \${{ steps.scope.outputs.dispatch_browser_pr && 'true' || steps.filter.outputs.dispatch_browser_pr }}" \
  "dispatch_references: \${{ steps.scope.outputs.dispatch_references && 'true' || github.event_name != 'pull_request' && steps.filter.outputs.dispatch_references || 'false' }}" \
  "dispatch_references: \${{ steps.scope.outputs.dispatch_references && 'true' || steps.filter.outputs.dispatch_references }}"); then
  check "negative control: the reused source without these two holds starts both previews" \
    "$(is "$(jobs_of "$broken" --event pull_request "${browser_paths[@]}")" "changelog-fragments changes ci-ok dispatch-browser-pr dispatch-references lint pr-title priority-conflicts ")"
else
  check "copy_with found both preview holds" false
fi
if broken=$(copy_with "$work/browser-full-label-back" ci-job-ci-filters.yaml \
  "dispatch_browser: \${{ steps.scope.outputs.dispatch_browser && 'true' || github.event_name != 'pull_request' && steps.filter.outputs.dispatch_browser || 'false' }}" \
  "dispatch_browser: \${{ steps.scope.outputs.every_job && 'true' || (github.event_name != 'pull_request' || contains(github.event.pull_request.labels.*.name, 'lane:dispatch_browser')) && steps.filter.outputs.dispatch_browser || 'false' }}"); then
  check "negative control: main's full-lane label term starts the full lane on a stale-labelled push" \
    "$(is "$(jobs_of "$broken" --event pull_request "${browser_paths[@]}" --label lane:dispatch_browser)" "changelog-fragments changes ci-ok dispatch-browser lint pr-title priority-conflicts ")"
else
  check "copy_with found the full browser hold" false
fi

echo "case: a full browser request binds the current head"
browser_request=(--event workflow_dispatch --ref refs/heads/legion/INFRA-7684 --sha "$pr_head"
  --input job=dispatch-browser --input pull-request=7154 --input head-sha="$pr_head"
  --input issue=ACME-42 --input check=c-browser
  --pulls "$fixtures/pulls-one.json" --pull "$fixtures/pull-one.json")
check "the actual exact-head request starts the full lane alone" \
  "$(is "$(jobs_ci "${browser_request[@]}" "${browser_paths[@]}")" "changes ci-ok dispatch-browser ")"
full_steps=$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" --all-steps dispatch-browser \
  "${browser_request[@]}" "${browser_paths[@]}")
for leg in binaries dashboard shard alone multiprocess embedder visual merge; do
  check "the full request admits its existing $leg job, including blocking coverage" \
    "$(is "$(grep -cFx "$leg/<job>[pass]=true" <<<"$full_steps" || true)" 1)"
done
jq --arg head "$pr_other" '.head.sha = $head' "$fixtures/pull-one.json" > "$work/browser-pull-moved.json"
check "a request whose live PR head moved starts no work job" \
  "$(is "$(jobs_ci "${browser_request[@]}" "${browser_paths[@]}" --pull "$work/browser-pull-moved.json")" "changes ci-ok ")"
stale=$(outputs "${browser_request[@]}" "${browser_paths[@]}" --pull "$work/browser-pull-moved.json")
check "the stale request's refusal names the live and requested heads" \
  "$(contains "$(value "$stale" refusal)" "head is $pr_other, not this run's commit $pr_head")"
check "the selected merge candidate still starts the full browser lane" \
  "$(is "$(jobs_ci --event merge_group "${browser_paths[@]}")" "cancel-started changes ci-ok dispatch-browser lint pr-title priority-conflicts private-names ")"
check "the trusted large-PR approval call still starts the full lane" \
  "$(is "$(jobs_ci --event pull_request_review "${browser_paths[@]}")" "changes ci-ok dispatch-browser lint pr-title priority-conflicts ")"
check "a schedule with the same paths retains its whole baseline job set" \
  "$(is "$(jobs_ci --event schedule "${browser_paths[@]}")" "$base_sched_jobs")"

echo "case: dispatch of main naming job runs every job; open PR request and Main/tag requests start their closure"
check "dispatch of refs/heads/main with job=text-checks starts the full main set" \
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
    if jid in ("changes", "ci-ok", "cancel-started"):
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

ci_refused_spec=(
  "private-names=$no_dispatch_reason"
  "changelog-fragments=$no_dispatch_reason"
  "dispatch-references=$no_dispatch_reason"
  "dispatch-browser-pr=$no_dispatch_reason"
  "worker-image=$no_dispatch_reason"
  "pr-title=it starts on a workflow_dispatch, but its steps skip on one"
)

echo "case: a request of each job of ci.yaml starts its closure alone, and each of the six jobs refused is refused with its reason"
inv_res=$(run_jobs_inventory "$ci" "$repo/.github/wait-in-place-producers.yaml" "${ci_refused_spec[@]}")
inv_count=${inv_res%%|*}
inv_bad=${inv_res#*|}
check "walked all $inv_count jobs of ci.yaml (excluding changes, ci-ok, cancel-started)" "$(is "$((inv_count >= 50))" 1)"
check "every job matches its yq-walked closure or refusal reason${inv_bad:+ ($inv_bad)}" "$(is "$inv_bad" "")"

echo "case: tool-fallback and tool-fallback-arm start ci-images on both graphs (needs: and producers file)"
check "today's graph: job=tool-fallback starts changes, ci-images, ci-ok and tool-fallback" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/heads/feature --input job=tool-fallback)" "changes ci-images ci-ok tool-fallback ")"
check "today's graph: job=tool-fallback-arm starts changes, ci-images, ci-ok and tool-fallback-arm" \
  "$(is "$(jobs_ci --event workflow_dispatch --ref refs/heads/feature --input job=tool-fallback-arm)" "changes ci-images ci-ok tool-fallback-arm ")"
if no_needs=$(copy_with "$work/fb-no-needs" ci.yaml \
  $'  tool-fallback:\n    needs: [changes, ci-images]\n' $'  tool-fallback:\n    needs: changes\n' \
  $'  tool-fallback-arm:\n    needs: [changes, ci-images]\n' $'  tool-fallback-arm:\n    needs: changes\n'); then
  printf '%s\n' 'tool-fallback: [ci-images]' 'tool-fallback-arm: [ci-images]' > "$work/fb-producers.yaml"
  check "producers-only graph: job=tool-fallback starts ci-images" \
    "$(is "$(jobs_of "$no_needs" --producers "$work/fb-producers.yaml" --event workflow_dispatch --ref refs/heads/feature --input job=tool-fallback)" "changes ci-images ci-ok tool-fallback ")"
  check "producers-only graph: job=tool-fallback-arm starts ci-images" \
    "$(is "$(jobs_of "$no_needs" --producers "$work/fb-producers.yaml" --event workflow_dispatch --ref refs/heads/feature --input job=tool-fallback-arm)" "changes ci-images ci-ok tool-fallback-arm ")"
  bad_graph=$(scripts_model_copy "$work/graph-no-prod" ci-job-graph.jq \
    'def _producers($job): (.producers // {})[$job] | _list;' 'def _producers($job): [];')
  check "negative: ci-job-graph.jq ignoring producers starts tool-fallback without ci-images" \
    "$(is "$("$bad_graph" "$no_needs" --filters "$filters" --producers "$work/fb-producers.yaml" --event workflow_dispatch --ref refs/heads/feature --jobs --input job=tool-fallback | sort | tr '\n' ' ')" \
      "changes ci-ok tool-fallback ")"
else
  check "copy_with built no-needs tool-fallback copy" false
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

# Build the router fixture copy: adds exempt-report, own-report, flag-cancelled,
# pr-report, references-report, pr-only, no-dispatch, after-no-dispatch to a copy of ci.yaml, and
# the outputs own_report and flag_cancelled to the changes job of the copy of ci-job-ci-filters.yaml
# and to that file's workflow_call outputs, which ci.yaml reads.
router_fixture_copy() {
  local dir=$1
  mkdir -p "$dir/.github/workflows"
  cp "$repo/.github/workflows/"*.yaml "$dir/.github/workflows/"
  python3 - "$host" "$(host_of "$dir/.github/workflows/ci.yaml")" <<'PY' || return 1
import sys
body = open(sys.argv[1]).read()
job_needle = "    outputs:\n      # why, for each output below with a hold term"
job_add = (
    "    outputs:\n"
    "      own_report: ${{ steps.scope.outputs.own_report && 'true' || steps.filter.outputs.own_report }}\n"
    "      flag_cancelled: ${{ steps.scope.outputs.flag_cancelled && 'true' || steps.filter.outputs.flag_cancelled }}\n"
    "      # why, for each output below with a hold term"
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
    '      "pr-report",\n'
    '      "references-report",\n'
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
  pr-report:
    needs: [changes, dispatch-browser-pr]
    if: ${{ !cancelled() && needs.dispatch-browser-pr.result != 'skipped' && (github.event_name != 'merge_group' || github.run_attempt == '1') }}
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo pr-report
  references-report:
    needs: [changes, dispatch-references]
    if: ${{ !cancelled() && needs.dispatch-references.result != 'skipped' && (github.event_name != 'merge_group' || github.run_attempt == '1') }}
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 5
    steps:
      - run: echo references-report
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
  check "dispatch of main starts neither pr-report, references-report nor after-no-dispatch" \
    "$(is "$(grep -Eo '\b(pr-report|references-report|after-no-dispatch)\b' <<<"$main_fix" | tr '\n' ' ')" "")"
  check "release comparison over fixture copy starts exactly run 47314027746's jobs, exempt-report not among them" \
    "$(is "$(jobs_of "$rfix" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old")" "$base_release_jobs")"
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

# The fail-open baselines are recorded from the repository alone, as the baselines above are: the
# model run with --jobs and --verdicts true over ci.yaml as commit
# f3f6e061f920ef824361ed5f8a89dcd0a8d0f435 holds it, with the filters
# `.github/scripts/check-ci-filters.sh generate` writes at that commit:
#   python3 .github/scripts/ci_router_outputs.py <that ci.yaml> --filters <those filters> --verdicts true --jobs --event <event> <fault flags>
# At that commit, the write before checkout was the scope step's (`--fail-step scope --kept-outputs
# none` recorded the list for `--fail-step schedule --kept-outputs none` here, and `--fail-step
# scope` recorded the list for a fault after the schedule step's write here).
base_pr_fault="changelog-fragments changes ci-ok daemon-go lint plugin-pack pr-title priority-conflicts private-names-port sessions-script step-models-chain test text-checks tooling-checks typecheck "
base_pr_fault_fb="changelog-fragments changes ci-ok daemon-go lint plugin-pack pr-title priority-conflicts private-names-port sessions-script step-models-chain test text-checks tool-fallback tool-fallback-arm tooling-checks typecheck "
base_review_fault="changes ci-ok daemon-go lint plugin-pack pr-title priority-conflicts private-names-port sessions-script step-models-chain test text-checks tooling-checks typecheck "
base_review_fault_fb="changes ci-ok daemon-go lint plugin-pack pr-title priority-conflicts private-names-port sessions-script step-models-chain test text-checks tool-fallback tool-fallback-arm tooling-checks typecheck "
base_mg_fault="cancel-started changes ci-ok daemon-go lint plugin-pack pr-title priority-conflicts private-names private-names-port sessions-script step-models-chain test text-checks tooling-checks typecheck "
base_mg_fault_fb="cancel-started changes ci-ok daemon-go lint plugin-pack pr-title priority-conflicts private-names private-names-port sessions-script step-models-chain test text-checks tool-fallback tool-fallback-arm tooling-checks typecheck "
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
ciok_name="\${{ github.event_name == 'workflow_dispatch' && (inputs.formal-models-deep || needs.changes.outputs.ref_is_main != 'true') && 'ci-ok (dispatch)' || 'ci-ok' }}"
check "ci.yaml names its verdict by formal-models-deep and ref_is_main" "$(is "$(yq '.jobs["ci-ok"].name' "$ci")" "$ciok_name")"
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
check "request of lint: both go_notices steps run and none is skipped" \
  "$(is "$(grep -cF 'Check the legion release'\''s version paths cover every package the binary links=true' <<<"$lint_req")|$(grep -cF 'Check every Go release archive'\''s third-party notices can be written and the cross-built commands compile=true' <<<"$lint_req")|$(grep -c '=false$' <<<"$lint_req")" "1|1|0")"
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

echo "case: step inventory (--all-steps): every step and called job a merge group runs runs on a request, but lint's pull-request and merge-group steps and tool-fallback's merge-group base"
# The one literal exception list. Lint's pull-request and merge-group steps (lint is no held-back
# suite, and every pull-request push runs them), with the step that finds main's commit under a
# merge group for lint's two merge-group steps. And tool-fallback's step that finds main's commit
# under a merge group: a request has no merge group, so its negative control installs from the
# request's own head, github.sha, as every dispatch did before that step (tool-fallback is no
# held-back suite either).
step_exceptions=(
  "lint/lint/Check the daemon API contract: no numbered entry is added or renumbered, an entry and its fixture stay, and no file commits a number; then every shell file the change adds or edits with ShellCheck at error severity"
  "lint/lint/Fetch the base commits the daemon API contract check, ShellCheck and the quality report read"
  "lint/lint/Build the quality report"
  "lint/lint/Find main's commit under this merge group"
  "tool-fallback/tool-fallback/Find main's commit under this merge group"
)
# #7284's formal-models matrix is the select step's runtime output, which --all-steps deliberately
# refuses. A copy with every combination of its four boolean step gates tests the same conditions,
# without running model selection. No job or step condition changes; every other job uses ci.yaml.
models_matrix='${{ fromJSON(needs.formal-models.outputs.models) }}'
models_entries=$(python3 - "$repo/.github/workflows/ci-job-formal-models.yaml" <<'PY'
import itertools, json, re, sys, yaml
keys = ("postgres", "lean", "bun", "fuzz")
jobs = yaml.safe_load(open(sys.argv[1]))["jobs"]
conditions = [str(holder.get("if", "")) for job in jobs.values() for holder in [job, *job.get("steps", [])]]
reads = {field for condition in conditions for field in re.findall(r"\bmatrix\.model\.([A-Za-z0-9_-]+)", condition)}
assert reads == set(keys), f"formal-models' matrix gates changed: {sorted(reads)}; update the exhaustive literal matrix"
print(json.dumps([dict(zip(keys, values)) for values in itertools.product((False, True), repeat=len(keys))]))
PY
)
models_inventory=$(copy_with "$work/models-inventory" ci-job-formal-models.yaml \
  "        model: $models_matrix" "        model: $models_entries")
step_inv_unexpected=""
step_inv_count=0
while IFS=$'\t' read -r jid closure; do
  case $jid in private-names | changelog-fragments | dispatch-references | dispatch-browser-pr | worker-image | pr-title) continue ;; esac
  step_inv_count=$((step_inv_count + 1))
  inventory_workflow=$ci
  [ "$jid" != formal-models ] || inventory_workflow=$models_inventory
  diff_out=$(all_steps_diff "$self_model" "$inventory_workflow" "$jid" 2>"$work/all-steps.err") || {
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
if broken=$(copy_with "$work/models-inventory-event-gate" ci-job-formal-models.yaml \
  "        model: $models_matrix" "        model: $models_entries" \
  "      - name: Run the formal models" \
  $'      - name: Run the formal models\n        if: github.event_name != \'workflow_dispatch\''); then
  check "negative: an event gate on the model run fails the formal-models step inventory" \
    "$(contains "$(all_steps_diff "$self_model" "$broken" formal-models)" '/Run the formal models$')"
else
  check "copy_with added a formal-models event gate on the literal-matrix copy" false
fi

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

echo "case: the worker-image job does not run on a merge group's second attempt"
# A re-run attempt hands the job changes' outputs again, so the job's run_attempt term alone holds
# it back there; the first attempt above runs it.
check "a second attempt of a merge group whose change reaches the build skips it" \
  "$(is "$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" --event merge_group --verdicts false \
    --verdict worker_image=true --run-attempt 2 --job-if worker-image)" runs=false)"


echo "case: a request on a branch never runs worker-image"
# A dispatch of a branch names one job (ci-scope.sh refuses one that names none), and a request of
# worker-image is refused by name, since its if: admits no workflow_dispatch, so the job's if:
# skips it on a request of any other job.
check "a request of text-checks on a branch whose change reaches the build skips worker-image" \
  "$(is "$("$script_dir/ci_router_outputs.py" "$ci" --filters "$filters" --event workflow_dispatch --ref refs/heads/feature \
    --input job=text-checks --verdicts false --verdict worker_image=true --job-if worker-image)" runs=false)"

summary "ci.yaml's router outputs, jobs, run-name, concurrency, statement step, filter generation, step limits, step gates and the worker-image job"
