#!/usr/bin/env bash
# Tests for `ci-ok.sh`: ci-ok passes only when every job the always-run list names succeeded,
# every job `changes` selected succeeded, and every job it did not select succeeded or was
# skipped.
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
# the script takes the event as a string and knows no workflow's
# triggers. docs also stands for one of the slow suites, whose output a pull request
# without the job's own `lane:<output>` label holds false whatever the tool
# answered: seven cases hand the run the tool's own answer beside the outputs, bazel_units
# (with_units below), and hold the report to telling that skip from a job the change never
# reached, and to naming such a job as not run at this head, with its own lane label, in its log
# and its job summary, only where the pull request held it back. One case hands it a `changes`
# that wrote selector_failed=true, which fails the run on that output alone, and one a `changes`
# that wrote it false. One case evaluates the EVENT ci.yaml's verdict step hands the script and
# holds a dispatch naming as-pull-request-labels to the verdict a pull request gets.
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

# `changes` publishes the tool's own answer beside its outputs (ci.yaml's changes job,
# bazel_units): each job whose units the tool reached, and their legs, as the JSON text toJSON()
# gives. The slow suites' outputs carry a `lane:<output>` term in front of that answer, so on a
# pull request without that label the output is false whatever the tool said; docs stands for one
# of them below.
with_units() { # with_units <outputs> <job the tool reached>...
  local outputs=$1
  shift
  jq -nc --argjson outputs "$outputs" \
    '$outputs + {bazel_units: ($ARGS.positional | map({key: ., value: {(.): [1]}}) | from_entries | tojson)}' \
    --args "$@"
}
# The tool reached docs and the output is false: only the missing label can have done that.
gated_selects=$(with_units "$selects" typecheck worker-image docs)
# The tool did not reach docs, so the label decided nothing and the output would be false with it too.
unmatched_selects=$(with_units "$selects" typecheck worker-image)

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

echo "case: changes wrote selector_failed=true, and every job it started succeeded"
# A first job that cannot answer starts every job whole, so every other rule passes; the
# output alone fails the run.
failed_selects=$(jq -c '. + {typecheck: "true", envoy_client: "true", worker_image: "true", docs: "true", selector_failed: "true"}' <<<"$selects")
run_ci_ok "$(needs success "$failed_selects" success typecheck=success envoy-client=success worker-image=success docs=success)"
check "fails" "$(is "$status" 1)"
check "names the output and what it means" \
  "$(contains "$out" "^::error::changes could not answer which targets this change reaches (needs.changes.outputs.selector_failed is true), so it started every job whole and this run cannot pass; its log says what failed\$")"
check "and no job's result" "$(is "$(grep -c '^::error::' <<<"$out")" 1)"

echo "case: changes wrote selector_failed=false"
run_ci_ok "$(needs success "$(jq -c '. + {selector_failed: "false"}' <<<"$selects")" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes" "$(is "$status" 0)"

echo "case: the full browser lane covers the skipped pull-request subset"
saved_selected_by=$selected_by
saved_pull_request_only=$pull_request_only
saved_merge_group_only=$merge_group_only
selected_by='{"dispatch-browser": "dispatch_browser", "dispatch-browser-pr": "dispatch_browser_pr"}'
pull_request_only='["dispatch-browser-pr"]'
merge_group_only='[]'
browser_outputs=$(with_units '{"dispatch_browser": "true", "dispatch_browser_pr": "false"}' \
  dispatch-browser dispatch-browser-pr)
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
merge_group_only=$saved_merge_group_only

echo "case: a job changes did not select, skipped, beside a selected one that succeeded"
run_ci_ok "$(needs success '{"typecheck": "true", "envoy_client": "false", "worker_image": "false", "docs": "false"}' success \
  typecheck=success envoy-client=skipped worker-image=skipped docs=skipped)"
check "passes" "$(is "$status" 0)"
check "prints worker-image unselected" \
  "$(contains "$out" '^worker-image: skipped (not selected: needs.changes.outputs.worker_image is false)$')"

echo "case: a selected job was cancelled"
# A selected job reads `cancelled` when its own `timeout-minutes` cut it off, when the run was
# cancelled, or when a force-cancel ended it: none of the three is its selection's doing, so the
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
# true, and a pull request, an approval's run and a dispatch of a branch set it to the tool's
# answer.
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

