#!/usr/bin/env bash
# Tests for `ci-ok.sh`: ci-ok passes only when every job the always-run list names succeeded,
# every job `changes` selected succeeded, and every job it did not select succeeded or was
# skipped; on a request, only when the request was not refused, `changes` and every requested job
# ci-ok needs succeeded, and every other job was skipped.
#
# Every input of ci-ok.sh but the one GitHub read below comes from its environment, so each case
# hands it the NEEDS ci.yaml's ci-ok job builds with `toJSON(needs)`, which ci-ok-report.sh builds
# for its early post too, and the SELECTED_BY, PULL_REQUEST_ONLY, MERGE_GROUP_ONLY, REQUEST_ONLY
# and ALWAYS_RUN ci-ok-classes.sh reads off ci.yaml's jobs, shrunk to five selected jobs:
# typecheck, envoy-client and docs, each selected by its own output, worker-image, which also runs
# only on a merge group, as ci.yaml's does, and dispatch-browser-pr, in the shape of a job that also
# runs only on a pull request. The always-run list is ci.yaml's own `changes` and lint, and a third job,
# smoke-gate, for the cases that prove the list is read rather than hard-coded. Some cases pass
# another event than pull_request, which is what PULL_REQUEST_ONLY and MERGE_GROUP_ONLY turn on;
# the script takes the event as a string and knows no workflow's
# triggers. docs also stands for one of the slow suites, whose output every pull-request push
# holds false whatever the paths filter answered: some cases hand the run the filter's own
# verdicts beside the outputs (with_verdicts below) and hold the report to telling that skip from
# a filter miss, and to naming such a job as not run at this head, with the request that runs it,
# in its log and its job summary, only where the pull request held it back. The request cases
# judge a dispatch over the real ci.yaml's classes and the jobs its ci-ok job needs, and each of
# their rows has a control: a copy of ci-ok.sh with one text changed, which the case fails. The R1
# cases at the end judge the real ci.yaml's request-only jobs (REQUEST_ONLY), dispatch-browser-pr
# among them, on every kind of run.
#
# A job that ends `failure` is asked about: ci-ok.sh reads this run's jobs, their annotations and
# their logs to tell a job whose runner was lost from one the change broke (runner-shutdown.sh),
# so each case runs with a stand-in `gh` first on PATH, which answers those reads from files the
# case writes. The cases of a lost runner's three forms serve jobs as GitHub recorded them, from
# tests/ci/ci-ok-replace: job 143030674554 (form 2), job 140956701409 (form 3,
# whose log answered 404) and job 131016374047 (a job whose steps were allowed to fail). Each
# change a case makes to one of them is named there as a stated mutation; no fixture file is
# edited.
#
# On a merge-group run, ci.yaml's ci-ok job reads where each replaced job stands from two files
# ci-ok-replace.sh's last `wait` leaves under RUNNER_TEMP: REPLACEMENTS, its `verdict` lines, and
# REPLACED_CHANGES, the replaced `changes`' result and outputs. Every run of ci-ok.sh here gets a
# RUNNER_TEMP of this harness's own, never the RUNNER_TEMP of the job running it (harnesses run
# side by side there), and the two files exist only for the one run a case writes them for: each
# run removes them, so every other case is judged with neither file, as a run with no replacement
# is. Most replacement cases write the lines ci-ok-replace.sh writes for each state of
# .github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states; the unknown-base cases run the real
# producer.
# Each asserts whether ci-ok.sh passes, the result it prints for the job, and its error.
#
# Run from anywhere: .github/scripts/ci-ok.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The stand-in GitHub, which answers runner-shutdown.sh's three reads as gh prints them and logs
# each call: this run's jobs (`jobs`, one JSON array of job objects, each printed as `--jq
# '.jobs[]'` prints it), the annotations of a job's check run (`annotations.<id>`, an array as
# GitHub answers it, each printed as `--jq '.[]'` prints it; with no file, none), and a job's log
# (`log.<id>`; else `log.<id>.answer`, the HTTP answer GitHub gave in place of a log, as job
# 140956701409's 404 is stored, which gh prints as `gh: HTTP <status>`; else a 404). A missing
# jobs file is the route refusing the read, and so is a `log.<id>.refused` for that log.
# The reads of a run and its jobs (`repos/<o>/<r>/actions/runs/...`) that a skip run's verdict
# makes of the run same_head_run names go to testdata/ci-replacement/gh, which serves them from
# $work/same-head (run-<id>.json, jobs-<id>.json, or a .refused file for a read refused at every
# attempt; its header gives the layout).
fixtures="$script_dir/../../tests/ci/ci-ok-replace"
mkdir "$work/bin"
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
set -euo pipefail
echo "\$*" >> "$work/calls"
id=
for arg in "\$@"; do
  case \$arg in
    *"/check-runs/"*"/annotations"*) id=\${arg#*/check-runs/} id=\${id%%/*} ;;
    *"/actions/jobs/"*"/logs") id=\${arg#*/actions/jobs/} id=\${id%%/*} ;;
  esac
done
case "\$*" in
  *"repos/o/r/actions/runs/41/jobs?filter=latest&per_page=30"*)
    if [ ! -e "$work/jobs" ]; then echo "gh: Server Error (HTTP 502)" >&2; exit 1; fi
    jq -c '.[]' "$work/jobs" ;;
  *"repos/o/r/check-runs/"*"/annotations"*)
    if [ -e "$work/annotations.\$id" ]; then jq -r "\${!#}" "$work/annotations.\$id"; fi ;;
  *"repos/o/r/actions/jobs/"*"/logs"*)
    case " \$* " in
      *" --allow-escape-sequences "*) ;;
      *) echo "the response contains terminal escape sequences; pass --allow-escape-sequences to output it anyway" >&2; exit 1 ;;
    esac
    if [ -e "$work/log.\$id.refused" ]; then echo "gh: Server Error (HTTP 502)" >&2; exit 1; fi
    if [ -e "$work/log.\$id" ]; then cat "$work/log.\$id"; exit 0; fi
    if [ -e "$work/log.\$id.answer" ]; then
      echo "gh: HTTP \$(sed -n '1s|^HTTP/[0-9.]* \([0-9]*\).*|\1|p' "$work/log.\$id.answer")" >&2
      exit 1
    fi
    echo "gh: Not Found (HTTP 404)" >&2
    exit 1 ;;
  *"/actions/runs/"*)
    CI_RUNS_GH_PULL_REQUEST_RUNS="$work/same-head" CI_RUNS_GH_STATE="$work/same-head-state" \
      exec "$script_dir/testdata/ci-replacement/gh" "\$@" ;;
  *) echo "unexpected gh \$*" >&2; exit 2 ;;
esac
GH
chmod +x "$work/bin/gh"

# calls <pattern>: how many of the GitHub calls since the last jobs_list or fixture_job carried
# the pattern.
calls() {
  if [ ! -e "$work/calls" ]; then echo 0; return; fi
  grep -c -F -- "$1" "$work/calls" || true
}

# step <number> <name> <conclusion> <start> <end>: one step object of a job's record, run from
# 10:00:<start> to 10:00:<end>.
step() {
  jq -nc --argjson number "$1" --arg name "$2" --arg conclusion "$3" --arg start "$4" --arg end "$5" \
    '{number: $number, name: $name, status: "completed", conclusion: $conclusion,
      started_at: "2026-12-04T10:00:\($start)Z", completed_at: "2026-12-04T10:00:\($end)Z"}'
}

# jobs_list <job>[=<conclusion>]...: this run's jobs as the jobs route lists them, the n-th given
# id n, each completed at its conclusion (`failure` unless one is given) with its step "Run the
# tests" at that conclusion. It clears every job's annotations and log, so a job that failed is
# read as a failure until a case gives it the record of a lost runner.
jobs_list() {
  local spec name conclusion n=0
  rm -f "$work/calls" "$work"/annotations.* "$work"/log.*
  for spec in "$@"; do
    name=${spec%%=*}
    conclusion=${spec#*=}
    [ "$conclusion" != "$spec" ] || conclusion=failure
    jq -nc --argjson id "$n" --arg name "$name" --arg conclusion "$conclusion" \
      --argjson steps "[$(step 1 'Set up job' success 00 01),$(step 2 'Run the tests' "$conclusion" 01 05),$(step 3 'Complete job' success 08 09)]" \
      '{id: $id, run_id: 41, name: $name, status: "completed", conclusion: $conclusion,
        started_at: "2026-12-04T10:00:00Z", completed_at: "2026-12-04T10:00:09Z", steps: $steps}'
    n=$((n + 1))
  done | jq -s . > "$work/jobs"
}

# id_of <job>: that job's id in this run's jobs.
id_of() { jq -r --arg name "$1" '.[] | select(.name == $name) | .id' "$work/jobs"; }

# steps_of <job> <steps>: gives that job of this run's jobs the steps given, a JSON array.
steps_of() {
  jq --arg name "$1" --argjson steps "$2" 'map(if .name == $name then .steps = $steps else . end)' \
    "$work/jobs" > "$work/jobs.next"
  mv "$work/jobs.next" "$work/jobs"
}

# annotations <job> <message>...: the failure annotations GitHub filed on that job's check run.
annotations() {
  local job=$1
  shift
  printf '%s\n' "$@" | jq -R '{annotation_level: "failure", message: .}' | jq -s . \
    > "$work/annotations.$(id_of "$job")"
}

# Form 1's two lines, as the runner writes them in the log and GitHub files them as annotations.
shutdown_lines=('The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.'
  'Process completed with exit code 143.')

# shutdown_log <job>: that job's log, in the line shape of job 145045733165's: its step "Run the
# tests", from its `##[group]Run` line, ends with form 1's two lines inside that step's seconds,
# as the runner writes them when the shutdown ends the step's shell.
shutdown_log() {
  cat > "$work/log.$(id_of "$1")" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run bun test
2026-12-04T10:00:01.0100500Z bun test
2026-12-04T10:00:01.0101000Z shell: /usr/bin/bash -e {0}
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:03.0000000Z (pass) the first case
2026-12-04T10:00:04.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:04.6007000Z ##[error]${shutdown_lines[1]}
2026-12-04T10:00:08.0200000Z Cleaning up orphan processes
LOG
}

# fixture_job <job id> [<jq program>]: this run's jobs as the one job captured under that id in
# tests/ci/ci-ok-replace, changed by the program where a case gives one (each case names its
# change as a stated mutation), with that job's captured annotations and its captured log or log
# answer.
fixture_job() {
  rm -f "$work/calls" "$work"/annotations.* "$work"/log.*
  jq -c "${2:-.}" "$fixtures/job-$1.json" | jq -s . > "$work/jobs"
  cp "$fixtures/annotations-$1.json" "$work/annotations.$1"
  if [ -e "$fixtures/job-$1.log" ]; then cp "$fixtures/job-$1.log" "$work/log.$1"; fi
  if [ -e "$fixtures/job-$1.log.answer" ]; then cp "$fixtures/job-$1.log.answer" "$work/log.$1.answer"; fi
}

# Every case up to the runner's shutdown runs over jobs whose record shows no lost runner, so a
# failure is a failure.
jobs_list changes lint typecheck envoy-client worker-image docs smoke-gate contracts

selected_by='{"typecheck": "typecheck", "envoy-client": "envoy_client", "worker-image": "worker_image", "docs": "docs", "dispatch-browser-pr": "dispatch_browser_pr"}'
pull_request_only='["dispatch-browser-pr"]'
merge_group_only='["worker-image"]'
# No job of this shrunk list starts only on a request; the R1 cases read the real ci.yaml's.
request_only='{}'
always_run='["changes", "lint"]'
# The same list with a third always-run job, which ci-ok.sh must judge as it judges lint.
three_always='["changes", "lint", "smoke-gate"]'

# needs <changes result> <changes outputs> <lint result> [<job>=<result>]...: the NEEDS
# ci-ok-report.sh hands ci-ok.sh, every other job with no outputs. A case that names no result for
# dispatch-browser-pr leaves it skipped, as a run whose output for it is false leaves it.
needs() {
  local changes=$1 outputs=$2 lint=$3 pair doc
  shift 3
  doc=$(jq -n --arg c "$changes" --argjson o "$outputs" --arg l "$lint" \
    '{changes: {result: $c, outputs: $o}, lint: {result: $l, outputs: {}}}')
  for pair in "$@"; do
    doc=$(jq --arg j "${pair%%=*}" --arg r "${pair#*=}" '.[$j] = {result: $r, outputs: {}}' <<<"$doc")
  done
  jq 'if has("dispatch-browser-pr") then . else .["dispatch-browser-pr"] = {result: "skipped", outputs: {}} end' <<<"$doc"
}

selects='{"typecheck": "true", "envoy_client": "false", "worker_image": "true", "docs": "false", "dispatch_browser_pr": "false"}'
# The same with docs selected too.
selects_docs='{"typecheck": "true", "envoy_client": "false", "worker_image": "true", "docs": "true", "dispatch_browser_pr": "false"}'
# The same outputs read on another event, docs and worker-image unselected: ci-ok.sh takes EVENT
# as given.
push_selects='{"typecheck": "true", "envoy_client": "false", "worker_image": "false", "docs": "false", "dispatch_browser_pr": "false"}'
# The pull-request-only job's output true, and worker-image's false.
browser_pr_selects='{"typecheck": "true", "envoy_client": "false", "worker_image": "false", "docs": "false", "dispatch_browser_pr": "true"}'
# The NEEDS of a pull request whose typecheck failed, every other job at the conclusion it has
# where the case gives typecheck a record.
failed_typecheck=$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)
# kept_a_failure [<record>]: the checks that ci-ok read typecheck as a failure of its own and not
# as a runner shutdown, each description ending with the record where a case reads two.
kept_a_failure() {
  check "keeps it a failure${1:+ $1}" \
    "$(contains "$out" '^typecheck: failure (selected: needs.changes.outputs.typecheck is true)$')"
  check "says nothing of a runner shutdown${1:+ $1}" "$(is "$(contains "$out" 'runner shutdown')" false)"
}

# `changes` publishes the paths filter's own verdict for every filter beside its outputs
# (ci.yaml's changes job, filter_verdicts), as the JSON text toJSON() gives. The slow
# suites' outputs carry a hold term in front of that verdict, so on every pull-request push the
# output is false whatever the filter said; docs stands for one of them below.
with_verdicts() { # with_verdicts <outputs> <the filter's own verdicts>
  jq -nc --argjson outputs "$1" --argjson verdicts "$2" '$outputs + {filter_verdicts: ($verdicts | tojson)}'
}
# The filter said yes and the output is false: only the hold term can have done that.
gated_selects=$(with_verdicts "$selects" \
  '{"typecheck": "true", "envoy_client": "false", "worker_image": "true", "docs": "true"}')
# The filter said no, so the hold term decided nothing and the output would be false without it too.
unmatched_selects=$(with_verdicts "$selects" \
  '{"typecheck": "true", "envoy_client": "false", "worker_image": "true", "docs": "false"}')

# The script each case runs: ci-ok.sh beside this file, or a control's copy of it (ci_ok_copy).
ci_ok=$script_dir/ci-ok.sh

# run_ci_ok <needs> [<event>] [<always run>]: sets out, status and step_summary. The event
# defaults to pull_request and the always-run list to ci.yaml's own two jobs. MERGE_GROUP_ONLY is
# $merge_group_only, and is left out of the environment while merge_group_only is unset. The
# GitHub half of the environment is the ci-ok job's own, pointed at the stand-in above: the run
# whose jobs are read, and gh-read.sh's retry delay turned off. GITHUB_STEP_SUMMARY
# is a fresh file of each case, never the summary of the job running this harness, and
# step_summary is what ci-ok.sh wrote to it. RUNNER_TEMP is this harness's own; the replacement
# files a case wrote there for this run are removed after it.
run_ci_ok() {
  local merge_group=()
  [ -z "${merge_group_only+set}" ] || merge_group=("MERGE_GROUP_ONLY=$merge_group_only")
  : > "$work/step-summary"
  set +e
  out=$(env PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
    GH_RETRY_SECONDS=0 NEEDS="$1" EVENT="${2:-pull_request}" SELECTED_BY="$selected_by" \
    PULL_REQUEST_ONLY="$pull_request_only" "${merge_group[@]}" REQUEST_ONLY="$request_only" \
    ALWAYS_RUN="${3:-$always_run}" RUNNER_TEMP="$work/runner-temp" GITHUB_STEP_SUMMARY="$work/step-summary" \
    "$ci_ok" 2>&1)
  status=$?
  set -e
  step_summary=$(cat "$work/step-summary")
  rm -rf "$work/runner-temp/ci-ok-replace"
}

# replacements <line>...: REPLACEMENTS for the next run of ci-ok.sh, where ci-ok-replace.sh's last
# `wait` leaves them, one `verdict` line each, its fields given separated by `|` in place of the
# tab.
replacements() {
  mkdir -p "$work/runner-temp/ci-ok-replace"
  printf '%s\n' "$@" | tr '|' '\t' > "$work/runner-temp/ci-ok-replace/replacements"
}

# replaced_changes <result> <outputs>: REPLACED_CHANGES for the next run of ci-ok.sh, the result
# and outputs of the replacement's `changes` as that `wait` writes them.
replaced_changes() {
  mkdir -p "$work/runner-temp/ci-ok-replace"
  jq -n --arg result "$1" --argjson outputs "$2" '{result: $result, outputs: $outputs}' \
    > "$work/runner-temp/ci-ok-replace/replaced-changes.json"
}

# errors_of: the jobs the ::error:: lines of the last run name first, one per line, sorted.
errors_of() { sed -n 's/^::error::\([^ ]*\) .*/\1/p' <<<"$out" | sort -u; }

echo "case: a job changes selected ended skipped"
run_ci_ok "$(needs success "$selects" success typecheck=skipped envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "names the job, its result and why" \
  "$(contains "$out" "^::error::typecheck ended skipped, but changes selected it (needs.changes.outputs.typecheck is true)")"
check "says what the skip means" \
  "$(contains "$out" "a selected job must succeed, and a skip here means the job's if: did not admit the run although changes chose it, a disagreement between the two the author must fix\$")"
check "prints its selection" "$(contains "$out" '^typecheck: skipped (selected: needs.changes.outputs.typecheck is true)$')"

echo "case: every selected job succeeded and the unselected ones were skipped"
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes" "$(is "$status" 0)"
check "prints every job's result" "$(contains "$out" '^changes: success$')"
check "and lint's" "$(contains "$out" '^lint: success$')"
check "and the selected job's selection" "$(contains "$out" '^typecheck: success (selected: needs.changes.outputs.typecheck is true)$')"
check "and the unselected job's" \
  "$(contains "$out" '^envoy-client: skipped (not selected: needs.changes.outputs.envoy_client is false)$')"
check "says why it passed" "$(contains "$out" 'changes and lint succeeded, every job changes selected succeeded')"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"

echo "case: a job changes did not select, skipped, beside a selected one that succeeded"
run_ci_ok "$(needs success '{"typecheck": "true", "envoy_client": "false", "worker_image": "false", "docs": "false"}' success \
  typecheck=success envoy-client=skipped worker-image=skipped docs=skipped)"
