#!/usr/bin/env bash






set -euo pipefail
shopt -s inherit_errexit

fail() {
  echo "::error::$1" >&2
  exit 1
}

queue_branch='^gh-readonly-queue/(.+)/pr-[0-9]+-[0-9a-f]{7,64}$'

ref_tip() {
  local sha ref
  while IFS=$'\t' read -r sha ref; do
    if [ "$ref" = "$2" ]; then
      echo "$sha"
      return
    fi
  done <<<"$1"
}

removed_base() {
  [[ ${REMOVED_REF:-} =~ $queue_branch ]] ||
    fail "REMOVED_REF is not a gh-readonly-queue/<base>/pr-<n>-<parent sha> branch: ${REMOVED_REF:-}"
  echo "${BASH_REMATCH[1]}"
}

check_runs() {
  local rfc3339='^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]+)?Z$' bad_times bad_events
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
  bad_events=$(jq -r '[.[] | select(.event != null and (.event | type) != "string") | "\(.databaseId)"] | join(", ")' <<<"$RUNS")
  [ -z "$bad_events" ] || fail "RUNS holds a run whose event is no string: $bad_events"
}

emit() {
  local kind text
  while IFS=$'\t' read -r kind text; do
    case $kind in
      out) echo "$text" ;;
      log) echo "$text" >&2 ;;
    esac
  done <<<"$1"
}

