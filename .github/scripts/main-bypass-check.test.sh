#!/usr/bin/env bash
# Tests for `main-bypass-check.sh`: whether the head of a push to main reached it untested, and
# whether the bypass check must start a run of ci.yaml for it.
#
# main-bypass-check.sh reads only its environment, so each case hands it the head `github.event`
# would carry for a push of its own — its sha, its whole message and the commit before the push —
# the merge-group runs `gh run list` would give at that head, the ci-ok check runs the check-runs
# read would give, the tree the head names and its first-parent history, and the ci.yaml runs of
# that tree the workflow's reads would give, each with the ci-ok check runs of its own check
# suite, its dispatch inputs and its head's first-parent history, and the pull requests GitHub
# associates with the head, each with the merge-bot check runs at its own head. The fixtures carry
# the real shapes: 40-character shas, whole commit messages with their bodies, and the fields of
# each read; the merge-train cases carry the runs, inputs, commits and trees of real landings, and
# the merge-bot cases those of the merge bot's real landings. The script under test is the file CI
# runs, and every case runs it under `timeout`, so a decision that hung would fail its case
# instead of hanging the job.
#
# The runs and checks a case hands the decision are the push's head's alone, and the merge-bot
# check runs at the heads of the pull requests GitHub associates with it, because it reads none
# at another commit of the push.
#
# Run from anywhere: .github/scripts/main-bypass-check.test.sh
# CI runs it as //.github/scripts:main_bypass_check_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# A head the queue landed, a head that reached main past it, and a commit that is neither.
queued=1dc54c7e8a9b0f2d3c4e5a6b7c8d9e0f1a2b3c4d
bypassed=3f8a2b4c6d8e0f2a4b6c8d0e2f4a6b8c0d2e4f6a
elsewhere=5b0c4d6e8f0a2b4c6d8e0f2a4b6c8d0e2f4a6b8c
# The tree a case's head names unless it says otherwise: one no run of these fixtures names.
untested_tree=7e1d0c9b8a7f6e5d4c3b2a1f0e9d8c7b6a5f4e3d
# The commit main pointed at before a case's push, unless it says otherwise.
untested_base=0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c

# as_history: "<sha> <tree>" lines as the JSON the workflow's first_parents gives.
as_history() { jq -nRc '[inputs | split(" ") | {sha: .[0], tree: .[1]}]'; }

# Group 77's landing on 2026-12-14, from testdata/main-bypass-check/gm77-landing.tsv. Each row is
# one place in two first-parent histories, the landing's last commit first: main's commit, the
# group branch's commit, and the tree both name. Rows 0 to 36 are the landing's 37 squash merges
# and the group's 37 merges; row 37 is fd466c8e, main's tip before the landing and the
# migration-base of the group's run 49311924628 on force-march/gM77. The push the check read
# moved main from row 1's commit.
landing_rows="$script_dir/testdata/main-bypass-check/gm77-landing.tsv"
cell() { awk -F'\t' -v row="$1" -v col="$2" 'NR == row + 1 { print $col }' "$landing_rows"; }
landed=$(cell 0 1)
group_head=$(cell 0 2)
landed_tree=$(cell 0 3)
landed_before=$(cell 1 1)
gm77_base=$(cell 37 1)
main_history_77=$(awk -F'\t' '{ print $1 " " $3 }' "$landing_rows" | as_history)
group_history_77=$(awk -F'\t' '{ print $2 " " $3 }' "$landing_rows" | as_history)
landed_subject="test(listener): the listener's test rigs hold their routes' bounds (#9497)"
# The inputs of run 49311924628, as its event-fields artifact holds them.
gm77_inputs=$(jq -nc --arg base "$gm77_base" \
  '{"migration-base": $base, "every-job": "false", "formal-models-deep": "false", "round-trips": "default"}')

# Group 81's landing, three commits above group 77's: fa8e4e6e, its one squash merge, over
# b6f405d1, group 80's landed head, which the push moved main from. Group 81's run 49341985818 on
# force-march/gM81 has migration-base 56d3ada2, group 80's head, which names b6f405d1's tree.
gm81_landed=fa8e4e6e159a4308be88c305a53295a00c89312d
gm81_subject="perf(dispatch): build a comment list from the one kept (#9367)"
gm81_tree=3b01902fdb9f678639eaa89fe5c8e79da226fd6f
gm81_before=b6f405d16eb5ea1e656a22b8893f15af3736991c
gm81_base=56d3ada266ba008c45eea3811d5d0b068b550296
main_history_81=$({
  printf '%s\n' "$gm81_landed $gm81_tree" \
    "$gm81_before cf82480d0fdaf692332d0e4a240abad108e15c5e" \
    "cb7f508d43d9c279cba237a027d4029a0a7d92fb 2a044ff5f240aa5b56d6c69067cb3ce1cdb035bd"
  awk -F'\t' '{ print $1 " " $3 }' "$landing_rows"
} | as_history)
group_history_81=$(printf '%s\n' "af85a0b8ae26008bb3915f192f8fe0d8e9ce749b $gm81_tree" \
  "$gm81_base cf82480d0fdaf692332d0e4a240abad108e15c5e" \
  "0cadd570250eb3abcd346b159f232bf52e30d26b 2a044ff5f240aa5b56d6c69067cb3ce1cdb035bd" | as_history)
gm81_inputs=$(jq -nc --arg base "$gm81_base" \
  '{"migration-base": $base, "every-job": "false", "formal-models-deep": "false", "round-trips": "default"}')

# Group 31's landing on 2026-12-12, whose group run 48953717222 on force-march/gM31 failed, with
# its ci-ok.
failed_landed=43928698342277ea5c06069c2241f43becdad700
failed_tree=1ee6aa83c348caa13b6574d8647b64b4cb30550e
failed_group_head=584e8ef3b30871489ec7623c38026601d9e745f1

# The merge bot's landings, from the probe of its route in a scratch repository on 2026-12-18,
# where App 5341240 posted merge-bot on each pull request's head and squash-merged it
# through PUT /pulls/{n}/merge with that head pinned. Pull request #43's squash commit 36d9d936,
# over 9e912699, which the push moved main from. Its head bae2f672 carries two merge-bot check
# runs that concluded success: the repository's gate workflow's, from GitHub Actions (app 15368),
# and the App's.
bot_landed=36d9d9361030030e44bef9eb82df33f38e53a1f7
bot_tree=2edc377eaf13b588f8de8908d87664fe765d688f
bot_before=9e912699fe48a2cd47264225fed164d082ba2d2b
bot_head=bae2f672250cab3933c6832ad03a6b5a16989696
bot_subject="test: INFRA-7964 direct-route probe P (#43)"
bot_history=$(printf '%s\n' "$bot_landed $bot_tree" "$bot_before d48a66d6435215b366be2de1ed65e59285cc5996" \
  "a7dbe73812bb9989d58271be53de2ccacb574837 fc8d88adc6fbf8141ebaa9474ec52b7a40a8d81c" | as_history)
# The commit the next landing of that probe made, #45's squash 25744f9f, two commits above #43's.
bot_later=25744f9f3c5702891382df918db0bc042b8c6249
merge_bot_app=5341240
actions_app=15368

