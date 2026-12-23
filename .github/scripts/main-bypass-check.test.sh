#!/usr/bin/env bash
# Tests for `main-bypass-check.sh`: whether the head of a push to main reached it untested, and
# whether the bypass check must start a run of ci.yaml for it.
#
# main-bypass-check.sh reads only its environment, so each case hands it the head `github.event`
# would carry for a push of its own — its sha, its whole message and the commit before the push —
# the merge-group runs `gh run list` would give at that head, the ci-ok check runs the check-runs
# read would give, the tree the head names and its first-parent history, and the ci.yaml runs of
# that tree the workflow's reads would give, each with the ci-ok check runs of its own check
# suite, its dispatch inputs and its head's first-parent history, the pull requests GitHub
# associates with the head, and the run named by its Train-Run trailer with its landing proof.
# The fixtures carry the real shapes: 40-character shas, whole commit messages with their bodies,
# and the fields of each read; the merge-train cases carry the runs, inputs, commits and trees of
# real landings, the merge-bot cases those of the merge bot's real landings, and the train-squash
# cases group 77's real run, its merges' parents and a member's real squash. The script under
# test is the file CI runs, and every case runs it under `timeout`, so a decision that hung would
# fail its case instead of hanging the job.
#
# The runs and checks a case hands the decision are the push's head's alone, and the merge-bot
# check runs at the heads of the pull requests GitHub associates with it, because it reads none
# at another commit of the push.
#
# Run from anywhere: .github/scripts/main-bypass-check.test.sh
# CI runs it as //.github/scripts:main_bypass_check_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

part=${1:-all}
case "$part" in
  --list-parts) printf '%s\n' recorded real-git; exit 0 ;;
  all|recorded|real-git) ;;
  *) printf 'unknown main bypass test part: %s\n' "$part" >&2; exit 2 ;;
