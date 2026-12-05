#!/usr/bin/env bash
# Tests for `merge-group-cancels.sh`, in both of its modes: which of ci.yaml's merge-group runs
# the cancel act of a run that has just started must cancel, which is every group of its own pull
# request the queue has replaced; and which runs of a group the queue removed must be cancelled,
# which is each unfinished run of that group's branch that did not merge and whose head the
# branch no longer names, and each replacement run of one of those runs that a verdict dispatched.
#
# merge-group-cancels.sh reads only its environment, so each case hands it the RUNS `gh run list`
# would give for a queue of its own, and in the removal mode the two `git ls-remote` reads, the
# heads main contains and the branch's workflow_dispatch runs. The fixtures carry the real shapes:
# `gh-readonly-queue/main/pr-<n>-<parent sha>` branches, `<sha>\t<ref>` ref lines and gh's
# RFC3339 times, and each dispatch run is a real one of the REST API, F-j's, under the mutations
# its helper states. The script under
# test is the file CI runs, and every case runs it under `timeout`, so a decision that hung would
# fail its case instead of hanging the job.
#
# Run from anywhere: .github/scripts/merge-group-cancels.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# main's tip and an older commit of main: the parent sha of a group the queue built on main.
main_tip=04cec161128c5a1cdada47ba40626f02b1fdbe38
main_older=7f3b9c2d5e8a1b4c6d9e0f2a3b5c7d8e9f0a1b2c
# A commit of main between those two: the parent sha of a group built between them.
main_middle=2a6f0c9e4b7d1e3f5a8c0b2d4e6f8a1c3e5b7d9f

# queue_branch <pull request> <parent sha>: the head branch of that group's run.
queue_branch() { echo "gh-readonly-queue/main/pr-$1-$2"; }

# mg_run <id> <pull request> <parent sha> <status> <createdAt> [<runStartedAt>]: one run of
# `gh run list --workflow ci.yaml --event merge_group`. runStartedAt is a field gh also carries
# and this script never reads; a case passes it to show a run that started late.
mg_run() {
  jq -n --argjson id "$1" --arg branch "$(queue_branch "$2" "$3")" \
    --arg status "$4" --arg created "$5" --arg started "${6:-}" \
    '{
       databaseId: $id,
       headBranch: $branch,
       status: $status,
       createdAt: $created,
     }
     + (if $started == "" then {} else {runStartedAt: $started} end)'
}

# runs <run>...: the RUNS array, in the order given (the script must not depend on it).
runs() { printf '%s\n' "$@" | jq -s '.'; }

