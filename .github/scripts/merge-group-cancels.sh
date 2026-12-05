#!/usr/bin/env bash
# merge-group-cancels is the decision half of the merge queue's two cancel acts, and performs
# neither: given the repository's ci.yaml merge-group runs and the facts of one act, it says which
# runs must be cancelled. The step that cancels (.github/scripts/cancel-started-act.sh) acts on
# its lines; this script makes no GitHub call, and reads every fact from its environment, so a
# test drives it from fixtures with no network. It has two modes, one per act.
#
# The started mode, RUN_ID and HEAD_BRANCH set, for the cancel step of ci.yaml's changes job, whose
# started act sets both from the runner's GITHUB_RUN_ID and GITHUB_REF_NAME. What there is
# to cancel: the queue builds a newer group for a pull request when it rebuilds after a change
# below it, and the older group then tests a tree that will not land while its ci.yaml
# merge-group run, which nothing cancels, runs to the end. That runner time is what the act takes
# back. A group that can no longer merge because the group below it failed is the queue's own to
# rebuild, and
# .github/ci-notes/ci.md#the-merge-queues-cancel-act-mains-queue-builds-each-group-on-top says so.
#
# The removal mode, REMOVED_REF set, for .github/workflows/merge-group-removed.yaml, which runs
# when a gh-readonly-queue branch is deleted. The queue keeps a group's branch at the group's head
# while the group is in the queue and deletes it when the group leaves, merged or removed (a
# failing check, a conflict, a person's dequeue). What there is to cancel: a removed group's
# ci.yaml run tests a tree that will not land, and nothing else ends it; and so does each
# replacement run a verdict of that run dispatched (.github/scripts/ci-ok-replace.sh, WK7), a
# workflow_dispatch run of ci.yaml on the group's branch that runs one work of the group again.
#
# Its inputs, from the step's env. The started mode:
#   RUN_ID       the asking run's databaseId.
#   HEAD_BRANCH  the asking run's head branch, a gh-readonly-queue name:
#                `gh-readonly-queue/<base>/pr-<pull request number>-<parent sha>`, which is where
#                the pull request this group tests is read from.
#   RUNS         a JSON array of this repository's ci.yaml merge-group runs, each
#                {"databaseId": <n>, "headBranch": "…", "status":
#                "queued|in_progress|completed", "createdAt": "<RFC3339>"}, in any order. Only
#                `completed` counts as completed: every other status GitHub gives a run (queued,
#                in_progress, waiting, requested, pending) is a run still holding or waiting for
#                runners. From:
#                  gh run list --repo "$GITHUB_REPOSITORY" --workflow ci.yaml --event merge_group \
#                    --json databaseId,headBranch,status,createdAt
# The removal mode:
#   REMOVED_REF  the deleted branch as the delete event names it, with no refs/heads/: a
#                gh-readonly-queue/<base>/pr-<n>-<parent sha> name. Set beside RUN_ID or
#                HEAD_BRANCH it is refused, naming both: the two modes are one or the other.
#   RUNS         as above, each run also carrying "headSha": "<sha>". From:
#                  gh run list --repo "$GITHUB_REPOSITORY" --workflow ci.yaml --event merge_group \
#                    --branch "$REMOVED_REF" --json databaseId,headBranch,headSha,status,createdAt
#   READ_FIRST, READ_SECOND
#                two outputs of `git ls-remote <remote> refs/heads/<REMOVED_REF> refs/heads/<base>`,
#                taken seconds apart: `<sha>\t<ref>` lines. Each must be set; an empty one is a read
#                that listed nothing.
#   MERGED       optional: the head SHAs of RUNS and DISPATCH_RUNS that <base> contains,
#                space-separated.
#   DISPATCH_RUNS
#                optional: a JSON array of ci.yaml's workflow_dispatch runs of REMOVED_REF, each
#                {"id": <n>, "head_branch": "…", "head_sha": "<sha>", "status": "…",
#                "created_at": "<RFC3339>", "display_title": "…", "actor": {"login": "…"}}, the
#                REST API's names, in any order (none when unset). From:
#                  gh api --paginate "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs?event=workflow_dispatch&branch=$REMOVED_REF&per_page=100"
#
# The started mode's act: it cancels every run of RUNS of the same pull request that has not
# completed and was created before this run (createdAt strictly earlier, the asking run excluded).
# The order is createdAt's, never the order the runs started in — a run created earlier can start
# later, and the newer group is still the one that will land. It cancels nothing at all when RUNS
# does not hold the asking run: GitHub's run list lags seconds behind a run that has just started,
# and this act runs in that run's first job, so the list it was given can hold a group of the same
# pull request created after this one while this one is still missing. Without this run's own
# createdAt no listed group can be shown to be the older one, and dating this run `now` would make
# a newer group — the group that will land — look older and cancel it. The cost is that one
# lagging start reclaims no runner, and only a later group of that pull request reclaims those
# older groups: its own start cancels every group of it created before itself.
#
# The removal mode's act: it judges only the runs of RUNS whose headBranch is REMOVED_REF, and
# cancels one only on a confirmed ref change: the run has not completed, its headSha is not in
# MERGED, and in both reads the branch is absent or names a commit other than that headSha. A
# merged group's run tested the tree that landed, and its ci-ok is what let the merge happen. A
# branch at the run's head in either read is a group the queue still holds, or holds again. A
# branch at another head in both reads is the group the queue built again under the same name:
# the old group's run is cancelled and the new head's run is kept. A read that lists no
# refs/heads/<base> read nothing a missing branch can be judged by, so the mode cancels nothing,
# prints `UNKNOWN: <READ_FIRST or READ_SECOND> listed no refs/heads/<base>` on stderr and exits 3.
#
# A run of DISPATCH_RUNS is judged only when it is a replacement run of one of those runs: its
# head_branch is REMOVED_REF, its actor is github-actions[bot], the account a verdict job's
# GITHUB_TOKEN dispatches as, its display_title parses as the title ci.yaml's run-name gives a
# replacement (`CI replacement: run <id>, work <work>, attempt <1 or 2>, head <sha>`), <id> is a
# run of RUNS whose headBranch is REMOVED_REF, and <sha>, its head_sha and that run's headSha are
# one commit. It is judged by the rule above, by its own status and head. Its actor, never its
# triggering_actor: a person's re-run of the bot's dispatch changes the triggering actor alone,
# and the re-run is still a replacement of the removed group. Every other dispatch run stays: an
# ordinary dispatch, a suite request whose title names its job and no replaced run, a title that
# names another run or another head, and a matching title, head and run whose actor is another
# account, a person who dispatched with a replacement's inputs among them.
#
# It prints one line per run to force-cancel on stdout, in the order the caller must act on
# them: `cancel <run id>`. The reasoning — which run, and why — goes to stderr, so the job log
# holds the decision beside the act: the runs of RUNS first, then those of DISPATCH_RUNS, each
# oldest first. It exits 0 whenever it could decide, 3 for the removal mode's UNKNOWN read, and 1
# on a bad input, which it names.
#
# Run from anywhere:
#   RUN_ID=... HEAD_BRANCH=... RUNS=... .github/scripts/merge-group-cancels.sh
#   REMOVED_REF=... RUNS=... READ_FIRST=... READ_SECOND=... [MERGED=...] [DISPATCH_RUNS=...] .github/scripts/merge-group-cancels.sh
#   REMOVED_REF=... .github/scripts/merge-group-cancels.sh base
#   REMOVED_REF=... READ_SECOND=... .github/scripts/merge-group-cancels.sh tip
# `base` prints REMOVED_REF's base branch and refuses a name that is no queue branch; `tip` prints
# the commit READ_SECOND names for that base branch, or nothing. The removal act needs both before
# its decision, and takes them from here, so the act and the decision read a branch name and a ref
# line one way.
# Its tests are in merge-group-cancels.test.sh, which ci.yaml's test job runs.
set -euo pipefail
shopt -s inherit_errexit