check "passes" "$(is "$status" 0)"
check "prints worker-image unselected" \
  "$(contains "$out" '^worker-image: skipped (not selected: needs.changes.outputs.worker_image is false)$')"

echo "case: a selected job was cancelled"
# A selected job reads `cancelled` when its own `timeout-minutes` cut it off, when the run was
# cancelled, or when a force-cancel ended it: none of the three is its filter's doing, so the
# error sends the author to the job's log and its limit rather than to its `if:`.
run_ci_ok "$(needs success "$selects" success typecheck=cancelled envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "names it" "$(contains "$out" '^::error::typecheck ended cancelled, but changes selected it')"
check "says it was cut off, and where to look" \
  "$(contains "$out" "a cancellation here is the job cut off rather than filtered out — its own timeout-minutes, a cancelled run or a force-cancel — so the job's log and its timeout-minutes say which, not its filter\$")"
check "does not call it a disagreement between the filter and the if:" \
  "$(is "$(contains "$out" 'did not admit the run although changes chose it')" false)"

echo "case: an unselected job failed"
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=failure worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "names it" "$(contains "$out" '^::error::envoy-client ended failure; a job changes did not select must succeed or be skipped')"

echo "case: dispatch-browser-pr's output is true on a push, where its if: admits only pull_request"
run_ci_ok "$(needs success "$browser_pr_selects" success typecheck=success envoy-client=skipped worker-image=skipped \
  docs=skipped dispatch-browser-pr=skipped)" push
check "passes" "$(is "$status" 0)"
check "prints why it is not selected" \
  "$(contains "$out" '^dispatch-browser-pr: skipped (not selected: it runs only on pull_request, and this run is push)$')"

echo "case: dispatch-browser-pr's output is true on a pull request, and it was skipped"
run_ci_ok "$(needs success "$browser_pr_selects" success typecheck=success envoy-client=skipped worker-image=skipped \
  docs=skipped dispatch-browser-pr=skipped)"
check "fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$out" "^::error::dispatch-browser-pr ended skipped, but changes selected it (needs.changes.outputs.dispatch_browser_pr is true on a pull_request)")"

# worker-image's if: admits only a merge group's first attempt, so on every other run of ci.yaml it
# is skipped though its output is true there: the daily run and a dispatch of main set every output
# true, and a pull request, an approval's run and a dispatch of a branch set it to the filter's
# verdict.
echo "case: worker-image's output is true on a run that is no merge group, where its if: admits only merge_group"
for event in pull_request pull_request_review schedule workflow_dispatch; do
  run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=skipped docs=skipped)" "$event"
  check "$event: passes" "$(is "$status" 0)"
  check "$event: prints why it is not selected" \
    "$(contains "$out" "^worker-image: skipped (not selected: it runs only on merge_group, and this run is $event)\$")"
  check "$event: reports no error" "$(is "$(contains "$out" '::error::')" false)"
done

echo "case: worker-image's output is true on a merge group, so changes selected it"
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)" merge_group
check "success passes" "$(is "$status" 0)"
check "  and prints it selected" \
  "$(contains "$out" '^worker-image: success (selected: needs.changes.outputs.worker_image is true')"
for result in skipped failure; do
  run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped "worker-image=$result" docs=skipped)" merge_group
  check "$result fails" "$(is "$status" 1)"
  check "  naming worker-image as a job changes selected" \
    "$(contains "$out" "^::error::worker-image ended $result, but changes selected it (needs.changes.outputs.worker_image is true")"
done

echo "case: MERGE_GROUP_ONLY missing, or naming a job SELECTED_BY does not, is refused"
# Over a run every job of which passes otherwise, so the refusal is the one thing that fails it.
saved_merge_group_only=$merge_group_only
unset merge_group_only
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "missing: fails" "$(is "$status" 1)"
check "  naming the missing input" "$(contains "$out" '^::error::ci-ok.sh needs MERGE_GROUP_ONLY in its environment$')"
merge_group_only='["worker-image", "no-such-job"]'
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "naming a job SELECTED_BY does not: fails" "$(is "$status" 1)"
check "  naming the input whose job SELECTED_BY does not map" \
  "$(contains "$out" '^::error::MERGE_GROUP_ONLY is not a JSON array of jobs SELECTED_BY names: ')"
merge_group_only=$saved_merge_group_only
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "the same run with the fixture's MERGE_GROUP_ONLY passes (control)" "$(is "$status" 0)"

echo "case: changes' docs output is false and docs was skipped, on an event that is not a pull request"
run_ci_ok "$(needs success "$push_selects" success typecheck=success envoy-client=skipped worker-image=skipped docs=skipped)" push
check "passes" "$(is "$status" 0)"
check "prints why it is not selected" \
  "$(contains "$out" '^docs: skipped (not selected: needs.changes.outputs.docs is false)$')"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"

echo "case: docs' output is true on a pull request, and it was skipped"
run_ci_ok "$(needs success "$selects_docs" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$out" "^::error::docs ended skipped, but changes selected it (needs.changes.outputs.docs is true)")"

echo "case: docs' output is true on a merge group, and it was skipped"
run_ci_ok "$(needs success "$selects_docs" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)" merge_group
check "fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$out" "^::error::docs ended skipped, but changes selected it (needs.changes.outputs.docs is true)")"

echo "case: docs' paths matched on a pull request, so changes held it back"
run_ci_ok "$(needs success "$gated_selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes, as it does for any job changes did not select" "$(is "$status" 0)"
check "says the pull request held it back, not the filter" \
  "$(contains "$out" "^docs: skipped (not selected: selected by paths, held back on a pull request: the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection)\$")"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"
# The line above sits among the jobs that ran, in the same `<job>: <result>` shape, and the pass
# line after it says every job changes selected succeeded: read together they let a green ci-ok
# stand for a docs that never ran. So the verdict names docs once more, after the pass line and
# in a shape of its own, and the job summary sets it apart from the jobs that ran and passed.
# Match each whole line: a prefix alone misses a lost merge-queue explanation or the request that
# runs it, even when it still names the right job.
not_run_docs="not run at this head: docs (selected by paths, held back on a pull request; the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection, and \`gh workflow run ci.yaml --ref <branch> -f job=docs -f pull-request=<n> -f head-sha=<sha> -f issue=<key> -f check=<id>\` runs it here only for a check that names it)"
check "names docs after the pass line as not run at this head" \
  "$(contains "$(sed -n '/^changes and lint succeeded/,$p' <<<"$out")" "^$not_run_docs\$")"
check "the job summary names docs as not run at this head" \
  "$(contains "$step_summary" "^- $not_run_docs\$")"
check "the job summary lists the jobs that ran and passed apart from it" \
  "$(contains "$step_summary" '^\*\*Ran and passed at this head:\*\* changes, lint, typecheck, worker-image$')"
check "the job summary's headline says the verdict passed" "$(contains "$step_summary" '^### ci-ok: success, ')"
check "one notice annotation names docs as not run, for the pull request's page" \
  "$(contains "$out" "^::notice title=ci-ok did not run every job this head's paths selected::$not_run_docs\$")"

echo "case: docs held back beside a selected job that failed"
# A red ci-ok sends its reader to the failure, and the not-run line still says docs did not run,
# so a re-run that turns the failure green leaves nobody thinking docs passed with it.
run_ci_ok "$(needs success "$gated_selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "still names docs as not run at this head" "$(contains "$out" "^$not_run_docs\$")"
check "and so does the job summary" "$(contains "$step_summary" "^- $not_run_docs\$")"
check "which leaves the failed job out of the jobs that ran and passed" \
  "$(contains "$step_summary" '^\*\*Ran and passed at this head:\*\* changes, lint, worker-image$')"
check "the job summary's headline says the verdict failed" "$(contains "$step_summary" '^### ci-ok: failure, ')"
check "and so does the notice" "$(contains "$out" "^::notice title=ci-ok did not run every job this head's paths selected::$not_run_docs\$")"

echo "case: the not-run line names the request of each held-back job by its job id"
# A request names a job id, which is not its changes output: envoy-client's output is
# envoy_client, so the line must say job=envoy-client, never an id that is no job.
envoy_gated=$(with_verdicts "$selects" \
  '{"typecheck": "true", "envoy_client": "true", "worker_image": "true", "docs": "false"}')
