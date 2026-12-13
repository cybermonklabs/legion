#!/usr/bin/env bash
# Tests for `ci-ok.sh`: ci-ok passes only when every job the always-run list names succeeded,
# every job `changes` selected succeeded, and every job it did not select succeeded or was
# skipped.
#
# Every input of ci-ok.sh but the one GitHub read below comes from its environment, so each case
# hands it the NEEDS ci.yaml's ci-ok job builds with `toJSON(needs)`, which ci-ok-report.sh builds
# for its early post too, and the SELECTED_BY, PULL_REQUEST_ONLY, PULL_REQUEST_ON_SCHEDULE,
# MERGE_GROUP_ONLY and ALWAYS_RUN ci-ok-classes.sh reads off ci.yaml's jobs, shrunk to five selected
# jobs in the shapes ci.yaml gives them: typecheck, envoy-client and docs, each selected by its own
# output, worker-image, which also runs on merge groups and schedules, and dispatch-browser-pr,
# initially pull-request-only; the real-class cases also exercise its scheduled exception.
# The always-run list is ci.yaml's own `changes` and lint, and a third job, smoke-gate, for the
# cases that prove the list is read rather than hard-coded. The script takes the event as a
# string and knows no workflow's
# triggers. Held-work cases supply the configured planner's explicit measured projection,
# rather than infer a hold from a false caller output or a label. Planner failure and missing
# projection metadata must fail independently of successful jobs. Three cases hold download-retry,
# the caller only a run started by hand with download-retry=true selects: its skip is never named
# held back, it must succeed once selected, and ci.yaml's fault-lane outputs and the four gates of
# ci-job-download-retry.yaml turn on in that run alone.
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
# one of them, each answered as `gh api --jq` would print it. A missing check-runs file is that
# route refusing the read, and a refuse-annotations file is the annotations route refusing every
# read.
mkdir "$work/bin"
# The real sleep, for the stand-in gh's slow mode below: the `sleep` this PATH gets is a no-op.
real_sleep=$(command -v sleep)
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
set -euo pipefail
case "\$*" in
  *"/commits/abc123/check-runs"*)
    if [ ! -e "$work/check-runs" ]; then echo "HTTP 502" >&2; exit 1; fi
    cat "$work/check-runs" ;;
  *"/check-runs/"*"/annotations"*)
    if [ -e "$work/refuse-annotations" ]; then echo "HTTP 502" >&2; exit 1; fi
    # A case that writes \$work/slow makes every annotations read take two seconds, so
    # runner-shutdown.sh's deadline is reached part way down its list.
    if [ -e "$work/slow" ]; then "$real_sleep" 2; fi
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

# runner-shutdown.sh reads through retry_fetch (.github/scripts/ci-retry.sh), which sleeps 10,
# 20, 40 and 80 seconds between its five attempts. Those waits are ci-retry.test.sh's to prove,
# by measuring them; here they would add 150 s to each case that exhausts a retry, so `sleep` is
# a no-op on this PATH.
cat > "$work/bin/sleep" <<'SH'
#!/usr/bin/env bash
exit 0
SH
chmod +x "$work/bin/sleep"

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

# Every case before "a selected job whose runner was shut down under it" runs over a head whose
# check runs carry no annotation at all, so nothing of it is read as a runner shutdown and a
# failure is a failure; from that case on, a case writes the annotations it reads.
check_runs changes lint typecheck envoy-client worker-image docs smoke-gate contracts

selected_by='{"typecheck": "typecheck", "envoy-client": "envoy_client", "worker-image": "worker_image", "docs": "docs", "dispatch-browser-pr": "dispatch_browser_pr"}'
pull_request_only='["dispatch-browser-pr"]'
pull_request_on_schedule='[]'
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
    '{changes: {result: $c, outputs: ({planner_failed: "false", held_back: "{}"} + $o)}, lint: {result: $l, outputs: {}}}')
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

# Snapshot source executor metadata, separate from the explicit held-work projection.
with_units() { # with_units <outputs> <job the tool reached>...
  local outputs=$1
  shift
  jq -nc --argjson outputs "$outputs" \
    '$outputs + {bazel_units: ($ARGS.positional | map({key: ., value: {(.): [1]}}) | from_entries | tojson)}' \
    --args "$@"
}
# The fixture explicitly holds docs; the neighboring control reaches no docs work.
gated_selects=$(with_units "$selects" typecheck worker-image docs | jq -c '. + {held_back: "{\"docs\":null}"}')
unmatched_selects=$(with_units "$selects" typecheck worker-image)

# run_ci_ok <needs> [<event>] [<always run>]: sets out, status and step_summary. The event
# defaults to pull_request and the always-run list to ci.yaml's own two jobs. MERGE_GROUP_ONLY and
# PULL_REQUEST_ON_SCHEDULE come from their lowercase variables, and are left out of the environment
# while those variables are unset. The GitHub half of the environment is the ci-ok job's own,
# pointed at the stand-in above: the head its check runs are on, the run they must belong to, and
# the stand-in `sleep` above that turns retry_fetch's waits off. GITHUB_STEP_SUMMARY is a fresh
# file of each case, never the summary of the job running this harness, and step_summary is what
# ci-ok.sh wrote to it.
run_ci_ok() {
  local merge_group=()
  [ -z "${merge_group_only+set}" ] || merge_group=("MERGE_GROUP_ONLY=$merge_group_only")
  local pr_schedule=()
  [ -z "${pull_request_on_schedule+set}" ] || pr_schedule=("PULL_REQUEST_ON_SCHEDULE=$pull_request_on_schedule")
  : > "$work/step-summary"
  set +e
  out=$(env PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
    HEAD_SHA=abc123 RUNNER_SHUTDOWN_READ_SECONDS="${read_seconds:-}" NEEDS="$1" EVENT="${2:-pull_request}" SELECTED_BY="$selected_by" \
    PULL_REQUEST_ONLY="$pull_request_only" "${pr_schedule[@]}" "${merge_group[@]}" ALWAYS_RUN="${3:-$always_run}" \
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

echo "case: configured planning failed although all admitted jobs succeeded"
failed_selects=$(jq -c '. + {typecheck: "true", envoy_client: "true", worker_image: "true", docs: "true", planner_failed: "true"}' <<<"$selects")
run_ci_ok "$(needs success "$failed_selects" success typecheck=success envoy-client=success worker-image=success docs=success)"
check "fails" "$(is "$status" 1)"
check "names the output and what it means" \
  "$(contains "$out" "^::error::changes did not produce a complete configured plan (needs.changes.outputs.planner_failed is not false), so this run cannot pass\$")"
check "and no job's result" "$(is "$(grep -c '^::error::' <<<"$out")" 1)"

echo "case: configured planning succeeded"
run_ci_ok "$(needs success "$(jq -c '. + {planner_failed: "false"}' <<<"$selects")" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes" "$(is "$status" 0)"

echo "case: changes wrote no held-work projection although every job succeeded"
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped | jq -c 'del(.changes.outputs.held_back)')"
check "fails" "$(is "$status" 1)"
check "names the missing projection" \
  "$(contains "$out" '^::error::changes has no valid held-work projection, so this run cannot pass$')"

echo "case: changes wrote a held-work projection that is not an object although every job succeeded"
run_ci_ok "$(needs success "$(jq -c '. + {held_back: "[]"}' <<<"$selects")" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "names the invalid projection" \
  "$(contains "$out" '^::error::changes has no valid held-work projection, so this run cannot pass$')"

echo "case: dispatch-browser-pr's false output is an ordinary unselected skip"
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
check "reads as an ordinary unselected skip" \
  "$(contains "$out" '^dispatch-browser-pr: skipped (not selected: needs.changes.outputs.dispatch_browser_pr is false)$')"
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

# Native merge-group-only work is also required on the daily full run.
echo "case: worker-image is not required on a pull request or ordinary dispatch"
for event in pull_request workflow_dispatch; do
  run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=skipped docs=skipped)" "$event"
  check "$event: passes" "$(is "$status" 0)"
  check "$event: prints why it is not selected" \
    "$(contains "$out" "^worker-image: skipped (not selected: it runs only on merge_group or schedule, and this run is $event)\$")"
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