# Pull requests #40 and #41, a native stack of two layers that one merge-async call on #41
# squash-merged: a7dbe738 "(#40)" over a64b6914, then 9e912699 "(#41)" over it. GitHub
# associates the top commit with #41 alone, whose base still reads its layer-1 branch.
stack_landed=9e912699fe48a2cd47264225fed164d082ba2d2b
stack_tree=d48a66d6435215b366be2de1ed65e59285cc5996
stack_before=a64b691486d77a1e1811c9a577a52936d35d5f80
stack_head=87d286cd5aed59fbfb922922e1625f04cf186743
stack_subject="test: INFRA-7964 layers-merged probe layer 2 (#41)"
stack_history=$(printf '%s\n' "$stack_landed $stack_tree" \
  "a7dbe73812bb9989d58271be53de2ccacb574837 fc8d88adc6fbf8141ebaa9474ec52b7a40a8d81c" \
  "$stack_before ae3b2d777f79c876b2acde496ebfdf7b17b2ba11" | as_history)

list() { printf '%s\n' "$@" | jq -s '.'; }

# mg_run <head sha> <conclusion>: one row of
# `gh run list --workflow ci.yaml --event merge_group --json conclusion,headSha,workflowName`.
# An empty conclusion is null, as gh gives it for a run that has not completed.
mg_run() {
  jq -n --arg head "$1" --arg conclusion "$2" \
    '{conclusion: (if $conclusion == "" then null else $conclusion end),
      headSha: $head,
      workflowName: "CI"}'
}

ci_ok_run() {
  jq -n --arg conclusion "$1" \
    '{name: "ci-ok", conclusion: (if $conclusion == "" then null else $conclusion end)}'
}

# dispatch_ci_ok <conclusion>: one ci-ok check run of a dispatch of a branch, as the workflow
# reads it from a run's own check suite.
dispatch_ci_ok() {
  jq -n --arg conclusion "$1" \
    '{name: "ci-ok (dispatch)", conclusion: (if $conclusion == "" then null else $conclusion end)}'
}
passed_ci_ok=$(list "$(dispatch_ci_ok success)")

# tree_run <id> <event> <branch> <head sha> <tree> <conclusion> <its ci-ok check runs>
# [<its inputs> [<its head's history>]]: one run of TREE_RUNS, as the workflow builds it. The
# inputs default to null and the history to [], as for a run whose artifact and head the
# workflow could not read.
tree_run() {
  jq -n --argjson id "$1" --arg event "$2" --arg branch "$3" --arg head "$4" --arg tree "$5" \
    --arg conclusion "$6" --argjson ci_ok "$7" --argjson inputs "${8-null}" --argjson history "${9-[]}" \
    '{id: $id, event: $event, headBranch: $branch, headSha: $head, treeId: $tree,
      conclusion: (if $conclusion == "" then null else $conclusion end), ciOk: $ci_ok,
      inputs: $inputs, history: $history}'
}

# gm77_run <conclusion> <its ci-ok check runs> [<its inputs>]: the group 77 run, with its real
# head history and, unless the case gives others, its real inputs.
gm77_run() {
  tree_run 49311924628 workflow_dispatch force-march/gM77 "$group_head" "$landed_tree" "$1" "$2" \
    "${3-$gm77_inputs}" "$group_history_77"
}

# gm81_run <conclusion> <its ci-ok check runs>: the group 81 run, with its real inputs and head
# history.
gm81_run() {
  tree_run 49341985818 workflow_dispatch force-march/gM81 af85a0b8ae26008bb3915f192f8fe0d8e9ce749b \
    "$gm81_tree" "$1" "$2" "$gm81_inputs" "$group_history_81"
}

# merge_bot_run <id> <conclusion> <app id>: one merge-bot check run at a pull request's head, as
# the workflow reads it from that commit's check runs. An empty conclusion is null, as GitHub
# gives it for a check run that has not completed.
merge_bot_run() {
  jq -n --argjson id "$1" --arg conclusion "$2" --argjson app "$3" \
    '{id: $id, name: "merge-bot", conclusion: (if $conclusion == "" then null else $conclusion end), appId: $app}'
}

# head_pull <number> <merged at> <merge commit sha> <head sha> <its merge-bot check runs>: one
# pull request of HEAD_PULLS, as the workflow builds it from GitHub's pull requests of the push's
# head and the check runs at each one's head. An empty merged at or merge commit is null, as
# GitHub gives them for a pull request that is not merged.
head_pull() {
  jq -n --argjson number "$1" --arg merged "$2" --arg merge "$3" --arg head "$4" --argjson bot "$5" \
    '{number: $number, mergedAt: (if $merged == "" then null else $merged end),
      mergeCommitSha: (if $merge == "" then null else $merge end), headSha: $head, mergeBot: $bot}'
}
# #43 as GitHub served it after its merge, with both merge-bot check runs of its head: the gate
# workflow's, then the App's.
gate_check=154884094172
app_check=154885661292
bot_pull=$(head_pull 43 2026-12-18T03:50:55Z "$bot_landed" "$bot_head" \
  "$(list "$(merge_bot_run "$gate_check" success "$actions_app")" "$(merge_bot_run "$app_check" success "$merge_bot_app")")")