run_ci_ok "$(needs success "$envoy_gated" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes" "$(is "$status" 0)"
check "names envoy-client's own request" \
  "$(contains "$out" "^not run at this head: envoy-client (selected by paths, held back on a pull request; the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection, and \`gh workflow run ci.yaml --ref <branch> -f job=envoy-client -f pull-request=<n> -f head-sha=<sha> -f issue=<key> -f check=<id>\` runs it here only for a check that names it)\$")"
check "and no request of its output's name" "$(is "$(contains "$out" 'job=envoy_client')" false)"
# The line is what an author reads on a green ci-ok: it says where the suite runs and the request
# that runs it here. No label turns a suite on any more, so it names none, neither a lane label nor
# the label that once ran every slow suite.
check "and names no lane label" "$(is "$(contains "$out" 'lane:')" false)"
check "and no full-ci" "$(is "$(contains "$out" 'full-ci')" false)"
check "and names docs, whose filter said no, nowhere as not run" \
  "$(is "$(contains "$out" 'not run at this head: docs')" false)"

echo "case: two held-back jobs share one notice, joined by the workflow command's newline"
# One annotation for all of them (ci-ok.sh's notice): its data is each not-run line joined by %0A,
# with no %0A after the last. A version that wrote one notice per job, or kept the trailing %0A,
# fails here.
both_gated=$(with_verdicts "$selects" \
  '{"typecheck": "true", "envoy_client": "true", "worker_image": "true", "docs": "true"}')
run_ci_ok "$(needs success "$both_gated" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes" "$(is "$status" 0)"
check "writes exactly one notice" "$(is "$(grep -c '^::notice' <<<"$out")" 1)"
not_run_envoy="not run at this head: envoy-client (selected by paths, held back on a pull request; the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection, and \`gh workflow run ci.yaml --ref <branch> -f job=envoy-client -f pull-request=<n> -f head-sha=<sha> -f issue=<key> -f check=<id>\` runs it here only for a check that names it)"
check "whose data is the two not-run lines joined by %0A, in NEEDS order" \
  "$(is "$(grep '^::notice' <<<"$out")" "::notice title=ci-ok did not run every job this head's paths selected::$not_run_envoy%0A$not_run_docs")"

echo "case: docs' paths did not match on a pull request, so nothing held it back"
run_ci_ok "$(needs success "$unmatched_selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes" "$(is "$status" 0)"
check "keeps today's wording" \
  "$(contains "$out" '^docs: skipped (not selected: needs.changes.outputs.docs is false)$')"
check "says nothing about a pull request holding it back" "$(is "$(contains "$out" 'held back on a pull request')" false)"
check "names no job as not run at this head" "$(is "$(contains "$out" 'not run at this head')" false)"
check "writes no job summary" "$(is "$step_summary" "")"
check "and writes no notice" "$(is "$(contains "$out" '^::notice')" false)"

echo "case: docs' paths matched and its output is true, so docs ran"
ran_selects=$(with_verdicts "$selects_docs" \
  '{"typecheck": "true", "envoy_client": "false", "worker_image": "true", "docs": "true"}')
run_ci_ok "$(needs success "$ran_selects" success typecheck=success envoy-client=skipped worker-image=success docs=success)"
check "passes" "$(is "$status" 0)"
check "prints docs as selected" "$(contains "$out" '^docs: success (selected: needs.changes.outputs.docs is true)$')"
check "names no job as not run at this head" "$(is "$(contains "$out" 'not run at this head')" false)"
check "writes no job summary" "$(is "$step_summary" "")"
check "and writes no notice" "$(is "$(contains "$out" '^::notice')" false)"

echo "case: a merge-group run names no job as not run, since the hold term of those outputs is true there"
run_ci_ok "$(needs success "$gated_selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)" merge_group
check "passes" "$(is "$status" 0)"
check "keeps today's wording" \
  "$(contains "$out" '^docs: skipped (not selected: needs.changes.outputs.docs is false)$')"
check "says nothing about a pull request holding it back" "$(is "$(contains "$out" 'held back on a pull request')" false)"
check "names no job as not run at this head" "$(is "$(contains "$out" 'not run at this head')" false)"
check "writes no job summary" "$(is "$step_summary" "")"
check "and writes no notice" "$(is "$(contains "$out" '^::notice')" false)"

echo "case: changes failed"
run_ci_ok "$(needs failure '{}' success typecheck=success envoy-client=skipped worker-image=skipped docs=skipped)"
check "fails" "$(is "$status" 1)"
check "names it and why" "$(contains "$out" '^::error::changes ended failure; it selects the jobs from this head')"
check "prints the jobs it could not select" "$(contains "$out" '^envoy-client: skipped (not selected: needs.changes.outputs.envoy_client is unset)$')"

echo "case: lint was skipped"
run_ci_ok "$(needs success "$selects" skipped typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "names it and why" "$(contains "$out" '^::error::lint ended skipped; lint runs on every change')"

echo "case: a job SELECTED_BY does not name"
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped \
  contracts=skipped)"
check "fails" "$(is "$status" 1)"
check "names it, its result and why" "$(contains "$out" '^::error::contracts ended skipped, and ci-ok does not know what selects it')"
check "names the three classes it could join" \
  "$(contains "$out" "gate its if: on exactly one output of changes, leave every output of changes out of its if: when it runs on every change, or name it in CI_OK_EXEMPT when it is outside ci-ok's accounting\$")"

echo "case: a job SELECTED_BY maps is absent from NEEDS"
run_ci_ok "$(needs success "$selects" success typecheck=success worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "names it as absent" "$(contains "$out" '^::error::envoy-client is absent from NEEDS')"
check "prints it" "$(contains "$out" '^envoy-client: absent ')"

echo "case: a job changes selected failed"
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails, so the ci-ok job's own check run carries the failure" "$(is "$status" 1)"
check "names the job, its result and why" \
  "$(contains "$out" '^::error::typecheck ended failure, but changes selected it (needs.changes.outputs.typecheck is true)')"
check "prints every other job's result" \
  "$(contains "$out" '^envoy-client: skipped (not selected: needs.changes.outputs.envoy_client is false)$')"
check "says the job failed" \
  "$(contains "$out" 'a selected job must succeed, and this one failed: its log says what broke$')"

echo "case: a job the always-run list names succeeded"
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped \
  smoke-gate=success)" pull_request "$three_always"
check "passes" "$(is "$status" 0)"
check "prints its result with no selection" "$(contains "$out" '^smoke-gate: success$')"
check "names it in the pass line" \
  "$(contains "$out" '^changes, lint and smoke-gate succeeded, every job changes selected succeeded')"

echo "case: a job the always-run list names was skipped"
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped \
  smoke-gate=skipped)" pull_request "$three_always"
check "fails" "$(is "$status" 1)"
check "names it and why, as it does lint" \
  "$(contains "$out" '^::error::smoke-gate ended skipped; smoke-gate runs on every change, so ci-ok passes only when it succeeded$')"

echo "case: a job the always-run list names is absent from NEEDS"
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)" \
  pull_request "$three_always"
check "fails" "$(is "$status" 1)"
check "prints it absent" "$(contains "$out" '^smoke-gate: absent$')"
check "names it and why" \
  "$(contains "$out" '^::error::smoke-gate ended absent; smoke-gate runs on every change')"

echo "case: a job the always-run list does not name, which ci-ok.sh judged by name before"
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped \
  smoke-gate=success)"
check "fails" "$(is "$status" 1)"
check "names it and the three classes it could join" \
  "$(contains "$out" '^::error::smoke-gate ended success, and ci-ok does not know what selects it; gate its if: on exactly one output of changes')"

# A request is judged over the real ci.yaml: the classes ci-ok-classes.sh reads off its jobs, which
# the ci-ok job hands ci-ok.sh on every run, and the jobs its ci-ok job needs, each of which
# toJSON(needs) gives a result. A job CI_OK_EXEMPT names is in neither.
real_workflow=$script_dir/../workflows/ci.yaml
real_classes=$("$script_dir/ci-ok-classes.sh" "$real_workflow")
ci_ok_needs=$(yq -o=json '.jobs["ci-ok"].needs' "$real_workflow" | jq -c .)

# dispatch_needs <changes result> <changes outputs> [<job>=<result>]...: a dispatch's NEEDS over
# the jobs the real ci-ok job needs: changes at the result and outputs given, each job given at
# its result, and every other job skipped, as a request that does not name it leaves it.
dispatch_needs() {
  local changes=$1 outputs=$2 pair doc
  shift 2
  doc=$(jq -nc --arg c "$changes" --argjson o "$outputs" --argjson jobs "$ci_ok_needs" \
    'reduce ($jobs[] | select(. != "changes")) as $j ({changes: {result: $c, outputs: $o}};
       .[$j] = {result: "skipped", outputs: {}})')
  for pair in "$@"; do
    doc=$(jq -c --arg j "${pair%%=*}" --arg r "${pair#*=}" '.[$j] = {result: $r, outputs: {}}' <<<"$doc")
  done
  echo "$doc"
}

# requested <job>...: the outputs of a changes that accepted a request of the first job, whose
# closure is the jobs given, as the scope step writes them: requested_jobs, the JSON list, and
# matched_filters=all. ci-ok.sh reads no flag on a request, so none is written here.
requested() { jq -nc '{requested_jobs: ($ARGS.positional | tojson), matched_filters: "all"}' --args "$@"; }

# run_real <needs> <event>: sets out, status and step_summary, as run_ci_ok does, for a run of that
# event judged beside the real ci.yaml's classes; run_request <needs>: the same for a
# workflow_dispatch.
run_real() {
  local saved_selected_by=$selected_by saved_pull_request_only=$pull_request_only saved_request_only=$request_only
  local saved_merge_group_only=$merge_group_only
  selected_by=$(jq -c .selected_by <<<"$real_classes")
  pull_request_only=$(jq -c .pull_request_only <<<"$real_classes")
  merge_group_only=$(jq -c .merge_group_only <<<"$real_classes")
  request_only=$(jq -c '.request_only // {}' <<<"$real_classes")
  run_ci_ok "$1" "$2" "$(jq -c .always_run <<<"$real_classes")"
  selected_by=$saved_selected_by
  pull_request_only=$saved_pull_request_only
  merge_group_only=$saved_merge_group_only
  request_only=$saved_request_only
}
run_request() { run_real "$1" workflow_dispatch; }

# ci_ok_copy <name> <file> <text> <replacement>: a copy of ci-ok.sh and the files it reads beside
# it under $work/<name>, the one named <file> (ci-ok.sh or ci-ok.jq) with <text> replaced by
# <replacement>; echoes the copy's ci-ok.sh. A <text> the file does not hold exactly once fails,
# naming the file and the text, since a control run over an unchanged copy would test ci-ok.sh as
# it is.
ci_ok_copy() {
  mkdir -p "$work/$1"
  cp "$script_dir/ci-ok.sh" "$script_dir/ci-ok.jq" "$script_dir/runner-shutdown.sh" "$script_dir/gh-read.sh" "$work/$1/"
  python3 - "$work/$1/$2" "$3" "$4" <<'PY' || return 1
import sys
path, text, replacement = sys.argv[1:]
body = open(path).read()
if body.count(text) != 1:
    sys.exit(f"ci_ok_copy: {path} holds {text!r} {body.count(text)} times, not once")
open(path, "w").write(body.replace(text, replacement))
PY
  echo "$work/$1/ci-ok.sh"
}

# control <name> <file> <text> <replacement>: points ci_ok at that copy (ci_ok_copy), so the runs
# after it are a control's until ci_ok is set back. A text the file does not hold once is a
# failed check, and ci_ok stays the real script, whose run then fails the control's checks too.
control() {
  local copy
  if copy=$(ci_ok_copy "$@"); then ci_ok=$copy; else check "ci_ok_copy found the text $1 changes" false; fi
}

# The one text of each control: a requested job's error, an error of a job the request does not
# name, and the refusal's, each written as a line of the log instead; the request's reading off
# requested_jobs, turned off or read off the event instead; and the changes row's error.
requested_error='["error", "\($job) ended \($result), but the request named it'
unrequested_error='["error", "\($job) started on a request that does not name it'
refusal_error='["error", "the request was refused: \($refusal)"]'
request_mode='| ($requested_text != "") as $request'
changes_error='| ["error", "changes ended \($result); it selects'

echo "case: an accepted request of text-checks passes when changes and text-checks succeeded and every other job skipped"
run_request "$(dispatch_needs success "$(requested text-checks)" text-checks=success)"
check "passes" "$(is "$status" 0)"
check "prints the requested job" "$(contains "$out" '^text-checks: success (requested)$')"
check "and every other job as not requested" "$(contains "$out" '^typecheck: skipped (not requested)$')"
check "says the request ran text-checks and that no other job started" \
  "$(contains "$out" '^the request of text-checks ran text-checks, and no other job started$')"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"
check "names no job as not run at this head" "$(is "$(contains "$out" 'not run at this head')" false)"

echo "case: lint skipped on a request is no failure"
# lint and priority-conflicts run on every change, so ALWAYS_RUN names them, but a request that
# does not name them skips them (the dispatch term of their if:): on a request the classes judge
# nothing.
check "the real classes hold lint and priority-conflicts to every change" \
  "$(is "$(jq -c .always_run <<<"$real_classes")" '["changes","lint","priority-conflicts"]')"
run_request "$(dispatch_needs success "$(requested text-checks)" text-checks=success)"
check "passes" "$(is "$status" 0)"
check "prints lint skipped, as a job the request does not name" "$(contains "$out" '^lint: skipped (not requested)$')"
check "and priority-conflicts" "$(contains "$out" '^priority-conflicts: skipped (not requested)$')"

echo "case: control, a copy of ci-ok.sh that reads no request fails that request on lint's skip"
control no-request ci-ok.sh "$request_mode" '| false as $request'
run_request "$(dispatch_needs success "$(requested text-checks)" text-checks=success)"
check "fails" "$(is "$status" 1)"
check "on lint, as a job that runs on every change" "$(contains "$out" '^::error::lint ended skipped; lint runs on every change')"
ci_ok=$script_dir/ci-ok.sh

for result in skipped failure cancelled; do
  echo "case: a requested job $result fails the request"
  run_request "$(dispatch_needs success "$(requested text-checks)" "text-checks=$result")"
  check "fails" "$(is "$status" 1)"
  check "names the job, its result and that the request named it" \
    "$(contains "$out" "^::error::text-checks ended $result, but the request named it (needs.changes.outputs.requested_jobs holds it); a requested job must succeed, and ")"
  case $result in
    skipped) cut_off="a skip here means the job's if: did not admit the run although changes chose it" ;;
    failure) cut_off="this one failed: its log says what broke\$" ;;
    cancelled) cut_off="a cancellation here is the job cut off rather than filtered out" ;;
  esac
  check "with today's reason for a $result" "$(contains "$out" "a requested job must succeed, and $cut_off")"

  echo "case: control, a copy of ci-ok.sh that logs a requested job's error passes the request whose job ended $result"
  control "requested-$result" ci-ok.sh "$requested_error" '["info", "\($job) ended \($result), but the request named it'
  run_request "$(dispatch_needs success "$(requested text-checks)" "text-checks=$result")"
  check "passes" "$(is "$status" 0)"
  ci_ok=$script_dir/ci-ok.sh
done

for started in typecheck=success typecheck=failure typecheck=cancelled lint=success; do
  job=${started%%=*}
  result=${started#*=}
  echo "case: a job outside the request that started fails it: $job ended $result"
  run_request "$(dispatch_needs success "$(requested text-checks)" text-checks=success "$started")"
  check "fails" "$(is "$status" 1)"
  check "names the job that started" \
    "$(contains "$out" "^::error::$job started on a request that does not name it: it ended $result, and a request starts only the jobs needs.changes.outputs.requested_jobs names\$")"

  echo "case: control, a copy of ci-ok.sh that logs that error passes the request beside $job $result"
  control "unrequested-$job-$result" ci-ok.sh "$unrequested_error" '["info", "\($job) started on a request that does not name it'
  run_request "$(dispatch_needs success "$(requested text-checks)" text-checks=success "$started")"
  check "passes" "$(is "$status" 0)"
  ci_ok=$script_dir/ci-ok.sh
done

echo "case: a failed ci-images fails a request of tool-fallback"
# tool-fallback waits in place for ci-images, its producer in .github/wait-in-place-producers.yaml,
# and needs changes alone (INFRA-7838 took ci-images out of its needs), so a request of it starts
# both side by side, and tool-fallback's wait fails once ci-images failed.
check "tool-fallback needs changes alone in ci.yaml, and the producers file names ci-images for it" \
  "$(is "$(yq -o=json '.jobs["tool-fallback"].needs' "$real_workflow" | jq -c .)|$(yq -o=json '.["tool-fallback"]' "$script_dir/../wait-in-place-producers.yaml" | jq -c .)" '"changes"|["ci-images"]')"
run_request "$(dispatch_needs success "$(requested tool-fallback ci-images)" ci-images=failure tool-fallback=failure)"
check "fails" "$(is "$status" 1)"
check "names ci-images' failure" \
  "$(contains "$out" '^::error::ci-images ended failure, but the request named it (needs.changes.outputs.requested_jobs holds it); a requested job must succeed, and this one failed: its log says what broke$')"
check "and tool-fallback's failure" "$(contains "$out" '^::error::tool-fallback ended failure, but the request named it')"

echo "case: control, a copy of ci-ok.sh that logs a requested job's error passes that request of tool-fallback"
control requested-tool-fallback ci-ok.sh "$requested_error" '["info", "\($job) ended \($result), but the request named it'
run_request "$(dispatch_needs success "$(requested tool-fallback ci-images)" ci-images=failure tool-fallback=failure)"
check "passes" "$(is "$status" 0)"
ci_ok=$script_dir/ci-ok.sh

echo "case: a request of tool-fallback passes when ci-images and tool-fallback succeeded"
run_request "$(dispatch_needs success "$(requested tool-fallback ci-images)" ci-images=success tool-fallback=success)"
check "passes" "$(is "$status" 0)"
check "names the requested job and the closure it counts" \
  "$(contains "$out" '^the request of tool-fallback ran tool-fallback and ci-images, and no other job started$')"
check "and tool-fallback-arm, which shares its output, skipped as a job the request does not name" \
  "$(contains "$out" '^tool-fallback-arm: skipped (not requested)$')"

echo "case: changes failed on a request fails it"
# A step of changes failed once the scope step had published the request, so GitHub skipped every
# work job (the dispatch term of each job's if:).
run_request "$(dispatch_needs failure "$(requested text-checks)")"
check "fails" "$(is "$status" 1)"
check "names changes and why" "$(contains "$out" '^::error::changes ended failure; it selects the jobs from this head')"

echo "case: control, a copy of ci-ok.sh that logs the changes row's error does not name changes' failure"
control changes-row ci-ok.sh "$changes_error" '| ["info", "changes ended \($result); it selects'
run_request "$(dispatch_needs failure "$(requested text-checks)")"
check "names no error of changes" "$(is "$(contains "$out" '^::error::changes ended')" false)"
ci_ok=$script_dir/ci-ok.sh

echo "case: a refused request fails, naming the refusal"
refused='{"requested_jobs": "[]", "refusal": "job no-such-job is no job of ci.yaml"}'
run_request "$(dispatch_needs success "$refused")"
check "fails" "$(is "$status" 1)"
check "names the reason" "$(contains "$out" '^::error::the request was refused: job no-such-job is no job of ci.yaml$')"
check "and no job that started" "$(is "$(contains "$out" 'started on a request')" false)"

echo "case: control, a copy of ci-ok.sh that logs the refusal passes the refused request"
control refusal ci-ok.sh "$refusal_error" '["info", "the request was refused: \($refusal)"]'
run_request "$(dispatch_needs success "$refused")"
check "passes" "$(is "$status" 0)"
ci_ok=$script_dir/ci-ok.sh

echo "case: a request of exempt-report, which is outside NEEDS, passes when changes and dispatch-browser succeeded"
# exempt-report is a fixture job (testdata/ci-scope/fixture-jobs.yaml) that the copies of ci.yaml
# ci-scope.test.sh and rule 29's cases build name in CI_OK_EXEMPT, so such a copy's ci-ok job does
# not need it, and it needs dispatch-browser, which ci-ok needs.
check "the fixture job needs dispatch-browser" \
  "$(is "$(yq -o=json '.["exempt-report"].needs' "$script_dir/testdata/ci-scope/fixture-jobs.yaml" | jq -c .)" '["changes","dispatch-browser"]')"
check "and ci-ok needs dispatch-browser, and not exempt-report" \
  "$(is "$(jq -c '[index("dispatch-browser") != null, index("exempt-report") != null]' <<<"$ci_ok_needs")" '[true,false]')"
run_request "$(dispatch_needs success "$(requested exempt-report dispatch-browser)" dispatch-browser=success)"
check "passes" "$(is "$status" 0)"
check "says the request ran dispatch-browser, and that exempt-report's own check run carries its result" \
  "$(contains "$out" "^the request of exempt-report ran dispatch-browser, and no other job started; ci-ok does not need exempt-report, so exempt-report's own check run carries its result\$")"
check "gives exempt-report no row of its own" "$(is "$(contains "$out" '^exempt-report')" false)"

echo "case: control, a copy of ci-ok.sh that gives a requested job outside NEEDS a row fails that request"
control exempt-row ci-ok.sh '(select($requested != [])' \
  '($requested[] | select(. as $job | $needs | has($job) | not) | rows(.; "absent"; null)), (select($requested != [])'
run_request "$(dispatch_needs success "$(requested exempt-report dispatch-browser)" dispatch-browser=success)"
check "fails" "$(is "$status" 1)"
ci_ok=$script_dir/ci-ok.sh

echo "case: control, a copy of ci-ok.sh whose pass line leaves the jobs outside NEEDS out says nothing of exempt-report"
control exempt-line ci-ok.sh 'if $outside == [] then ""' 'if true then ""'
run_request "$(dispatch_needs success "$(requested exempt-report dispatch-browser)" dispatch-browser=success)"
check "passes" "$(is "$status" 0)"
check "and names no check run of exempt-report" "$(is "$(contains "$out" "exempt-report's own check run")" false)"
ci_ok=$script_dir/ci-ok.sh

echo "case: a request of exempt-report fails when dispatch-browser failed"
run_request "$(dispatch_needs success "$(requested exempt-report dispatch-browser)" dispatch-browser=failure)"
check "fails" "$(is "$status" 1)"
check "names dispatch-browser's failure" "$(contains "$out" '^::error::dispatch-browser ended failure, but the request named it')"

echo "case: control, a copy of ci-ok.sh that logs a requested job's error passes that request of exempt-report"
control requested-exempt ci-ok.sh "$requested_error" '["info", "\($job) ended \($result), but the request named it'
run_request "$(dispatch_needs success "$(requested exempt-report dispatch-browser)" dispatch-browser=failure)"
check "passes" "$(is "$status" 0)"
ci_ok=$script_dir/ci-ok.sh

# changes writes requested_jobs, a JSON list, on every request it accepts and [] beside a
# refusal: anything else is a fault of the writer, and a verdict that read it as no request, or as
# a request of nothing, would pass a run that judged nothing.
n=0
for value in 'text-checks' '{}' '[1]' '[]'; do
  n=$((n + 1))
  echo "case: a requested_jobs of $value, with no refusal, is no JSON list of the jobs a request starts, and fails the run"
  malformed=$(jq -nc --arg value "$value" '{requested_jobs: $value}')
  run_request "$(dispatch_needs success "$malformed")"
  check "fails" "$(is "$status" 1)"
  # A whole-text match, since the value holds the brackets a regex reads.
  check "and is named" \
    "$([[ $out == *"::error::needs.changes.outputs.requested_jobs is $value, which is no JSON list of the jobs a request starts"* ]] && echo true || echo false)"

  echo "case: control, a copy of ci-ok.sh that reads any requested_jobs passes $value"
  control "malformed-$n" ci-ok.sh '(select($requested_valid | not)' '(select(false)'
  run_request "$(dispatch_needs success "$malformed")"
  check "passes" "$(is "$status" 0)"
  ci_ok=$script_dir/ci-ok.sh
done

# The dispatch of main and the release comparison publish no request: the scope step writes the
# flags of every job, or of the two-build job alone, and the run is judged by the classes, as
# every run that is no request is. GitHub's toJSON gives an output its expression left empty as
# "", which reads as no request.
main_outputs=$(jq -c '[.selected_by[]] | unique | map({key: ., value: "true"}) | from_entries
  + {matched_filters: "all", filter_verdicts: "{}", ref_is_main: "true", requested_jobs: "", refusal: ""}' <<<"$real_classes")
# Every job passed but those whose if: admits only pull_request, and those that start only on a
# request naming them (dispatch-browser-pr, R1 of INFRA-7844), which a dispatch of main skips.
mapfile -t main_results < <(jq -r --argjson pr "$(jq -c .pull_request_only <<<"$real_classes")" \
  --argjson ro "$(jq -c '.request_only // {}' <<<"$real_classes")" \
  '.[] | select(. != "changes") | . as $job
   | "\($job)=\(if ($pr | index($job)) or ($ro | has($job)) then "skipped" else "success" end)"' <<<"$ci_ok_needs")
two_builds_outputs='{"dispatch_two_builds": "true", "dispatch_two_builds_go": "true", "ref_is_main": "false"}'
today_pass='^changes, lint and priority-conflicts succeeded, every job changes selected succeeded, and every other job succeeded or was skipped$'

echo "case: the dispatch of main passes when every job passed, as today"
# Every job passed but those main_results skips (above).
run_request "$(dispatch_needs success "$main_outputs" "${main_results[@]}")"
check "passes" "$(is "$status" 0)"
check "with today's pass line" "$(contains "$out" "$today_pass")"
check "judging lint as a job that runs on every change" "$(contains "$out" '^lint: success$')"

echo "case: the release comparison passes when changes, lint, priority-conflicts and dispatch-two-builds passed and every other job skipped, as today"
run_request "$(dispatch_needs success "$two_builds_outputs" lint=success priority-conflicts=success dispatch-two-builds=success)"
check "passes" "$(is "$status" 0)"
check "with today's pass line" "$(contains "$out" "$today_pass")"
check "and dispatch-two-builds selected by its output" \
  "$(contains "$out" '^dispatch-two-builds: success (selected: needs.changes.outputs.dispatch_two_builds is true)$')"

echo "case: a dispatch whose changes published no outputs fails on changes, and names no job it skipped"
# A lost runner or a job setup that failed before the first step leaves changes with no outputs,
# so no requested_jobs, and GitHub skips every work job of the dispatch.
run_request "$(dispatch_needs failure '{}')"
check "fails" "$(is "$status" 1)"
check "names changes and why" "$(contains "$out" '^::error::changes ended failure; it selects the jobs from this head')"
check "printing no row of lint, which the failed changes skipped" "$(is "$(contains "$out" '^lint:')" false)"

echo "case: control, a copy of ci-ok.sh that reads a request off the event fails the dispatch of main and the release comparison"
control event-mode ci-ok.sh "$request_mode" '| ($event == "workflow_dispatch") as $request'
run_request "$(dispatch_needs success "$main_outputs" "${main_results[@]}")"
check "fails the dispatch of main" "$(is "$status" 1)"
run_request "$(dispatch_needs success "$two_builds_outputs" lint=success priority-conflicts=success dispatch-two-builds=success)"
check "and the release comparison" "$(is "$status" 1)"
ci_ok=$script_dir/ci-ok.sh

echo "case: a dispatch whose changes failed names changes' fault alone, never a job GitHub skipped because of it"
# On a workflow_dispatch whose changes did not succeed, every work job is skipped by design: the
# dispatch term of each job's if: needs changes to succeed, and GitHub's implicit success() skips
# the rest. So a skipped lint, priority-conflicts, requested job or selected job is no fault of its
# own and no if:/changes disagreement, and the verdict that names it as one sends the author after
# a cause that does not exist. The three runs below are the ones the tester drove at 9dd541ae's
# scratch branches: 47543822832 (changes failed before the selector wrote), 47543831072 (an
# accepted request of text-checks, then the filter generation failed) and 47543835798 (the release
# comparison, then the filter generation failed); each ci-ok (dispatch) named those skips as faults.
for shape in request no-outputs release; do
  case $shape in
    request) run_request "$(dispatch_needs failure "$(requested text-checks)")" ;;
    no-outputs) run_request "$(dispatch_needs failure '{}')" ;;
    release) run_request "$(dispatch_needs failure "$two_builds_outputs")" ;;
  esac
  check "$shape: fails" "$(is "$status" 1)"
  check "$shape: names changes' failure" "$(contains "$out" '^::error::changes ended failure')"
  for job in text-checks lint priority-conflicts dispatch-two-builds; do
    check "$shape: names no fault of $job, which the failed changes skipped" \
      "$(is "$(contains "$out" "^::error::$job ended")" false)"
  done
  check "$shape: calls no skip a disagreement between a job's if: and changes" \
    "$(is "$(contains "$out" 'a disagreement between the two the author must fix')" false)"
done

echo "case: a dispatch whose changes failed names no job it skipped"
# Skipped jobs have no fault of their own on this dispatch, in any request mode.
needs_jobs_re=$(jq -r 'map(select(. != "changes")) | join("\\|")' <<<"$ci_ok_needs")
for shape in request no-outputs release; do
  case $shape in
    request) run_request "$(dispatch_needs failure "$(requested text-checks)")" ;;
    no-outputs) run_request "$(dispatch_needs failure '{}')" ;;
    release) run_request "$(dispatch_needs failure "$two_builds_outputs")" ;;
  esac
  check "$shape: prints no row of any job ci-ok needs but changes" \
    "$(is "$(contains "$out" "^\\($needs_jobs_re\\):")" false)"
done

echo "case: control, a copy of ci-ok.sh that judges no dispatch apart when its changes failed names a job those failed changes skipped as a fault"
# The copy turns the dispatch-failed branch off, so each of the three runs above is judged as it
# was before: the request names the skip of text-checks, the job it requested, and the other two
# the skip of lint, a job that runs on every change.
control dispatch-failed ci-ok.sh '($event == "workflow_dispatch" and $changes != "success") as $starts_nothing' \
  'false as $starts_nothing'
for shape in request no-outputs release; do
  case $shape in
    request) faulted=text-checks; run_request "$(dispatch_needs failure "$(requested text-checks)")" ;;
    no-outputs) faulted=lint; run_request "$(dispatch_needs failure '{}')" ;;
    release) faulted=lint; run_request "$(dispatch_needs failure "$two_builds_outputs")" ;;
  esac
  check "$shape: names the skip of $faulted as a fault" "$(contains "$out" "^::error::$faulted ended skipped")"
  check "$shape: prints a row of $faulted" "$(contains "$out" "^$faulted: skipped")"
done
ci_ok=$script_dir/ci-ok.sh

echo "case: a job that started on a dispatch whose changes failed fails it, naming the job"
# The dispatch term of each job's if: holds every work job back once changes did not succeed, so
# a job that ended anything but skipped started where it must not: lint on the dispatch of main,
# and text-checks on a request of it.
started_error='although changes ended failure: a dispatch whose changes did not succeed starts no work job (the dispatch term of each job.s if: in ci.yaml), so this job started where it must not$'
for shape in main request; do
  case $shape in
    main) ran=lint; run_request "$(dispatch_needs failure "$main_outputs" lint=success)" ;;
    request) ran=text-checks; run_request "$(dispatch_needs failure "$(requested text-checks)" text-checks=success)" ;;
  esac
  check "$shape: fails" "$(is "$status" 1)"
  check "$shape: names $ran, its result and why" "$(contains "$out" "^::error::$ran ended success $started_error")"
  check "$shape: prints its row" \
    "$(contains "$out" "^$ran: success (changes ended failure, so this dispatch starts no work job)\$")"
  check "$shape: and names changes' failure too" "$(contains "$out" '^::error::changes ended failure')"
done

echo "case: control, a copy of ci-ok.sh that logs the error of a job that started on such a dispatch names neither job"
control dispatch-started ci-ok.sh '["error", "\($job) ended \($result) although changes ended' \
  '["info", "\($job) ended \($result) although changes ended'
run_request "$(dispatch_needs failure "$main_outputs" lint=success)"
check "main: names no error of lint" "$(is "$(contains "$out" '^::error::lint ended')" false)"
run_request "$(dispatch_needs failure "$(requested text-checks)" text-checks=success)"
check "request: names no error of text-checks" "$(is "$(contains "$out" '^::error::text-checks ended')" false)"
ci_ok=$script_dir/ci-ok.sh

echo "case: a selected job whose runner was shut down under it"
# GitHub reports such a job `failure`: the shutdown ended its step "Run the tests", which
# concluded `failure`, the runner's two ##[error] lines end that step's log, and they are the
# annotations on its check run (runner-shutdown.sh holds the reading: form 1). ci-ok reads it as
# cancelled: the verdict still fails, since a selected job that did not succeed fails whichever
# it is, and the error names the shutdown rather than the change or the job's timeout-minutes.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
annotations typecheck "${shutdown_lines[@]}"
shutdown_log typecheck
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "reads it as cancelled" \
  "$(contains "$out" '^typecheck: cancelled (selected: needs.changes.outputs.typecheck is true)$')"
check "names the job and that changes selected it" \
  "$(contains "$out" '^::error::typecheck ended cancelled, but changes selected it (needs.changes.outputs.typecheck is true)')"
check "blames the platform rather than the change" \
  "$(is "$(contains "$out" 'this one failed: its log says what broke')" false)"
check "does not send the author to the job's timeout-minutes" \
  "$(is "$(contains "$out" 'its own timeout-minutes, a cancelled run or a force-cancel')" false)"
check "tells the author to re-run the job, since a pull request's run can be re-run" \
  "$(contains "$out" 'rather than this change breaking anything, and re-running the job is the whole of the remedy$')"

echo "case: a selected job whose runner was shut down, on a merge-group run"
# A re-run is no remedy there: ci.yaml's "Refuse a re-run attempt of a merge-group run" step
# fails ci-ok on every attempt above the first of a merge-group run, so the author adds the pull
# request to the queue again and a new group tests it.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
annotations typecheck "${shutdown_lines[@]}"
shutdown_log typecheck
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)" merge_group
check "fails" "$(is "$status" 1)"
check "reads it as cancelled" \
  "$(contains "$out" '^typecheck: cancelled (selected: needs.changes.outputs.typecheck is true)$')"
check "sends the author to the queue rather than to a re-run" \
  "$(contains "$out" "adding the pull request to the merge queue again is the whole of the remedy: ci.yaml's .Refuse a re-run attempt of a merge-group run. step fails ci-ok on every attempt above the first, so re-running this run cannot pass\$")"
check "does not tell the author to re-run the job" \
  "$(is "$(contains "$out" 're-running the job is the whole of the remedy')" false)"

echo "case: a selected held-back suite that failed of itself, on a merge-group run"
# The merge group selects each held-back suite its paths select, with no label and no request, so
# a real failure of one there must fail ci-ok, named as the job's own failure rather than a runner
# shutdown or a cancellation; docs stands for such a suite. Its job carries no annotation and no
# log of a lost runner, so runner-shutdown.sh reads none and the failure stands. worker-image, whose
# output is true here, is a merge-group-only job the group runs, so it succeeded.
jobs_list changes=success lint=success typecheck=success envoy-client=skipped worker-image=success docs
merge_group_docs_failed=$(needs success "$ran_selects" success typecheck=success envoy-client=skipped worker-image=success docs=failure)
run_ci_ok "$merge_group_docs_failed" merge_group
check "fails" "$(is "$status" 1)"
check "keeps it a failure, selected by its output" \
  "$(contains "$out" '^docs: failure (selected: needs.changes.outputs.docs is true)$')"
check "names docs, its result and that changes selected it" \
  "$(contains "$out" '^::error::docs ended failure, but changes selected it (needs.changes.outputs.docs is true)')"
check "says the job failed" \
  "$(contains "$out" '^::error::docs ended .*a selected job must succeed, and this one failed: its log says what broke$')"
check "says nothing of a runner shutdown" "$(is "$(contains "$out" 'runner shutdown')" false)"
check "nor of a cancellation" "$(is "$(contains "$out" 'cancel')" false)"
check "names no job as not run at this head, since a merge group holds nothing back" \
  "$(is "$(contains "$out" 'not run at this head')" false)"

echo "case: control, a copy of ci-ok.sh that logs a selected job's error passes that merge-group run"
control selected-merge-group ci-ok.sh '["error", "\($job) ended \($result), but changes selected it' \
  '["info", "\($job) ended \($result), but changes selected it'
run_ci_ok "$merge_group_docs_failed" merge_group
check "passes" "$(is "$status" 0)"
check "and names no error of docs" "$(is "$(contains "$out" '^::error::docs')" false)"
ci_ok=$script_dir/ci-ok.sh

echo "case: a selected job that failed of itself"
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
annotations typecheck 'Process completed with exit code 1.'
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" \
  "$(contains "$out" '^typecheck: failure (selected: needs.changes.outputs.typecheck is true)$')"
check "says the job failed" \
  "$(contains "$out" 'a selected job must succeed, and this one failed: its log says what broke$')"
check "says nothing of a runner shutdown" "$(is "$(contains "$out" 'runner shutdown')" false)"

echo "case: the shutdown annotation with another exit code"
# Both facts are the reading: the message alone is not a platform kill, since a job can log that
# line and still fail of itself.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
annotations typecheck "${shutdown_lines[0]}" 'Process completed with exit code 1.'
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" \
  "$(contains "$out" '^typecheck: failure (selected: needs.changes.outputs.typecheck is true)$')"

echo "case: a failure of the change followed by the shutdown"
# A step failed and GitHub filed `Process completed with exit code 1.`; the job then ran its
# `if: always()` ci-ok-report step, as every job of ci.yaml does, and the runner was taken away
# during that step, so the same check run carries the runner's two lines as well. Both steps
# concluded `failure`, and the first one's segment of the log ends on exit code 1: the shutdown
# did not end that step, which is the change's own fault, and the job stays a failure.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
steps_of typecheck "[$(step 1 'Set up job' success 00 01),$(step 2 'Run the tests' failure 01 04),$(step 3 'Report ci-ok when this job decides a merge-group run' failure 05 06),$(step 4 'Complete job' success 08 09)]"
annotations typecheck 'Process completed with exit code 1.' "${shutdown_lines[@]}"
cat > "$work/log.$(id_of typecheck)" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run bun test
2026-12-04T10:00:01.0100500Z bun test
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:03.0000000Z (fail) the first case
2026-12-04T10:00:04.5000000Z ##[error]Process completed with exit code 1.
2026-12-04T10:00:05.1000000Z ##[group]Run ./.github/actions/ci-ok-report
2026-12-04T10:00:05.1000500Z ##[endgroup]
2026-12-04T10:00:05.1100000Z ##[group]Run "\$GITHUB_ACTION_PATH/../../scripts/ci-ok-report.sh"
2026-12-04T10:00:05.1101500Z ##[endgroup]
2026-12-04T10:00:06.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:06.6007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_typecheck"
check "fails" "$(is "$status" 1)"
kept_a_failure
check "says the job failed" \
  "$(contains "$out" 'a selected job must succeed, and this one failed: its log says what broke$')"

echo "case: a form-1 shutdown beside a step that failed on its own error stays a failure"
# A step failed on an error that names no exit code, an action's own failure, and the shutdown
# then ended a later step of the job: the check run carries the action's error beside form 1's
# two annotations, and both steps concluded `failure`. The later step's seconds hold form 1's two
# lines; the first step's seconds hold its own error line, which no exit-code line closes, and no
# exit-143 line, so the shutdown did not end it, and the job stays a failure.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
annotations typecheck 'No files were found with the provided path: dist/. No artifacts will be uploaded.' \
  "${shutdown_lines[@]}"
cat > "$work/log.$(id_of typecheck)" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
2026-12-04T10:00:01.0100500Z with:
2026-12-04T10:00:01.0101000Z   path: dist/
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:01.9000000Z ##[error]No files were found with the provided path: dist/. No artifacts will be uploaded.
2026-12-04T10:00:03.0100000Z ##[group]Run bun test
2026-12-04T10:00:03.0100500Z bun test
2026-12-04T10:00:03.0101500Z ##[endgroup]
2026-12-04T10:00:04.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:04.6007000Z ##[error]${shutdown_lines[1]}
LOG
upload_step=$(step 2 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' failure 01 02)
steps_of typecheck "[$(step 1 'Set up job' success 00 01),$upload_step,$(step 3 'Run bun test' failure 03 05),$(step 4 'Complete job' success 08 09)]"
run_ci_ok "$failed_typecheck"
check "fails" "$(is "$status" 1)"
kept_a_failure
check "says the job failed" \
  "$(contains "$out" 'a selected job must succeed, and this one failed: its log says what broke$')"
# Control: the same log and annotations, with the upload step allowed to fail, which GitHub
# concludes `success`: the one step that failed is the one the shutdown ended.
steps_of typecheck "[$(step 1 'Set up job' success 00 01),$(jq -c '.conclusion = "success"' <<<"$upload_step"),$(step 3 'Run bun test' failure 03 05),$(step 4 'Complete job' success 08 09)]"
run_ci_ok "$failed_typecheck"
check "with that step allowed to fail, it reads as cancelled (control)" \
  "$(contains "$out" '^typecheck: cancelled (selected: needs.changes.outputs.typecheck is true)$')"

# The cases below put a step that failed of itself and the step the shutdown ended in one second,
# where GitHub's whole-second step times cannot say which step wrote a line. runner-shutdown.sh
# reads each `##[error]` line by its own time, counts a line of a shared second against every
# failed step whose seconds hold it, and takes one exit-143 line as the end of one step alone:
# never of a failed step when another failed step, or a step after it that ran, holds the line in
# its seconds too, nor when a step starts after the line within the failed step's seconds.

echo "case: a form-1 shutdown in the last second of an earlier failed step stays a failure"
# The shape of job 145045733165's steps 2 and 3, where checkout ran from 12:45:13 to 12:45:15 and
# the next step ran within 12:45:15: here checkout failed on its own error, which names no exit
# code of the step, and the shutdown then ended the step after it, in the second checkout ended
# in. Both concluded `failure`, and the one exit-143 line lies in the seconds of both. The
# checkout's error line counts against it by its own time, though no exit-code line closes it.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
checkout_error="The process '/usr/bin/git' failed with exit code 128"
steps_of typecheck "[$(step 1 'Set up job' success 00 01),$(step 2 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' failure 01 03),$(step 3 'Report ci-ok when this job decides a merge-group run' failure 03 03),$(step 4 'Complete job' success 08 09)]"
annotations typecheck "$checkout_error" "${shutdown_lines[@]}"
cat > "$work/log.$(id_of typecheck)" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
2026-12-04T10:00:01.0100500Z with:
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:02.5000000Z ##[error]$checkout_error
2026-12-04T10:00:03.2000000Z ##[group]Run ./.github/actions/ci-ok-report
2026-12-04T10:00:03.2000500Z ##[endgroup]
2026-12-04T10:00:03.2100000Z ##[group]Run "\$GITHUB_ACTION_PATH/../../scripts/ci-ok-report.sh"
2026-12-04T10:00:03.2101500Z ##[endgroup]
2026-12-04T10:00:03.5000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:03.5007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_typecheck"
kept_a_failure
# Stated mutation: the checkout's error line taken out of the log and off the check run. The
# exit-143 line still lies in the seconds of both failed steps, and one shutdown ends one step's
# shell, so that line cannot show that the shutdown ended both: still a failure.
grep -v -F -- "$checkout_error" "$work/log.$(id_of typecheck)" > "$work/log.next"
mv "$work/log.next" "$work/log.$(id_of typecheck)"
annotations typecheck "${shutdown_lines[@]}"
run_ci_ok "$failed_typecheck"
kept_a_failure "with the checkout's error line taken out"

echo "case: an action's own failure, then the shutdown of an allowed step in the same second, stays a failure"
# The upload step failed on the action's own error, which names no exit code, and the next step,
# allowed to fail, so that GitHub concludes it `success`, started in the same second, and the
# shutdown ended it there. The exit-143 line lies in the seconds of the one step that failed, and
# so does that step's own error line, which no exit-code line closes: it keeps the job a failure.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
upload_error='No files were found with the provided path: dist/. No artifacts will be uploaded.'
steps_of typecheck "[$(step 1 'Set up job' success 00 01),$(step 2 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' failure 01 01),$(step 3 'Report ci-ok when this job decides a merge-group run' success 01 01),$(step 4 'Complete job' success 08 09)]"
annotations typecheck "$upload_error" "${shutdown_lines[@]}"
cat > "$work/log.$(id_of typecheck)" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
2026-12-04T10:00:01.0100500Z with:
2026-12-04T10:00:01.0101000Z   path: dist/
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:01.3000000Z ##[error]$upload_error
2026-12-04T10:00:01.4000000Z ##[group]Run ./.github/actions/ci-ok-report
2026-12-04T10:00:01.4000500Z ##[endgroup]
2026-12-04T10:00:01.4100000Z ##[group]Run "\$GITHUB_ACTION_PATH/../../scripts/ci-ok-report.sh"
2026-12-04T10:00:01.4101500Z ##[endgroup]
2026-12-04T10:00:01.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.6007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_typecheck"
kept_a_failure

echo "case: a failure of the change, then the shutdown of an allowed step in the same second, stays a failure"
# The same second, with a test step that failed on its exit code before the allowed step the
# shutdown ended: its exit-code line lies in its seconds and counts against it.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
steps_of typecheck "[$(step 1 'Set up job' success 00 01),$(step 2 'Run the tests' failure 01 01),$(step 3 'Report ci-ok when this job decides a merge-group run' success 01 01),$(step 4 'Complete job' success 08 09)]"
annotations typecheck 'Process completed with exit code 1.' "${shutdown_lines[@]}"
cat > "$work/log.$(id_of typecheck)" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run bun test
2026-12-04T10:00:01.0100500Z bun test
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:01.1000000Z (fail) the first case
2026-12-04T10:00:01.2000000Z ##[error]Process completed with exit code 1.
2026-12-04T10:00:01.3000000Z ##[group]Run ./.github/actions/ci-ok-report
2026-12-04T10:00:01.3000500Z ##[endgroup]
2026-12-04T10:00:01.3100000Z ##[group]Run "\$GITHUB_ACTION_PATH/../../scripts/ci-ok-report.sh"
2026-12-04T10:00:01.3101500Z ##[endgroup]
2026-12-04T10:00:01.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.6007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_typecheck"
kept_a_failure

echo "case: an action that failed with no error line, then the shutdown of an allowed step in the same second, stays a failure"
# A JavaScript action whose process exits nonzero with no error command fails with no `##[error]`
# line: actions/runner v2.338.2 (src/Runner.Worker/Handlers/NodeScriptActionHandler.cs,
# RunAsync) marks the step failed and writes a debug line alone. The next step, a script allowed
# to fail, so that GitHub concludes it `success`, started in the same second, and the shutdown
# ended it there. The record says the action failed, and its seconds hold the exit-143 line that
# the later step, which ran, wrote: that line cannot show that the shutdown ended the action, and
# the job stays a failure.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
steps_of typecheck "[$(step 1 'Set up job' success 00 01),$(step 2 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' failure 01 01),$(step 3 'Run ./report-outcome.sh' success 01 01),$(step 4 'Complete job' success 08 09)]"
annotations typecheck "${shutdown_lines[@]}"
cat > "$work/log.$(id_of typecheck)" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
2026-12-04T10:00:01.0100500Z with:
2026-12-04T10:00:01.0101000Z   path: dist/
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:01.4000000Z ##[group]Run ./report-outcome.sh
2026-12-04T10:00:01.4000500Z ./report-outcome.sh
2026-12-04T10:00:01.4001000Z shell: /usr/bin/bash -e {0}
2026-12-04T10:00:01.4001500Z ##[endgroup]
2026-12-04T10:00:01.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.6007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_typecheck"
kept_a_failure
# Control: the failed step a script, and the later step `skipped`, as GitHub concludes a step
# that never started, its lines out of the log. No step that ran after the failed one holds the
# exit-143 line in its seconds, so the line is the failed step's own, and the job reads as
# cancelled.
steps_of typecheck "[$(step 1 'Set up job' success 00 01),$(step 2 'Run bun test' failure 01 01),$(step 3 'Run ./report-outcome.sh' skipped 01 01),$(step 4 'Complete job' success 08 09)]"
cat > "$work/log.$(id_of typecheck)" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run bun test
2026-12-04T10:00:01.0100500Z bun test
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:01.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.6007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_typecheck"
check "with the later step skipped and the failed step a script, it reads as cancelled (control)" \
  "$(contains "$out" '^typecheck: cancelled (selected: needs.changes.outputs.typecheck is true)$')"

# The record of the next two cases: an allowed step, then an action that failed with no error
# line, in one second, after which the post step of the checkout ran. Its numbers prove the post
# steps (normal steps 1 to 4, post step 8, "Complete job" 9).
silent_steps="[$(step 1 'Set up job' success 00 00),$(step 2 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' success 00 01),$(step 3 'Run ./tool.sh' success 01 01),$(step 4 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' failure 01 01),$(step 8 'Post Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' success 01 01),$(step 9 'Complete job' success 01 01)]"

echo "case: an allowed step's own exit 143, then an action that failed with no error line, then the shutdown, stays a failure"
# The allowed step ended on exit code 143 of its own, a TERM its own command sent, say, and GitHub
# concluded it `success`; the action after it failed with no `##[error]` line (the runner's
# RunAsync, as above); and the shutdown came during cleanup, after the post step started. The
# exit-143 line lies in the seconds of the failed action and of no other failed or later step,
# but the action's `##[group]Run` line follows it there, and step starts stand between it and the
# shutdown message: nothing shows that the shutdown came before the action failed.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
steps_of typecheck "$silent_steps"
annotations typecheck "${shutdown_lines[1]}" "${shutdown_lines[0]}"
cat > "$work/log.$(id_of typecheck)" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:00.5000000Z ##[group]Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
2026-12-04T10:00:00.5000500Z ##[endgroup]
2026-12-04T10:00:01.1000000Z ##[group]Run ./tool.sh
2026-12-04T10:00:01.1000500Z ##[endgroup]
2026-12-04T10:00:01.2000000Z ##[error]${shutdown_lines[1]}
2026-12-04T10:00:01.3000000Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
2026-12-04T10:00:01.3000500Z with:
2026-12-04T10:00:01.3001000Z   path: dist/
2026-12-04T10:00:01.3001500Z ##[endgroup]
2026-12-04T10:00:01.6000000Z Post job cleanup.
2026-12-04T10:00:01.7000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.8000000Z Cleaning up orphan processes
LOG
run_ci_ok "$failed_typecheck"
kept_a_failure

echo "case: a shutdown message beside an allowed step's exit 143, then an action that failed with no error line, stays a failure"
# The same record, the shutdown message now just before the allowed step's exit-143 line, so the
# signal came before the action started. The action failed after the signal with no line of its
# own, and nothing shows that it failed of the signal: its `##[group]Run` line follows the
# exit-143 line within its seconds.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
steps_of typecheck "$silent_steps"
annotations typecheck "${shutdown_lines[@]}"
cat > "$work/log.$(id_of typecheck)" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:00.5000000Z ##[group]Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
2026-12-04T10:00:00.5000500Z ##[endgroup]
2026-12-04T10:00:01.1000000Z ##[group]Run ./tool.sh
2026-12-04T10:00:01.1000500Z ##[endgroup]
2026-12-04T10:00:01.1500000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.2000000Z ##[error]${shutdown_lines[1]}
2026-12-04T10:00:01.3000000Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
2026-12-04T10:00:01.3000500Z with:
2026-12-04T10:00:01.3001000Z   path: dist/
2026-12-04T10:00:01.3001500Z ##[endgroup]
2026-12-04T10:00:01.6000000Z Post job cleanup.
2026-12-04T10:00:01.8000000Z Cleaning up orphan processes
LOG
run_ci_ok "$failed_typecheck"
kept_a_failure

echo "case: an action that failed with no error line, then a later step with no end time, stays a failure"
# The record lists the step after the failed action `in_progress`, with no `completed_at`, as
# GitHub lists a step it never heard end, and that step's lines hold form 1's two. A step with no
# time of its end is no evidence that it did not write the exit-143 line, so it counts as holding
# it, and the job stays a failure.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
steps_of typecheck "[$(step 1 'Set up job' success 00 00),$(step 2 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' failure 01 01),$(step 3 'Run ./report-outcome.sh' success 01 01 | jq -c '.status = "in_progress" | .conclusion = null | .completed_at = null')]"
annotations typecheck "${shutdown_lines[@]}"
cat > "$work/log.$(id_of typecheck)" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
2026-12-04T10:00:01.0100500Z with:
2026-12-04T10:00:01.0101000Z   path: dist/
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:01.4000000Z ##[group]Run ./report-outcome.sh
2026-12-04T10:00:01.4001500Z ##[endgroup]
2026-12-04T10:00:01.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.6007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_typecheck"
kept_a_failure

echo "case: a composite step whose own action failed before the shutdown ended its next part stays a failure"
# One step of the record, a composite action, ran an upload that failed on the action's own error
# and then, under `if: always()`, a script the shutdown ended. GitHub records one step, concluded
# `failure`, and its log holds a `##[group]Run` line for the composite and one for each nested
# part, as the ci-ok-report action's log does above. The upload's error line, which no exit-code
# line closes, lies in the step's seconds and keeps the job a failure.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
steps_of typecheck "[$(step 1 'Set up job' success 00 01),$(step 2 'Run ./.github/actions/upload-and-report' failure 01 03),$(step 3 'Complete job' success 08 09)]"
annotations typecheck "$upload_error" "${shutdown_lines[@]}"
cat > "$work/log.$(id_of typecheck)" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run ./.github/actions/upload-and-report
2026-12-04T10:00:01.0100500Z ##[endgroup]
2026-12-04T10:00:01.0200000Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
2026-12-04T10:00:01.0200500Z with:
2026-12-04T10:00:01.0201000Z   path: dist/
2026-12-04T10:00:01.0201500Z ##[endgroup]
2026-12-04T10:00:01.9000000Z ##[error]$upload_error
2026-12-04T10:00:02.1000000Z ##[group]Run "\$GITHUB_ACTION_PATH/report.sh"
2026-12-04T10:00:02.1001500Z ##[endgroup]
2026-12-04T10:00:02.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:02.6007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_typecheck"
kept_a_failure

echo "case: an allowed step's exit code in the one second of the step the shutdown ended stays a failure"
# A step allowed to fail ended on exit code 1, so that GitHub concludes it `success`, and the next
# step started in the same second, and the shutdown ended it there: both steps' times are that
# one second. The exit-code line lies in the seconds of the step that failed and counts against
# it, so the job stays a failure, though here the shutdown alone failed it. A step that wrote no
# error line, then one composite step whose nested part failed on exit code 1 before the shutdown
# ended its next part, gives the same record and the same lines in the same seconds, and is a
# failure of the change. Whole seconds cannot tell the two apart, so the reading keeps both
# failures (runner-shutdown.sh's header says this cost) and recovers neither as a lost runner.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
steps_of typecheck "[$(step 1 'Set up job' success 00 01),$(step 2 'Install from a corrupted payload' success 01 01),$(step 3 'Run the tests' failure 01 01),$(step 4 'Complete job' success 08 09)]"
annotations typecheck 'Process completed with exit code 1.' "${shutdown_lines[@]}"
cat > "$work/log.$(id_of typecheck)" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.1000000Z ##[group]Run ./install.sh --payload corrupted
2026-12-04T10:00:01.1000500Z ##[endgroup]
2026-12-04T10:00:01.2000000Z ##[error]Process completed with exit code 1.
2026-12-04T10:00:01.3000000Z ##[group]Run bun test
2026-12-04T10:00:01.3000500Z ##[endgroup]
2026-12-04T10:00:01.4000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.5000000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_typecheck"
kept_a_failure
# Control, the genuine failure: the same lines at the same times, with step 2 concluded `failure`.
steps_of typecheck "[$(step 1 'Set up job' success 00 01),$(step 2 'Install from a corrupted payload' failure 01 01),$(step 3 'Run the tests' failure 01 01),$(step 4 'Complete job' success 08 09)]"
run_ci_ok "$failed_typecheck"
kept_a_failure "with the earlier step concluded failure (control)"
# Control, the allowed failure clearly earlier: as a stated mutation of its times, step 2 ran in
# the second before, its two lines at 10:00:00.1 and 10:00:00.2. The failed step's second holds
# form 1's two lines alone, and the job reads as cancelled.
steps_of typecheck "[$(step 1 'Set up job' success 00 01),$(step 2 'Install from a corrupted payload' success 00 00),$(step 3 'Run the tests' failure 01 01),$(step 4 'Complete job' success 08 09)]"
cat > "$work/log.$(id_of typecheck)" <<LOG
2026-12-04T10:00:00.0500000Z Current runner version: '2.338.2'
2026-12-04T10:00:00.1000000Z ##[group]Run ./install.sh --payload corrupted
2026-12-04T10:00:00.1000500Z ##[endgroup]
2026-12-04T10:00:00.2000000Z ##[error]Process completed with exit code 1.
2026-12-04T10:00:01.3000000Z ##[group]Run bun test
2026-12-04T10:00:01.3000500Z ##[endgroup]
2026-12-04T10:00:01.4000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.5000000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_typecheck"
check "with the allowed failure a second earlier, it reads as cancelled (control)" \
  "$(contains "$out" '^typecheck: cancelled (selected: needs.changes.outputs.typecheck is true)$')"

echo "case: a step time jq cannot read leaves the failure standing, with a warning"
# A record GitHub does not give, as a stated mutation: the shut-down job of the first form-1 case
# above, its failed step's completed_at carrying a fraction of a second, which jq's
# fromdateiso8601 refuses. jq -e answers 1 for a job that is not form 1 and fails with another
# status on a record it cannot read: a reading that did not happen decides nothing, and says so.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
steps_of typecheck "[$(step 1 'Set up job' success 00 01),$(step 2 'Run the tests' failure 01 05.5),$(step 3 'Complete job' success 08 09)]"
annotations typecheck "${shutdown_lines[@]}"
shutdown_log typecheck
run_ci_ok "$failed_typecheck"
kept_a_failure
check "warns that it could not read the job as form 1 needs" \
  "$(contains "$out" "::warning::runner-shutdown.sh could not read the steps and log of job $(id_of typecheck) as form 1 needs")"

echo "case: a job whose continue-on-error steps failed on purpose, then the shutdown"
# Reading the failed steps, not the exit codes of the annotations, tells this job's shutdown from
# the failures it means.
# The tool-fallback job (.github/workflows/ci-job-tool-fallback.yaml) drives tool installs
# against a corrupted payload or a held-down host, and the installs it means to fail carry
# `continue-on-error: true`, their outcomes read by report steps after them; GitHub files
# `Process completed with exit code 1.` on the check run of such a step and concludes the step
# `success`. This is that job as GitHub recorded it on run 43168566331 (job 131016374047: it
# ended `success` with 50 failure annotations, 23 of them that line, and no step `failure`),
# with these stated mutations: it is named typecheck; it and its last run step, 99 "Report ci-ok
# when this job decides a merge-group run", concluded `failure`; form 1's two annotations are
# added to its 50; and form 1's two lines end that step's segment of its log, inside that step's
# second. The shutdown is read as the shutdown it is, so the error names it and its remedy
# rather than sending the author to the job's log.
fixture_job 131016374047 '.name = "typecheck" | .conclusion = "failure"
  | .steps |= map(if .number == 99 then .conclusion = "failure" else . end)'
jq --arg shutdown "${shutdown_lines[0]}" --arg exit "${shutdown_lines[1]}" \
  '. + [{annotation_level: "failure", message: $shutdown}, {annotation_level: "failure", message: $exit}]' \
  "$fixtures/annotations-131016374047.json" > "$work/annotations.131016374047"
last_line=$(grep -n -m 1 -F 'tool-fallback ended success on a pull_request run' "$fixtures/job-131016374047.log" | cut -d: -f1 || true)
awk -v at="$last_line" -v shutdown="${shutdown_lines[0]}" -v exit_line="${shutdown_lines[1]}" \
  '{ print } NR == at { print "2026-11-12T06:35:04.2600000Z ##[error]" shutdown; print "2026-11-12T06:35:04.2601000Z ##[error]" exit_line }' \
  "$fixtures/job-131016374047.log" > "$work/log.131016374047"
run_ci_ok "$failed_typecheck"
check "the stated mutation found the step's last line" "$(is "$([ -n "$last_line" ] && echo found)" found)"
check "fails" "$(is "$status" 1)"
check "reads it as cancelled" \
  "$(contains "$out" '^typecheck: cancelled (selected: needs.changes.outputs.typecheck is true)$')"
check "and does not send the author to the job's log" \
  "$(is "$(contains "$out" 'this one failed: its log says what broke')" false)"
# Stated mutation: the record without its step 199, "Complete job". The step numbers then prove
# no step after step 99 to be a post step, so post steps 193 to 197, which ran in 06:35:04, the
# second of the exit-143 line, count as steps that could have written it: still a failure.
jq 'map(.steps |= map(select(.number != 199)))' "$work/jobs" > "$work/jobs.next"
mv "$work/jobs.next" "$work/jobs"
run_ci_ok "$failed_typecheck"
kept_a_failure "with step 199 out of the record"

echo "case: ci-ok.sh reads the jobs of the run's latest attempt"
# The jobs route lists the latest attempt's jobs (filter=latest), so a job of the same name that an
# earlier attempt ran is no job of this verdict: typecheck failed of itself.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
run_ci_ok "$failed_typecheck"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" \
  "$(contains "$out" '^typecheck: failure (selected: needs.changes.outputs.typecheck is true)$')"
check "having read the latest attempt's jobs" "$(is "$(calls 'jobs?filter=latest&per_page=30')" 1)"

saved_selected_by=$selected_by
saved_pull_request_only=$pull_request_only
saved_merge_group_only=$merge_group_only

echo "case: lost runner form 2 reads as cancelled"
# Job 143030674554, `dispatch-browser / shard (3)` of a merge-group run, whose runner was shut
# down while it started its containers, as GitHub recorded it: conclusion `failure`, step
# "Initialize containers" `cancelled` and no step `failure`; one failure annotation, "The
# operation was canceled."; and a log whose last error lines are the runner's shutdown message
# and that cancel, with no exit-code line. ci-ok judges it through its caller, dispatch-browser.
selected_by='{"dispatch-browser": "dispatch_browser"}'
pull_request_only='[]'
merge_group_only='[]'
browser_needs=$(needs success '{"dispatch_browser": "true"}' success dispatch-browser=failure)
fixture_job 143030674554
run_ci_ok "$browser_needs" merge_group
check "fails, since a selected job that did not succeed fails whichever it is" "$(is "$status" 1)"
check "reads the shard's caller as cancelled" \
  "$(contains "$out" '^dispatch-browser: cancelled (selected: needs.changes.outputs.dispatch_browser is true)$')"
check "says a runner shutdown cut it off" "$(contains "$out" 'a runner shutdown cut this one off')"
check "having read the job's log" "$(is "$(calls 'actions/jobs/143030674554/logs')" 1)"
# Stated mutation: step 2, "Initialize containers", concluded `failure`.
fixture_job 143030674554 '.steps |= map(if .number == 2 then .conclusion = "failure" else . end)'
run_ci_ok "$browser_needs" merge_group
check "with one step failure it stays a failure" \
  "$(contains "$out" '^dispatch-browser: failure (selected: needs.changes.outputs.dispatch_browser is true)$')"
# Stated mutation: the shutdown line taken out of the log.
fixture_job 143030674554
grep -v -F 'The runner has received a shutdown signal' "$fixtures/job-143030674554.log" > "$work/log.143030674554"
run_ci_ok "$browser_needs" merge_group
check "with a log that holds no shutdown line it stays a failure" \
  "$(contains "$out" '^dispatch-browser: failure (selected: needs.changes.outputs.dispatch_browser is true)$')"
# GitHub refuses the log at every attempt: a read that did not happen is no evidence.
fixture_job 143030674554
touch "$work/log.143030674554.refused"
run_ci_ok "$browser_needs" merge_group
check "with a log GitHub refused at every attempt it stays a failure" \
  "$(contains "$out" '^dispatch-browser: failure (selected: needs.changes.outputs.dispatch_browser is true)$')"
check "and warns that the log could not be read" \
  "$(contains "$out" '::warning::GitHub refused the log of job 143030674554 at every attempt gh-read.sh made')"

echo "case: lost runner form 3 reads as cancelled"
# Job 140956701409, `daemon-go / daemon-go-race (leg 4)` of a merge-group run, whose runner the
# service stopped hearing from, as GitHub recorded it: conclusion `failure` and no step listed,
# one failure annotation that starts "The hosted runner lost communication with the server.",
# and a logs read that answered 404 (BlobNotFound). ci-ok judges it through its caller,
# daemon-go, and form 3 reads no log, so the 404 refuses nothing.
selected_by='{"daemon-go": "daemon_go_tests"}'
pull_request_only='[]'
merge_group_only='[]'
daemon_needs=$(needs success '{"daemon_go_tests": "true"}' success daemon-go=failure)
fixture_job 140956701409
run_ci_ok "$daemon_needs" merge_group
check "fails, since a selected job that did not succeed fails whichever it is" "$(is "$status" 1)"
check "reads the leg's caller as cancelled" \
  "$(contains "$out" '^daemon-go: cancelled (selected: needs.changes.outputs.daemon_go_tests is true)$')"
check "says a runner shutdown cut it off" "$(contains "$out" 'a runner shutdown cut this one off')"
check "having read no log" "$(is "$(calls '/logs')" 0)"
# Stated mutation: the record lists the step the runner was lost in, `in_progress` with no
# conclusion, as a fresh record shows it (docs/testing.md, "A CI job that failed with no log at
# all").
set_up='{"number": 1, "name": "Set up job", "status": "completed", "conclusion": "success", "started_at": "2026-11-28T11:01:26Z", "completed_at": "2026-11-28T11:01:28Z"}'
fixture_job 140956701409 ".steps = [$set_up, {number: 2, name: \"Run go test -race\", status: \"in_progress\", conclusion: null, started_at: \"2026-11-28T11:01:28Z\", completed_at: null}]"
run_ci_ok "$daemon_needs" merge_group
check "with a step in_progress and no conclusion it reads as cancelled too" \
  "$(contains "$out" '^daemon-go: cancelled (selected: needs.changes.outputs.daemon_go_tests is true)$')"
# Stated mutation: the record lists one step that concluded `failure`.
fixture_job 140956701409 ".steps = [$set_up, {number: 2, name: \"Run go test -race\", status: \"completed\", conclusion: \"failure\", started_at: \"2026-11-28T11:01:28Z\", completed_at: \"2026-11-28T11:46:20Z\"}]"
run_ci_ok "$daemon_needs" merge_group
check "with one step failure it stays a failure" \
  "$(contains "$out" '^daemon-go: failure (selected: needs.changes.outputs.daemon_go_tests is true)$')"
# Stated mutation: keep the empty steps list, but replace the lost-communication annotation.
fixture_job 140956701409
annotations 'daemon-go / daemon-go-race (leg 4)' 'The operation was canceled.'
run_ci_ok "$daemon_needs" merge_group
check "with empty steps and a different annotation it stays a failure" \
  "$(contains "$out" '^daemon-go: failure (selected: needs.changes.outputs.daemon_go_tests is true)$')"

selected_by=$saved_selected_by
pull_request_only=$saved_pull_request_only
merge_group_only=$saved_merge_group_only

# A job split into legs is judged through its caller. ci-ok needs the ci.yaml job that calls the
# legs' file, and GitHub gives that job the combined result of every job the file ran: a job that
# failed or was cancelled fails the call, and a job its own `if:` skipped fails nothing. So a
# leg's result reaches ci-ok whole when the legs are jobs of the called file and no job of that
# file carries an `if:` of its own. No job of the file waits for the legs to pass their result
# on: such a job's only work is a test of `needs.*.result`, and it costs a second wait for a
# runner between the last leg and ci-ok (.github/ci-notes/ci.md#a-job-split-into-legs-is-judged-through-its-caller).
# Each case below takes one caller as ci.yaml calls it, the classes ci-ok-classes.sh reads off
# ci.yaml, and one leg of the file, named as GitHub names its check run.
# gate_facts <caller> <legs job> <removed job>: one line of facts read off ci.yaml and the file the
# caller calls: whether ci-ok needs the caller, the file, the job ids of the file that carry an
# `if:`, whether the removed job is still in it, and the check run of the legs job's first leg.
gate_facts() {
  python3 - "$script_dir/../workflows" "$1" "$2" "$3" <<'PY'
import pathlib, sys, yaml
root, caller, legs, removed = pathlib.Path(sys.argv[1]).resolve(), *sys.argv[2:]
ci = yaml.safe_load((root / "ci.yaml").read_text())
jobs = ci["jobs"]
needed = caller in (jobs["ci-ok"].get("needs") or [])
uses = str(jobs[caller].get("uses", ""))
called = yaml.safe_load((root.parent.parent / uses.removeprefix("./")).read_text())["jobs"]
with_if = ",".join(sorted(j for j, job in called.items() if "if" in (job or {}))) or "none"
first = (called[legs].get("strategy") or {}).get("matrix", {}).get("leg", [None])[0]
leg = f"{caller} / " + str(called[legs]["name"]).replace("${{ matrix.leg }}", str(first))
print(f"needed={needed}|file={uses}|if={with_if}|removed_present={removed in called}|leg={leg}")
PY
}

# run_real_classes <caller> <caller result>: ci-ok.sh over a pull request's NEEDS in which
# `changes` selected the caller's output alone, every job ci-ok-classes.sh says runs on every
# change succeeded, the caller ended with the result given, every other job its output selects
# succeeded, and every job no output selected was skipped.
run_real_classes() {
  local caller=$1 result=$2 classes needs_json
  classes=$("$script_dir/ci-ok-classes.sh" "$script_dir/../workflows/ci.yaml")
  needs_json=$(jq -c --arg caller "$caller" --arg result "$result" '
    . as $classes | $classes.selected_by[$caller] as $out
    | {changes: {result: "success",
                 outputs: (reduce ($classes.selected_by[]) as $o ({}; .[$o] = "false") | .[$out] = "true")}}
    | reduce ($classes.always_run[] | select(. != "changes")) as $j (.; .[$j] = {result: "success", outputs: {}})
    | reduce ($classes.selected_by | to_entries[]) as $e (.; .[$e.key] = {outputs: {}, result:
        (if $e.key == $caller then $result elif $e.value == $out then "success" else "skipped" end)})
  ' <<<"$classes")
  : > "$work/step-summary"
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
    GH_RETRY_SECONDS=0 NEEDS=$needs_json EVENT=pull_request \
    SELECTED_BY="$(jq -c .selected_by <<<"$classes")" \
    PULL_REQUEST_ONLY="$(jq -c .pull_request_only <<<"$classes")" \
    MERGE_GROUP_ONLY="$(jq -c .merge_group_only <<<"$classes")" \
    REQUEST_ONLY="$(jq -c '.request_only // {}' <<<"$classes")" \
    ALWAYS_RUN="$(jq -c .always_run <<<"$classes")" RUNNER_TEMP="$work/runner-temp" \
    GITHUB_STEP_SUMMARY="$work/step-summary" "$script_dir/ci-ok.sh" 2>&1)
  status=$?
  set -e
  output=$(jq -r --arg caller "$caller" '.selected_by[$caller]' <<<"$classes")
}

# The six jobs that only passed their legs' result on, each with the caller ci-ok judges it
# through and the legs job it waited for.
for gate in envoy-go:envoy-go-legs:envoy-go daemon-go:daemon-go-legs:daemon-go \
  daemon-go:daemon-go-race-legs:daemon-go-race envoy-go-race:envoy-go-race-legs:envoy-go-race \
  envoy-go-race-api:envoy-go-race-api-legs:envoy-go-race-api \
  envoy-go-race-docs:envoy-go-race-docs-legs:envoy-go-race-docs; do
  IFS=: read -r caller legs removed <<<"$gate"
  facts=$(gate_facts "$caller" "$legs" "$removed")
  leg=${facts##*|leg=}
  echo "case: a failing leg of $removed fails ci-ok through $caller, with no job between them"
  check "ci-ok needs $caller" "$(contains "$facts" '^needed=True|')"
  check "the file $caller calls holds no job $removed" "$(contains "$facts" '|removed_present=False|')"
  check "no job of that file carries an if:, so none can end skipped while the call runs" \
    "$(contains "$facts" '|if=none|')"
  jobs_list changes=success lint=success "$leg" "${leg% (leg 1)} (leg 2)=success"
  annotations "$leg" 'Process completed with exit code 1.'
  run_real_classes "$caller" failure
  check "fails" "$(is "$status" 1)"
  check "names $caller's failure" \
    "$(contains "$out" "^$caller: failure (selected: needs.changes.outputs.$output is true)\$")"
  check "says the job failed" \
    "$(contains "$out" 'a selected job must succeed, and this one failed: its log says what broke$')"

  echo "case: a leg of $removed the platform killed reads as a runner shutdown of $caller"
  jobs_list changes=success lint=success "$leg" "${leg% (leg 1)} (leg 2)=success"
  annotations "$leg" "${shutdown_lines[@]}"
  shutdown_log "$leg"
  run_real_classes "$caller" failure
  check "fails" "$(is "$status" 1)"
  check "reads $caller as cancelled" \
    "$(contains "$out" "^$caller: cancelled (selected: needs.changes.outputs.$output is true)\$")"
  check "says a runner shutdown cut it off" "$(contains "$out" 'a runner shutdown cut this one off')"

  echo "case: control, every leg of $removed passed"
  jobs_list changes=success lint=success "$leg=success" "${leg% (leg 1)} (leg 2)=success"
  run_real_classes "$caller" success
  check "passes" "$(is "$status" 0)"
done

# The replacement cases. Each is a merge-group run on which a job was cancelled from outside its
# run, or ended by a lost runner, and the lines are those ci-ok-replace.sh's last `wait` leaves for
# the state the case names (rows WK1 to WK22 of
# .github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states); ids from 4711 up are replacement runs.
saved_selected_by=$selected_by
saved_pull_request_only=$pull_request_only
saved_merge_group_only=$merge_group_only

pass_line='changes and lint succeeded, every job changes selected succeeded, and every other job succeeded or was skipped'

# typecheck cancelled from outside (CL7), every other job at its own conclusion: worker-image, a
# merge-group-only job its output selects on this merge group, succeeded.
lost_typecheck=$(needs success "$selects" success typecheck=cancelled envoy-client=skipped worker-image=success docs=skipped)

echo "case: a replaced job takes the replacement's result"
# typecheck's replacement run 4711 completed with every owed job ended (WK12): its line says
# `typecheck replaced <conclusion> 4711`.
jobs_list changes=success lint=success typecheck=cancelled envoy-client=skipped worker-image=success docs=skipped
run_ci_ok "$lost_typecheck" merge_group
check "with no replacements file it fails" "$(is "$status" 1)"
check "and calls typecheck cut off" \
  "$(contains "$out" '^::error::typecheck ended cancelled, but changes selected it .*a cancellation here is the job cut off')"
replacements
run_ci_ok "$lost_typecheck" merge_group
check "with an empty replacements file it fails" "$(is "$status" 1)"
check "and still calls typecheck cut off" \
  "$(contains "$out" '^::error::typecheck ended cancelled, but changes selected it .*a cancellation here is the job cut off')"
replacements 'typecheck|replaced|success|4711'
run_ci_ok "$lost_typecheck" merge_group
check "passes on the replacement's success" "$(is "$status" 0)"
check "prints typecheck's result as replacement run 4711's" \
  "$(has_line "$out" 'typecheck: success (selected: needs.changes.outputs.typecheck is true; the result of replacement run 4711)')"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"
for conclusion in failure cancelled; do
  replacements "typecheck|replaced|$conclusion|4711"
  run_ci_ok "$lost_typecheck" merge_group
  check "a replacement whose typecheck ended $conclusion fails" "$(is "$status" 1)"
  check "and prints typecheck $conclusion" \
    "$(has_line "$out" "typecheck: $conclusion (selected: needs.changes.outputs.typecheck is true; the result of replacement run 4711)")"
  check "and names typecheck's $conclusion" "$(contains "$out" "^::error::typecheck ended $conclusion, but changes selected it")"
done

echo "case: a replaced changes takes the replacement's outputs"
# changes was cancelled from outside (WK20): the run before has no outputs of it, and each job
# whose if: tests one skipped. Its replacement run 4712 completed, its changes selected typecheck,
# worker-image and docs (REPLACED_CHANGES), worker-image ran there (a merge-group-only job the
# replacement runs by its replacement term), and every judged job is owed, so each has a line.
jobs_list changes=cancelled lint=success typecheck=skipped envoy-client=skipped worker-image=skipped docs=skipped
lost_changes=$(needs cancelled '{}' success typecheck=skipped envoy-client=skipped worker-image=skipped docs=skipped)
# replaced_lines <docs conclusion>: the line of every judged job, docs ending as given.
replaced_lines() {
  replacements 'changes|replaced|success|4712' 'lint|replaced|success|4712' 'typecheck|replaced|success|4712' \
    'envoy-client|replaced|skipped|4712' 'worker-image|replaced|success|4712' "docs|replaced|$1|4712"
}
run_ci_ok "$lost_changes" merge_group
check "with no replacement files it fails" "$(is "$status" 1)"
check "and names changes' cancel" "$(contains "$out" '^::error::changes ended cancelled; it selects the jobs')"
replaced_changes success "$selects_docs"
replaced_lines success
run_ci_ok "$lost_changes" merge_group
check "passes on the replacement's results" "$(is "$status" 0)"
check "prints changes' result as replacement run 4712's" "$(has_line "$out" 'changes: success (the result of replacement run 4712)')"
check "selects docs by the replacement's outputs" \
  "$(has_line "$out" 'docs: success (selected: needs.changes.outputs.docs is true; the result of replacement run 4712)')"
replaced_changes success "$selects_docs"
replaced_lines skipped
run_ci_ok "$lost_changes" merge_group
check "a job the replacement's outputs select that skipped fails" "$(is "$status" 1)"
check "and is named as selected by those outputs" \
  "$(contains "$out" '^::error::docs ended skipped, but changes selected it (needs.changes.outputs.docs is true)')"
# The same lines with no REPLACED_CHANGES: changes' line says replaced, and nothing gives the
# replacement's selection, so the run before's empty outputs would accept docs' skip.
replaced_lines skipped
run_ci_ok "$lost_changes" merge_group
check "with no replaced-changes file, a replaced changes is no pass" "$(is "$status" 1)"
check "and the error says its selection is unknown" \
  "$(has_line "$out" '::error::changes takes its result from replacement run 4712, and no replaced-changes.json gives that run'"'"'s outputs, so the replacement'"'"'s selection is unknown and changes is no pass')"
mkdir -p "$work/runner-temp/ci-ok-replace"
echo '{"result": "success"}' > "$work/runner-temp/ci-ok-replace/replaced-changes.json"
replaced_lines success
run_ci_ok "$lost_changes" merge_group
check "a replaced-changes file with no outputs fails the verdict" "$(is "$status" 1)"
check "and names the file" \
  "$(contains "$out" '^::error::.*/ci-ok-replace/replaced-changes.json is not one JSON object of the replaced changes')"

echo "case: an upstream outside cancel that recovers"
# ci-images was cancelled from outside (CL7); its consumers tool-fallback and tool-fallback-arm
# ended `failure` on the marker their wait writes (CL9), so they are lost jobs of ci-images' work.
# The replacement run 4713 ran ci-images and both consumers, and each succeeded (WK12).
selected_by='{"ci-images": "ci_images", "tool-fallback": "tool_fallback", "tool-fallback-arm": "tool_fallback"}'
pull_request_only='[]'
merge_group_only='[]'
# upstream_jobs: this run's jobs, the consumers with the marker as their one failure annotation.
upstream_jobs() {
  jobs_list changes=success lint=success ci-images=cancelled tool-fallback tool-fallback-arm
  annotations tool-fallback 'cancelled from outside, upstream: ci-images'
  annotations tool-fallback-arm 'cancelled from outside, upstream: ci-images'
}
upstream_jobs
upstream_needs=$(needs success '{"ci_images": "true", "tool_fallback": "true"}' success \
  ci-images=cancelled tool-fallback=failure tool-fallback-arm=failure)
run_ci_ok "$upstream_needs" merge_group
check "with no replacements file it fails" "$(is "$status" 1)"
check "and calls ci-images cut off" \
  "$(contains "$out" '^::error::ci-images ended cancelled, but changes selected it .*a cancellation here is the job cut off')"
check "and keeps each consumer a failure" \
  "$(has_line "$out" 'tool-fallback: failure (selected: needs.changes.outputs.tool_fallback is true)')"
replacements 'ci-images|replaced|success|4713' 'tool-fallback|replaced|success|4713' 'tool-fallback-arm|replaced|success|4713'
run_ci_ok "$upstream_needs" merge_group
check "passes on the replacement's results" "$(is "$status" 0)"
check "prints ci-images as replacement run 4713's success" \
  "$(has_line "$out" 'ci-images: success (selected: needs.changes.outputs.ci_images is true; the result of replacement run 4713)')"
check "and each consumer" \
  "$(has_line "$out" 'tool-fallback-arm: success (selected: needs.changes.outputs.tool_fallback is true; the result of replacement run 4713)')"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"

echo "case: two cancels then a success"
# ci-images was cancelled from outside in the merge-group run and again in replacement run 4716,
# and both times its consumers ended on the marker; attempt 2 is run 4717 (WK14). While 4717 runs
# the lines say `replacing 4717`, and once it completed with every job passing, `replaced`.
upstream_jobs
replacements 'ci-images|replacing|4717' 'tool-fallback|replacing|4717' 'tool-fallback-arm|replacing|4717'
run_ci_ok "$upstream_needs" merge_group
check "while replacement 2 runs it fails" "$(is "$status" 1)"
check "and names replacement 2 as not completed" \
  "$(has_line "$out" '::error::ci-images had not ended when this verdict was reached: its replacement run 4717 had not completed; a job that did not complete never counts as a pass')"
replacements 'ci-images|replaced|success|4717' 'tool-fallback|replaced|success|4717' 'tool-fallback-arm|replaced|success|4717'
run_ci_ok "$upstream_needs" merge_group
check "passes once replacement 2 succeeded" "$(is "$status" 0)"
check "taking ci-images' result from replacement 2" \
  "$(has_line "$out" 'ci-images: success (selected: needs.changes.outputs.ci_images is true; the result of replacement run 4717)')"
check "and the consumers'" \
  "$(has_line "$out" 'tool-fallback: success (selected: needs.changes.outputs.tool_fallback is true; the result of replacement run 4717)')"

echo "case: the third cancel fails and names it"
# ci-images was cancelled from outside a third time, in attempt 2 (WK15).
upstream_jobs
third='the third cancel from outside of ci-images in this group'
replacements "ci-images|no-replacement|$third" "tool-fallback|no-replacement|$third" "tool-fallback-arm|no-replacement|$third"
run_ci_ok "$upstream_needs" merge_group
check "fails" "$(is "$status" 1)"
check "names the third cancel for ci-images" \
  "$(has_line "$out" "::error::ci-images is a failure of this group, and no replacement run will judge it: $third")"
check "and for each consumer" \
  "$(has_line "$out" "::error::tool-fallback-arm is a failure of this group, and no replacement run will judge it: $third")"
check "prints no pass line" "$(is "$(contains "$out" 'succeeded, every job changes selected succeeded')" false)"

echo "case: a replaced caller judges every leaf the replacement ran"
# dispatch-browser / shard (3) lost its runner (form 2, job 143030674554 as GitHub recorded it),
# so the work is dispatch-browser's and every job of the caller is owed: replacement run 4714 ran
# dashboard, the six legs of shard and merge, and the lines name each leaf by its own name.
selected_by='{"dispatch-browser": "dispatch_browser", "dispatch-browser-pr": "dispatch_browser_pr"}'
pull_request_only='["dispatch-browser-pr"]'
merge_group_only='[]'
browser_needs=$(needs success '{"dispatch_browser": "true", "dispatch_browser_pr": "false"}' success \
  dispatch-browser=failure dispatch-browser-pr=skipped)
browser_leaves=('dispatch-browser / dashboard' 'dispatch-browser / shard (1)' 'dispatch-browser / shard (2)'
  'dispatch-browser / shard (3)' 'dispatch-browser / shard (4)' 'dispatch-browser / shard (5)'
  'dispatch-browser / shard (6)' 'dispatch-browser / merge')
# browser_lines [<leaf>=<state and fields>]...: sets leaf_lines, a line for each leaf, `replaced
# success 4714` unless given, the given one's fields separated by `|`.
browser_lines() {
  local leaf spec state
  leaf_lines=()
  for leaf in "${browser_leaves[@]}"; do
    state='replaced|success|4714'
    for spec in "$@"; do [ "${spec%%=*}" != "$leaf" ] || state=${spec#*=}; done
    leaf_lines+=("$leaf|$state")
  done
}
fixture_job 143030674554
run_ci_ok "$browser_needs" merge_group
check "with no replacements file it fails, reading the lost runner" \
  "$(has_line "$out" 'dispatch-browser: cancelled (selected: needs.changes.outputs.dispatch_browser is true)')"
browser_lines
replacements "${leaf_lines[@]}"
run_ci_ok "$browser_needs" merge_group
check "passes when every leaf of the replacement succeeded" "$(is "$status" 0)"
check "prints the caller's result as replacement run 4714's" \
  "$(has_line "$out" 'dispatch-browser: success (selected: needs.changes.outputs.dispatch_browser is true; the result of replacement run 4714)')"
check "and gives none of its leaves' lines to dispatch-browser-pr" \
  "$(has_line "$out" 'dispatch-browser-pr: skipped (not selected: needs.changes.outputs.dispatch_browser_pr is false)')"
browser_lines 'dispatch-browser / shard (2)=replaced|skipped|4714'
replacements "${leaf_lines[@]}"
run_ci_ok "$browser_needs" merge_group
check "a skipped leaf counts as GitHub counts it" "$(is "$status" 0)"
browser_lines 'dispatch-browser / shard (4)=replaced|failure|4714'
replacements "${leaf_lines[@]}"
run_ci_ok "$browser_needs" merge_group
check "a failed leaf fails the caller" "$(is "$status" 1)"
check "and names the caller's failure" "$(contains "$out" '^::error::dispatch-browser ended failure, but changes selected it')"
browser_lines 'dispatch-browser / shard (4)=replaced|cancelled|4714'
replacements "${leaf_lines[@]}"
run_ci_ok "$browser_needs" merge_group
check "a cancelled leaf fails the caller as cancelled" \
  "$(has_line "$out" 'dispatch-browser: cancelled (selected: needs.changes.outputs.dispatch_browser is true; the result of replacement run 4714)')"
check "with status 1" "$(is "$status" 1)"
browser_lines 'dispatch-browser / shard (4)=no-replacement|replacement run 4714 did not run dispatch-browser / shard (4)'
replacements "${leaf_lines[@]}"
run_ci_ok "$browser_needs" merge_group
check "a leaf the replacement did not run fails the caller beside seven that succeeded" "$(is "$status" 1)"
check "and names it" \
  "$(has_line "$out" '::error::dispatch-browser is a failure of this group, and no replacement run will judge it: replacement run 4714 did not run dispatch-browser / shard (4)')"
browser_lines 'dispatch-browser / shard (4)=replacing|4714'
replacements "${leaf_lines[@]}"
run_ci_ok "$browser_needs" merge_group
check "a leaf still replacing beside seven replaced leaves keeps the caller unfinished" "$(is "$status" 1)"
check "and names the replacement" \
  "$(contains "$out" '^::error::dispatch-browser had not ended when this verdict was reached: its replacement run 4714 had not completed')"
# The run before listed the caller under its own name, skipped (WK12): one more line for it.
browser_lines
replacements 'dispatch-browser|replaced|success|4714' "${leaf_lines[@]}"
run_ci_ok "$browser_needs" merge_group
check "a line under the caller's own name is the caller's" "$(is "$status" 0)"
# dispatch-browser-pr starts with dispatch-browser but is not one of its leaves.
browser_lines
replacements "${leaf_lines[@]}" 'dispatch-browser-pr / alone|replaced|failure|4714'
run_ci_ok "$browser_needs" merge_group
check "a line of dispatch-browser-pr's job is not dispatch-browser's" \
  "$(has_line "$out" 'dispatch-browser: success (selected: needs.changes.outputs.dispatch_browser is true; the result of replacement run 4714)')"
check "and fails dispatch-browser-pr alone" "$(is "$(errors_of)" dispatch-browser-pr)"

echo "case: a sibling failure after the dispatch fails the group"
# The run before: dispatch-browser / shard (3) lost its runner (form 2) and its work was dispatched;
# the replacement passed every leaf while shard (5) still ran, so the lines stayed `replacing`
# (WK12b); then shard (5) failed on its own (stated mutation: a copy of job 143030674554 under
# that name, its step "Initialize containers" `failure`), and on that read every line of an ended
# job became `no-replacement`, "the group fails already: dispatch-browser / shard (5) failed"
# (WK22).
fixture_job 143030674554 '., (.id = 143030674555 | .name = "dispatch-browser / shard (5)"
  | .steps |= map(if .number == 2 then .conclusion = "failure" else . end))'
run_ci_ok "$browser_needs" merge_group
check "with no replacements file it fails" "$(is "$status" 1)"
check "and keeps the caller a failure" \
  "$(has_line "$out" 'dispatch-browser: failure (selected: needs.changes.outputs.dispatch_browser is true)')"
sibling='the group fails already: dispatch-browser / shard (5) failed'
browser_lines
for leaf in "${!leaf_lines[@]}"; do leaf_lines[leaf]="${browser_leaves[leaf]}|no-replacement|$sibling"; done
replacements "${leaf_lines[@]}"
run_ci_ok "$browser_needs" merge_group
check "fails" "$(is "$status" 1)"
check "names the sibling's failure as the cause" \
  "$(has_line "$out" "::error::dispatch-browser is a failure of this group, and no replacement run will judge it: $sibling")"
# Stated mix: every leaf but shard (5) keeps its `replaced success` line.
browser_lines "dispatch-browser / shard (5)=no-replacement|$sibling"
replacements "${leaf_lines[@]}"
run_ci_ok "$browser_needs" merge_group
check "a no-replacement leaf beside seven replaced ones still fails the caller" "$(is "$status" 1)"
check "and names the sibling's failure" \
  "$(has_line "$out" "::error::dispatch-browser is a failure of this group, and no replacement run will judge it: $sibling")"

echo "case: a lost leg skipped in the replacement beside a passing sibling fails"
# daemon-go / daemon-go (leg 1) was cancelled from outside (CL7) and leg 2 succeeded. Replacement
# run 4715 lists leg 1 skipped and leg 2 success: a lost job a replacement skips did not run, so
# leg 1's line is `no-replacement` (WK13). Leg 2 keeps a `replaced success` line here (a stated
# mix: ci-ok-replace.sh makes it `no-replacement` on that read too, WK22), so the caller's verdict
# holds to the `no-replacement` line whatever its other leaves say.
selected_by='{"daemon-go": "daemon_go_tests"}'
pull_request_only='[]'
merge_group_only='[]'
jobs_list changes=success lint=success 'daemon-go / daemon-go (leg 1)=cancelled' 'daemon-go / daemon-go (leg 2)=success'
legs_needs=$(needs success '{"daemon_go_tests": "true"}' success daemon-go=cancelled)
leg_one='replacement run 4715 did not run daemon-go / daemon-go (leg 1)'
replacements "daemon-go / daemon-go (leg 1)|no-replacement|$leg_one" 'daemon-go / daemon-go (leg 2)|replaced|success|4715'
run_ci_ok "$legs_needs" merge_group
check "fails" "$(is "$status" 1)"
check "judges daemon-go a failure" \
  "$(has_line "$out" 'daemon-go: failure (selected: needs.changes.outputs.daemon_go_tests is true; no replacement run gave it a result)')"
check "names the leg the replacement did not run" \
  "$(has_line "$out" "::error::daemon-go is a failure of this group, and no replacement run will judge it: $leg_one")"
replacements 'daemon-go / daemon-go (leg 1)|replaced|success|4715' 'daemon-go / daemon-go (leg 2)|replaced|success|4715'
run_ci_ok "$legs_needs" merge_group
check "control: with both legs replaced success it passes" "$(is "$status" 0)"

selected_by=$saved_selected_by
pull_request_only=$saved_pull_request_only
merge_group_only=$saved_merge_group_only
jobs_list changes=success lint=success typecheck=cancelled envoy-client=skipped worker-image=success docs=skipped

echo "case: a replacing job is no pass"
# typecheck's replacement run 4718 had not completed. That holds as well for a typecheck that
# succeeded in the run before and is owed (a job the work owes is judged again by the replacement),
# and for a group whose record was never uploaded, so no replacement run of it was dispatched.
replacements 'typecheck|replacing|4718'
run_ci_ok "$lost_typecheck" merge_group
check "fails" "$(is "$status" 1)"
check "judges typecheck a failure" \
  "$(has_line "$out" 'typecheck: failure (selected: needs.changes.outputs.typecheck is true; no replacement run gave it a result)')"
check "prints no pass line" "$(is "$(has_line "$out" "$pass_line")" false)"
replacements 'typecheck|replacing|4718'
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)" merge_group
check "a typecheck that succeeded in the run before is no pass while its replacement runs" "$(is "$status" 1)"
replacements 'typecheck|upload|/runner/temp/ci-ok-replace-state/merge-group-work'
run_ci_ok "$lost_typecheck" merge_group
check "a job whose record was not uploaded fails" "$(is "$status" 1)"
check "and says no replacement run was dispatched" \
  "$(has_line "$out" '::error::typecheck had not ended when this verdict was reached: the record of its group in /runner/temp/ci-ok-replace-state/merge-group-work was not uploaded, so no replacement run of it was dispatched; a job that did not complete never counts as a pass')"

echo "case: a replacement still running at the group's age fails and names it"
# The wait reached the group's age while typecheck's replacement run 4719 ran (WK21).
replacements 'typecheck|replacing|4719'
run_ci_ok "$lost_typecheck" merge_group
check "fails" "$(is "$status" 1)"
check "names replacement run 4719" \
  "$(has_line "$out" '::error::typecheck had not ended when this verdict was reached: its replacement run 4719 had not completed; a job that did not complete never counts as a pass')"

echo "case: a dispatch that no listed run answered fails at the group's age and names it"
# GitHub accepted typecheck's dispatch with no run id, and no listed run answered it before the
# group's age ended the wait (WK8, WK21).
replacements 'typecheck|replacing|pending'
run_ci_ok "$lost_typecheck" merge_group
check "fails" "$(is "$status" 1)"
check "names the dispatch no listed run answered" \
  "$(has_line "$out" '::error::typecheck had not ended when this verdict was reached: GitHub accepted the dispatch of its replacement run, and no listed run answered that dispatch; a job that did not complete never counts as a pass')"

echo "case: a replacement that ran no owed job fails"
# Replacement run 4720 completed without listing typecheck (WK13).
replacements 'typecheck|no-replacement|replacement run 4720 did not run typecheck'
run_ci_ok "$lost_typecheck" merge_group
check "fails" "$(is "$status" 1)"
check "names the job the replacement did not run" \
  "$(has_line "$out" '::error::typecheck is a failure of this group, and no replacement run will judge it: replacement run 4720 did not run typecheck')"

echo "case: a replacement whose changes did not succeed fails the group"
# The lines of WK12c (a skipped changes, and no changes job) and of WK14b (a failed changes).
for cause in 'replacement run 4721: changes ended skipped' 'replacement run 4721 has no changes job' \
  'the group fails already: changes of replacement 4721 ended failure'; do
  replacements "typecheck|no-replacement|$cause"
  run_ci_ok "$lost_typecheck" merge_group
  check "fails on \"$cause\"" "$(is "$status" 1)"
  check "and names it" \
    "$(has_line "$out" "::error::typecheck is a failure of this group, and no replacement run will judge it: $cause")"
done

# no_replacement_case <cause> <line's cause>: the case of a no-replacement line for that cause, on
# typecheck.
no_replacement_case() {
  echo "case: no-replacement fails and names the cause: $1"
  replacements "typecheck|no-replacement|$2"
  run_ci_ok "$lost_typecheck" merge_group
  check "fails" "$(is "$status" 1)"
  check "judges typecheck a failure" \
    "$(has_line "$out" 'typecheck: failure (selected: needs.changes.outputs.typecheck is true; no replacement run gave it a result)')"
  check "names the cause" \
    "$(has_line "$out" "::error::typecheck is a failure of this group, and no replacement run will judge it: $2")"
  check "prints no pass line" "$(is "$(has_line "$out" "$pass_line")" false)"
}
no_replacement_case "ci.yaml declares no replaces-run input" \
  "ci.yaml of this group's tree declares no replaces-run, job or attempt input"
no_replacement_case "the upload of merge-group-work failed" 'the upload of merge-group-work failed'
no_replacement_case "GitHub refused the dispatch" \
  'GitHub refused the dispatch: 422 Unexpected inputs provided: ["replaces-run"]'
no_replacement_case "changes succeeded with no changes-outputs artifact" \
  'changes succeeded and run 41 has no changes-outputs artifact'

# unknown_base_producer <state>: run the real verdict on the work library's recorded jobs and
# transport stand-ins, isolated from this harness's variables and stand-ins. Print its lines
# unchanged, and keep its status, run id, states, dispatch count and record presence for checks.
unknown_base_producer() (
  wk_dir=$script_dir
  wk_root=$work/base-writer/$1
  # shellcheck source=.github/scripts/ci-ok-replace-work-test-lib.sh
  source "$wk_dir/ci-ok-replace-work-test-lib.sh"
  wk_case "unknown base: $1" > /dev/null
  if [ "$1" = outputs-base ]; then
    # Stated mutation: successful changes selected test, but its output base is empty.
    wk_before small
    wk_serve "$wk_fa"
    wk_before_artifact test=true base=
  else
    wk_changes_lost
    case $1 in
      base-read)
        # Stated mutation: every read of the artifact list answers HTTP 502.
        touch "$wk_root/gh/artifacts/$wk_run_id.refused"
        ;;
      base-download)
        # Stated mutation: the listed unexpired artifact's zip is refused at every attempt.
        wk_base_artifact 900201 2026-12-01T22:04:08Z "$wk_changes_base"
        rm "$wk_root/gh/zips/900201.zip"
        ;;
      base-file)
        # Stated mutation: the listed zip holds base.txt, not changes-base.txt.
        printf '%s\n' "$wk_changes_base" > "$wk_root/base.txt"
        wk_listed "$wk_run_id" 900201 changes-base 2026-12-01T22:04:08Z "$wk_root/base.txt" base.txt
        ;;
      base-sha)
        # Stated mutation: the listed base file holds no 40-character lower-case hex sha.
        wk_base_artifact 900201 2026-12-01T22:04:08Z not-a-commit
        ;;
    esac
  fi
  wk_verdict
  printf '%s\n' "$wk_out"
  printf '%s\n' "$wk_run_id" "$wk_status|$(wk_states)|$(wk_posts)|$(
    if [ -e "$wk_root/state/merge-group-work/merge-group-work.json" ]; then echo present; else echo absent; fi
  )" > "$work/base-proof"
)