esac

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# The most commits the workflow reads of a run head's history, as its step's env names it: the
# decision and the cases read the one number.
train_limit=$(yq -r '.jobs[].steps[] | select(.env.HEAD_SHA != null) | .env.TRAIN_HISTORY_LIMIT' \
  "$script_dir/../workflows/main-bypass-check.yaml")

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
# [<its inputs> [<its head's history> [<its attempts> [<its latest attempt's jobs>]]]]: one
# run of TREE_RUNS, as the workflow builds it. The inputs default to null and the history to [],
# as for a run whose artifact and head the workflow could not read. A dispatch of a force-march/
# branch has one attempt, which sjawhar started, as each group run of these fixtures had, unless
# the case gives others; any other run's attempts are [], as the workflow reads none. The latest
# jobs default to null, as the workflow reads them only for a run of more than one attempt.
tree_run() {
  local attempts='[]'
  if [ "$2" = workflow_dispatch ] && [[ $3 == force-march/* ]]; then
    attempts='[{"actor": "sjawhar"}]'
  fi
  jq -n --argjson id "$1" --arg event "$2" --arg branch "$3" --arg head "$4" --arg tree "$5" \
    --arg conclusion "$6" --argjson ci_ok "$7" --argjson inputs "${8-null}" --argjson history "${9-[]}" \
    --argjson attempts "${10-$attempts}" --argjson jobs "${11-null}" \
    '{id: $id, event: $event, headBranch: $branch, headSha: $head, treeId: $tree,
      conclusion: (if $conclusion == "" then null else $conclusion end), ciOk: $ci_ok,
      inputs: $inputs, attempts: $attempts, latestJobs: $jobs, history: $history}'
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

# head_pull <number> <merged at> <merge commit sha> <head sha> <its merge-bot check runs> [<its
# head's parents>]: one pull request of HEAD_PULLS, as the workflow builds it from GitHub's pull
# requests of the push's head, the check runs at each one's head and that head's parents, [] for
# a head GitHub no longer serves. An empty merged at or merge commit is null, as GitHub gives them
# for a pull request that is not merged.
head_pull() {
  jq -n --argjson number "$1" --arg merged "$2" --arg merge "$3" --arg head "$4" --argjson bot "$5" \
    --argjson parents "${6-[]}" \
    '{number: $number, mergedAt: (if $merged == "" then null else $merged end),
      mergeCommitSha: (if $merge == "" then null else $merge end), headSha: $head, mergeBot: $bot,
      headParents: $parents}'
}
# #43 as GitHub served it after its merge, with both merge-bot check runs of its head: the gate
# workflow's, then the App's.
gate_check=154884094172
app_check=154885661292
bot_pull=$(head_pull 43 2026-12-18T03:50:55Z "$bot_landed" "$bot_head" \
  "$(list "$(merge_bot_run "$gate_check" success "$actions_app")" "$(merge_bot_run "$app_check" success "$merge_bot_app")")")

# run_bypass <head sha> <message> <RUNS> <CI_OK> [<HEAD_TREE> [<TREE_RUNS> [<BASE_SHA>
# [<HEAD_HISTORY> [<HEAD_PULLS> [<TRAIN_RUN>]]]]]]: the tree defaults to one no run names, the
# runs of it to none, the commit before the push to one no case names, the head's history to the
# head alone, its pull requests to none, and the run its Train-Run trailer names to none.
run_bypass() {
  local tree=${5-$untested_tree} main
  main=${8-$(jq -nc --arg sha "$1" --arg tree "$tree" '[{sha: $sha, tree: $tree}]')}
  printf '%s\n' "${6-[]}" > "$work/tree-runs.json"
  printf '%s\n' "$main" > "$work/head-history.json"
  printf '%s\n' "${9-[]}" > "$work/head-pulls.json"
  jq -c --slurpfile main "$work/head-history.json" --arg message "$2" --arg tree "$tree" '
    (if type == "object" and (has("headTree") | not) then .headTree = $tree else . end) |
    if type == "object" and (.history | type) == "array" and (has("memberEvidence") | not) then
      ([$main[0][].sha]) as $main_shas |
      (.history | map(.sha)) as $history_shas |
      (first($history_shas[] | select(IN($main_shas[]))) // "") as $base |
      ($history_shas | index($base)) as $i |
      ([$message | split("\n")[] | capture("^Train-Member: #[0-9]+ (?<member>[0-9a-f]{40})$") | .member] | first) as $member |
      .memberEvidence = (if $i != null and any(.history[0:$i][]; any(.parents[1:][]; . == $member))
        then {base: $base, member: $member, contiguous: true} else null end)
    else . end
  ' <<<"${10-null}" > "$work/train-run.json"
  set +e
  out=$(HEAD_SHA=$1 HEAD_MESSAGE=$2 RUNS=$3 CI_OK=$4 HEAD_TREE=$tree \
    TREE_RUNS_FILE="$work/tree-runs.json" BASE_SHA=${7-$untested_base} HEAD_HISTORY_FILE="$work/head-history.json" \
    HEAD_PULLS_FILE="$work/head-pulls.json" TRAIN_RUN_FILE="$work/train-run.json" TRAIN_HISTORY_LIMIT="$train_limit" \
    timeout 60 "$script_dir/main-bypass-check.sh" 2>"$work/err")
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

# bot_landing <HEAD_PULLS>: the push of #43's trailer-free squash commit.
bot_landing() {
  run_bypass "$bot_landed" "$bot_subject" '[]' '[]' "$bot_tree" '[]' "$bot_before" "$bot_history" "$1"
}

# What the reasoning says of the default tree, which no run names.
no_tree_run="no ci[.]yaml run was read for its tree $untested_tree"
bypass_workflow="$script_dir/../workflows/main-bypass-check.yaml"

if [[ "$part" != real-git ]]; then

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

echo "case: an unfinished merge-group run cannot borrow a passing ci-ok"
run_bypass "$queued" 'fix: unfinished merge group' \
  "$(list "$(mg_run "$queued" success | jq -c '.conclusion = null')")" \
  "$(list "$(ci_ok_run success)")"
check "a missing merge-group verdict dispatches" "$(is "$out" "dispatch $queued")"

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
printf '%s\n' '[]' > "$work/head-pulls.json"
set +e
HEAD_SHA=$bot_landed HEAD_MESSAGE='feat: one' RUNS='[]' CI_OK='[]' HEAD_TREE=$bot_tree BASE_SHA=$bot_before \
  HEAD_HISTORY_FILE="$work/head-history.json" TREE_RUNS_FILE="$work/tree-runs.json" \
  HEAD_PULLS_FILE="$work/head-pulls.json" timeout 60 "$script_dir/main-bypass-check.sh" > /dev/null 2> "$work/err"
status=$?
set -e
err=$(cat "$work/err")
check "no TRAIN_RUN_FILE fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" '^::error::main-bypass-check.sh needs TRAIN_RUN_FILE in its environment$')"
run_bypass "$bot_landed" 'feat: one' '[]' '[]' "$bot_tree" '[]' "$bot_before" "$bot_history" '[]' '[{"id": 1}]'
check "a TRAIN_RUN_FILE that holds no run fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" "^::error::TRAIN_RUN_FILE does not contain null or one run with its ci-ok check runs and its head's history of commits and their parents\$")"
run_bypass "$bot_landed" 'feat: one' '[]' '[]' "$bot_tree" '[]' "$bot_before" "$bot_history" '[]' \
  "$(jq -nc --arg sha "$bot_landed" '{id: 1, history: [{sha: $sha, tree: $sha}]}')"
check "a TRAIN_RUN_FILE whose history names no parents fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" "^::error::TRAIN_RUN_FILE does not contain null or one run with its ci-ok check runs and its head's history of commits and their parents\$")"
run_bypass "$bot_landed" 'feat: one' '[]' '[]' "$bot_tree" '[]' "$bot_before" "$bot_history" '[]' \
  '{"id": 1, "headBranch": 5, "ciOk": [], "history": []}'
check "a TRAIN_RUN_FILE whose branch is no string fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" "^::error::TRAIN_RUN_FILE does not contain null or one run with its ci-ok check runs and its head's history of commits and their parents\$")"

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
# Only the ancestry check of a previous dispatch may use the compare API.
walked=$(yq -r '.jobs[].steps[] | select(has("run")) | .run' "$bypass_workflow" |
  grep -E 'event\.commits|/compare/' |
  grep -vF "compare/\$started_head...\$sha?per_page=1\" --jq '.merge_base_commit.sha'" || true)
check "and no run: step enumerates the push's commits" "$(is "$walked" "")"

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
printf '%s\n' null > "$work/train-run.json"
set +e
out=$(HEAD_SHA=$landed HEAD_MESSAGE=$landed_subject RUNS='[]' CI_OK='[]' HEAD_TREE=$landed_tree \
  BASE_SHA=$landed_before HEAD_HISTORY_FILE="$work/head-history.json" TREE_RUNS_FILE="$work/tree-runs.json" \
  HEAD_PULLS_FILE="$work/head-pulls.json" TRAIN_RUN_FILE="$work/train-run.json" TRAIN_HISTORY_LIMIT="$train_limit" \
  timeout 60 "$script_dir/main-bypass-check.sh" 2>"$work/err")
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

echo "case: a group run one attempt of which another account started does not count"
# sjawhar's dispatch, whose test-arm64 leg failed; a re-run of the failed jobs that
# legion-implementer[bot] started, on which the `if:` of each test job and of ci-ok reads that
# account and skips; and sjawhar's re-run of one test-x86_64 leg, which runs ci-ok again over the
# skipped test-arm64. The run concludes success with a passing ci-ok (dispatch) and its first
# attempt's inputs.
# gm77_attempts <attempts> [<test jobs>]: the group 77 run, passed, with those attempts.
gm77_attempts() {
  tree_run 49311924628 workflow_dispatch force-march/gM77 "$group_head" "$landed_tree" success "$passed_ci_ok" \
    "$gm77_inputs" "$group_history_77" "$1" "${2-null}"
}
# attempts <account>...: those attempts, the first first.
attempts() { printf '%s\n' "$@" | jq -nRc '[inputs | {actor: .}]'; }
# test_jobs <name>:<conclusion>...: those jobs of the latest attempt.
test_jobs() { printf '%s\n' "$@" | jq -nRc '[inputs | capture("^(?<name>.*):(?<conclusion>[a-z]+)$")]'; }
passed_legs=$(test_jobs 'test-arm64 (1):success' 'test-x86_64 (1):success' 'test-browser (1):success')
not_counted "$(gm77_attempts "$(attempts sjawhar 'legion-implementer[bot]' sjawhar)" "$passed_legs")" \
  "run 49311924628 on force-march/gM77 has attempt 2 of 3 started by legion-implementer.bot., for whom ci-route.sh does not route it as the train"
not_counted "$(gm77_attempts '[]')" \
  "run 49311924628 on force-march/gM77 has no attempts read, and so no account that started them"
# The control: a re-run the other train account started, whose test jobs all passed.
landing "$(list "$(gm77_attempts "$(attempts sjawhar 'sjawhar-agent[bot]')" "$passed_legs")")"
check "  a re-run by the other train account decides" "$(is "$status" 0)"
check "  starts nothing" "$(is "$out" "")"
check "  and counts the run" \
  "$(contains "$err" "run 49311924628 on force-march/gM77 passed with its ci-ok, and this push continues its landing of the merges over $gm77_base: tested\$")"

echo "case: a re-run group run whose latest attempt holds a test job that did not pass does not count"
# sjawhar's dispatch, cancelled after targets passed, while a test-arm64 leg had not started: that
# leg is skipped once the cancel makes its `!cancelled()` false. sjawhar's re-run of one
# test-x86_64 leg runs ci-ok again over the skipped leg, and the run concludes success. Any
# attempt before the last, whatever its conclusion, can leave a job the re-run keeps.
reran=$(attempts sjawhar sjawhar)
not_counted "$(gm77_attempts "$reran" "$(test_jobs 'test-arm64 (1):skipped' 'test-x86_64 (1):success' 'test-browser (1):success')")" \
  "run 49311924628 on force-march/gM77 has 2 attempts, and of its latest attempt's test jobs test-arm64 (1) concluded skipped"
not_counted "$(gm77_attempts "$reran" "$(test_jobs 'test-arm64 (1):success' 'test-x86_64 (1):success' 'test-browser (1):cancelled')")" \
  "run 49311924628 on force-march/gM77 has 2 attempts, and of its latest attempt's test jobs test-browser (1) concluded cancelled"
not_counted "$(gm77_attempts "$reran")" \
  "run 49311924628 on force-march/gM77 has 2 attempts, and no test job of its latest attempt was read"
# Jobs whose class ci-route.sh does not let a dispatch name are no test jobs: a latest attempt of
# those alone holds no test job.
not_counted "$(gm77_attempts "$reran" "$(test_jobs 'targets:success' 'daily-report:skipped' 'ci-ok (dispatch):success')")" \
  "run 49311924628 on force-march/gM77 has 2 attempts, and no test job of its latest attempt was read"
# The control: a re-run whose every test job passed, beside jobs that are no test jobs and did not
# pass, one of them named by its unexpanded expression as GitHub lists a skipped job's.
landing "$(list "$(gm77_attempts "$reran" "$(jq -c '. + [
  {name: "daily-report", conclusion: "skipped"},
  {name: "(github.event_name == '"'merge_group'"') && '"'private-names'"' || '"'private-names (not run)'"'", conclusion: "skipped"},
  {name: "ci-ok (dispatch)", conclusion: "failure"}]' <<<"$passed_legs")")")"
check "  every test job passed: decides" "$(is "$status" 0)"
check "  starts nothing" "$(is "$out" "")"
check "  and counts the run" \
  "$(contains "$err" "run 49311924628 on force-march/gM77 passed with its ci-ok, and this push continues its landing of the merges over $gm77_base: tested\$")"

echo "case: a group run dispatched with no migration-base does not count"
# The inputs of the control run 49133633678 on force-march/i8778-control-h3-0762f1d3, one of the
# runs that ran only changes and ci-ok (dispatch).
not_counted "$(gm77_run success "$passed_ci_ok" '{"formal-models-deep": "false", "round-trips": "default"}')" \
  "run 49311924628 on force-march/gM77 was dispatched with no migration-base, the commit its group was built on"
not_counted "$(gm77_run success "$passed_ci_ok" '{"migration-base":"not-a-commit"}')" \
  "run 49311924628 on force-march/gM77 does not name a valid migration-base"
not_counted "$(gm77_run success "$passed_ci_ok" | jq -c '.history[0].tree = ""')" \
  "run 49311924628 on force-march/gM77 does not have complete commit and tree IDs for its staged history"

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

echo "case: the merge bot's App check alone cannot suppress main CI"
bot_landing "$(list "$bot_pull")"
check "decides" "$(is "$status" 0)"
check "a trailer-free bot squash dispatches main CI" "$(is "$out" "dispatch $bot_landed")"

echo "case: a trailer-free stack cannot use an App check as staging evidence"
run_bypass "$stack_landed" "$stack_subject" '[]' '[]' "$stack_tree" '[]' "$stack_before" "$stack_history" \
  "$(list "$(head_pull 41 2026-12-18T03:46:15Z "$stack_landed" "$stack_head" "$(list "$(merge_bot_run 154883761085 success "$merge_bot_app")")")")"
check "without a claim the stack dispatches main CI" "$(is "$out" "dispatch $stack_landed")"

echo "case: a direct push GitHub associates with no pull request starts a run"
bot_landing '[]'
check "starts a run" "$(is "$out" "dispatch $bot_landed")"
check "and says what it read" \
  "$(contains "$err" "^commit $bot_landed ($bot_subject): it is the head of no ci[.]yaml merge-group run and it carries no ci-ok check run; no ci[.]yaml run was read for its tree $bot_tree: not tested\$")"

echo "case: a head the merge queue tested is read as before, whatever its pull request carries"
run_bypass "$queued" "feat(daemon): the keeper retries the claim" \
  "$(list "$(mg_run "$queued" success)")" "$(list "$(ci_ok_run success)")" "$untested_tree" '[]' "$untested_base" \
  "$(jq -nc --arg sha "$queued" --arg tree "$untested_tree" '[{sha: $sha, tree: $tree}]')" \
  "$(list "$(head_pull 9816 2026-12-18T05:01:41Z "$queued" 3071db6a4ba134e1c310e1ef5722b0ebeeee6b1d '[]')")"
check "starts nothing" "$(is "$out" "")"
check "and says the queue tested it" \
  "$(contains "$err" "^this push's head was tested on the merge queue: no run is started\$")"

# Group 77's run as rule D reads it, for the squash commits of its members: run 49311924628 as
# GitHub serves it at actions/runs/49311924628, the ci-ok (dispatch) of its check suite, which
# concluded success, and the first 38 commits of its head's first-parent history with their
# parents, as `git log --first-parent --format='%H %P'` gave them
# (testdata/main-bypass-check/gm77-group-parents.txt): the group's 37 merges, each with a member's
# head as its second parent, over fd466c8e, which main holds. Row 1 of the landing is c5989903,
# #9490's squash commit, whose head 0b4d29c8 is the second parent of the group's merge 3363daf9,
# and its push moved main from row 2's commit. The landing predates the trailers, so the cases
# write them under #9490's own message as the merge bot does.
train_parents_77=$(jq -nRc '[inputs | split(" ") | map(select(. != "")) | {sha: .[0], parents: .[1:]}]' \
  < "$script_dir/testdata/main-bypass-check/gm77-group-parents.txt")
member_landed=$(cell 1 1)
member_tree=$(cell 1 3)
member_before=$(cell 2 1)
member_head=0b4d29c83db363f84e0043b2374258e7a39f994c
member_subject="fix(cipher/helper): the refresh loop no longer loses a login's reschedule or reads a stale one (#9490)"
main_history_member=$(awk -F'\t' 'NR > 1 { print $1 " " $3 }' "$landing_rows" | as_history)
# #9490 as GitHub associates it with c5989903: merged at it from 0b4d29c8, with no merge-bot check
# run at that head.
member_pull=$(head_pull 9490 2026-12-14T15:39:10Z "$member_landed" "$member_head" '[]')

# trailers <run id> [<member head> [<pull request>]]: the two trailers the merge bot writes for
# #9490's squash.
trailers() { printf 'Train-Run: %s\nTrain-Member: #%s %s' "$1" "${3-9490}" "${2-$member_head}"; }

# member_message <trailer lines>: #9490's squash commit's message on main, its own trailer and
# then those.
member_message() {
  printf '%s\n\nCo-authored-by: Sami Jawhar <sami@thecybermonk.com>\n%s\n' "$member_subject" "$1"
}

# train_run <id> <workflow path> <event> <branch> <triggering actor> <conclusion> [<head
# history> [<its ci-ok check runs> [<its inputs> [<its attempts> [<its latest attempt's
# jobs>]]]]]: one TRAIN_RUN, as the workflow builds it from the run's read, its ci-ok read, its
# head's history and, for a dispatch of a force-march/ branch, its event-fields artifact and its
# attempts: at group 77's head, with that head's history, a passing ci-ok of the name its event
# gives ci-ok and, for such a dispatch, group 77's inputs and one attempt, the triggering actor's,
# unless the case gives others. Any other run's inputs are null and its attempts [], as the
# workflow reads neither; the latest jobs default to null, as the workflow reads them only for a run
# of more than one attempt. An empty conclusion is null, as GitHub gives it for a run that has not
# finished.
train_run() {
  local ci_ok inputs=null attempts='[]'
  if [ "$3" = push ]; then
    ci_ok='[{"name": "ci-ok", "conclusion": "success"}]'
  else
    ci_ok=$passed_ci_ok
  fi
  if [ "$3" = workflow_dispatch ] && [[ $4 == force-march/* ]]; then
    inputs=$gm77_inputs
    attempts=$(jq -nc --arg actor "$5" '[{actor: $actor}]')
  fi
  jq -nc --argjson id "$1" --arg path "$2" --arg event "$3" --arg branch "$4" --arg actor "$5" \
    --arg conclusion "$6" --arg head "$group_head" --argjson history "${7-$train_parents_77}" \
    --argjson ci_ok "${8-$ci_ok}" --argjson inputs "${9-$inputs}" --argjson attempts "${10-$attempts}" \
    --argjson jobs "${11-null}" \
    '{id: $id, path: $path, event: $event, headBranch: $branch, headSha: ($history[0].sha // $head),
      conclusion: (if $conclusion == "" then null else $conclusion end), triggeringActor: $actor,
      ciOk: $ci_ok, inputs: $inputs, attempts: $attempts, latestJobs: $jobs, history: $history}'
}
gm77_train=$(train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 sjawhar success)
# A staging push run, assembled: the id, branch, event and actor GitHub served on 2026-12-19 for
# run 49673787694, the merge bot's push of an automation/merge-bot/ branch, with a success, a
# passing ci-ok and group 77's history in place of that run's failure and head. No staging push
# run of ci.yaml had passed when these cases were written. It stands for a tree the merge bot
# pushes there that merges each member head, as a train does; the staging the merge bot's own
# code builds commits each member as a squash of its own, with no merge, and never meets part 19.
staging_branch=automation/merge-bot/01a27c07-68e6-7ac9-abde-a0cf119e0427/1
staging_train=$(train_run 49673787694 .github/workflows/ci.yaml push "$staging_branch" 'sjawhar-agent[bot]' success)

echo "case: a merge-bot App verdict cannot mask a push after the tested base"
bot_intervening=9d7acec192b7a0f9a070f63ae671af1cfa38b3f0
bot_stale_run=$(jq -c --arg base "$bot_before" --arg member "$bot_head" '
  .history = [{sha: .headSha, parents: [$base]}, {sha: $base, parents: []}] |
  .memberEvidence = {base: $base, member: $member, contiguous: false}
' <<<"$staging_train")
run_bypass "$bot_landed" "$bot_subject"$'\n\n'"$(printf 'Train-Run: 49673787694\nTrain-Member: #43 %s' "$bot_head")" \
  '[]' '[]' "$bot_tree" '[]' "$bot_intervening" \
  "$(jq -c --arg sha "$bot_intervening" --arg tree "$untested_tree" '.[0:1] + [{sha: $sha, tree: $tree}] + .[1:]' <<<"$bot_history")" \
  "$(list "$bot_pull")" "$bot_stale_run"
check "the stale bot squash dispatches" "$(is "$out" "dispatch $bot_landed")"
check "the unrelated push broke the landing proof" "$(contains "$err" 'not a continuous landing of that run')"

# member_push <message> <TRAIN_RUN> [<BASE_SHA> [<HEAD_HISTORY> [<HEAD_PULLS>]]]: the push of
# #9490's squash commit, which no merge-group run, no run of its tree and no merge-bot landing
# tested, from row 2's commit and with #9490 as GitHub associates it with the commit unless the
# case says otherwise.
member_push() {
  run_bypass "$member_landed" "$1" '[]' '[]' "$member_tree" '[]' "${3-$member_before}" \
    "${4-$main_history_member}" "${5-$(list "$member_pull")}" "$2"
}

# member_refused <message> <TRAIN_RUN> <what the reasoning says of its trailers> [<HEAD_PULLS>]:
# the push of #9490's squash commit starts a run, and the reasoning says why its trailers do not
# count.
member_refused() {
  member_push "$1" "$2" "$member_before" "$main_history_member" "${4-$(list "$member_pull")}"
  check "  starts a run" "$(is "$out" "dispatch $member_landed")"
  check "  and says why its trailers do not count" "$(contains "$err" "; its message $3: not tested\$")"
}

# What the reasoning says of #9490's pull request, which the merge bot's route does not count.
member_pull_said="1 pull request(s) were read for it"

echo "case: the squash of a member that a passing train dispatch merged starts nothing"
member_push "$(member_message "$(trailers 49311924628)")" "$gm77_train"
check "decides" "$(is "$status" 0)"
check "starts nothing" "$(is "$out" "")"
check "says what it read of the head, of its pull request and of the run its trailers name" \
  "$(contains "$err" "^commit $member_landed ($member_subject): it is the head of no ci[.]yaml merge-group run and it carries no ci-ok check run; no ci[.]yaml run was read for its tree $member_tree; $member_pull_said; its message names pull request #9490, which GitHub merged at it from head $member_head, and run 49311924628 on force-march/gM77, which concluded success and merged that head above $gm77_base, its first commit on main, and this push moved main to it from $member_before: tested\$")"
check "names the rule, the pull request, its head and the run" \
  "$(contains "$err" "^this push's head is the squash commit of pull request #9490 from its head $member_head, which run 49311924628 on force-march/gM77 merged and passed, as the head's Train-Run and Train-Member trailers name them: no run is started\$")"

echo "case: a member proof above a different main base does not suppress CI"
member_push "$(member_message "$(trailers 49311924628)")" \
  "$(jq -c --arg base "$member_before" --arg member "$member_head" \
    '.memberEvidence = {base: $base, member: $member}' <<<"$gm77_train")"
check "the proof must name the common base" "$(is "$out" "dispatch $member_landed")"

echo "case: the squash of a member that a passing staging push merged starts nothing"
member_push "$(member_message "$(trailers 49673787694)")" "$staging_train"
check "starts nothing" "$(is "$out" "")"
check "names the staging's run" \
  "$(contains "$err" "^this push's head is the squash commit of pull request #9490 from its head $member_head, which run 49673787694 on $staging_branch merged and passed, as the head's Train-Run and Train-Member trailers name them: no run is started\$")"

echo "case: unproved staged head and merge time cannot suppress CI"
for bad_head in '.headSha = null' '.headSha = ""' '.headSha = "bad-sha"'; do
  member_push "$(member_message "$(trailers 49673787694)")" "$(jq -c "$bad_head" <<<"$staging_train")"
  check "an unproved staged head starts CI: $bad_head" "$(is "$out" "dispatch $member_landed")"
done
member_push "$(member_message "$(trailers 49673787694)")" "$staging_train" "$member_before" "$main_history_member" \
  "$(list "$(jq -c '.mergedAt = ""' <<<"$member_pull")")"
check "an empty merge time cannot stand for a landed member" "$(is "$out" "dispatch $member_landed")"

# Train batch 10 (#10632), whose run 50439219168 on force-march/b10 passed with its ci-ok
# (dispatch), merged its 64 members in one octopus merge, 72ec7882: its first parent is main's
# 08b377c8, and its other 64 parents are the members' heads
# (testdata/main-bypass-check/b10-group-parents.txt). #10390's head 6e03326c is its third parent.
# #10390's squash d9b7ebec landed 35 commits above 08b377c8, from bca3e56c
# (testdata/main-bypass-check/b10-main-history.txt, main's first-parent history from d9b7ebec).
# The run's inputs are its event-fields artifact's, which names no job.
b10_landed=d9b7ebecb6c5b8305b12227c11b12356637766fa
b10_tree=7bbd2250323db78043a582662aad48e086a33468
b10_before=bca3e56cac36fd0fd5030a9fd18e43f53a11ffce
b10_member=6e03326ccdcaa20de9159f32d67aa400a90b25bc
b10_subject="test(envoy): the recreated-bucket store tests run Rewatch beside their cache gates, so a gate the old watcher takes cannot hold it to the timeout (#10390)"
b10_main=$(as_history < "$script_dir/testdata/main-bypass-check/b10-main-history.txt")
b10_train=$(train_run 50439219168 .github/workflows/ci.yaml workflow_dispatch force-march/b10 'sjawhar-agent[bot]' success \
  "$(jq -nRc '[inputs | split(" ") | map(select(. != "")) | {sha: .[0], parents: .[1:]}]' \
    < "$script_dir/testdata/main-bypass-check/b10-group-parents.txt")" |
  jq -c '.headSha = "72ec7882e1882eed45c34783292f0680db7927bc"
    | .inputs = {"fresh": "false", "daily-comparison": "false", "merge-bot-staging": "false"}')
# #10390 as GitHub associates it with d9b7ebec: merged at it from 6e03326c.
b10_pull=$(head_pull 10390 2026-12-19T06:55:02Z "$b10_landed" "$b10_member" '[]')
# b10_message <member head> [<pull request>]: #10390's squash commit's message on main, with the
# trailers naming run 50439219168 and that member under its own.
b10_message() {
  printf '%s\n\nTrain batch 10 (https://github.com/cybermonklabs/legion/pull/10632) lands this pull request by itself, at its approved head %s.\n\nDispatch: INFRA-7852\nTrain-Run: 50439219168\nTrain-Member: #%s %s\n' \
    "$b10_subject" "$b10_member" "${2-10390}" "$1"
}
# b10_push <message> [<HEAD_PULLS>]: the push of #10390's squash commit from bca3e56c, with #10390
# as GitHub associates it with the commit unless the case says otherwise.
b10_push() {
  run_bypass "$b10_landed" "$1" '[]' '[]' "$b10_tree" '[]' "$b10_before" "$b10_main" "${2-$(list "$b10_pull")}" "$b10_train"
}

echo "case: the squash of a member that a passing octopus merge merged starts nothing"
b10_push "$(b10_message "$b10_member")"
check "decides" "$(is "$status" 0)"
check "starts nothing" "$(is "$out" "")"
check "names the rule, the pull request, its head and the run" \
  "$(contains "$err" "^this push's head is the squash commit of pull request #10390 from its head $b10_member, which run 50439219168 on force-march/b10 merged and passed, as the head's Train-Run and Train-Member trailers name them: no run is started\$")"
# The octopus's first parent, main's commit, named as the member, under a pull request GitHub
# merged at the squash from it, as if one were.
b10_push "$(b10_message 08b377c8d86b79a5046e28de4d79d201faa38d02)" \
  "$(list "$(head_pull 10390 2026-12-19T06:55:02Z "$b10_landed" 08b377c8d86b79a5046e28de4d79d201faa38d02 '[]')")"
check "  the octopus's first parent, main's commit, as the member starts a run" "$(is "$out" "dispatch $b10_landed")"
check "  and the reasoning says why" \
  "$(contains "$err" "member #10390 08b377c8d86b79a5046e28de4d79d201faa38d02, which no merge in that run's history above 08b377c8d86b79a5046e28de4d79d201faa38d02, its first commit on main, has as a parent other than its first: not tested\$")"

echo "case: a squash whose Train-Member is not the pull request GitHub merged at it starts a run"
# The real squash of #9490 and its real run, under another pull request's number.
member_refused "$(member_message "$(trailers 49311924628 "$member_head" 10751)")" "$gm77_train" \
  "names member #10751 $member_head, which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: #9490 from $member_head)"
# A head that moved after the run: the run merged 0b4d29c8 and the trailer names it, but GitHub
# merged #9490 from a later head no run tested, whose only parent is the member head.
moved_head=7d1c2b3a4f5e6d7c8b9a0f1e2d3c4b5a6f7e8d9c
member_refused "$(member_message "$(trailers 49311924628)")" "$gm77_train" \
  "names member #9490 $member_head, which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: #9490 from $moved_head)" \
  "$(list "$(head_pull 9490 2026-12-14T15:39:10Z "$member_landed" "$moved_head" '[]' "[\"$member_head\"]")")"
# A head GitHub associates with no pull request.
member_refused "$(member_message "$(trailers 49311924628)")" "$gm77_train" \
  "names member #9490 $member_head, which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: none)" '[]'
# The reviewer's probe on #10390's real squash: another member of the same octopus, 49fc2bd8, the
# head of #10232, under #1.
b10_push "$(b10_message 49fc2bd8b56f827cfe16b876262425b123f410d7 1)"
check "  another member of the run under another number starts a run" "$(is "$out" "dispatch $b10_landed")"
check "  and says GitHub merged another pull request at it" \
  "$(contains "$err" "; its message names member #1 49fc2bd8b56f827cfe16b876262425b123f410d7, which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: #10390 from $b10_member): not tested\$")"

echo "case: the squash of a member GitHub merged from a pin over the member head starts nothing"
# The merge bot's lander makes a pin at landing time, a commit whose parents are the member head
# and then main's tip, and GitHub merges the pull request from that pin, so the pull request's
# head is the pin and its first parent the member head the run merged.
pin=6a5b4c3d2e1f0a9b8c7d6e5f4a3b2c1d0e9f8a7b
pinned() { list "$(head_pull 9490 2026-12-14T15:39:10Z "$member_landed" "$pin" '[]' "$1")"; }
member_push "$(member_message "$(trailers 49311924628)")" "$gm77_train" "$member_before" "$main_history_member" \
  "$(pinned "[\"$member_head\", \"$member_before\"]")"
check "decides" "$(is "$status" 0)"
check "starts nothing" "$(is "$out" "")"
check "and says GitHub merged it from the pin over the member head" \
  "$(contains "$err" "; its message names pull request #9490, which GitHub merged at it from pin $pin over head $member_head, and run 49311924628 on force-march/gM77, which concluded success and merged that head above $gm77_base, its first commit on main, and this push moved main to it from $member_before: tested\$")"

echo "case: the recorded pin at 7641ac2f matches only its immediate main parent"
sg6_landing=7641ac2f3740a5e8524ae5b907e92cec66e37278
sg6_before=89d07fba31c602d5b1dbc8156298c9cbe453af5b
sg6_member=c21ebf9e447699e14b4d4351d22915b26a3a8243
sg6_pin=e49b8804bf2de7e3b5ec3f4ea1af9f10203180d6
sg6_base=39b1f0c98ffe6458e55b9e1874721282cfe5de1f
sg6_tested_head=938e553c196014c26d2613992de4a553776cdd03
sg6_tree=d823ac10020e2f1a388d29961af89e2465b98104
sg6_history=$(printf '%s %s\n' "$sg6_landing" "$sg6_tree" "$sg6_before" "$untested_tree" "$sg6_base" "$member_tree" | as_history)
sg6_receipt=$(train_run 51182279741 .github/workflows/ci.yaml push \
  automation/merge-bot/01a29fca-fd17-74ea-831c-cd6952774047/1 'sjawhar-agent[bot]' success |
  jq -c --arg head "$sg6_tested_head" --arg base "$sg6_base" --arg member "$sg6_member" --arg tree "$sg6_tree" '
    .headSha=$head | .headTree=$tree |
    .history=[{sha:$head, parents:[$base,$member]}, {sha:$base, parents:[]}] |
    .memberEvidence={base:$base, member:$member, contiguous:true, incomplete:false}')
sg6_push() {
  run_bypass "$sg6_landing" "$(printf 'fix(e2e): actual sg6 pin (#12326)\n\n%s\n' "$(trailers 51182279741 "$sg6_member" 12326)")" \
    '[]' '[]' "$sg6_tree" '[]' "$sg6_before" "$sg6_history" \
    "$(list "$(head_pull 12326 2026-12-22T23:38:47Z "$sg6_landing" "$sg6_pin" '[]' "$1")")" "$sg6_receipt"
}
sg6_push "[\"$sg6_member\",\"$sg6_before\"]"
check "the recorded e49b8804 pin passes" "$(is "$out" "")"
sg6_push "[\"$sg6_member\",\"$sg6_base\"]"
check "a pin over another main ancestor dispatches" "$(is "$out" "dispatch $sg6_landing")"
sg6_push "[\"$sg6_member\"]"
check "an extra commit on the tested member dispatches" "$(is "$out" "dispatch $sg6_landing")"

echo "case: the interrupted final at f4e9cc8c reached run 51100922262's tested tree"
gn_landing=f4e9cc8cca338470ad5ed7f3ca9d333e3cb138e8
gn_before=acb602d40369ef8d3bf6486fff71cced66f5a1d1
gn_base=16c114567a3ccfe59a8850ad2d3a5793959e2a5b
gn_member=d1df70c94efc9753ed379647956f249fd14d53a5
gn_pin=c7a3e7ec0eadf4d596670782f238577449431b30
gn_head=7e9dcf41a8e5247bb4b1da2e513081c4562c886f
gn_stage_parent=8be4207f7be99479b148b5acf0a81a31710d2792
gn_tree=b79c973ec0b8fad385daf89a7138833e9dd4579c
gn_receipt=$(train_run 51100922262 .github/workflows/ci.yaml push \
  automation/merge-bot/01a29e71-c63a-795d-acfd-6177abe1c817/1 'sjawhar-agent[bot]' success |
  jq -c --arg head "$gn_head" --arg parent "$gn_stage_parent" --arg base "$gn_base" \
    --arg member "$gn_member" --arg tree "$gn_tree" '
    .headSha=$head | .headTree=$tree |
    .history=[{sha:$head,parents:[$parent,$member]}, {sha:$parent,parents:[$base]}, {sha:$base,parents:[]}] |
    .memberEvidence={base:$base,member:$member,contiguous:false,incomplete:false}')
gn_push() {
  run_bypass "$gn_landing" "$(printf 'fix(envoy): end the gn chain (#11195)\n\n%s\n' "$(trailers 51100922262 "$gn_member" 11195)")" \
    '[]' '[]' "$1" '[]' "$gn_before" \
    "$(printf '%s %s\n' "$gn_landing" "$1" "$gn_before" 6aa651a131819fab172d314e4b39c30e4b3209eb \
      "$gn_base" d2c935129f162498ac166cf1a874d64573efed51 | as_history)" "$2" "$gn_receipt"
}
gn_pulls=$(list "$(head_pull 11195 2026-12-22T18:34:11Z "$gn_landing" "$gn_pin" '[]' "[\"$gn_member\",\"$gn_before\"]")")
gn_push "$gn_tree" "$gn_pulls"
check "the exact tested final tree needs no duplicate CI" "$(is "$out" "")"
gn_push "$untested_tree" "$gn_pulls"
check "a different final tree after the interruption dispatches CI" "$(is "$out" "dispatch $gn_landing")"
gn_push "$gn_tree" '[]'
check "equality cannot excuse a forged current landing" "$(is "$out" "dispatch $gn_landing")"

echo "case: a pin whose first parent is not the member head starts a run"
# The same pin with its parents the other way round: main's tip first, the member head second.
member_refused "$(member_message "$(trailers 49311924628)")" "$gm77_train" \
  "names member #9490 $member_head, which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: #9490 from $pin)" \
  "$(pinned "[\"$member_before\", \"$member_head\"]")"
# A pin over the member head and a commit main's history does not hold, here the later head.
member_refused "$(member_message "$(trailers 49311924628)")" "$gm77_train" \
  "names member #9490 $member_head, which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: #9490 from $pin)" \
  "$(pinned "[\"$member_head\", \"$moved_head\"]")"
# A pin GitHub no longer serves, whose parents the workflow could not read.
member_refused "$(member_message "$(trailers 49311924628)")" "$gm77_train" \
  "names member #9490 $member_head, which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: #9490 from $pin)" \
  "$(pinned '[]')"

echo "case: a squash whose message holds a --- line above its trailers starts nothing"
# git reads such a line as the start of a patch unless told otherwise, and the trailers under it
# as none.
member_push "$(printf '%s\n\nThe change, quoted:\n---\na line of the patch\n\n%s\n' "$member_subject" "$(trailers 49311924628)")" "$gm77_train"
check "decides" "$(is "$status" 0)"
check "starts nothing" "$(is "$out" "")"
check "and reads the trailers under the line" \
  "$(contains "$err" "; its message names pull request #9490, which GitHub merged at it from head $member_head, and run 49311924628 on force-march/gM77, which concluded success and merged that head above $gm77_base, its first commit on main, and this push moved main to it from $member_before: tested\$")"

echo "case: a squash whose run did not pass starts a run"
for conclusion in failure cancelled ''; do
  member_refused "$(member_message "$(trailers 49311924628)")" \
    "$(train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 sjawhar "$conclusion")" \
    "names run 49311924628 on force-march/gM77, which concluded ${conclusion:-nothing yet}"
done
member_refused "$(member_message "$(trailers 49673787694)")" \
  "$(train_run 49673787694 .github/workflows/ci.yaml push "$staging_branch" 'sjawhar-agent[bot]' failure)" \
  "names run 49673787694 on $staging_branch, which concluded failure"

# What the reasoning says of a run off the group route.
off_route="which is neither a dispatch of a force-march/ branch that ci-route.sh routes as the train for that account nor a push of an automation/merge-bot/ branch"

echo "case: a squash whose run is on a branch under neither prefix starts a run"
# Run 49617065979, a passing push run of ci.yaml on a scratch/ branch, as GitHub served it.
member_refused "$(member_message "$(trailers 49617065979)")" \
  "$(train_run 49617065979 .github/workflows/ci.yaml push scratch/INFRA-6469/release-push-keyscan-proof 'sjawhar-agent[bot]' success)" \
  "names run 49617065979, a push run on scratch/INFRA-6469/release-push-keyscan-proof started by sjawhar-agent.bot., $off_route"

echo "case: 86b18a6e cannot use its named merge-queue run as train membership evidence"
queue_claim_landing=86b18a6eef4498e75fe5fb221ccf997b07caed53
queue_claim_parent=7480db6fab49398b20e804acfbc0aada788152f4
queue_claim_tree=686efb8ae2a2f445e78f1593cea8e1c5413c26f6
queue_claim_member=af84595d654f117e0edad904a8803fa4ed6b30bb
queue_claim_run=$(train_run 50895860917 .github/workflows/ci.yaml merge_group \
  gh-readonly-queue/main/pr-11618-da72fb0f0755e02c71e318f2e52502f698ad4126 'legion-implementer[bot]' success |
  jq -c '.headSha = "2493b606aa421a942f99ba1b72bace199bdf0542"')
run_bypass "$queue_claim_landing" \
  "$(printf 'fix(daemon): explain how to retry a stale handoff (#11618)\n\n%s\n' \
    "$(trailers 50895860917 "$queue_claim_member" 11618)")" \
  '[]' '[]' "$queue_claim_tree" '[]' "$queue_claim_parent" \
  "$(printf '%s %s\n' "$queue_claim_landing" "$queue_claim_tree" "$queue_claim_parent" "$untested_tree" | as_history)" \
  "$(list "$(head_pull 11618 2026-12-21T21:56:03Z "$queue_claim_landing" "$queue_claim_member" '[]')")" "$queue_claim_run"
check "the recorded direct landing dispatches main CI" "$(is "$out" "dispatch $queue_claim_landing")"
check "its named run was refused for being a merge-group run" "$(contains "$err" \
  'names run 50895860917, a merge_group run on gh-readonly-queue/main/pr-11618-.*neither a dispatch')"

echo "case: a squash whose run took another route on a train or staging branch starts a run"
# ci-route.sh routes a force-march/ dispatch by any other actor, and any dispatch of an
# automation/merge-bot/ branch, only when it names one job; ci.yaml runs on no push of force-march/.
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 octocat success)" \
  "names run 49311924628, a workflow_dispatch run on force-march/gM77 started by octocat, $off_route"
member_refused "$(member_message "$(trailers 49673787694)")" \
  "$(train_run 49673787694 .github/workflows/ci.yaml workflow_dispatch "$staging_branch" sjawhar success)" \
  "names run 49673787694, a workflow_dispatch run on $staging_branch started by sjawhar, $off_route"
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(train_run 49311924628 .github/workflows/ci.yaml push force-march/gM77 sjawhar success)" \
  "names run 49311924628, a push run on force-march/gM77 started by sjawhar, $off_route"

echo "case: a squash whose run another account started or re-ran starts a run"
# gm77_rerun <attempts> [<inputs> [<test jobs>]]: group 77's run with those attempts, its
# triggering actor the last one's, and its inputs group 77's with those.
gm77_rerun() {
  local more='{}'
  [ "$#" -lt 2 ] || more=$2
  train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 \
    "$(jq -r 'last.actor // "sjawhar"' <<<"$1")" success \
    "$train_parents_77" "$passed_ci_ok" "$(jq -c --argjson more "$more" '. + $more' <<<"$gm77_inputs")" "$1" "${3-null}"
}
# member_counted: the push of #9490's squash commit decided, started nothing and counted the run.
member_counted() {
  check "  decides" "$(is "$status" 0)"
  check "  starts nothing" "$(is "$out" "")"
  check "  and counts the run" \
    "$(contains "$err" "^this push's head is the squash commit of pull request #9490 from its head $member_head, which run 49311924628 on force-march/gM77 merged and passed")"
}
# octocat's dispatch naming one job takes ci-route.sh's named route, and ci-ok does not run on
# it. sjawhar's re-run of that job runs ci-ok, which passes on that one class, and GitHub then
# reports sjawhar as the run's triggering actor.
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(gm77_rerun "$(attempts octocat sjawhar)" '{"job": "test-x86_64"}' "$passed_legs")" \
  "names run 49311924628 on force-march/gM77, which has attempt 1 of 2 started by octocat, for whom ci-route.sh does not route it as the train"
# sjawhar's dispatch of the whole group, whose test-arm64 leg failed; a re-run of the failed
# jobs that legion-implementer[bot] started, on which the `if:` of each test job and of ci-ok
# reads that account and skips; and sjawhar's re-run of one test-x86_64 leg, which runs ci-ok
# again over the skipped test-arm64.
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(gm77_rerun "$(attempts sjawhar 'legion-implementer[bot]' sjawhar)" '{}' "$passed_legs")" \
  "names run 49311924628 on force-march/gM77, which has attempt 2 of 3 started by legion-implementer.bot., for whom ci-route.sh does not route it as the train"
member_refused "$(member_message "$(trailers 49311924628)")" "$(gm77_rerun '[]')" \
  "names run 49311924628 on force-march/gM77, which has no attempts read, and so no account that started them"
# The control: a re-run the other train account started, whose test jobs all passed.
member_push "$(member_message "$(trailers 49311924628)")" \
  "$(gm77_rerun "$(attempts sjawhar 'sjawhar-agent[bot]')" '{}' "$passed_legs")"
member_counted

echo "case: a squash whose re-run's latest attempt holds a test job that did not pass starts a run"
# sjawhar's dispatch, cancelled after targets passed while a test-arm64 leg had not started, and
# sjawhar's re-run of one test-x86_64 leg, which runs ci-ok again over the skipped leg.
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(gm77_rerun "$reran" '{}' "$(test_jobs 'test-arm64 (1):skipped' 'test-x86_64 (1):success' 'test-browser (1):success')")" \
  "names run 49311924628 on force-march/gM77, which has 2 attempts, and of its latest attempt's test jobs test-arm64 (1) concluded skipped"
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(gm77_rerun "$reran" '{}' "$(test_jobs 'test-arm64 (1):success' 'test-x86_64 (1):success' 'test-browser (1):skipped')")" \
  "names run 49311924628 on force-march/gM77, which has 2 attempts, and of its latest attempt's test jobs test-browser (1) concluded skipped"
member_refused "$(member_message "$(trailers 49311924628)")" "$(gm77_rerun "$reran")" \
  "names run 49311924628 on force-march/gM77, which has 2 attempts, and no test job of its latest attempt was read"
# The control: a re-run whose every test job passed.
member_push "$(member_message "$(trailers 49311924628)")" "$(gm77_rerun "$reran" '{}' "$passed_legs")"
member_counted

echo "case: a squash whose run was dispatched with inputs that select less than the group starts a run"
one_attempt=$(attempts sjawhar)
member_refused "$(member_message "$(trailers 49311924628)")" "$(gm77_rerun "$one_attempt" '{"job": "test-x86_64"}')" \
  "names run 49311924628 on force-march/gM77, which was dispatched with job test-x86_64, which runs one job alone"
member_refused "$(member_message "$(trailers 49311924628)")" "$(gm77_rerun "$one_attempt" '{"two-builds-previous": "v2026.12.21"}')" \
  "names run 49311924628 on force-march/gM77, which was dispatched with two-builds-previous v2026.12.21, which runs the release comparison alone"
member_refused "$(member_message "$(trailers 49311924628)")" "$(gm77_rerun "$one_attempt" '{"formal-models-deep": "true"}')" \
  "names run 49311924628 on force-march/gM77, which was dispatched with formal-models-deep true, which runs formal-models alone"
# An event-fields artifact the workflow could not read leaves the run with no inputs.
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 sjawhar success \
    "$train_parents_77" "$passed_ci_ok" null)" \
  "names run 49311924628 on force-march/gM77, which has no inputs to read, since its event-fields artifact could not be read"
# The control: a job and a two-builds-previous given empty select the whole group.
member_push "$(member_message "$(trailers 49311924628)")" "$(gm77_rerun "$one_attempt" '{"job": "", "two-builds-previous": ""}')"
member_counted

echo "case: a squash whose run is of another workflow starts a run"
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(train_run 49311924628 .github/workflows/pr-title.yaml workflow_dispatch force-march/gM77 sjawhar success)" \
  "names run 49311924628, a run of .github/workflows/pr-title.yaml, not of .github/workflows/ci.yaml"

echo "case: a squash whose run carries no passing ci-ok of its own starts a run"
# A dispatch at a tag whose name starts force-march/ reads, in the run's fields, as the train's
# dispatch of its branch by the train's actor, but ci.yaml runs no ci-ok on it; nor on any
# dispatch of an actor ci-route.sh no longer lists.
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 sjawhar success "$train_parents_77" '[]')" \
  "names run 49311924628 on force-march/gM77, which carries no ci-ok (dispatch) of its own"
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 sjawhar success "$train_parents_77" \
    "$(list "$(dispatch_ci_ok failure)" "$(dispatch_ci_ok "")")")" \
  "names run 49311924628 on force-march/gM77, whose ci-ok (dispatch) concluded failure, not finished"
# A push names ci-ok without the suffix, so a ci-ok (dispatch) answers nothing for it.
member_refused "$(member_message "$(trailers 49673787694)")" \
  "$(train_run 49673787694 .github/workflows/ci.yaml push "$staging_branch" 'sjawhar-agent[bot]' success "$train_parents_77" "$passed_ci_ok")" \
  "names run 49673787694 on $staging_branch, which carries no ci-ok of its own"

echo "case: a squash whose run GitHub does not serve starts a run"
# The workflow reads a 404 for the run as none.
member_refused "$(member_message "$(trailers 1)")" null "names run 1, which GitHub does not serve"
member_refused "$(member_message "$(trailers 49311924629)")" "$gm77_train" \
  "names run 49311924629, and the run read is 49311924628"

echo "case: a squash whose member the run did not merge above main starts a run"
# acbc458d is a merge of the group's first-parent history, not a member's head; here GitHub reads
# as having merged #9490 from it.
member_refused "$(member_message "$(trailers 49311924628 acbc458d261ef364ec3735761e44c4789d0fa68a)")" "$gm77_train" \
  "names run 49311924628 on force-march/gM77 and member #9490 acbc458d261ef364ec3735761e44c4789d0fa68a, which no merge in that run's history above $gm77_base, its first commit on main, has as a parent other than its first" \
  "$(list "$(head_pull 9490 2026-12-14T15:39:10Z "$member_landed" acbc458d261ef364ec3735761e44c4789d0fa68a '[]')")"
# A run whose head main already holds: row 2's commit, under the squash, merged nothing above it.
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 sjawhar success \
    "$(jq -nc --arg sha "$member_before" --arg parent "$(cell 3 1)" '[{sha: $sha, parents: [$parent]}]')")" \
  "names run 49311924628 on force-march/gM77 and member #9490 $member_head, which no merge in that run's history above $member_before, its first commit on main, has as a parent other than its first"
# A main whose commit under the squash is the group's merge acbc458d, as if main held the group's
# history up to it: #9461's head 87468279 is that merge's second parent, work main already holds,
# and #9490's merge 3363daf9 stands above it.
main_history_cut=$({
  printf '%s\n' "$member_landed $member_tree" "acbc458d261ef364ec3735761e44c4789d0fa68a $(cell 2 3)"
  awk -F'\t' 'NR > 3 { print $1 " " $3 }' "$landing_rows"
} | as_history)
member_push "$(member_message "$(trailers 49311924628 87468279020f56fd64be7a0e2128f26a071d8fcc 9461)")" "$gm77_train" \
  acbc458d261ef364ec3735761e44c4789d0fa68a "$main_history_cut" \
  "$(list "$(head_pull 9461 2026-12-14T15:39:06Z "$member_landed" 87468279020f56fd64be7a0e2128f26a071d8fcc '[]')")"
check "  a member merged at main's commit starts a run" "$(is "$out" "dispatch $member_landed")"
check "  and the reasoning names the bound" \
  "$(contains "$err" "member #9461 87468279020f56fd64be7a0e2128f26a071d8fcc, which no merge in that run's history above acbc458d261ef364ec3735761e44c4789d0fa68a, its first commit on main, has as a parent other than its first: not tested\$")"
member_push "$(member_message "$(trailers 49311924628)")" "$gm77_train" acbc458d261ef364ec3735761e44c4789d0fa68a "$main_history_cut"
check "  a member merged above it starts nothing" "$(is "$out" "")"
check "  and the reasoning names that bound" \
  "$(contains "$err" "merged that head above acbc458d261ef364ec3735761e44c4789d0fa68a, its first commit on main")"

echo "case: a squash whose run's history bounds nothing starts a run"
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 sjawhar success '[]')" \
  "names run 49311924628 on force-march/gM77, whose head $group_head has no history GitHub still serves"
# Main's history read 10 deep, under fd466c8e's place in it.
member_push "$(member_message "$(trailers 49311924628)")" "$gm77_train" "$member_before" \
  "$(jq -c '.[0:10]' <<<"$main_history_member")"
check "  a history that reaches none of main's read commits starts a run" "$(is "$out" "dispatch $member_landed")"
check "  and says so" \
  "$(contains "$err" "names run 49311924628 on force-march/gM77, whose head's first-parent history, 38 commit(s) read, holds none of the 10 read from this push's head: not tested\$")"

echo "case: a squash whose trailers are missing, doubled or of another shape starts a run"
member_refused "$(member_message 'Train-Run: 49311924628')" "$gm77_train" \
  "carries 0 Train-Member trailer(s), not one"
member_refused "$(member_message "Train-Member: #9490 $member_head")" null \
  "carries 0 Train-Run trailer(s), not one"
member_refused "$(member_message "$(trailers 49311924628)
Train-Run: 49673787694")" "$gm77_train" \
  "carries 2 Train-Run trailer(s), not one"
member_refused "$(member_message "$(trailers 49311924628)
train-run: 49311924628")" "$gm77_train" \
  "carries 2 Train-Run trailer(s), not one"
member_refused "$(member_message "$(trailers 49311924628)
Train-Member: #9461 87468279020f56fd64be7a0e2128f26a071d8fcc")" "$gm77_train" \
  "carries 2 Train-Member trailer(s), not one"
member_refused "$(member_message "$(trailers 49311924628 0b4d29c8)")" "$gm77_train" \
  "carries the trailer \"Train-Member: #9490 0b4d29c8\", which is not written Train-Member: #<pull request> <member head sha>"
member_refused "$(member_message "$(printf 'Train-Run: run-49311924628\nTrain-Member: #9490 %s' "$member_head")")" null \
  "carries the trailer \"Train-Run: run-49311924628\", which is not written Train-Run: <run id>"

echo "case: a force-push back to a member's squash starts a run"
# The push moves main from row 0's commit, #9497's squash, back to #9490's.
member_push "$(member_message "$(trailers 49311924628)")" "$gm77_train" "$landed"
check "  starts a run" "$(is "$out" "dispatch $member_landed")"
check "  and says the push did not move main forward to the squash" \
  "$(contains "$err" "; its message names run 49311924628 on force-march/gM77 and member #9490 $member_head, which that run merged, but this push did not move main forward to it: it moved main from $landed, which the head's first-parent history does not hold below it: not tested\$")"
fi

# The workflow's step itself, run as GitHub runs it (`bash --noprofile --norc -eo pipefail`), from a
# checkout that holds this decision and gh-read.sh, with a stand-in gh and git first on PATH. The
# stand-in gh records each call and answers each read the step makes of the push of #43's squash
# commit from the case's files: no merge-group run, no ci-ok, no dispatch run of its tree, #43 as
# GET /commits/{sha}/pulls serves it. It answers a read
# of pull requests that names no REST API version as the newest version does, without
# merge_commit_sha, and fails every call it has no answer for, a read at another commit among them.
# For the push of a member's squash it also answers the read of the run its Train-Run trailer
# names; the read of each of that run's attempts, each line of the case's train-attempts naming
# an attempt's account and, after a space, its conclusion when it did not succeed; the read of its
# latest jobs from the case's train-jobs.json; and the download of its event-fields artifact,
# which it writes from the case's train-event-fields.json and refuses as expired when the case has
# none. The stand-in git answers that run's head's history, and hands a parse of a message's
# trailers to the real git. A case that lists a dispatch of the push's head's tree has it answered
# as that run, at that head.
step_dir="$work/step"
mkdir -p "$step_dir/checkout/.github/scripts" "$step_dir/bin" "$step_dir/runner"
cp "$script_dir/main-bypass-check.sh" "$script_dir/gh-read.sh" "$script_dir/ci-route.sh" "$step_dir/checkout/.github/scripts/"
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
# Like gh api --jq, print a string without JSON quotes.
answer() { if [ -n "$filter" ]; then jq -cr "$filter" "$1"; else cat "$1"; fi; }
refuse() { echo "gh: Bad Gateway (HTTP 502)" >&2; exit 1; }
repo=repos/cybermonklabs/legion
case "${words[*]}" in
  "run list "*)
    if [[ -p "$dir/block-read" ]]; then cat "$dir/block-read"; fi
    if [[ -e "$dir/read-inherited-stdin" ]]; then cat > "$dir/proof-stdin"; fi
    if [[ -e "$dir/bad-queue-json" ]]; then echo bad-json; else echo '[]'; fi ;;
  "workflow run "*) printf '%s\n' "${words[*]}" >> "$dir/dispatched" ;;
  "api graphql "*)
    if [[ -f "$dir/prior-pulls.json" ]]; then
      answer "$dir/prior-pulls.json"
    else
      jq -Rn '[inputs | split("\t") | select(length == 3) |
        {("p" + (.[2] | split(" ")[0] | ltrimstr("#"))): {
          state:"MERGED", baseRefName:"main", mergedAt:"fixture", mergeCommit:{oid:.[0]}, headRefOid:(.[2] | split(" ")[1])
        }}] | {data: {repository: add}}' "$dir/generated-landing-records" > "$dir/prior-default.json"
      answer "$dir/prior-default.json"
    fi ;;
  "api $repo/actions/runs/50600000000") answer "$dir/prior-run.json" ;;
  "api $repo/commits/$(cat "$dir/prior-head" 2>/dev/null || true)/check-runs?check_name=ci-ok&filter=all&per_page=100") answer "$dir/train-ci-ok.json" ;;
  "api $repo/commits/$HEAD_SHA/check-runs?check_name=ci-ok&filter=all&per_page=100") answer "$dir/ci-ok.json" ;;
  "api $repo/actions/workflows/ci.yaml/runs?event=workflow_dispatch&status=success&created=>="*) answer "$dir/workflow-runs.json" ;;
  "api $repo/actions/workflows/ci.yaml/runs?branch=main&event=workflow_dispatch&actor=github-actions%5Bbot%5D&per_page=100&page=1")
    [ ! -e "$dir/refuse-main-runs" ] || refuse
    answer "$dir/main-dispatch-runs.json" ;;
  "api $repo/actions/workflows/ci.yaml/runs?branch=main&event=workflow_dispatch&actor=github-actions%5Bbot%5D&per_page=100&page=2")
    answer "$dir/main-dispatch-runs.next" ;;
  "api $repo/compare/"*"...$HEAD_SHA?per_page=1")
    [ ! -e "$dir/refuse-main-compare" ] || refuse
    if [ -e "$dir/missing-main-compare" ]; then
      echo "gh: Not Found (HTTP 404)" >&2
      exit 1
    fi
    answer "$dir/main-dispatch-compare.json" ;;
  "api $repo/commits/$HEAD_SHA/pulls?per_page=100")
    [ ! -e "$dir/refuse-pulls" ] || refuse
    if [ "$version" = 2022-11-28 ]; then
      answer "$dir/pulls.json"
    else
      jq 'map(del(.merge_commit_sha))' "$dir/pulls.json" > "$dir/pulls-newest.json"
      answer "$dir/pulls-newest.json"
    fi ;;
  "api $repo/actions/runs/$(cat "$dir/train-run-id")")
    [ ! -e "$dir/refuse-run" ] || refuse
    if [ -e "$dir/no-run" ]; then
      echo '{"message":"Not Found","documentation_url":"https://docs.github.com/rest/actions/workflow-runs#get-a-workflow-run","status":"404"}'
      echo "gh: Not Found (HTTP 404)" >&2
      exit 1
    fi
    if [[ ! -e "$dir/use-real-git" ]]; then
      jq -c --arg tree "$(cat "$dir/tree")" '
        if has("head_commit") then . else .head_commit.tree_id = $tree end
      ' "$dir/train-run.json" > "$dir/train-run-response.json"
      answer "$dir/train-run-response.json"
    else
      answer "$dir/train-run.json"
    fi ;;
  "api $repo/actions/runs/$(cat "$dir/train-run-id")/attempts/"*)
    [ ! -e "$dir/refuse-attempts" ] || refuse
    n=${words[1]##*/}
    line=$(sed -n "${n}p" "$dir/train-attempts")
    conclusion=success
    [[ $line != *" "* ]] || conclusion=${line#* }
    jq -n --argjson n "$n" --arg actor "${line%% *}" --arg conclusion "$conclusion" \
      '{run_attempt: $n, conclusion: $conclusion, triggering_actor: {login: $actor}}' > "$dir/attempt.json"
    answer "$dir/attempt.json" ;;
  "api $repo/actions/runs/$(cat "$dir/train-run-id")/jobs?filter=latest&per_page=100")
    [ ! -e "$dir/refuse-jobs" ] || refuse
    answer "$dir/train-jobs.json" ;;
  "api $repo/commits/$(cat "$dir/train-head")/check-runs?check_name="*"&filter=all&per_page=100")
    if [ -e "$dir/train-head-gone" ]; then
      echo "gh: No commit found for SHA: $(cat "$dir/train-head") (HTTP 422)" >&2
      exit 1
    fi
    answer "$dir/train-ci-ok.json" ;;
  "run download $(cat "$dir/train-run-id") --repo cybermonklabs/legion -n event-fields -D "*)
    if [ ! -e "$dir/train-event-fields.json" ]; then
      echo "no valid artifacts found to download" >&2
      exit 1
    fi
    mkdir -p "${words[-1]}"
    cp "$dir/train-event-fields.json" "${words[-1]}/event-fields.json" ;;
  *) echo "stand-in gh: no answer for: $*" >&2; exit 1 ;;
