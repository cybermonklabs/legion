#!/usr/bin/env bash
# Tests for `ci-ok.sh`: ci-ok passes only when every job the always-run and same-head lists name
# succeeded, and each job its start gate starts (the planned list) did what changes planned:
# succeeded where its gate is true, skipped elsewhere; a changes that failed or refused the dispatch
# is the cause, not the skips after it. On a skip run it takes the verdict of the run at its head
# whose work its changes job found, and holds the same-head and planned jobs to a skip.
#
# Every input of ci-ok.sh but the GitHub reads below comes from its environment, so each case
# hands it the NEEDS ci.yaml's ci-ok job builds with `toJSON(needs)`, which ci-ok-report.sh builds
# for its early post too, and the ALWAYS_RUN and SAME_HEAD ci-ok-classes.sh reads off ci.yaml's
# jobs, shrunk to changes, shard and lint and an empty same-head list, and a fourth job,
# smoke-gate, for the cases that prove the list is read rather than hard-coded. Some cases pass
# merge_group rather than pull_request, which changes the remedy a runner shutdown's error names;
# the script takes the event as a string and knows no workflow's triggers. The planned, skip-run
# and last cases read the real ci.yaml's jobs through ci-ok-classes.sh.
#
# A job that ends `failure` is asked about: ci-ok.sh reads the check runs on this run's head to
# tell a job the platform killed from one the change broke (runner-shutdown.sh), so each case
# runs with a stand-in `gh` first on PATH, which answers that read and each check run's
# annotations from files the case writes. The read of a run's jobs, which a skip run's verdict
# makes of the run same_head_run names, goes to testdata/ci-pull-request-runs/gh, which serves it
# from $work/same-head (jobs-<id>.json, or a .refused file for a read refused at every attempt; its
# header gives the layout).
#
# Run from anywhere: .github/scripts/ci-ok.test.sh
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
  *"/actions/runs/"*"/jobs"*)
    CI_RUNS_GH_PULL_REQUEST_RUNS="$work/same-head" CI_RUNS_GH_STATE="$work/same-head-state" \
      exec "$script_dir/testdata/ci-pull-request-runs/gh" "\$@" ;;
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

# Every case up to the runner shutdowns runs over a head whose check runs carry no annotation at
# all, so nothing of it is read as a runner shutdown and a failure is a failure.
check_runs changes shard lint smoke-gate
# This run's jobs, which ci-ok.sh reads to name the entries of a job that did not succeed: none of
# them a matrix entry, so no case names an entry until it writes them (run_jobs).
mkdir -p "$work/same-head" "$work/same-head-state"
echo '[]' > "$work/same-head/jobs-41.json"
# run_jobs <name>=<conclusion>...: this run's latest jobs as the jobs route lists them; `run_jobs
# refused` refuses the read at every attempt.
run_jobs() {
  local pair
  rm -f "$work/same-head/jobs-41.json" "$work/same-head/jobs-41.refused"
  if [ "$1" = refused ]; then
    : > "$work/same-head/jobs-41.refused"
    return 0
  fi
  for pair in "$@"; do
    jq -nc --arg name "${pair%%=*}" --arg conclusion "${pair#*=}" \
      '{name: $name, status: "completed", conclusion: $conclusion, run_id: 41}'
  done | jq -s . > "$work/same-head/jobs-41.json"
}

always_run='["changes", "shard", "lint"]'
# The same list with a fourth always-run job, which ci-ok.sh must judge as it judges lint.
four_always='["changes", "shard", "lint", "smoke-gate"]'

# needs <job>=<result>...: the NEEDS ci-ok-report.sh hands ci-ok.sh, each job with no outputs.
needs() {
  local pair doc='{}'
  for pair in "$@"; do
    doc=$(jq --arg j "${pair%%=*}" --arg r "${pair#*=}" '.[$j] = {result: $r, outputs: {}}' <<<"$doc")
  done
  echo "$doc"
}

# run_ci_ok <needs> [<event>] [<always run>] [<same head>] [<skipped>] [<planned>]: sets out and
# status. The event defaults to pull_request, the always-run list to the three jobs above and the
# same-head, skipped and planned lists to none. The GitHub half of the environment is the ci-ok
# job's own, pointed at the stand-in above: the head its check runs are on, the run they must belong
# to, and gh-read.sh's retry delay turned off. ci_ok is the script judged: the real one, or a
# control's copy.
ci_ok=$script_dir/ci-ok.sh
run_ci_ok() {
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
    GH_RETRY_SECONDS=0 HEAD_SHA=abc123 NEEDS=$1 EVENT=${2:-pull_request} \
    ALWAYS_RUN=${3:-$always_run} SAME_HEAD=${4:-[]} SKIPPED=${5:-} PLANNED=${6:-} "$ci_ok" 2>&1)
  status=$?
  set -e
}

echo "case: every job succeeded"
run_ci_ok "$(needs changes=success shard=success lint=success)"
check "passes" "$(is "$status" 0)"
check "prints every job's result" "$(contains "$out" '^changes: success$')"
check "and shard's" "$(contains "$out" '^shard: success$')"
check "and lint's" "$(contains "$out" '^lint: success$')"
check "says why it passed, naming the jobs it held to success" "$(contains "$out" '^changes, shard and lint succeeded$')"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"

echo "case: a job ended skipped"
run_ci_ok "$(needs changes=success shard=skipped lint=success)"
check "fails" "$(is "$status" 1)"
check "names the job, its result and that every job runs on every run" \
  "$(contains "$out" "^::error::shard ended skipped; every job runs on every run, so ci-ok passes only when it succeeded")"
check "says what the skip means" \
  "$(contains "$out" "and a skip here means the job's if: did not admit the run, or a job it needs did not succeed\$")"
check "prints its result" "$(contains "$out" '^shard: skipped$')"