# unknown_base_case <state> <description>: feed the producer's actual lines to ci-ok.sh, without
# translating their names, states or causes. Successful changes owes test; lost changes owns
# every judged job, so its own line must carry the failure into the consumer.
unknown_base_case() {
  local state=$1 run proof cause job=changes consumer_needs=$lost_changes
  local selected_by=$selected_by pull_request_only=$pull_request_only merge_group_only=$merge_group_only
  echo "case: no-replacement from writer to ci-ok: $2"
  unknown_base_producer "$state" > "$work/base-lines"
  {
    read -r run
    read -r proof
  } < "$work/base-proof"
  case $state in
    outputs-base)
      cause="changes succeeded on run $run with no base output, so the base it measured against is unknown"
      job=test
      selected_by='{"test": "test"}'
      pull_request_only='[]'
      merge_group_only='[]'
      consumer_needs=$(needs success '{"test": "true"}' success test=cancelled)
      ;;
    base-read) cause="the read of run $run's artifacts failed, so whether changes committed its base is unknown" ;;
    base-download) cause="the download of run $run's changes-base artifact failed, so the base changes committed is unknown" ;;
    base-file) cause="run $run's changes-base artifact holds no changes-base.txt, so the base changes committed is unknown" ;;
    base-sha) cause="the changes-base.txt of run $run holds no commit sha, so the base changes committed is unknown" ;;
  esac
  check "the producer exits 0 with only no-replacement lines, no dispatch and no record" \
    "$(is "$proof" '0|no-replacement|0|absent')"
  mkdir -p "$work/runner-temp/ci-ok-replace"
  cp "$work/base-lines" "$work/runner-temp/ci-ok-replace/replacements"
  run_ci_ok "$consumer_needs" merge_group
  check "the consumer fails" "$(is "$status" 1)"
  check "the consumer judges $job a failure with the producer's cause" \
    "$(has_line "$out" "::error::$job is a failure of this group, and no replacement run will judge it: $cause")"
  check "prints no pass line" "$(is "$(has_line "$out" "$pass_line")" false)"
  check "passes no job as a replacement" "$(is "$(contains "$out" 'the result of replacement run')" false)"
}
unknown_base_case outputs-base "changes succeeded with no base output"
unknown_base_case base-read "the read of the run's artifact list failed"
unknown_base_case base-download "a listed changes-base failed to download at every attempt"
unknown_base_case base-file "the changes-base holds no base file"
unknown_base_case base-sha "the changes-base's base file holds no commit sha"