fail() {
  echo "::error::$1" >&2
  exit 1
}

queue_branch='^gh-readonly-queue/(.+)/pr-[0-9]+-[0-9a-f]{7,40}$'

# ref_tip <read> <ref>: the commit a `git ls-remote` read names for that ref, or nothing.
ref_tip() {
  local sha ref
  while IFS=$'\t' read -r sha ref; do
    if [ "$ref" = "$2" ]; then
      echo "$sha"
      return
    fi
  done <<<"$1"
}

# removed_base: REMOVED_REF's base branch; a name that is no queue branch is refused by name.
removed_base() {
  [[ ${REMOVED_REF:-} =~ $queue_branch ]] ||
    fail "REMOVED_REF is not a gh-readonly-queue/<base>/pr-<n>-<parent sha> branch: ${REMOVED_REF:-}"
  echo "${BASH_REMATCH[1]}"
}

# check_runs <fields> <true|false>: refuses a RUNS that is no JSON array of runs with those fields
# (a headSha too when the second argument is true), or that holds a createdAt that is no RFC3339
# UTC time.
check_runs() {
  local rfc3339='^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]+)?Z$' bad_times
  jq -e --argjson head "$2" 'type == "array" and all(.[];
    type == "object"
    and (.databaseId | type) == "number"
    and (.headBranch | type) == "string"
    and (($head | not) or (.headSha | type) == "string")
    and (.status | type) == "string"
    and (.createdAt | type) == "string")' <<<"$RUNS" >/dev/null 2>&1 ||
    fail "RUNS is not a JSON array of runs with $1: $RUNS"
  bad_times=$(jq -r --arg re "$rfc3339" \
    '[.[] | select((.createdAt | test($re)) | not) | "\(.databaseId) \(.createdAt)"] | join(", ")' <<<"$RUNS")
  [ -z "$bad_times" ] || fail "RUNS holds a createdAt that is no RFC3339 UTC time: $bad_times"
}

