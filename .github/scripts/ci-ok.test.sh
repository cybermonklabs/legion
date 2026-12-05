#!/usr/bin/env bash
# Tests for `ci-ok.sh`: ci-ok passes only when every job the always-run list names succeeded,
# every job `changes` selected succeeded, and every job it did not select succeeded or was
# skipped.
#
# Every input of ci-ok.sh but the one GitHub read below comes from its environment, so each case
# hands it the NEEDS ci.yaml's ci-ok job builds with `toJSON(needs)`, which ci-ok-report.sh builds
# for its early post too, and the SELECTED_BY, PULL_REQUEST_ONLY and ALWAYS_RUN ci-ok-classes.sh
# reads off ci.yaml's jobs, shrunk to four selected jobs: typecheck,
# envoy-client and docs, each selected by its own output, and worker-image, which also runs only
# on a pull request. The always-run list is ci.yaml's own `changes` and lint, and a third job,
# smoke-gate, for the cases that prove the list is read rather than hard-coded. Some cases pass
# another event than pull_request, which is what
# PULL_REQUEST_ONLY turns on; the script takes the event as a string and knows no workflow's
# triggers. docs also stands for one of the slow suites, whose output a pull request
# without the job's own `lane:<output>` label holds false whatever the paths
# filter answered: six cases hand the run the filter's own verdicts beside the outputs
# (with_verdicts below) and hold the report to telling that skip from a filter miss, and to
# naming such a job as not run at this head, with its own lane label, in its log and its job
# summary, only where the pull request held it back.
#
# A job that ends `failure` is asked about: ci-ok.sh reads this run's jobs, their annotations and
# their logs to tell a job whose runner was lost from one the change broke (runner-shutdown.sh),
# so each case runs with a stand-in `gh` first on PATH, which answers those reads from files the
# case writes. The cases of a lost runner's three forms serve jobs as GitHub recorded them, from
# testdata/ci-ok-replace beside this file: job 143030674554 (form 2), job 140956701409 (form 3,
# whose log answered 404) and job 131016374047 (a job whose steps were allowed to fail). Each
# change a case makes to one of them is named there as a stated mutation; no fixture file is
# edited.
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
fixtures="$script_dir/testdata/ci-ok-replace"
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
  *"repos/o/r/commits/abc123/check-runs"*)
    # The f3f6e061 negative control reads this route rather than the run's jobs.
    if [ ! -e "$work/jobs" ]; then echo "gh: Server Error (HTTP 502)" >&2; exit 1; fi
    jq -c '.[] | {name, url: ("https://api.github.com/repos/o/r/check-runs/" + (.id | tostring)),
      details_url: ("https://github.com/o/r/actions/runs/41/job/" + (.id | tostring))}' "$work/jobs" ;;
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
# testdata/ci-ok-replace, changed by the program where a case gives one (each case names its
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

selected_by='{"typecheck": "typecheck", "envoy-client": "envoy_client", "worker-image": "worker_image", "docs": "docs"}'
pull_request_only='["worker-image"]'
always_run='["changes", "lint"]'
# The same list with a third always-run job, which ci-ok.sh must judge as it judges lint.
three_always='["changes", "lint", "smoke-gate"]'

# needs <changes result> <changes outputs> <lint result> [<job>=<result>]...: the NEEDS
# ci-ok-report.sh hands ci-ok.sh, every other job with no outputs.
needs() {
  local changes=$1 outputs=$2 lint=$3 pair doc
  shift 3
  doc=$(jq -n --arg c "$changes" --argjson o "$outputs" --arg l "$lint" \
    '{changes: {result: $c, outputs: $o}, lint: {result: $l, outputs: {}}}')
  for pair in "$@"; do
    doc=$(jq --arg j "${pair%%=*}" --arg r "${pair#*=}" '.[$j] = {result: $r, outputs: {}}' <<<"$doc")
  done
  echo "$doc"
}