# run_bypass <head sha> <message> <RUNS> <CI_OK> [<HEAD_TREE> [<TREE_RUNS> [<BASE_SHA>
# [<HEAD_HISTORY> [<HEAD_PULLS>]]]]]: the tree defaults to one no run names, the runs of it to
# none, the commit before the push to one no case names, the head's history to the head alone,
# and its pull requests to none.
run_bypass() {
  local tree=${5-$untested_tree} main
  main=${8-$(jq -nc --arg sha "$1" --arg tree "$tree" '[{sha: $sha, tree: $tree}]')}
  printf '%s\n' "${6-[]}" > "$work/tree-runs.json"
  printf '%s\n' "$main" > "$work/head-history.json"
  printf '%s\n' "${9-[]}" > "$work/head-pulls.json"
  set +e
  out=$(HEAD_SHA=$1 HEAD_MESSAGE=$2 RUNS=$3 CI_OK=$4 HEAD_TREE=$tree \
    TREE_RUNS_FILE="$work/tree-runs.json" BASE_SHA=${7-$untested_base} HEAD_HISTORY_FILE="$work/head-history.json" \
    HEAD_PULLS_FILE="$work/head-pulls.json" timeout 60 "$script_dir/main-bypass-check.sh" 2>"$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

# landing <TREE_RUNS>: the push of group 77's landing's last commit, which no merge-group run has
# at its head, from row 1's commit, with the runs of its tree a case gives.
landing() {
  run_bypass "$landed" "$landed_subject" '[]' '[]' "$landed_tree" "$1" "$landed_before" "$main_history_77"
}

# not_counted <run> <what the reasoning says of it>: the landing with that one run of its tree
# starts a run, and the reasoning names why the run does not count.
not_counted() {
  landing "$(list "$1")"
  check "  starts a run" "$(is "$out" "dispatch $landed")"
  check "  and says why the run does not count" \
    "$(contains "$err" "1 ci[.]yaml run(s) were read: $2: not tested\$")"
}

# bot_landing <HEAD_PULLS> [<BASE_SHA>]: the push of #43's squash commit, which no merge-group run
# and no group run tested, from 9e912699 unless the case says otherwise, with the pull requests
# GitHub associates with it that a case gives.
bot_landing() {
  run_bypass "$bot_landed" "$bot_subject" '[]' '[]' "$bot_tree" '[]' "${2-$bot_before}" "$bot_history" "$1"
}

# bot_refused <HEAD_PULLS> <what the reasoning says of them>: the push of #43's squash commit with
# those pull requests starts a run, and the reasoning names why none of them is the bot's landing.
bot_refused() {
  bot_landing "$1"
  check "  starts a run" "$(is "$out" "dispatch $bot_landed")"
  check "  and says why" \
    "$(contains "$err" "^commit $bot_landed ($bot_subject): .*; $2: not tested\$")"
}

# What the reasoning says of the default tree, which no run names.
no_tree_run="no ci[.]yaml run was read for its tree $untested_tree"

echo "case: a head with no ci.yaml merge-group run at all starts a run"
run_bypass "$bypassed" "fix(ci): an admin merge, pushed past the queue" '[]' '[]'
check "decides" "$(is "$status" 0)"
check "names the head" "$(is "$out" "dispatch $bypassed")"
check "says what is missing" \
  "$(contains "$err" "^commit $bypassed (fix(ci): an admin merge, pushed past the queue): it is the head of no ci.yaml merge-group run and it carries no ci-ok check run; $no_tree_run: not tested\$")"
check "says what the one run it starts tests" \
  "$(contains "$err" "^commit $bypassed reached this branch untested, so ci.yaml is started on this branch by workflow_dispatch: that run tests the branch's tip, which contains it[.]\$")"

echo "case: a head whose merge-group run posted a failing ci-ok starts a run"
run_bypass "$bypassed" "fix(daemon): the rescue test reads the pod's workspace" \
  "$(list "$(mg_run "$bypassed" failure)")" \
  "$(list "$(ci_ok_run failure)")"
check "decides" "$(is "$status" 0)"
check "the head is not tested" "$(is "$out" "dispatch $bypassed")"
check "says both readings" \
  "$(contains "$err" "^commit $bypassed (fix(daemon): the rescue test reads the pod's workspace): it is the head of 1 ci.yaml merge-group run(s) (CI failure) and its 1 ci-ok check run(s) concluded failure; $no_tree_run: not tested\$")"

echo "case: a head whose only passing ci-ok came from the check's own dispatched run starts a run"
# What a run of this very check leaves behind: the ci.yaml run it dispatches posts a passing
# ci-ok on a commit the merge queue never built a group for, so the head is the head of no
# merge-group run and that ci-ok answers for nothing.
run_bypass "$bypassed" "fix(ci): an admin merge, pushed past the queue" \
  '[]' \
  "$(list "$(ci_ok_run success)")"
check "the head is not tested" "$(is "$out" "dispatch $bypassed")"
check "says the ci-ok is there and the merge-group run is not" \
  "$(contains "$err" "^commit $bypassed (fix(ci): an admin merge, pushed past the queue): it is the head of no ci.yaml merge-group run and its 1 ci-ok check run(s) concluded success; $no_tree_run: not tested\$")"

echo "case: a head that is the head of a merge-group run with a passing ci-ok starts nothing"
# The negative control of the three above: the shape every push from the queue has.
run_bypass "$queued" "feat(daemon): the keeper retries the claim" \
  "$(list "$(mg_run "$queued" success)")" \
  "$(list "$(ci_ok_run success)")"
check "decides" "$(is "$status" 0)"
check "starts nothing" "$(is "$out" "")"
check "says what it read of the head" \
  "$(contains "$err" "^commit $queued (feat(daemon): the keeper retries the claim): it is the head of 1 ci.yaml merge-group run(s) (CI success) and its 1 ci-ok check run(s) concluded success; $no_tree_run: tested\$")"
check "says the push needs no run" \
  "$(contains "$err" "^this push's head was tested on the merge queue: no run is started\$")"

echo "case: a head whose message carries a skip marker in its subject is passed over"
for marker in '[skip ci]' '[ci skip]' '[no ci]' '[skip actions]' '[actions skip]'; do
  # The marker is a bracket expression to grep -E, so it is escaped once and read twice below.
  escaped=$(sed 's/[][]/\\&/g' <<<"$marker")
  run_bypass "$bypassed" "chore(release): pi-legion 18.16.0 $marker" '[]' '[]'
  check "$marker in the subject starts nothing, though the head has no run and no ci-ok" \
    "$(is "$out" "")"
  check "  and the marker is named" \
    "$(contains "$err" "^commit $bypassed (chore(release): pi-legion 18.16.0 $escaped) carries the skip marker $escaped, so no run was ever expected for it: passed over\$")"
done

echo "case: a head whose message carries the skip-checks trailer is passed over"
for trailer in 'skip-checks:true' 'skip-checks: true'; do
  run_bypass "$bypassed" "$(printf 'docs: fold the changelog\n\n%s\n' "$trailer")" '[]' '[]'
  check "the trailer $trailer starts nothing" "$(is "$out" "")"
  check "  and the subject, not the trailer line, is what the reasoning quotes" \
    "$(contains "$err" "^commit $bypassed (docs: fold the changelog) carries the skip marker $trailer, so no run was ever expected for it: passed over\$")"
done
run_bypass "$bypassed" "docs: say what skip-checks: true does" '[]' '[]'
check "the trailer's words inside a subject line are no trailer" "$(is "$out" "dispatch $bypassed")"

echo "case: of two ci-ok check runs on one head, the passing one is what counts"
# `filter=all` is what returns both: the failing one the run whose job failed posted, and the
# passing one a later run of the same group posted.
run_bypass "$queued" "feat(daemon): the keeper retries the claim" \
  "$(list "$(mg_run "$queued" failure)" "$(mg_run "$queued" success)")" \
  "$(list "$(ci_ok_run failure)" "$(ci_ok_run success)")"
check "the head is tested" "$(is "$out" "")"
check "and both check runs are in the reasoning" \
  "$(contains "$err" "its 2 ci-ok check run(s) concluded failure, success; $no_tree_run: tested\$")"

echo "case: a merge-group run of another commit is no run of this head"
run_bypass "$bypassed" "fix(ci): an admin merge, pushed past the queue" \
  "$(list "$(mg_run "$elsewhere" success)")" \
  "$(list "$(ci_ok_run success)")"
check "the head is not tested" "$(is "$out" "dispatch $bypassed")"
check "says it is the head of no merge-group run" \
  "$(contains "$err" "it is the head of no ci.yaml merge-group run and its 1 ci-ok check run(s) concluded success; $no_tree_run: not tested\$")"

echo "case: a run that has not finished carries no conclusion, and is read as it comes"
run_bypass "$bypassed" "fix(ci): an admin merge, pushed past the queue" \
  "$(list "$(mg_run "$bypassed" "")")" \
  "$(list "$(ci_ok_run "")")"
check "the head is not tested" "$(is "$out" "dispatch $bypassed")"
check "and the reasoning says neither finished" \
  "$(contains "$err" "it is the head of 1 ci.yaml merge-group run(s) (CI not finished) and its 1 ci-ok check run(s) concluded not finished; $no_tree_run: not tested\$")"

echo "case: a push payload that carried no head message is read, not passed over"
# `github.event.head_commit` is what the message comes from, and a payload carrying none leaves
# HEAD_MESSAGE empty. No message holds no marker, so the head is read by its runs and checks —
# the side that starts the run.
run_bypass "$bypassed" "" '[]' '[]'
check "decides" "$(is "$status" 0)"
check "the head is read rather than passed over" "$(is "$out" "dispatch $bypassed")"
check "and the reasoning says there was no message to quote" \
  "$(contains "$err" "^commit $bypassed (no commit message in the push payload): it is the head of no ci.yaml merge-group run and it carries no ci-ok check run; $no_tree_run: not tested\$")"

echo "case: a bad input is named and nothing is decided"
run_bypass '' 'feat: one' '[]' '[]'
check "no HEAD_SHA fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" '^::error::main-bypass-check.sh needs HEAD_SHA in its environment$')"
run_bypass "$queued" 'feat: one' '' '[]'
check "no RUNS fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" '^::error::main-bypass-check.sh needs RUNS in its environment$')"
run_bypass 'refs/heads/main' 'feat: one' '[]' '[]'
check "a head that is no commit sha fails" "$(is "$status" 1)"
check "names it" "$(contains "$err" '^::error::HEAD_SHA is no commit sha: refs/heads/main$')"
run_bypass "$queued" 'feat: one' '{"a": 1}' '[]'
check "a RUNS that is no array fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" "^::error::RUNS is not a JSON array of what was read at the push's head")"
run_bypass "$queued" 'feat: one' '[]' '["ci-ok"]'
check "a CI_OK holding something other than a check run fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" "^::error::CI_OK is not a JSON array of what was read at the push's head")"
run_bypass "$landed" 'feat: one' '[]' '[]' ''
check "no HEAD_TREE fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" '^::error::main-bypass-check.sh needs HEAD_TREE in its environment$')"
run_bypass "$landed" 'feat: one' '[]' '[]' "${landed_tree:0:12}"
check "a HEAD_TREE that is no whole tree id fails" "$(is "$status" 1)"
check "names it" "$(contains "$err" "^::error::HEAD_TREE is no whole tree id: ${landed_tree:0:12}\$")"
run_bypass "$landed" 'feat: one' '[]' '[]' "$landed_tree" '{"workflow_runs": []}'
check "a TREE_RUNS_FILE that holds no array fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" "^::error::TREE_RUNS_FILE does not contain one JSON array of runs$")"
run_bypass "$landed" 'feat: one' '[]' '[]' "$landed_tree" '[]' "${landed_before:0:12}"
check "a BASE_SHA that is no whole commit sha fails" "$(is "$status" 1)"
check "names it" "$(contains "$err" "^::error::BASE_SHA is no whole commit sha: ${landed_before:0:12}\$")"
run_bypass "$landed" 'feat: one' '[]' '[]' "$landed_tree" '[]' "$landed_before" "$main_history_81"
check "a HEAD_HISTORY that does not open with the head fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" "^::error::HEAD_HISTORY_FILE does not contain one JSON array of HEAD_SHA, with HEAD_TREE, and the commits under it\$")"
printf '%s\n' "$bot_history" > "$work/head-history.json"
printf '%s\n' '[]' > "$work/tree-runs.json"
set +e
HEAD_SHA=$bot_landed HEAD_MESSAGE='feat: one' RUNS='[]' CI_OK='[]' HEAD_TREE=$bot_tree BASE_SHA=$bot_before \
  HEAD_HISTORY_FILE="$work/head-history.json" TREE_RUNS_FILE="$work/tree-runs.json" \
  timeout 60 "$script_dir/main-bypass-check.sh" > /dev/null 2> "$work/err"