echo "case: PULL_REQUEST_ON_SCHEDULE missing, or naming a job SELECTED_BY does not, is refused"
saved_pull_request_on_schedule=$pull_request_on_schedule
unset pull_request_on_schedule
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "missing: fails" "$(is "$status" 1)"
check "  naming the missing input" "$(contains "$out" '^::error::ci-ok.sh needs PULL_REQUEST_ON_SCHEDULE in its environment$')"
pull_request_on_schedule='["no-such-job"]'
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "naming a job SELECTED_BY does not: fails" "$(is "$status" 1)"
check "  naming the input whose job SELECTED_BY does not map" \
  "$(contains "$out" '^::error::PULL_REQUEST_ON_SCHEDULE is not a JSON array of jobs SELECTED_BY names: ')"
pull_request_on_schedule=$saved_pull_request_on_schedule
run_ci_ok "$(needs success "$selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "the same run with an empty schedule exception passes (control)" "$(is "$status" 0)"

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

echo "case: the explicit measured projection holds reached docs work"
held_selection=$(jq -n -L "$script_dir" --argjson map "$selected_by" --argjson out "$gated_selects" \
  --argjson pr "$pull_request_only" --argjson pr_schedule "$pull_request_on_schedule" --argjson mg "$merge_group_only" \
  'include "ci-ok"; selection("docs"; $map; $out; $pr; $pr_schedule; $mg; "pull_request")')
check "held work has no retired label-gate marker" "$(is "$(jq -r 'has("gated")' <<<"$held_selection")" false)"
run_ci_ok "$(needs success "$gated_selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes, as it does for any job changes did not select" "$(is "$status" 0)"
check "says the pull request held it back, not the tool" \
  "$(contains "$out" "^docs: skipped (not selected: reached by the tool, held back on a pull request: the merge group requests every required eligible target; native Bazel caches decide reuse)\$")"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"
# The line above sits among the jobs that ran, in the same `<job>: <result>` shape, and the pass
# line after it says every job changes selected succeeded: read together they let a green ci-ok
# stand for a docs that never ran. So the verdict names docs once more, after the pass line and
# in a shape of its own, and the job summary sets it apart from the jobs that ran and passed.
# Match the whole line so the required full-group population explanation cannot disappear.
not_run_docs="not run at this head: docs (reached by the tool, held back on a pull request; the merge group requests every required eligible target; native Bazel caches decide reuse)"
check "names docs after the pass line as not run at this head" \
  "$(contains "$(sed -n '/^changes and lint succeeded/,$p' <<<"$out")" "^$not_run_docs\$")"
check "the job summary names docs as not run at this head" \
  "$(contains "$step_summary" "^- $not_run_docs\$")"
check "the job summary lists the jobs that ran and passed apart from it" \
  "$(contains "$step_summary" '^\*\*Ran and passed at this head:\*\* changes, lint, typecheck, worker-image$')"
check "the job summary's headline says the verdict passed" "$(contains "$step_summary" '^### ci-ok: success, ')"
check "one notice annotation names docs as not run, for the pull request's page" \
  "$(contains "$out" "^::notice title=ci-ok did not run every job the tool reached at this head::$not_run_docs\$")"

echo "case: explicitly held work is still named beside a selected failure"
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

echo "case: the held projection names the concrete caller rather than an output alias"
envoy_gated=$(with_units "$selects" typecheck envoy-client worker-image | jq -c '. + {held_back: "{\"envoy-client\":null}"}')
run_ci_ok "$(needs success "$envoy_gated" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes" "$(is "$status" 0)"
check "names the held caller" \
  "$(contains "$out" "^not run at this head: envoy-client (reached by the tool, held back on a pull request; the merge group requests every required eligible target; native Bazel caches decide reuse)\$")"
check "and names docs, which the tool did not reach, nowhere as not run" \
  "$(is "$(contains "$out" 'not run at this head: docs')" false)"

echo "case: two held-back jobs share one notice, joined by the workflow command's newline"
# One annotation for all of them (ci-ok.sh's notice): its data is each not-run line joined by %0A,
# with no %0A after the last. A version that wrote one notice per job, or kept the trailing %0A,
# fails here.
both_gated=$(with_units "$selects" typecheck envoy-client worker-image docs | jq -c '. + {held_back: "{\"envoy-client\":null,\"docs\":null}"}')
run_ci_ok "$(needs success "$both_gated" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes" "$(is "$status" 0)"
check "writes exactly one notice" "$(is "$(grep -c '^::notice' <<<"$out")" 1)"
not_run_envoy="not run at this head: envoy-client (reached by the tool, held back on a pull request; the merge group requests every required eligible target; native Bazel caches decide reuse)"
check "whose data is the two not-run lines joined by %0A, in NEEDS order" \
  "$(is "$(grep '^::notice' <<<"$out")" "::notice title=ci-ok did not run every job the tool reached at this head::$not_run_envoy%0A$not_run_docs")"

echo "case: download-retry, whose output only a run started by hand turns on, is never named as held back"
# Graph reach cannot admit the manual-only caller or mark its skip as held back for the queue:
# the tool's answer names it, and the planner's held projection names pi-legion alone.
by_hand=$(with_units '{"typecheck": "true", "pi_legion": "false", "download_retry": "false"}' \
  typecheck pi-legion download-retry | jq -c '. + {held_back: "{\"pi-legion\":null}"}')
saved_selected_by=$selected_by saved_pull_request_only=$pull_request_only saved_merge_group_only=$merge_group_only
selected_by='{"typecheck": "typecheck", "pi-legion": "pi_legion", "download-retry": "download_retry", "dispatch-browser-pr": "dispatch_browser_pr"}'
pull_request_only='["dispatch-browser-pr"]'
merge_group_only='[]'
run_ci_ok "$(needs success "$by_hand" success typecheck=success pi-legion=skipped download-retry=skipped)"
check "passes" "$(is "$status" 0)"
check "says only a run started by hand selects download-retry" \
  "$(contains "$out" "^download-retry: skipped (not selected: needs.changes.outputs.download_retry is false: only a run started by hand with download-retry=true selects it)\$")"
check "names download-retry nowhere as not run at this head" "$(is "$(contains "$out" 'not run at this head: download-retry')" false)"
check "  nor in the job summary" "$(is "$(contains "$step_summary" 'download-retry')" false)"
check "while pi-legion's line still says the merge group runs it" \
  "$(contains "$out" "^not run at this head: pi-legion (reached by the tool, held back on a pull request; the merge group requests every required eligible target; native Bazel caches decide reuse)\$")"
check "so pi-legion's is the one not-run line" "$(is "$(grep -c '^not run at this head: ' <<<"$out")" 1)"

echo "case: in a run started by hand with download-retry=true, download-retry is selected and must succeed"
started=$(with_units '{"typecheck": "true", "pi_legion": "false", "download_retry": "true"}' typecheck)
run_ci_ok "$(needs success "$started" success typecheck=success pi-legion=skipped download-retry=success)" workflow_dispatch
check "passes when it succeeded" "$(is "$status" 0)"
check "  printing it as selected" \
  "$(contains "$out" '^download-retry: success (selected: needs.changes.outputs.download_retry is true)$')"
for result in skipped cancelled; do
  run_ci_ok "$(needs success "$started" success typecheck=success pi-legion=skipped "download-retry=$result")" workflow_dispatch
  check "fails when it ended $result" "$(is "$status" 1)"
  check "  naming it as selected" \
    "$(contains "$out" "^::error::download-retry ended $result, but changes selected it (needs.changes.outputs.download_retry is true)")"
