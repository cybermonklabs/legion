#!/usr/bin/env bash
# ci-ok is one of the checks main's ruleset requires of ci.yaml's router, and this script is
# its verdict. `.github/workflows/ci.yaml#ci-ok` job runs it over `toJSON(needs)`, needing every job of the file
# but itself and those CI_OK_EXEMPT names, and fails when this script does, so the job's own
# check run carries the verdict — and a job's check run is in its run's own check suite, where a
# check run POSTed with POST /repos/.../check-runs joins the first suite at that commit, which is
# another workflow's as often as not (post-check-run.sh's header holds the measurement). It
# passes only when every job ALWAYS_RUN and SAME_HEAD name succeeded (`changes` among them), and
# each job PLANNED names did what `changes` planned for it: a job whose start gate `changes` wrote
# 'true' succeeded, and every other skipped, since the plan decides which of the shard, browser,
# lint, browser-report and priority-conflicts jobs start (Decision 39) and the remote cache which
# targets run again. A formal-models-deep dispatch runs the formal models alone: SKIPPED names the
# jobs its `if:` leaves out, each of which must have skipped.
#
# A `changes` that did not succeed is the cause of the verdict, and the skips it caused are not:
# every job but `changes` needs it, so each skips after it, and the error names `changes` alone. A
# dispatch that `changes` refused (its output `refusal`, from the request step or the planner)
# fails with that reason: it runs no work, and nothing it ran is a pass.
#
# A job that did not succeed is named with its matrix entries that did not succeed, `<job>
# (<entry>)`, so the verdict of a failed leg names the leg: NEEDS gives them as the job's
# `entries` (ci-ok-report.sh reads them off the run's jobs), and where it gives none this script
# reads this run's latest jobs once. A read GitHub refuses at every attempt leaves each such job
# failing as it ended, and its error says which entries failed is not known.
#
# A skip run is the one run on which the jobs SAME_HEAD names do not run: a pull_request run whose
# `changes` published `same_head_run`, the id of another run of the pull request at this head that
# does or did this run's work (ci-pull-request-runs.sh same-head), and whose skip term
# `!needs.changes.outputs.same_head_run` then holds each of those jobs back. Its own jobs say nothing
# of the head, so its verdict takes that run's: it passes only when the `ci-ok` job of that run's
# latest attempt, read through the jobs API, completed `success`, every job ALWAYS_RUN names
# succeeded and every job SAME_HEAD names was skipped. It fails naming that run when that ci-ok
# ended otherwise, has not completed, or the read is refused at every attempt
# (.github/ci-notes/ci.md#a-skip-runs-verdict).
#
# A job that did not succeed fails ci-ok, and the error says which of skipped, cancelled, failure
# or absent it was, because they are not one fault. A skip means the job's `if:` did not admit the
# run, or a job it needs did not succeed (a `changes` that failed skips every job that needs it),
# and a verdict that accepted it would pass with nothing tested. A cancellation is the job cut off
# instead: its own `timeout-minutes` (a job its limit cut off reports `cancelled`, measured on
# probe run 41869007039), a cancelled run, a force-cancel, or a runner shutdown, so that error
# sends the author to the job's log and its limit rather than to its `if:`.
#
# A runner shutdown is the one of those that GitHub reports as a `failure`: the platform takes
# the machine away under a running job and the job's check run carries the runner's "has
# received a shutdown signal" annotation beside exit code 143 (runner-shutdown.sh holds the
# reading, and which fields of which endpoint it is). Such a job is read here as cancelled
# unless a failure annotation of it names another exit code: that is usually a step that broke
# the job, but a step allowed to fail leaves the same annotation on a job that succeeds, so a
# job whose `continue-on-error` steps fail on purpose is not read as killed once one of those
# steps has failed, and a runner shutdown then stays a failure with the job's own log for a
# remedy. Where a job is read as cancelled, its error names the shutdown and its remedy rather
# than the job's own log or its `timeout-minutes`: nothing the change did failed, and nothing in
# the job's own limits would have saved it. The verdict does not move — a job that did not
# succeed fails ci-ok whichever of the two it is — so the pull request still goes red, and what
# changes is who it sends the author to. A failure runner-shutdown.sh cannot read that way, a read
# GitHub refused among them, stays a failure.
#
# A re-run of only the failed jobs leaves no such skip: `gh run rerun <id> --failed` was
# measured twice on pull request #2734, and each re-run kept 30 of the run's 31 jobs, ran only
# the failed job again, and ci-ok passed both times. A merge_group run of ci.yaml is never
# re-run at all: every job of a re-run attempt of a merge-group run but the `ci-ok` and `pr-title`
# jobs skips, each held back by a term of its own `if:`, deliberately, because a group is tested
# once, and a pull request the queue removed is tested again when it is added again. Those two
# jobs run on such an attempt, because each is named for a required check and a skipped job's
# check run is a passing required check; a step of each fails the attempt before this script
# judges anything, so the run of skips it leaves never reaches this verdict.
#
# Its inputs, from the ci-ok job's step and from ci-ok-report.sh:
#   NEEDS        `changes`' result and outputs, as `toJSON(needs.changes)` gives it, and every other
#                job's result, in the shape `toJSON(needs)` would give it; a job's `entries`, a
#                JSON array of its entries that did not succeed, where the caller read them.
#   EVENT        `github.event_name`: on a merge group the remedy for a runner shutdown is adding
#                the pull request to the queue again, and elsewhere re-running the job.
#   ALWAYS_RUN   a JSON array of the jobs no `changes` output gates that this run runs, `changes`
#                among them: ci-ok-classes.sh reads it off ci.yaml's jobs (always_run, or deep_run
#                on a formal-models-deep dispatch, which runs the formal models alone), and
#                check-workflow-files.sh (rule 16) refuses a job of that file, but those
#                CI_OK_EXEMPT names, whose `if:` tests an output of `changes` but in the skip term.
#   SAME_HEAD    a JSON array of the jobs whose `if:` tests no output of `changes` but in the skip
#                term, none of them in ALWAYS_RUN: ci-ok-classes.sh reads it off ci.yaml's jobs
#                too (same_head; `[]` on a formal-models-deep dispatch, which is never a skip run).
#                Held to success as ALWAYS_RUN's on every run but a skip run, and to a skip on that.
#   PLANNED      optional, `{}` where unset: a JSON object of the jobs whose `if:` holds their own
#                start gate, each mapped to that output of `changes` (ci-ok-classes.sh's planned),
#                none of them in ALWAYS_RUN or SAME_HEAD. Each is held to success where `changes`
#                succeeded and wrote its output 'true', and to a skip everywhere else: where the
#                output is anything else or missing (a skip run, a refusal, a deep dispatch), and
#                after a `changes` that did not succeed.
#   SKIPPED      optional, `[]` where unset: a JSON array of the jobs this run's own kind leaves out
#                by their `if:`, each held to a skip: on a formal-models-deep dispatch the jobs of
#                the shard plan, which holds no target there (not_deep), and on every other run the
#                job of such a dispatch alone (deep_only). A skip of one of them is no fault, and
#                any other result is: the job ran on a run its `if:` was not for.
#   GH_TOKEN     the job's github.token, with `checks: write` (or `checks: read`): a job that ends
#                `failure` is asked about on the commit's check runs, where the runner's shutdown
#                annotation tells a platform kill from a fault of the change (runner-shutdown.sh);
#                and with `actions: read`, which reads the jobs of the run a skip run names, and
#                this run's jobs, for the entries of a job that did not succeed.
#   HEAD_SHA     the commit this run's check runs are on: a pull request's head or github.sha,
#                which is the expression ci.yaml's ci-ok job and the ci-ok-report action both
#                already pass.
#   GITHUB_REPOSITORY, GITHUB_RUN_ID, as Actions sets them: the run those check runs are of.
# A job of NEEDS that none of ALWAYS_RUN, SAME_HEAD, PLANNED and SKIPPED names fails (ci-ok does
# not know what to make of its result), and so does a job ALWAYS_RUN or SAME_HEAD names, or one
# PLANNED names whose gate is 'true', that is absent from NEEDS. It prints every job's result, and
# an `::error::` for each failure naming the job, its result and why.
#
# Run from anywhere:
#   NEEDS=... EVENT=... ALWAYS_RUN=... SAME_HEAD=... GH_TOKEN=... HEAD_SHA=... .github/scripts/ci-ok.sh
# ci.yaml's ci-ok job runs it over every job's result, and ci-ok-report.sh over the results it
# reads for the failing ci-ok it posts at once on a decided merge-group run; its tests are in
# ci-ok.test.sh.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/runner-shutdown.sh
source "$script_dir/runner-shutdown.sh"
for input in NEEDS EVENT ALWAYS_RUN SAME_HEAD GH_TOKEN HEAD_SHA GITHUB_REPOSITORY GITHUB_RUN_ID; do
  if [ -z "${!input:-}" ]; then
    echo "::error::ci-ok.sh needs $input in its environment"
    exit 1
  fi