read -r -d '' runs_program <<'JQ' || true
def merge_group: (.event // "merge_group") == "merge_group";
# `\z` and not `$`, which jq also matches before a newline that ends the title.
def replacement_title:
  [(.displayTitle // "") | capture("^CI replacement: run (?<run>[0-9]+), work (?<work>[a-z0-9_-]+), attempt (?<attempt>[12]), head (?<head>[0-9a-f]{40}|[0-9a-f]{64})\\z")][0];
# kept_why($runs): null for a run the act judges, a merge-group run or a replacement of one, and
# for any other run of $runs why it is kept.
def kept_why($runs):
  . as $run
  | replacement_title as $title
  | if merge_group then null
    elif .event != "workflow_dispatch" then
      "is a \(.event) run, neither a merge-group run nor a replacement of one"
    elif .actor != "github-actions[bot]" then
      "is a workflow_dispatch run by \(.actor // "no account"), not by github-actions[bot], so it is no replacement"
    elif $title == null then
      "is a workflow_dispatch run whose title is no replacement title: \(.displayTitle)"
    elif $title.head != .headSha then
      "is a workflow_dispatch run whose title names head \($title.head), not its own head \(.headSha)"
    elif (any($runs[]; merge_group and .databaseId == ($title.run | tonumber)
                       and .headBranch == $run.headBranch and .headSha == $run.headSha) | not) then
      "is a workflow_dispatch run whose title names run \($title.run), which is no merge-group run of the list on \(.headBranch) at \(.headSha)"
    else null end;
# who: a judged run as a line names it, a replacement with the run it replaces.
def who:
  "run \(.databaseId) (\(.headBranch))"
  + (if merge_group then "" else ", a replacement of run \(replacement_title.run)," end);
JQ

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
         | select(kept_why($runs) == null)
         | select(.databaseId != $run_id and .status != "completed")
         | select((.headBranch | parsed) as $parsed | $parsed != null and $parsed.pr == $me.pr)
         | select((.createdAt | ts) < ($self.createdAt | ts))]
   end)
  | sort_by(.createdAt, .databaseId) as $older
| ($runs[] | kept_why($runs) as $why | select($why != null)
   | ["log", "run \(.databaseId) (\(.headBranch)) \($why): it is kept"]),
  (if $self == null then
     ["log", "the run list does not hold the asking run \($run_id) yet, so no group of pull request \($me.pr) can be shown to be older than this one and none is cancelled: the next merge-group run of this pull request cancels them when it starts"]
   elif ($older | length) == 0 then
     ["log", "no group of pull request \($me.pr) created before this run (\($self.createdAt)) is still going"]
   else empty end),
  ($older[]
   | ["log", "\(who) is a group of pull request \($me.pr) created at \(.createdAt), before this run's \($self.createdAt), and is \(.status), so it tests a tree that will not land: cancel it"],
     ["out", "cancel \(.databaseId)"])
| @tsv
JQ

read -r -d '' removal_program <<'JQ' || true
def at($tip): if $tip == "" then "gone" else "at \($tip)" end;

. as $all
| [$all[] | select(.headBranch == $removed_ref)] | sort_by(.createdAt, .databaseId) as $runs
| if ($runs | length) == 0 then
    ["log", "the run list holds no ci.yaml merge-group run of \($removed_ref), so nothing is cancelled"]
  else
    $runs[]
    | .headSha as $head
    | kept_why($all) as $why
    | if $why != null then
        ["log", "run \(.databaseId) (\(.headBranch)) \($why): it is kept"]
      elif .status == "completed" then
        ["log", "\(who) has completed: nothing to cancel"]
      elif $removed_head != "" and $head != $removed_head then
        ["log", "\(who) tested \($head), another head of the branch than the removed group's \($removed_head): it is another group's run, so it is not cancelled"]
      elif any($merged[]; . == $head) then
        ["log", "\(who) tested \($head), which \($base) contains: the group merged, so its run tested the tree that landed and is not cancelled"]
      elif $head == $first or $head == $second then
        ["log", "\(who) tested \($head), and a read names the branch at that head (first read: \(at($first)), second: \(at($second))): the queue holds that group, so its run is not cancelled"]
      else
        ["log", "\(who) tested \($head) and is \(.status), and neither read names the branch at that head (first read: \(at($first)), second: \(at($second))): the queue removed that group, so its run tests a tree that will not land: cancel it"],
        ["out", "cancel \(.databaseId)"]
      end
  end
| @tsv
JQ

started() {
  local input rows
  for input in RUN_ID HEAD_BRANCH RUNS; do
    [ -n "${!input:-}" ] || fail "merge-group-cancels.sh needs $input in its environment"
  done
  [[ $RUN_ID =~ ^[0-9]+$ ]] || fail "RUN_ID is not a run id: $RUN_ID"
  [[ $HEAD_BRANCH =~ $queue_branch ]] ||
    fail "HEAD_BRANCH is not a gh-readonly-queue/<base>/pr-<n>-<parent sha> branch: $HEAD_BRANCH"
  check_runs 'databaseId, headBranch, status and createdAt' false
  rows=$(jq -r --argjson run_id "$RUN_ID" --arg head_branch "$HEAD_BRANCH" \
    "$runs_program"$'\n'"$started_program" <<<"$RUNS")
  emit "$rows"
}

removal() {
  local input base sha read_name rows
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
    [[ $sha =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || fail "MERGED holds something that is no commit sha: $sha"
  done
  [[ -z ${REMOVED_HEAD:-} || $REMOVED_HEAD =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] ||
    fail "REMOVED_HEAD is not a commit sha: $REMOVED_HEAD"
  check_runs 'databaseId, headBranch, headSha, status and createdAt' true
  case ${REASON:-} in
    merged)
      echo "REASON is merged: the group of $REMOVED_REF landed, so its runs tested the tree that landed, no read is judged and nothing is cancelled" >&2
      return
      ;;
    '' | dequeued | invalidated) ;;
    *) echo "REASON is $REASON, none of merged, dequeued and invalidated: the runs of $REMOVED_REF are judged by the keep rules alone" >&2 ;;
  esac
  for read_name in READ_FIRST READ_SECOND; do
    if [ -z "$(ref_tip "${!read_name}" "refs/heads/$base")" ]; then
      echo "UNKNOWN: $read_name listed no refs/heads/$base, so it read nothing a missing branch can be judged by, and nothing is cancelled" >&2
      exit 3
    fi
  done
  rows=$(jq -r --arg removed_ref "$REMOVED_REF" --arg base "$base" \
    --arg first "$(ref_tip "$READ_FIRST" "refs/heads/$REMOVED_REF")" \
    --arg second "$(ref_tip "$READ_SECOND" "refs/heads/$REMOVED_REF")" \
    --arg removed_head "${REMOVED_HEAD:-}" \
    --argjson merged "$(jq -nc '$ARGS.positional' --args "${merged[@]}")" \
    "$runs_program"$'\n'"$removal_program" <<<"$RUNS")
  emit "$rows"
}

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