done
selected_by=$saved_selected_by pull_request_only=$saved_pull_request_only merge_group_only=$saved_merge_group_only

echo "case: the fault-lane outputs and the four jobs' gates turn on only in a run started by hand with download-retry=true"
# ci.yaml's changes job writes download_retry, download_retry_sites, download_retry_images and
# download_retry_scope from the dispatch's own inputs and from nothing the planner answers
# (.github/ci-notes/ci-job-download-retry.md#the-four-jobs-that-prove-the-retries-run-only-in-a-hand-started-run):
# download-retry=true enables the lanes. all runs four jobs, images runs three image jobs,
# images-main runs the main image job, and omp-payload runs the OMP and Go module recovery sites
# and all three image jobs.
# Evaluate the real output and job conditions independently of the planner's answer.
read -r -d '' hand_run_program <<'PY' || true
import json, sys
from pathlib import Path
import yaml
sys.path.insert(0, sys.argv[1])
from workflow_expressions import Evaluator, interpolate, runs, text_of, workflow_inputs

root = Path(sys.argv[1]).parent.parent
called = yaml.safe_load((root / ".github/workflows/ci-job-download-retry.yaml").read_text())
CHILDREN = ("download-retry", "download-retry-images", "download-retry-images-apk", "download-retry-images-worker")
OUTPUTS = ("download_retry", "download_retry_sites", "download_retry_images", "download_retry_scope")
documents = {}
for line in sys.stdin:
    path, answer, event, ref, given = line.rstrip("\n").split("\t")
    if path not in documents:
        documents[path] = yaml.safe_load(Path(path).read_text())
    ci = documents[path]
    # YAML 1.1 reads the `on:` key as true.
    declared = (ci.get("on") or ci.get(True))["workflow_dispatch"]["inputs"]
    # A dispatch's inputs context holds every declared input, a boolean as a boolean and its
    # default where none was given; on any other event every input reads as null.
    if event == "workflow_dispatch":
        inputs = {name: spec.get("default", False if spec.get("type") == "boolean" else "")
                  for name, spec in declared.items()}
        for name, value in json.loads(given).items():
            inputs[name] = value == "true" if declared[name].get("type") == "boolean" else value
    else:
        inputs = dict.fromkeys(declared)
    changes = ci["jobs"]["changes"]["outputs"]
    context = {"github": {"event_name": event, "ref": ref, "run_attempt": "1"}, "inputs": inputs,
               "steps": {"select": {"outputs": dict.fromkeys(changes, answer)}}}
    try:
        values = {name: text_of(interpolate(changes[name], Evaluator(context))) for name in OUTPUTS}
        context["needs"] = {"changes": {"result": "success", "outputs": values}}
        caller = ci["jobs"]["download-retry"]
        passed = workflow_inputs(called, caller.get("with") or {}, context)
        gates = ",".join(f"{job}={str(runs(called['jobs'][job], Evaluator({'inputs': passed}), job)).lower()}"
                         for job in CHILDREN)
        print(f"{values['download_retry']}:{values['download_retry_sites']}:{values['download_retry_images']}"
              f"|{values['download_retry_scope']}|{str(runs(caller, Evaluator(context), 'download-retry')).lower()}|{gates}")
    except Exception as error:
        print(f"refused: {error}")
PY
# hand_run_rows: one scenario a line on stdin, <workflow> TAB <the select step's answer> TAB
# <event> TAB <ref> TAB <the dispatch's inputs as JSON>; one line a scenario on stdout,
# `<download_retry>:<sites>:<images>|<scope>|<caller runs>|<job>=<runs>,...`, or `refused: <why>`.
hand_run_rows() { PYTHONDONTWRITEBYTECODE=1 python3 -c "$hand_run_program" "$script_dir"; }
# hand_run_lanes <download-retry> <download-retry-images> <download-retry-images-apk>
# <download-retry-images-worker>: the gates' part of a line, each job's gate as given.
hand_run_lanes() {
  echo "download-retry=$1,download-retry-images=$2,download-retry-images-apk=$3,download-retry-images-worker=$4"
}
hand_run_labels=() hand_run_wants=() hand_run_scenarios=()
# hand_run_scenario <label> <want> <workflow> <select answer> <event> <ref> <dispatch inputs>
hand_run_scenario() {
  hand_run_labels+=("$1")
  hand_run_wants+=("$2")
  hand_run_scenarios+=("$3"$'\t'"$4"$'\t'"$5"$'\t'"$6"$'\t'"$7")
}
ci_yaml="$script_dir/../workflows/ci.yaml"
ci_text=$(cat "$ci_yaml")
retry_text="download_retry: \${{ inputs.download-retry && 'true' || 'false' }}"
# hand_run_mutant <name> <text> <replacement>: a copy of ci.yaml with that text replaced, and its
# path.
hand_run_mutant() {
  printf '%s\n' "${ci_text//"$2"/"$3"}" > "$work/$1.yaml"
  echo "$work/$1.yaml"
}
for scope in omitted all images images-main omp-payload; do
  given='{"download-retry": "true"}'
  [ "$scope" = omitted ] || given=$(jq -c --arg scope "$scope" '. + {"download-retry-scope": $scope}' <<<"$given")
  case $scope in
    images) want="true:false:true|images|true|$(hand_run_lanes false true true true)" ;;
    images-main) want="true:false:true|images-main|true|$(hand_run_lanes false true false false)" ;;
    omp-payload) want="true:true:true|omp-payload|true|$(hand_run_lanes true true true true)" ;;
    *) want="true:true:true|all|true|$(hand_run_lanes true true true true)" ;;
  esac
  for start in refs/heads/feature refs/heads/main every-job; do
    [ "$scope/$start" != omp-payload/every-job ] || continue
    ref=$start dispatch_inputs=$given
    if [ "$start" = every-job ]; then
      ref=refs/heads/feature dispatch_inputs=$(jq -c '. + {"every-job": "true"}' <<<"$given")
    fi
    for answer in true false; do
      hand_run_scenario "download-retry=true, scope $scope, $start, the planner answering $answer: the lanes the scope names" \
        "$want" "$ci_yaml" "$answer" workflow_dispatch "$ref" "$dispatch_inputs"
    done
  done
done
no_lane="false:false:false|all|false|$(hand_run_lanes false false false false)"
while IFS='|' read -r event ref dispatch_inputs; do
  for answer in true false; do
    hand_run_scenario "$event of $ref, inputs $dispatch_inputs, the planner answering $answer: no lane" \
      "$no_lane" "$ci_yaml" "$answer" "$event" "$ref" "$dispatch_inputs"
  done
done <<'RUNS'
pull_request|refs/pull/1/merge|{}
merge_group|refs/heads/gh-readonly-queue/main/pr-1-1111111111111111111111111111111111111111|{}
schedule|refs/heads/main|{}
workflow_dispatch|refs/heads/feature|{}
workflow_dispatch|refs/heads/feature|{"download-retry": "false"}
workflow_dispatch|refs/heads/feature|{"every-job": "true"}
workflow_dispatch|refs/heads/main|{}
workflow_dispatch|refs/tags/v1|{}
RUNS
for scope in images images-main omp-payload; do
  for enabled in omitted false; do
    for every in false true; do
      dispatch_inputs=$(jq -nc --arg scope "$scope" --arg every "$every" '{"download-retry-scope": $scope, "every-job": $every}')
      [ "$enabled" = omitted ] || dispatch_inputs=$(jq -c '. + {"download-retry": "false"}' <<<"$dispatch_inputs")
      hand_run_scenario "scope $scope alone, download-retry $enabled, every-job $every: no lane, and the scope stays $scope" \
        "false:false:false|$scope|false|$(hand_run_lanes false false false false)" "$ci_yaml" true workflow_dispatch \
        refs/heads/feature "$dispatch_inputs"
    done
  done