esac
GH
cat > "$step_dir/bin/git" <<'GIT'
#!/usr/bin/env bash
set -euo pipefail
dir=$STAND_IN_DIR
[[ ! -e "$dir/use-real-git" ]] || exec "$REAL_GIT" "$@"
# A fetch records how deep each commit it names was fetched, and a first-parent log gives no more
# of the case's history than that depth holds, as a shallow checkout does.
deep() {
  local n=${args#*-n } have
  n=${n%% *}
  have=$(cat "$dir/depth-$1" 2> /dev/null || echo 0)
  head -n "$((n < have ? n : have))" "$dir/$2"
}
args=$*
case "$*" in
  "rev-parse --verify $HEAD_SHA^{tree}") cat "$dir/tree" ;;
  "fetch --quiet --no-tags --filter=tree:0 --depth="*" origin "*)
    rest=${args#*--depth=}
    depth=${rest%% *}
    for sha in ${rest#* origin }; do
      if [ "$sha" = "$(cat "$dir/train-head")" ] && [ -e "$dir/train-head-gone" ]; then
        echo "fatal: remote error: upload-pack: not our ref $sha" >&2
        exit 128
      fi
      [ "$(cat "$dir/depth-$sha" 2> /dev/null || echo 0)" -ge "$depth" ] || echo "$depth" > "$dir/depth-$sha"
    done ;;
  "log --first-parent -n "*" --format=%H %T $HEAD_SHA") deep "$HEAD_SHA" history ;;
  "-C / interpret-trailers --parse --no-divider") exec "$REAL_GIT" -C / interpret-trailers --parse --no-divider ;;
  "log --first-parent -n "*" --format=%H %P $(cat "$dir/train-head")") deep "$(cat "$dir/train-head")" train-parents ;;
  "log --first-parent -n "*" --format=%H %T $(cat "$dir/train-head")") deep "$(cat "$dir/train-head")" train-history ;;
  "log --first-parent --format=%H%x09%(trailers:"*" $HEAD_SHA ^"*)
    if [[ -f "$dir/landing-trailers" ]]; then
      awk -v base="${args##* ^}" '
        FNR == NR { if ($1 != base) commits[++n] = $1; next }
        { print commits[FNR] "\t" $0 }
      ' "$dir/history" "$dir/landing-trailers"
    else
      awk -v base="${args##* ^}" -v run="$(cat "$dir/train-run-id")" '
        FNR == NR {
          if ($1 == base) base_seen = 1
          if (!base_seen && NF > 2) members[++n] = $3
          next
        }
        $1 == base { exit }
        { commits[++count] = $1 }
        END { for (i = 1; i <= count; i++) print commits[i] "\t" run "\t#" (n - count + i) " " members[n - count + i] }
      ' "$dir/train-parents" "$dir/history" | tee "$dir/generated-landing-records"
    fi ;;
  "merge-base --is-ancestor "*)
    [[ ${args#merge-base --is-ancestor } == "$(cat "$dir/prior-head") "* ]] ||
      [[ ${args##* } == "$(cat "$dir/prior-head")" ]] ;;
  "log --first-parent --merges --format=%H%x09%P%x09%T%x09%s $(cat "$dir/train-head") ^"*)
    if [[ -f "$dir/train-merge-parents" ]]; then
      awk -v base="${args##* ^}" -v first="$(cat "$dir/first-bridge-member")" \
        -v queue="$(cat "$dir/queue-bridge-member")" \
        '$1 != base { print $2 "\t" $0 "\tfixture-tree\tMerge #" ($2 == first ? 11150 : $2 == queue ? 11149 : 11151) " into the group" }' \
        "$dir/train-merge-parents"
    fi ;;
  "log --first-parent --format=%P%x09%s $(cat "$dir/train-head") ^"*)
    if [[ -f "$dir/bot-staged-members" ]]; then cat "$dir/bot-staged-members"; fi ;;
  "rev-list $(cat "$dir/train-head")")
    if [[ -f "$dir/train-merge-parents" && $(cat "$dir/depth-$(cat "$dir/train-head")") -ge 200 ]]; then
      cat "$dir/train-parents" "$dir/train-merge-parents" | tr ' ' '\n'
    else
      tr ' ' '\n' < "$dir/train-parents"
    fi ;;
  "cat-file -e "*"^{commit}") : ;;
  "log --first-parent --merges --format=%H%x09%P%x09%T%x09%s "*" ^"*) : ;;
  "log --merges --format=%P $(cat "$dir/train-head") ^"*)
    if [[ -f "$dir/train-merge-parents" ]]; then
      if [[ $(cat "$dir/depth-$(cat "$dir/train-head")") -ge 200 ]]; then
        cat "$dir/train-merge-parents"
      fi
    else
      awk -v base="${args##* ^}" '$1 == base { exit } NF > 2 { $1 = ""; sub(/^ /, ""); print }' "$dir/train-parents"
    fi ;;
  # A pull request's head's parents, as the case's pull-parents file names them.
  "log -1 --format=%P $(cat "$dir/pull-head")") cat "$dir/pull-parents" ;;
  *) echo "stand-in git: no answer for: $*" >&2; exit 1 ;;