echo "case: a job was cancelled"
# A job reads `cancelled` when its own `timeout-minutes` cut it off, when the run was cancelled,
# or when a force-cancel ended it: none of the three is its `if:`'s doing, so the error sends the
# author to the job's log and its limit.
run_ci_ok "$(needs changes=success shard=cancelled lint=success)"
check "fails" "$(is "$status" 1)"
check "names it" "$(contains "$out" '^::error::shard ended cancelled; every job runs on every run')"
check "says it was cut off, and where to look" \
  "$(contains "$out" "a cancellation here is the job cut off — its own timeout-minutes, a cancelled run or a force-cancel — so the job's log and its timeout-minutes say which\$")"
check "does not call it a skip" "$(is "$(contains "$out" 'did not admit the run')" false)"

echo "case: a job failed"
run_ci_ok "$(needs changes=success shard=failure lint=success)"
check "fails, so the ci-ok job's own check run carries the failure" "$(is "$status" 1)"
check "names the job, its result and why" \
  "$(contains "$out" '^::error::shard ended failure; every job runs on every run, so ci-ok passes only when it succeeded, and this one failed: its log says what broke$')"
check "prints every other job's result" "$(contains "$out" '^lint: success$')"
check "names no job that succeeded" "$(is "$(contains "$out" '::error::lint')" false)"

# ci_ok_copy <name> <python re.sub pattern> <replacement>: a copy of ci-ok.sh under $work/<name>,
# changed by one substitution, beside the scripts it sources; echoes its path, or fails when the
# pattern matches nothing.
ci_ok_copy() {
  mkdir -p "$work/$1"
  ln -sf "$script_dir/runner-shutdown.sh" "$script_dir/gh-read.sh" "$work/$1/"
  regex_copy "ci_ok_copy: ci-ok.sh" "$script_dir/ci-ok.sh" "$work/$1/ci-ok.sh" "$2" "$3" || return 1
  chmod +x "$work/$1/ci-ok.sh"
  echo "$work/$1/ci-ok.sh"
}

echo "case: changes failed, which skips every job that needs it: the failure is the cause, and the skips are not"
# Every other job needs changes, so its skip says nothing more than changes' failure. Negative
# control: a copy of ci-ok.sh with no such reading, which names each skip as a fault of its own.
run_ci_ok "$(needs changes=failure shard=skipped lint=skipped)"
check "fails" "$(is "$status" 1)"
check "names changes' failure" "$(contains "$out" '^::error::changes ended failure; every job runs on every run')"
caused=$(grep -c '^::error::.* ended skipped' <<<"$out" || true)
check "and no skip it caused" "$(is "$caused" 0)"
check "  printing each skip as changes'" "$(contains "$out" '^shard: skipped (changes ended failure, so it did not start)$')"
if copy=$(ci_ok_copy skips-blamed 'if \$job != "changes" and \$changes\.result != "success" and \$result == "skipped"' 'if false'); then
  ci_ok=$copy run_ci_ok "$(needs changes=failure shard=skipped lint=skipped)"
  check "negative control: a verdict that blames the skips names each of them" \
    "$([ "$caused" = 0 ] && [ "$(grep -c '^::error::.* ended skipped' <<<"$out" || true)" = 2 ] && echo true || echo false)"
else
  check "ci_ok_copy found the consequential-skip reading in ci-ok.sh" false
fi

echo "case: a job the always-run list names is absent from NEEDS"
run_ci_ok "$(needs changes=success shard=success)"
check "fails" "$(is "$status" 1)"
check "prints it absent" "$(contains "$out" '^lint: absent$')"
check "names it and who built NEEDS" \
  "$(contains "$out" "^::error::lint ended absent; every job runs on every run, so ci-ok passes only when it succeeded, and the ci-ok job's toJSON(needs) and ci-ok-report.sh both give every job ALWAYS_RUN names a result")"

echo "case: a job the always-run list does not name"
run_ci_ok "$(needs changes=success shard=success lint=success smoke-gate=success)"
check "fails, even though the job succeeded" "$(is "$status" 1)"
check "prints it as no job ci-ok holds to success" "$(contains "$out" '^smoke-gate: success (not a job ci-ok holds to success)$')"
check "names it and the two places it could go" \
  "$(contains "$out" "^::error::smoke-gate ended success, and ci-ok does not know what to make of it; leave every output of changes out of its if: but its own start gate and the skip term, or name it in CI_OK_EXEMPT when it is outside ci-ok's accounting\$")"

echo "case: a fourth job of the always-run list succeeded"
run_ci_ok "$(needs changes=success shard=success lint=success smoke-gate=success)" pull_request "$four_always"
check "passes" "$(is "$status" 0)"
check "prints its result" "$(contains "$out" '^smoke-gate: success$')"
check "names it in the pass line" "$(contains "$out" '^changes, shard, lint and smoke-gate succeeded$')"

echo "case: a fourth job of the always-run list was skipped"
run_ci_ok "$(needs changes=success shard=success lint=success smoke-gate=skipped)" pull_request "$four_always"
check "fails" "$(is "$status" 1)"
check "names it and why, as it does lint" \
  "$(contains "$out" '^::error::smoke-gate ended skipped; every job runs on every run, so ci-ok passes only when it succeeded')"

echo "case: an always-run list that does not name changes is refused"
run_ci_ok "$(needs changes=success shard=success lint=success)" pull_request '["shard", "lint"]'
check "fails" "$(is "$status" 1)"
check "says why" "$(contains "$out" '^::error::ALWAYS_RUN is not a JSON array of job names naming changes')"

echo "case: a job whose runner was shut down under it"
# GitHub reports such a job `failure`, and the runner's two ##[error] lines are the annotations
# on its check run (runner-shutdown.sh holds the reading). ci-ok reads it as cancelled: the
# verdict still fails, since a job that did not succeed fails whichever it is, and the error names
# the shutdown rather than the change or the job's timeout-minutes.
shutdown_lines=('The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.'
  'Process completed with exit code 143.')