done
broken=$(hand_run_mutant hand-run-select "$retry_text" \
  "download_retry: \${{ inputs.download-retry && 'true' || steps.select.outputs.download_retry }}")
for event in pull_request merge_group; do
  hand_run_scenario "a download_retry that falls through to the planner's answer: a $event the planner reached starts the caller, which the no-lane cases refuse" \
    "true:false:false|all|true|$(hand_run_lanes false false false false)" "$broken" true "$event" refs/heads/feature '{}'
done
mapfile -t hand_run_got < <(printf '%s\n' "${hand_run_scenarios[@]}" | hand_run_rows)
check "every scenario was answered" "$(is "${#hand_run_got[@]}" "${#hand_run_scenarios[@]}")"
for at in "${!hand_run_scenarios[@]}"; do
  check "${hand_run_labels[$at]}" "$(is "${hand_run_got[$at]:-}" "${hand_run_wants[$at]}")"
done
broken=$(hand_run_mutant hand-run-misspelt "$retry_text" "${retry_text//download-retry/download_retry}")
misspelt=$(printf '%s\t%s\t%s\t%s\t%s\n' "$broken" false workflow_dispatch refs/heads/feature '{"download-retry": "true"}' |
  hand_run_rows)
check "a download_retry reading a misspelt input: the dispatch given download-retry=true is refused, never read as false" \
  "$(contains "$misspelt" '^refused: .*inputs\.download_retry')"

echo "case: omp-payload judges the proof without claiming ordinary CI passed"
saved_selected_by=$selected_by saved_pull_request_only=$pull_request_only saved_merge_group_only=$merge_group_only
selected_by=$(jq -c '. + {"download-retry": "download_retry"}' <<<"$selected_by")
omp_outputs='{"typecheck":"false","envoy_client":"false","worker_image":"false","docs":"false","dispatch_browser_pr":"false","download_retry":"true","download_retry_scope":"omp-payload","bazel_units":"{}"}'
omp_needs=$(needs success "$omp_outputs" skipped typecheck=skipped envoy-client=skipped worker-image=skipped docs=skipped download-retry=success)
run_ci_ok "$omp_needs" workflow_dispatch
check "accepts the excluded always-run lint job's skip" "$(is "$status" 0)"
check "states that this was not ordinary CI" "$(contains "$out" '^omp-payload proof succeeded; ordinary CI was not selected$')"
check "does not claim lint succeeded" "$(is "$(contains "$out" '^changes and lint succeeded')" false)"
for result in skipped failure cancelled; do
  run_ci_ok "$(jq --arg result "$result" '.["download-retry"].result = $result' <<<"$omp_needs")" workflow_dispatch
  check "requires the selected proof caller to succeed, not $result" "$(is "$status" 1)"
done
run_ci_ok "$(jq '.changes.result = "failure"' <<<"$omp_needs")" workflow_dispatch
check "still requires changes to succeed" "$(is "$status" 1)"
run_ci_ok "$(jq '.changes.outputs.planner_failed = "true"' <<<"$omp_needs")" workflow_dispatch
check "still requires an honest immutable plan" "$(is "$status" 1)"
run_ci_ok "$(jq '.changes.outputs.download_retry = "false"' <<<"$omp_needs")" workflow_dispatch
check "scope without its enabling flag cannot excuse lint's skip" "$(is "$status" 1)"
run_ci_ok "$omp_needs" schedule
check "a non-dispatch scope cannot excuse lint's skip" "$(is "$status" 1)"
selected_by=$saved_selected_by pull_request_only=$saved_pull_request_only merge_group_only=$saved_merge_group_only

echo "case: unrelated docs work is not described as held"
run_ci_ok "$(needs success "$unmatched_selects" success typecheck=success envoy-client=skipped worker-image=success docs=skipped)"
check "passes" "$(is "$status" 0)"
check "keeps today's wording" \
  "$(contains "$out" '^docs: skipped (not selected: needs.changes.outputs.docs is false)$')"
check "says nothing about a pull request holding it back" "$(is "$(contains "$out" 'held back on a pull request')" false)"
check "names no job as not run at this head" "$(is "$(contains "$out" 'not run at this head')" false)"
check "writes no job summary" "$(is "$step_summary" "")"
check "and writes no notice" "$(is "$(contains "$out" '^::notice')" false)"

echo "case: admitted docs work succeeds without a held projection"
labelled_selects=$(with_units "$selects_docs" typecheck worker-image docs)
run_ci_ok "$(needs success "$labelled_selects" success typecheck=success envoy-client=skipped worker-image=success docs=success)"
check "passes" "$(is "$status" 0)"
check "prints docs as selected" "$(contains "$out" '^docs: success (selected: needs.changes.outputs.docs is true)$')"
check "names no job as not run at this head" "$(is "$(contains "$out" 'not run at this head')" false)"
check "writes no job summary" "$(is "$step_summary" "")"
check "and writes no notice" "$(is "$(contains "$out" '^::notice')" false)"

echo "case: a merge group reports no pull-request placement hold"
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

echo "case: two jobs whose runners were shut down, both read inside the deadline"
# runner-shutdown.sh reads every failed job's annotations while its deadline has not passed, so
# a list the run reads whole is read as it always was, and no warning says it stopped. The run is
# a merge group's, since worker-image, the second job, runs on no other event.
check_runs changes lint typecheck envoy-client worker-image docs
annotations typecheck \
  'The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.' \
  'Process completed with exit code 143.'
annotations worker-image \
  'The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.' \
  'Process completed with exit code 143.'
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=failure docs=skipped)" merge_group
check "reads the first as cancelled" \
  "$(contains "$out" '^typecheck: cancelled (selected: needs.changes.outputs.typecheck is true)$')"
check "and the second" \
  "$(contains "$out" '^worker-image: cancelled (selected')"
check "says nothing of a deadline" "$(is "$(contains "$out" 'stopped reading annotations')" false)"

echo "case: the annotations deadline is reached part way down the list"
# Each read takes two seconds and the deadline is one, so the first job's read starts before it
# and the second's would start after it: the first is read and found killed, the second is not
# read and stands as a failure, and the warning names both counts. As above, the run is a merge
# group's, so worker-image is selected.
touch "$work/slow"
read_seconds=1
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=failure docs=skipped)" merge_group
read_seconds=
rm -f "$work/slow"
check "fails" "$(is "$status" 1)"
check "reads the job it reached as cancelled" \
  "$(contains "$out" '^typecheck: cancelled (selected: needs.changes.outputs.typecheck is true)$')"
check "keeps the job it did not reach a failure" \
  "$(contains "$out" '^worker-image: failure (selected')"
check "says it stopped early, with the count reached and the count asked" \
  "$(contains "$out" '::warning::runner-shutdown.sh stopped reading annotations at its 1 s deadline: it read 1 of the 2 failed job(s) it was asked about, so the 1 it did not reach stand as failures')"

echo "case: with RUNNER_SHUTDOWN_READ_SECONDS unset, the annotations deadline is 180 s after the check runs are read"
# The case above reaches the deadline through RUNNER_SHUTDOWN_READ_SECONDS. This one leaves it
# unset, so the deadline is the figure runner-shutdown.sh writes, and moves bash's own clock
# rather than waiting that figure out: runner-shutdown.sh is sourced into a bash of its own, with
# the stand-in gh and sleep first on PATH, and a DEBUG trap, which `set -T` hands down into
# runner_shutdown_kills, adds seconds to SECONDS just before the read bash is about to run when
# that is the check-runs read or an annotations read. The deadline is read off SECONDS, so those
# seconds count as spent. Both jobs carry the runner's two lines, so the function prints every
# job it reads.
check_runs changes lint typecheck envoy-client worker-image docs
annotations typecheck \
  'The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.' \
  'Process completed with exit code 143.'
annotations worker-image \
  'The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.' \
  'Process completed with exit code 143.'