esac
GIT
chmod +x "$step_dir/bin/gh" "$step_dir/bin/git"
printf '%s\n' '{"total_count": 0, "check_runs": []}' > "$step_dir/ci-ok.json"
printf '%s\n' '{"total_count": 0, "workflow_runs": []}' > "$step_dir/workflow-runs.json"
printf '%s\n' '{"total_count": 0, "workflow_runs": []}' > "$step_dir/main-dispatch-runs.json"
printf '%s\n' "$bot_tree" > "$step_dir/tree"
jq -r '.[] | "\(.sha) \(.tree)"' <<<"$bot_history" > "$step_dir/history"
printf '%s\n' "$bot_head" > "$step_dir/pull-head"
jq -n --arg merge "$bot_landed" --arg head "$bot_head" --arg base "$bot_before" \
  '[{number: 43, state: "closed", title: "test: INFRA-7964 direct-route probe P",
     merged_at: "2026-12-18T03:50:55Z", merge_commit_sha: $merge,
     head: {ref: "direct-probe-7964-034646/P", sha: $head}, base: {ref: "main", sha: $base}}]' > "$step_dir/bot-pulls.json"
: > "$step_dir/train-run-id"
: > "$step_dir/train-head"
: > "$step_dir/train-attempts"
: > "$step_dir/pull-parents"
real_git=$(type -P git)