done
if ! jq -e 'type == "object"' <<<"$NEEDS" >/dev/null 2>&1; then
  echo "::error::NEEDS is not a JSON object: $NEEDS"
  exit 1
fi
if ! jq -e 'type == "array" and all(.[]; type == "string") and any(. == "changes")' \
  <<<"$ALWAYS_RUN" >/dev/null 2>&1; then
  echo "::error::ALWAYS_RUN is not a JSON array of job names naming changes, which plans every other job's targets: $ALWAYS_RUN"
  exit 1
fi
if ! jq -e --argjson always "$ALWAYS_RUN" \
  'type == "array" and all(.[]; type == "string" and (. as $job | $always | index($job) | not))' \
  <<<"$SAME_HEAD" >/dev/null 2>&1; then
  echo "::error::SAME_HEAD is not a JSON array of job names, none of them in ALWAYS_RUN: $SAME_HEAD"
  exit 1
fi
PLANNED=${PLANNED:-'{}'}
if ! jq -e --argjson always "$ALWAYS_RUN" --argjson same "$SAME_HEAD" \
  'type == "object" and all(to_entries[]; (.value | type == "string") and (.key as $job | ($always + $same) | index($job) | not))' \
  <<<"$PLANNED" >/dev/null 2>&1; then
  echo "::error::PLANNED is not a JSON object of job names, each mapped to its start gate, none of them in ALWAYS_RUN or SAME_HEAD: $PLANNED"
  exit 1