# WK13b: the run before lost changes, and its replacement's changes succeeded with no
# changes-outputs artifact, so every judged job's line is `no-replacement` and no replaced-changes
# file is written.
no_artifact='replacement run 4722 has no changes-outputs artifact'
replacements "changes|no-replacement|$no_artifact" "lint|no-replacement|$no_artifact" \
  "typecheck|no-replacement|$no_artifact" "envoy-client|no-replacement|$no_artifact" \
  "worker-image|no-replacement|$no_artifact" "docs|no-replacement|$no_artifact"
run_ci_ok "$lost_changes" merge_group
check "a replacement's changes with no changes-outputs artifact fails" "$(is "$status" 1)"
check "and names the artifact for changes" \
  "$(has_line "$out" "::error::changes is a failure of this group, and no replacement run will judge it: $no_artifact")"
check "and passes no job of the work" "$(is "$(contains "$out" 'the result of replacement run')" false)"

echo "case: a group at f3f6e061's ci.yaml fails as today's verdict fails"
# The group's tree holds a ci.yaml that declares no replaces-run, job or attempt input, so
# ci-ok-replace.sh made no dispatch and wrote `no-replacement` naming them for the lost job (WK1).
# The verdict fails on the job that it fails on with no replacements file, and ci-ok.sh calls
# GitHub for nothing: the stand-in logs every call.
jobs_list changes=success lint=success typecheck=cancelled envoy-client=skipped worker-image=success docs=skipped
run_ci_ok "$lost_typecheck" merge_group
unreplaced_status=$status
unreplaced_errors=$(errors_of)
replacements "typecheck|no-replacement|ci.yaml of this group's tree declares no replaces-run, job or attempt input"
run_ci_ok "$lost_typecheck" merge_group
check "with no replacements file the verdict fails on typecheck" "$(is "$unreplaced_status:$unreplaced_errors" 1:typecheck)"
check "with the no-replacement line it fails too" "$(is "$status" 1)"
check "on the same job" "$(is "$(errors_of)" "$unreplaced_errors")"
check "names the missing inputs" \
  "$(has_line "$out" "::error::typecheck is a failure of this group, and no replacement run will judge it: ci.yaml of this group's tree declares no replaces-run, job or attempt input")"