# The outputs of a `changes` that selected typecheck and worker-image and not envoy-client or docs.
selects='{"typecheck": "true", "envoy_client": "false", "worker_image": "true", "docs": "false"}'
# The same with docs selected too.
selects_docs='{"typecheck": "true", "envoy_client": "false", "worker_image": "true", "docs": "true"}'
# The same outputs read on another event, docs unselected: ci-ok.sh takes EVENT as given.
push_selects='{"typecheck": "true", "envoy_client": "false", "worker_image": "true", "docs": "false"}'

# `changes` publishes the paths filter's own verdict for every filter beside its outputs
# (ci.yaml's changes job, filter_verdicts), as the JSON text toJSON() gives. The slow
# suites' outputs carry a `lane:<output>` term in front of that verdict, so on a pull request
# without that label the output is false whatever the filter
# said; docs stands for one of them below.
with_verdicts() { # with_verdicts <outputs> <the filter's own verdicts>
  jq -nc --argjson outputs "$1" --argjson verdicts "$2" '$outputs + {filter_verdicts: ($verdicts | tojson)}'
}
# The filter said yes and the output is false: only the missing label can have done that.
gated_selects=$(with_verdicts "$selects" \
  '{"typecheck": "true", "envoy_client": "false", "worker_image": "true", "docs": "true"}')
# The filter said no, so the label decided nothing and the output would be false with it too.
unmatched_selects=$(with_verdicts "$selects" \
  '{"typecheck": "true", "envoy_client": "false", "worker_image": "true", "docs": "false"}')

# run_ci_ok <needs> [<event>] [<always run>]: sets out, status and step_summary. The event
# defaults to pull_request and the always-run list to ci.yaml's own two jobs. The GitHub half of
# the environment is the ci-ok job's own, pointed at the stand-in above: the run whose jobs are
# read, and gh-read.sh's retry delay turned off. GITHUB_STEP_SUMMARY
# is a fresh file of each case, never the summary of the job running this harness, and
# step_summary is what ci-ok.sh wrote to it.
run_ci_ok() {
  : > "$work/step-summary"
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
    GH_RETRY_SECONDS=0 HEAD_SHA=abc123 NEEDS=$1 EVENT=${2:-pull_request} SELECTED_BY=$selected_by \
    PULL_REQUEST_ONLY=$pull_request_only ALWAYS_RUN=${3:-$always_run} \
    GITHUB_STEP_SUMMARY="$work/step-summary" "$script_dir/ci-ok.sh" 2>&1)
  status=$?
  set -e
  step_summary=$(cat "$work/step-summary")
}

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

echo "case: the full browser lane covers the skipped pull-request subset"
saved_selected_by=$selected_by
saved_pull_request_only=$pull_request_only
selected_by='{"dispatch-browser": "dispatch_browser", "dispatch-browser-pr": "dispatch_browser_pr"}'
pull_request_only='["dispatch-browser-pr"]'
browser_outputs=$(with_verdicts '{"dispatch_browser": "true", "dispatch_browser_pr": "false"}' \
  '{"dispatch_browser": "true", "dispatch_browser_pr": "true"}')
run_ci_ok "$(needs success "$browser_outputs" success dispatch-browser=success dispatch-browser-pr=skipped)"
check "passes when the full lane passed" "$(is "$status" 0)"
check "names the full lane, not a deferred check" \
  "$(contains "$out" '^dispatch-browser-pr: skipped (not selected: the full dispatch-browser lane covers its rows on this head)$')"
check "reports no test deferred to the queue" "$(is "$(contains "$out" 'not run at this head: dispatch-browser-pr')" false)"
for result in failure cancelled skipped; do
  run_ci_ok "$(needs success "$browser_outputs" success "dispatch-browser=$result" dispatch-browser-pr=skipped)"
  check "the selected full lane ending $result fails ci-ok" "$(is "$status" 1)"
done
selected_by=$saved_selected_by
pull_request_only=$saved_pull_request_only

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

echo "case: worker-image's output is true on a push, where its if: admits only pull_request"
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=skipped docs=skipped)" push
check "passes" "$(is "$status" 0)"
check "prints why it is not selected" \
  "$(contains "$out" '^worker-image: skipped (not selected: it runs only on pull_request, and this run is push)$')"