status=$?
set -e
err=$(cat "$work/err")
check "no HEAD_PULLS_FILE fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" '^::error::main-bypass-check.sh needs HEAD_PULLS_FILE in its environment$')"
run_bypass "$bot_landed" 'feat: one' '[]' '[]' "$bot_tree" '[]' "$bot_before" "$bot_history" '{"pulls": []}'
check "a HEAD_PULLS_FILE that holds no array fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" "^::error::HEAD_PULLS_FILE does not contain one JSON array of pull requests\$")"

echo "case: the skip-checks words on a line no trailer block holds are no trailer"
# GitHub reads skip-checks only as a trailer: at the end of the message, after two empty lines
# (docs.github.com, "Skipping workflow runs"). A head that quotes the words in the middle of its
# body got every workflow GitHub starts, so it reached main past the queue like any other commit
# and must be read here.
run_bypass "$bypassed" \
  "$(printf 'docs(ci): write the trailer down\n\nThe trailer is spelled\n\nskip-checks: true\n\nand GitHub reads it only where it is last. This paragraph comes after it.\n')" \
  '[]' '[]'
check "the head is read rather than passed over" "$(is "$out" "dispatch $bypassed")"

echo "case: the workflow step that gathers the head's readings runs under a shell with pipefail"
# GitHub runs a `run:` step that names no shell as `bash -e {0}`, which has no `pipefail`, and
# `shell: bash` as `bash --noprofile --norc -eo pipefail {0}` (docs.github.com, "Workflow syntax
# for GitHub Actions", the default shell table). A `gh` that answers 502 at the head of a
# pipeline must end the step: the alternative is a decision handed an empty reading, going green
# having started nothing — the one outcome this backstop exists to prevent.
bypass_workflow="$script_dir/../workflows/main-bypass-check.yaml"
bypass_default_shell=$(yq -r '.defaults.run.shell // ""' "$bypass_workflow" 2>/dev/null)
# The names are filled in over the collected array (`.[] |=`), never as a `|` stage of the
# selection itself: yq reads a literal as a node of its own, so `… | (.name // "x")` over a
# selection that matched nothing still yields "x", and this case would report a step the
# workflow does not have and fail on every run.
no_pipefail=$(SHELL_DEFAULT="$bypass_default_shell" yq -r '
  [.jobs[].steps[]
   | select(has("run"))
   | select((.shell // strenv(SHELL_DEFAULT)) != "bash")]
  | .[] |= (.name // "an unnamed step") | join(", ")' "$bypass_workflow" 2>/dev/null)
check "no run: step of main-bypass-check.yaml runs under a shell without pipefail" \
  "$(is "$no_pipefail" "")"

echo "case: the workflow hands the decision the push's head and reads no other commit of it"
head_env=$(yq -r '[.jobs[].steps[]
  | select(has("run"))
  | (.env // {})
  | to_entries[]
  | select(.key == "HEAD_SHA" or .key == "HEAD_MESSAGE")
  | "\(.key)=\(.value)"] | join(" ")' "$bypass_workflow")
# shellcheck disable=SC2016 # ${{ … }} is GitHub's expression syntax, not a shell expansion
check "the step takes the head and its message from the push payload" \
  "$(is "$head_env" 'HEAD_SHA=${{ github.event.after }} HEAD_MESSAGE=${{ github.event.head_commit.message }}')"
walked=$(yq -r '.jobs[].steps[] | select(has("run")) | .run' "$bypass_workflow" |
  grep -c 'event\.commits\|/compare/' || true)
check "and no run: step walks the push's commits or reads the compare API" "$(is "$walked" 0)"

echo "case: skip-checks last in a trailer block of its own is GitHub's trailer"
# GitHub: "If you already have other trailers in your commit message, `skip-checks` should be
# last" (docs.github.com, "Skipping workflow runs"). The rule here asks for an empty line
# immediately before the trailer, which forbids every other trailer above it, so a commit GitHub
# skipped every workflow for is read as untested and starts a full ci.yaml run of every job on
# main — the most expensive run in this repository, for a commit that asked for none.
run_bypass "$bypassed" \
  "$(printf 'plan: record handoff\n\nCo-authored-by: a <a@example.com>\nskip-checks: true\n')" \
  '[]' '[]'
check "a trailer block ending in skip-checks starts nothing" "$(is "$out" "")"

echo "case: the message shapes the skip-checks rule reads as a trailer, and those it does not"
# The rule: the words are the message's last non-empty line, that line ends the message's last
# block of non-empty lines, every line of the block is a trailer, and an empty line comes before
# the block (docs.github.com, "Skipping workflow runs": the trailers section is at the end of the
# message, preceded by two empty lines, and `skip-checks` is last of the trailers). Git's own
# parsing agrees on every shape below but the mixed block, which `git interpret-trailers --parse`
# reads as trailers only when one of them is git-generated; this rule reads it as none, which
# costs one dispatched run and misses no untested commit.
shape() {
  run_bypass "$bypassed" "$2" '[]' '[]'
  if [ "$3" = "passed over" ]; then
    check "$1: passed over" "$(is "$out" "")"
  else
    check "$1: read, and the run is started" "$(is "$out" "dispatch $bypassed")"
  fi
}
shape "a body paragraph, then a trailer block ending in skip-checks" \
  "$(printf 'plan: record the handoff\n\nA paragraph of body.\n\nOmp-Session: 0a1b2c\nskip-checks: true\n')" \
  'passed over'
shape "a trailer folded over two lines, then skip-checks" \
  "$(printf 'plan: record the handoff\n\nCo-authored-by: a\n <a@example.com>\nskip-checks: true\n')" \
  'passed over'
shape "the two empty lines the page asks for, which git's cleanup folds into one" \
  "$(printf 'plan: record the handoff\n\n\nOmp-Session: 0a1b2c\nskip-checks: true\n')" \
  'passed over'
shape "the carriage returns a Windows client sends" \
  "$(printf 'plan: record the handoff\r\n\r\nCo-authored-by: a <a@example.com>\r\nskip-checks: true\r\n')" \
  'passed over'
shape "empty lines after the trailer block" \
  "$(printf 'plan: record the handoff\n\nCo-authored-by: a <a@example.com>\nskip-checks: true\n\n\n')" \
  'passed over'
shape "a last block that mixes a line of prose with the words" \
  "$(printf 'docs: write the rule down\n\nSome prose here\nskip-checks: true\n')" read
shape "skip-checks above another trailer, where the page asks for it last" \
  "$(printf 'plan: record the handoff\n\nskip-checks: true\nCo-authored-by: a <a@example.com>\n')" read
shape "the words with no empty line above them" \
  "$(printf 'docs: fold the changelog\nskip-checks: true\n')" read
shape "the words as the whole message, which makes them its subject" 'skip-checks: true' read
shape "skip-checks: false, which is no marker of GitHub's" \
  "$(printf 'plan: record the handoff\n\nCo-authored-by: a <a@example.com>\nskip-checks: false\n')" read

echo "case: more than 13 runs with full histories still decide an untested push"
# Sixteen rows of 100 commit objects exceed Linux's single-argument and environment-string limit.
# Each run failed, so none counts. Feed the decision the file directly, not its content in argv.
gm77_run failure "$passed_ci_ok" > "$work/one-run.json"
printf '%s\n' "$group_history_77" > "$work/group-history.json"
printf '%s\n' "$main_history_77" > "$work/head-history.json"
jq -nc --slurpfile run "$work/one-run.json" --slurpfile history "$work/group-history.json" \
  '[range(0; 16) | $run[0] + {id: ., history: (($history[0] + $history[0] + $history[0])[0:100])}]' > "$work/tree-runs.json"
check "fixture exceeds 131072 bytes" "$(if [ "$(wc -c < "$work/tree-runs.json")" -gt 131072 ]; then echo true; else echo false; fi)"
printf '%s\n' '[]' > "$work/head-pulls.json"
set +e
out=$(HEAD_SHA=$landed HEAD_MESSAGE=$landed_subject RUNS='[]' CI_OK='[]' HEAD_TREE=$landed_tree \
  BASE_SHA=$landed_before HEAD_HISTORY_FILE="$work/head-history.json" TREE_RUNS_FILE="$work/tree-runs.json" \
  HEAD_PULLS_FILE="$work/head-pulls.json" timeout 60 "$script_dir/main-bypass-check.sh" 2>"$work/err")
status=$?
set -e
check "decides" "$(is "$status" 0)"
check "starts a run" "$(is "$out" "dispatch $landed")"
check "reads all sixteen runs" "$(contains "$(cat "$work/err")" '16 ci[.]yaml run(s) were read')"

echo "case: the event-fields producer supplies a train landing's inputs to the decision"
# Run the workflow's actual producer against a dispatch event, then feed its artifact to the
# decision. Removing the producer or changing its artifact contract must break this control.
ci_workflow="$script_dir/../workflows/ci.yaml"
producer=$(yq -r '.jobs.targets.steps[] | select(.name == "Record dispatch inputs") | .run' "$ci_workflow")
upload=$(yq -r '[.jobs.targets.steps[] | select(.with.name == "event-fields") | .with.path] | join(",")' "$ci_workflow")
check "the workflow uploads the producer's directory" "$(is "$upload" '${{ runner.temp }}/event-fields')"
check "the producer exists" "$(if [ -n "$producer" ] && [ "$producer" != null ]; then echo true; else echo false; fi)"
event=$(jq -n --arg base "$gm77_base" \
  '{inputs: {"migration-base": $base, "job": "", "two-builds-previous": "", "fresh": "false", "round-trips": "default"}}')
produce_inputs() {
  printf '%s\n' "$1" > "$work/dispatch-event.json"
  GITHUB_EVENT_PATH="$work/dispatch-event.json" RUNNER_TEMP="$work" bash -e -o pipefail -c "$producer"
  jq -c '.inputs // null' "$work/event-fields/event-fields.json"
}
produced_inputs=$(produce_inputs "$event")
landing "$(list "$(gm77_run success "$passed_ci_ok" "$produced_inputs")")"
check "the producer's valid train inputs start no run" "$(is "$out" "")"
not_counted "$(gm77_run success "$passed_ci_ok" "$(produce_inputs "$(jq -c 'del(.inputs["migration-base"])' <<<"$event")")")" \
  "run 49311924628 on force-march/gM77 was dispatched with no migration-base, the commit its group was built on"
not_counted "$(gm77_run success "$passed_ci_ok" "$(produce_inputs "$(jq -c '.inputs.job = "test-arm64"' <<<"$event")")")" \
  "run 49311924628 on force-march/gM77 was dispatched with job test-arm64, which runs one job alone"
not_counted "$(gm77_run success "$passed_ci_ok" "$(produce_inputs "$(jq -c '.inputs["two-builds-previous"] = "previous"' <<<"$event")")")" \
  "run 49311924628 on force-march/gM77 was dispatched with two-builds-previous previous, which runs the release comparison alone"

echo "case: group 77's landing starts nothing"
# The push of its last commit, from the commit under it: no merge-group run has the commit at its
# head, and the group run of its tree, at another commit, passed with its ci-ok.
landing "$(list "$(gm77_run success "$passed_ci_ok")")"
check "decides" "$(is "$status" 0)"
check "starts nothing" "$(is "$out" "")"
check "says what it read of the head and of its tree" \
  "$(contains "$err" "^commit $landed ($landed_subject): it is the head of no ci.yaml merge-group run and it carries no ci-ok check run; for its tree $landed_tree, 1 ci[.]yaml run(s) were read: run 49311924628 on force-march/gM77 passed with its ci-ok, and this push continues its landing of the merges over $gm77_base: tested\$")"
check "says the push needs no run" \
  "$(contains "$err" "^this push's head ends the landing of a merge-train group whose run passed: no run is started\$")"

echo "case: group 81's landing, a group built on group 80's head, starts nothing"
run_bypass "$gm81_landed" "$gm81_subject" '[]' '[]' "$gm81_tree" "$(list "$(gm81_run success "$passed_ci_ok")")" \
  "$gm81_before" "$main_history_81"
check "starts nothing" "$(is "$out" "")"
check "and says the push continues the landing of its one merge" \
  "$(contains "$err" "run 49341985818 on force-march/gM81 passed with its ci-ok, and this push continues its landing of the merges over $gm81_base: tested\$")"

echo "case: a force-push back to group 77's landing after group 81 landed starts a run"
# The push moves main from fa8e4e6e, which added a migration, back to e8f2b35d. The group run
# compared with fd466c8e and never saw fa8e4e6e; the run this push gets compares with it.
run_bypass "$landed" "$landed_subject" '[]' '[]' "$landed_tree" "$(list "$(gm77_run success "$passed_ci_ok")")" \
  "$gm81_landed" "$main_history_77"
check "starts a run" "$(is "$out" "dispatch $landed")"
check "and says the push did not continue the group's landing" \
  "$(contains "$err" "run 49311924628 on force-march/gM77 is a group of 37 merge(s) over $gm77_base whose landing this push did not continue: it moved main from $gm81_landed: not tested\$")"

echo "case: a commit on top of group 81's landing that restores group 77's tree starts a run"
reverted=8e7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c5b
run_bypass "$reverted" "revert: put group 77's tree back" '[]' '[]' "$landed_tree" \
  "$(list "$(gm77_run success "$passed_ci_ok")")" "$gm81_landed" \
  "$(jq -c --arg sha "$reverted" --arg tree "$landed_tree" '[{sha: $sha, tree: $tree}] + .' <<<"$main_history_81")"
check "starts a run" "$(is "$out" "dispatch $reverted")"
check "and says main's commits are not the group's merges" \
  "$(contains "$err" "run 49311924628 on force-march/gM77 is a group of 37 merge(s) over $gm77_base, and main's last 37 commit(s) and the one under them do not name the trees of those merges and of $gm77_base in order: not tested\$")"

echo "case: a landing whose group run failed starts a run"
# Group 31's landing. The workflow's read lists only runs that concluded success; the decision
# refuses the failed run too, should a read hand it one.
run_bypass "$failed_landed" "fix(daemon): read a typed block attribute that Dispatch serves as a JSON number (#9125)" \
  '[]' '[]' "$failed_tree" \
  "$(list "$(tree_run 48953717222 workflow_dispatch force-march/gM31 "$failed_group_head" "$failed_tree" failure "$(list "$(dispatch_ci_ok failure)")")")"
check "starts a run" "$(is "$out" "dispatch $failed_landed")"
check "  and says the group run failed" \
  "$(contains "$err" "run 48953717222 on force-march/gM31 concluded failure: not tested\$")"

echo "case: a group run whose last attempt failed does not count, though an earlier attempt's ci-ok passed"
# The ci-ok read takes every attempt's check run in the run's suite; the run's conclusion is its
# last attempt's.
not_counted "$(gm77_run failure "$(list "$(dispatch_ci_ok success)" "$(dispatch_ci_ok failure)")")" \
  "run 49311924628 on force-march/gM77 concluded failure"

echo "case: a group run that concluded success does not count when its ci-ok did not pass"
not_counted "$(gm77_run success "$(list "$(dispatch_ci_ok failure)")")" \
  "run 49311924628 on force-march/gM77 has ci-ok (dispatch) concluded failure"
not_counted "$(gm77_run success '[]')" \
  "run 49311924628 on force-march/gM77 carries no ci-ok (dispatch) of its own"
not_counted "$(gm77_run success "$(list "$(dispatch_ci_ok "")")")" \
  "run 49311924628 on force-march/gM77 has ci-ok (dispatch) concluded not finished"
not_counted "$(gm77_run success "$(jq -nc '[{name: "test / test", conclusion: "success"}]')")" \
  "run 49311924628 on force-march/gM77 carries no ci-ok (dispatch) of its own"

echo "case: a group run that has not finished does not count"
not_counted "$(gm77_run "" "$(list "$(dispatch_ci_ok "")")")" \
  "run 49311924628 on force-march/gM77 concluded nothing yet"

echo "case: a group run dispatched to run one job alone does not count"
not_counted "$(gm77_run success "$passed_ci_ok" \
  "$(jq -c '. + {"two-builds-previous": "6c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c9d"}' <<<"$gm77_inputs")")" \
  "run 49311924628 on force-march/gM77 was dispatched with two-builds-previous 6c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c9d, which runs the release comparison alone"
not_counted "$(gm77_run success "$passed_ci_ok" "$(jq -c '. + {"formal-models-deep": "true"}' <<<"$gm77_inputs")")" \
  "run 49311924628 on force-march/gM77 was dispatched with formal-models-deep true, which runs formal-models alone"

echo "case: a group run dispatched with no migration-base does not count"
# The inputs of the control run 49133633678 on force-march/i8778-control-h3-0762f1d3, one of the
# runs that ran only changes and ci-ok (dispatch).
not_counted "$(gm77_run success "$passed_ci_ok" '{"formal-models-deep": "false", "round-trips": "default"}')" \
  "run 49311924628 on force-march/gM77 was dispatched with no migration-base, the commit its group was built on"

echo "case: a group run whose inputs or head history could not be read does not count"
not_counted "$(gm77_run success "$passed_ci_ok" null)" \
  "run 49311924628 on force-march/gM77 has no inputs to read, since its event-fields artifact could not be read"
not_counted "$(tree_run 49311924628 workflow_dispatch force-march/gM77 "$group_head" "$landed_tree" success "$passed_ci_ok" "$gm77_inputs" '[]')" \
  "run 49311924628 on force-march/gM77 names migration-base $gm77_base, which its head's first-parent history does not hold below the head"

echo "case: a passing dispatch of the tree at a release tag does not count"
# The two-build run release-envoy-listener.yaml started at legion-envoy-v38.4.2, on group 77's
# landed commit.
not_counted "$(tree_run 49331652496 workflow_dispatch legion-envoy-v38.4.2 "$landed" "$landed_tree" success "$passed_ci_ok")" \
  "run 49331652496 on legion-envoy-v38.4.2 is on no merge-train group branch"

echo "case: the bypass check's own passing run on main does not count"
not_counted "$(tree_run 49324509626 workflow_dispatch main "$landed" "$landed_tree" success "$(list "$(ci_ok_run success)")")" \
  "run 49324509626 on main is on no merge-train group branch"

echo "case: a pull-request run on a branch under force-march/ does not count"
# A pull_request run selects by graph reach, and a pull request's branch can have any name.
not_counted "$(tree_run 49300000001 pull_request force-march/gM77-retry "$group_head" "$landed_tree" success "$(list "$(ci_ok_run success)")")" \
  "run 49300000001 on force-march/gM77-retry is a pull_request run, not a dispatch"

echo "case: a passing group run of another tree is no run of this one"
not_counted "$(gm81_run success "$passed_ci_ok")" \
  "run 49341985818 on force-march/gM81 names tree $gm81_tree, not this one"

echo "case: of several runs of the tree, one passing group run is enough"
landing "$(list \
  "$(tree_run 49331652496 workflow_dispatch legion-envoy-v38.4.2 "$landed" "$landed_tree" success "$passed_ci_ok")" \
  "$(gm77_run success "$passed_ci_ok")")"
check "starts nothing" "$(is "$out" "")"
check "and says what each run is" \
  "$(contains "$err" "2 ci[.]yaml run(s) were read: run 49331652496 on legion-envoy-v38.4.2 is on no merge-train group branch; run 49311924628 on force-march/gM77 passed with its ci-ok, and this push continues its landing of the merges over $gm77_base: tested\$")"

echo "case: the merge bot's landing of a pull request starts nothing"
# The push of #43's squash commit: no merge-group run and no group run tested it, and its pull
# request's head carries the App's passing merge-bot beside the gate workflow's.
bot_landing "$(list "$bot_pull")"
check "decides" "$(is "$status" 0)"
check "starts nothing" "$(is "$out" "")"
check "says what it read of the head and of its pull request" \
  "$(contains "$err" "^commit $bot_landed ($bot_subject): it is the head of no ci[.]yaml merge-group run and it carries no ci-ok check run; no ci[.]yaml run was read for its tree $bot_tree; 1 pull request(s) were read for it: pull request #43 was merged at it, the latest merge-bot check run from app 5341240 at its head $bot_head concluded success, and this push moved main to it from $bot_before: tested\$")"
check "says the push needs no run" \
  "$(contains "$err" "^this push's head is the squash commit of a pull request the merge bot landed: no run is started\$")"

echo "case: a native stack's landing by one merge-async, read at its top layer, starts nothing"
# One push from a64b6914 carries both layers. GitHub merges a stack's layers together or not at
# all, and refuses the call unless every layer's head carries the App's merge-bot, so the top
# layer's pull request answers for the layer under it.
run_bypass "$stack_landed" "$stack_subject" '[]' '[]' "$stack_tree" '[]' "$stack_before" "$stack_history" \
  "$(list "$(head_pull 41 2026-12-18T03:46:15Z "$stack_landed" "$stack_head" "$(list "$(merge_bot_run 154883761085 success "$merge_bot_app")")")")"
check "starts nothing" "$(is "$out" "")"
check "and says the push moved main to the top layer from under the lower one" \
  "$(contains "$err" "1 pull request(s) were read for it: pull request #41 was merged at it, the latest merge-bot check run from app 5341240 at its head $stack_head concluded success, and this push moved main to it from $stack_before: tested\$")"

echo "case: a direct push GitHub associates with no pull request starts a run"
bot_landing '[]'
check "starts a run" "$(is "$out" "dispatch $bot_landed")"
check "and says what it read" \
  "$(contains "$err" "^commit $bot_landed ($bot_subject): it is the head of no ci[.]yaml merge-group run and it carries no ci-ok check run; no ci[.]yaml run was read for its tree $bot_tree: not tested\$")"

echo "case: a pull request merged past the bot, whose head carries no merge-bot check run, starts a run"
bot_refused "$(list "$(head_pull 43 2026-12-18T03:50:55Z "$bot_landed" "$bot_head" '[]')")" \
  "1 pull request(s) were read for it: pull request #43 carries no merge-bot check run at its head $bot_head"

echo "case: a merge-bot success from another app starts a run"
# #43's head as the probe read it before the App posted: the gate workflow's merge-bot alone, from
# GitHub Actions. Main's ruleset refused that merge; one that got past the ruleset is untested.
bot_refused "$(list "$(head_pull 43 2026-12-18T03:50:55Z "$bot_landed" "$bot_head" \
  "$(list "$(merge_bot_run "$gate_check" success "$actions_app")")")")" \
  "1 pull request(s) were read for it: pull request #43 has 1 merge-bot check run(s) at its head $bot_head, success from app 15368: none from app 5341240"

echo "case: a merge-bot check run from the App that did not conclude success starts a run"
for conclusion in failure neutral cancelled ''; do
  bot_refused "$(list "$(head_pull 43 2026-12-18T03:50:55Z "$bot_landed" "$bot_head" \
    "$(list "$(merge_bot_run "$app_check" "$conclusion" "$merge_bot_app")")")")" \
    "1 pull request(s) were read for it: pull request #43 has 1 merge-bot check run(s) at its head $bot_head, ${conclusion:-not finished} from app 5341240: the latest from app 5341240 concluded ${conclusion:-not finished}"
done

echo "case: the App's latest merge-bot check run is what counts"
# A later run from the App is its later verdict on the head. A success the App answered with a
# failing run later, as a revoked check reads, starts a run; a failure it answered with a later
# success, as a re-tested head reads, starts nothing. Each pair is read in both input orders, the
# later run first and then the earlier one first, since the runs' order is their ids.
for order in later-first earlier-first; do
  revoked=("$(merge_bot_run $((app_check + 1)) failure "$merge_bot_app")" "$(merge_bot_run "$app_check" success "$merge_bot_app")")
  retested=("$(merge_bot_run $((app_check + 1)) success "$merge_bot_app")" "$(merge_bot_run "$app_check" failure "$merge_bot_app")")
  if [ "$order" = earlier-first ]; then
    revoked=("${revoked[1]}" "${revoked[0]}")
    retested=("${retested[1]}" "${retested[0]}")
  fi
  bot_refused "$(list "$(head_pull 43 2026-12-18T03:50:55Z "$bot_landed" "$bot_head" "$(list "${revoked[@]}")")")" \
    "1 pull request(s) were read for it: pull request #43 has 2 merge-bot check run(s) at its head $bot_head, success from app 5341240, failure from app 5341240: the latest from app 5341240 concluded failure"
  bot_landing "$(list "$(head_pull 43 2026-12-18T03:50:55Z "$bot_landed" "$bot_head" "$(list "${retested[@]}")")")"
  check "  a later success after a failure, listed $order, starts nothing" "$(is "$out" "")"
done

echo "case: a pull request merged at a commit that is not the push's head starts a run"
# A commit pushed on top of #43's landing, which GitHub associates with #43.
run_bypass "$bypassed" "fix(ci): an admin merge, pushed past the queue" '[]' '[]' "$untested_tree" '[]' "$bot_landed" \
  "$(jq -c --arg sha "$bypassed" --arg tree "$untested_tree" '[{sha: $sha, tree: $tree}] + .' <<<"$bot_history")" \
  "$(list "$bot_pull")"
check "starts a run" "$(is "$out" "dispatch $bypassed")"
check "and says where the pull request was merged" \
  "$(contains "$err" "1 pull request(s) were read for it: pull request #43 was merged at $bot_landed, not at it: not tested\$")"

echo "case: a pull request that is not merged starts a run"
# #44 open, its head already carrying the App's merge-bot. GitHub gives an open pull request a
# merge_commit_sha too, its test merge; here it names the push's head, so the merged state alone
# refuses it.
bot_refused "$(list "$(head_pull 44 '' "$bot_landed" 7fed8b6ea2479290fb43ad90b8d1e425b39bfdec \
  "$(list "$(merge_bot_run "$app_check" success "$merge_bot_app")")")")" \
  "1 pull request(s) were read for it: pull request #44 is not merged"

echo "case: a force-push back to an earlier landing of the bot starts a run"
# The push moves main from #45's squash commit back to #43's. The run it gets compares with the
# commit it moved main from, and so with what it removed.
bot_landing "$(list "$bot_pull")" "$bot_later"
check "starts a run" "$(is "$out" "dispatch $bot_landed")"
check "and says the push did not move main forward to the landing" \
  "$(contains "$err" "pull request #43 was merged at it, but this push did not move main forward to it: it moved main from $bot_later, which the head's first-parent history does not hold below it: not tested\$")"

echo "case: a head the merge queue tested is read as before, whatever its pull request carries"
run_bypass "$queued" "feat(daemon): the keeper retries the claim" \
  "$(list "$(mg_run "$queued" success)")" "$(list "$(ci_ok_run success)")" "$untested_tree" '[]' "$untested_base" \
  "$(jq -nc --arg sha "$queued" --arg tree "$untested_tree" '[{sha: $sha, tree: $tree}]')" \
  "$(list "$(head_pull 9816 2026-12-18T05:01:41Z "$queued" 3071db6a4ba134e1c310e1ef5722b0ebeeee6b1d '[]')")"
check "starts nothing" "$(is "$out" "")"
check "and says the queue tested it" \
  "$(contains "$err" "^this push's head was tested on the merge queue: no run is started\$")"

# The workflow's step itself, run as GitHub runs it (`bash --noprofile --norc -eo pipefail`), from a
# checkout that holds this decision and gh-read.sh, with a stand-in gh and git first on PATH. The
# stand-in gh records each call and answers each read the step makes of the push of #43's squash
# commit from the case's files: no merge-group run, no ci-ok, no dispatch run of its tree, #43 as
# GET /commits/{sha}/pulls serves it, and the merge-bot check runs at #43's head. It answers a read
# of pull requests that names no REST API version as the newest version does, without
# merge_commit_sha, and fails every call it has no answer for, a read at another commit among them.
step_dir="$work/step"
mkdir -p "$step_dir/checkout/.github/scripts" "$step_dir/bin" "$step_dir/runner"
cp "$script_dir/main-bypass-check.sh" "$script_dir/gh-read.sh" "$script_dir/ci-log-guard.sh" "$step_dir/checkout/.github/scripts/"
yq -r '.jobs[].steps[] | select(.env.HEAD_SHA != null) | .run' "$bypass_workflow" > "$step_dir/run.sh"
cat > "$step_dir/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
dir=$STAND_IN_DIR
printf '%s\n' "$*" >> "$dir/calls"
version='' filter='' words=()
while [ "$#" -gt 0 ]; do
  case $1 in
    -H) [[ $2 != X-GitHub-Api-Version:* ]] || version=${2#*: }; shift 2 ;;
    --jq) filter=$2; shift 2 ;;
    --paginate) shift ;;
    *) words+=("$1"); shift ;;
  esac
done
answer() { if [ -n "$filter" ]; then jq -c "$filter" "$1"; else cat "$1"; fi; }
refuse() { echo "gh: Bad Gateway (HTTP 502)" >&2; exit 1; }
repo=repos/cybermonklabs/legion
case "${words[*]}" in
  "run list "*) echo '[]' ;;
  "workflow run "*) printf '%s\n' "${words[*]}" >> "$dir/dispatched" ;;
  "api $repo/commits/$HEAD_SHA/check-runs?check_name=ci-ok&filter=all&per_page=100") answer "$dir/ci-ok.json" ;;
  "api $repo/actions/workflows/ci.yaml/runs?event=workflow_dispatch&status=success&created=>="*) answer "$dir/workflow-runs.json" ;;
  "api $repo/commits/$HEAD_SHA/pulls?per_page=100")
    [ ! -e "$dir/refuse-pulls" ] || refuse
    if [ "$version" = 2022-11-28 ]; then
      answer "$dir/pulls.json"
    else
      jq 'map(del(.merge_commit_sha))' "$dir/pulls.json" > "$dir/pulls-newest.json"
      answer "$dir/pulls-newest.json"
    fi ;;
  "api $repo/commits/$(cat "$dir/pull-head")/check-runs?check_name=merge-bot&filter=all&per_page=100")
    [ ! -e "$dir/refuse-checks" ] || refuse
    answer "$dir/merge-bot.json" ;;
  *) echo "stand-in gh: no answer for: $*" >&2; exit 1 ;;
