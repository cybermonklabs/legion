#!/usr/bin/env bash
# Tests for `ci-ok.sh`: ci-ok passes only when every job the always-run list names succeeded,
# since every job of ci.yaml runs on every run.
#
# Every input of ci-ok.sh but the one GitHub read below comes from its environment, so each case
# hands it the NEEDS ci.yaml's ci-ok job builds with `toJSON(needs)`, which ci-ok-report.sh builds
# for its early post too, and the ALWAYS_RUN ci-ok-classes.sh reads off ci.yaml's jobs, shrunk to
# changes, shard and lint, and a fourth job, smoke-gate, for the cases that prove the list is read
# rather than hard-coded. Some cases pass merge_group rather than pull_request, which changes the
# remedy a runner shutdown's error names; the script takes the event as a string and knows no
# workflow's triggers. The last cases read the real ci.yaml's jobs through ci-ok-classes.sh.
#
# A job that ends `failure` is asked about: ci-ok.sh reads the check runs on this run's head to
# tell a job the platform killed from one the change broke (runner-shutdown.sh), so each case
# runs with a stand-in `gh` first on PATH, which answers that read and each check run's
# annotations from files the case writes.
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

# run_ci_ok <needs> [<event>] [<always run>] [<skipped>]: sets out and status. The event defaults
# to pull_request, the always-run list to the three jobs above and the skipped list to none. The
# GitHub half of the environment is the ci-ok job's own, pointed at the stand-in above: the head
# its check runs are on, the run they must belong to, and gh-read.sh's retry delay turned off.
run_ci_ok() {
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
    GH_RETRY_SECONDS=0 HEAD_SHA=abc123 NEEDS=$1 EVENT=${2:-pull_request} \
    ALWAYS_RUN=${3:-$always_run} SKIPPED=${4:-} "$script_dir/ci-ok.sh" 2>&1)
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

echo "case: changes failed, which skips every job that needs it"
run_ci_ok "$(needs changes=failure shard=skipped lint=skipped)"
check "fails" "$(is "$status" 1)"
check "names changes' failure" "$(contains "$out" '^::error::changes ended failure; every job runs on every run')"
check "and each skip it caused" "$(is "$(grep -c '^::error::.* ended skipped' <<<"$out")" 2)"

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
  "$(contains "$out" "^::error::smoke-gate ended success, and ci-ok does not know what to make of it; leave every output of changes out of its if:, since every job runs on every run, or name it in CI_OK_EXEMPT when it is outside ci-ok's accounting\$")"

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
# `Process completed with exit code 1.` on its job's check run although the job succeeds —
# measured on run 43168566331, where check run 131016374047 ended `success` carrying 23 of them.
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

echo "case: the real ci.yaml holds every job ci-ok needs to success"
# ci-ok's needs: are the always-run list ci-ok-classes.sh reads off the jobs' if:s with the job a
# formal-models-deep dispatch runs alone, no job's if: tests an output of changes, and the
# verdict step hands ci-ok.sh the event and, by the dispatch's input, the lists of one kind of run.
real_workflow="$script_dir/../workflows/ci.yaml"
real_classes=$("$script_dir/ci-ok-classes.sh" "$real_workflow")
real_always=$(jq -c '.always_run | sort' <<<"$real_classes")
check "no job of ci.yaml is unclassified" "$(is "$(jq -c .unclassified <<<"$real_classes")" '{}')"
check "the always-run jobs and the deep dispatch's own job are ci-ok's needs" \
  "$(is "$(jq -c '.always_run + .deep_only | sort' <<<"$real_classes")" "$(yq -o=json '.jobs["ci-ok"].needs | sort' "$real_workflow" | jq -c .)")"
check "which hold the plan's jobs" \
  "$(is "$real_always" '["browser","browser-report","changes","lint","priority-conflicts","shard"]')"
check "a formal-models-deep dispatch holds changes, priority-conflicts and its own job" \
  "$(is "$(jq -c '.deep_run | sort' <<<"$real_classes")" '["changes","formal-models-deep","priority-conflicts"]')"
check "and skips the plan's jobs, which every other run holds" \
  "$(is "$(jq -c '[.not_deep, .deep_only] | map(sort)' <<<"$real_classes")" '[["browser","browser-report","lint","shard"],["formal-models-deep"]]')"
check "the verdict step hands ci-ok.sh the event and one kind of run's lists, and no other class" \
  "$(is "$(yq -o=json '.jobs["ci-ok"].steps[] | select(.id == "verdict") | .env | [.EVENT, .ALWAYS_RUN, .SKIPPED, has("SELECTED_BY"), has("PULL_REQUEST_ONLY"), has("MERGE_GROUP_ONLY")]' "$real_workflow" | jq -c .)" \
    '["${{ github.event_name }}","${{ inputs.formal-models-deep && steps.classes.outputs.deep_run || steps.classes.outputs.always_run }}","${{ inputs.formal-models-deep && steps.classes.outputs.not_deep || steps.classes.outputs.deep_only }}",false,false,false]')"