# step_run [<pull requests file>]: the step on the push of step_sha, with step_message, from
# step_before: #43's squash commit from 9e912699 until the cases set them otherwise, with #43 as
# GitHub serves it unless the case gives another answer. Each run gets an empty RUNNER_TEMP, as
# each job does.
step_sha=$bot_landed step_message=$bot_subject step_before=$bot_before
step_run() {
  cp "${1-$step_dir/bot-pulls.json}" "$step_dir/pulls.json"
  rm -rf "$step_dir/calls" "$step_dir/dispatched" "$step_dir"/depth-* "$step_dir/runner"
  mkdir "$step_dir/runner"
  : > "$step_dir/summary"
  set +e
  (cd "$step_dir/checkout" && PATH="$step_dir/bin:$PATH" STAND_IN_DIR="$step_dir" GH_TOKEN=stand-in \
    GITHUB_REPOSITORY=cybermonklabs/legion GITHUB_REF_NAME=main RUNNER_TEMP="$step_dir/runner" \
    GITHUB_STEP_SUMMARY="$step_dir/summary" JOB_TIMEOUT_MINUTES=10 HEAD_SHA=$step_sha \
    HEAD_MESSAGE=$step_message BASE_SHA=$step_before REAL_GIT=$real_git TRAIN_HISTORY_LIMIT="$train_limit" \
    timeout "${FIXTURE_TIMEOUT_SECONDS:-120}" bash --noprofile --norc -eo pipefail "$step_dir/run.sh") \
    > "$step_dir/out" 2> "$step_dir/err"
  status=$?
  set -e
  err=$(cat "$step_dir/err")
  dispatched=$(cat "$step_dir/dispatched" 2> /dev/null || true)
}

if [[ "$part" != real-git ]]; then

echo "case: the workflow reads the head's merged pull request but a trailer-free squash starts CI"
step_run
check "the step passes" "$(is "$status" 0)"
check "starts the bypass run" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$bot_before")"

echo "case: the workflow's step starts ci.yaml for a head GitHub associates with no pull request or previous dispatch"
# The control of the case above: with no started run, use the base of this push.
printf '%s\n' '[]' > "$step_dir/no-pulls.json"
step_run "$step_dir/no-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "and starts ci.yaml on main, measured from the commit before the push" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$bot_before")"

echo "case: a replacement dispatch compares from the running head, not a waiting or replaced head"
last_started=$(jq -r '.[2].sha' <<<"$bot_history")
jq -n --arg waiting "$bot_before" --arg running "$last_started" --arg completed "$bot_head" \
  '{total_count: 4, workflow_runs: [
    {status: "pending", conclusion: null, head_sha: $waiting},
    {status: "completed", conclusion: "cancelled", head_sha: $waiting},
    {status: "in_progress", conclusion: null, head_sha: $running},
    {status: "completed", conclusion: "success", head_sha: $completed}
  ]}' > "$step_dir/main-dispatch-runs.json"
jq -n --arg sha "$last_started" '{status: "ahead", merge_base_commit: {sha: $sha}}' > "$step_dir/main-dispatch-compare.json"
step_run "$step_dir/no-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "starts ci.yaml on main with the range the waiting run would have checked" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$last_started")"

echo "case: an evidence failure still checks the range of the waiting CI run it replaces"
touch "$step_dir/refuse-pulls"
step_run "$step_dir/no-pulls.json"
rm "$step_dir/refuse-pulls"
check "the failed evidence read is logged" "$(contains "$err" 'the train evidence read failed')"
check "the fallback still starts CI from the running head" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$last_started")"

echo "case: a failed comparison read cannot replace a waiting CI run with a narrower range"
touch "$step_dir/refuse-main-compare"
step_run "$step_dir/no-pulls.json"
rm "$step_dir/refuse-main-compare"
check "the comparison failure is visible" "$(contains "$err" 'could not determine the main CI comparison base')"
check "the waiting run is not replaced" "$(is "$dispatched" "")"

echo "case: a failed run-list read leaves the waiting CI run in place"
touch "$step_dir/refuse-main-runs"
step_run "$step_dir/no-pulls.json"
rm "$step_dir/refuse-main-runs"
check "the list failure is visible" "$(contains "$err" 'could not determine the main CI comparison base')"
check "the waiting run is not replaced" "$(is "$dispatched" "")"

echo "case: a compare 404 after a proof failure is logged before using the push base"
touch "$step_dir/refuse-pulls" "$step_dir/missing-main-compare"
step_run "$step_dir/no-pulls.json"
rm "$step_dir/refuse-pulls" "$step_dir/missing-main-compare"
check "the 404 is logged" "$(contains "$err" 'Not Found (HTTP 404)')"
check "an unserved comparison head uses the push base" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$bot_before")"

echo "case: the newest completed dispatch can be the comparison base after a page of pending runs"
jq '{total_count: 102, workflow_runs: [.workflow_runs[2:][] | .status = "completed" | .conclusion = "success"]}' \
  "$step_dir/main-dispatch-runs.json" > "$step_dir/main-dispatch-runs.next"
jq '{total_count: 102, workflow_runs: [range(100) as $i | .workflow_runs[$i % 2]]}' \
  "$step_dir/main-dispatch-runs.json" > "$step_dir/main-dispatch-runs.pending"
mv "$step_dir/main-dispatch-runs.pending" "$step_dir/main-dispatch-runs.json"
step_run "$step_dir/no-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "starts ci.yaml on main measured from the completed dispatch" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$last_started")"
mv "$step_dir/main-dispatch-runs.next" "$step_dir/main-dispatch-runs.json"

echo "case: a completed dispatch on diverged history does not become the comparison base"
jq -n --arg sha "$bot_before" '{status: "diverged", merge_base_commit: {sha: $sha}}' > "$step_dir/main-dispatch-compare.json"
step_run "$step_dir/no-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "starts ci.yaml on main measured from the commit before the push" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$bot_before")"
printf '%s\n' '{"total_count": 0, "workflow_runs": []}' > "$step_dir/main-dispatch-runs.json"

echo "case: failure reading the push's pull requests dispatches main CI"
touch "$step_dir/refuse-pulls"
step_run
rm "$step_dir/refuse-pulls"
check "the fallback succeeds" "$(is "$status" 0)"
check "starts main CI after the API error" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$step_before")"
check "and gh's words are in its log" "$(contains "$err" '^gh: Bad Gateway (HTTP 502)$')"

echo "case: malformed evidence still dispatches CI and explains the failure"
touch "$step_dir/bad-queue-json"
step_run
rm "$step_dir/bad-queue-json"
check "invalid queue evidence starts main CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$step_before")"
check "invalid evidence is logged" "$(contains "$err" 'evidence read failed')"

echo "case: an evidence read that reaches its deadline still dispatches CI"
mkfifo "$step_dir/block-read"
BYPASS_PROOF_SECONDS=0.5 FIXTURE_TIMEOUT_SECONDS=4 step_run
rm "$step_dir/block-read"
check "the deadline fallback succeeds" "$(is "$status" 0)"
check "the timed-out read starts main CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$step_before")"
check "the timeout is logged" "$(contains "$err" 'train evidence read timed out')"

echo "case: an evidence command cannot consume the rest of the proof on stdin"
touch "$step_dir/read-inherited-stdin"
step_run "$step_dir/no-pulls.json"
rm "$step_dir/read-inherited-stdin"
check "the evidence command saw empty stdin" "$(is "$(cat "$step_dir/proof-stdin")" "")"
check "the proof continued to dispatch main CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$step_before")"

# The push of #9490's squash commit, its message carrying the trailers that name group 77's run:
# #9490 as GET /commits/{sha}/pulls serves it, run
# 49311924628 as GET /actions/runs/{id} serves it, the ci-ok (dispatch) of its check suite at its
# head, its head's history, its event-fields artifact as ci.yaml's targets job writes it, and its
# one attempt, which sjawhar started.
step_sha=$member_landed step_message=$(member_message "$(trailers 49311924628)") step_before=$member_before
printf '%s\n' "$member_tree" > "$step_dir/tree"
jq -r '.[] | "\(.sha) \(.tree)"' <<<"$main_history_member" > "$step_dir/history"
printf '%s\n' "$member_head" > "$step_dir/pull-head"
jq -n --arg merge "$member_landed" --arg head "$member_head" --arg base "$gm77_base" \
  '[{number: 9490, state: "closed",
     title: "fix(cipher/helper): the refresh loop no longer loses a login'"'"'s reschedule or reads a stale one",
     merged_at: "2026-12-14T15:39:10Z", merge_commit_sha: $merge,
     head: {ref: "fix/cipher-refresh-hang", sha: $head}, base: {ref: "main", sha: $base}}]' > "$step_dir/member-pulls.json"
printf '%s\n' 49311924628 > "$step_dir/train-run-id"
printf '%s\n' "$group_head" > "$step_dir/train-head"
cp "$script_dir/testdata/main-bypass-check/gm77-group-parents.txt" "$step_dir/train-parents"
jq -n --arg head "$group_head" \
  '{id: 49311924628, name: "CI", path: ".github/workflows/ci.yaml", event: "workflow_dispatch",
    status: "completed", conclusion: "success", head_branch: "force-march/gM77", head_sha: $head,
    run_attempt: 1, check_suite_id: 133302908537, actor: {login: "sjawhar"},
    triggering_actor: {login: "sjawhar"}}' > "$step_dir/train-run.json"
jq -n --arg head "$group_head" \
  '{total_count: 1, check_runs: [{name: "ci-ok (dispatch)", head_sha: $head, status: "completed",
     conclusion: "success", check_suite: {id: 133302908537}}]}' > "$step_dir/train-ci-ok.json"
jq -n --arg sha "$group_head" --argjson inputs "$gm77_inputs" \
  '{event_name: "workflow_dispatch", sha: $sha, ref: "refs/heads/force-march/gM77", pull_request: null,
    inputs: $inputs}' > "$step_dir/train-event-fields.json"
printf '%s\n' sjawhar > "$step_dir/train-attempts"
# latest_jobs [<test-arm64's conclusion> [<test-browser's conclusion>]]: the run's latest jobs, as
# GET /actions/runs/{id}/jobs serves them, every one passed unless the case says otherwise.
latest_jobs() {
  jq -n --arg arm "${1-success}" --arg browser "${2-success}" '{total_count: 5, jobs: [
    {name: "targets", conclusion: "success"}, {name: "test-arm64 (1)", conclusion: $arm},
    {name: "test-x86_64 (1)", conclusion: "success"}, {name: "test-browser (1)", conclusion: $browser},
    {name: "ci-ok (dispatch)", conclusion: "success"}]}' > "$step_dir/train-jobs.json"
}
latest_jobs

echo "case: the workflow's step reads the run a member's squash names, and starts no run"
step_run "$step_dir/member-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "starts no run" "$(is "$dispatched" "")"
check "reads the run its Train-Run trailer names" \
  "$(contains "$(cat "$step_dir/calls")" "^api repos/cybermonklabs/legion/actions/runs/49311924628 ")"
check "and the ci-ok check runs at its head" \
  "$(contains "$(cat "$step_dir/calls")" "^api repos/cybermonklabs/legion/commits/$group_head/check-runs?check_name=ci-ok%20(dispatch)&filter=all&per_page=100 ")"
check "and its event-fields artifact" \
  "$(contains "$(cat "$step_dir/calls")" "^run download 49311924628 --repo cybermonklabs/legion -n event-fields -D ")"
check "and its one attempt" \
  "$(contains "$(cat "$step_dir/calls")" "^api repos/cybermonklabs/legion/actions/runs/49311924628/attempts/1 ")"
check "and no jobs, since the run has one attempt" \
  "$(is "$(contains "$(cat "$step_dir/calls")" "/jobs?filter=latest")" false)"
check "and its summary names the rule, the pull request, its head and the run" \
  "$(contains "$(cat "$step_dir/summary")" "^- this push's head is the squash commit of pull request #9490 from its head $member_head, which run 49311924628 on force-march/gM77 merged and passed, as the head's Train-Run and Train-Member trailers name them: no run is started\$")"

echo "case: the workflow's step reads a run GitHub answers 404 for as none, and starts ci.yaml"
touch "$step_dir/no-run"
step_run "$step_dir/member-pulls.json"
rm "$step_dir/no-run"
check "the step passes" "$(is "$status" 0)"
check "starts ci.yaml on main, measured from the commit before the push" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$member_before")"
check "and its summary says the run is not served" \
  "$(contains "$(cat "$step_dir/summary")" "; its message names run 49311924628, which GitHub does not serve: not tested\$")"

echo "case: a failed read of a named run starts main CI"
touch "$step_dir/refuse-run"
step_run "$step_dir/member-pulls.json"
rm "$step_dir/refuse-run"
check "the fallback succeeds" "$(is "$status" 0)"
check "starts the fallback run" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$step_before")"
check "and says which read failed" \
  "$(contains "$err" "^::error::the read of run 49311924628, which this push's head names in its Train-Run trailer, failed\$")"

echo "case: the workflow's step reads a run whose head GitHub no longer serves as unmerged, and starts ci.yaml"
touch "$step_dir/train-head-gone"
step_run "$step_dir/member-pulls.json"
rm "$step_dir/train-head-gone"
check "the step passes" "$(is "$status" 0)"
check "starts ci.yaml on main" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$member_before")"
check "and its summary says the run's head has no history" \
  "$(contains "$(cat "$step_dir/summary")" "; its message names run 49311924628 on force-march/gM77, whose head $group_head has no history GitHub still serves: not tested\$")"

echo "case: the workflow's step reads a run one attempt of which another account started as untested, and starts ci.yaml"
# sjawhar's dispatch, a re-run of its failed jobs by legion-implementer[bot], and a re-run of one
# leg by sjawhar.
cp "$step_dir/train-run.json" "$step_dir/train-run.kept"
jq '.run_attempt = 3' "$step_dir/train-run.kept" > "$step_dir/train-run.json"
printf '%s\n' 'sjawhar failure' 'legion-implementer[bot]' sjawhar > "$step_dir/train-attempts"
step_run "$step_dir/member-pulls.json"
mv "$step_dir/train-run.kept" "$step_dir/train-run.json"
printf '%s\n' sjawhar > "$step_dir/train-attempts"
check "the step passes" "$(is "$status" 0)"
check "reads its third attempt" \
  "$(contains "$(cat "$step_dir/calls")" "^api repos/cybermonklabs/legion/actions/runs/49311924628/attempts/3 ")"
check "starts ci.yaml on main" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$member_before")"
check "and its summary names the attempt and its account" \
  "$(contains "$(cat "$step_dir/summary")" "; its message names run 49311924628 on force-march/gM77, which has attempt 2 of 3 started by legion-implementer.bot., for whom ci-route.sh does not route it as the train: not tested\$")"

echo "case: the workflow's step reads a re-run whose cancelled attempt left a test job skipped as untested, and starts ci.yaml"
# sjawhar's dispatch, cancelled after targets passed while a test-arm64 leg had not started, and
# sjawhar's re-run of one test-x86_64 leg, which runs ci-ok again over the skipped leg: the run
# concludes success.
cp "$step_dir/train-run.json" "$step_dir/train-run.kept"
jq '.run_attempt = 2' "$step_dir/train-run.kept" > "$step_dir/train-run.json"
printf '%s\n' 'sjawhar cancelled' sjawhar > "$step_dir/train-attempts"
latest_jobs skipped
step_run "$step_dir/member-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "reads every page of the latest attempt's jobs" \
  "$(contains "$(cat "$step_dir/calls")" "^api --paginate repos/cybermonklabs/legion/actions/runs/49311924628/jobs?filter=latest&per_page=100 ")"
check "starts ci.yaml on main" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$member_before")"
check "and its summary names the skipped leg" \
  "$(contains "$(cat "$step_dir/summary")" "; its message names run 49311924628 on force-march/gM77, which has 2 attempts, and of its latest attempt's test jobs test-arm64 (1) concluded skipped: not tested\$")"
echo "case: the workflow's step reads a re-run after a failed attempt that left a browser leg skipped as untested, and starts ci.yaml"
# An attempt before the last that concluded failure, not cancelled, is held the same way.
printf '%s\n' 'sjawhar failure' sjawhar > "$step_dir/train-attempts"
latest_jobs success skipped
step_run "$step_dir/member-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "starts ci.yaml on main" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$member_before")"
check "and its summary names the skipped leg" \
  "$(contains "$(cat "$step_dir/summary")" "which has 2 attempts, and of its latest attempt's test jobs test-browser (1) concluded skipped: not tested\$")"
echo "case: the workflow's step reads a re-run whose test jobs all passed, and starts no run"
latest_jobs
step_run "$step_dir/member-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "starts no run" "$(is "$dispatched" "")"
check "and its summary names the run" \
  "$(contains "$(cat "$step_dir/summary")" "^- this push's head is the squash commit of pull request #9490 from its head $member_head, which run 49311924628 on force-march/gM77 merged and passed")"

echo "case: the workflow's step takes the test jobs from ci-route.sh, so a class added there alone is held to passing"
# The same re-run, whose latest attempt also holds a test-gpu leg that was skipped. With a
# ci-route.sh whose WORK_JOBS names test-gpu, that leg is a test job.
jq '.jobs += [{name: "test-gpu (1)", conclusion: "skipped"}]' "$step_dir/train-jobs.json" > "$step_dir/train-jobs.next"
mv "$step_dir/train-jobs.next" "$step_dir/train-jobs.json"
awk '{ if ($0 == "WORK_JOBS=(test-arm64 test-x86_64 test-browser)") print "WORK_JOBS=(test-arm64 test-x86_64 test-browser test-gpu)"; else print }' \
  "$script_dir/ci-route.sh" > "$step_dir/checkout/.github/scripts/ci-route.sh"
check "the checkout's ci-route.sh names test-gpu among WORK_JOBS" \
  "$(contains "$(cat "$step_dir/checkout/.github/scripts/ci-route.sh")" '^WORK_JOBS=(test-arm64 test-x86_64 test-browser test-gpu)$')"