check "calls GitHub for nothing" "$(is "$(calls '')" 0)"

echo "case: a line ci-ok.sh cannot read is no pass"
# typecheck ended `failure` because its runner was shut down (form 1). A line naming it in none of
# verdict's four shapes, a field of its left empty included, never stands for a replacement's
# success, alone or beside a readable one.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
annotations typecheck "${shutdown_lines[@]}"
shutdown_log typecheck
lost_runner=$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)
for line in 'typecheck|replaced|success' 'typecheck|replaced|success|' 'typecheck|replaced|success|4723|4724' \
  'typecheck|passed|success|4723' 'typecheck|replacing|' 'typecheck'; do
  replacements "$line"
  run_ci_ok "$lost_runner" merge_group
  check "fails on the line $(tr '|' ' ' <<<"$line")" "$(is "$status" 1)"
  check "and calls typecheck no pass" \
    "$(contains "$out" "^::error::typecheck has a line of ci-ok-replace.sh's verdict that ci-ok.sh cannot read, .*, so it is no pass\$")"
done
replacements 'typecheck|replaced|success|4723' 'typecheck / extra|replaced'
run_ci_ok "$lost_runner" merge_group
check "an unreadable leaf line beside a replaced success is no pass" "$(is "$status" 1)"
replacements 'typecheck|replaced|success|4723'
run_ci_ok "$lost_runner" merge_group
check "control: the readable line alone passes" "$(is "$status" 0)"