# emit <rows>: each `out` row's text on stdout and each `log` row's on stderr, in order.
emit() {
  local kind text
  while IFS=$'\t' read -r kind text; do
    case $kind in
      out) echo "$text" ;;
      log) echo "$text" >&2 ;;
    esac
  done <<<"$1"
}

# The started mode's program. One row per line, tab-separated: `out` and a token for stdout, or
# `log` and a line of the reasoning for stderr, both in the order the caller must act on them.
read -r -d '' started_program <<'JQ' || true
def parsed:
  [((. // "") | capture("^gh-readonly-queue/(?<base>.+)/pr-(?<pr>[0-9]+)-(?<parent>[0-9a-f]+)$"))][0];
def ts: sub("[.][0-9]+Z$"; "Z") | fromdateiso8601;

. as $runs
| ([$runs[] | select(.databaseId == $run_id)] | first) as $self
| ($head_branch | parsed) as $me
# Which groups of this pull request are older than this run is a question only this run's own
# createdAt answers, so a list that does not hold the asking run yet cancels nothing: the same
# lag can leave a group created after this run in the list, and standing this run at the time
# of the read would make that newer group — the one that will land — look older.
| (if $self == null then []
   else [$runs[]
         | select(.databaseId != $run_id and .status != "completed")
         | select((.headBranch | parsed) as $parsed | $parsed != null and $parsed.pr == $me.pr)
         | select((.createdAt | ts) < ($self.createdAt | ts))]
   end)
  | sort_by(.createdAt, .databaseId) as $older
| (if $self == null then
     ["log", "the run list does not hold the asking run \($run_id) yet, so no group of pull request \($me.pr) can be shown to be older than this one and none is cancelled: the next merge-group run of this pull request cancels them when it starts"]
   elif ($older | length) == 0 then
     ["log", "no group of pull request \($me.pr) created before this run (\($self.createdAt)) is still going"]
   else empty end),
  ($older[]
   | ["log", "run \(.databaseId) (\(.headBranch)) is a group of pull request \($me.pr) created at \(.createdAt), before this run's \($self.createdAt), and is \(.status), so it tests a tree that will not land: cancel it"],
     ["out", "cancel \(.databaseId)"])
| @tsv
JQ

# The removal mode's rows, in the same shape: the runs of the removed branch, oldest first, then
# its dispatch runs, oldest first. judge is the one rule for a run of the group, a merge-group run
# or a replacement run of one, by its status and its head.
read -r -d '' removal_program <<'JQ' || true
def at($tip): if $tip == "" then "gone" else "at \($tip)" end;
def judge($what; $id; $head):
  if .status == "completed" then
    ["log", "\($what) has completed: nothing to cancel"]
  elif any($merged[]; . == $head) then
    ["log", "\($what) tested \($head), which \($base) contains: the group merged, so its run tested the tree that landed and is not cancelled"]
  elif $head == $first or $head == $second then
    ["log", "\($what) tested \($head), and a read names the branch at that head (first read: \(at($first)), second: \(at($second))): the queue holds that group, so its run is not cancelled"]
  else
    ["log", "\($what) tested \($head) and is \(.status), and neither read names the branch at that head (first read: \(at($first)), second: \(at($second))): the queue removed that group, so its run tests a tree that will not land: cancel it"],
    ["out", "cancel \($id)"]
  end;

[.[] | select(.headBranch == $removed_ref)] | sort_by(.createdAt, .databaseId) as $runs
| (if ($runs | length) == 0 then
     ["log", "the run list holds no ci.yaml merge-group run of \($removed_ref), so nothing is cancelled"]
   else
     $runs[] | judge("run \(.databaseId) (\(.headBranch))"; .databaseId; .headSha)
   end),
  ([$dispatches[] | select(.head_branch == $removed_ref)] | sort_by(.created_at, .id) | .[]
   | "dispatch run \(.id) (\(.head_branch))" as $what
   | ([.display_title | capture("^CI replacement: run (?<run>[0-9]+), work (?<work>[a-z0-9_-]+), attempt (?<attempt>[12]), head (?<head>[0-9a-f]{40})$")][0]) as $title
   | ([$runs[] | select($title != null and (.databaseId | tostring) == $title.run)][0]) as $named
   | if $title == null then
       ["log", "\($what) is titled \(.display_title | tojson), which is no replacement title: it stays"]
     elif $named == null then
       ["log", "\($what) is titled as a replacement of run \($title.run), which is no merge-group run of \($removed_ref): it stays"]
     elif $title.head != .head_sha or .head_sha != $named.headSha then
       ["log", "\($what) is titled as a replacement of run \($title.run) at \($title.head), but its head is \(.head_sha) and that run's is \($named.headSha), not one commit: it stays"]
     elif .actor.login != "github-actions[bot]" then
       ["log", "\($what) is titled as a replacement of run \($title.run), but its actor is \(.actor.login), not github-actions[bot], which a verdict's dispatch runs as: it stays"]
     else
       judge("replacement run \(.id) of run \($title.run) (\(.head_branch), work \($title.work), attempt \($title.attempt))"; .id; .head_sha)
     end)
| @tsv
JQ

# started: the started mode, RUN_ID and HEAD_BRANCH set.
started() {
  local input rows
  for input in RUN_ID HEAD_BRANCH RUNS; do
    [ -n "${!input:-}" ] || fail "merge-group-cancels.sh needs $input in its environment"
  done
  [[ $RUN_ID =~ ^[0-9]+$ ]] || fail "RUN_ID is not a run id: $RUN_ID"
  [[ $HEAD_BRANCH =~ $queue_branch ]] ||
    fail "HEAD_BRANCH is not a gh-readonly-queue/<base>/pr-<n>-<parent sha> branch: $HEAD_BRANCH"
  check_runs 'databaseId, headBranch, status and createdAt' false
  rows=$(jq -r --argjson run_id "$RUN_ID" --arg head_branch "$HEAD_BRANCH" "$started_program" <<<"$RUNS")
  emit "$rows"
}

# removal: the removal mode, REMOVED_REF set.
removal() {
  local input base sha read_name rows dispatches
  local -a merged=()
  for input in RUN_ID HEAD_BRANCH; do
    [ -z "${!input:-}" ] ||
      fail "REMOVED_REF and $input are both set: REMOVED_REF selects the removal mode, which takes no $input"
  done
  [ -n "${RUNS:-}" ] || fail "merge-group-cancels.sh needs RUNS in its environment"
  for input in READ_FIRST READ_SECOND; do
    [ -n "${!input+set}" ] || fail "merge-group-cancels.sh needs $input in its environment"
  done
  base=$(removed_base)
  read -ra merged <<<"${MERGED:-}"
  for sha in "${merged[@]}"; do
    [[ $sha =~ ^[0-9a-f]{40}$ ]] || fail "MERGED holds something that is no commit sha: $sha"
  done
  check_runs 'databaseId, headBranch, headSha, status and createdAt' true
  dispatches=${DISPATCH_RUNS:-[]}
  jq -e 'type == "array" and all(.[];
    type == "object"
    and (.id | type) == "number"
    and (.head_branch | type) == "string"
    and (.head_sha | type) == "string"
    and (.status | type) == "string"
    and (.created_at | type) == "string"
    and (.display_title | type) == "string"
    and (.actor.login | type) == "string")' <<<"$dispatches" >/dev/null 2>&1 ||
    fail "DISPATCH_RUNS is not a JSON array of runs with id, head_branch, head_sha, status, created_at, display_title and actor.login: $dispatches"
  # A read that lists no base branch read nothing: a branch missing from it is not shown gone.
  for read_name in READ_FIRST READ_SECOND; do
    if [ -z "$(ref_tip "${!read_name}" "refs/heads/$base")" ]; then
      echo "UNKNOWN: $read_name listed no refs/heads/$base, so it read nothing a missing branch can be judged by, and nothing is cancelled" >&2
      exit 3
    fi
  done
  rows=$(jq -r --arg removed_ref "$REMOVED_REF" --arg base "$base" \
    --arg first "$(ref_tip "$READ_FIRST" "refs/heads/$REMOVED_REF")" \
    --arg second "$(ref_tip "$READ_SECOND" "refs/heads/$REMOVED_REF")" \
    --argjson merged "$(jq -nc '$ARGS.positional' --args "${merged[@]}")" \
    --argjson dispatches "$dispatches" "$removal_program" <<<"$RUNS")
  emit "$rows"
}

# The one place the mode is decided.
case ${1:-} in
  base) removed_base ;;
  tip)
    base=$(removed_base)
    ref_tip "${READ_SECOND:-}" "refs/heads/$base"
    ;;
  '')
    if [ -n "${REMOVED_REF:-}" ]; then
      removal
    else
      started
    fi
    ;;
  *) fail "merge-group-cancels.sh takes no argument but base or tip: $1" ;;
esac