read -r -d '' clock_probe <<'SH' || true
. "$1"
advance() {
  local step what
  case $BASH_COMMAND in
    'check_runs=$(_runner_shutdown_read'*) step=$CHECK_RUNS_ADVANCE what='the check-runs read' ;;
    'annotations=$(_runner_shutdown_read'*) step=$ANNOTATIONS_ADVANCE what='an annotations read' ;;
    *) return 0 ;;
  esac
  SECONDS=$((SECONDS + step))
  echo "clock: +$step s before $what" >&2
}
trap advance DEBUG
set -T
runner_shutdown_kills typecheck worker-image
SH
# clock_run <seconds before each annotations read> [<seconds before the check-runs read>]: sets
# kills, the jobs runner_shutdown_kills printed, and kills_err, its standard error with the
# probe's own clock lines.
clock_run() {
  set +e
  kills=$(env -u RUNNER_SHUTDOWN_READ_SECONDS PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r \
    GITHUB_RUN_ID=41 HEAD_SHA=abc123 ANNOTATIONS_ADVANCE="$1" CHECK_RUNS_ADVANCE="${2:-0}" \
    bash -c "$clock_probe" clock-probe "$script_dir/runner-shutdown.sh" 2> "$work/clock.err")
  set -e
  kills_err=$(cat "$work/clock.err")
}
clock_run 170
check "with 170 s before each annotations read, both jobs are read and printed" \
  "$(is "$kills" $'typecheck\nworker-image')"
check "and no warning says it stopped" "$(is "$(contains "$kills_err" 'stopped reading annotations')" false)"
clock_run 180
check "with 180 s before each, the first read spends the deadline and only that job is printed" \
  "$(is "$kills" typecheck)"
check "and the warning names the 180 s deadline and how many of the two it read" \
  "$(contains "$kills_err" '^::warning::runner-shutdown.sh stopped reading annotations at its 180 s deadline: it read 1 of the 2 failed job(s) it was asked about, so the 1 it did not reach stand as failures$')"
clock_run 170 1000
check "the clock moved 1000 s before the check-runs read" \
  "$(contains "$kills_err" '^clock: +1000 s before the check-runs read$')"
check "and with 170 s before each annotations read after it, both jobs are still read and printed, so the deadline counts from the check-runs read" \
  "$(is "$kills" $'typecheck\nworker-image')"
check "and no warning says it stopped" "$(is "$(contains "$kills_err" 'stopped reading annotations')" false)"

# A split caller carries native failures without another aggregate runner. The actual measured
# placement reader validates every permanent guard, fast sibling and receipt relation first.
# The memory-guard case-proof consumer waits for its producer, but reads its artifacts through the
# shared evaluator rather than running tests again or only forwarding a result; its gate on its
# producer's plan, with its evaluator, proof and dependency identity, is checked below.
gate_facts() {
  PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$script_dir/../workflows" "$1" "$2" "$3" <<'PY'
import json, pathlib, re, sys, yaml
sys.path.insert(0, sys.argv.pop(1))
from ci_ok_classes import _needs, pull_request_held_back
from workflow_expressions import Evaluator, resolved_matrix
from workflow_conditions import condition_text, enclosed, top_level_conjuncts
root, caller, legs, removed = pathlib.Path(sys.argv[1]).resolve(), *sys.argv[2:]
ci = yaml.safe_load((root / "ci.yaml").read_text())
jobs = ci["jobs"]
needed = caller in (jobs["ci-ok"].get("needs") or [])
uses = str(jobs[caller].get("uses", ""))
called = yaml.safe_load((root.parent.parent / uses.removeprefix("./")).read_text())["jobs"]
policy = pull_request_held_back(root.parent.parent, {"event_name": "merge_group"}, {})["policy"]
holds = policy.get(caller) or {}
if not isinstance(holds, dict):
    holds = {}
UNIT_TERM = re.compile(r"fromJSON\(fromJSON\(inputs\.ci-ok-changes \|\| '\{\}'\)\.outputs\.bazel_units"
                       r" \|\| '\{\}'\)\['([^']+)'\]\['([^']+)'\] != null")
FAIL_OPEN = "fromJSON(inputs.ci-ok-changes || '{}').result != 'success'"
def units(job):
    return {str(value).split("/", 1)[1] for key, value in (job.get("env") or {}).items()
            if re.fullmatch(r"CONFIGURED_GROUP(_[2-9])?", str(key)) and str(value).startswith(f"{caller}/")}
# A stable proof's job (.github/ci-notes/ci-job-daemon-go.md#the-held-merge-close-proof)
# runs no unit: it waits for the one job of this file that produces the proof's unit and runs while
# that job's plan step planned the proof, so its if: reads that step's state and no unit, and
# ci_ok_classes validates it as a receipt of that producer. It counts as no gate of its own only
# in exactly that shape: `!cancelled() && needs.<producer>.outputs.<output> == 'planned'`, where
# <output> is the state of the producer's ci-unit-result step in plan mode for the proof the job
# evaluates, and the job holds no unit of its own. It contains only checkout and the evaluator,
# whose inputs bind the same proof, changes and producer result.
PLANNED = re.compile(r"!cancelled\(\) && needs\.([\w-]+)\.outputs\.([\w-]+) == 'planned'")
CI_UNIT_RESULT = "./.github/actions/ci-unit-result"
def proof_job(job, condition):
    match = PLANNED.fullmatch(condition)
    if not match or _needs(job) != [match[1]] or not isinstance(called.get(match[1]), dict) or units(job):
        return False
    steps = job.get("steps") or []
    readers = [step.get("with") or {} for step in steps
               if isinstance(step, dict) and step.get("uses") == CI_UNIT_RESULT]
    producer = called[match[1]]
    state = re.fullmatch(r"\$\{\{ steps\.([\w-]+)\.outputs\.state \}\}", str((producer.get("outputs") or {}).get(match[2], "")))
    plans = [step.get("with") or {} for step in producer.get("steps") or []
             if isinstance(step, dict) and state and step.get("id") == state[1] and step.get("uses") == CI_UNIT_RESULT]
    return (len(readers) == 1 and bool(readers[0].get("proof")) and len(plans) == 1
            and plans[0].get("mode") == "plan" and readers[0] == {
                "proof": plans[0].get("proof"),
                "changes": "${{ inputs.ci-ok-changes }}",
                "result": f"${{{{ needs.{match[1]}.result }}}}",
            } and all(isinstance(step, dict) and (
                step.get("uses") == CI_UNIT_RESULT
                or str(step.get("uses", "")).startswith("actions/checkout@")) for step in steps))
def own_if(job_id, job):
    condition = condition_text(job.get("if", ""))
    if not condition or proof_job(job, condition):
        return False
    if job_id in holds:
        if holds[job_id] is None:
            guard = "github.event_name != 'pull_request'"
            terms = top_level_conjuncts(condition)
            if terms is None or terms.count(guard) != 1:
                return True
            condition = " && ".join(term for term in terms if term != guard)
        else:
            matrix = (job.get("strategy") or {})["matrix"]
            rows, unresolved = resolved_matrix(matrix, Evaluator({
                "github": {"event_name": "merge_group"}, "inputs": {"ci-ok-changes": "{}"}}))
            if unresolved:
                raise ValueError(f"{caller}/{job_id}: unresolved matrix")
            axis = next(iter(matrix))
            admitted = [row[axis] for row in rows if row[axis] not in holds[job_id]]
            fallback = json.dumps({caller: {job_id: admitted}}, separators=(",", ":"))
            projection = ("fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.pull_request_legs"
                          f" || '{fallback}')['{caller}']['{job_id}'] != null")
            if not units(job):
                return condition != f"github.event_name != 'pull_request' || {projection}"
            prefix = (f"(github.event_name == 'pull_request' && {projection}) || "
                      "(github.event_name != 'pull_request' && (")
            if not condition.startswith(prefix) or not condition.endswith("))"):
                return True
            condition = condition[len(prefix):-2]
    while enclosed(condition):
        condition = condition[1:-1].strip()
    own = units(job)
    rest = UNIT_TERM.sub(lambda match: "" if match[1] == caller and match[2] in own else match[0], condition)
    if rest == condition:
        return True
    rest = rest.replace(FAIL_OPEN, "")
    return not re.fullmatch(r"[\s|]*", rest)
with_if = ",".join(sorted(name for name, job in called.items() if own_if(name, job or {}))) or "none"
matrix = (called[legs].get("strategy") or {}).get("matrix", {}).get("leg")
first = matrix[0] if isinstance(matrix, list) else 1
name = f"{caller} / " + str(called[legs]["name"])
leg, leg2 = (name.replace("${{ matrix.leg }}", str(number)) for number in (first, first + 1))
print(f"needed={needed}|file={uses}|if={with_if}|removed_present={removed in called}|leg2={leg2}|leg={leg}")
PY
}