echo "case: GitHub refuses the jobs of this run"
# The read is tried three times and the verdict is reached without it: a read that did not
# happen is no evidence that the platform killed anything, so the failure stands as a failure
# and the warning says why the two could not be told apart.
rm -f "$work/jobs"
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" \
  "$(contains "$out" '^typecheck: failure (selected: needs.changes.outputs.typecheck is true)$')"
check "warns that it could not tell a shutdown from a failure" \
  "$(contains "$out" '::warning::GitHub refused the jobs of run 41 at every attempt gh-read.sh made')"

# A skip run (plan of INFRA-7844, D3 "What a skip starts", and the Trace row "R3: the head keeps one
# verdict"): its scope step wrote same_head_run, the id of another pull_request run at its head
# that does or did the work, so it starts only changes, pr-title, changelog-fragments and ci-ok, and
# lint, priority-conflicts and every work job are skipped. Its ci-ok concludes with the ci-ok job of
# that run, read through the jobs API (that run's latest attempt), and fails naming that run where
# its ci-ok has not completed or the read is refused at every attempt. Judged over the real
# ci.yaml's classes, on pull_request. That run's jobs are run 47555246836's, whose ci-ok succeeded
# (testdata/ci-pull-request-runs/jobs-ready.json), its ci-ok changed where a case says so.
# This run's own jobs, not commit-wide check runs: the shared reader uses the jobs route.
jobs_list changes=success lint=skipped
same_head_id=47562656293
# same_head_jobs <ci-ok status> <ci-ok conclusion>: the jobs read of run same_head_id answers its
# jobs with its ci-ok at that status and conclusion (a JSON value); `same_head_jobs refused`
# refuses the read at every attempt.
same_head_jobs() {
  rm -rf "$work/same-head" "$work/same-head-state"
  mkdir -p "$work/same-head" "$work/same-head-state"
  if [ "$1" = refused ]; then
    : > "$work/same-head/jobs-$same_head_id.refused"
    return 0
  fi
  jq --argjson id "$same_head_id" --arg status "$1" --argjson conclusion "$2" \
    'map(.run_id = $id | if .name == "ci-ok" then .status = $status | .conclusion = $conclusion
       | (if $status == "completed" then . else .completed_at = null end) else . end)' \
    "$script_dir/testdata/ci-pull-request-runs/jobs-ready.json" > "$work/same-head/jobs-$same_head_id.json"
}
# A skip run's NEEDS: changes succeeded and wrote same_head_run, and every job ci-ok needs skipped.
skip_run_needs=$(dispatch_needs success "{\"same_head_run\": \"$same_head_id\"}")
# run_skip_run <needs>: sets out, status and step_summary, as run_ci_ok does, for a pull_request
# run judged beside the real ci.yaml's classes.
run_skip_run() { run_real "$1" pull_request; }
# same_head_error <ERE>: an ::error:: line names run same_head_id and matches the ERE.
same_head_error() {
  { grep '^::error::' <<<"$out" || true; } | grep -E -- "\\b$same_head_id\\b" | grep -Eqi -- "$1" && echo true || echo false
}
# The control of the failing rows: a ci-ok.sh that passes a skip run whatever that run's ci-ok
# says, the real one with its exit taken away.
mkdir -p "$work/skip-run-passes"
printf '#!/usr/bin/env bash\n%q "$@"\nexit 0\n' "$script_dir/ci-ok.sh" > "$work/skip-run-passes/ci-ok.sh"
chmod +x "$work/skip-run-passes/ci-ok.sh"