echo "case: worker-image's output is true on a pull request, and it was skipped"
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=skipped docs=skipped)"
check "fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$out" "^::error::worker-image ended skipped, but changes selected it (needs.changes.outputs.worker_image is true on a pull_request)")"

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
run_ci_ok "$(needs success "$selects_docs" success typecheck=success envoy-client=skipped worker-image=skipped docs=skipped)" merge_group
check "fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$out" "^::error::docs ended skipped, but changes selected it (needs.changes.outputs.docs is true)")"

echo "case: docs' paths matched and the pull request has no lane label, so changes held it back"
run_ci_ok "$(needs success "$gated_selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes, as it does for any job changes did not select" "$(is "$status" 0)"
check "says the pull request held it back, not the filter" \
  "$(contains "$out" "^docs: skipped (not selected: selected by paths, held back on a pull request: the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection)\$")"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"
# The line above sits among the jobs that ran, in the same `<job>: <result>` shape, and the pass
# line after it says every job changes selected succeeded: read together they let a green ci-ok
# stand for a docs that never ran. So the verdict names docs once more, after the pass line and
# in a shape of its own, and the job summary sets it apart from the jobs that ran and passed.
# Match each whole line: a prefix alone misses a lost merge-queue explanation or stated-need
# condition, even when it still carries the right lane label.
not_run_docs="not run at this head: docs (selected by paths, held back on a pull request; the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection, and lane:docs runs it here only for a need the pull request names)"
check "names docs after the pass line as not run at this head" \
  "$(contains "$(sed -n '/^changes and lint succeeded/,$p' <<<"$out")" "^$not_run_docs\$")"
check "the job summary names docs as not run at this head" \
  "$(contains "$step_summary" "^- $not_run_docs\$")"
check "the job summary lists the jobs that ran and passed apart from it" \
  "$(contains "$step_summary" '^\*\*Ran and passed at this head:\*\* changes, lint, typecheck, worker-image$')"
check "the job summary's headline says the verdict passed" "$(contains "$step_summary" '^### ci-ok: success, ')"
check "one notice annotation names docs as not run, for the pull request's page" \
  "$(contains "$out" "^::notice title=ci-ok did not run every job this head's paths selected::$not_run_docs\$")"

echo "case: docs held back by the label beside a selected job that failed"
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

echo "case: the not-run line names each held-back job's own lane label"
# The label that turns one held-back job on is lane:<its changes output>, which is not its job id:
# envoy-client's output is envoy_client, so the line must say lane:envoy_client, never a label
# that turns on nothing.
envoy_gated=$(with_verdicts "$selects" \
  '{"typecheck": "true", "envoy_client": "true", "worker_image": "true", "docs": "false"}')
run_ci_ok "$(needs success "$envoy_gated" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes" "$(is "$status" 0)"
check "names envoy-client with its output's label" \
  "$(contains "$out" "^not run at this head: envoy-client (selected by paths, held back on a pull request; the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection, and lane:envoy_client runs it here only for a need the pull request names)\$")"
check "and no label named for the job id" "$(is "$(contains "$out" 'lane:envoy-client')" false)"
# The line is what an author reads on a green ci-ok: it says where the suite runs and names the
# one label that runs it here, never the label that runs every slow suite
# (.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request).
check "and asks for no full-ci" "$(is "$(contains "$out" 'full-ci')" false)"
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
not_run_envoy="not run at this head: envoy-client (selected by paths, held back on a pull request; the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection, and lane:envoy_client runs it here only for a need the pull request names)"
check "whose data is the two not-run lines joined by %0A, in NEEDS order" \
  "$(is "$(grep '^::notice' <<<"$out")" "::notice title=ci-ok did not run every job this head's paths selected::$not_run_envoy%0A$not_run_docs")"