# run_real_classes <caller> <caller result> [event] [attempt]: ci-ok.sh over NEEDS in which `changes` selected
# the caller's output alone, every job ci-ok-classes.sh says runs on every change succeeded,
# the caller ended with the result given, every other job its output selects succeeded, and
# every job no output selected was skipped. The event defaults to pull_request and attempt to 1.
run_real_classes() {
  local caller=$1 result=$2 classes needs_json
  classes=$("$script_dir/ci-ok-classes.sh" "$script_dir/../workflows/ci.yaml")
  needs_json=$(jq -c --arg caller "$caller" --arg result "$result" '
    . as $classes | $classes.selected_by[$caller] as $out
    | {changes: {result: "success",
                 outputs: (reduce ($classes.selected_by[]) as $o ({planner_failed: "false", held_back: "{}"}; .[$o] = "false") | .[$out] = "true")}}
    | reduce ($classes.always_run[] | select(. != "changes")) as $j (.; .[$j] = {result: "success", outputs: {}})
    | reduce ($classes.selected_by | to_entries[]) as $e (.; .[$e.key] = {outputs: {}, result:
        (if $e.key == $caller then $result elif $e.value == $out then "success" else "skipped" end)})
  ' <<<"$classes")
  : > "$work/step-summary"
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
    HEAD_SHA=abc123 RUNNER_SHUTDOWN_READ_SECONDS='' NEEDS=$needs_json EVENT="${3:-pull_request}" GITHUB_RUN_ATTEMPT="${4:-1}" \
    SELECTED_BY="$(jq -c .selected_by <<<"$classes")" \
    PULL_REQUEST_ONLY="$(jq -c .pull_request_only <<<"$classes")" \
    PULL_REQUEST_ON_SCHEDULE="$(jq -c .pull_request_on_schedule <<<"$classes")" \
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
  check "every gate preserves its source units or the exact validated placement guard/projection; only the identified evidence consumers may gate on their producer's plan" \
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

echo "case: a train retains its actual workflow_dispatch event"
event_of() {
  PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$1" <<'PY'
import sys, yaml
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from workflow_expressions import Evaluator, interpolate
document = yaml.safe_load((Path(sys.argv[1]).parent / "workflows/ci.yaml").read_text())
expression = next(step for step in document["jobs"]["ci-ok"]["steps"]
                  if step.get("id") == "verdict")["env"]["EVENT"]
print(interpolate(expression, Evaluator({"github": {"event_name": sys.argv[2]}})))
PY
}
for event in workflow_dispatch pull_request merge_group schedule; do
  check "$event remains the actual event" "$(is "$(event_of "$event")" "$event")"
done
real_classes=$("$script_dir/ci-ok-classes.sh" "$script_dir/../workflows/ci.yaml")
check "ci.yaml's one PR-gated job ci-ok judges is the one ci-ok reads as such" \
  "$(is "$(jq -c '.pull_request_only | sort' <<<"$real_classes")" '["dispatch-browser-pr"]')"
check "its actual grouped schedule alternative is recorded centrally" \
  "$(is "$(jq -c .pull_request_on_schedule <<<"$real_classes")" '["dispatch-browser-pr"]')"

echo "case: the real browser caller's class requires success on pull requests and schedules only"
for event in pull_request schedule; do
  run_real_classes dispatch-browser-pr success "$event"
  check "$event: success passes" "$(is "$status" 0)"
  check "$event: the caller is selected" \
    "$(contains "$out" "^dispatch-browser-pr: success (selected: needs.changes.outputs.dispatch_browser_pr is true on a $event)\$")"
  for result in skipped failure cancelled absent; do
    run_real_classes dispatch-browser-pr "$result" "$event"
    check "$event: $result fails" "$(is "$status" 1)"
    check "$event: the error names the caller" "$(contains "$out" '^::error::dispatch-browser-pr ')"
  done
done
for event in merge_group workflow_dispatch pull_request_review; do
  run_real_classes dispatch-browser-pr skipped "$event"
  check "$event: a nonrequired skip still passes" "$(is "$status" 0)"
  check "$event: the reason names both admitted events" \
    "$(contains "$out" "^dispatch-browser-pr: skipped (not selected: it runs only on pull_request or schedule, and this run is $event)\$")"
done

echo "case: scheduled main also requires the selected full browser caller"
run_real_classes dispatch-browser success schedule
check "success passes" "$(is "$status" 0)"
for result in skipped failure cancelled absent; do
  run_real_classes dispatch-browser "$result" schedule
  check "$result fails" "$(is "$status" 1)"
  check "the error names the full caller" "$(contains "$out" '^::error::dispatch-browser ')"
done

echo "case: a scheduled worker image remains required on attempt 2; merge groups run only attempt 1"
worker_image_admitted() {
  PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$1" "$2" "$3" <<'PY'
import sys, yaml
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from workflow_conditions import condition_text
from workflow_expressions import Evaluator
document = yaml.safe_load((Path(sys.argv[1]).parent / "workflows/ci.yaml").read_text())
context = {"github": {"event_name": sys.argv[2], "run_attempt": sys.argv[3]},
           "needs": {"changes": {"result": "success", "outputs": {"worker_image": sys.argv[4]}}}}
print(str(Evaluator(context).evaluate(condition_text(document["jobs"]["worker-image"]["if"]))).lower())
PY
}
check "schedule attempt 2 admits the selected worker-image caller" \
  "$(is "$(worker_image_admitted schedule 2 true)" true)"
check "schedule attempt 2 still honors the worker_image output gate" \
  "$(is "$(worker_image_admitted schedule 2 false)" false)"
check "merge_group attempt 1 admits the selected worker-image caller" \
  "$(is "$(worker_image_admitted merge_group 1 true)" true)"
check "merge_group attempt 2 excludes worker-image even when its output is true" \
  "$(is "$(worker_image_admitted merge_group 2 true)" false)"
for result in success skipped failure; do
  run_real_classes worker-image "$result" schedule 2
  if [ "$result" = success ]; then expected=0; else expected=1; fi
  check "schedule attempt 2: $result has verdict $expected" "$(is "$status" "$expected")"
  check "schedule attempt 2: worker-image remains selected" \
    "$(contains "$out" "^worker-image: $result (selected: needs.changes.outputs.worker_image is true on a schedule)\$")"
done

echo "case: selected image callers and standalone browser work require success without blaming unrelated callers"
for caller in browser-image pgvector-textsearch-image dispatch-browser-pr; do
  run_real_classes "$caller" success pull_request
  check "$caller: selected success passes" "$(is "$status" 0)"
  check "$caller: no held-work notice is invented" "$(is "$(contains "$out" 'not run at this head:')" false)"
  for result in skipped failure cancelled absent; do
    run_real_classes "$caller" "$result" pull_request
    check "$caller: selected $result fails" "$(is "$status" 1)"
    check "$caller: its own error is present" "$(contains "$out" "^::error::$caller ")"
    check "$caller: no other job is blamed" \
      "$(is "$(grep '^::error::' <<<"$out" | grep -vc "^::error::$caller " || true)" 0)"
    check "$caller: no held-work notice is invented" "$(is "$(contains "$out" 'not run at this head:')" false)"
  done
done

echo "case: PR whole-held matrix jobs resolve full matrices when PR-filtered bazel_units omits the held unit"
daemon_classes=$("$script_dir/ci-ok-classes.sh" "$script_dir/../workflows/ci.yaml")
daemon_needs=$(jq -c '
  . as $classes
  | {changes: {result: "success",
               outputs: (reduce ($classes.selected_by[]) as $o ({
                   planner_failed: "false",
                   bazel_units: "{\"daemon-go\":{\"legs\":[2]}}",
                   held_back: "{\"daemon-go\":{\"daemon-go-legs\":[1,3],\"daemon-go-race-legs\":null,\"daemon-go-race-rest\":null}}"
                 }; .[$o] = "false") | .daemon_go_tests = "true")}}
  | reduce ($classes.always_run[] | select(. != "changes")) as $j (.; .[$j] = {result: "success", outputs: {}})
  | reduce ($classes.selected_by | to_entries[]) as $e (.; .[$e.key] = {outputs: {}, result:
      (if $e.key == "daemon-go" then "success" else "skipped" end)})
' <<<"$daemon_classes")
: > "$work/step-summary"
set +e
out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
  HEAD_SHA=abc123 RUNNER_SHUTDOWN_READ_SECONDS='' NEEDS=$daemon_needs EVENT=pull_request GITHUB_RUN_ATTEMPT=1 \
  SELECTED_BY="$(jq -c .selected_by <<<"$daemon_classes")" \
  PULL_REQUEST_ONLY="$(jq -c .pull_request_only <<<"$daemon_classes")" \
  PULL_REQUEST_ON_SCHEDULE="$(jq -c .pull_request_on_schedule <<<"$daemon_classes")" \
  MERGE_GROUP_ONLY="$(jq -c .merge_group_only <<<"$daemon_classes")" \
  ALWAYS_RUN="$(jq -c .always_run <<<"$daemon_classes")" \
  GITHUB_STEP_SUMMARY="$work/step-summary" "$script_dir/ci-ok.sh" 2>&1)
status=$?
set -e
check "passes without crashing on omitted held bazel_units" "$(is "$status" 0)"
check "lists every whole-held race matrix leg" \
  "$(is "$(contains "$out" 'not run at this head: daemon-go / daemon-go-race (daemon share 1) ')/$(contains "$out" 'not run at this head: daemon-go / daemon-go-race (daemon share 2) ')/$(contains "$out" 'not run at this head: daemon-go / daemon-go-race (daemon share 3) ')" "true/true/true")"
check "lists the partial held daemon-go legs and whole-held rest job too" \
  "$(is "$(contains "$out" 'not run at this head: daemon-go / daemon-go (share 1) ')/$(contains "$out" 'not run at this head: daemon-go / daemon-go (share 3) ')/$(contains "$out" 'not run at this head: daemon-go / daemon-go-race (rest and merge-order share) ')" "true/true/true")"


echo "case: ci_unit_results.py separates plan-producer vs invocation-execution provenance and refuses forged evidence"
unit_results_cases=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$work" <<'PY'
import hashlib, json, subprocess, sys
from pathlib import Path

scripts, work = Path(sys.argv[1]), Path(sys.argv[2]) / "unit-results"
tool = scripts / "ci_unit_results.py"
head = "1111111111111111111111111111111111111111"
base = "2222222222222222222222222222222222222222"

def write_plan(folder, *, head_sha=head, run_id="42", attempt="1", entries=None, requested=None, legs=None,
               failed=False):
    folder.mkdir(parents=True, exist_ok=True)
    labels_dir = folder / "configured-plan-labels"
    labels_dir.mkdir(exist_ok=True)
    if legs is None:
        legs = {1: "//p:a_test\n"}
    if entries is None:
        entries = []
        for leg_num, body in sorted(legs.items()):
            rel = f"configured-plan-labels/example-{leg_num}-example.txt"
            (folder / rel).write_bytes(body.encode())
            digest = hashlib.sha256(body.encode()).hexdigest()
            entries.append({
                "entry": f"example-{leg_num}", "caller": "example", "unit": "unit", "leg": leg_num,
                "architecture": "arm64", "workflow": ".github/workflows/example.yaml",
                "job": "example", "matrix": {}, "deadline_minutes": 10, "selected": True,
                "groups": [{
                    "configuration": "example", "execution": "bazel", "command": "test",
                    "startup_flags": [], "flags": [], "labels_file": rel,
                    "labels_sha256": digest, "count": len(body.split()),
                }],
            })
    if requested is None:
        requested = {"example": {"unit": sorted(legs)}}
    plan = {
        "schema": 1, "selection_complete": True, "head": head_sha, "event": "pull_request",
        "profile": "pull-request", "run_id": run_id, "run_attempt": attempt, "ci_base_sha": base,
        "registry_mode": "head", "entries": entries,
        "outputs": {"planner_failed": "true" if failed else "false", "held_back": "{}"}, "requested": requested,
    }
    if failed:
        plan["placement_error"] = "placement reader refused the projection"
    path = folder / "configured-plan.json"
    path.write_text(json.dumps(plan))
    return path

def plan_digest(plan_path):
    return hashlib.sha256(plan_path.read_bytes()).hexdigest()

def run_tool(mode, plan_path, evidence=None, producer="success", run_attempt="1"):
    cmd = [sys.executable, str(tool), mode, "--unit", "example/unit", "--plan", str(plan_path),
           "--head", head, "--run-id", "42", "--run-attempt", run_attempt]
    if mode == "evaluate":
        cmd += ["--evidence", str(evidence), "--result", producer]
    done = subprocess.run(cmd, capture_output=True, text=True)
    return done.returncode, json.loads(done.stdout)

def write_leg(folder, plan_path, *, leg_num=1, targets="//p:a_test\n", run_id="42",
              plan_run_attempt="1", run_attempt="1", digest=None,
              workflow=".github/workflows/example.yaml", entry=None, configuration="example",
              extra_identity=None, include_summary=True):
    leg = folder / f"bazel-bep-example-unit-{leg_num}"
    leg.mkdir(parents=True, exist_ok=True)
    (leg / "targets.txt").write_text(targets)
    identity = {
        "head": head,
        "run_id": run_id,
        "plan_run_attempt": plan_run_attempt,
        "run_attempt": run_attempt,
        "plan_sha256": plan_digest(plan_path) if digest is None else digest,
        "workflow": workflow,
        "entry": f"example-{leg_num}" if entry is None else entry,
        "configuration": configuration,
    }
    if extra_identity:
        identity.update(extra_identity)
    (leg / "invocation.json").write_text(json.dumps(identity))
    labels_list = targets.split()
    events = [{"id": {"started": {}}, "started": {"command": "test"}}]
    for label in labels_list:
        events.append({"id": {"testResult": {"label": label, "run": 1, "shard": 1, "attempt": 1}},
                       "testResult": {"status": "PASSED"}})
        if include_summary:
            events.append({"id": {"testSummary": {"label": label}},
                           "testSummary": {"overallStatus": "PASSED", "totalRunCount": 1}})
    events.append({"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": 0}}})
    events.append({"id": {"last": {}}, "lastMessage": True})
    (leg / "bep.json").write_text("\n".join(json.dumps(e) for e in events) + "\n")
    return folder