echo "case: same_head_run names a run whose ci-ok succeeded: pass"
# Negative control: the same skip run judged by a ci-ok.sh that does not read same_head_run (its
# NEEDS without it), which fails it on lint's skip.
same_head_jobs completed '"success"'
run_skip_run "$skip_run_needs"
skip_passes=$( [ "$status" -eq 0 ] && echo true || echo false)
check "passes" "$skip_passes"
check "names that run, whose verdict it takes" "$(contains "$out" "\\b$same_head_id\\b")"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"
run_skip_run "$(dispatch_needs success '{}')"
check "negative control: a verdict that does not read same_head_run fails the skip run" \
  "$( [ "$skip_passes" = true ] && [ "$status" -ne 0 ] && echo true || echo false)"

echo "case: same_head_run names a run whose ci-ok failed: fail"
# Negative control: a ci-ok.sh that passes a skip run whatever that run's ci-ok says.
same_head_jobs completed '"failure"'
run_skip_run "$skip_run_needs"
skip_failed=$( [ "$status" -eq 1 ] && [ "$(same_head_error 'failure')" = true ] && echo true || echo false)
check "fails" "$(is "$status" 1)"
check "names that run and its ci-ok's failure" "$(same_head_error 'failure')"
ci_ok=$work/skip-run-passes/ci-ok.sh
run_skip_run "$skip_run_needs"
ci_ok=$script_dir/ci-ok.sh
check "negative control: a ci-ok.sh that passes the skip run whatever that run's ci-ok says passes it" \
  "$( [ "$skip_failed" = true ] && [ "$status" -eq 0 ] && echo true || echo false)"

echo "case: same_head_run names a run whose ci-ok has not completed: fail naming it"
# Negative control: a ci-ok.sh that passes a skip run whatever that run's ci-ok says.
same_head_jobs in_progress null
run_skip_run "$skip_run_needs"
skip_incomplete=$( [ "$status" -eq 1 ] && [ "$(same_head_error 'not completed|in_progress')" = true ] && echo true || echo false)
check "fails" "$(is "$status" 1)"
check "names that run, and that its ci-ok has not completed" "$(same_head_error 'not completed|in_progress')"
ci_ok=$work/skip-run-passes/ci-ok.sh
run_skip_run "$skip_run_needs"
ci_ok=$script_dir/ci-ok.sh
check "negative control: a ci-ok.sh that passes the skip run whatever that run's ci-ok says passes it" \
  "$( [ "$skip_incomplete" = true ] && [ "$status" -eq 0 ] && echo true || echo false)"

echo "case: the read of the run same_head_run names is refused at every attempt: fail"
# A verdict that fell back to the classes would fail too, on lint's skip, so the error must name the
# run and the refused read. Negative control: a ci-ok.sh that passes a skip run whatever that run's
# ci-ok says.
same_head_jobs refused
run_skip_run "$skip_run_needs"
skip_refused=$( [ "$status" -eq 1 ] && [ "$(same_head_error 'refused')" = true ] && echo true || echo false)
check "fails" "$(is "$status" 1)"
check "names that run and the refused read" "$(same_head_error 'refused')"
ci_ok=$work/skip-run-passes/ci-ok.sh
run_skip_run "$skip_run_needs"
ci_ok=$script_dir/ci-ok.sh
check "negative control: a ci-ok.sh that passes the skip run whatever that run's ci-ok says passes it" \
  "$( [ "$skip_refused" = true ] && [ "$status" -eq 0 ] && echo true || echo false)"

# The queue's replacement run (plan of INFRA-7844, D2 "The replacement's own verdict"): ci-ok.sh
# judges a job=<J> replacement in request mode, as a request, and a job=changes replacement as a
# merge group of its outputs, the jobs that run only on a pull request unselected. The outputs are
# those its scope step writes (ci-replacement.test.sh holds them): for job=test, requested_jobs,
# the recorded matched_filters, merge_group_base and the flags the record gives true; for
# job=changes, the outputs a merge group of the record's range computes, beside merge_group_base.
# The record is run 47251097814's (testdata/ci-replacement/zip-15805860071/merge-group-work.json).
replacement_record=$(cat "$script_dir/testdata/ci-replacement/zip-15805860071/merge-group-work.json")
replacement_test=$(jq -c '{requested_jobs: "[\"test\"]", matched_filters: .changes.outputs.matched_filters,
  merge_group_base: .base_sha, test: "true", go_notices: "true", dispatch_two_builds_go: "true"}' <<<"$replacement_record")
replacement_changes=$(jq -c --argjson record "$replacement_record" '. + {matched_filters: $record.changes.outputs.matched_filters,
  merge_group_base: $record.base_sha, ref_is_main: "false"}' <<<"$main_outputs")

echo "case: a job=test replacement whose test succeeded passes in request mode"
# Negative control: the copy of ci-ok.sh that reads no request, which fails the replacement on the
# skip of lint, a job that runs on every change.
run_request "$(dispatch_needs success "$replacement_test" test=success)"
replacement_passes=$( [ "$status" -eq 0 ] && echo true || echo false)
check "passes" "$replacement_passes"
check "prints test as requested" "$(contains "$out" '^test: success (requested)$')"
check "says the request ran test, and that no other job started" \
  "$(contains "$out" '^the request of test ran test, and no other job started$')"
control no-request-replacement ci-ok.sh "$request_mode" '| false as $request'
run_request "$(dispatch_needs success "$replacement_test" test=success)"
check "negative control: a copy of ci-ok.sh that reads no request fails it" \
  "$( [ "$replacement_passes" = true ] && [ "$status" -eq 1 ] && echo true || echo false)"
ci_ok=$script_dir/ci-ok.sh

echo "case: a job=test replacement whose test failed fails, naming test"
# Negative control: the copy of ci-ok.sh that logs a requested job's error, which passes it.
run_request "$(dispatch_needs success "$replacement_test" test=failure)"
replacement_fails=$( [ "$status" -eq 1 ] && [ "$(contains "$out" '^::error::test ended failure')" = true ] && echo true || echo false)
check "fails, naming test" "$replacement_fails"
control logs-requested-replacement ci-ok.sh "$requested_error" '["info", "\($job) ended \($result), but the request named it'
run_request "$(dispatch_needs success "$replacement_test" test=failure)"
check "negative control: a copy of ci-ok.sh that logs a requested job's error passes it" \
  "$( [ "$replacement_fails" = true ] && [ "$status" -eq 0 ] && echo true || echo false)"
ci_ok=$script_dir/ci-ok.sh

echo "case: a job=changes replacement is judged as a merge group of its outputs"
# Every job its outputs select succeeded, and those that run only on a pull request or only on a
# request naming them were skipped: it passes with today's pass line, the pull-request-only jobs read as
# unselected. One selected job skipped fails it, naming that job. Negative control: the copy of
# ci-ok.sh that reads a request off the event, which judges the replacement as a request that
# named nothing.
run_request "$(dispatch_needs success "$replacement_changes" "${main_results[@]}")"
changes_replacement_passes=$( [ "$status" -eq 0 ] && echo true || echo false)
check "passes" "$changes_replacement_passes"
check "with today's pass line" "$(contains "$out" "$today_pass")"
for job in $(jq -r '.[]' <<<"$(jq -c .pull_request_only <<<"$real_classes")"); do
  check "reads $job, which runs only on a pull request, as unselected" \
    "$(contains "$out" "^$job: skipped (not selected: it runs only on pull_request, and this run is workflow_dispatch)\$")"
done
typecheck_skipped=()
for result in "${main_results[@]}"; do
  [ "$result" = typecheck=success ] && typecheck_skipped+=(typecheck=skipped) || typecheck_skipped+=("$result")
done
run_request "$(dispatch_needs success "$replacement_changes" "${typecheck_skipped[@]}")"
check "a selected job skipped fails it, naming that job" \
  "$(is "$status|$(contains "$out" '^::error::typecheck ended skipped')" "1|true")"
control event-mode-replacement ci-ok.sh "$request_mode" '| ($event == "workflow_dispatch") as $request'
run_request "$(dispatch_needs success "$replacement_changes" "${main_results[@]}")"
check "negative control: a copy of ci-ok.sh that reads a request off the event fails it" \
  "$( [ "$changes_replacement_passes" = true ] && [ "$status" -eq 1 ] && echo true || echo false)"
ci_ok=$script_dir/ci-ok.sh

# R1 of INFRA-7844 (its plan's D1): dispatch-browser-pr and dispatch-references start only on a
# request naming them, so ci-ok judges a job of that kind only on a request, through
# requested_jobs, and never through selected_by: without that, a merge group, a scheduled run or a
# dispatch of main whose filter, or whose every-job selection, turns dispatch_browser_pr on would
# fail ci-ok on the job's skip. The jobs are read here off each `if:` of the real ci.yaml, never off
# ci-ok-classes.jq: an `if:` that holds the request term with the job's own id,
# `contains(needs.changes.outputs.requested_jobs, '"<id>"')`, as a conjunct of its own and not as the
# right side of a dispatch term's `||`.
r1_request_only=$(yq -o=json '.jobs' "$real_workflow" | jq -c 'to_entries | map(.key as $id
  | select(.value.if // "" | tostring | test("(?<![|][|] )contains[(]needs[.]changes[.]outputs[.]requested_jobs, \u0027\"" + $id + "\"\u0027[)]")) | .key)')
# run_without_request_only <needs> <event>: run_real over the classes with no request-only class:
# dispatch-browser-pr judged through selected_by by its output, as a program without the class
# reads a job whose if: tests that output and no event, the negative control of the cases below.
run_without_request_only() {
  local saved_selected_by=$selected_by saved_pull_request_only=$pull_request_only saved_request_only=$request_only
  local saved_merge_group_only=$merge_group_only
  selected_by=$(jq -c '.selected_by + {"dispatch-browser-pr": "dispatch_browser_pr"}' <<<"$real_classes")
  pull_request_only=$(jq -c '.pull_request_only - ["dispatch-browser-pr"]' <<<"$real_classes")
  merge_group_only=$(jq -c .merge_group_only <<<"$real_classes")
  request_only='{}'
  run_ci_ok "$1" "$2" "$(jq -c .always_run <<<"$real_classes")"
  selected_by=$saved_selected_by
  pull_request_only=$saved_pull_request_only
  merge_group_only=$saved_merge_group_only
  request_only=$saved_request_only
}
r1_not_run_line='not run at this head: dispatch-browser-pr (selected by paths, held back on a pull request; only a request naming it starts it, never the merge queue, and `gh workflow run ci.yaml --ref <branch> -f job=dispatch-browser-pr -f pull-request=<n> -f head-sha=<sha> -f issue=<key> -f check=<id>` runs it here only for a check that names it)'

echo "case: R1, the jobs of ci.yaml that start only on a request naming them are dispatch-browser-pr and dispatch-references"
check "read off each if: of ci.yaml" "$(is "$r1_request_only" '["dispatch-browser-pr","dispatch-references"]')"

echo "case: R1, a merge group, a schedule and a dispatch of main with dispatch_browser_pr true and dispatch-browser-pr skipped pass"
# Negative control: the classes without the request-only class (run_without_request_only), which
# fail each of the three on dispatch-browser-pr's skip.
for spec in "merge_group|a merge group|{}" "schedule|a schedule|{}" "workflow_dispatch|a dispatch of main|{\"ref_is_main\": \"true\"}"; do
  IFS='|' read -r event label extra <<<"$spec"
  r1_outputs=$(jq -nc --argjson extra "$extra" '{dispatch_browser_pr: "true", dispatch_references: "true", requested_jobs: ""} + $extra')
  r1_needs=$(dispatch_needs success "$r1_outputs" lint=success priority-conflicts=success)
  run_real "$r1_needs" "$event"
  check "$label: passes" "$(is "$status" 0)"
  check "$label: names no error of dispatch-browser-pr" "$(is "$(contains "$out" '^::error::dispatch-browser-pr')" false)"
  check "$label: says dispatch-browser-pr starts only on a request naming it" \
    "$(contains "$out" "^dispatch-browser-pr: skipped (not selected: it starts only on a request naming it, and this $event run is no request)\$")"
  run_without_request_only "$r1_needs" "$event"
  check "$label: negative control, the classes without the request-only class fail it on dispatch-browser-pr's skip" \
    "$(is "$status|$(contains "$out" '^::error::dispatch-browser-pr ended skipped, but changes selected it')" "1|true")"
done

echo "case: R1, a request of dispatch-browser-pr whose job failed fails"
# Negative control: the copy of ci-ok.sh that logs a requested job's error, which passes it.
run_request "$(dispatch_needs success "$(requested dispatch-browser-pr)" dispatch-browser-pr=failure)"
r1_request_fails=$( [ "$status" -eq 1 ] && [ "$(contains "$out" '^::error::dispatch-browser-pr ended failure, but the request named it')" = true ] && echo true || echo false)
check "fails, naming dispatch-browser-pr as requested" "$r1_request_fails"
control r1-logs-requested ci-ok.sh "$requested_error" '["info", "\($job) ended \($result), but the request named it'
run_request "$(dispatch_needs success "$(requested dispatch-browser-pr)" dispatch-browser-pr=failure)"
check "negative control: a copy of ci-ok.sh that logs a requested job's error passes it" \
  "$( [ "$r1_request_fails" = true ] && [ "$status" -eq 0 ] && echo true || echo false)"
ci_ok=$script_dir/ci-ok.sh
run_request "$(dispatch_needs success "$(requested dispatch-browser-pr)" dispatch-browser-pr=success)"
check "and the same request whose job succeeded passes, naming it" \
  "$(is "$status|$(contains "$out" '^the request of dispatch-browser-pr ran dispatch-browser-pr, and no other job started$')" "0|true")"

echo "case: R1, on a pull request whose paths select dispatch-browser-pr, ci-ok names it as not run at this head, with its request, and never as a suite the queue runs"
# Its output carries the pull-request hold term, so it is false on the pull request whatever its
# filter said, and the filter's own verdict tells the hold from a filter miss. Negative control: the
# classes without the request-only class, which name it as a suite the merge queue runs.
r1_pr_needs=$(dispatch_needs success "$(with_verdicts '{"dispatch_browser_pr": "false"}' '{"dispatch_browser_pr": "true"}')" \
  lint=success priority-conflicts=success)
run_real "$r1_pr_needs" pull_request
check "passes" "$(is "$status" 0)"
check "names dispatch-browser-pr as not run at this head, with the request that runs it" \
  "$(is "$(grep -cxF -- "$r1_not_run_line" <<<"$out" || true)" 1)"
check "and no line of it names the merge queue as where it runs" \
  "$(is "$(grep -F 'dispatch-browser-pr' <<<"$out" | grep -cF 'the merge queue runs' || true)" 0)"
run_without_request_only "$r1_pr_needs" pull_request
check "negative control: the classes without the request-only class name it as a suite the merge queue runs" \
  "$(contains "$out" '^not run at this head: dispatch-browser-pr (selected by paths, held back on a pull request; the merge queue runs')"

summary "ci-ok.sh fails unless every job changes selected succeeded"