step_run "$step_dir/member-pulls.json"
cp "$script_dir/ci-route.sh" "$step_dir/checkout/.github/scripts/ci-route.sh"
check "the step passes" "$(is "$status" 0)"
check "starts ci.yaml on main" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$member_before")"
check "and its summary names the skipped test-gpu leg" \
  "$(contains "$(cat "$step_dir/summary")" "which has 2 attempts, and of its latest attempt's test jobs test-gpu (1) concluded skipped: not tested\$")"
# The control: with the repository's ci-route.sh, which names no test-gpu, that leg is no test job.
step_run "$step_dir/member-pulls.json"
check "  with the repository's ci-route.sh: the step passes" "$(is "$status" 0)"
check "  starts no run" "$(is "$dispatched" "")"
latest_jobs

echo "case: a failed read of the latest jobs of a re-run starts main CI"
touch "$step_dir/refuse-jobs"
step_run "$step_dir/member-pulls.json"
rm "$step_dir/refuse-jobs"
mv "$step_dir/train-run.kept" "$step_dir/train-run.json"
printf '%s\n' sjawhar > "$step_dir/train-attempts"
check "the fallback succeeds" "$(is "$status" 0)"
check "starts the fallback run" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$step_before")"
check "and gh's words are in its log" "$(contains "$err" '^gh: Bad Gateway (HTTP 502)$')"

echo "case: a failed read of an attempt starts main CI"
touch "$step_dir/refuse-attempts"
step_run "$step_dir/member-pulls.json"
rm "$step_dir/refuse-attempts"
check "the fallback succeeds" "$(is "$status" 0)"
check "starts the fallback run" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$step_before")"
check "and gh's words are in its log" "$(contains "$err" '^gh: Bad Gateway (HTTP 502)$')"

echo "case: the workflow's step reads a dispatch that names a job as untested, and starts ci.yaml"
cp "$step_dir/train-event-fields.json" "$step_dir/train-event-fields.kept"
jq '.inputs.job = "test-x86_64"' "$step_dir/train-event-fields.kept" > "$step_dir/train-event-fields.json"
step_run "$step_dir/member-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "starts ci.yaml on main" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$member_before")"
check "and its summary names the job the run was dispatched with" \
  "$(contains "$(cat "$step_dir/summary")" "; its message names run 49311924628 on force-march/gM77, which was dispatched with job test-x86_64, which runs one job alone: not tested\$")"

echo "case: the workflow's step reads a dispatch whose event-fields artifact it cannot download as untested, and starts ci.yaml"
rm "$step_dir/train-event-fields.json"
step_run "$step_dir/member-pulls.json"
mv "$step_dir/train-event-fields.kept" "$step_dir/train-event-fields.json"
check "the step passes" "$(is "$status" 0)"
check "starts ci.yaml on main" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$member_before")"
check "and its summary says the run has no inputs to read" \
  "$(contains "$(cat "$step_dir/summary")" "; its message names run 49311924628 on force-march/gM77, which has no inputs to read, since its event-fields artifact could not be read: not tested\$")"

echo "case: the workflow's step reads an event-fields artifact that holds no inputs object as untested, and starts ci.yaml"
cp "$step_dir/train-event-fields.json" "$step_dir/train-event-fields.kept"
for contents in 'not json {' '{"inputs": "x"}' '' '{"inputs": []} {"inputs": "x"}'; do
  printf '%s' "$contents" > "$step_dir/train-event-fields.json"
  step_run "$step_dir/member-pulls.json"
  check "  '$contents': the step passes" "$(is "$status" 0)"
  check "  '$contents': starts ci.yaml on main" \
    "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$member_before")"
  check "  '$contents': and its summary says the run has no inputs to read" \
    "$(contains "$(cat "$step_dir/summary")" "which has no inputs to read, since its event-fields artifact could not be read: not tested\$")"
done
mv "$step_dir/train-event-fields.kept" "$step_dir/train-event-fields.json"

echo "case: the workflow's step reads the group run of the push's head's tree, and the landing it ends starts no run"
# The push of group 77's landing's last commit, whose message names no run: the dispatch list
# holds group 77's run, which the stand-ins answer as above, with its head's history by tree.
step_sha=$landed step_message=$landed_subject step_before=$landed_before
printf '%s\n' "$landed_tree" > "$step_dir/tree"
jq -r '.[] | "\(.sha) \(.tree)"' <<<"$main_history_77" > "$step_dir/history"
jq -r '.[] | "\(.sha) \(.tree)"' <<<"$group_history_77" > "$step_dir/train-history"
# group_listed <attempts>: the dispatch list, group 77's run with that many attempts.
group_listed() {
  jq -n --arg head "$group_head" --arg tree "$landed_tree" --argjson attempts "$1" \
    '{total_count: 1, workflow_runs: [{id: 49311924628, event: "workflow_dispatch",
       head_branch: "force-march/gM77", head_sha: $head, head_commit: {id: $head, tree_id: $tree},
       conclusion: "success", run_attempt: $attempts, check_suite_id: 133302908537}]}' > "$step_dir/workflow-runs.json"
}
group_listed 1
step_run "$step_dir/no-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "starts no run" "$(is "$dispatched" "")"
check "reads the run's event-fields artifact" \
  "$(contains "$(cat "$step_dir/calls")" "^run download 49311924628 --repo cybermonklabs/legion -n event-fields -D ")"
check "and its one attempt" \
  "$(contains "$(cat "$step_dir/calls")" "^api repos/cybermonklabs/legion/actions/runs/49311924628/attempts/1 ")"
check "and its summary names the group's landing" \
  "$(contains "$(cat "$step_dir/summary")" "^- this push's head ends the landing of a merge-train group whose run passed: no run is started\$")"
echo "case: the workflow's step reads a group run one attempt of which another account started as untested, and starts ci.yaml"
group_listed 2
printf '%s\n' 'sjawhar failure' 'legion-implementer[bot]' > "$step_dir/train-attempts"
step_run "$step_dir/no-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "starts ci.yaml on main" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$landed_before")"
check "and its summary names the attempt and its account" \
  "$(contains "$(cat "$step_dir/summary")" "run 49311924628 on force-march/gM77 has attempt 2 of 2 started by legion-implementer.bot., for whom ci-route.sh does not route it as the train: not tested\$")"
printf '%s\n' '{"total_count": 0, "workflow_runs": []}' > "$step_dir/workflow-runs.json"
printf '%s\n' sjawhar > "$step_dir/train-attempts"
step_sha=$member_landed step_before=$member_before
printf '%s\n' "$member_tree" > "$step_dir/tree"
jq -r '.[] | "\(.sha) \(.tree)"' <<<"$main_history_member" > "$step_dir/history"

echo "case: the workflow's step reads a staging push run's ci-ok by the name a push gives it"
# The push run's fields as GitHub serves them, assembled as in the decision's staging case.
printf '%s\n' 49673787694 > "$step_dir/train-run-id"
step_message=$(member_message "$(trailers 49673787694)")
jq -n --arg head "$group_head" --arg branch "$staging_branch" \
  '{id: 49673787694, name: "CI", path: ".github/workflows/ci.yaml", event: "push",
    status: "completed", conclusion: "success", head_branch: $branch, head_sha: $head,
    run_attempt: 1, check_suite_id: 135061000001, actor: {login: "sjawhar-agent[bot]"},
    triggering_actor: {login: "sjawhar-agent[bot]"}}' > "$step_dir/train-run.json"
jq -n --arg head "$group_head" \
  '{total_count: 1, check_runs: [{name: "ci-ok", head_sha: $head, status: "completed",
     conclusion: "success", check_suite: {id: 135061000001}}]}' > "$step_dir/train-ci-ok.json"
step_run "$step_dir/member-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "starts no run" "$(is "$dispatched" "")"
check "reads ci-ok, not ci-ok (dispatch), at the run's head" \
  "$(contains "$(cat "$step_dir/calls")" "^api repos/cybermonklabs/legion/commits/$group_head/check-runs?check_name=ci-ok&filter=all&per_page=100 ")"
check "downloads no event-fields artifact and reads no attempt for a push" \
  "$(is "$(contains "$(cat "$step_dir/calls")" "^run download \|/attempts/")" false)"
check "and its summary names the staging's run" \
  "$(contains "$(cat "$step_dir/summary")" "^- this push's head is the squash commit of pull request #9490 from its head $member_head, which run 49673787694 on $staging_branch merged and passed, as the head's Train-Run and Train-Member trailers name them: no run is started\$")"

echo "case: the workflow's step reads the parents of a member's pin, and its squash starts no run"
# #9490's squash, landed by the staging's run 49673787694 through a pin over 0b4d29c8: GitHub
# merged #9490 from the pin, whose parents are the member head and main's tip.
step_sha=$member_landed step_message=$(member_message "$(trailers 49673787694)") step_before=$member_before
printf '%s\n' "$member_tree" > "$step_dir/tree"
jq -r '.[] | "\(.sha) \(.tree)"' <<<"$main_history_member" > "$step_dir/history"
printf '%s\n' 49673787694 > "$step_dir/train-run-id"
printf '%s\n' "$group_head" > "$step_dir/train-head"
cp "$script_dir/testdata/main-bypass-check/gm77-group-parents.txt" "$step_dir/train-parents"
printf '%s\n' "$pin" > "$step_dir/pull-head"
jq -n --arg merge "$member_landed" --arg head "$pin" --arg base "$gm77_base" \
  '[{number: 9490, state: "closed",
     title: "fix(cipher/helper): the refresh loop no longer loses a login'"'"'s reschedule or reads a stale one",
     merged_at: "2026-12-14T15:39:10Z", merge_commit_sha: $merge,
     head: {ref: "fix/cipher-refresh-hang", sha: $head}, base: {ref: "main", sha: $base}}]' > "$step_dir/pin-pulls.json"
printf '%s %s\n' "$member_head" "$member_before" > "$step_dir/pull-parents"
step_run "$step_dir/pin-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "starts no run" "$(is "$dispatched" "")"
check "and its summary names the pin over the member head" \
  "$(contains "$(cat "$step_dir/summary")" "its message names pull request #9490, which GitHub merged at it from pin $pin over head $member_head, and run 49673787694")"
echo "case: the workflow's step reads a pin whose first parent is main's tip as no member's, and starts a run"
printf '%s %s\n' "$member_before" "$member_head" > "$step_dir/pull-parents"
step_run "$step_dir/pin-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "and starts ci.yaml on main" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$member_before")"
echo "case: the workflow's step reads a pin over another head, a later head of the pull request, as no member's, and starts a run"
printf '%s %s\n' "$moved_head" "$member_before" > "$step_dir/pull-parents"
step_run "$step_dir/pin-pulls.json"
: > "$step_dir/pull-parents"
check "the step passes" "$(is "$status" 0)"
check "and starts ci.yaml on main" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$member_before")"
echo "case: the workflow's step reads a later head of the pull request, whose only parent is the member head, as no member's, and starts a run"
printf '%s\n' "$member_head" > "$step_dir/pull-parents"
step_run "$step_dir/pin-pulls.json"
: > "$step_dir/pull-parents"
check "the step passes" "$(is "$status" 0)"
check "and starts ci.yaml on main" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$member_before")"

echo "case: the workflow's step reads a window's run as deep as its members, and the squash of its 150th starts no run"
# A window of 219 entries, as the merge bot's staging builds one: merges m1 to m219 on the base,
# each with the member's head as its second parent, and the squashes s1 to s150 on main above the
# same base, with 300 older commits under it on both. The push lands s150 from s149, its trailers
# naming the staging's run and member 150. Read 100 commits deep, as main reads it, the run's
# history holds m219 to m120 alone, and no commit of main's.
w() { printf '%s%036x' "$1" "$2"; }
window_base=$(w ba5e 0)
{
  for i in $(seq 219 -1 1); do
    if [ "$i" -eq 1 ]; then under=$window_base; else under=$(w a1a1 $((i - 1))); fi
    echo "$(w a1a1 "$i") $under $(w b0b0 "$i")"
  done
  echo "$window_base $(w 0d0d 1)"
  for j in $(seq 1 300); do echo "$(w 0d0d "$j") $(w 0d0d $((j + 1)))"; done
} > "$step_dir/train-parents"
{
  for i in $(seq 150 -1 1); do echo "$(w 5e5e "$i") $(w 7ee5 "$i")"; done
  echo "$window_base $(w 7eeb 0)"
  for j in $(seq 1 300); do echo "$(w 0d0d "$j") $(w 7ee0 "$j")"; done
} > "$step_dir/history"
window_staging=automation/merge-bot/01a2b3c4-0000-7000-8000-000000000219/1
step_sha=$(w 5e5e 150) step_before=$(w 5e5e 149)
step_message=$(printf 'fix(window): member 150 (#11150)\n\nTrain-Run: 50600000001\nTrain-Member: #11150 %s\n' "$(w b0b0 150)")
printf '%s\n' "$(w 7ee5 150)" > "$step_dir/tree"
printf '%s\n' 50600000001 > "$step_dir/train-run-id"
printf '%s\n' "$(w a1a1 219)" > "$step_dir/train-head"
printf '%s\n' "$(w b0b0 150)" > "$step_dir/pull-head"
jq -n --arg head "$(w a1a1 219)" --arg branch "$window_staging" \
  '{id: 50600000001, name: "CI", path: ".github/workflows/ci.yaml", event: "push",
    status: "completed", conclusion: "success", head_branch: $branch, head_sha: $head,
    run_attempt: 1, check_suite_id: 135070000001, actor: {login: "legion-implementer[bot]"},
    triggering_actor: {login: "legion-implementer[bot]"}}' > "$step_dir/train-run.json"
jq -n --arg head "$(w a1a1 219)" \
  '{total_count: 1, check_runs: [{name: "ci-ok", head_sha: $head, status: "completed",
     conclusion: "success", check_suite: {id: 135070000001}}]}' > "$step_dir/train-ci-ok.json"
jq -n --arg merge "$(w 5e5e 150)" --arg head "$(w b0b0 150)" --arg base "$window_base" \
  '[{number: 11150, state: "closed", title: "fix(window): member 150", merged_at: "2026-12-20T03:00:00Z",
     merge_commit_sha: $merge, head: {ref: "fix/window-150", sha: $head}, base: {ref: "main", sha: $base}}]' \
  > "$step_dir/window-pulls.json"
step_run "$step_dir/window-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "starts no run" "$(is "$dispatched" "")"
check "reads the run's head 400 commits deep, the first depth that reaches the base" \
  "$(is "$(cat "$step_dir/depth-$(w a1a1 219)")" 400)"
check "and its summary names member 150 and the run" \
  "$(contains "$(cat "$step_dir/summary")" "^- this push's head is the squash commit of pull request #11150 from its head $(w b0b0 150), which run 50600000001 on $window_staging merged and passed")"
echo "case: a run whose history shares no commit with main's stops reading at 3,200 commits and starts a run"
# The same run with its base and the commits under it renamed, so no commit of it is main's.
sed -i "s/$window_base/$(w dead 0)/; s/0d0d/0e0e/g" "$step_dir/train-parents"
step_run "$step_dir/window-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "reads no deeper than 3,200 commits" "$(is "$(cat "$step_dir/depth-$(w a1a1 219)")" 3200)"
check "and starts ci.yaml on main" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$(w 5e5e 149)")"

# window <members>: the staging's run for a window of that many members, its base the commit under
# the last merge and 300 older commits under that: its head's history as the stand-in git serves
# it, and the run and its ci-ok at its head.
window() {
  awk -v n="$1" 'function h(p, i) { return sprintf("%s%036x", p, i) }
    BEGIN {
      for (i = n; i >= 1; i--) print h("a1a1", i), (i == 1 ? h("ba5e", 0) : h("a1a1", i - 1)), h("b0b0", i)
      print h("ba5e", 0), h("0d0d", 1)
      for (j = 1; j <= 300; j++) print h("0d0d", j), h("0d0d", j + 1)
    }' > "$step_dir/train-parents"
  printf '%s\n' "$(w a1a1 "$1")" > "$step_dir/train-head"
  jq --arg head "$(w a1a1 "$1")" '.head_sha = $head' "$step_dir/train-run.json" > "$step_dir/train-run.next"
  mv "$step_dir/train-run.next" "$step_dir/train-run.json"
  jq --arg head "$(w a1a1 "$1")" '.check_runs[0].head_sha = $head' "$step_dir/train-ci-ok.json" > "$step_dir/train-ci-ok.next"
  mv "$step_dir/train-ci-ok.next" "$step_dir/train-ci-ok.json"
}
echo "case: a window of 3,199 members, its base the 3,200th commit of the run's history, starts no run"
window 3199
step_run "$step_dir/window-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "starts no run" "$(is "$dispatched" "")"
check "reads the run's head to the limit, $train_limit commits" "$(is "$(cat "$step_dir/depth-$(w a1a1 3199)")" "$train_limit")"
echo "case: a window of 3,200 members, its base past the limit, starts a run, and the reasoning names the limit"
window 3200
step_run "$step_dir/window-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "starts ci.yaml on main" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$(w 5e5e 149)")"
check "and its summary says the read stopped at its limit" \
  "$(contains "$(cat "$step_dir/summary")" "whose head's first-parent history, read to its limit of $train_limit commits, holds none of the 451 read from this push's head: not tested\$")"

echo "case: a passing group reached through a bridge's second parent starts no main CI"
bridge_base=$(w ba5e 0)
bridge_head=$(w a1a1 220)
bridge_group=$(w a1a1 219)
printf '%s\n' "$bridge_head" > "$step_dir/train-head"
printf '%s\n' "$bridge_head $bridge_base $bridge_group" "$bridge_base $(w 0d0d 1)" > "$step_dir/train-parents"
printf '%s\n' "$bridge_base $bridge_group" "$(w a1a1 149) $(w b0b0 150)" \
  "$(w a1a1 150) $(w b0b0 151)" > "$step_dir/train-merge-parents"
jq --arg head "$bridge_head" --arg tree "$(w 7ee5 151)" '.head_sha = $head | .head_commit.tree_id = $tree' \
  "$step_dir/train-run.json" > "$step_dir/train-run.next"