results = {}
results["missing_plan"] = run_tool("plan", work / "missing.json")
malformed = work / "malformed.json"
malformed.parent.mkdir(parents=True, exist_ok=True)
malformed.write_text("{")
results["malformed_plan"] = run_tool("plan", malformed)
results["wrong_head"] = run_tool("plan", write_plan(work / "wrong-head", head_sha=base))
results["wrong_run"] = run_tool("plan", write_plan(work / "wrong-run", run_id="99"))
results["future_plan_attempt"] = run_tool("plan", write_plan(work / "future-plan", attempt="2"), run_attempt="1")
results["invalid_plan_attempt"] = run_tool("plan", write_plan(work / "invalid-plan-att", attempt="01"), run_attempt="1")
results["missing_group"] = run_tool("plan", write_plan(work / "missing-group", entries=[], requested={}))
results["planner_failed"] = run_tool("plan", write_plan(work / "planner-failed", failed=True))

ok_plan = write_plan(work / "ok")
results["missing_terminal"] = run_tool("evaluate", ok_plan, write_leg(work / "ev-missing-summary", ok_plan, include_summary=False))
results["changed_targets"] = run_tool("evaluate", ok_plan, write_leg(work / "ev-changed-targets", ok_plan, targets="//p:other_test\n"))
results["wrong_evidence_run"] = run_tool("evaluate", ok_plan, write_leg(work / "ev-wrong-run", ok_plan, run_id="99"))
results["wrong_workflow"] = run_tool("evaluate", ok_plan, write_leg(work / "ev-wrong-wf", ok_plan, workflow=".github/workflows/other.yaml"))
results["wrong_configuration"] = run_tool("evaluate", ok_plan, write_leg(work / "ev-wrong-cfg", ok_plan, configuration="other"))
results["wrong_entry"] = run_tool("evaluate", ok_plan, write_leg(work / "ev-wrong-entry", ok_plan, entry="example-9"))
results["wrong_plan_digest"] = run_tool("evaluate", ok_plan, write_leg(work / "ev-wrong-digest", ok_plan, digest="0" * 64))
results["wrong_plan_run_attempt"] = run_tool("evaluate", ok_plan, write_leg(work / "ev-wrong-plan-att", ok_plan, plan_run_attempt="2"), run_attempt="2")
results["future_evidence_attempt"] = run_tool("evaluate", ok_plan, write_leg(work / "ev-future-att", ok_plan, run_attempt="3"), run_attempt="2")
results["invalid_evidence_attempt"] = run_tool("evaluate", ok_plan, write_leg(work / "ev-bad-att", ok_plan, run_attempt="0"), run_attempt="2")
results["extra_identity_field"] = run_tool("evaluate", ok_plan, write_leg(work / "ev-extra-field", ok_plan, extra_identity={"forged": True}))