esac
GH
cat > "$step_dir/bin/git" <<'GIT'
#!/usr/bin/env bash
set -euo pipefail
dir=$STAND_IN_DIR
case "$*" in
  "rev-parse --verify $HEAD_SHA^{tree}") cat "$dir/tree" ;;
  "fetch --quiet --no-tags --filter=tree:0 --depth=100 origin $HEAD_SHA") ;;
  "log --first-parent -n 100 --format=%H %T $HEAD_SHA") cat "$dir/history" ;;
  *) echo "stand-in git: no answer for: $*" >&2; exit 1 ;;
esac
GIT
chmod +x "$step_dir/bin/gh" "$step_dir/bin/git"
printf '%s\n' '{"total_count": 0, "check_runs": []}' > "$step_dir/ci-ok.json"
printf '%s\n' '{"total_count": 0, "workflow_runs": []}' > "$step_dir/workflow-runs.json"
printf '%s\n' "$bot_tree" > "$step_dir/tree"
jq -r '.[] | "\(.sha) \(.tree)"' <<<"$bot_history" > "$step_dir/history"
printf '%s\n' "$bot_head" > "$step_dir/pull-head"
jq -n --arg merge "$bot_landed" --arg head "$bot_head" --arg base "$bot_before" \
  '[{number: 43, state: "closed", title: "test: INFRA-7964 direct-route probe P",
     merged_at: "2026-12-18T03:50:55Z", merge_commit_sha: $merge,
     head: {ref: "direct-probe-7964-034646/P", sha: $head}, base: {ref: "main", sha: $base}}]' > "$step_dir/bot-pulls.json"