printf '%s\n' "$(w b0b0 150)" > "$step_dir/first-bridge-member"
printf '%s\n' "$(w b0b0 149)" > "$step_dir/queue-bridge-member"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"
step_before=$bridge_base
printf '%s %s\n' "$step_sha" "$(w 7ee5 150)" "$bridge_base" "$(w 7eeb 0)" > "$step_dir/history"
printf '50600000001\t#11150 %s\n' "$(w b0b0 150)" > "$step_dir/landing-trailers"
jq -n --arg sha "$step_sha" --arg member "$(w b0b0 150)" --arg pending "$(w b0b0 151)" '
  {data:{repository:{
    p11150:{state:"MERGED",baseRefName:"main",mergedAt:"fixture",mergeCommit:{oid:$sha},headRefOid:$member},
    p11151:{state:"OPEN",baseRefName:"main",mergedAt:null,headRefOid:$pending}
  }}}' > "$step_dir/prior-pulls.json"
step_run "$step_dir/window-pulls.json"
check "the bridged member's push passes" "$(is "$status" 0)"
check "a recorded member inside the tested bridge starts no CI" "$(is "$dispatched" "")"
check "the bridge search deepens even though its first parent is main" \
  "$(is "$(cat "$step_dir/depth-$bridge_head")" 200)"

echo "case: the bridge's final member also reuses the passing group CI"
step_sha=$(w 5e5e 151) step_before=$(w 5e5e 150)
step_message=$(printf 'fix(window): final member (#11151)\n\nTrain-Run: 50600000001\nTrain-Member: #11151 %s\n' "$(w b0b0 151)")
{
  printf '%s %s\n' "$step_sha" "$(w 7ee5 151)"
  cat "$step_dir/history"
} > "$step_dir/history.next"
mv "$step_dir/history.next" "$step_dir/history"
printf '%s\n' "$(w 7ee5 151)" > "$step_dir/tree"
printf '%s\n' "$(w b0b0 151)" > "$step_dir/pull-head"
printf '50600000001\t#11151 %s\n50600000001\t#11150 %s\n' "$(w b0b0 151)" "$(w b0b0 150)" > "$step_dir/landing-trailers"
jq --arg merge "$step_sha" --arg head "$(w b0b0 151)" \
  '.[0] |= (.number = 11151 | .merge_commit_sha = $merge | .head.sha = $head)' \
  "$step_dir/window-pulls.json" > "$step_dir/final-pulls.json"
jq -n --arg sha "$(w 5e5e 150)" --arg member "$(w b0b0 150)" \
  --arg final "$step_sha" --arg final_member "$(w b0b0 151)" '
  {data:{repository:{
    p11150:{state:"MERGED",baseRefName:"main",mergedAt:"fixture",mergeCommit:{oid:$sha},headRefOid:$member},
    p11151:{state:"MERGED",baseRefName:"main",mergedAt:"fixture",mergeCommit:{oid:$final},headRefOid:$final_member}
  }}}' > "$step_dir/prior-pulls.json"
step_run "$step_dir/final-pulls.json"
check "the final bridged push passes" "$(is "$status" 0)"
check "the final recorded member starts no CI" "$(is "$dispatched" "")"

echo "case: a stack layer with a contiguous tested landing chain starts no CI"
jq '.[0].base.ref = "stack-parent"' "$step_dir/final-pulls.json" > "$step_dir/stack-layer.json"
step_run "$step_dir/stack-layer.json"
check "the proved stack layer does not dispatch" "$(is "$dispatched" "")"

echo "case: an interrupted group with another member missing defers main CI"
cp "$step_dir/train-run.json" "$step_dir/equal-tree-run"
jq --arg tree "$(w 7ee5 999)" '.head_commit.tree_id = $tree' "$step_dir/equal-tree-run" > "$step_dir/train-run.json"
cp "$step_dir/history" "$step_dir/contiguous-history"
unrelated_head=$(w f00d 1)
step_before=$unrelated_head
printf '%s %s\n' "$step_sha" "$(w 7ee5 151)" "$unrelated_head" "$untested_tree" \
  "$bridge_base" "$(w 7eeb 0)" > "$step_dir/history"
printf '50600000001\t#11151 %s\n\t\n' "$(w b0b0 151)" > "$step_dir/landing-trailers"
cp "$step_dir/prior-pulls.json" "$step_dir/merged-pulls"
jq --arg head "$(w b0b0 150)" '.data.repository.p11150 = {state:"OPEN",baseRefName:"main",mergedAt:null,headRefOid:$head}' \
  "$step_dir/merged-pulls" > "$step_dir/prior-pulls.json"
step_run "$step_dir/final-pulls.json"
check "an incomplete verified group does not dispatch" "$(is "$dispatched" "")"

echo "case: a one-member interrupted group still dispatches"
cp "$step_dir/train-merge-parents" "$step_dir/multi-member-parents"
printf '%s %s\n' "$(w a1a1 150)" "$(w b0b0 151)" > "$step_dir/train-merge-parents"
step_run "$step_dir/final-pulls.json"
check "the single staged member dispatches when it lands" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$unrelated_head")"
mv "$step_dir/multi-member-parents" "$step_dir/train-merge-parents"

echo "case: a later direct push still requests CI after the train stops early"
saved_head=$step_sha saved_message=$step_message
step_before=$step_sha
step_sha=$(w c0de 911)
step_message='fix: direct commit after an abandoned train'
printf '%s\n' "$(w 7ee5 912)" > "$step_dir/tree"
cp "$step_dir/history" "$step_dir/before-direct"
{ printf '%s %s\n' "$step_sha" "$(w 7ee5 912)"; cat "$step_dir/before-direct"; } > "$step_dir/history"
step_run "$step_dir/no-pulls.json"
check "the direct push dispatches CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$saved_head")"
mv "$step_dir/before-direct" "$step_dir/history"
step_sha=$saved_head step_message=$saved_message step_before=$unrelated_head
printf '%s\n' "$(w 7ee5 151)" > "$step_dir/tree"

mv "$step_dir/merged-pulls" "$step_dir/prior-pulls.json"
echo "case: an unrelated push between members of the same group starts CI"
printf '%s %s\n' "$step_sha" "$(w 7ee5 151)" "$unrelated_head" "$untested_tree" \
  "$(w 5e5e 150)" "$(w 7ee5 150)" "$bridge_base" "$(w 7eeb 0)" > "$step_dir/history"
printf '50600000001\t#11150 %s\n' "$(w b0b0 150)" >> "$step_dir/landing-trailers"
step_run "$step_dir/final-pulls.json"
check "the interrupted train dispatches" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$unrelated_head")"

echo "case: A lands with trailers, B lands without them, another push intervenes, then C completes the group"
cp "$step_dir/landing-trailers" "$step_dir/full-landing-trailers"
cp "$step_dir/history" "$step_dir/two-member-history"
cp "$step_dir/prior-pulls.json" "$step_dir/two-member-pulls"
cp "$step_dir/train-merge-parents" "$step_dir/two-member-parents"
printf '%s %s\n' "$(w a1a1 148)" "$(w b0b0 149)" >> "$step_dir/train-merge-parents"
printf '%s %s\n' "$step_sha" "$(w 7ee5 151)" "$unrelated_head" "$untested_tree" \
  "$(w 5e5e 150)" "$(w 7ee5 150)" "$(w 5e5e 149)" "$(w 7ee5 149)" \
  "$bridge_base" "$(w 7eeb 0)" > "$step_dir/history"
jq --arg sha "$(w 5e5e 149)" --arg member "$(w b0b0 149)" '
  .data.repository.p11149 = {state:"MERGED",baseRefName:"main",mergedAt:"fixture",mergeCommit:{oid:$sha},headRefOid:$member}
' "$step_dir/two-member-pulls" > "$step_dir/prior-pulls.json"
printf '50600000001\t#11151 %s\n\t\n\t\n50600000001\t#11149 %s\n' \
  "$(w b0b0 151)" "$(w b0b0 149)" > "$step_dir/landing-trailers"
step_run "$step_dir/final-pulls.json"
check "the last member dispatches even when an earlier merge has no trailer" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$unrelated_head")"
jq --arg moved "$(w b0b0 152)" '.data.repository.p11150.headRefOid = $moved' \
  "$step_dir/prior-pulls.json" > "$step_dir/moved-prior-pulls.json"
cp "$step_dir/prior-pulls.json" "$step_dir/exact-prior-pulls.json"
mv "$step_dir/moved-prior-pulls.json" "$step_dir/prior-pulls.json"
step_run "$step_dir/final-pulls.json"
check "the last member dispatches if an earlier member merged at a moved head" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$unrelated_head")"
mv "$step_dir/exact-prior-pulls.json" "$step_dir/prior-pulls.json"
mv "$step_dir/full-landing-trailers" "$step_dir/landing-trailers"
mv "$step_dir/two-member-history" "$step_dir/history"
mv "$step_dir/two-member-pulls" "$step_dir/prior-pulls.json"
mv "$step_dir/two-member-parents" "$step_dir/train-merge-parents"

echo "case: an earlier group's landing absent from the staged ancestry starts CI"
printf '50600000001\t#11151 %s\n50600000000\t#11100 %s\n50600000001\t#11150 %s\n' \
  "$(w b0b0 151)" "$(w b0b0 1100)" "$(w b0b0 150)" > "$step_dir/landing-trailers"
step_run "$step_dir/final-pulls.json"
check "the later member of the interrupted group dispatches" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$unrelated_head")"

echo "case: an unrelated commit cannot impersonate a tested landing with copied trailers"
printf '50600000001\t#11151 %s\n50600000999\t#11100 %s\n50600000001\t#11150 %s\n' \
  "$(w b0b0 151)" "$bridge_base" "$(w b0b0 150)" > "$step_dir/landing-trailers"
step_run "$step_dir/final-pulls.json"
check "a fabricated run and member on an unrelated commit cannot suppress CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$unrelated_head")"

echo "case: a stack layer cannot reuse group CI across an unrelated push"
step_run "$step_dir/stack-layer.json"
check "the interrupted stack dispatches" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$unrelated_head")"

echo "case: a pipelined run can reuse earlier landings in its tested ancestry"
cp "$step_dir/equal-tree-run" "$step_dir/train-run.json"
jq -c --arg sha "$unrelated_head" --arg member "$bridge_group" '
  .data.repository.p11100 = {state:"MERGED",baseRefName:"main",mergedAt:"fixture",mergeCommit:{oid:$sha},headRefOid:$member}
' "$step_dir/prior-pulls.json" > "$step_dir/prior-pulls.next"
mv "$step_dir/prior-pulls.next" "$step_dir/prior-pulls.json"
printf '%s\n' "$bridge_group" > "$step_dir/prior-head"
jq --arg head "$bridge_group" --arg tree "$untested_tree" \
  '.id = 50600000000 | .head_sha = $head | .head_commit.tree_id = $tree' "$step_dir/train-run.json" > "$step_dir/prior-run.json"
printf '50600000001\t#11151 %s\n50600000000\t#11100 %s\n50600000001\t#11150 %s\n' \
  "$(w b0b0 151)" "$bridge_group" "$(w b0b0 150)" > "$step_dir/landing-trailers"
step_run "$step_dir/final-pulls.json"
check "the tested earlier member does not interrupt the train" "$(is "$dispatched" "")"

echo "case: a successor needs CI after the previous group leaves an untested tip"
cp "$step_dir/history" "$step_dir/pipelined-history"
printf '%s %s\n' "$step_sha" "$(w 7ee5 151)" "$unrelated_head" "$untested_tree" \
  "$bridge_base" "$(w 7eeb 0)" > "$step_dir/history"
printf '50600000001\t#11151 %s\n50600000000\t#11100 %s\n' \
  "$(w b0b0 151)" "$bridge_group" > "$step_dir/landing-trailers"
jq --arg tree "$(w 7ee5 999)" '.head_commit.tree_id = $tree' "$step_dir/prior-run.json" > "$step_dir/prior-run.next"
mv "$step_dir/prior-run.next" "$step_dir/prior-run.json"
cp "$step_dir/prior-pulls.json" "$step_dir/merged-pulls"
jq --arg head "$(w b0b0 150)" '.data.repository.p11150 = {state:"OPEN",baseRefName:"main",mergedAt:null,headRefOid:$head}' \
  "$step_dir/merged-pulls" > "$step_dir/prior-pulls.json"
step_run "$step_dir/final-pulls.json"
check "the new train's first member requests CI across an abandoned prefix" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$unrelated_head")"
check "the untested predecessor is named" "$(contains "$(cat "$step_dir/summary")" 'the preceding run stopped before')"
cp "$step_dir/train-parents" "$step_dir/old-stage-base"
printf '%s\n' "$bridge_head $unrelated_head $bridge_group" "$unrelated_head $bridge_base" > "$step_dir/train-parents"
printf '50600000001\t#11151 %s\n' "$(w b0b0 151)" > "$step_dir/landing-trailers"
step_run "$step_dir/final-pulls.json"
check "a successor staged from the exact main tip needs no extra CI" "$(is "$dispatched" "")"
mv "$step_dir/old-stage-base" "$step_dir/train-parents"
jq 'del(.head_commit)' "$step_dir/prior-run.json" > "$step_dir/prior-run.next"
mv "$step_dir/prior-run.next" "$step_dir/prior-run.json"
mv "$step_dir/pipelined-history" "$step_dir/history"
mv "$step_dir/merged-pulls" "$step_dir/prior-pulls.json"

echo "case: a real earlier squash cannot borrow a missing run"
jq --arg tree "$(w 7ee5 999)" '.head_commit.tree_id = $tree' "$step_dir/equal-tree-run" > "$step_dir/train-run.json"
printf '50600000001\t#11151 %s\n50600000999\t#11100 %s\n50600000001\t#11150 %s\n' \
  "$(w b0b0 151)" "$bridge_group" "$(w b0b0 150)" > "$step_dir/landing-trailers"
step_run "$step_dir/final-pulls.json"
check "a missing prior run cannot suppress CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$unrelated_head")"
mv "$step_dir/equal-tree-run" "$step_dir/train-run.json"

cp "$step_dir/contiguous-history" "$step_dir/history"
rm "$step_dir/landing-trailers"
step_before=$(w 5e5e 150)

echo "case: copying a bridged member's trailers on a direct push still starts CI"
step_run "$step_dir/no-pulls.json"
check "the direct push passes" "$(is "$status" 0)"
check "a copied trailer without a matching merge record starts a run" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$step_before")"

echo "case: a bridge whose named group run failed still starts CI"
jq '.conclusion = "failure"' "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"
step_run "$step_dir/final-pulls.json"
check "the failed run's member push passes" "$(is "$status" 0)"
check "a failed group is not evidence" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$step_before")"

echo "case: consecutive one-parent staging squashes match their recorded member prefix"
jq --arg tree "$(w 7ee5 151)" '.conclusion = "success" | .head_commit.tree_id = $tree' "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"
printf '%s\tmerge bot staging: %s (#11151)\n%s\tmerge bot staging: %s (#11150)\n' \
  "$bridge_group" "$(w b0b0 151)" "$bridge_base" "$(w b0b0 150)" > "$step_dir/bot-staged-members"
printf '%s\n' "$bridge_head $bridge_group" "$bridge_group $bridge_base" "$bridge_base $(w 0d0d 1)" > "$step_dir/train-parents"
printf '50600000001\t#11151 %s\n50600000001\t#11150 %s\n' "$(w b0b0 151)" "$(w b0b0 150)" > "$step_dir/landing-trailers"
step_run "$step_dir/final-pulls.json"
check "consecutive bot members start no main CI" "$(is "$dispatched" "")"

echo "case: a continuous last landing with a different tree dispatches CI"
cp "$step_dir/train-run.json" "$step_dir/tree-matching-run"
jq --arg tree "$(w 7ee5 999)" '.head_commit.tree_id = $tree' "$step_dir/tree-matching-run" > "$step_dir/train-run.json"
step_run "$step_dir/final-pulls.json"
check "the continuous but differently tested final landing dispatches" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$step_before")"
mv "$step_dir/tree-matching-run" "$step_dir/train-run.json"

echo "case: the bot writer's abbreviated heads do not prove membership"
full_bot_head=$(w b0b0 151)
printf '%s\tmerge bot staging: %s (#11151)\n%s\tmerge bot staging: %s (#11150)\n' \
  "$bridge_group" "${full_bot_head:0:12}" "$bridge_base" "$(w b0b0 150)" > "$step_dir/bot-staged-members"
step_run "$step_dir/final-pulls.json"
check "abbreviated bot staging heads dispatch main CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$step_before")"
printf '%s\tmerge bot staging: %s (#11151)\n%s\tmerge bot staging: %s (#11150)\n' \
  "$bridge_group" "$(w b0b0 151)" "$bridge_base" "$(w b0b0 150)" > "$step_dir/bot-staged-members"

echo "case: a single-parent bot stage with malformed evidence does not fall back to merge ancestry"
cp "$step_dir/bot-staged-members" "$step_dir/valid-bot-staged-members"
printf '%s\tunknown staged commit format\n' "$bridge_group" > "$step_dir/bot-staged-members"
step_run "$step_dir/final-pulls.json"
check "a bot run with malformed staging evidence dispatches" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$step_before")"
mv "$step_dir/valid-bot-staged-members" "$step_dir/bot-staged-members"

echo "case: a bot squash after an unrelated push no longer matches staging"
jq --arg tree "$(w 7ee5 999)" '.head_commit.tree_id = $tree' "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"
step_before=$unrelated_head
printf '%s %s\n' "$step_sha" "$(w 7ee5 151)" "$unrelated_head" "$untested_tree" \
  "$(w 5e5e 150)" "$(w 7ee5 150)" "$bridge_base" "$(w 7eeb 0)" > "$step_dir/history"