echo "case: docs' paths did not match on a pull request, where the label would have changed nothing"
run_ci_ok "$(needs success "$unmatched_selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes" "$(is "$status" 0)"
check "keeps today's wording" \
  "$(contains "$out" '^docs: skipped (not selected: needs.changes.outputs.docs is false)$')"
check "says nothing about a pull request holding it back" "$(is "$(contains "$out" 'held back on a pull request')" false)"
check "names no job as not run at this head" "$(is "$(contains "$out" 'not run at this head')" false)"
check "writes no job summary" "$(is "$step_summary" "")"
check "and writes no notice" "$(is "$(contains "$out" '^::notice')" false)"

echo "case: docs' paths matched and the pull request carries lane:docs, so docs ran"
labelled_selects=$(with_verdicts "$selects_docs" \
  '{"typecheck": "true", "envoy_client": "false", "worker_image": "true", "docs": "true"}')
run_ci_ok "$(needs success "$labelled_selects" success typecheck=success envoy-client=skipped worker-image=success docs=success)"
check "passes" "$(is "$status" 0)"
check "prints docs as selected" "$(contains "$out" '^docs: success (selected: needs.changes.outputs.docs is true)$')"
check "names no job as not run at this head" "$(is "$(contains "$out" 'not run at this head')" false)"
check "writes no job summary" "$(is "$step_summary" "")"
check "and writes no notice" "$(is "$(contains "$out" '^::notice')" false)"

echo "case: a merge-group run never names a lane label, since the label term of those outputs is already true there"
run_ci_ok "$(needs success "$gated_selects" success typecheck=success envoy-client=skipped worker-image=skipped docs=skipped)" merge_group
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
check "prints every other job's result" "$(contains "$out" '^worker-image: success (selected')"
check "says the job failed" \
  "$(contains "$out" 'a selected job must succeed, and this one failed: its log says what broke$')"

echo "case: a job the always-run list names succeeded"
# The class is the ALWAYS_RUN ci-ok is handed, not two names in the script: a third job of the list
# is judged as lint is, and the pass line names it with the other two.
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
# smoke-gate is in no class while the list is ci.yaml's two: the verdict fails it with the three
# remedies rather than holding it to success.
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped \
  smoke-gate=success)"
check "fails" "$(is "$status" 1)"
check "names it and the three classes it could join" \
  "$(contains "$out" '^::error::smoke-gate ended success, and ci-ok does not know what selects it; gate its if: on exactly one output of changes')"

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
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=skipped docs=skipped
annotations typecheck "${shutdown_lines[@]}"
shutdown_log typecheck
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=skipped docs=skipped)" merge_group
check "fails" "$(is "$status" 1)"
check "reads it as cancelled" \
  "$(contains "$out" '^typecheck: cancelled (selected: needs.changes.outputs.typecheck is true)$')"
check "sends the author to the queue rather than to a re-run" \
  "$(contains "$out" "adding the pull request to the merge queue again is the whole of the remedy: ci.yaml's .Refuse a re-run attempt of a merge-group run. step fails ci-ok on every attempt above the first, so re-running this run cannot pass\$")"
check "does not tell the author to re-run the job" \
  "$(is "$(contains "$out" 're-running the job is the whole of the remedy')" false)"

echo "case: a selected job that failed of itself"
# The one thing this reading must not do is take a real failure for a platform kill: the job's
# own error is what its check run carries, so the result and the error are today's.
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
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" \
  "$(contains "$out" '^typecheck: failure (selected: needs.changes.outputs.typecheck is true)$')"
check "says the job failed" \
  "$(contains "$out" 'a selected job must succeed, and this one failed: its log says what broke$')"
check "says nothing of a runner shutdown" "$(is "$(contains "$out" 'runner shutdown')" false)"

echo "case: a form-1 shutdown beside a step that failed on its own error stays a failure"
# A step failed on an error that names no exit code, an action's own failure, and the shutdown
# then ended a later step of the job: the check run carries the action's error beside form 1's
# two annotations, and both steps concluded `failure`. The later step's segment of the log holds
# form 1's two lines; the first step's error line closes no segment, so no segment is that
# step's, the shutdown did not end it, and the job stays a failure.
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
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" \
  "$(contains "$out" '^typecheck: failure (selected: needs.changes.outputs.typecheck is true)$')"