echo "case: the tool reached docs and the pull request has no lane label, so changes held it back"
run_ci_ok "$(needs success "$gated_selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes, as it does for any job changes did not select" "$(is "$status" 0)"
check "says the pull request held it back, not the tool" \
  "$(contains "$out" "^docs: skipped (not selected: reached by the tool, held back on a pull request: the merge queue runs the suites bazel-diff reaches from its own base, which may be fewer than this head's selection)\$")"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"
# The line above sits among the jobs that ran, in the same `<job>: <result>` shape, and the pass
# line after it says every job changes selected succeeded: read together they let a green ci-ok
# stand for a docs that never ran. So the verdict names docs once more, after the pass line and
# in a shape of its own, and the job summary sets it apart from the jobs that ran and passed.
# Match each whole line: a prefix alone misses a lost merge-queue explanation or stated-need
# condition, even when it still carries the right lane label.
not_run_docs="not run at this head: docs (reached by the tool, held back on a pull request; the merge queue runs the suites bazel-diff reaches from its own base, which may be fewer than this head's selection, and lane:docs runs it here only for a need the pull request names)"
check "names docs after the pass line as not run at this head" \
  "$(contains "$(sed -n '/^changes and lint succeeded/,$p' <<<"$out")" "^$not_run_docs\$")"
check "the job summary names docs as not run at this head" \
  "$(contains "$step_summary" "^- $not_run_docs\$")"
check "the job summary lists the jobs that ran and passed apart from it" \
  "$(contains "$step_summary" '^\*\*Ran and passed at this head:\*\* changes, lint, typecheck, worker-image$')"
check "the job summary's headline says the verdict passed" "$(contains "$step_summary" '^### ci-ok: success, ')"
check "one notice annotation names docs as not run, for the pull request's page" \
  "$(contains "$out" "^::notice title=ci-ok did not run every job the tool reached at this head::$not_run_docs\$")"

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
check "and so does the notice" "$(contains "$out" "^::notice title=ci-ok did not run every job the tool reached at this head::$not_run_docs\$")"

echo "case: the not-run line names each held-back job's own lane label"
# The label that turns one held-back job on is lane:<its changes output>, which is not its job id:
# envoy-client's output is envoy_client, so the line must say lane:envoy_client, never a label
# that turns on nothing.
envoy_gated=$(with_units "$selects" typecheck envoy-client worker-image)
run_ci_ok "$(needs success "$envoy_gated" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes" "$(is "$status" 0)"
check "names envoy-client with its output's label" \
  "$(contains "$out" "^not run at this head: envoy-client (reached by the tool, held back on a pull request; the merge queue runs the suites bazel-diff reaches from its own base, which may be fewer than this head's selection, and lane:envoy_client runs it here only for a need the pull request names)\$")"
check "and no label named for the job id" "$(is "$(contains "$out" 'lane:envoy-client')" false)"
# The line is what an author reads on a green ci-ok: it says where the suite runs and names the
# one label that runs it here, never the label that runs every slow suite
# (.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request).
check "and asks for no full-ci" "$(is "$(contains "$out" 'full-ci')" false)"
check "and names docs, which the tool did not reach, nowhere as not run" \
  "$(is "$(contains "$out" 'not run at this head: docs')" false)"

echo "case: two held-back jobs share one notice, joined by the workflow command's newline"
# One annotation for all of them (ci-ok.sh's notice): its data is each not-run line joined by %0A,
# with no %0A after the last. A version that wrote one notice per job, or kept the trailing %0A,
# fails here.
both_gated=$(with_units "$selects" typecheck envoy-client worker-image docs)
run_ci_ok "$(needs success "$both_gated" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes" "$(is "$status" 0)"
check "writes exactly one notice" "$(is "$(grep -c '^::notice' <<<"$out")" 1)"
not_run_envoy="not run at this head: envoy-client (reached by the tool, held back on a pull request; the merge queue runs the suites bazel-diff reaches from its own base, which may be fewer than this head's selection, and lane:envoy_client runs it here only for a need the pull request names)"
check "whose data is the two not-run lines joined by %0A, in NEEDS order" \
  "$(is "$(grep '^::notice' <<<"$out")" "::notice title=ci-ok did not run every job the tool reached at this head::$not_run_envoy%0A$not_run_docs")"

echo "case: the tool did not reach docs on a pull request, where the label would have changed nothing"
run_ci_ok "$(needs success "$unmatched_selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes" "$(is "$status" 0)"
check "keeps today's wording" \
  "$(contains "$out" '^docs: skipped (not selected: needs.changes.outputs.docs is false)$')"
check "says nothing about a pull request holding it back" "$(is "$(contains "$out" 'held back on a pull request')" false)"
check "names no job as not run at this head" "$(is "$(contains "$out" 'not run at this head')" false)"
check "writes no job summary" "$(is "$step_summary" "")"
check "and writes no notice" "$(is "$(contains "$out" '^::notice')" false)"

echo "case: the tool reached docs and the pull request carries lane:docs, so docs ran"
labelled_selects=$(with_units "$selects_docs" typecheck worker-image docs)
run_ci_ok "$(needs success "$labelled_selects" success typecheck=success envoy-client=skipped worker-image=success docs=success)"
check "passes" "$(is "$status" 0)"
check "prints docs as selected" "$(contains "$out" '^docs: success (selected: needs.changes.outputs.docs is true)$')"
check "names no job as not run at this head" "$(is "$(contains "$out" 'not run at this head')" false)"
check "writes no job summary" "$(is "$step_summary" "")"
check "and writes no notice" "$(is "$(contains "$out" '^::notice')" false)"

echo "case: a merge-group run never names a lane label, since the label term of those outputs is already true there"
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
# leg's result reaches ci-ok whole when the legs are jobs of the called file and the one `if:` a
# job of that file carries is its own units' presence in `bazel_units` (the first job lists every
# unit that has a reached target, and a job skipped by that test has nothing to fail:
# .github/ci-notes/ci.md#how-the-changes-job-selects-jobs-and-targets-with-bazel). No job of the
# file waits for the legs to pass their result on: such a job's only work
# is a test of `needs.*.result`, and it costs a second wait for a runner between the last leg and
# ci-ok (.github/ci-notes/ci.md#a-job-split-into-legs-is-judged-through-its-caller).
# Each case below takes one caller as ci.yaml calls it, the classes ci-ok-classes.sh reads off
# ci.yaml, and two legs of the file, named as GitHub names their check runs.
# A stable proof job (.github/ci-notes/ci.md#the-stable-proof-names-and-what-each-one-covers) is
# the one other job such a file may hold an `if:` on: it declares no unit, its steps are the
# checkout and the evaluation of .github/actions/ci-unit-result alone, and its `if:` is
# `!cancelled()` and a producing job of the file planning its proof, an output that job writes from
# a ci-unit-result step in plan mode. That plan step names the evaluation's own proof (or unit) and
# `changes` input, carries no `continue-on-error`, and runs with no `if:`, with `!cancelled()`, or
# with `!cancelled()` beside a `changes` that succeeded. Both steps name exactly one of proof and
# unit, as a literal string with no expression in it, and both pass `changes` as
# `${{ inputs.ci-ok-changes }}` itself: an expression is evaluated in each job's own step context,
# so two equal texts, such as one that reads a step only the producing job has, can give the two
# jobs different values, and only a literal or the one input both jobs read proves them equal.
# The `!cancelled()` and `changes` guard skips the plan only where `changes` did not succeed, and
# ci-ok fails such a run whatever the other jobs did (`.github/scripts/ci-ok.sh#rows`: "changes
# ended <result>; ... ci-ok passes only when it succeeded"). So the job ends skipped only where the
# plan of its own proof found the target unselected, or in a run ci-ok fails anyway, and with no
# unit it has nothing to run then; a job with a unit is held to the whole rule.
# gate_facts <caller> <legs job> <removed job> [<workflows directory>]: one line of facts read off
# ci.yaml and the file the caller calls: whether ci-ok needs the caller, the file, the job ids of
# the file whose `if:` is anything but a test of its own units' presence in `bazel_units` (each a
# BAZEL_UNIT or BAZEL_UNIT_<n> of the job's env:, joined by ||) beside, at most, the caller's
# fail-open term (a `changes` whose result is not success, which only adds runs), stable proof jobs
# apart, whether the removed job is still in it, and the check runs of the legs job's first two
# legs.
gate_facts() {
  python3 - "${4:-$script_dir/../workflows}" "$1" "$2" "$3" <<'PY'
import pathlib, re, sys, yaml
root, caller, legs, removed = pathlib.Path(sys.argv[1]).resolve(), *sys.argv[2:]
ci = yaml.safe_load((root / "ci.yaml").read_text())
jobs = ci["jobs"]
needed = caller in (jobs["ci-ok"].get("needs") or [])
uses = str(jobs[caller].get("uses", ""))
called = yaml.safe_load((root.parent.parent / uses.removeprefix("./")).read_text())["jobs"]
UNIT_TERM = re.compile(r"fromJSON\(fromJSON\(inputs\.ci-ok-changes \|\| '\{\}'\)\.outputs\.bazel_units"
                       r" \|\| '\{\}'\)\['([^']+)'\]\['([^']+)'\] != null")
# The fail-open term (.github/ci-notes/ci.md#the-fail-open-jobs-and-what-they-buy-while-changes-is-broken),
# word for word: it only adds runs, so beside a unit term it skips no job that has a unit to run.
FAIL_OPEN = "fromJSON(inputs.ci-ok-changes || '{}').result != 'success'"
def units(job):
    return {str(value).split("/", 1)[1].split("[", 1)[0] for key, value in (job.get("env") or {}).items()
            if re.fullmatch(r"BAZEL_UNIT(_[2-9])?", str(key)) and str(value).startswith(f"{caller}/")}
PROOF_ACTION = "./.github/actions/ci-unit-result"
CHECKOUT = re.compile(r"actions/checkout@[0-9a-f]{40}")
PROOF_IF = re.compile(r"!cancelled\(\) && needs\.([A-Za-z0-9_-]+)\.outputs\.([A-Za-z0-9_-]+) == 'planned'")
STEP_KEYS = {"name", "uses", "with"}
PLAN_IFS = {"", "!cancelled()", "!cancelled() && fromJSON(inputs.ci-ok-changes || '{}').result == 'success'"}
def condition_of(step):
    return str(step.get("if", "")).strip().removeprefix("${{").removesuffix("}}").strip()
# The one `changes` value both steps may pass, as an expression of the caller's input.
CHANGES = "inputs.ci-ok-changes"
def names(step):
    given = step.get("with") or {}
    return str(given.get("proof") or ""), str(given.get("unit") or ""), str(given.get("changes") or "")
def literal(evaluation):
    proof, unit, changes = names(evaluation)
    value = changes.strip()
    return (bool(proof) != bool(unit) and "${{" not in proof + unit
            and value.startswith("${{") and value.endswith("}}")
            and value.removeprefix("${{").removesuffix("}}").strip() == CHANGES)
def plans(producer, output, evaluation):
    job = called.get(producer) or {}
    written = re.fullmatch(r"\$\{\{ steps\.([A-Za-z0-9_-]+)\.outputs\.state \}\}",
                           str((job.get("outputs") or {}).get(output, "")))
    return bool(written) and literal(evaluation) and any(
        isinstance(step, dict) and step.get("id") == written[1] and step.get("uses") == PROOF_ACTION
        and (step.get("with") or {}).get("mode") == "plan" and names(step) == names(evaluation)
        and condition_of(step) in PLAN_IFS and step.get("continue-on-error", False) is False
        for step in job.get("steps") or [])
def stable_proof(job):
    steps = job.get("steps") or []
    if (any(re.fullmatch(r"BAZEL_UNIT(_[2-9])?", str(key)) for key in (job.get("env") or {}))
            or len(steps) != 2 or not all(isinstance(step, dict) for step in steps)):
        return False
    checkout, evaluation = steps
    if (set(checkout) - STEP_KEYS or not CHECKOUT.fullmatch(str(checkout.get("uses", "")))
            or set(evaluation) - STEP_KEYS or evaluation.get("uses") != PROOF_ACTION
            or (evaluation.get("with") or {}).get("mode", "evaluate") != "evaluate"):
        return False
    read = PROOF_IF.fullmatch(condition_of(job))
    needs = job.get("needs") or []
    return (bool(read) and read[1] in ([needs] if isinstance(needs, str) else needs)
            and plans(read[1], read[2], evaluation))
def own_if(job):
    if stable_proof(job):
        return False
    condition = str(job.get("if", "")).strip()
    condition = condition.removeprefix("${{").removesuffix("}}").strip()
    if not condition:
        return False
    own = units(job)
    rest = UNIT_TERM.sub(lambda m: "" if m[1] == caller and m[2] in own else m[0], condition)
    if rest == condition:
        return True
    rest = rest.replace(FAIL_OPEN, "")
    return not re.fullmatch(r"[\s|]*", rest)
with_if = ",".join(sorted(j for j, job in called.items() if own_if(job or {}))) or "none"
matrix = (called[legs].get("strategy") or {}).get("matrix", {}).get("leg")
first = matrix[0] if isinstance(matrix, list) else 1
name = f"{caller} / " + str(called[legs]["name"])
leg, leg2 = (name.replace("${{ matrix.leg }}", str(n)) for n in (first, first + 1))
print(f"needed={needed}|file={uses}|if={with_if}|removed_present={removed in called}|leg2={leg2}|leg={leg}")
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
  leg2=${facts#*|leg2=}
  leg2=${leg2%%|leg=*}
  echo "case: a failing leg of $removed fails ci-ok through $caller, with no job between them"
  check "ci-ok needs $caller" "$(contains "$facts" '^needed=True|')"
  check "the file $caller calls holds no job $removed" "$(contains "$facts" '|removed_present=False|')"
  check "no job of that file but a stable proof job carries an if: but its own units' presence and the fail-open term, which only adds runs, so none ends skipped while it has a unit to run" \
    "$(contains "$facts" '|if=none|')"
  check_runs changes lint "$leg" "$leg2"
  annotations "$leg" 'Process completed with exit code 1.'
  run_real_classes "$caller" failure
  check "fails" "$(is "$status" 1)"
  check "names $caller's failure" \
    "$(contains "$out" "^$caller: failure (selected: needs.changes.outputs.$output is true)\$")"
  check "says the job failed" \
    "$(contains "$out" 'a selected job must succeed, and this one failed: its log says what broke$')"

  echo "case: a leg of $removed the platform killed reads as a runner shutdown of $caller"
  check_runs changes lint "$leg" "$leg2"
  annotations "$leg" "${shutdown_lines[@]}"
  run_real_classes "$caller" failure
  check "fails" "$(is "$status" 1)"
  check "reads $caller as cancelled" \
    "$(contains "$out" "^$caller: cancelled (selected: needs.changes.outputs.$output is true)\$")"
  check "says a runner shutdown cut it off" "$(contains "$out" 'a runner shutdown cut this one off')"

  echo "case: control, every leg of $removed passed"
  check_runs changes lint "$leg" "$leg2"
  run_real_classes "$caller" success
  check "passes" "$(is "$status" 0)"
done

# plan_step <if:> <proof> <changes> [<key line>]: gate-legs' plan step, with that condition (none
# where it is empty), proof and changes input, and one more key line where one is given.
plan_step() {
  printf '      - id: proof-plan\n'
  [ -z "$1" ] || printf '        if: %s\n' "$1"
  [ -z "${4:-}" ] || printf '        %s\n' "$4"
  printf '        uses: ./.github/actions/ci-unit-result\n        with:\n          proof: %s\n' "$2"
  printf '          changes: %s\n          mode: plan\n' "$3"
}
# The guard daemon-go-legs' plan step carries, and the changes input it and the evaluation name.
guard=$(cat <<'YAML'
${{ !cancelled() && fromJSON(inputs.ci-ok-changes || '{}').result == 'success' }}
YAML
)
changes='${{ inputs.ci-ok-changes }}'

# proof_gate <case> <job> [<plan step>]: gate_facts' line for a scratch ci.yaml whose ci-ok needs
# `gate`, which calls a file of gate-legs, one unit's legs that plan a proof in the ci-unit-result
# step given (output proof; by default the guarded plan of a-proof) and write another output from
# a step of their own (output other), and of the job given, its YAML indented as a job of that file.
proof_gate() {
  local root="$work/proof-gate-$1/.github/workflows"
  mkdir -p "$root"
  cat > "$root/ci.yaml" <<'YAML'
jobs:
  gate:
    uses: ./.github/workflows/ci-job-gate.yaml
  ci-ok:
    needs: [gate]
YAML
  cat > "$root/ci-job-gate.yaml" <<'YAML'
jobs:
  gate-legs:
    name: gate (share ${{ matrix.leg }})
    if: fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['gate']['legs'] != null
    strategy:
      matrix:
        leg: [1, 2]
    outputs:
      proof: ${{ steps.proof-plan.outputs.state }}
      other: ${{ steps.other.outputs.state }}
    env:
      BAZEL_UNIT: gate/legs[2]
    steps:
      - id: other
        run: echo state=planned >> "$GITHUB_OUTPUT"
YAML
  printf '%s\n' "${3:-$(plan_step "$guard" a-proof "$changes")}" "$2" >> "$root/ci-job-gate.yaml"
  gate_facts gate gate-legs gate-removed "$root"
}
proof_job=$(cat <<'YAML'
  unit-proof:
    name: unit gate/a-proof
    needs: gate-legs
    if: ${{ !cancelled() && needs.gate-legs.outputs.proof == 'planned' }}
    runs-on: ubuntu-24.04-arm
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          sparse-checkout: .github
          persist-credentials: false
      - uses: ./.github/actions/ci-unit-result
        with:
          proof: a-proof
          changes: ${{ inputs.ci-ok-changes }}
          result: ${{ needs.gate-legs.result }}
YAML
)
other_step=$'\n      - run: echo more'
unit_env=$'    env:\n      BAZEL_UNIT: gate/proof\n    steps:'

echo "case: a stable proof job, skipped where its producer planned no proof, is the one other if: a legs file holds"
check "a unit-less job of the checkout and the evaluation, run where its producer's plan step planned it, carries no other if:" \
  "$(contains "$(proof_gate accepted "$proof_job")" '|if=none|')"
check "  but not with a step of any other kind" \
  "$(contains "$(proof_gate other-step "$proof_job$other_step")" '|if=unit-proof|')"
check "  nor with an if: that reads no plan output" \
  "$(contains "$(proof_gate no-plan "${proof_job/" && needs.gate-legs.outputs.proof == 'planned'"/}")" '|if=unit-proof|')"
check "  nor with an if: that reads an output no plan step writes" \
  "$(contains "$(proof_gate other-output "${proof_job/outputs.proof/outputs.other}")" '|if=unit-proof|')"
check "  nor with a unit of its own, which the whole rule holds" \
  "$(contains "$(proof_gate with-unit "${proof_job/"    steps:"/"$unit_env"}")" '|if=unit-proof|')"
check "  and a plan step with no if: or with !cancelled() alone carries none either" \
  "$(contains "$(proof_gate plain-plan "$proof_job" "$(plan_step '' a-proof "$changes")")$(proof_gate uncancelled-plan "$proof_job" "$(plan_step '${{ !cancelled() }}' a-proof "$changes")")" '|if=none|.*|if=none|')"
check "  but not where the plan step plans another proof" \
  "$(contains "$(proof_gate other-proof "$proof_job" "$(plan_step "$guard" another-proof "$changes")")" '|if=unit-proof|')"
check "  nor where it reads another changes input" \
  "$(contains "$(proof_gate other-changes "$proof_job" "$(plan_step "$guard" a-proof "'{}'")")" '|if=unit-proof|')"
check "  nor where its if: is false, so it never writes the plan" \
  "$(contains "$(proof_gate false-plan "$proof_job" "$(plan_step '${{ false }}' a-proof "$changes")")" '|if=unit-proof|')"
check "  nor where its if: is any other condition" \
  "$(contains "$(proof_gate other-condition "$proof_job" "$(plan_step "\${{ !cancelled() && github.event_name == 'merge_group' }}" a-proof "$changes")")" '|if=unit-proof|')"
check "  nor where it carries continue-on-error: true" \
  "$(contains "$(proof_gate continue-plan "$proof_job" "$(plan_step "$guard" a-proof "$changes" 'continue-on-error: true')")" '|if=unit-proof|')"
# A step only gate-legs has, so an expression that reads it gives gate-legs that step's value and
# the proof job its fallback.
identity_step=$(cat <<'YAML'
      - id: identity
        run: printf 'proof=component-inputs\nchanges={}\n' >> "$GITHUB_OUTPUT"
YAML
)
proof_expression="\${{ steps.identity.outputs.proof || 'a-proof' }}"
changes_expression="\${{ steps.identity.outputs.changes || inputs.ci-ok-changes }}"
check "  nor where both steps name the proof by one expression text, which each job evaluates in its own steps" \
  "$(contains "$(proof_gate expression-proof "${proof_job/"proof: a-proof"/"proof: $proof_expression"}" "$identity_step"$'\n'"$(plan_step "$guard" "$proof_expression" "$changes")")" '|if=unit-proof|')"
check "  nor where both steps pass changes as one expression text other than the caller's input" \
  "$(contains "$(proof_gate expression-changes "${proof_job/"changes: $changes"/"changes: $changes_expression"}" "$identity_step"$'\n'"$(plan_step "$guard" a-proof "$changes_expression")")" '|if=unit-proof|')"

echo "case: a dispatch naming as-pull-request-labels is judged as a pull request is"
# (.github/ci-notes/ci.md#a-dispatch-that-selects-as-a-pull-request.) The EVENT ci.yaml's verdict
# step hands ci-ok.sh, its expression read off ci.yaml and evaluated as the runner evaluates it
# (ci_router_outputs.py --verdict-event) over the event and what changes wrote: pull_request where
# the changes job's pull_request output says the run selects as one, the event's own name otherwise.
event_of() { # event_of <event> <changes outputs>
  "$script_dir/ci_router_outputs.py" "$script_dir/../workflows/ci.yaml" --event "$1" --changes-outputs "$2" --verdict-event
}
check "a dispatch whose changes says it selects as a pull request is handed pull_request" \
  "$(is "$(event_of workflow_dispatch '{"pull_request": "true"}')" pull_request)"
check "a dispatch that does not is handed its own event" "$(is "$(event_of workflow_dispatch '{"pull_request": ""}')" workflow_dispatch)"
check "a pull request whose changes wrote nothing is still handed pull_request" "$(is "$(event_of pull_request '{}')" pull_request)"
check "a merge group is handed merge_group" "$(is "$(event_of merge_group '{"pull_request": ""}')" merge_group)"
as_pr_selects=$(jq -c '. + {pull_request: "true", dispatch_browser_pr: "true"}' <<<"$gated_selects")
as_pr_needs=$(needs success "$as_pr_selects" success typecheck=success envoy-client=skipped worker-image=skipped docs=skipped \
  dispatch-browser-pr=success)
run_ci_ok "$as_pr_needs" "$(event_of workflow_dispatch "$as_pr_selects")"
dispatched_out=$out dispatched_status=$status
run_ci_ok "$as_pr_needs" pull_request
check "it passes as the pull request does" "$(is "$dispatched_status/$status" 0/0)"
check "  with the pull request's verdict, line for line" "$(is "$dispatched_out" "$out")"
check "  which names docs as held back on a pull request and not run at this head" \
  "$(contains "$dispatched_out" "^$not_run_docs\$")"
check "  reads dispatch-browser-pr, which only a pull request runs, as selected" \
  "$(contains "$dispatched_out" '^dispatch-browser-pr: success (selected: needs.changes.outputs.dispatch_browser_pr is true on a pull_request)$')"
check "  and worker-image, which only a merge group runs, as not selected, though its output is true" \
  "$(contains "$dispatched_out" '^worker-image: skipped (not selected: it runs only on merge_group, and this run is pull_request)$')"
plain_selects=$(jq -c '. + {pull_request: ""}' <<<"$gated_selects")
run_ci_ok "$(needs success "$plain_selects" success typecheck=success envoy-client=skipped worker-image=skipped docs=skipped)" \
  "$(event_of workflow_dispatch "$plain_selects")"
check "the same dispatch without the input names no job held back" "$(is "$(contains "$out" 'not run at this head')" false)"
real_classes=$("$script_dir/ci-ok-classes.sh" "$script_dir/../workflows/ci.yaml")
check "ci.yaml's one job that only a pull request runs and ci-ok judges is the one ci-ok reads as such" \
  "$(is "$(jq -c '.pull_request_only | sort' <<<"$real_classes")" '["dispatch-browser-pr"]')"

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
