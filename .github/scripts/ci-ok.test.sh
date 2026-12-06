#!/usr/bin/env bash
# Tests for `ci-ok.sh`: ci-ok passes only when every job the always-run list names succeeded,
# every job `changes` selected succeeded, and every job it did not select succeeded or was
# skipped; on a request, only when the request was not refused, `changes` and every requested job
# ci-ok needs succeeded, and every other job was skipped.
#
# Every input of ci-ok.sh but the one GitHub read below comes from its environment, so each case
# hands it the NEEDS ci.yaml's ci-ok job builds with `toJSON(needs)`, which ci-ok-report.sh builds
# for its early post too, and the SELECTED_BY, PULL_REQUEST_ONLY, MERGE_GROUP_ONLY and ALWAYS_RUN
# ci-ok-classes.sh reads off ci.yaml's jobs, shrunk to five selected jobs in the shapes ci.yaml
# gives them: typecheck, envoy-client and docs, each selected by its own output, worker-image,
# which also runs only on a merge group, and dispatch-browser-pr, which also runs only on a pull
# request. The always-run list is ci.yaml's own `changes` and lint, and a third job,
# smoke-gate, for the cases that prove the list is read rather than hard-coded. Some cases pass
# another event than pull_request, which is what PULL_REQUEST_ONLY and MERGE_GROUP_ONLY turn on;
# the script takes the event as a string and knows no workflow's triggers. docs also stands for
# one of the slow suites, whose output every pull-request push holds false whatever the paths
# filter answered: some cases hand the run the filter's own verdicts beside the outputs
# (with_verdicts below) and hold the report to telling that skip from a filter miss, and to naming
# such a job as not run at this head, with the request that runs it, in its log and its job
# summary, only where the pull request held it back. The request cases judge a dispatch over the
# real ci.yaml's classes and the jobs its ci-ok job needs, and each of their rows has a control: a
# copy of ci-ok.sh with one text changed, which the case fails.
#
# A job that ends `failure` is asked about: ci-ok.sh reads the check runs on this run's head to
# tell a job the platform killed from one the change broke (runner-shutdown.sh), so each case
# runs with a stand-in `gh` first on PATH, which answers that read and each check run's
# annotations from files the case writes.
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