check "says the job failed" \
  "$(contains "$out" 'a selected job must succeed, and this one failed: its log says what broke$')"
check "says nothing of a runner shutdown" "$(is "$(contains "$out" 'runner shutdown')" false)"
# Control: the same log and annotations, with the upload step allowed to fail, which GitHub
# concludes `success`: the one step that failed is the one the shutdown ended.
steps_of typecheck "[$(step 1 'Set up job' success 00 01),$(jq -c '.conclusion = "success"' <<<"$upload_step"),$(step 3 'Run bun test' failure 03 05),$(step 4 'Complete job' success 08 09)]"
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "with that step allowed to fail, it reads as cancelled (control)" \
  "$(contains "$out" '^typecheck: cancelled (selected: needs.changes.outputs.typecheck is true)$')"

echo "case: a job whose continue-on-error steps failed on purpose, then the shutdown"
# The limit that reading the annotations' exit codes had, which reading the failed steps closes.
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
last_line=$(grep -n -m 1 -F 'tool-fallback ended success on a pull_request run' "$fixtures/job-131016374047.log" | cut -d: -f1)
awk -v at="$last_line" -v shutdown="${shutdown_lines[0]}" -v exit_line="${shutdown_lines[1]}" \
  '{ print } NR == at { print "2026-11-12T06:35:04.2600000Z ##[error]" shutdown; print "2026-11-12T06:35:04.2601000Z ##[error]" exit_line }' \
  "$fixtures/job-131016374047.log" > "$work/log.131016374047"
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "the stated mutation found the step's last line" "$(is "$([ -n "$last_line" ] && echo found)" found)"
check "fails" "$(is "$status" 1)"
check "reads it as cancelled" \
  "$(contains "$out" '^typecheck: cancelled (selected: needs.changes.outputs.typecheck is true)$')"
check "and does not send the author to the job's log" \
  "$(is "$(contains "$out" 'this one failed: its log says what broke')" false)"

echo "case: an earlier attempt's job of the same name carries the shutdown"
# The jobs route lists the latest attempt's jobs (filter=latest), so a typecheck of an earlier
# attempt that a shutdown ended, whose annotations and log GitHub still serves under its own id,
# is nothing to do with this run's typecheck, which failed of itself.
jobs_list changes=success lint=success typecheck envoy-client=skipped worker-image=success docs=skipped
printf '%s\n' "${shutdown_lines[@]}" | jq -R '{annotation_level: "failure", message: .}' | jq -s . \
  > "$work/annotations.99"
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" \
  "$(contains "$out" '^typecheck: failure (selected: needs.changes.outputs.typecheck is true)$')"
check "having read the latest attempt's jobs" "$(is "$(calls 'jobs?filter=latest&per_page=30')" 1)"

saved_selected_by=$selected_by
saved_pull_request_only=$pull_request_only

echo "case: lost runner form 2 reads as cancelled"
# Job 143030674554, `dispatch-browser / shard (3)` of a merge-group run, whose runner was shut
# down while it started its containers, as GitHub recorded it: conclusion `failure`, step
# "Initialize containers" `cancelled` and no step `failure`; one failure annotation, "The
# operation was canceled."; and a log whose last error lines are the runner's shutdown message
# and that cancel, with no exit-code line. ci-ok judges it through its caller, dispatch-browser.
selected_by='{"dispatch-browser": "dispatch_browser"}'
pull_request_only='[]'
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
    GH_RETRY_SECONDS=0 HEAD_SHA=abc123 NEEDS=$needs_json EVENT=pull_request \
    SELECTED_BY="$(jq -c .selected_by <<<"$classes")" \
    PULL_REQUEST_ONLY="$(jq -c .pull_request_only <<<"$classes")" \
    ALWAYS_RUN="$(jq -c .always_run <<<"$classes")" \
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

summary "ci-ok.sh fails unless every job changes selected succeeded"