printf '50600000001\t#11151 %s\n\t\n50600000001\t#11150 %s\n' "$(w b0b0 151)" "$(w b0b0 150)" > "$step_dir/landing-trailers"
step_run "$step_dir/final-pulls.json"
check "the interrupted bot landing dispatches" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$unrelated_head")"
fi

if [[ "$part" != recorded ]]; then
printf '%s\n' 50600000001 > "$step_dir/train-run-id"
printf '\n' > "$step_dir/prior-head"
cat > "$step_dir/train-run.json" <<'JSON'
{"id":50600000001,"path":".github/workflows/ci.yaml","event":"push","head_branch":"automation/merge-bot/fixture/1","run_attempt":1,"check_suite_id":135070000001,"triggering_actor":{"login":"legion-implementer[bot]"}}
JSON
cat > "$step_dir/train-ci-ok.json" <<'JSON'
{"total_count":1,"check_runs":[{"name":"ci-ok","conclusion":"success","check_suite":{"id":135070000001}}]}
JSON

# Run the actual workflow with real Git objects and a local remote. The preceding
# decision fixtures do not stand in for Git's first-parent bridge traversal.
echo "case: nested bridges in a real staging graph preserve the staged member list"
touch "$step_dir/use-real-git"
real_repo="$step_dir/bridge-origin.git"
git init --bare -q "$real_repo"
git -C "$real_repo" config user.name Fixture
git -C "$real_repo" config user.email fixture@example.invalid
git -C "$real_repo" config uploadpack.allowFilter true
git -C "$real_repo" config uploadpack.allowAnySHA1InWant true
git init -q "$step_dir/checkout"
git -C "$step_dir/checkout" remote add origin "file://$real_repo"
fake_tree() {
  local blob
  blob=$(printf '%s\n' "$1" | git -C "$real_repo" hash-object -w --stdin)
  printf '100644 blob %s\tfixture\n' "$blob" | git -C "$real_repo" mktree
}
real_commit() { git -C "$real_repo" commit-tree "$@"; }
real_tree_base=$(fake_tree base)
real_tree_a=$(fake_tree a)
real_tree_b=$(fake_tree b)
real_tree_other=$(fake_tree other)
real_base=$(real_commit "$real_tree_base" -m base)
real_a=$(real_commit "$real_tree_a" -p "$real_base" -m 'member A')
real_b=$(real_commit "$real_tree_b" -p "$real_base" -m 'member B')
real_stage_a=$(real_commit "$real_tree_a" -p "$real_base" -p "$real_a" -m 'Merge #301 into the group')
real_inner=$(real_commit "$real_tree_a" -p "$real_base" -p "$real_stage_a" -m 'Bridge: inner stage')
real_stage_b=$(real_commit "$real_tree_b" -p "$real_inner" -p "$real_b" -m 'Merge #302 into the group')
real_head=$(real_commit "$real_tree_b" -p "$real_base" -p "$real_stage_b" -m 'Bridge: outer stage')
real_direct=$(real_commit "$real_tree_other" -p "$real_base" -m 'unrelated direct push')
real_msg_a=$(printf 'Member A\n\nTrain-Run: 50600000001\nTrain-Member: #301 %s' "$real_a")
real_msg_b=$(printf 'Member B\n\nTrain-Run: 50600000001\nTrain-Member: #302 %s' "$real_b")
printf '%s\n' "$real_head" > "$step_dir/train-head"
jq --arg head "$real_head" --arg tree "$real_tree_b" \
  '.head_sha = $head | .head_commit.tree_id = $tree | .conclusion = "success"' \
  "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"

real_merge_records() {
  jq -n --arg a "$1" --arg b "$2" --arg member_a "$real_a" --arg member_b "$real_b" '
    {data:{repository:{
      p301:{state:"MERGED",baseRefName:"main",mergedAt:"fixture",mergeCommit:{oid:$a},headRefOid:$member_a},
      p302:{state:"MERGED",baseRefName:"main",mergedAt:"fixture",mergeCommit:{oid:$b},headRefOid:$member_b}
    }}}' > "$step_dir/prior-pulls.json"
  git -C "$real_repo" update-ref refs/heads/main "$2"
}
real_step() {
  step_sha=$1 step_before=$2 step_message=$3
  jq -n --arg sha "$step_sha" --arg head "$4" --argjson pr "$5" '
    [{number:$pr, merged_at:"fixture", merge_commit_sha:$sha, head:{sha:$head}}]
  ' > "$step_dir/real-pulls.json"
  step_run "$step_dir/real-pulls.json"
}
real_interrupted_a=$(real_commit "$real_tree_other" -p "$real_direct" -m "$real_msg_a")
real_interrupted_b=$(real_commit "$real_tree_other" -p "$real_interrupted_a" -m "$real_msg_b")
real_merge_records "$real_interrupted_a" "$real_interrupted_b"
real_step "$real_interrupted_a" "$real_direct" "$real_msg_a" "$real_a" 301
check "the actual nested bridge defers an interrupted intermediate" "$(is "$dispatched" "")"
check "the actual bridge identified an outstanding member" \
  "$(contains "$(cat "$step_dir/summary")" 'still has members to land')"
real_step "$real_interrupted_b" "$real_interrupted_a" "$real_msg_b" "$real_b" 302
check "the actual nested bridge dispatches for its interrupted final member" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_interrupted_a")"

echo "case: a closed or off-main roster member cannot defer a changed landing"
jq '.data.repository.p302 = {state:"CLOSED", baseRefName:"main", mergedAt:null}' \
  "$step_dir/prior-pulls.json" > "$step_dir/prior-pulls.next"
mv "$step_dir/prior-pulls.next" "$step_dir/prior-pulls.json"
real_step "$real_interrupted_a" "$real_direct" "$real_msg_a" "$real_a" 301
check "a closed unmerged member does not defer CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_direct")"
real_off_main=$(real_commit "$real_tree_b" -p "$real_base" -m 'merge on a different branch')
real_merge_records "$real_interrupted_a" "$real_off_main"
jq '.data.repository.p302.baseRefName = "other-branch"' "$step_dir/prior-pulls.json" > "$step_dir/prior-pulls.next"
mv "$step_dir/prior-pulls.next" "$step_dir/prior-pulls.json"
git -C "$real_repo" update-ref refs/heads/main "$real_interrupted_a"
real_step "$real_interrupted_a" "$real_direct" "$real_msg_a" "$real_a" 301
check "an off-main merge does not defer CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_direct")"
jq '.data.repository.p302.baseRefName = "main"' "$step_dir/prior-pulls.json" > "$step_dir/prior-pulls.next"
mv "$step_dir/prior-pulls.next" "$step_dir/prior-pulls.json"
real_step "$real_interrupted_a" "$real_direct" "$real_msg_a" "$real_a" 301
check "a main-target merge missing from both first-parent histories does not defer CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_direct")"

echo "case: a contradictory pending row does not defer CI"
jq '.data.repository.p302.state = "OPEN"' "$step_dir/prior-pulls.json" > "$step_dir/prior-pulls.next"
mv "$step_dir/prior-pulls.next" "$step_dir/prior-pulls.json"
real_step "$real_interrupted_a" "$real_direct" "$real_msg_a" "$real_a" 301
check "an open row with merge evidence cannot authorize deferral" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_direct")"

real_contiguous_a=$(real_commit "$real_tree_a" -p "$real_base" -m "$real_msg_a")
real_contiguous_b=$(real_commit "$real_tree_other" -p "$real_contiguous_a" -m "$real_msg_b")
real_merge_records "$real_contiguous_a" "$real_contiguous_b"
real_step "$real_contiguous_b" "$real_contiguous_a" "$real_msg_b" "$real_b" 302
check "the actual nested bridge rejects a continuous final tree mismatch" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_contiguous_a")"
real_equal_b=$(real_commit "$real_tree_b" -p "$real_contiguous_a" -m "$real_msg_b")
real_merge_records "$real_contiguous_a" "$real_equal_b"
real_step "$real_equal_b" "$real_contiguous_a" "$real_msg_b" "$real_b" 302
check "the actual nested bridge reuses CI on the equal final tree" "$(is "$dispatched" "")"

echo "case: a missing, null or malformed tested tree cannot suppress CI"
cp "$step_dir/train-run.json" "$step_dir/valid-tree-receipt"
for untested_tree_receipt in 'del(.head_commit.tree_id)' '.head_commit.tree_id = null' '.head_commit.tree_id = ""' '.head_commit.tree_id = []'; do
  jq "$untested_tree_receipt" "$step_dir/valid-tree-receipt" > "$step_dir/train-run.json"
  real_step "$real_contiguous_b" "$real_contiguous_a" "$real_msg_b" "$real_b" 302
  check "a bad tested tree dispatches: $untested_tree_receipt" "$(is "$dispatched" \
    "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_contiguous_a")"
done
mv "$step_dir/valid-tree-receipt" "$step_dir/train-run.json"

echo "case: stale or malformed GraphQL cannot hide a valid current REST merge record"
real_merge_records "$real_interrupted_a" "$real_interrupted_b"
cp "$step_dir/prior-pulls.json" "$step_dir/valid-graphql"
for bad_current in 'del(.data.repository.p302)' \
  '.data.repository.p302 = {state:"OPEN",baseRefName:"main",mergedAt:null}' \
  '.data.repository.p302.state = "MERGED" | .data.repository.p302.mergeCommit = null'; do
  jq "$bad_current" "$step_dir/valid-graphql" > "$step_dir/prior-pulls.json"
  real_step "$real_interrupted_b" "$real_interrupted_a" "$real_msg_b" "$real_b" 302
  check "bad current GraphQL evidence dispatches: $bad_current" "$(is "$dispatched" \
    "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_interrupted_a")"
done
mv "$step_dir/valid-graphql" "$step_dir/prior-pulls.json"

echo "case: a new group outside the stopped group's tested ancestry dispatches"
jq '.id = 50600000000' "$step_dir/train-run.json" > "$step_dir/prior-run.json"
printf '%s\n' "$real_head" > "$step_dir/prior-head"
real_prefix=$(real_commit "$real_tree_other" -p "$real_direct" \
  -m "$(printf 'Member A\n\nTrain-Run: 50600000000\nTrain-Member: #301 %s' "$real_a")")
real_c=$(real_commit "$real_tree_a" -p "$real_base" -m 'member C')
real_d=$(real_commit "$real_tree_b" -p "$real_base" -m 'member D')
real_stage_c=$(real_commit "$real_tree_a" -p "$real_base" -p "$real_c" -m 'Merge #303 into the group')
real_other_head=$(real_commit "$real_tree_b" -p "$real_stage_c" -p "$real_d" -m 'Merge #304 into the group')
real_msg_c=$(printf 'Member C\n\nTrain-Run: 50600000001\nTrain-Member: #303 %s' "$real_c")
real_successor=$(real_commit "$real_tree_other" -p "$real_prefix" -m "$real_msg_c")
printf '%s\n' "$real_other_head" > "$step_dir/train-head"
jq --arg head "$real_other_head" '.head_sha = $head' "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"
jq -n --arg a "$real_prefix" --arg c "$real_successor" --arg a_head "$real_a" --arg c_head "$real_c" \
  --arg b_head "$real_b" --arg d_head "$real_d" '
  {data:{repository:{
    p301:{state:"MERGED",baseRefName:"main",mergedAt:"fixture",mergeCommit:{oid:$a},headRefOid:$a_head},
    p302:{state:"OPEN",baseRefName:"main",mergedAt:null,headRefOid:$b_head},
    p303:{state:"MERGED",baseRefName:"main",mergedAt:"fixture",mergeCommit:{oid:$c},headRefOid:$c_head},
    p304:{state:"OPEN",baseRefName:"main",mergedAt:null,headRefOid:$d_head}
  }}}' > "$step_dir/prior-pulls.json"
real_step "$real_successor" "$real_prefix" "$real_msg_c" "$real_c" 303
check "the successor over the stopped prefix starts main CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_prefix")"
check "the successor identifies the stopped run" "$(contains "$(cat "$step_dir/summary")" 'the preceding run stopped before')"


echo "case: a predecessor merged below the initial history counts as landed"
real_older_base=$real_contiguous_a
for ((older_index=0; older_index<105; older_index++)); do
  real_older_base=$(real_commit "$real_tree_a" -p "$real_older_base" -m "direct main history $older_index")
done
real_old_stage_a=$(real_commit "$real_tree_a" -p "$real_older_base" -p "$real_a" -m 'Merge #301 into the group')
real_old_stage_b=$(real_commit "$real_tree_b" -p "$real_old_stage_a" -p "$real_b" -m 'Merge #302 into the group')
real_below_window=$(real_commit "$real_tree_other" -p "$real_older_base" -m "$real_msg_b")
printf '%s\n' "$real_old_stage_b" > "$step_dir/train-head"
jq --arg head "$real_old_stage_b" '.head_sha = $head' "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"
real_merge_records "$real_contiguous_a" "$real_below_window"
real_step "$real_below_window" "$real_older_base" "$real_msg_b" "$real_b" 302
check "the older predecessor is absent from the initial history" \
  "$(is "$(jq -r --arg old "$real_contiguous_a" 'any(.[]; .sha == $old)' "$step_dir/runner/main-bypass-head-history.json")" false)"
check "the older predecessor is proved on main by the extended first-parent read" \
  "$(is "$(jq -r --arg old "$real_contiguous_a" 'IN($old; .older[])' "$step_dir/runner/bypass-future-main.json")" true)"
check "completing despite the shallow history dispatches CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_older_base")"

echo "case: an older merge beyond the secondary window remains unproved"
saved_train_limit=$train_limit
train_limit=100
real_step "$real_below_window" "$real_older_base" "$real_msg_b" "$real_b" 302
check "the secondary proof does not exceed its history bound" \
  "$(is "$(jq -r '((.older | length) + (.later | length)) <= 100' "$step_dir/runner/bypass-future-main.json")" true)"
check "a merge beyond the secondary window remains unknown" \
  "$(is "$(jq -r --arg old "$real_contiguous_a" 'IN($old; .older[])' "$step_dir/runner/bypass-future-main.json")" false)"
check "unproved older history cannot defer main CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_older_base")"
check "the secondary lookup does not unshallow the staging checkout" \
  "$(is "$(git -C "$step_dir/checkout" rev-parse --is-shallow-repository)" true)"
train_limit=$saved_train_limit

echo "case: a closed staged PR does not block a group's last merge"
stage_with_dropped=$(real_commit "$real_tree_b" -p "$real_stage_b" -p "$real_c" -m 'Merge #303 into the group')
printf '%s\n' "$stage_with_dropped" > "$step_dir/train-head"
jq --arg head "$stage_with_dropped" --arg tree "$real_tree_b" '.head_sha = $head | .head_commit.tree_id = $tree' \
  "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"
real_merge_records "$real_contiguous_a" "$real_contiguous_b"
jq '.data.repository.p303 = {state:"CLOSED",baseRefName:"main",mergedAt:null,mergeCommit:null}' \
  "$step_dir/prior-pulls.json" > "$step_dir/prior-pulls.next"
mv "$step_dir/prior-pulls.next" "$step_dir/prior-pulls.json"
real_step "$real_contiguous_a" "$real_base" "$real_msg_a" "$real_a" 301
check "a closed member does not make a continuous intermediate unverified" "$(is "$dispatched" "")"
real_step "$real_contiguous_b" "$real_contiguous_a" "$real_msg_b" "$real_b" 302
check "the last remaining member dispatches on a different tree" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_contiguous_a")"

echo "case: the octopus roster preserves each exact numbered parent"
octopus_subject=$(printf 'train(cutover): 3 approved pull requests in one merge\n\n- #301 at %.12s: member A\n- #302 at %.12s: member B\n- #303 at %.12s: member C' \
  "$real_a" "$real_b" "$real_c")
octopus_head=$(real_commit "$real_tree_b" -p "$real_base" -p "$real_a" -p "$real_b" -p "$real_c" -m "$octopus_subject")
printf '%s\n' "$octopus_head" > "$step_dir/train-head"
jq --arg head "$octopus_head" '.head_sha = $head' "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"
jq --arg head "$real_c" '.data.repository.p303 = {state:"OPEN",baseRefName:"main",mergedAt:null,mergeCommit:null,headRefOid:$head}' \
  "$step_dir/prior-pulls.json" > "$step_dir/prior-pulls.next"
mv "$step_dir/prior-pulls.next" "$step_dir/prior-pulls.json"
real_step "$real_contiguous_a" "$real_base" "$real_msg_a" "$real_a" 301
check "all cutover parents reach the production roster reader" "$(is "$(jq -r --arg a "$real_a" --arg b "$real_b" --arg c "$real_c" '
  sort_by(.number | tonumber) | map([.number,.head]) == [["301",$a],["302",$b],["303",$c]]
' "$step_dir/runner/staged-members.json")" true)"

echo "case: an open member can defer CI only while its head is the staged head"
printf '%s\n' "$real_head" > "$step_dir/train-head"
jq --arg head "$real_head" '.head_sha = $head' "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"
real_merge_records "$real_interrupted_a" "$real_interrupted_b"
cp "$step_dir/prior-pulls.json" "$step_dir/open-member-template"
for head in "$real_b" "$real_c" null; do
  jq --arg head "$head" '.data.repository.p302 = {state:"OPEN",baseRefName:"main",mergedAt:null,
    headRefOid:(if $head == "null" then null else $head end)}' \
    "$step_dir/open-member-template" > "$step_dir/prior-pulls.json"
  real_step "$real_interrupted_a" "$real_direct" "$real_msg_a" "$real_a" 301
  if [[ "$head" == "$real_b" ]]; then
    check "the same open staged head still defers CI" "$(is "$dispatched" "")"
  else
    check "a moved or missing pending head requests CI" "$(is "$dispatched" \
      "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_direct")"
  fi
done
fi

summary "the main bypass check's decision"