check_runs changes shard lint
annotations shard "${shutdown_lines[@]}"
run_ci_ok "$(needs changes=success shard=failure lint=success)"
check "fails" "$(is "$status" 1)"
check "reads it as cancelled" "$(contains "$out" '^shard: cancelled$')"
check "names the job" "$(contains "$out" '^::error::shard ended cancelled; every job runs on every run')"
check "says a runner shutdown cut it off, and what was read" \
  "$(contains "$out" 'a runner shutdown cut this one off: its check run carries the runner.s .has received a shutdown signal. annotation and exit code 143')"
check "blames the platform rather than the change" \
  "$(is "$(contains "$out" 'this one failed: its log says what broke')" false)"
check "does not send the author to the job's timeout-minutes" \
  "$(is "$(contains "$out" 'its own timeout-minutes, a cancelled run or a force-cancel')" false)"
check "tells the author to re-run the job, since a pull request's run can be re-run" \
  "$(contains "$out" 'rather than this change breaking anything, and re-running the job is the whole of the remedy$')"

echo "case: a job whose runner was shut down, on a merge-group run"
# A re-run is no remedy there: ci.yaml's "Refuse a re-run attempt of a merge-group run" step
# fails ci-ok on every attempt above the first of a merge-group run, so the author adds the pull
# request to the queue again and a new group tests it.
check_runs changes shard lint
annotations shard "${shutdown_lines[@]}"
run_ci_ok "$(needs changes=success shard=failure lint=success)" merge_group
check "fails" "$(is "$status" 1)"
check "reads it as cancelled" "$(contains "$out" '^shard: cancelled$')"
check "sends the author to the queue rather than to a re-run" \
  "$(contains "$out" "adding the pull request to the merge queue again is the whole of the remedy: ci.yaml's .Refuse a re-run attempt of a merge-group run. step fails ci-ok on every attempt above the first, so re-running this run cannot pass\$")"
check "does not tell the author to re-run the job" \
  "$(is "$(contains "$out" 're-running the job is the whole of the remedy')" false)"

echo "case: a job that failed of itself"
check_runs changes shard lint
annotations shard 'Process completed with exit code 1.'
run_ci_ok "$(needs changes=success shard=failure lint=success)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" "$(contains "$out" '^shard: failure$')"
check "says the job failed" "$(contains "$out" 'and this one failed: its log says what broke$')"
check "says nothing of a runner shutdown" "$(is "$(contains "$out" 'runner shutdown')" false)"

echo "case: the shutdown annotation with another exit code"
# Both facts are the reading: the message alone is not a platform kill, since a job can log that
# line and still fail of itself.
check_runs changes shard lint
annotations shard "${shutdown_lines[0]}" 'Process completed with exit code 1.'
run_ci_ok "$(needs changes=success shard=failure lint=success)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" "$(contains "$out" '^shard: failure$')"

echo "case: a failure of the change followed by the shutdown"
# A step failed and GitHub filed `Process completed with exit code 1.`; the job then ran its
# `if: always()` ci-ok-report step, as every job of ci.yaml does, and the runner was taken away
# during that step, so the same check run carries the runner's two lines as well. The exit code
# that is not 143 is the change's own fault, and the job stays a failure.
check_runs changes shard lint
annotations shard 'Process completed with exit code 1.' "${shutdown_lines[@]}"
run_ci_ok "$(needs changes=success shard=failure lint=success)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" "$(contains "$out" '^shard: failure$')"
check "says the job failed" "$(contains "$out" 'and this one failed: its log says what broke$')"
check "says nothing of a runner shutdown" "$(is "$(contains "$out" 'runner shutdown')" false)"

echo "case: a job whose continue-on-error steps failed on purpose, then the shutdown"
# The limit of reading the exit codes rather than the steps. A step allowed to fail leaves
# `Process completed with exit code 1.` on its job's check run although the job succeeds.
# When the runner is then taken away under a job like that, those annotations are read as its
# own fault and it stays a failure, so the error sends the author to the job's log rather than
# naming the shutdown and its remedy. The verdict is the same either way, since a job that did
# not succeed fails ci-ok whichever it is; closing the limit would mean reading whether the
# failing step was continue-on-error.
check_runs changes shard lint
annotations shard 'Process completed with exit code 1.' 'Process completed with exit code 1.' \
  'Process completed with exit code 1.' "${shutdown_lines[@]}"
run_ci_ok "$(needs changes=success shard=failure lint=success)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" "$(contains "$out" '^shard: failure$')"
check "says nothing of a runner shutdown" "$(is "$(contains "$out" 'runner shutdown')" false)"

echo "case: another run's check run of the same name carries the shutdown"
# A commit carries every workflow's check runs and every attempt's, so the run id in the
# details_url is what makes the mapping this run's: a shutdown on another run's shard is
# nothing to do with this one.
check_runs changes lint shard=99
annotations shard "${shutdown_lines[@]}"
run_ci_ok "$(needs changes=success shard=failure lint=success)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" "$(contains "$out" '^shard: failure$')"

echo "case: GitHub refuses the check runs of this head"
# The read is tried three times and the verdict is reached without it: a read that did not
# happen is no evidence that the platform killed anything, so the failure stands as a failure
# and the warning says why the two could not be told apart.
rm -f "$work/check-runs"
run_ci_ok "$(needs changes=success shard=failure lint=success)"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" "$(contains "$out" '^shard: failure$')"
check "warns that it could not tell a shutdown from a failure" \
  "$(contains "$out" '::warning::GitHub refused the check runs on abc123 at every attempt gh-read.sh made')"