jq -n --arg head "$bot_head" --argjson gate "$gate_check" --argjson app "$app_check" \
  '{total_count: 2, check_runs: [
     {id: $gate, name: "merge-bot", head_sha: $head, status: "completed", conclusion: "success",
      app: {id: 15368, slug: "github-actions"}},
     {id: $app, name: "merge-bot", head_sha: $head, status: "completed", conclusion: "success",
      app: {id: 5341240, slug: "legion-implementer"}}]}' > "$step_dir/merge-bot.json"

# step_run [<pull requests file>]: the step on the push of #43's squash commit from 9e912699, with
# #43 as GitHub serves it unless the case gives another answer.
step_run() {
  cp "${1-$step_dir/bot-pulls.json}" "$step_dir/pulls.json"
  rm -f "$step_dir/calls" "$step_dir/dispatched"
  : > "$step_dir/summary"
  set +e
  (cd "$step_dir/checkout" && PATH="$step_dir/bin:$PATH" STAND_IN_DIR="$step_dir" GH_TOKEN=stand-in \
    GITHUB_REPOSITORY=cybermonklabs/legion GITHUB_REF_NAME=main RUNNER_TEMP="$step_dir/runner" \
    GITHUB_STEP_SUMMARY="$step_dir/summary" JOB_TIMEOUT_MINUTES=10 HEAD_SHA=$bot_landed \
    HEAD_MESSAGE=$bot_subject BASE_SHA=$bot_before timeout 120 bash --noprofile --norc -eo pipefail "$step_dir/run.sh") \
    > "$step_dir/out" 2> "$step_dir/err"
  status=$?
  set -e
  err=$(cat "$step_dir/err")
  dispatched=$(cat "$step_dir/dispatched" 2> /dev/null || true)
}