# run_cancels <run id> <head branch> <runs>: sets out (stdout, the cancels), err (stderr, the
# reasoning) and status.
run_cancels() {
  set +e
  out=$(RUN_ID=$1 HEAD_BRANCH=$2 RUNS=$3 timeout 60 "$script_dir/merge-group-cancels.sh" 2>"$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

echo "case: an older group of the same pull request is cancelled by the newer group's start"
# The older group's run was created first and started last: the queue rebuilt pull request 2700
# above a group that had changed, and the older group's runners were handed out late.
rebuilt=$(runs \
  "$(mg_run 41871000100 2700 "$main_older" in_progress 2026-11-04T19:00:00Z 2026-11-04T19:06:30Z)" \
  "$(mg_run 41871000200 2700 "$main_tip" in_progress 2026-11-04T19:05:00Z 2026-11-04T19:05:10Z)" \
  "$(mg_run 41871000300 2701 "$main_older" in_progress 2026-11-04T18:50:00Z)")
run_cancels 41871000200 "$(queue_branch 2700 "$main_tip")" "$rebuilt"
check "decides" "$(is "$status" 0)"
check "cancels the older group of this pull request and nothing else" \
  "$(is "$out" 'cancel 41871000100')"
check "orders by createdAt, although that run started after this one" \
  "$(contains "$err" "^run 41871000100 (gh-readonly-queue/main/pr-2700-$main_older) is a group of pull request 2700 created at 2026-11-04T19:00:00Z, before this run's 2026-11-04T19:05:00Z, and is in_progress")"
check "leaves another pull request's older group alone" "$(is "$(contains "$out" '41871000300')" false)"

echo "case: a bad input is named and nothing is decided"
run_cancels 41860898444 refs/heads/main "$rebuilt"
check "a head branch that is no queue branch fails" "$(is "$status" 1)"
check "names it" "$(contains "$err" '^::error::HEAD_BRANCH is not a gh-readonly-queue/<base>/pr-<n>-<parent sha> branch: refs/heads/main$')"
run_cancels 41860898444 "$(queue_branch 2589 "$main_tip")" '[{"databaseId": 1}]'
check "a RUNS entry without the fields gh gives fails" "$(is "$status" 1)"
check "names it" "$(contains "$err" '^::error::RUNS is not a JSON array of runs with databaseId')"

echo "case: the act cancels nothing when the list does not hold the asking run yet"
run_cancels 41999999999 "$(queue_branch 2700 "$main_tip")" "$rebuilt"
check "it decides rather than failing" "$(is "$status" 0)"
check "it cancels nothing" "$(is "$out" "")"
check "it says why, and what reclaims those groups instead" \
  "$(contains "$err" "^the run list does not hold the asking run 41999999999 yet, so no group of pull request 2700 can be shown to be older than this one and none is cancelled: the next merge-group run of this pull request cancels them when it starts\$")"

echo "case: the stand-in must not cancel a newer group of the same pull request"
# `gh run list` can already hold a group created after the asking run while it still does not
# hold the asking run itself: the same index lag that leaves the asking run missing. Dating the
# asking run `now`, as a stand-in entry in RUNS once did, then makes the newer group look older,
# and the act cancels the group that will land.
lagging=$(runs "$(mg_run 41874000200 2700 "$main_older" in_progress 2026-11-04T19:05:10Z)")
run_cancels 41874000100 "$(queue_branch 2700 "$main_older")" "$lagging"
check "it decides rather than failing" "$(is "$status" 0)"
check "it cancels no group it cannot prove is older than itself" "$(is "$out" "")"

echo "case: started: two older groups of the same pull request are both cancelled"
# The queue rebuilt pull request 2700 twice: both older groups still hold runners when the third
# starts, and pull request 2701's older group is no group of it.
twice=$(runs \
  "$(mg_run 41875000100 2700 "$main_older" in_progress 2026-11-04T19:00:00Z)" \
  "$(mg_run 41875000300 2700 "$main_tip" in_progress 2026-11-04T19:05:00Z)" \
  "$(mg_run 41875000200 2700 "$main_middle" queued 2026-11-04T19:02:00Z)" \
  "$(mg_run 41875000400 2701 "$main_older" in_progress 2026-11-04T18:50:00Z)")
run_cancels 41875000300 "$(queue_branch 2700 "$main_tip")" "$twice"
check "it decides" "$(is "$status" 0)"
check "two cancel lines, the older group first, and no other" "$(is "$out" $'cancel 41875000100\ncancel 41875000200')"

echo "case: started: a run of the same pull request that has completed stays"
finished=$(runs \
  "$(mg_run 41876000100 2700 "$main_older" completed 2026-11-04T19:00:00Z)" \
  "$(mg_run 41876000200 2700 "$main_tip" in_progress 2026-11-04T19:05:00Z)")
run_cancels 41876000200 "$(queue_branch 2700 "$main_tip")" "$finished"
check "it decides" "$(is "$status" 0)"
check "it cancels nothing" "$(is "$out" "")"
check "it says no older group of the pull request is still going" \
  "$(contains "$err" '^no group of pull request 2700 created before this run (2026-11-04T19:05:00Z) is still going$')"

echo "case: started: a run of the same pull request created after the asking run stays, with the asking run listed"
# The list holds the asking run, the older group of pull request 2700, and the newer group the
# queue built after it, which will land.
newer=$(runs \
  "$(mg_run 41877000100 2700 "$main_older" in_progress 2026-11-04T19:00:00Z)" \
  "$(mg_run 41877000200 2700 "$main_tip" in_progress 2026-11-04T19:05:00Z)")
run_cancels 41877000100 "$(queue_branch 2700 "$main_older")" "$newer"
check "it decides" "$(is "$status" 0)"
check "it cancels nothing" "$(is "$out" "")"
check "it reads its own createdAt, which the newer group's is after" \
  "$(contains "$err" '^no group of pull request 2700 created before this run (2026-11-04T19:00:00Z) is still going$')"

# The removal mode: a group the queue removed, named by its deleted branch (the `delete` event's
# ref, with no refs/heads/), judged against two reads of the repository's refs and the heads main
# contains.

# Two heads the queue built for pull request 2702 on main's older commit: the group it removed,
# and the group it built again under the same branch name.
group_head=5b0e6c1d2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c
regroup_head=9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d
removed_ref=$(queue_branch 2702 "$main_older")

# rm_run <id> <pull request> <parent sha> <head sha> <status> <createdAt>: one run of
# `gh run list --workflow ci.yaml --event merge_group --branch <that branch>`, with its headSha.
rm_run() {
  jq -n --argjson id "$1" --arg branch "$(queue_branch "$2" "$3")" --arg head "$4" \
    --arg status "$5" --arg created "$6" \
    '{databaseId: $id, headBranch: $branch, headSha: $head, status: $status, createdAt: $created}'
}

# ls_remote <branch> <sha> [<branch> <sha>]...: what `git ls-remote <remote> refs/heads/<branch>...`
# prints for the branches it lists, one `<sha>\t<ref>` line each.
ls_remote() {
  while [ $# -gt 0 ]; do
    printf '%s\trefs/heads/%s\n' "$2" "$1"
    shift 2
  done
}

# Both reads of a group the queue removed: main, and no branch.
gone=$(ls_remote main "$main_tip")

# run_removed <removed ref> <runs> <first read> <second read> [<NAME=value>...]: sets out, err
# and status; MERGED, RUN_ID and any other input go in as NAME=value.
run_removed() {
  set +e
  out=$(env REMOVED_REF="$1" RUNS="$2" READ_FIRST="$3" READ_SECOND="$4" "${@:5}" \
    timeout 60 "$script_dir/merge-group-cancels.sh" 2>"$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

removed_run=$(rm_run 41880000100 2702 "$main_older" "$group_head" in_progress 2026-11-28T10:00:00Z)

echo "case: removed: REMOVED_REF alone, no RUN_ID"
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone"
check "it decides" "$(is "$status" 0)"
check "it refuses no input" "$(is "$(contains "$err" '::error::')" false)"

echo "case: removed: branch gone in both reads, run in progress"
other_pr=$(rm_run 41880000900 2703 "$main_older" "$regroup_head" in_progress 2026-11-28T09:59:00Z)
run_removed "$removed_ref" "$(runs "$removed_run" "$other_pr")" "$gone" "$gone"
check "it decides" "$(is "$status" 0)"
check "it cancels the removed group's run and only that one" "$(is "$out" 'cancel 41880000100')"
check "it says why" "$(contains "$err" "^run 41880000100 ($removed_ref) tested $group_head")"

echo "case: removed: gone then back at the run's head"
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" \
  "$(ls_remote main "$main_tip" "$removed_ref" "$group_head")"
check "it decides" "$(is "$status" 0)"
check "it cancels nothing: the branch names the run's head again" "$(is "$out" "")"

echo "case: removed: at the run's head at the first read, gone at the second"
# The rule needs both reads to show the branch gone or moved: a first read at the run's head is
# a group the queue still held a moment ago, so its run is not cancelled.
run_removed "$removed_ref" "$(runs "$removed_run")" \
  "$(ls_remote main "$main_tip" "$removed_ref" "$group_head")" "$gone"
check "it decides" "$(is "$status" 0)"
check "it cancels nothing: the first read names the run's head" "$(is "$out" "")"
check "it says why" "$(contains "$err" "^run 41880000100 ($removed_ref) tested $group_head, and a read names the branch at that head (first read: at $group_head, second: gone)")"

echo "case: removed: recreated branch"
# The queue built pull request 2702's group again under the same name: both reads name the new
# head, and the run list holds the old group's run and the new one's.
regroup_run=$(rm_run 41880000200 2702 "$main_older" "$regroup_head" in_progress 2026-11-28T10:05:00Z)
rebuilt_refs=$(ls_remote main "$main_tip" "$removed_ref" "$regroup_head")
run_removed "$removed_ref" "$(runs "$regroup_run" "$removed_run")" "$rebuilt_refs" "$rebuilt_refs"
check "it decides" "$(is "$status" 0)"
check "it cancels the old group's run and keeps the new one's" "$(is "$out" 'cancel 41880000100')"

echo "case: removed: run completed"
done_run=$(rm_run 41880000100 2702 "$main_older" "$group_head" completed 2026-11-28T10:00:00Z)
run_removed "$removed_ref" "$(runs "$done_run")" "$gone" "$gone"
check "it decides" "$(is "$status" 0)"
check "it cancels nothing" "$(is "$out" "")"

echo "case: removed: merged head"
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone" MERGED="$group_head"
check "it decides" "$(is "$status" 0)"
check "it cancels nothing: the group merged" "$(is "$out" "")"
check "it names the merge" "$(contains "$err" "^run 41880000100 ($removed_ref) tested $group_head, which main contains: the group merged")"

echo "case: removed: read lists no main"
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" ""
check "it is UNKNOWN" "$(is "$status" 3)"
check "it names the read" "$(contains "$err" '^UNKNOWN: READ_SECOND listed no refs/heads/main')"
check "it cancels nothing" "$(is "$out" "")"

echo "case: removed: REMOVED_REF beside RUN_ID"
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone" RUN_ID=41880000100
check "it refuses" "$(is "$status" 1)"
check "it names both" "$(contains "$err" '^::error::REMOVED_REF and RUN_ID')"
check "it cancels nothing" "$(is "$out" "")"

echo "case: removed: REMOVED_REF not a queue branch"
run_removed "refs/heads/$removed_ref" "$(runs "$removed_run")" "$gone" "$gone"
check "it refuses" "$(is "$status" 1)"
check "it names it" "$(contains "$err" "^::error::REMOVED_REF is not a gh-readonly-queue/<base>/pr-<n>-<parent sha> branch: refs/heads/$removed_ref\$")"

echo "case: removed: RUNS entry without headSha"
run_removed "$removed_ref" "$(runs "$(mg_run 41880000100 2702 "$main_older" in_progress 2026-11-28T10:00:00Z)")" "$gone" "$gone"
check "it refuses" "$(is "$status" 1)"
check "it names the field" "$(contains "$err" '^::error::RUNS is not a JSON array of runs with databaseId, headBranch, headSha')"

# The removal mode's dispatch runs: ci.yaml's workflow_dispatch runs of the removed branch, among
# them the replacement runs a verdict of the group's run dispatched. Each is F-j, a real run as
# the REST API lists it, with its actor and its triggering_actor
# (testdata/ci-ok-replace/dispatch-runs.json, its first run; README.md beside it gives the read).
fj=$script_dir/testdata/ci-ok-replace/dispatch-runs.json
bot='github-actions[bot]'

# replacement_title <run> <work> <attempt> <head>: the title ci.yaml's run-name gives a replacement.
replacement_title() { echo "CI replacement: run $1, work $2, attempt $3, head $4"; }

# dispatch_run <id> <branch> <head> <status> <title> <actor> [<triggering actor>]: F-j's run with
# these stated mutations: its id, its head branch, its head, its status, its title, its actor's
# login, and its triggering actor's login (the actor's when none is given).
dispatch_run() {
  jq -c --argjson id "$1" --arg branch "$2" --arg head "$3" --arg status "$4" --arg title "$5" \
    --arg actor "$6" --arg triggering "${7:-$6}" \
    '.workflow_runs[0] | .id = $id | .head_branch = $branch | .head_sha = $head | .status = $status
     | .display_title = $title | .actor.login = $actor | .triggering_actor.login = $triggering' "$fj"
}

# The replacement of the removed group's run 41880000100 for the work test, by the bot.
replacement=$(dispatch_run 41890000100 "$removed_ref" "$group_head" in_progress \
  "$(replacement_title 41880000100 test 1 "$group_head")" "$bot")
# An ordinary dispatch of ci.yaml on the branch at the group's head, by the bot too: F-j's own title.
ordinary=$(dispatch_run 41890000300 "$removed_ref" "$group_head" in_progress CI "$bot")

echo "case: removal: a replacement run is cancelled with its group"
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone" DISPATCH_RUNS="$(runs "$replacement")"
check "it decides" "$(is "$status" 0)"
check "it cancels the group's run, then its replacement, and nothing else" \
  "$(is "$out" $'cancel 41880000100\ncancel 41890000100')"
check "it says why" \
  "$(contains "$err" "^replacement run 41890000100 of run 41880000100 ($removed_ref, work test, attempt 1) tested $group_head and is in_progress, and neither read names the branch at that head")"

echo "case: removal: a replacement that outlives its merge-group run is cancelled"
run_removed "$removed_ref" "$(runs "$done_run")" "$gone" "$gone" DISPATCH_RUNS="$(runs "$replacement")"
check "it decides" "$(is "$status" 0)"
check "it cancels the replacement alone" "$(is "$out" 'cancel 41890000100')"
check "it says the merge-group run has completed" \
  "$(contains "$err" "^run 41880000100 ($removed_ref) has completed: nothing to cancel\$")"

echo "case: removal: a replacement that a person re-ran is cancelled with its group"
# A re-run keeps the run's actor, the bot, and makes the person its triggering actor.
rerun=$(dispatch_run 41890000100 "$removed_ref" "$group_head" in_progress \
  "$(replacement_title 41880000100 test 1 "$group_head")" "$bot" octocat)
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone" DISPATCH_RUNS="$(runs "$rerun")"
check "it decides" "$(is "$status" 0)"
check "it cancels the group's run and the re-run replacement" "$(is "$out" $'cancel 41880000100\ncancel 41890000100')"

echo "case: removal: two replacements of two works are both cancelled"
second_work=$(dispatch_run 41890000200 "$removed_ref" "$group_head" queued \
  "$(replacement_title 41880000100 dispatch-browser 1 "$group_head")" "$bot")
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone" DISPATCH_RUNS="$(runs "$second_work" "$replacement")"
check "it decides" "$(is "$status" 0)"
check "it cancels the group's run and both replacements, oldest first" \
  "$(is "$out" $'cancel 41880000100\ncancel 41890000100\ncancel 41890000200')"

echo "case: removal: a replacement listed only at the second read is cancelled, and an ordinary dispatch listed at that read stays"
# The act's first list of the branch's dispatch runs held neither; its second, at least 10 seconds
# later, holds both, and the act hands the decision the two lists joined by id.
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone" DISPATCH_RUNS="$(runs "$replacement" "$ordinary")"
check "it decides" "$(is "$status" 0)"
check "it cancels the group's run and the replacement, and not the ordinary dispatch" \
  "$(is "$out" $'cancel 41880000100\ncancel 41890000100')"
check "it says why the ordinary dispatch stays" \
  "$(contains "$err" "^dispatch run 41890000300 ($removed_ref) is titled \"CI\", which is no replacement title: it stays\$")"

echo "case: removal: a replacement listed only at the third read is cancelled"
# The act's third list, after its cancels, holds a second attempt of the work that neither list
# before it held: the act hands the decision that run with the merge-group runs again, and acts on
# that run's line alone.
third=$(dispatch_run 41890000400 "$removed_ref" "$group_head" queued \
  "$(replacement_title 41880000100 test 2 "$group_head")" "$bot")
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone" DISPATCH_RUNS="$(runs "$third")"
check "it decides" "$(is "$status" 0)"
check "it cancels that replacement" "$(contains "$out" '^cancel 41890000400$')"

echo "case: removal: an ordinary dispatch on the branch stays"
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone" DISPATCH_RUNS="$(runs "$ordinary")"
check "it decides" "$(is "$status" 0)"
check "it cancels the group's run alone" "$(is "$out" 'cancel 41880000100')"

echo "case: removal: a title that names another run stays"
names_another=$(dispatch_run 41890000500 "$removed_ref" "$group_head" in_progress \
  "$(replacement_title 41880000999 test 1 "$group_head")" "$bot")
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone" DISPATCH_RUNS="$(runs "$names_another")"
check "it decides" "$(is "$status" 0)"
check "it cancels the group's run alone" "$(is "$out" 'cancel 41880000100')"
check "it says why" \
  "$(contains "$err" "^dispatch run 41890000500 ($removed_ref) is titled as a replacement of run 41880000999, which is no merge-group run of $removed_ref: it stays\$")"

echo "case: removal: a matching title, head and run from another actor stays"
# A person's dispatch with a replacement's inputs gets a replacement's title, and the person as
# its actor.
by_person=$(dispatch_run 41890000600 "$removed_ref" "$group_head" in_progress \
  "$(replacement_title 41880000100 test 1 "$group_head")" octocat)
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone" DISPATCH_RUNS="$(runs "$by_person")"
check "it decides" "$(is "$status" 0)"
check "it cancels the group's run alone" "$(is "$out" 'cancel 41880000100')"
check "it says why" "$(contains "$err" "^dispatch run 41890000600 ($removed_ref) is titled as a replacement of run 41880000100, but its actor is octocat, not github-actions")"

echo "case: removal: a run of another branch stays"
elsewhere=$(dispatch_run 41890000700 "$(queue_branch 2703 "$main_older")" "$group_head" in_progress \
  "$(replacement_title 41880000100 test 1 "$group_head")" "$bot")
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone" DISPATCH_RUNS="$(runs "$elsewhere")"
check "it decides" "$(is "$status" 0)"
check "it cancels the group's run alone" "$(is "$out" 'cancel 41880000100')"

echo "case: removal: a merged head's replacement stays"
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone" MERGED="$group_head" DISPATCH_RUNS="$(runs "$replacement")"
check "it decides" "$(is "$status" 0)"
check "it cancels nothing: the group merged" "$(is "$out" "")"
check "it names the merge" \
  "$(contains "$err" "^replacement run 41890000100 of run 41880000100 ($removed_ref, work test, attempt 1) tested $group_head, which main contains: the group merged")"

echo "case: removal: a branch built again at another head keeps the new run"
# Both reads name the new group's head: the old group's run and its replacement are cancelled, and
# the new group's run and its replacement are kept.
new_replacement=$(dispatch_run 41890000800 "$removed_ref" "$regroup_head" in_progress \
  "$(replacement_title 41880000200 test 1 "$regroup_head")" "$bot")
run_removed "$removed_ref" "$(runs "$regroup_run" "$removed_run")" "$rebuilt_refs" "$rebuilt_refs" \
  DISPATCH_RUNS="$(runs "$new_replacement" "$replacement")"
check "it decides" "$(is "$status" 0)"
check "it cancels the old group's run and its replacement, and keeps the new head's" \
  "$(is "$out" $'cancel 41880000100\ncancel 41890000100')"

echo "case: title: a proof title is no replacement title"
# A suite request's run, titled for job=test with the pull request, head, issue and check,
# by the bot, at the group's head, on the removed branch.
proof=$(dispatch_run 41890000900 "$removed_ref" "$group_head" in_progress \
  "CI request job=test pull-request=2702 head-sha=$group_head issue=ACME-1 check=c-test-at-head" "$bot")
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone" DISPATCH_RUNS="$(runs "$proof")"
check "it decides" "$(is "$status" 0)"
check "it never cancels it as a replacement" "$(is "$out" 'cancel 41880000100')"
check "it reads no replacement title in it" \
  "$(contains "$err" "^dispatch run 41890000900 ($removed_ref) is titled \"CI request job=test .*\", which is no replacement title: it stays\$")"

echo "case: removed: DISPATCH_RUNS entry without actor"
run_removed "$removed_ref" "$(runs "$removed_run")" "$gone" "$gone" \
  DISPATCH_RUNS="$(jq -c '[.workflow_runs[0] | del(.actor)]' "$fj")"
check "it refuses" "$(is "$status" 1)"
check "it names the fields" "$(contains "$err" '^::error::DISPATCH_RUNS is not a JSON array of runs with id, head_branch')"
check "it cancels nothing" "$(is "$out" "")"

# The two facts the removal act needs before its decision, parsed here alone so the act and the
# decision cannot read a branch name or a ref line two ways: `base` and `tip`.

# run_query <base|tip> [<NAME=value>...]: sets out, err and status.
run_query() {
  local query=$1
  shift
  set +e
  out=$(env "$@" timeout 60 "$script_dir/merge-group-cancels.sh" "$query" 2>"$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

echo "case: base: the removed branch's base"
run_query base REMOVED_REF="$removed_ref"
check "it prints main" "$(is "$status/$out" 0/main)"

echo "case: base: a name that is no queue branch"
run_query base REMOVED_REF=feature/not-a-queue-branch
check "it refuses" "$(is "$status" 1)"
check "it names it" "$(contains "$err" '^::error::REMOVED_REF is not a gh-readonly-queue/<base>/pr-<n>-<parent sha> branch: feature/not-a-queue-branch$')"
check "it prints no base" "$(is "$out" "")"

echo "case: tip: the base tip of the second read"
run_query tip REMOVED_REF="$removed_ref" READ_SECOND="$(ls_remote main "$main_tip" "$removed_ref" "$group_head")"
check "it prints main's tip" "$(is "$status/$out" "0/$main_tip")"

echo "case: tip: a second read that lists no base"
run_query tip REMOVED_REF="$removed_ref" READ_SECOND="$(ls_remote "$removed_ref" "$group_head")"
check "it prints nothing and does not fail" "$(is "$status/$out" 0/)"

summary "the merge-group cancel decision"