echo "case: the real ci.yaml holds every job ci-ok needs to success, or to what changes planned"
# ci-ok's needs: are the jobs of the always-run, same-head and planned classes ci-ok-classes.sh
# reads off the jobs' if:s, with the job a formal-models-deep dispatch runs alone; the plan's five
# work jobs start by their own gates (Decision 39), and the verdict step hands ci-ok.sh the event,
# by the dispatch's input the lists of one kind of run, and the planned class.
real_workflow="$script_dir/../workflows/ci.yaml"
real_classes=$("$script_dir/ci-ok-classes.sh" "$real_workflow")
real_always=$(jq -c .always_run <<<"$real_classes")
real_same=$(jq -c .same_head <<<"$real_classes")
real_planned=$(jq -c .planned <<<"$real_classes")
real_deep_run=$(jq -c .deep_run <<<"$real_classes")
real_deep_only=$(jq -c .deep_only <<<"$real_classes")
real_not_deep=$(jq -c .not_deep <<<"$real_classes")
check "no job of ci.yaml is unclassified" "$(is "$(jq -c .unclassified <<<"$real_classes")" '{}')"
check "the always-run, same-head and planned jobs and the deep dispatch's own job are ci-ok's needs" \
  "$(is "$(jq -c '.always_run + .same_head + (.planned | keys) + .deep_only | sort' <<<"$real_classes")" "$(yq -o=json '.jobs["ci-ok"].needs | sort' "$real_workflow" | jq -c .)")"
check "changes alone runs on every run, and the plan's five work jobs start by their own gates" \
  "$(is "$(jq -c '[.always_run, .same_head, (.planned | to_entries | sort_by(.key) | from_entries)]' <<<"$real_classes")" \
    '[["changes"],[],{"browser":"browser_planned","browser-report":"browser_report_planned","lint":"lint_planned","priority-conflicts":"priority_conflicts_planned","shard":"shard_planned"}]')"
check "a formal-models-deep dispatch holds changes and its own job, and every other run skips that job" \
  "$(is "$(jq -c '[(.deep_run | sort), .not_deep, .deep_only]' <<<"$real_classes")" '[["changes","formal-models-deep"],[],["formal-models-deep"]]')"
check "the verdict step hands ci-ok.sh the event, one kind of run's lists and the planned class, and no other class" \
  "$(is "$(yq -o=json '.jobs["ci-ok"].steps[] | select(.id == "verdict") | .env | [.EVENT, .ALWAYS_RUN, .SAME_HEAD, .SKIPPED, .PLANNED, has("SELECTED_BY"), has("PULL_REQUEST_ONLY"), has("MERGE_GROUP_ONLY")]' "$real_workflow" | jq -c .)" \
    '["${{ github.event_name }}","${{ inputs.formal-models-deep && steps.classes.outputs.deep_run || steps.classes.outputs.always_run }}","${{ inputs.formal-models-deep && '"'[]'"' || steps.classes.outputs.same_head }}","${{ inputs.formal-models-deep && steps.classes.outputs.not_deep || steps.classes.outputs.deep_only }}","${{ steps.classes.outputs.planned }}",false,false,false]')"