plan_att2 = write_plan(work / "plan-att2", attempt="2")
results["stale_plan_evidence"] = run_tool("evaluate", plan_att2, write_leg(work / "ev-stale", ok_plan, plan_run_attempt="1", run_attempt="1"), run_attempt="2")
results["evidence_before_plan_attempt"] = run_tool("evaluate", plan_att2, write_leg(work / "ev-before-plan", plan_att2, plan_run_attempt="2", run_attempt="1"), run_attempt="2")

results["valid_proven"] = run_tool("evaluate", ok_plan, write_leg(work / "ev-valid", ok_plan))
results["retained_pass_consumer_retry"] = run_tool("evaluate", ok_plan, write_leg(work / "ev-retained", ok_plan, plan_run_attempt="1", run_attempt="1"), run_attempt="2")

# Real failed-only rerun composition: plan produced at attempt 1, leg 1 retained passing from
# attempt 1, leg 2 retried and passed at attempt 2, evaluator runs at attempt 2.
two_leg_plan = write_plan(work / "two-leg", legs={1: "//p:a_test\n", 2: "//p:b_test\n"})
two_leg_ev = work / "ev-two-leg-retry"
write_leg(two_leg_ev, two_leg_plan, leg_num=1, targets="//p:a_test\n", plan_run_attempt="1", run_attempt="1")
write_leg(two_leg_ev, two_leg_plan, leg_num=2, targets="//p:b_test\n", plan_run_attempt="1", run_attempt="2")
results["retry_plan_att2"] = run_tool("plan", two_leg_plan, run_attempt="2")
results["retry_compose_proven"] = run_tool("evaluate", two_leg_plan, two_leg_ev, run_attempt="2")

print(json.dumps({
    k: {
        "rc": rc,
        "state": body["state"],
        "plan_run_attempt": body.get("plan_run_attempt"),
        "leg_attempts": {leg: row.get("run_attempt") for leg, row in body.get("legs", {}).items()},
    }
    for k, (rc, body) in results.items()
}))
PY
)
for name in missing_plan malformed_plan wrong_head wrong_run future_plan_attempt invalid_plan_attempt missing_group planner_failed \
  missing_terminal changed_targets wrong_evidence_run wrong_workflow wrong_configuration wrong_entry \
  wrong_plan_digest wrong_plan_run_attempt future_evidence_attempt invalid_evidence_attempt \
  extra_identity_field stale_plan_evidence evidence_before_plan_attempt; do
  check "ci_unit_results refuses $name" \
    "$(is "$(jq -r --arg k "$name" '.[$k] | "\(.rc != 0)/\(.state)"' <<<"$unit_results_cases")" "true/refused")"
done
check "ci_unit_results proves complete matching configured evidence" \
  "$(is "$(jq -r '.valid_proven | "\(.rc)/\(.state)/\(.plan_run_attempt)/\(.leg_attempts["1"])"' <<<"$unit_results_cases")" "0/proven/1/1")"
check "ci_unit_results preserves authentic attempt 1 on retained passing producer during attempt 2 consumer retry" \
  "$(is "$(jq -r '.retained_pass_consumer_retry | "\(.rc)/\(.state)/\(.plan_run_attempt)/\(.leg_attempts["1"])"' <<<"$unit_results_cases")" "0/proven/1/1")"
check "ci_unit_results plan mode accepts attempt-1 plan on attempt-2 retry" \
  "$(is "$(jq -r '.retry_plan_att2 | "\(.rc)/\(.state)/\(.plan_run_attempt)"' <<<"$unit_results_cases")" "0/planned/1")"
check "ci_unit_results composes attempt-1 retained sibling with attempt-2 retry leg, keeping each leg's authentic attempt" \
  "$(is "$(jq -r '.retry_compose_proven | "\(.rc)/\(.state)/\(.plan_run_attempt)/\(.leg_attempts["1"])/\(.leg_attempts["2"])"' <<<"$unit_results_cases")" "0/proven/1/1/2")"
echo "case: GitHub refuses the check runs of this head"
# The read is tried five times and the verdict is reached without it: a read that did not
# happen is no evidence that the platform killed anything, so the failure stands as a failure
# and the warning says why the two could not be told apart.
rm -f "$work/check-runs"
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" \
  "$(contains "$out" '^typecheck: failure (selected: needs.changes.outputs.typecheck is true)$')"
check "warns that it could not tell a shutdown from a failure" \
  "$(contains "$out" '::warning::GitHub refused the check runs on abc123 at every attempt')"

echo "case: GitHub refuses the annotations of a failed job"
# The check runs are read and typecheck's annotations read is refused, all five attempts of it:
# its check run carries the runner's two lines, but a read that did not happen is no evidence of
# them, so the failure stands as a failure and the warning names the job it could not read.
check_runs changes lint typecheck envoy-client worker-image docs
annotations typecheck \
  'The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.' \
  'Process completed with exit code 143.'
touch "$work/refuse-annotations"
run_ci_ok "$(needs success "$selects" success typecheck=failure envoy-client=skipped worker-image=success docs=skipped)"
rm -f "$work/refuse-annotations"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" "$(contains "$out" '^typecheck: failure (selected')"
check "warns that it could not read the job's annotations, naming the job" \
  "$(contains "$out" '::warning::GitHub refused the annotations of typecheck at every attempt, so its failure cannot be read as a runner shutdown; it stands as a failure')"

summary "ci-ok.sh fails unless every job changes selected succeeded"