fi

# A skip run (the header says how it is judged): the run its changes job names did or does this
# head's work, and that run's ci-ok is this run's verdict. same_head_error is why it cannot be.
same_head_run=$(jq -r '.changes.outputs.same_head_run // ""' <<<"$NEEDS")
same_head_error=
if [ -n "$same_head_run" ]; then
  if ! [[ $same_head_run =~ ^[1-9][0-9]*$ ]]; then
    same_head_error="needs.changes.outputs.same_head_run is '$same_head_run', which is no run id"
  elif ! verdict=$(gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$same_head_run/jobs?filter=latest&per_page=100" \
    --jq '.jobs[] | select(.name == "ci-ok") | "\(.status) \(.conclusion // "")"'); then
    same_head_error="GitHub refused the read of run $same_head_run's jobs at every attempt, so this skip run has no verdict of run $same_head_run, whose work it found at this head, to take"
  else
    read -r status conclusion <<<"$verdict" || true
    if [ "${status:-}" != completed ]; then
      same_head_error="the ci-ok of run $same_head_run, whose work this skip run found at this head, has not completed (${status:-not started}), so this run has no verdict to take; run $same_head_run's own ci-ok gives the head's"
    elif [ "$conclusion" != success ]; then
      same_head_error="the ci-ok of run $same_head_run, whose work this skip run found at this head, ended $conclusion, and this run takes its verdict"
    fi
  fi
  held=$SAME_HEAD
  judged=$ALWAYS_RUN
else
  held='[]'
  judged=$(jq -c --argjson same "$SAME_HEAD" '. + $same' <<<"$ALWAYS_RUN")
fi
SKIPPED=${SKIPPED:-[]}
if ! jq -e 'type == "array" and all(.[]; type == "string")' <<<"$SKIPPED" >/dev/null 2>&1; then
  echo "::error::SKIPPED is not a JSON array of job names: $SKIPPED"
  exit 1
fi

# Which of this run's failures were a runner shutdown rather than a fault of the change: the
# platform takes the machine away under a running job, GitHub reports that job `failure`, and
# its check run carries the runner's shutdown annotation beside exit code 143.
# runner_shutdown_kills reads the pair off this run's check runs (runner-shutdown.sh says which
# fields of which endpoint, and why a job it cannot read that way is no kill), and the program
# below reads each job it names as cancelled. A read GitHub refused leaves the list empty, with
# that script's warning in the log, so every failure stands as a failure.
mapfile -t failed < <(jq -r 'to_entries[] | select(.value.result == "failure") | .key' <<<"$NEEDS")
shutdown='[]'
if [ "${#failed[@]}" -gt 0 ] && killed_jobs=$(runner_shutdown_kills "${failed[@]}"); then
  shutdown=$(jq -R -s 'split("\n") | map(select(. != ""))' <<<"$killed_jobs")
fi

# The entries of each job that ended failure or cancelled and whose entries NEEDS does not give:
# this run's latest jobs, read once, `<job> (<entry>)` for each that completed with a conclusion
# other than success or skipped. null where GitHub refused the read at every attempt, which names
# no entry and turns no failure into anything else.
mapfile -t unnamed < <(jq -r 'to_entries[] | select((.value.result == "failure" or .value.result == "cancelled")
  and (.value | has("entries") | not)) | .key' <<<"$NEEDS")
entries='{}'
if [ "${#unnamed[@]}" -gt 0 ]; then
  if listed=$(gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/jobs?filter=latest&per_page=30" \
    --jq '.jobs[] | {name, conclusion}'); then
    entries=$(jq -s -c '[.[] | select(.conclusion != null and .conclusion != "success" and .conclusion != "skipped")
      | (.name | capture("^(?<job>[^ ]+) \\((?<entry>.*)\\)$")) as $named | select($named) | {job: $named.job, name}]
      | group_by(.job) | map({key: .[0].job, value: map(.name)}) | from_entries' <<<"$listed")
  else
    echo "::warning::GitHub refused this run's jobs at every attempt gh-read.sh made, so the entries of $(IFS=,; echo "${unnamed[*]}") that did not succeed are not named; each stands as it ended"
    entries=null
  fi
fi

# One row per line, tab-separated: `info` and the line to print, or `error` and the ::error::
# text. Every job is printed in NEEDS order, after each judged or held job NEEDS lacks. $always is
# the jobs held to success: ALWAYS_RUN, and SAME_HEAD's too but on a skip run, where $held is
# SAME_HEAD's, each held to a skip. $planned is PLANNED: each held by its gate, which `changes`
# wrote, after a `changes` that succeeded. A job $shutdown names ended `failure` only because its
# runner was shut down, so `result` reads it as cancelled. `cut_off` is why a job that did not
# succeed failed: the causes those results carry are not one fault. After a `changes` that did not
# succeed, the skip of every other job is that failure's, and names nothing more.
read -r -d '' program <<'JQ' || true
def killed($job): $shutdown | any(. == $job);
def result($job; $result):
  if $result == "failure" and killed($job) then "cancelled" else $result end;
def gate($job): $changes.outputs[$planned[$job]] // "";
# The entries of a job that did not succeed, as its error names them: NEEDS', else this run's read.
def named($job; $given):
  ($given // (if $entries == null then null else $entries[$job] // [] end)) as $named
  | if $named == null then " (GitHub refused this run's jobs, so which of its entries did not succeed is not known)"
    elif ($named | length) > 0 then " in \($named | join(", "))"
    else "" end;
def cut_off($job; $result):
  if $result == "skipped" then
    "a skip here means the job's if: did not admit the run, or a job it needs did not succeed"
  elif $result == "cancelled" then
    if killed($job) then
      "a runner shutdown cut this one off: its check run carries the runner's \"has received a shutdown signal\" annotation and exit code 143, so GitHub took the machine away under the job rather than this change breaking anything, and \(if $event == "merge_group" then "adding the pull request to the merge queue again is the whole of the remedy: ci.yaml's \"Refuse a re-run attempt of a merge-group run\" step fails ci-ok on every attempt above the first, so re-running this run cannot pass" else "re-running the job is the whole of the remedy" end)"
    else
      "a cancellation here is the job cut off — its own timeout-minutes, a cancelled run or a force-cancel — so the job's log and its timeout-minutes say which"
    end
  elif $result == "failure" then
    "this one failed: its log says what broke"
  elif $result == "absent" then
    "the ci-ok job's toJSON(needs) and ci-ok-report.sh both give every job ALWAYS_RUN names a result, so this is a defect of whichever of them built NEEDS, or of ci-ok's needs:"
  else
    "a \($result) is no conclusion at all, so this verdict was reached before the job ended"
  end;
def rows($job; $raw; $given):
  result($job; $raw) as $result
  | (if $result == "failure" or $result == "cancelled" then named($job; $given) else "" end) as $in
  | if $job != "changes" and $changes.result != "success" and $result == "skipped"
      and (($always | any(. == $job)) or ($held | any(. == $job)) or ($planned | has($job))) then
      ["info", "\($job): \($result) (changes ended \($changes.result), so it did not start)"]
    elif ($planned | has($job)) then
      if $changes.result != "success" then
        ["info", "\($job): \($result) (changes ended \($changes.result), so it did not start)"],
        (select($result != "skipped")
         | ["error", "\($job) ended \($result)\($in), where changes ended \($changes.result) and planned nothing: a job its gate starts runs only after a changes that succeeded"])
      elif gate($job) == "true" then
        ["info", "\($job): \($result)"],
        (select($result != "success")
         | ["error", "\($job) ended \($result)\($in); changes planned it (\($planned[$job]) is true), so ci-ok passes only when it succeeded, and \(cut_off($job; $result))"])
      elif $same_head_run != "" then
        ["info", "\($job): \($result) (held back on this skip run)"],
        (select($result != "skipped")
         | ["error", "\($job) ended \($result) on this skip run, whose changes job found run \($same_head_run) doing or done with this head's work; the skip term of its if: holds it back there, so it runs on every run but a skip run and must have been skipped"])
      else
        ["info", "\($job): \($result) (changes did not plan it)"],
        (select($result != "skipped")
         | ["error", "\($job) ended \($result)\($in), where changes did not plan it (\($planned[$job]) is \(gate($job) | if . == "" then "unset" else "'\(.)'" end)): its gate starts it only where the plan holds its work, so this is work the plan did not ask for"])
      end
    elif ($held | any(. == $job)) then
      ["info", "\($job): \($result) (held back on this skip run)"],
      (select($result != "skipped")
       | ["error", "\($job) ended \($result) on this skip run, whose changes job found run \($same_head_run) doing or done with this head's work; the skip term of its if: holds it back there, so it runs on every run but a skip run and must have been skipped"])
    elif ($always | any(. == $job)) then
      ["info", "\($job): \($result)"],
      (select($result != "success")
       | ["error", "\($job) ended \($result)\($in); every job runs on every run, so ci-ok passes only when it succeeded, and \(cut_off($job; $result))"])
    elif ($skipped | any(. == $job)) then
      ["info", "\($job): \($result) (its if: leaves it out of this run)"],
      (select($result != "skipped")
       | ["error", "\($job) ended \($result), where its if: leaves it out of this run: a formal-models-deep dispatch runs the formal models alone, so the jobs of the shard plan skip it, and the job of such a dispatch skips every other run; read the job's if: and the run's inputs"])
    else
      ["info", "\($job): \($result) (not a job ci-ok holds to success)"],
      ["error", "\($job) ended \($result), and ci-ok does not know what to make of it; leave every output of changes out of its if: but its own start gate and the skip term, or name it in CI_OK_EXEMPT when it is outside ci-ok's accounting"]
    end;
. as $needs
| ($changes.outputs.refusal // "") as $refusal
| (select($refusal != "")
   | ["error", "changes refused this dispatch, so it runs no work and ci-ok fails it: \($refusal)"]),
  ($always[], $held[], ($planned | keys_unsorted[] | select(gate(.) == "true" and $changes.result == "success"))
   | select(. as $job | $needs | has($job) | not) | rows(.; "absent"; null)),
  ($needs | to_entries[] | rows(.key; .value.result // "absent"; .value.entries))
| @tsv
JQ
rows=$(jq -r --arg event "$EVENT" --argjson always "$judged" --argjson held "$held" \
  --argjson skipped "$SKIPPED" --arg same_head_run "$same_head_run" --argjson shutdown "$shutdown" \
  --argjson planned "$PLANNED" --argjson changes "$(jq -c '.changes // {result: "absent"}' <<<"$NEEDS")" \
  --argjson entries "$entries" "$program" <<<"$NEEDS")

errors=()
while IFS=$'\t' read -r level text; do
  case $level in
    info) echo "$text" ;;
    error) errors+=("$text") ;;
  esac
done <<<"$rows"

[ -z "$same_head_error" ] || errors+=("$same_head_error")
if [ "${#errors[@]}" -gt 0 ]; then
  for error in "${errors[@]}"; do
    echo "::error::$error"
  done
  exit 1
fi
# The pass line names the jobs it held to success, as the errors above name theirs, in the file's
# order, "a, b and c", the jobs `changes` planned among them; on a skip run, the jobs it held back
# and the run whose verdict it took too.
said() { jq -r 'if length > 1 then (.[:-1] | join(", ")) + " and " + .[-1] else .[0] // "no job" end' <<<"$1"; }
gated=$(jq -c --argjson planned "$PLANNED" '.changes.outputs as $outputs
  | [$planned | to_entries[] | select(($outputs // {})[.value] == "true") | .key]' <<<"$NEEDS")
succeeded=$(jq -c --argjson gated "$gated" '. + $gated' <<<"$judged")
if [ -n "$same_head_run" ]; then
  held_back=$(jq -c --argjson planned "$PLANNED" --argjson gated "$gated" \
    '. + [$planned | keys_unsorted[] | select(. as $job | $gated | index($job) | not)]' <<<"$held")
  echo "$(said "$succeeded") succeeded, this skip run held back $(said "$held_back"), and the ci-ok of run $same_head_run, which does or did this head's work, ended success"
else
  echo "$(said "$succeeded") succeeded"
fi