check_runs changes shard browser lint browser-report priority-conflicts formal-models-deep
# A merge group's NEEDS: changes planned every one of the five, and each succeeded.
real_needs=$(jq -c '{changes: {result: "success", outputs: (.planned | to_entries | map({key: .value, value: "true"}) | from_entries)}}
  + (.planned | with_entries(.value = {result: "success", outputs: {}}))
  + {"formal-models-deep": {result: "skipped", outputs: {}}}' <<<"$real_classes")
run_real() { run_ci_ok "$1" "$2" "$real_always" "$real_same" "${3-$real_deep_only}" "$real_planned"; }
run_real "$real_needs" merge_group
check "every one of them succeeding passes, the deep dispatch's job skipped" "$(is "$status" 0)"
check "  and the pass line names them all" \
  "$(contains "$out" '^changes, shard, browser, lint, browser-report and priority-conflicts succeeded$')"
check "  and says the skip is its if:'s" "$(contains "$out" '^formal-models-deep: skipped (its if: leaves it out of this run)$')"
run_real "$(jq -c '.browser.result = "failure"' <<<"$real_needs")" merge_group
check "one of them failing fails" "$(is "$status" 1)"
check "  and names it and its gate" "$(contains "$out" '^::error::browser ended failure; changes planned it (browser_planned is true)')"
run_real "$(jq -c '.["formal-models-deep"].result = "success"' <<<"$real_needs")" pull_request
check "the deep dispatch's job run on another event fails" "$(is "$status" 1)"
check "  and says its if: leaves it out" "$(contains "$out" "^::error::formal-models-deep ended success, where its if: leaves it out of this run")"
run_real "$real_needs" pull_request ''
check "a verdict handed no skipped list does not know what to make of the deep job" "$(is "$status" 1)"
check "  and says so" "$(contains "$out" '^::error::formal-models-deep ended skipped, and ci-ok does not know what to make of it')"

echo "case: a job its gate starts is held to success where changes planned it, and to a skip elsewhere"
# A request of test plans shard alone: browser, lint, browser-report and priority-conflicts skip,
# which is no fault, and one of them that ran is work the plan did not ask for. Negative control: a
# copy of ci-ok.sh that reads every gate as true, which counts the unplanned jobs too.
request_needs=$(jq -c '.changes.outputs |= map_values("false") | .changes.outputs.shard_planned = "true"
  | with_entries(if .key == "changes" or .key == "shard" or .key == "formal-models-deep" then . else .value.result = "skipped" end)' <<<"$real_needs")
run_real "$request_needs" workflow_dispatch
gated_pass=$([ "$status" -eq 0 ] && [ "$(contains "$out" '^browser: skipped (changes did not plan it)$')" = true ] && echo true || echo false)
check "the unplanned jobs' skips pass, each printed as unplanned" "$gated_pass"
check "  and the pass line names the planned job alone beside changes" "$(contains "$out" '^changes and shard succeeded$')"
run_real "$(jq -c '.lint.result = "success"' <<<"$request_needs")" workflow_dispatch
check "an unplanned job that ran fails, naming it and its gate" \
  "$([ "$status" -eq 1 ] && [ "$(contains "$out" "^::error::lint ended success, where changes did not plan it (lint_planned is 'false')")" = true ] && echo true || echo false)"
run_real "$(jq -c '.shard.result = "skipped"' <<<"$request_needs")" workflow_dispatch
check "a planned job that skipped fails, naming it and its gate" \
  "$([ "$status" -eq 1 ] && [ "$(contains "$out" '^::error::shard ended skipped; changes planned it (shard_planned is true)')" = true ] && echo true || echo false)"
every_gate_true=
if copy=$(ci_ok_copy every-gate-true 'def gate\(\$job\): [^\n]*;' 'def gate($job): "true";'); then
  every_gate_true=$copy
  ci_ok=$copy run_real "$request_needs" workflow_dispatch
  check "negative control: a verdict that reads every gate as true fails the request's unplanned skips" \
    "$([ "$gated_pass" = true ] && [ "$status" -eq 1 ] && echo true || echo false)"
else
  check "ci_ok_copy found gate in ci-ok.sh" false
fi

echo "case: a pull request whose plan held back the browser lane and the embedder's preview passes with both browser jobs skipped"
# On an ordinary pull_request the planner holds back every held-back suite's pattern sets, the full
# browser lane's (dispatch-browser) and the embedder's preview set (dispatch-browser-pr) among them
# (bazel-shards' TestPlanHoldsTheEmbedderOnAPullRequest), so no browser configuration has a set:
# changes plans no browser entry and no browser report, writes browser_planned and
# browser_report_planned 'false', and browser and browser-report skip, which is no fault (run
# 47999237127 of #7783). Negative control: the copy of ci-ok.sh that reads every gate as true, which
# counts the held-back browser work as planned work that did not run.
preview_needs=$(jq -c '.changes.outputs.browser_planned = "false" | .changes.outputs.browser_report_planned = "false"
  | .browser.result = "skipped" | .["browser-report"].result = "skipped"' <<<"$real_needs")
run_real "$preview_needs" pull_request
preview_passed=$(is "$status" 0)
check "passes" "$preview_passed"
check "  printing browser and browser-report as unplanned" \
  "$([ "$(contains "$out" '^browser: skipped (changes did not plan it)$')" = true ] &&
    [ "$(contains "$out" '^browser-report: skipped (changes did not plan it)$')" = true ] && echo true || echo false)"
check "  and the pass line names changes, shard, lint and priority-conflicts alone" \
  "$(contains "$out" '^changes, shard, lint and priority-conflicts succeeded$')"
if [ -n "$every_gate_true" ]; then
  ci_ok=$every_gate_true run_real "$preview_needs" pull_request
  check "negative control: a verdict that reads every gate as true fails the held-back browser jobs' skips" \
    "$([ "$preview_passed" = true ] && [ "$status" -eq 1 ] && echo true || echo false)"
else
  check "ci_ok_copy found gate in ci-ok.sh" false
fi

echo "case: a dispatch changes refused fails with its reason, and starts no work"
# The request step refused the dispatch: changes succeeded with a refusal and no gate, so every job
# its gate starts skipped. Negative control: a copy of ci-ok.sh that reads no refusal, which passes
# the run of skips.
refused_needs=$(jq -c '.changes.outputs = {refusal: "job no-such-source is no source job: no pattern set of .github/ci/configurations.json comes from it"}
  | with_entries(if .key == "changes" or .key == "formal-models-deep" then . else .value.result = "skipped" end)' <<<"$real_needs")
run_real "$refused_needs" workflow_dispatch
refusal_named=$([ "$status" -eq 1 ] && [ "$(contains "$out" '^::error::changes refused this dispatch, so it runs no work and ci-ok fails it: job no-such-source is no source job')" = true ] && echo true || echo false)
check "fails, naming the refusal" "$refusal_named"
check "  and blames none of the skips" "$(is "$(grep -c '^::error::.* ended skipped' <<<"$out" || true)" 0)"
if copy=$(ci_ok_copy no-refusal 'select\(\$refusal != ""\)' 'select(false)'); then
  ci_ok=$copy run_real "$refused_needs" workflow_dispatch
  check "negative control: a verdict that reads no refusal passes the run of skips" \
    "$([ "$refusal_named" = true ] && [ "$status" -eq 0 ] && echo true || echo false)"
else
  check "ci_ok_copy found the refusal row in ci-ok.sh" false
fi

echo "case: a dispatch whose changes failed after it published its gates names changes alone"
# The runner keeps a job's outputs whatever it concluded, so a changes that planned the five and then
# failed still shows its gates; every job its gate starts skipped after it, and its failure is the
# cause.
run_real "$(jq -c '.changes.result = "failure" | with_entries(if .key == "changes" or .key == "formal-models-deep" then . else .value.result = "skipped" end)' <<<"$real_needs")" workflow_dispatch
check "fails" "$(is "$status" 1)"
check "  naming changes' failure" "$(contains "$out" '^::error::changes ended failure')"
check "  and none of the skips" "$(is "$(grep -c '^::error::.* ended skipped' <<<"$out" || true)" 0)"

echo "case: a job that did not succeed is named with its entries that did not succeed"
# A failed matrix job's verdict names the leg: from this run's latest jobs, or from NEEDS where the
# caller gives them. A read GitHub refuses names none, and the job still fails. Negative controls: a
# copy of ci-ok.sh that names no entry, and one that lets a refused read pass the run.
run_jobs changes=success "shard (x86-64-1)=success" "shard (x86-64-2)=failure" lint=success
run_ci_ok "$(needs changes=success shard=failure lint=success)"
entry_named=$([ "$status" -eq 1 ] && [ "$(contains "$out" '^::error::shard ended failure in shard (x86-64-2); every job runs on every run')" = true ] && echo true || echo false)
check "fails, naming the failed entry and not the one that succeeded" \
  "$([ "$entry_named" = true ] && [ "$(contains "$out" 'x86-64-1')" = false ] && echo true || echo false)"
run_jobs refused
run_ci_ok "$(jq -c '.shard.entries = ["shard (x86-64-3)"]' <<<"$(needs changes=success shard=failure lint=success)")"
check "the entries NEEDS gives are named with no read" \
  "$([ "$status" -eq 1 ] && [ "$(contains "$out" '^::error::shard ended failure in shard (x86-64-3)')" = true ] && echo true || echo false)"
run_ci_ok "$(needs changes=success shard=failure lint=success)"
refused_failed=$([ "$status" -eq 1 ] && [ "$(contains "$out" 'which of its entries did not succeed is not known')" = true ] &&
  [ "$(contains "$out" "::warning::GitHub refused this run's jobs")" = true ] && echo true || echo false)
check "a refused read of this run's jobs keeps the failure, saying its entries are not known" "$refused_failed"
if copy=$(ci_ok_copy refused-read-passes 'entries=null' 'exit 0'); then
  ci_ok=$copy run_ci_ok "$(needs changes=success shard=failure lint=success)"
  check "negative control: a verdict that passes on a refused read passes the failure" \
    "$([ "$refused_failed" = true ] && [ "$status" -eq 0 ] && echo true || echo false)"
else
  check "ci_ok_copy found the refused read in ci-ok.sh" false
fi
run_jobs changes=success "shard (x86-64-1)=success" "shard (x86-64-2)=failure" lint=success
if copy=$(ci_ok_copy names-no-entry '" in \\\(\$named \| join\(", "\)\)"' '""'); then
  ci_ok=$copy run_ci_ok "$(needs changes=success shard=failure lint=success)"
  check "negative control: a verdict that names no entry fails the case" \
    "$([ "$entry_named" = true ] && [ "$(contains "$out" 'shard (x86-64-2)')" = false ] && echo true || echo false)"
else
  check "ci_ok_copy found the entries' naming in ci-ok.sh" false
fi
echo '[]' > "$work/same-head/jobs-41.json"

echo "case: a formal-models-deep dispatch of the real ci.yaml"
# The plan holds no target, so changes writes every gate false and the plan's five jobs skip;
# changes and the deep job must succeed. Such a dispatch is never a skip run, so the verdict step
# hands ci-ok.sh no same-head job.
deep_needs=$(jq -c '.changes.outputs |= map_values("false") | .["formal-models-deep"].result = "success"
  | with_entries(if .key == "changes" or .key == "formal-models-deep" then . else .value.result = "skipped" end)' <<<"$real_needs")
run_deep() { run_ci_ok "$1" workflow_dispatch "$real_deep_run" '[]' "$real_not_deep" "$real_planned"; }
run_deep "$deep_needs"
check "passes with the plan's jobs skipped" "$(is "$status" 0)"
check "  and names the jobs it held to success" "$(contains "$out" '^changes and formal-models-deep succeeded$')"
check "  and the skips" "$(contains "$out" '^shard: skipped (changes did not plan it)$')"
run_deep "$(jq -c '.["formal-models-deep"].result = "failure"' <<<"$deep_needs")"
check "fails where the deep job failed" "$(is "$status" 1)"
check "  and names it" "$(contains "$out" '^::error::formal-models-deep ended failure; every job runs on every run')"
run_deep "$(jq -c '.["formal-models-deep"].result = "skipped"' <<<"$deep_needs")"
check "fails where the deep job skipped" "$(is "$status" 1)"
run_deep "$(jq -c '.shard.result = "success"' <<<"$deep_needs")"
check "fails where a job of the plan ran" "$(is "$status" 1)"
check "  and says changes did not plan it" "$(contains "$out" '^::error::shard ended success, where changes did not plan it')"
run_deep "$(jq -c '.changes.result = "failure" | .["formal-models-deep"].result = "skipped"' <<<"$deep_needs")"
check "a deep dispatch whose changes failed names changes alone, not the deep job's skip" \
  "$([ "$status" -eq 1 ] && [ "$(grep -c '^::error::' <<<"$out")" = 1 ] && [ "$(contains "$out" '^::error::changes ended failure')" = true ] && echo true || echo false)"

echo "case: main's deep dispatch keeps priority-conflicts beside the deep work"
# Main's deep mode names no requested job and plans priority-conflicts and pr-title, as the
# supplied deep dispatch did. pr-title is exempt; the verdict holds priority-conflicts to success.
main_deep_needs=$(jq -c '.changes.outputs.priority_conflicts_planned = "true"
  | .changes.outputs.pr_title_planned = "true" | .["priority-conflicts"].result = "success"' <<<"$deep_needs")
run_deep "$main_deep_needs"
check "main deep passes with its ancillary job successful" "$(is "$status" 0)"
run_deep "$(jq -c '.["priority-conflicts"].result = "skipped"' <<<"$main_deep_needs")"
check "negative control: main deep fails if its planned ancillary job skips" \
  "$([ "$status" -eq 1 ] && [ "$(contains "$out" '^::error::priority-conflicts ended skipped; changes planned it')" = true ] && echo true || echo false)"

echo "case: a skipped list that is no JSON array of names"
run_ci_ok "$(needs changes=success shard=success lint=success)" pull_request "$always_run" '[]' '{"shard": true}'
check "refuses it" "$(is "$status" 1)"
check "  and says why" "$(contains "$out" '^::error::SKIPPED is not a JSON array of job names')"

echo "case: a planned list that names an always-run job, or is no object, is refused"
run_ci_ok "$(needs changes=success shard=success lint=success)" pull_request "$always_run" '[]' '' '{"shard": "shard_planned"}'
check "refuses it" "$(is "$status" 1)"
check "  and says why" "$(contains "$out" '^::error::PLANNED is not a JSON object of job names')"

echo "case: a run whose changes wrote no same_head_run holds each job changes planned to success"
# The skip term holds on every run but a skip run, so a planned job that skipped there skipped for
# another reason, and a verdict that accepted it would pass with nothing tested.
run_real "$(jq -c '.lint.result = "skipped"' <<<"$real_needs")" pull_request
check "fails" "$(is "$status" 1)"
check "names the skipped planned job and its gate" \
  "$(contains "$out" '^::error::lint ended skipped; changes planned it (lint_planned is true), so ci-ok passes only when it succeeded')"

echo "case: a same-head list that names an always-run job is refused"
run_ci_ok "$real_needs" pull_request "$real_always" '["changes", "lint"]'
check "fails" "$(is "$status" 1)"
check "says why" "$(contains "$out" '^::error::SAME_HEAD is not a JSON array of job names, none of them in ALWAYS_RUN')"

# A skip run (.github/ci-notes/ci.md#a-skip-runs-verdict): its changes job wrote same_head_run, the
# id of another pull_request run at its head that does or did the work, and planned nothing, so it
# starts only changes, pr-title, changelog-fragments and ci-ok, and the five work jobs, which their
# gates and the skip term hold back, are skipped. Its ci-ok concludes with the ci-ok job of that
# run, read through the jobs API (that run's latest attempt), and fails naming that run where its
# ci-ok has not completed or the read is refused at every attempt. Judged over the real ci.yaml's
# classes, on pull_request. That run's jobs are run 47555246836's, whose ci-ok succeeded
# (testdata/ci-pull-request-runs/jobs-ready.json), its ci-ok changed where a case says so.
check_runs changes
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
# A skip run's NEEDS: changes succeeded, wrote same_head_run and no gate, and every other job skipped.
skip_run_needs=$(jq -c --arg id "$same_head_id" \
  'with_entries(.value.result = "skipped") | .changes = {result: "success", outputs: {same_head_run: $id}}' <<<"$real_needs")
# run_skip_run <needs>: sets out and status, as run_ci_ok does, for a pull_request run judged
# with the real ci.yaml's classes.
run_skip_run() { run_real "$1" pull_request; }
# same_head_error <ERE>: an ::error:: line names run same_head_id and matches the ERE.
same_head_error() {
  { grep '^::error::' <<<"$out" || true; } | grep -E -- "\\b$same_head_id\\b" | grep -Eqi -- "$1" && echo true || echo false
}
# The controls of the failing rows, copies of ci-ok.sh: skip-verdict-passes takes the verdict of the
# run same_head_run names as success, so it passes a skip run whatever that run's ci-ok says, and
# skip-jobs-pass holds no job to a skip on a skip run, so it passes one whatever its jobs did.
skip_verdict_passes=
if copy=$(ci_ok_copy skip-verdict-passes '\[ -z "\$same_head_error" \] \|\| errors\+=\("\$same_head_error"\)' ':'); then
  skip_verdict_passes=$copy
else
  check "ci_ok_copy found the skip run's verdict error in ci-ok.sh" false
fi
skip_jobs_pass=
if copy=$(ci_ok_copy skip-jobs-pass 'select\(\$result != "skipped"\)(\s*\| \["error", "\\\(\$job\) ended \\\(\$result\) on this skip run)' 'select(false)\1'); then
  skip_jobs_pass=$copy
else
  check "ci_ok_copy found the skip run's rows of the jobs it holds back in ci-ok.sh" false
fi

echo "case: same_head_run names a run whose ci-ok succeeded: pass"
# Negative control: the same skip run judged by a ci-ok.sh that reads every gate as true, which
# holds the plan's jobs to success there and fails it on their skips.
same_head_jobs completed '"success"'
run_skip_run "$skip_run_needs"
skip_passes=$( [ "$status" -eq 0 ] && echo true || echo false)
check "passes" "$skip_passes"
check "names that run, whose verdict it takes" "$(contains "$out" "\\b$same_head_id\\b")"
check "prints each job the plan held back" "$(contains "$out" '^lint: skipped (held back on this skip run)$')"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"
if [ -n "$every_gate_true" ]; then
  ci_ok=$every_gate_true run_skip_run "$skip_run_needs"
  check "negative control: a verdict that holds the plan's jobs to success on a skip run fails it" \
    "$( [ "$skip_passes" = true ] && [ "$status" -ne 0 ] && echo true || echo false)"
else
  check "ci_ok_copy found gate in ci-ok.sh" false
fi

echo "case: same_head_run names a run whose ci-ok failed: fail"
# Negative control: a ci-ok.sh that passes a skip run whatever that run's ci-ok says.
same_head_jobs completed '"failure"'
run_skip_run "$skip_run_needs"
skip_failed=$( [ "$status" -eq 1 ] && [ "$(same_head_error 'failure')" = true ] && echo true || echo false)
check "fails" "$(is "$status" 1)"
check "names that run and its ci-ok's failure" "$(same_head_error 'failure')"
ci_ok=$skip_verdict_passes run_skip_run "$skip_run_needs"
check "negative control: a ci-ok.sh that passes the skip run whatever that run's ci-ok says passes it" \
  "$( [ "$skip_failed" = true ] && [ "$status" -eq 0 ] && echo true || echo false)"

echo "case: same_head_run names a run whose ci-ok has not completed: fail naming it"
# Negative control: a ci-ok.sh that passes a skip run whatever that run's ci-ok says.
same_head_jobs in_progress null
run_skip_run "$skip_run_needs"
skip_incomplete=$( [ "$status" -eq 1 ] && [ "$(same_head_error 'not completed|in_progress')" = true ] && echo true || echo false)
check "fails" "$(is "$status" 1)"
check "names that run, and that its ci-ok has not completed" "$(same_head_error 'not completed|in_progress')"
ci_ok=$skip_verdict_passes run_skip_run "$skip_run_needs"
check "negative control: a ci-ok.sh that passes the skip run whatever that run's ci-ok says passes it" \
  "$( [ "$skip_incomplete" = true ] && [ "$status" -eq 0 ] && echo true || echo false)"

echo "case: the read of the run same_head_run names is refused at every attempt: fail"
# A verdict that judged the same-head jobs as on any other run would fail too, on their skips, so
# the error must name the run and the refused read. Negative control: a ci-ok.sh that passes a
# skip run whatever that run's ci-ok says.
same_head_jobs refused
run_skip_run "$skip_run_needs"
skip_refused=$( [ "$status" -eq 1 ] && [ "$(same_head_error 'refused')" = true ] && echo true || echo false)
check "fails" "$(is "$status" 1)"
check "names that run and the refused read" "$(same_head_error 'refused')"
ci_ok=$skip_verdict_passes run_skip_run "$skip_run_needs"
check "negative control: a ci-ok.sh that passes the skip run whatever that run's ci-ok says passes it" \
  "$( [ "$skip_refused" = true ] && [ "$status" -eq 0 ] && echo true || echo false)"

echo "case: a skip run on which a planned job ran fails, naming the job"
# changes writes no gate on a skip run, and the skip term holds a planned job back there too, so one
# that ran there means its if: lost both. Negative control: a ci-ok.sh that passes a skip run
# whatever its jobs did.
same_head_jobs completed '"success"'
run_skip_run "$(jq -c '.lint.result = "success"' <<<"$skip_run_needs")"
skip_ran=$( [ "$status" -eq 1 ] && [ "$(contains "$out" "^::error::lint ended success on this skip run")" = true ] && echo true || echo false)
check "fails" "$(is "$status" 1)"
check "names the job that ran on the skip run" "$(contains "$out" "^::error::lint ended success on this skip run, whose changes job found run $same_head_id")"
ci_ok=$skip_jobs_pass run_skip_run "$(jq -c '.lint.result = "success"' <<<"$skip_run_needs")"
check "negative control: a ci-ok.sh that passes a skip run whatever its jobs did passes it" \
  "$( [ "$skip_ran" = true ] && [ "$status" -eq 0 ] && echo true || echo false)"

echo "case: a skip run on which a same-head job ran fails, naming the job"
# The real ci.yaml holds no same-head job (the case of its classes above holds the class empty), so
# the verdict is handed the real classes with smoke-gate as the same-head list, a job whose if: holds
# the skip term and no gate. The skip term holds such a job back on a skip run, so one that ran there
# means its if: lost the term. Negative control: a ci-ok.sh that passes a skip run whatever its jobs
# did.
same_head_needs=$(jq -c '.["smoke-gate"] = {result: "success", outputs: {}}' <<<"$skip_run_needs")
run_same_head_ran() { run_ci_ok "$same_head_needs" pull_request "$real_always" '["smoke-gate"]' "$real_deep_only" "$real_planned"; }
run_same_head_ran
same_head_ran=$( [ "$status" -eq 1 ] && [ "$(contains "$out" "^::error::smoke-gate ended success on this skip run")" = true ] && echo true || echo false)
check "fails" "$(is "$status" 1)"
check "names the same-head job that ran on the skip run" \
  "$(contains "$out" "^::error::smoke-gate ended success on this skip run, whose changes job found run $same_head_id")"
ci_ok=$skip_jobs_pass run_same_head_ran
check "negative control: a ci-ok.sh that passes a skip run whatever its jobs did passes it" \
  "$( [ "$same_head_ran" = true ] && [ "$status" -eq 0 ] && echo true || echo false)"

echo "case: the ready run after a draft (Decision 47): its ci-ok takes the draft run's verdict, failing while that verdict runs and after it failed, and passing once it succeeded"
# On #7520's layout a draft's run does the work, and marking the draft ready starts a skip run
# whose changes names the draft's run (ci-pull-request-runs.test.sh's draft-and-ready case); the
# ready run's work jobs skip, its pr-title runs outside ci-ok's needs. The draft run's jobs are
# jobs-ready.json's, as above, its ci-ok in progress, then failed, then succeeded. Negative
# controls, each a ready run whose ci-ok passes where the draft run's verdict has not ended or
# failed: a copy of ci-ok.sh that reads a ci-ok still in progress as one that succeeded, and one
# that takes a completed ci-ok whatever it concluded.
# ready_verdicts: the exit status of $ci_ok on the ready run while the draft run's ci-ok runs, once
# it failed, and once it succeeded, as `<live> <failed> <passed>`.
ready_verdicts() {
  local live failed
  same_head_jobs in_progress null
  run_skip_run "$skip_run_needs"
  live=$status
  same_head_jobs completed '"failure"'
  run_skip_run "$skip_run_needs"
  failed=$status
  same_head_jobs completed '"success"'
  run_skip_run "$skip_run_needs"
  echo "$live $failed $status"
}
got=$(ready_verdicts)
ready_held=$([ "$got" = "1 1 0" ] && echo true || echo false)
check "fails while the draft run's ci-ok runs and once it failed, and passes once it succeeded (exits: $got)" "$ready_held"
same_head_jobs in_progress null
run_skip_run "$skip_run_needs"
check "while the draft run's ci-ok runs, names that run and that its ci-ok has not completed" \
  "$(same_head_error 'not completed')"
if copy=$(ci_ok_copy ready-live-passes 'read -r status conclusion <<<"\$verdict" \|\| true' \
  'read -r status conclusion <<<"$verdict" || true\n    [ "$status" != in_progress ] || { status=completed; conclusion=success; }'); then
  got=$(ci_ok=$copy ready_verdicts)
  check "negative control: a ci-ok.sh that reads the draft run's live ci-ok as success passes the ready run before that verdict ended (exits: $got)" \
    "$([ "$ready_held" = true ] && [ "${got%% *}" = 0 ] && echo true || echo false)"
else
  check "ci_ok_copy found the read of the draft run's ci-ok in ci-ok.sh" false
fi
if copy=$(ci_ok_copy ready-failed-passes 'elif \[ "\$conclusion" != success \]; then' 'elif false; then'); then
  got=$(ci_ok=$copy ready_verdicts)
  failed=${got#* }
  check "negative control: a ci-ok.sh that takes a completed ci-ok whatever it concluded passes the ready run while the draft run's verdict fails (exits: $got)" \
    "$([ "$ready_held" = true ] && [ "${failed%% *}" = 0 ] && echo true || echo false)"
else
  check "ci_ok_copy found the test of the draft run's ci-ok's conclusion in ci-ok.sh" false
fi

summary "ci-ok.sh fails unless every job succeeded, or, on a skip run, the run whose work it found passed"