check_runs changes shard browser lint browser-report priority-conflicts formal-models-deep
real_needs=$(jq -c 'map({key: ., value: {result: "success", outputs: {}}}) | from_entries
  + {"formal-models-deep": {result: "skipped", outputs: {}}}' <<<"$real_always")
run_ci_ok "$real_needs" merge_group "$(jq -c .always_run <<<"$real_classes")" "$(jq -c .deep_only <<<"$real_classes")"
check "every one of them succeeding passes, the deep dispatch's job skipped" "$(is "$status" 0)"
check "  and says the skip is its if:'s" "$(contains "$out" '^formal-models-deep: skipped (its if: leaves it out of this run)$')"
run_ci_ok "$(jq -c '.browser.result = "failure"' <<<"$real_needs")" merge_group "$(jq -c .always_run <<<"$real_classes")" "$(jq -c .deep_only <<<"$real_classes")"
check "one of them failing fails" "$(is "$status" 1)"
check "  and names it" "$(contains "$out" '^::error::browser ended failure; every job runs on every run')"
run_ci_ok "$(jq -c '.["formal-models-deep"].result = "success"' <<<"$real_needs")" pull_request "$(jq -c .always_run <<<"$real_classes")" "$(jq -c .deep_only <<<"$real_classes")"
check "the deep dispatch's job run on another event fails" "$(is "$status" 1)"
check "  and says its if: leaves it out" "$(contains "$out" "^::error::formal-models-deep ended success, where its if: leaves it out of this run")"
run_ci_ok "$real_needs" pull_request "$(jq -c .always_run <<<"$real_classes")"
check "a verdict handed no skipped list does not know what to make of the deep job" "$(is "$status" 1)"
check "  and says so" "$(contains "$out" '^::error::formal-models-deep ended skipped, and ci-ok does not know what to make of it')"

echo "case: a formal-models-deep dispatch of the real ci.yaml"
# The plan holds no target, so shard, browser, lint and browser-report skip; changes,
# priority-conflicts and the deep job must succeed.
deep_needs=$(jq -c '(.deep_run | map({key: ., value: {result: "success", outputs: {}}}) | from_entries)
  + (.not_deep | map({key: ., value: {result: "skipped", outputs: {}}}) | from_entries)' <<<"$real_classes")
run_ci_ok "$deep_needs" workflow_dispatch "$(jq -c .deep_run <<<"$real_classes")" "$(jq -c .not_deep <<<"$real_classes")"
check "passes with the plan's jobs skipped" "$(is "$status" 0)"
check "  and names the jobs it held to success" "$(contains "$out" '^changes, formal-models-deep and priority-conflicts succeeded$')"
check "  and the skips" "$(contains "$out" '^shard: skipped (its if: leaves it out of this run)$')"
run_ci_ok "$(jq -c '.["formal-models-deep"].result = "failure"' <<<"$deep_needs")" workflow_dispatch "$(jq -c .deep_run <<<"$real_classes")" "$(jq -c .not_deep <<<"$real_classes")"
check "fails where the deep job failed" "$(is "$status" 1)"
check "  and names it" "$(contains "$out" '^::error::formal-models-deep ended failure; every job runs on every run')"
run_ci_ok "$(jq -c '.["formal-models-deep"].result = "skipped"' <<<"$deep_needs")" workflow_dispatch "$(jq -c .deep_run <<<"$real_classes")" "$(jq -c .not_deep <<<"$real_classes")"
check "fails where the deep job skipped" "$(is "$status" 1)"
run_ci_ok "$(jq -c '.shard.result = "success"' <<<"$deep_needs")" workflow_dispatch "$(jq -c .deep_run <<<"$real_classes")" "$(jq -c .not_deep <<<"$real_classes")"
check "fails where a job of the plan ran" "$(is "$status" 1)"
check "  and says its if: leaves it out" "$(contains "$out" '^::error::shard ended success, where its if: leaves it out of this run')"

echo "case: a skipped list that is no JSON array of names"
run_ci_ok "$(needs changes=success shard=success lint=success)" pull_request "$always_run" '{"shard": true}'
check "refuses it" "$(is "$status" 1)"
check "  and says why" "$(contains "$out" '^::error::SKIPPED is not a JSON array of job names')"

summary "ci-ok.sh fails unless every job succeeded"