# The stand-in GitHub: the check runs on the head this run's jobs are on, and the annotations of
# one of them, each answered as `gh api --jq` would print it. A missing check-runs file is the
# route refusing the read.
mkdir "$work/bin"
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
set -euo pipefail
case "\$*" in
  *"/commits/abc123/check-runs"*)
    if [ ! -e "$work/check-runs" ]; then echo "HTTP 502" >&2; exit 1; fi
    cat "$work/check-runs" ;;
  *"/check-runs/"*"/annotations"*)
    id=
    for arg in "\$@"; do
      case \$arg in
        *"/check-runs/"*"/annotations"*)
          id=\${arg#*/check-runs/}
          id=\${id%%/*} ;;
      esac
    done
    if [ -e "$work/annotations.\$id" ]; then
      jq -r 'select(.annotation_level == "failure") | .message' "$work/annotations.\$id"
    fi ;;
  *) echo "unexpected gh \$*" >&2; exit 2 ;;
esac
GH
chmod +x "$work/bin/gh"

# check_runs <job>[=<run id>]...: the check runs on the head, as the commit's check-runs route
# lists them, each job's own numbered in the order given and carrying the details_url of run 41
# unless the case gives it another run's. It clears the annotations with them, so a job of a run
# written this way carries none and its failure is read as a failure.
check_runs() {
  local spec name run n=0
  rm -f "$work/check-runs" "$work"/annotations.*
  for spec in "$@"; do
    name=${spec%%=*}
    run=${spec#*=}
    [ "$run" != "$spec" ] || run=41
    jq -nc --arg name "$name" --arg url "https://api.github.com/repos/o/r/check-runs/$n" \
      --arg details "https://github.com/o/r/actions/runs/$run/job/$n" \
      '{name: $name, url: $url, details_url: $details}' >> "$work/check-runs"
    n=$((n + 1))
  done
}

# annotations <job> <message>...: the failure annotations GitHub filed on that job's check run,
# which is where the runner's shutdown shows.
annotations() {
  local job=$1 id
  shift
  id=$(jq -r --arg job "$job" 'select(.name == $job) | .url | split("/")[-1]' "$work/check-runs")
  printf '%s\n' "$@" | jq -R '{annotation_level: "failure", message: .}' > "$work/annotations.$id"
}

# Every case but the last four runs over a head whose check runs carry no annotation at all, so
# nothing of it is read as a runner shutdown and a failure is a failure.
check_runs changes lint typecheck envoy-client worker-image docs smoke-gate contracts

selected_by='{"typecheck": "typecheck", "envoy-client": "envoy_client", "worker-image": "worker_image", "docs": "docs", "dispatch-browser-pr": "dispatch_browser_pr"}'
pull_request_only='["dispatch-browser-pr"]'
merge_group_only='["worker-image"]'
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
# GitHub half of the environment is the ci-ok job's own, pointed at the stand-in above: the head
# its check runs are on, the run they must belong to, and gh-read.sh's retry delay turned off.
# GITHUB_STEP_SUMMARY is a fresh file of each case, never the summary of the job running this
# harness, and step_summary is what ci-ok.sh wrote to it.
run_ci_ok() {
  local merge_group=()
  [ -z "${merge_group_only+set}" ] || merge_group=("MERGE_GROUP_ONLY=$merge_group_only")
  : > "$work/step-summary"
  set +e
  out=$(env PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
    GH_RETRY_SECONDS=0 HEAD_SHA=abc123 NEEDS="$1" EVENT="${2:-pull_request}" SELECTED_BY="$selected_by" \
    PULL_REQUEST_ONLY="$pull_request_only" "${merge_group[@]}" ALWAYS_RUN="${3:-$always_run}" \
    GITHUB_STEP_SUMMARY="$work/step-summary" "$ci_ok" 2>&1)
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

echo "case: intentionally unselected browser previews pass the ordinary PR verdict"
saved_selected_by=$selected_by
saved_pull_request_only=$pull_request_only
saved_merge_group_only=$merge_group_only
# The full lane and the pull-request preview, the two browser jobs ci-ok judges.
browser_selected_by='{"dispatch-browser": "dispatch_browser", "dispatch-browser-pr": "dispatch_browser_pr"}'
selected_by=$browser_selected_by
pull_request_only='["dispatch-browser-pr"]'
merge_group_only='[]'
browser_held=$(with_verdicts \
  '{"dispatch_browser": "false", "dispatch_browser_pr": "false", "dispatch_references": "false"}' \
  '{"dispatch_browser": "true", "dispatch_browser_pr": "true", "dispatch_references": "true"}')
run_ci_ok "$(needs success "$browser_held" success dispatch-browser=skipped dispatch-browser-pr=skipped)"
check "the PR passes with both subsets intentionally held back" "$(is "$status" 0)"
for job in dispatch-browser-pr dispatch-references; do
  check "$job is named as held back in the log" \
    "$(contains "$out" "^not run at this head: $job (selected by paths, held back on a pull request;")"
  check "$job is also named in the job summary" \
    "$(contains "$step_summary" "^- not run at this head: $job (selected by paths, held back on a pull request;")"
  check "$job's line requests dispatch-browser, whose full lane supplies its rows for a check of that lane" \
    "$(contains "$out" "^not run at this head: $job (.*-f job=dispatch-browser -f pull-request=<n> .*\` runs the full lane, which supplies its rows, here only for a check that names \`dispatch-browser / <leg>\`)\$")"
done
check "it never suggests a request of the pull-request preview" \
  "$(is "$(contains "$out" '-f job=dispatch-browser-pr ')" false)"
check "nor of the references preview" \
  "$(is "$(contains "$out" '-f job=dispatch-references ')" false)"
check "dispatch-references, which SELECTED_BY does not name, gets no row of its own" \
  "$(is "$(contains "$out" '^dispatch-references: ')" false)"

echo "case: a failed full-lane leg fails the merge-candidate verdict"
browser_full=$(with_verdicts \
  '{"dispatch_browser": "true", "dispatch_browser_pr": "true", "dispatch_references": "true"}' \
  '{"dispatch_browser": "true", "dispatch_browser_pr": "true", "dispatch_references": "true"}')
run_ci_ok "$(needs success "$browser_full" success dispatch-browser=failure dispatch-browser-pr=skipped)" merge_group
check "a failing full browser lane fails ci-ok" "$(is "$status" 1)"
check "the error names the selected full lane" \
  "$(contains "$out" '^::error::dispatch-browser ended failure, but changes selected it')"
run_ci_ok "$(needs success "$browser_full" success dispatch-browser=success dispatch-browser-pr=skipped)" merge_group
check "positive control: a successful full lane passes with the PR-only subset skipped" "$(is "$status" 0)"
selected_by=$saved_selected_by
pull_request_only=$saved_pull_request_only
merge_group_only=$saved_merge_group_only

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
# The call of the file that holds changes' steps hands on each output it declares, one no step
# wrote as the empty string (.github/ci-notes/ci-job-changes.md#the-outputs-that-ciyaml-reads).
unwritten='{"typecheck": "", "envoy_client": "", "worker_image": "", "docs": "", "dispatch_browser_pr": "", "filter_verdicts": ""}'
run_ci_ok "$(needs failure "$unwritten" success typecheck=success envoy-client=skipped worker-image=skipped docs=skipped)"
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

# run_request <needs>: sets out, status and step_summary, as run_ci_ok does, for a
# workflow_dispatch judged beside the real ci.yaml's classes.
run_request() {
  local saved_selected_by=$selected_by saved_pull_request_only=$pull_request_only
  selected_by=$(jq -c .selected_by <<<"$real_classes")
  pull_request_only=$(jq -c .pull_request_only <<<"$real_classes")
  run_ci_ok "$1" workflow_dispatch "$(jq -c .always_run <<<"$real_classes")"
  selected_by=$saved_selected_by
  pull_request_only=$saved_pull_request_only
}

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
# tool-fallback needs ci-images, so a request of it starts both, and GitHub skips tool-fallback
# once ci-images failed.
check "tool-fallback needs ci-images in ci.yaml" \
  "$(is "$(yq -o=json '.jobs["tool-fallback"].needs' "$real_workflow" | jq -c 'index("ci-images") != null')" true)"
run_request "$(dispatch_needs success "$(requested tool-fallback ci-images)" ci-images=failure tool-fallback=skipped)"
check "fails" "$(is "$status" 1)"
check "names ci-images' failure" \
  "$(contains "$out" '^::error::ci-images ended failure, but the request named it (needs.changes.outputs.requested_jobs holds it); a requested job must succeed, and this one failed: its log says what broke$')"
check "and tool-fallback's skip" "$(contains "$out" '^::error::tool-fallback ended skipped, but the request named it')"

echo "case: control, a copy of ci-ok.sh that logs a requested job's error passes that request of tool-fallback"
control requested-tool-fallback ci-ok.sh "$requested_error" '["info", "\($job) ended \($result), but the request named it'
run_request "$(dispatch_needs success "$(requested tool-fallback ci-images)" ci-images=failure tool-fallback=skipped)"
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
  '($requested[] | select(. as $job | $needs | has($job) | not) | rows(.; "absent")), (select($requested != [])'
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
mapfile -t main_results < <(jq -r --argjson only "$(jq -c '.pull_request_only + .merge_group_only' <<<"$real_classes")" \
  '.[] | select(. != "changes") | . as $job | "\($job)=\(if $only | index($job) then "skipped" else "success" end)"' <<<"$ci_ok_needs")
two_builds_outputs='{"dispatch_two_builds": "true", "dispatch_two_builds_go": "true", "ref_is_main": "false"}'
today_pass='^changes, lint and priority-conflicts succeeded, every job changes selected succeeded, and every other job succeeded or was skipped$'

echo "case: the dispatch of main passes when every job passed, as today"
# Every job passed but those whose if: admits only pull_request or only merge_group, which a
# dispatch skips.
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
# GitHub reports such a job `failure`, and the runner's two ##[error] lines are the annotations
# on its check run (runner-shutdown.sh holds the reading). ci-ok reads it as cancelled: the
# verdict still fails, since a selected job that did not succeed fails whichever it is, and the
# error names the shutdown rather than the change or the job's timeout-minutes.
check_runs changes lint typecheck envoy-client worker-image docs
annotations typecheck \
  'The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.' \
  'Process completed with exit code 143.'
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "reads it as cancelled" \
  "$(contains "$out" '^typecheck: cancelled (selected: needs.changes.outputs.typecheck is true)$')"
check "names the job and that changes selected it" \
  "$(contains "$out" '^::error::typecheck ended cancelled, but changes selected it (needs.changes.outputs.typecheck is true)')"
check "says a runner shutdown cut it off, and what was read" \
  "$(contains "$out" 'a runner shutdown cut this one off: its check run carries the runner.s .has received a shutdown signal. annotation and exit code 143')"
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
check_runs changes lint typecheck envoy-client worker-image docs
annotations typecheck \
  'The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.' \
  'Process completed with exit code 143.'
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
# shutdown or a cancellation; docs stands for such a suite. Its check run carries no annotation, so
# runner-shutdown.sh reads nothing and the failure stands.
check_runs changes lint typecheck envoy-client worker-image docs
merge_group_docs_failed=$(needs success "$ran_selects" success typecheck=success envoy-client=skipped worker-image=skipped docs=failure)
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

echo "case: control, a copy of ci-ok.jq that counts a held-back browser preview as selected fails the previews' pull request"
# The inputs of the case "intentionally unselected browser previews pass the ordinary PR verdict",
# through a copy whose gated preview is selected, so its skip is an error: that case's pass check
# can fail, and fails on the held preview, not on the full lane.
saved_selected_by=$selected_by
saved_pull_request_only=$pull_request_only
saved_merge_group_only=$merge_group_only
selected_by=$browser_selected_by
pull_request_only='["dispatch-browser-pr"]'
merge_group_only='[]'
control preview-selected ci-ok.jq '{selected: false, gated: true,' \
  '{selected: ($job == "dispatch-browser-pr" or $job == "dispatch-references"), gated: true,'
run_ci_ok "$(needs success "$browser_held" success dispatch-browser=skipped dispatch-browser-pr=skipped)"
check "fails" "$(is "$status" 1)"
check "naming the held-back preview as a selected job that skipped" \
  "$(contains "$out" '^::error::dispatch-browser-pr ended skipped, but changes selected it (selected by paths, held back on a pull request')"
check "and no error of the full lane" "$(is "$(contains "$out" '^::error::dispatch-browser ')" false)"
ci_ok=$script_dir/ci-ok.sh
selected_by=$saved_selected_by
pull_request_only=$saved_pull_request_only
merge_group_only=$saved_merge_group_only

echo "case: a selected job that failed of itself"
check_runs changes lint typecheck envoy-client worker-image docs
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
check_runs changes lint typecheck envoy-client worker-image docs
annotations typecheck \
  'The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.' \
  'Process completed with exit code 1.'
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" \
  "$(contains "$out" '^typecheck: failure (selected: needs.changes.outputs.typecheck is true)$')"

echo "case: a failure of the change followed by the shutdown"
# A step failed and GitHub filed `Process completed with exit code 1.`; the job then ran its
# `if: always()` ci-ok-report step, as every job of ci.yaml does, and the runner was taken away
# during that step, so the same check run carries the runner's two lines as well. The exit code
# that is not 143 is the change's own fault, and the job stays a failure.
check_runs changes lint typecheck envoy-client worker-image docs
annotations typecheck \
  'Process completed with exit code 1.' \
  'The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.' \
  'Process completed with exit code 143.'
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" \
  "$(contains "$out" '^typecheck: failure (selected: needs.changes.outputs.typecheck is true)$')"
check "says the job failed" \
  "$(contains "$out" 'a selected job must succeed, and this one failed: its log says what broke$')"
check "says nothing of a runner shutdown" "$(is "$(contains "$out" 'runner shutdown')" false)"

echo "case: a job whose continue-on-error steps failed on purpose, then the shutdown"
# The limit of reading the exit codes rather than the steps. The tool-fallback job
# (.github/workflows/ci-job-tool-fallback.yaml) drives tool installs against a corrupted payload
# or a held-down host, and the installs it means to fail carry `continue-on-error: true`, their
# outcomes read by report steps after them; GitHub files `Process completed with exit code 1.` on
# the check run of such a step although the job succeeds — measured on run 43168566331, where
# check run 131016374047 ended `success` carrying 23 of them. When the runner is then taken away
# under a job like that, those
# annotations are read as its own fault and it stays a failure, so the error sends the author to
# the job's log rather than naming the shutdown and its remedy. The verdict is the same either
# way, since a selected job that did not succeed fails ci-ok whichever it is; closing the limit
# would mean reading whether the failing step was continue-on-error.
check_runs changes lint typecheck envoy-client worker-image docs
annotations typecheck \
  'Process completed with exit code 1.' \
  'Process completed with exit code 1.' \
  'Process completed with exit code 1.' \
  'The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.' \
  'Process completed with exit code 143.'
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" \
  "$(contains "$out" '^typecheck: failure (selected: needs.changes.outputs.typecheck is true)$')"
check "says the job failed" \
  "$(contains "$out" 'a selected job must succeed, and this one failed: its log says what broke$')"
check "says nothing of a runner shutdown" "$(is "$(contains "$out" 'runner shutdown')" false)"

echo "case: another run's check run of the same name carries the shutdown"
# A commit carries every workflow's check runs and every attempt's, so the run id in the
# details_url is what makes the mapping this run's: a shutdown on another run's typecheck is
# nothing to do with this one.
check_runs changes lint envoy-client worker-image docs typecheck=99
annotations typecheck \
  'The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.' \
  'Process completed with exit code 143.'
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" \
  "$(contains "$out" '^typecheck: failure (selected: needs.changes.outputs.typecheck is true)$')"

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
    MERGE_GROUP_ONLY="$(jq -c .merge_group_only <<<"$classes")" \
    ALWAYS_RUN="$(jq -c .always_run <<<"$classes")" \
    GITHUB_STEP_SUMMARY="$work/step-summary" "$script_dir/ci-ok.sh" 2>&1)
  status=$?
  set -e
  output=$(jq -r --arg caller "$caller" '.selected_by[$caller]' <<<"$classes")
}

shutdown_lines=('The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.'
  'Process completed with exit code 143.')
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
  check_runs changes lint "$leg" "${leg% (leg 1)} (leg 2)"
  annotations "$leg" 'Process completed with exit code 1.'
  run_real_classes "$caller" failure
  check "fails" "$(is "$status" 1)"
  check "names $caller's failure" \
    "$(contains "$out" "^$caller: failure (selected: needs.changes.outputs.$output is true)\$")"
  check "says the job failed" \
    "$(contains "$out" 'a selected job must succeed, and this one failed: its log says what broke$')"

  echo "case: a leg of $removed the platform killed reads as a runner shutdown of $caller"
  check_runs changes lint "$leg" "${leg% (leg 1)} (leg 2)"
  annotations "$leg" "${shutdown_lines[@]}"
  run_real_classes "$caller" failure
  check "fails" "$(is "$status" 1)"
  check "reads $caller as cancelled" \
    "$(contains "$out" "^$caller: cancelled (selected: needs.changes.outputs.$output is true)\$")"
  check "says a runner shutdown cut it off" "$(contains "$out" 'a runner shutdown cut this one off')"

  echo "case: control, every leg of $removed passed"
  check_runs changes lint "$leg" "${leg% (leg 1)} (leg 2)"
  run_real_classes "$caller" success
  check "passes" "$(is "$status" 0)"
done

echo "case: GitHub refuses the check runs of this head"
# The read is tried three times and the verdict is reached without it: a read that did not
# happen is no evidence that the platform killed anything, so the failure stands as a failure
# and the warning says why the two could not be told apart.
rm -f "$work/check-runs"
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" \
  "$(contains "$out" '^typecheck: failure (selected: needs.changes.outputs.typecheck is true)$')"
check "warns that it could not tell a shutdown from a failure" \
  "$(contains "$out" '::warning::GitHub refused the check runs on abc123 at every attempt gh-read.sh made')"

summary "ci-ok.sh fails unless every job changes selected succeeded"