echo "case: the workflow's step reads the head's pull request, and the merge bot's landing starts no run"
step_run
check "the step passes" "$(is "$status" 0)"
check "starts no run" "$(is "$dispatched" "")"
check "and its summary says the merge bot landed the head" \
  "$(contains "$(cat "$step_dir/summary")" "^- this push's head is the squash commit of a pull request the merge bot landed: no run is started\$")"
check "and its log holds that reasoning on standard error" \
  "$(contains "$err" "^this push's head is the squash commit of a pull request the merge bot landed: no run is started\$")"
check "and the summary holds no line of the reasoning's blocks' markers" \
  "$(is "$(grep -cE '^- (::|$)' "$step_dir/summary")" 0)"

echo "case: the workflow's step starts ci.yaml for a head GitHub associates with no pull request"
# The control of the case above: the same stand-ins record the dispatch an untested push gets.
printf '%s\n' '[]' > "$step_dir/no-pulls.json"
step_run "$step_dir/no-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "and starts ci.yaml on main, measured from the commit before the push" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$bot_before")"

echo "case: a failed read of the head's pull requests ends the step and starts no run"
touch "$step_dir/refuse-pulls"
step_run
rm "$step_dir/refuse-pulls"
check "the step fails" "$(if [ "$status" -ne 0 ]; then echo true; else echo false; fi)"
check "starts no run" "$(is "$dispatched" "")"
check "and gh's words are in its log" "$(contains "$err" '^gh: Bad Gateway (HTTP 502)$')"

echo "case: a failed read of a pull request's check runs ends the step and starts no run"
touch "$step_dir/refuse-checks"
step_run
rm "$step_dir/refuse-checks"
check "the step fails" "$(if [ "$status" -ne 0 ]; then echo true; else echo false; fi)"
check "starts no run" "$(is "$dispatched" "")"
check "and gh's words are in its log" "$(contains "$err" '^gh: Bad Gateway (HTTP 502)$')"

summary "the main bypass check's decision"
