#!/usr/bin/env bash





















set -euo pipefail
shopt -s inherit_errexit

fail() {
  echo "::error::$1" >&2
  exit 1
}

for input in HEAD_SHA RUNS CI_OK HEAD_TREE BASE_SHA HEAD_HISTORY_FILE TREE_RUNS_FILE HEAD_PULLS_FILE TRAIN_RUN_FILE TRAIN_HISTORY_LIMIT; do
  if [ -z "${!input:-}" ]; then
    fail "main-bypass-check.sh needs $input in its environment"
  fi
done
[[ $TRAIN_HISTORY_LIMIT =~ ^[1-9][0-9]*$ ]] || fail "TRAIN_HISTORY_LIMIT is no positive number of commits: $TRAIN_HISTORY_LIMIT"
HEAD_MESSAGE=${HEAD_MESSAGE:-}

[[ $HEAD_SHA =~ ^[0-9a-f]{7,40}$ ]] || fail "HEAD_SHA is no commit sha: $HEAD_SHA"
[[ $HEAD_TREE =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || fail "HEAD_TREE is no whole tree id: $HEAD_TREE"
[[ $BASE_SHA =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || fail "BASE_SHA is no whole commit sha: $BASE_SHA"

for input in RUNS CI_OK; do
  jq -e 'type == "array" and all(.[]; type == "object")' <<<"${!input}" >/dev/null 2>&1 ||
    fail "$input is not a JSON array of what was read at the push's head: ${!input}"
done
jq -se 'length == 1 and (.[0] | type == "array" and all(.[]; type == "object"))' "$TREE_RUNS_FILE" >/dev/null 2>&1 ||
  fail "TREE_RUNS_FILE does not contain one JSON array of runs"
jq -se 'length == 1 and (.[0] | type == "array" and all(.[]; type == "object"
  and ((.mergeBot // []) | type == "array" and all(.[]; type == "object"))
  and ((.headParents // []) | type == "array" and all(.[]; type == "string"))))' "$HEAD_PULLS_FILE" >/dev/null 2>&1 ||
  fail "HEAD_PULLS_FILE does not contain one JSON array of pull requests"
jq -se --arg sha "$HEAD_SHA" --arg tree "$HEAD_TREE" '
  length == 1 and (.[0] | type == "array" and length > 0
  and all(.[]; type == "object" and (.sha | type) == "string" and (.tree | type) == "string")
  and .[0].sha == $sha and .[0].tree == $tree)' "$HEAD_HISTORY_FILE" >/dev/null 2>&1 ||
  fail "HEAD_HISTORY_FILE does not contain one JSON array of HEAD_SHA, with HEAD_TREE, and the commits under it"
jq -se 'length == 1 and (.[0] == null or (.[0] | type == "object"
  and ((.id | type) == "number" or (.id | type) == "string")
  and all(.path, .event, .headBranch, .headSha, .conclusion, .triggeringActor; type == "string" or type == "null")
  and ((.ciOk // []) | type == "array" and all(.[]; type == "object"
    and (.name | type) == "string" and (.conclusion | type == "string" or type == "null")))
  and ((.history // []) | type == "array" and all(.[]; type == "object"
    and (.sha | type) == "string" and (.parents | type) == "array" and all(.parents[]; type == "string")))))' \
  "$TRAIN_RUN_FILE" >/dev/null 2>&1 ||
  fail "TRAIN_RUN_FILE does not contain null or one run with its ci-ok check runs and its head's history of commits and their parents"

trailers=$(GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null git -C / interpret-trailers --parse --no-divider <<<"$HEAD_MESSAGE")

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
routes='{}'
while IFS=$'\t' read -r branch account; do
  [ -n "$branch" ] || continue
  route=$(GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF="refs/heads/$branch" GITHUB_TRIGGERING_ACTOR="$account" \
    CI_JOB='' TWO_BUILDS_PREVIOUS='' "$script_dir/ci-route.sh" 2>/dev/null) || route=''
  routes=$(jq -c --arg key "$branch $account" --arg route "$route" '. + {($key): $route}' <<<"$routes")
done < <(jq -rn --slurpfile tree "$TREE_RUNS_FILE" --slurpfile train "$TRAIN_RUN_FILE" '
  [$tree[0][], ($train[0] // empty)][]
  | select(.event == "workflow_dispatch" and ((.headBranch // "") | startswith("force-march/")))
  | .headBranch as $branch
  | [((.attempts // [])[] | .actor), .triggeringActor] | unique[]
  | [$branch, (. // "")] | @tsv')

work_jobs='{}'
while IFS= read -r class; do
  [ -n "$class" ] || continue
  route=$(GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/main-bypass-check GITHUB_TRIGGERING_ACTOR='' \
    CI_JOB="$class" TWO_BUILDS_PREVIOUS='' "$script_dir/ci-route.sh" 2>/dev/null) || route=''
  work_jobs=$(jq -c --arg class "$class" --arg route "$route" '. + {($class): ($route == "named")}' <<<"$work_jobs")
done < <(jq -rn --slurpfile tree "$TREE_RUNS_FILE" --slurpfile train "$TRAIN_RUN_FILE" '
  [$tree[0][], ($train[0] // empty)][] | (.latestJobs // [])[] | .name // "" | sub(" \\(.*\\)$"; "")' | sort -u)

read -r -d '' program <<'JQ' || true
def markers: ["[skip ci]", "[ci skip]", "[no ci]", "[skip actions]", "[actions skip]"];

# The skip marker this message carries, or null: one of GitHub's five bracket markers anywhere in
# it, or the skip-checks trailer. The trailer is that line and only that line when it is the
# message's last non-empty one and it ends the message's last block of non-empty lines, every
# line of which is a trailer, with an empty line before the block (the header says why, and
# quotes GitHub's rule). A block that starts at the first line is the subject's own and is no
# trailer section, and neither is one whose own first line is a folded continuation: the line
# such a first line would continue is above the empty line and no part of the block, which is
# how git reads it too. Trailing blanks and a carriage return, which a message from a Windows
# client can carry, are not part of a line.
def trailer_line: test("^[A-Za-z0-9-]+:") or test("^[ \t]");
def skip_trailer:
  (split("\n") | map(sub("[[:space:]]+$"; ""))) as $lines
  | ([$lines | to_entries[] | select(.value != "") | .key] | last) as $last
  # The block's first line: the one after the last empty line above the last non-empty one.
  | ((([$lines[0:($last // 0)] | to_entries[] | select(.value == "") | .key] | last) // -1) + 1) as $start
  | if $last == null or $last == 0 or $start == 0 then null
    elif ($lines[$start:($last + 1)] | all(trailer_line) | not) then null
    elif ($lines[$start] | test("^[ \t]")) then null
    elif $lines[$last] == "skip-checks:true" or $lines[$last] == "skip-checks: true" then $lines[$last]
    else null
    end;
def skip_marker:
  . as $message
  | [markers[] | . as $marker | select($message | contains($marker))]
    + [$message | skip_trailer | select(. != null)]
  | first;

# A payload that carried no message leaves nothing to quote, and the reasoning says so rather
# than printing an empty pair of brackets.
def subject:
  (split("\n") | first // "")
  | if . == "" then "no commit message in the push payload" else . end;

def runs_said($heads):
  if ($heads | length) == 0 then
    "it is the head of no ci.yaml merge-group run"
  else
    "it is the head of \($heads | length) ci.yaml merge-group run(s) (\($heads
      | map("\(.workflowName // "no workflow name") \(.conclusion // "not finished")")
      | join(", ")))"
  end;

def checks_said($checks):
  if ($checks | length) == 0 then
    "it carries no ci-ok check run"
  else
    "its \($checks | length) ci-ok check run(s) concluded \($checks
      | map(.conclusion // "not finished") | join(", "))"
  end;

# Whether ci-route.sh routes a dispatch of the branch, started by the account, as the train.
def train_route($branch; $account): $routes["\($branch) \($account // "")"] == "group";

# Whether a job of a run's latest attempt is a test job: ci-route.sh lets a dispatch name its class.
def work_job($name): $work_jobs[($name // "") | sub(" \\(.*\\)$"; "")] == true;

# Part 4 of B, and part 17 of D for a dispatch: why the run's attempts, the first first, and the
# test jobs of its latest attempt do not show a train run whose ci-ok judged every test job — the
# first attempt ci-route.sh does not route as the train for its account, or, for a run of more
# than one attempt, a test job of the latest attempt that did not succeed — or null when they show
# one. The test jobs are the jobs whose class ci-route.sh lets a dispatch name (its WORK_JOBS);
# $jobs, the latest attempt's jobs, is null when the workflow read none.
def attempts_miss($branch; $attempts; $jobs):
  ([range(0; $attempts | length) | select(train_route($branch; $attempts[.].actor) | not)] | first) as $other
  | [($jobs // [])[] | select(work_job(.name))] as $tests
  | [$tests[] | select(.conclusion != "success")] as $unpassed
  | if ($attempts | length) == 0 then "has no attempts read, and so no account that started them"
    elif $other != null then
      "has attempt \($other + 1) of \($attempts | length) started by \($attempts[$other].actor // "no one"), for whom ci-route.sh does not route it as the train"
    elif ($attempts | length) == 1 then null
    elif $tests == [] then
      "has \($attempts | length) attempts, and no test job of its latest attempt was read"
    elif ($unpassed | length) > 0 then
      "has \($attempts | length) attempts, and of its latest attempt's test jobs \($unpassed | map("\(.name) concluded \(.conclusion // "nothing yet")") | join(", "))"
    else null
    end;

# Part 7 of B, and part 17 of D for a dispatch: why the run's inputs select less than the group
# population, or null when they select it all. $in is null when the run's event-fields artifact
# could not be read.
def inputs_miss($in):
  if $in == null then "has no inputs to read, since its event-fields artifact could not be read"
  elif ($in["job"] // "") != "" then
    "was dispatched with job \($in["job"]), which runs one job alone"
  elif ($in["two-builds-previous"] // "") != "" then
    "was dispatched with two-builds-previous \($in["two-builds-previous"]), which runs the release comparison alone"
  elif (($in["formal-models-deep"] // false) | tostring) != "false" then
    "was dispatched with formal-models-deep \($in["formal-models-deep"]), which runs formal-models alone"
  else null
  end;

# Rule B of the header, for one run of TREE_RUNS: why the run does not count — the first part it
# misses, in the header's order — or null when it meets them all. The decision and the reasoning
# both read this one definition. $main is HEAD_HISTORY, $before BASE_SHA; K, the number of the
# group's merges, is the place of the run's migration-base in its head's first-parent history.
def group_run_miss($tree; $before; $main):
  (.inputs // null) as $in
  | attempts_miss(.headBranch; .attempts // []; .latestJobs) as $attempts_miss
  | (.history // []) as $group
  | (($in // {})["migration-base"] // "") as $base
  | ([range(0; $group | length) | select($group[.].sha == $base)] | first) as $k
  | [(.ciOk // [])[] | select(.name == "ci-ok (dispatch)")] as $ci_ok
  | if .treeId != $tree then "names tree \(.treeId // "none"), not this one"
    elif .event != "workflow_dispatch" then "is a \(.event // "no") run, not a dispatch"
    elif ((.headBranch // "") | startswith("force-march/") | not) then "is on no merge-train group branch"
    elif $attempts_miss != null then $attempts_miss
    elif .conclusion != "success" then "concluded \(.conclusion // "nothing yet")"
    elif ($ci_ok | length) == 0 then "carries no ci-ok (dispatch) of its own"
    elif ($ci_ok | any(.conclusion == "success") | not) then
      "has ci-ok (dispatch) concluded \($ci_ok | map(.conclusion // "not finished") | join(", "))"
    elif inputs_miss($in) != null then inputs_miss($in)
    elif $base == "" then "was dispatched with no migration-base, the commit its group was built on"
    elif ($k // 0) < 1 then
      "names migration-base \($base), which its head's first-parent history does not hold below the head"
    elif ($main | length) <= $k
      or ($main[0:$k] | map(.tree)) != ($group[0:$k] | map(.tree))
      or $main[$k].tree != $group[$k].tree then
      "is a group of \($k) merge(s) over \($base), and main's last \($k) commit(s) and the one under them do not name the trees of those merges and of \($base) in order"
    elif (any($main[1:($k + 1)][]; .sha == $before) | not) then
      "is a group of \($k) merge(s) over \($base) whose landing this push did not continue: it moved main from \($before)"
    else null
    end;

def run_said($tree; $before; $main):
  "run \(.id) on \(.headBranch // "no branch") \(group_run_miss($tree; $before; $main)
    // "passed with its ci-ok, and this push continues its landing of the merges over \(.inputs["migration-base"])")";

def tree_said($tree; $before; $main; $tree_runs):
  if ($tree_runs | length) == 0 then
    "no ci.yaml run was read for its tree \($tree)"
  else
    "for its tree \($tree), \($tree_runs | length) ci.yaml run(s) were read: \($tree_runs
      | map(run_said($tree; $before; $main)) | join("; "))"
  end;

# The GitHub App main's ruleset requires the merge-bot check from: the merge bot's.
def merge_bot_app: 5341240;

def bot_runs_said($runs):
  $runs | sort_by(.id) | map("\(.conclusion // "not finished") from app \(.appId // "none")") | join(", ");

# Rule C of the header, for one pull request of HEAD_PULLS: why it is not the merge bot's landing
# of this head — the first part it misses, in the header's order — or null when it meets them all.
# The decision and the reasoning both read this one definition. $main is HEAD_HISTORY, $before
# BASE_SHA.
def pull_miss($sha; $before; $main):
  [(.mergeBot // [])[] | select(.name == "merge-bot")] as $bot
  | ([$bot[] | select(.appId == merge_bot_app)] | sort_by(.id) | last) as $latest
  | if .mergedAt == null then "is not merged"
    elif .mergeCommitSha != $sha then "was merged at \(.mergeCommitSha // "no commit GitHub names"), not at it"
    elif ($bot | length) == 0 then "carries no merge-bot check run at its head \(.headSha)"
    elif $latest == null then
      "has \($bot | length) merge-bot check run(s) at its head \(.headSha), \(bot_runs_said($bot)): none from app \(merge_bot_app)"
    elif $latest.conclusion != "success" then
      "has \($bot | length) merge-bot check run(s) at its head \(.headSha), \(bot_runs_said($bot)): the latest from app \(merge_bot_app) concluded \($latest.conclusion // "not finished")"
    elif (any($main[1:][]; .sha == $before) | not) then
      "was merged at it, but this push did not move main forward to it: it moved main from \($before), which the head's first-parent history does not hold below it"
    else null
    end;

def pull_said($sha; $before; $main):
  "pull request #\(.number) \(pull_miss($sha; $before; $main)
    // "was merged at it, the latest merge-bot check run from app \(merge_bot_app) at its head \(.headSha) concluded success, and this push moved main to it from \($before)")";

# Nothing for a head GitHub associates with no pull request: a direct push's reasoning names its
# runs and its tree alone.
def pulls_said($sha; $before; $main; $pulls):
  if ($pulls | length) == 0 then ""
  else
    "; \($pulls | length) pull request(s) were read for it: \($pulls
      | map(pull_said($sha; $before; $main)) | join("; "))"
  end;

# Rule D of the header. The message's train trailers, from the lines git parsed: each {key,
# value} whose key is Train-Run or Train-Member in any letter case.
def train_claim:
  [split("\n")[] | capture("^(?<key>[^:]*):[ ]?(?<value>.*)$")]
  | {runs: map(select(.key | ascii_downcase == "train-run")),
     members: map(select(.key | ascii_downcase == "train-member"))};

# The run id the claim's one Train-Run trailer names, or null when there is not one written
# `Train-Run: <digits>`.
def train_run_id($claim):
  if ($claim.runs | length) == 1 and $claim.runs[0].key == "Train-Run"
    and ($claim.runs[0].value | test("^[0-9]+$")) then $claim.runs[0].value
  else null
  end;

# The member the claim's one Train-Member trailer names, {number, sha}, or null when there is not
# one written `Train-Member: #<digits> <40 lower-case hex digits>`.
def train_member($claim):
  if ($claim.members | length) == 1 and $claim.members[0].key == "Train-Member" then
    (($claim.members[0].value | capture("^#(?<number>[0-9]+) (?<sha>[0-9a-f]{40})$")) // null)
  else null
  end;

# Whether a run took ci.yaml's group route: the train's dispatch, or the merge bot's staging push.
def group_route($run):
  ($run.event == "workflow_dispatch" and (($run.headBranch // "") | startswith("force-march/"))
    and train_route($run.headBranch; $run.triggeringActor))
  or ($run.event == "push" and (($run.headBranch // "") | startswith("automation/merge-bot/")));

# The place, in a run's head's first-parent history, of the first commit main's history holds, or
# null when it holds none of them.
def train_base($history; $main):
  ($main | map({key: .sha, value: true}) | from_entries) as $on_main
  | [range(0; $history | length) | select($on_main[$history[.].sha] // false)] | first;

# Whether a pull request of HEAD_PULLS is the member's, for part 15: GitHub merged it at the head,
# from the member head, or from a pin over it: a commit whose parents are the member head and then
# a commit of main's first-parent history read from the push's head ($main), main's tip as the
# lander made it. A later head of the pull request, whose only parent is the member head, and a
# pin over a commit main never held, are no member's.
def member_merged($member; $sha; $main):
  (.number | tostring) == $member.number and .mergedAt != null and .mergeCommitSha == $sha
  and (.headSha == $member.sha
    or ((.headParents // []) as $parents | ($parents | length) == 2 and $parents[0] == $member.sha
      and any($main[]; .sha == $parents[1])));

# How GitHub merged the member's pull request, for the reasoning: from its head, or from a pin.
def merged_from($member; $sha; $main; $pulls):
  first($pulls[] | select(member_merged($member; $sha; $main))) as $pull
  | if $pull.headSha == $member.sha then "from head \($member.sha)"
    else "from pin \($pull.headSha) over head \($member.sha)"
    end;

# Rule D of the header: why the head is no squash of a member a passing run merged — the first
# part it misses, in the header's order — or null when it meets them all. A run head GitHub no
# longer serves is named before part 19, since the workflow then reads neither its ci-ok nor its
# history. The decision and the reasoning both read this one definition. $claim is the message's
# train_claim, $run TRAIN_RUN, $sha HEAD_SHA, $before BASE_SHA, $main HEAD_HISTORY and $pulls
# HEAD_PULLS.
def train_miss($claim; $run; $sha; $before; $main; $pulls):
  train_run_id($claim) as $id
  | train_member($claim) as $member
  | ($run.history // []) as $history
  | train_base($history; $main) as $k
  | "run \($id) on \($run.headBranch // "no branch")" as $named
  | (if $run.event == "push" then "ci-ok" else "ci-ok (dispatch)" end) as $ci_ok_name
  | [($run.ciOk // [])[] | select(.name == $ci_ok_name)] as $ci_ok
  | if ($claim.runs | length) != 1 then "carries \($claim.runs | length) Train-Run trailer(s), not one"
    elif ($claim.members | length) != 1 then
      "carries \($claim.members | length) Train-Member trailer(s), not one"
    elif $id == null then
      "carries the trailer \"\($claim.runs[0].key): \($claim.runs[0].value)\", which is not written Train-Run: <run id>"
    elif $member == null then
      "carries the trailer \"\($claim.members[0].key): \($claim.members[0].value)\", which is not written Train-Member: #<pull request> <member head sha>"
    elif ($pulls | any(member_merged($member; $sha; $main)) | not) then
      "names member #\($member.number) \($member.sha), which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: \([$pulls[] | select(.mergedAt != null and .mergeCommitSha == $sha) | "#\(.number) from \(.headSha)"] | if length == 0 then "none" else join(", ") end))"
    elif $run == null then "names run \($id), which GitHub does not serve"
    elif ($run.id | tostring) != $id then "names run \($id), and the run read is \($run.id)"
    elif $run.path != ".github/workflows/ci.yaml" then
      "names run \($id), a run of \($run.path // "no workflow"), not of .github/workflows/ci.yaml"
    elif (group_route($run) | not) then
      "names run \($id), a \($run.event // "no") run on \($run.headBranch // "no branch") started by \($run.triggeringActor // "no one"), which is neither a dispatch of a force-march/ branch that ci-route.sh routes as the train for that account nor a push of an automation/merge-bot/ branch"
    elif $run.event == "workflow_dispatch" and attempts_miss($run.headBranch; $run.attempts // []; $run.latestJobs) != null then
      "names \($named), which \(attempts_miss($run.headBranch; $run.attempts // []; $run.latestJobs))"
    elif $run.event == "workflow_dispatch" and inputs_miss($run.inputs) != null then
      "names \($named), which \(inputs_miss($run.inputs))"
    elif $run.conclusion != "success" then "names \($named), which concluded \($run.conclusion // "nothing yet")"
    elif ($history | length) == 0 then
      "names \($named), whose head \($run.headSha // "none") has no history GitHub still serves"
    elif ($ci_ok | length) == 0 then "names \($named), which carries no \($ci_ok_name) of its own"
    elif ($ci_ok | any(.conclusion == "success") | not) then
      "names \($named), whose \($ci_ok_name) concluded \($ci_ok | map(.conclusion // "not finished") | join(", "))"
    elif $k == null and ($history | length) >= $limit then
      "names \($named), whose head's first-parent history, read to its limit of \($limit) commits, holds none of the \($main | length) read from this push's head"
    elif $k == null then
      "names \($named), whose head's first-parent history, \($history | length) commit(s) read, holds none of the \($main | length) read from this push's head"
    elif (any($history[0:$k][]; any(.parents[1:][]; . == $member.sha)) | not) then
      "names \($named) and member #\($member.number) \($member.sha), which no merge in that run's head's first-parent history above \($history[$k].sha), its first commit on main, has as a parent other than its first"
    elif (any($main[1:][]; .sha == $before) | not) then
      "names \($named) and member #\($member.number) \($member.sha), which that run merged, but this push did not move main forward to it: it moved main from \($before), which the head's first-parent history does not hold below it"
    else null
    end;

# What the run and member a train squash's trailers name came to, for a message that carries any
# Train-Run or Train-Member trailer; nothing for a message with none.
def train_said($claim; $run; $sha; $before; $main; $pulls):
  if ($claim.runs | length) + ($claim.members | length) == 0 then ""
  else
    "; its message \(train_miss($claim; $run; $sha; $before; $main; $pulls)
      // "names pull request #\(train_member($claim).number), which GitHub merged at it \(merged_from(train_member($claim); $sha; $main; $pulls)), and run \($run.id) on \($run.headBranch), which concluded success and merged that head above \($run.history[train_base($run.history; $main)].sha), its first commit on main, and this push moved main to it from \($before)")"
  end;

($main_file[0]) as $main
| ($tree_runs_file[0]) as $tree_runs
| ($pulls_file[0]) as $pulls
| ($train_file[0]) as $train_run
| ($trailers | train_claim) as $claim
| ($message | skip_marker) as $marker
| [$runs[] | select(.headSha == $sha)] as $heads
| (($heads | length) > 0 and ($ci_ok | any(.conclusion == "success"))) as $queue_tested
| ($tree_runs | any(group_run_miss($tree; $before; $main) == null)) as $group_tested
| ($pulls | any(pull_miss($sha; $before; $main) == null)) as $bot_landed
| (train_miss($claim; $train_run; $sha; $before; $main; $pulls) == null) as $train_landed
| "commit \($sha) (\($message | subject)): \(runs_said($heads)) and \(checks_said($ci_ok)); \(tree_said($tree; $before; $main; $tree_runs))\(pulls_said($sha; $before; $main; $pulls))\(train_said($claim; $train_run; $sha; $before; $main; $pulls))" as $read
| if $marker != null then
    ["log", "commit \($sha) (\($message | subject)) carries the skip marker \($marker), so no run was ever expected for it: passed over"],
    ["log", "this push's head carries a skip marker, so no run is started"]
  elif $queue_tested then
    ["log", "\($read): tested"],
    ["log", "this push's head was tested on the merge queue: no run is started"]
  elif $group_tested then
    ["log", "\($read): tested"],
    ["log", "this push's head ends the landing of a merge-train group whose run passed: no run is started"]
  elif $bot_landed then
    ["log", "\($read): tested"],
    ["log", "this push's head is the squash commit of a pull request the merge bot landed: no run is started"]
  elif $train_landed then
    ["log", "\($read): tested"],
    ["log", "this push's head is the squash commit of pull request #\(train_member($claim).number) from its head \(train_member($claim).sha), which run \($train_run.id) on \($train_run.headBranch) merged and passed, as the head's Train-Run and Train-Member trailers name them: no run is started"]
  else
    ["log", "\($read): not tested"],
    ["log", "commit \($sha) reached this branch untested, so ci.yaml is started on this branch by workflow_dispatch: that run tests the branch's tip, which contains it."],
    ["out", "dispatch \($sha)"]
  end
| @tsv
JQ
rows=$(jq -rn --arg sha "$HEAD_SHA" --arg message "$HEAD_MESSAGE" --arg tree "$HEAD_TREE" \
  --arg before "$BASE_SHA" --slurpfile main_file "$HEAD_HISTORY_FILE" \
  --argjson runs "$RUNS" --argjson ci_ok "$CI_OK" --slurpfile tree_runs_file "$TREE_RUNS_FILE" \
  --slurpfile pulls_file "$HEAD_PULLS_FILE" --arg trailers "$trailers" \
  --slurpfile train_file "$TRAIN_RUN_FILE" --argjson limit "$TRAIN_HISTORY_LIMIT" --argjson routes "$routes" \
  --argjson work_jobs "$work_jobs" "$program")

while IFS=$'\t' read -r kind text; do
  case $kind in
    out) echo "$text" ;;
    log) echo "$text" >&2 ;;
  esac
done <<<"$rows"
