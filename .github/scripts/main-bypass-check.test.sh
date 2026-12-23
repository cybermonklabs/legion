#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
train_limit=$(yq -r '.jobs[].steps[] | select(.env.HEAD_SHA != null) | .env.TRAIN_HISTORY_LIMIT' \
  "$script_dir/../workflows/main-bypass-check.yaml")

queued=1dc54c7e8a9b0f2d3c4e5a6b7c8d9e0f1a2b3c4d
bypassed=3f8a2b4c6d8e0f2a4b6c8d0e2f4a6b8c0d2e4f6a
elsewhere=5b0c4d6e8f0a2b4c6d8e0f2a4b6c8d0e2f4a6b8c
untested_tree=7e1d0c9b8a7f6e5d4c3b2a1f0e9d8c7b6a5f4e3d
untested_base=0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c

as_history() { jq -nRc '[inputs | split(" ") | {sha: .[0], tree: .[1]}]'; }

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
gm77_inputs=$(jq -nc --arg base "$gm77_base" \
  '{"migration-base": $base, "every-job": "false", "formal-models-deep": "false", "round-trips": "default"}')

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

failed_landed=43928698342277ea5c06069c2241f43becdad700
failed_tree=1ee6aa83c348caa13b6574d8647b64b4cb30550e
failed_group_head=584e8ef3b30871489ec7623c38026601d9e745f1

bot_landed=36d9d9361030030e44bef9eb82df33f38e53a1f7
bot_tree=2edc377eaf13b588f8de8908d87664fe765d688f
bot_before=9e912699fe48a2cd47264225fed164d082ba2d2b
bot_head=bae2f672250cab3933c6832ad03a6b5a16989696
bot_subject="test: INFRA-7964 direct-route probe P (#43)"
bot_history=$(printf '%s\n' "$bot_landed $bot_tree" "$bot_before d48a66d6435215b366be2de1ed65e59285cc5996" \
  "a7dbe73812bb9989d58271be53de2ccacb574837 fc8d88adc6fbf8141ebaa9474ec52b7a40a8d81c" | as_history)
bot_later=25744f9f3c5702891382df918db0bc042b8c6249
merge_bot_app=5341240
actions_app=15368

stack_landed=9e912699fe48a2cd47264225fed164d082ba2d2b
stack_tree=d48a66d6435215b366be2de1ed65e59285cc5996
stack_before=a64b691486d77a1e1811c9a577a52936d35d5f80
stack_head=87d286cd5aed59fbfb922922e1625f04cf186743
stack_subject="test: INFRA-7964 layers-merged probe layer 2 (#41)"
stack_history=$(printf '%s\n' "$stack_landed $stack_tree" \
  "a7dbe73812bb9989d58271be53de2ccacb574837 fc8d88adc6fbf8141ebaa9474ec52b7a40a8d81c" \
  "$stack_before ae3b2d777f79c876b2acde496ebfdf7b17b2ba11" | as_history)

list() { printf '%s\n' "$@" | jq -s '.'; }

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

dispatch_ci_ok() {
  jq -n --arg conclusion "$1" \
    '{name: "ci-ok (dispatch)", conclusion: (if $conclusion == "" then null else $conclusion end)}'
}
passed_ci_ok=$(list "$(dispatch_ci_ok success)")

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

gm77_run() {
  tree_run 49311924628 workflow_dispatch force-march/gM77 "$group_head" "$landed_tree" "$1" "$2" \
    "${3-$gm77_inputs}" "$group_history_77"
}

gm81_run() {
  tree_run 49341985818 workflow_dispatch force-march/gM81 af85a0b8ae26008bb3915f192f8fe0d8e9ce749b \
    "$gm81_tree" "$1" "$2" "$gm81_inputs" "$group_history_81"
}

merge_bot_run() {
  jq -n --argjson id "$1" --arg conclusion "$2" --argjson app "$3" \
    '{id: $id, name: "merge-bot", conclusion: (if $conclusion == "" then null else $conclusion end), appId: $app}'
}

head_pull() {
  jq -n --argjson number "$1" --arg merged "$2" --arg merge "$3" --arg head "$4" --argjson bot "$5" \
    --argjson parents "${6-[]}" \
    '{number: $number, mergedAt: (if $merged == "" then null else $merged end),
      mergeCommitSha: (if $merge == "" then null else $merge end), headSha: $head, mergeBot: $bot,
      headParents: $parents}'
}
gate_check=154884094172
app_check=154885661292
bot_pull=$(head_pull 43 2026-12-18T03:50:55Z "$bot_landed" "$bot_head" \
  "$(list "$(merge_bot_run "$gate_check" success "$actions_app")" "$(merge_bot_run "$app_check" success "$merge_bot_app")")")

run_bypass() {
  local tree=${5-$untested_tree} main
  main=${8-$(jq -nc --arg sha "$1" --arg tree "$tree" '[{sha: $sha, tree: $tree}]')}
  printf '%s\n' "${6-[]}" > "$work/tree-runs.json"
  printf '%s\n' "$main" > "$work/head-history.json"
  printf '%s\n' "${9-[]}" > "$work/head-pulls.json"
  printf '%s\n' "${10-null}" > "$work/train-run.json"
  set +e
  out=$(HEAD_SHA=$1 HEAD_MESSAGE=$2 RUNS=$3 CI_OK=$4 HEAD_TREE=$tree \
    TREE_RUNS_FILE="$work/tree-runs.json" BASE_SHA=${7-$untested_base} HEAD_HISTORY_FILE="$work/head-history.json" \
    HEAD_PULLS_FILE="$work/head-pulls.json" TRAIN_RUN_FILE="$work/train-run.json" TRAIN_HISTORY_LIMIT="$train_limit" \
    timeout 60 "$script_dir/main-bypass-check.sh" 2>"$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

landing() {
  run_bypass "$landed" "$landed_subject" '[]' '[]' "$landed_tree" "$1" "$landed_before" "$main_history_77"
}

not_counted() {
  landing "$(list "$1")"
  check "  starts a run" "$(is "$out" "dispatch $landed")"
  check "  and says why the run does not count" \
    "$(contains "$err" "1 ci[.]yaml run(s) were read: $2: not tested\$")"
}

bot_landing() {
  run_bypass "$bot_landed" "$bot_subject" '[]' '[]' "$bot_tree" '[]' "${2-$bot_before}" "$bot_history" "$1"
}

bot_refused() {
  bot_landing "$1"
  check "  starts a run" "$(is "$out" "dispatch $bot_landed")"
  check "  and says why" \
    "$(contains "$err" "^commit $bot_landed ($bot_subject): .*; $2: not tested\$")"
}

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
run_bypass "$bypassed" "fix(ci): an admin merge, pushed past the queue" \
  '[]' \
  "$(list "$(ci_ok_run success)")"
check "the head is not tested" "$(is "$out" "dispatch $bypassed")"
check "says the ci-ok is there and the merge-group run is not" \
  "$(contains "$err" "^commit $bypassed (fix(ci): an admin merge, pushed past the queue): it is the head of no ci.yaml merge-group run and its 1 ci-ok check run(s) concluded success; $no_tree_run: not tested\$")"

echo "case: a head that is the head of a merge-group run with a passing ci-ok starts nothing"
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
run_bypass "$bypassed" \
  "$(printf 'docs(ci): write the trailer down\n\nThe trailer is spelled\n\nskip-checks: true\n\nand GitHub reads it only where it is last. This paragraph comes after it.\n')" \
  '[]' '[]'
check "the head is read rather than passed over" "$(is "$out" "dispatch $bypassed")"

echo "case: the workflow step that gathers the head's readings runs under a shell with pipefail"
bypass_workflow="$script_dir/../workflows/main-bypass-check.yaml"
bypass_default_shell=$(yq -r '.defaults.run.shell // ""' "$bypass_workflow" 2>/dev/null)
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
run_bypass "$bypassed" \
  "$(printf 'plan: record handoff\n\nCo-authored-by: a <a@example.com>\nskip-checks: true\n')" \
  '[]' '[]'
check "a trailer block ending in skip-checks starts nothing" "$(is "$out" "")"

echo "case: the message shapes the skip-checks rule reads as a trailer, and those it does not"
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
run_bypass "$failed_landed" "fix(daemon): read a typed block attribute that Dispatch serves as a JSON number (#9125)" \
  '[]' '[]' "$failed_tree" \
  "$(list "$(tree_run 48953717222 workflow_dispatch force-march/gM31 "$failed_group_head" "$failed_tree" failure "$(list "$(dispatch_ci_ok failure)")")")"
check "starts a run" "$(is "$out" "dispatch $failed_landed")"
check "  and says the group run failed" \
  "$(contains "$err" "run 48953717222 on force-march/gM31 concluded failure: not tested\$")"

echo "case: a group run whose last attempt failed does not count, though an earlier attempt's ci-ok passed"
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
gm77_attempts() {
  tree_run 49311924628 workflow_dispatch force-march/gM77 "$group_head" "$landed_tree" success "$passed_ci_ok" \
    "$gm77_inputs" "$group_history_77" "$1" "${2-null}"
}
attempts() { printf '%s\n' "$@" | jq -nRc '[inputs | {actor: .}]'; }
test_jobs() { printf '%s\n' "$@" | jq -nRc '[inputs | capture("^(?<name>.*):(?<conclusion>[a-z]+)$")]'; }
passed_legs=$(test_jobs 'test-arm64 (1):success' 'test-x86_64 (1):success' 'test-browser (1):success')
not_counted "$(gm77_attempts "$(attempts sjawhar 'legion-implementer[bot]' sjawhar)" "$passed_legs")" \
  "run 49311924628 on force-march/gM77 has attempt 2 of 3 started by legion-implementer.bot., for whom ci-route.sh does not route it as the train"
not_counted "$(gm77_attempts '[]')" \
  "run 49311924628 on force-march/gM77 has no attempts read, and so no account that started them"
landing "$(list "$(gm77_attempts "$(attempts sjawhar 'sjawhar-agent[bot]')" "$passed_legs")")"
check "  a re-run by the other train account decides" "$(is "$status" 0)"
check "  starts nothing" "$(is "$out" "")"
check "  and counts the run" \
  "$(contains "$err" "run 49311924628 on force-march/gM77 passed with its ci-ok, and this push continues its landing of the merges over $gm77_base: tested\$")"

echo "case: a re-run group run whose latest attempt holds a test job that did not pass does not count"
reran=$(attempts sjawhar sjawhar)
not_counted "$(gm77_attempts "$reran" "$(test_jobs 'test-arm64 (1):skipped' 'test-x86_64 (1):success' 'test-browser (1):success')")" \
  "run 49311924628 on force-march/gM77 has 2 attempts, and of its latest attempt's test jobs test-arm64 (1) concluded skipped"
not_counted "$(gm77_attempts "$reran" "$(test_jobs 'test-arm64 (1):success' 'test-x86_64 (1):success' 'test-browser (1):cancelled')")" \
  "run 49311924628 on force-march/gM77 has 2 attempts, and of its latest attempt's test jobs test-browser (1) concluded cancelled"
not_counted "$(gm77_attempts "$reran")" \
  "run 49311924628 on force-march/gM77 has 2 attempts, and no test job of its latest attempt was read"
not_counted "$(gm77_attempts "$reran" "$(test_jobs 'targets:success' 'daily-report:skipped' 'ci-ok (dispatch):success')")" \
  "run 49311924628 on force-march/gM77 has 2 attempts, and no test job of its latest attempt was read"
landing "$(list "$(gm77_attempts "$reran" "$(jq -c '. + [
  {name: "daily-report", conclusion: "skipped"},
  {name: "(github.event_name == '"'merge_group'"') && '"'private-names'"' || '"'private-names (not run)'"'", conclusion: "skipped"},
  {name: "ci-ok (dispatch)", conclusion: "failure"}]' <<<"$passed_legs")")")"
check "  every test job passed: decides" "$(is "$status" 0)"
check "  starts nothing" "$(is "$out" "")"
check "  and counts the run" \
  "$(contains "$err" "run 49311924628 on force-march/gM77 passed with its ci-ok, and this push continues its landing of the merges over $gm77_base: tested\$")"

echo "case: a group run dispatched with no migration-base does not count"
not_counted "$(gm77_run success "$passed_ci_ok" '{"formal-models-deep": "false", "round-trips": "default"}')" \
  "run 49311924628 on force-march/gM77 was dispatched with no migration-base, the commit its group was built on"

echo "case: a group run whose inputs or head history could not be read does not count"
not_counted "$(gm77_run success "$passed_ci_ok" null)" \
  "run 49311924628 on force-march/gM77 has no inputs to read, since its event-fields artifact could not be read"
not_counted "$(tree_run 49311924628 workflow_dispatch force-march/gM77 "$group_head" "$landed_tree" success "$passed_ci_ok" "$gm77_inputs" '[]')" \
  "run 49311924628 on force-march/gM77 names migration-base $gm77_base, which its head's first-parent history does not hold below the head"

echo "case: a passing dispatch of the tree at a release tag does not count"
not_counted "$(tree_run 49331652496 workflow_dispatch legion-envoy-v38.4.2 "$landed" "$landed_tree" success "$passed_ci_ok")" \
  "run 49331652496 on legion-envoy-v38.4.2 is on no merge-train group branch"

echo "case: the bypass check's own passing run on main does not count"
not_counted "$(tree_run 49324509626 workflow_dispatch main "$landed" "$landed_tree" success "$(list "$(ci_ok_run success)")")" \
  "run 49324509626 on main is on no merge-train group branch"

echo "case: a pull-request run on a branch under force-march/ does not count"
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
bot_landing "$(list "$bot_pull")"
check "decides" "$(is "$status" 0)"
check "starts nothing" "$(is "$out" "")"
check "says what it read of the head and of its pull request" \
  "$(contains "$err" "^commit $bot_landed ($bot_subject): it is the head of no ci[.]yaml merge-group run and it carries no ci-ok check run; no ci[.]yaml run was read for its tree $bot_tree; 1 pull request(s) were read for it: pull request #43 was merged at it, the latest merge-bot check run from app 5341240 at its head $bot_head concluded success, and this push moved main to it from $bot_before: tested\$")"
check "says the push needs no run" \
  "$(contains "$err" "^this push's head is the squash commit of a pull request the merge bot landed: no run is started\$")"

echo "case: a native stack's landing by one merge-async, read at its top layer, starts nothing"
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
run_bypass "$bypassed" "fix(ci): an admin merge, pushed past the queue" '[]' '[]' "$untested_tree" '[]' "$bot_landed" \
  "$(jq -c --arg sha "$bypassed" --arg tree "$untested_tree" '[{sha: $sha, tree: $tree}] + .' <<<"$bot_history")" \
  "$(list "$bot_pull")"
check "starts a run" "$(is "$out" "dispatch $bypassed")"
check "and says where the pull request was merged" \
  "$(contains "$err" "1 pull request(s) were read for it: pull request #43 was merged at $bot_landed, not at it: not tested\$")"

echo "case: a pull request that is not merged starts a run"
bot_refused "$(list "$(head_pull 44 '' "$bot_landed" 7fed8b6ea2479290fb43ad90b8d1e425b39bfdec \
  "$(list "$(merge_bot_run "$app_check" success "$merge_bot_app")")")")" \
  "1 pull request(s) were read for it: pull request #44 is not merged"

echo "case: a force-push back to an earlier landing of the bot starts a run"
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

train_parents_77=$(jq -nRc '[inputs | split(" ") | map(select(. != "")) | {sha: .[0], parents: .[1:]}]' \
  < "$script_dir/testdata/main-bypass-check/gm77-group-parents.txt")
member_landed=$(cell 1 1)
member_tree=$(cell 1 3)
member_before=$(cell 2 1)
member_head=0b4d29c83db363f84e0043b2374258e7a39f994c
member_subject="fix(cipher/helper): the refresh loop no longer loses a login's reschedule or reads a stale one (#9490)"
main_history_member=$(awk -F'\t' 'NR > 1 { print $1 " " $3 }' "$landing_rows" | as_history)
member_pull=$(head_pull 9490 2026-12-14T15:39:10Z "$member_landed" "$member_head" '[]')

trailers() { printf 'Train-Run: %s\nTrain-Member: #%s %s' "$1" "${3-9490}" "${2-$member_head}"; }

member_message() {
  printf '%s\n\nCo-authored-by: Sami Jawhar <sami@thecybermonk.com>\n%s\n' "$member_subject" "$1"
}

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
    '{id: $id, path: $path, event: $event, headBranch: $branch, headSha: $head,
      conclusion: (if $conclusion == "" then null else $conclusion end), triggeringActor: $actor,
      ciOk: $ci_ok, inputs: $inputs, attempts: $attempts, latestJobs: $jobs, history: $history}'
}
gm77_train=$(train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 sjawhar success)
staging_branch=automation/merge-bot/01a27c07-68e6-7ac9-abde-a0cf119e0427/1
staging_train=$(train_run 49673787694 .github/workflows/ci.yaml push "$staging_branch" 'sjawhar-agent[bot]' success)

member_push() {
  run_bypass "$member_landed" "$1" '[]' '[]' "$member_tree" '[]' "${3-$member_before}" \
    "${4-$main_history_member}" "${5-$(list "$member_pull")}" "$2"
}

member_refused() {
  member_push "$1" "$2" "$member_before" "$main_history_member" "${4-$(list "$member_pull")}"
  check "  starts a run" "$(is "$out" "dispatch $member_landed")"
  check "  and says why its trailers do not count" "$(contains "$err" "; its message $3: not tested\$")"
}

member_pull_said="1 pull request(s) were read for it: pull request #9490 carries no merge-bot check run at its head $member_head"

echo "case: the squash of a member that a passing train dispatch merged starts nothing"
member_push "$(member_message "$(trailers 49311924628)")" "$gm77_train"
check "decides" "$(is "$status" 0)"
check "starts nothing" "$(is "$out" "")"
check "says what it read of the head, of its pull request and of the run its trailers name" \
  "$(contains "$err" "^commit $member_landed ($member_subject): it is the head of no ci[.]yaml merge-group run and it carries no ci-ok check run; no ci[.]yaml run was read for its tree $member_tree; $member_pull_said; its message names pull request #9490, which GitHub merged at it from head $member_head, and run 49311924628 on force-march/gM77, which concluded success and merged that head above $gm77_base, its first commit on main, and this push moved main to it from $member_before: tested\$")"
check "names the rule, the pull request, its head and the run" \
  "$(contains "$err" "^this push's head is the squash commit of pull request #9490 from its head $member_head, which run 49311924628 on force-march/gM77 merged and passed, as the head's Train-Run and Train-Member trailers name them: no run is started\$")"

echo "case: the squash of a member that a passing staging push merged starts nothing"
member_push "$(member_message "$(trailers 49673787694)")" "$staging_train"
check "starts nothing" "$(is "$out" "")"
check "names the staging's run" \
  "$(contains "$err" "^this push's head is the squash commit of pull request #9490 from its head $member_head, which run 49673787694 on $staging_branch merged and passed, as the head's Train-Run and Train-Member trailers name them: no run is started\$")"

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
b10_pull=$(head_pull 10390 2026-12-19T06:55:02Z "$b10_landed" "$b10_member" '[]')
b10_message() {
  printf '%s\n\nTrain batch 10 (https://github.com/cybermonklabs/legion/pull/10632) lands this pull request by itself, at its approved head %s.\n\nDispatch: INFRA-7852\nTrain-Run: 50439219168\nTrain-Member: #%s %s\n' \
    "$b10_subject" "$b10_member" "${2-10390}" "$1"
}
b10_push() {
  run_bypass "$b10_landed" "$1" '[]' '[]' "$b10_tree" '[]' "$b10_before" "$b10_main" "${2-$(list "$b10_pull")}" "$b10_train"
}

echo "case: the squash of a member that a passing octopus merge merged starts nothing"
b10_push "$(b10_message "$b10_member")"
check "decides" "$(is "$status" 0)"
check "starts nothing" "$(is "$out" "")"
check "names the rule, the pull request, its head and the run" \
  "$(contains "$err" "^this push's head is the squash commit of pull request #10390 from its head $b10_member, which run 50439219168 on force-march/b10 merged and passed, as the head's Train-Run and Train-Member trailers name them: no run is started\$")"
b10_push "$(b10_message 08b377c8d86b79a5046e28de4d79d201faa38d02)" \
  "$(list "$(head_pull 10390 2026-12-19T06:55:02Z "$b10_landed" 08b377c8d86b79a5046e28de4d79d201faa38d02 '[]')")"
check "  the octopus's first parent, main's commit, as the member starts a run" "$(is "$out" "dispatch $b10_landed")"
check "  and the reasoning says why" \
  "$(contains "$err" "member #10390 08b377c8d86b79a5046e28de4d79d201faa38d02, which no merge in that run's head's first-parent history above 08b377c8d86b79a5046e28de4d79d201faa38d02, its first commit on main, has as a parent other than its first: not tested\$")"

echo "case: a squash whose Train-Member is not the pull request GitHub merged at it starts a run"
member_refused "$(member_message "$(trailers 49311924628 "$member_head" 10751)")" "$gm77_train" \
  "names member #10751 $member_head, which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: #9490 from $member_head)"
moved_head=7d1c2b3a4f5e6d7c8b9a0f1e2d3c4b5a6f7e8d9c
member_refused "$(member_message "$(trailers 49311924628)")" "$gm77_train" \
  "names member #9490 $member_head, which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: #9490 from $moved_head)" \
  "$(list "$(head_pull 9490 2026-12-14T15:39:10Z "$member_landed" "$moved_head" '[]' "[\"$member_head\"]")")"
member_refused "$(member_message "$(trailers 49311924628)")" "$gm77_train" \
  "names member #9490 $member_head, which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: none)" '[]'
b10_push "$(b10_message 49fc2bd8b56f827cfe16b876262425b123f410d7 1)"
check "  another member of the run under another number starts a run" "$(is "$out" "dispatch $b10_landed")"
check "  and says GitHub merged another pull request at it" \
  "$(contains "$err" "; its message names member #1 49fc2bd8b56f827cfe16b876262425b123f410d7, which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: #10390 from $b10_member): not tested\$")"

echo "case: the squash of a member GitHub merged from a pin over the member head starts nothing"
pin=6a5b4c3d2e1f0a9b8c7d6e5f4a3b2c1d0e9f8a7b
pinned() { list "$(head_pull 9490 2026-12-14T15:39:10Z "$member_landed" "$pin" '[]' "$1")"; }
member_push "$(member_message "$(trailers 49311924628)")" "$gm77_train" "$member_before" "$main_history_member" \
  "$(pinned "[\"$member_head\", \"$member_before\"]")"
check "decides" "$(is "$status" 0)"
check "starts nothing" "$(is "$out" "")"
check "and says GitHub merged it from the pin over the member head" \
  "$(contains "$err" "; its message names pull request #9490, which GitHub merged at it from pin $pin over head $member_head, and run 49311924628 on force-march/gM77, which concluded success and merged that head above $gm77_base, its first commit on main, and this push moved main to it from $member_before: tested\$")"

echo "case: a pin whose first parent is not the member head starts a run"
member_refused "$(member_message "$(trailers 49311924628)")" "$gm77_train" \
  "names member #9490 $member_head, which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: #9490 from $pin)" \
  "$(pinned "[\"$member_before\", \"$member_head\"]")"
member_refused "$(member_message "$(trailers 49311924628)")" "$gm77_train" \
  "names member #9490 $member_head, which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: #9490 from $pin)" \
  "$(pinned "[\"$member_head\", \"$moved_head\"]")"
member_refused "$(member_message "$(trailers 49311924628)")" "$gm77_train" \
  "names member #9490 $member_head, which is no pull request GitHub merged at it from that head or from a pin over it (merged at it: #9490 from $pin)" \
  "$(pinned '[]')"

echo "case: a squash whose message holds a --- line above its trailers starts nothing"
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

off_route="which is neither a dispatch of a force-march/ branch that ci-route.sh routes as the train for that account nor a push of an automation/merge-bot/ branch"

echo "case: a squash whose run is on a branch under neither prefix starts a run"
member_refused "$(member_message "$(trailers 49617065979)")" \
  "$(train_run 49617065979 .github/workflows/ci.yaml push scratch/INFRA-6469/release-push-keyscan-proof 'sjawhar-agent[bot]' success)" \
  "names run 49617065979, a push run on scratch/INFRA-6469/release-push-keyscan-proof started by sjawhar-agent.bot., $off_route"

echo "case: a squash whose run took another route on a train or staging branch starts a run"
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
gm77_rerun() {
  local more='{}'
  [ "$#" -lt 2 ] || more=$2
  train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 \
    "$(jq -r 'last.actor // "sjawhar"' <<<"$1")" success \
    "$train_parents_77" "$passed_ci_ok" "$(jq -c --argjson more "$more" '. + $more' <<<"$gm77_inputs")" "$1" "${3-null}"
}
member_counted() {
  check "  decides" "$(is "$status" 0)"
  check "  starts nothing" "$(is "$out" "")"
  check "  and counts the run" \
    "$(contains "$err" "^this push's head is the squash commit of pull request #9490 from its head $member_head, which run 49311924628 on force-march/gM77 merged and passed")"
}
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(gm77_rerun "$(attempts octocat sjawhar)" '{"job": "test-x86_64"}' "$passed_legs")" \
  "names run 49311924628 on force-march/gM77, which has attempt 1 of 2 started by octocat, for whom ci-route.sh does not route it as the train"
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(gm77_rerun "$(attempts sjawhar 'legion-implementer[bot]' sjawhar)" '{}' "$passed_legs")" \
  "names run 49311924628 on force-march/gM77, which has attempt 2 of 3 started by legion-implementer.bot., for whom ci-route.sh does not route it as the train"
member_refused "$(member_message "$(trailers 49311924628)")" "$(gm77_rerun '[]')" \
  "names run 49311924628 on force-march/gM77, which has no attempts read, and so no account that started them"
member_push "$(member_message "$(trailers 49311924628)")" \
  "$(gm77_rerun "$(attempts sjawhar 'sjawhar-agent[bot]')" '{}' "$passed_legs")"
member_counted

echo "case: a squash whose re-run's latest attempt holds a test job that did not pass starts a run"
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(gm77_rerun "$reran" '{}' "$(test_jobs 'test-arm64 (1):skipped' 'test-x86_64 (1):success' 'test-browser (1):success')")" \
  "names run 49311924628 on force-march/gM77, which has 2 attempts, and of its latest attempt's test jobs test-arm64 (1) concluded skipped"
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(gm77_rerun "$reran" '{}' "$(test_jobs 'test-arm64 (1):success' 'test-x86_64 (1):success' 'test-browser (1):skipped')")" \
  "names run 49311924628 on force-march/gM77, which has 2 attempts, and of its latest attempt's test jobs test-browser (1) concluded skipped"
member_refused "$(member_message "$(trailers 49311924628)")" "$(gm77_rerun "$reran")" \
  "names run 49311924628 on force-march/gM77, which has 2 attempts, and no test job of its latest attempt was read"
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
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 sjawhar success \
    "$train_parents_77" "$passed_ci_ok" null)" \
  "names run 49311924628 on force-march/gM77, which has no inputs to read, since its event-fields artifact could not be read"
member_push "$(member_message "$(trailers 49311924628)")" "$(gm77_rerun "$one_attempt" '{"job": "", "two-builds-previous": ""}')"
member_counted

echo "case: a squash whose run is of another workflow starts a run"
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(train_run 49311924628 .github/workflows/pr-title.yaml workflow_dispatch force-march/gM77 sjawhar success)" \
  "names run 49311924628, a run of .github/workflows/pr-title.yaml, not of .github/workflows/ci.yaml"

echo "case: a squash whose run carries no passing ci-ok of its own starts a run"
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 sjawhar success "$train_parents_77" '[]')" \
  "names run 49311924628 on force-march/gM77, which carries no ci-ok (dispatch) of its own"
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 sjawhar success "$train_parents_77" \
    "$(list "$(dispatch_ci_ok failure)" "$(dispatch_ci_ok "")")")" \
  "names run 49311924628 on force-march/gM77, whose ci-ok (dispatch) concluded failure, not finished"
member_refused "$(member_message "$(trailers 49673787694)")" \
  "$(train_run 49673787694 .github/workflows/ci.yaml push "$staging_branch" 'sjawhar-agent[bot]' success "$train_parents_77" "$passed_ci_ok")" \
  "names run 49673787694 on $staging_branch, which carries no ci-ok of its own"

echo "case: a squash whose run GitHub does not serve starts a run"
member_refused "$(member_message "$(trailers 1)")" null "names run 1, which GitHub does not serve"
member_refused "$(member_message "$(trailers 49311924629)")" "$gm77_train" \
  "names run 49311924629, and the run read is 49311924628"

echo "case: a squash whose member the run did not merge above main starts a run"
member_refused "$(member_message "$(trailers 49311924628 acbc458d261ef364ec3735761e44c4789d0fa68a)")" "$gm77_train" \
  "names run 49311924628 on force-march/gM77 and member #9490 acbc458d261ef364ec3735761e44c4789d0fa68a, which no merge in that run's head's first-parent history above $gm77_base, its first commit on main, has as a parent other than its first" \
  "$(list "$(head_pull 9490 2026-12-14T15:39:10Z "$member_landed" acbc458d261ef364ec3735761e44c4789d0fa68a '[]')")"
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 sjawhar success \
    "$(jq -nc --arg sha "$member_before" --arg parent "$(cell 3 1)" '[{sha: $sha, parents: [$parent]}]')")" \
  "names run 49311924628 on force-march/gM77 and member #9490 $member_head, which no merge in that run's head's first-parent history above $member_before, its first commit on main, has as a parent other than its first"
main_history_cut=$({
  printf '%s\n' "$member_landed $member_tree" "acbc458d261ef364ec3735761e44c4789d0fa68a $(cell 2 3)"
  awk -F'\t' 'NR > 3 { print $1 " " $3 }' "$landing_rows"
} | as_history)
member_push "$(member_message "$(trailers 49311924628 87468279020f56fd64be7a0e2128f26a071d8fcc 9461)")" "$gm77_train" \
  acbc458d261ef364ec3735761e44c4789d0fa68a "$main_history_cut" \
  "$(list "$(head_pull 9461 2026-12-14T15:39:06Z "$member_landed" 87468279020f56fd64be7a0e2128f26a071d8fcc '[]')")"
check "  a member merged at main's commit starts a run" "$(is "$out" "dispatch $member_landed")"
check "  and the reasoning names the bound" \
  "$(contains "$err" "member #9461 87468279020f56fd64be7a0e2128f26a071d8fcc, which no merge in that run's head's first-parent history above acbc458d261ef364ec3735761e44c4789d0fa68a, its first commit on main, has as a parent other than its first: not tested\$")"
member_push "$(member_message "$(trailers 49311924628)")" "$gm77_train" acbc458d261ef364ec3735761e44c4789d0fa68a "$main_history_cut"
check "  a member merged above it starts nothing" "$(is "$out" "")"
check "  and the reasoning names that bound" \
  "$(contains "$err" "merged that head above acbc458d261ef364ec3735761e44c4789d0fa68a, its first commit on main")"

echo "case: a squash whose run's history bounds nothing starts a run"
member_refused "$(member_message "$(trailers 49311924628)")" \
  "$(train_run 49311924628 .github/workflows/ci.yaml workflow_dispatch force-march/gM77 sjawhar success '[]')" \
  "names run 49311924628 on force-march/gM77, whose head $group_head has no history GitHub still serves"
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
member_push "$(member_message "$(trailers 49311924628)")" "$gm77_train" "$landed"
check "  starts a run" "$(is "$out" "dispatch $member_landed")"
check "  and says the push did not move main forward to the squash" \
  "$(contains "$err" "; its message names run 49311924628 on force-march/gM77 and member #9490 $member_head, which that run merged, but this push did not move main forward to it: it moved main from $landed, which the head's first-parent history does not hold below it: not tested\$")"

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
  "api $repo/actions/runs/$(cat "$dir/train-run-id")")
    [ ! -e "$dir/refuse-run" ] || refuse
    if [ -e "$dir/no-run" ]; then
      echo '{"message":"Not Found","documentation_url":"https://docs.github.com/rest/actions/workflow-runs#get-a-workflow-run","status":"404"}'
      echo "gh: Not Found (HTTP 404)" >&2
      exit 1
    fi
    answer "$dir/train-run.json" ;;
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
  # A pull request's head's parents, as the case's pull-parents file names them.
  "log -1 --format=%P $(cat "$dir/pull-head")") cat "$dir/pull-parents" ;;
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
: > "$step_dir/train-run-id"
: > "$step_dir/train-head"
: > "$step_dir/train-attempts"
: > "$step_dir/pull-parents"
real_git=$(type -P git)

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
    timeout 120 bash --noprofile --norc -eo pipefail "$step_dir/run.sh") \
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

echo "case: the workflow's step starts ci.yaml for a head GitHub associates with no pull request"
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

step_sha=$member_landed step_message=$(member_message "$(trailers 49311924628)") step_before=$member_before
printf '%s\n' "$member_tree" > "$step_dir/tree"
jq -r '.[] | "\(.sha) \(.tree)"' <<<"$main_history_member" > "$step_dir/history"
printf '%s\n' "$member_head" > "$step_dir/pull-head"
printf '%s\n' '{"total_count": 0, "check_runs": []}' > "$step_dir/merge-bot.json"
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

echo "case: a failed read of the run a member's squash names ends the step and starts no run"
touch "$step_dir/refuse-run"
step_run "$step_dir/member-pulls.json"
rm "$step_dir/refuse-run"
check "the step fails" "$(if [ "$status" -ne 0 ]; then echo true; else echo false; fi)"
check "starts no run" "$(is "$dispatched" "")"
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
step_run "$step_dir/member-pulls.json"
check "  with the repository's ci-route.sh: the step passes" "$(is "$status" 0)"
check "  starts no run" "$(is "$dispatched" "")"
latest_jobs

echo "case: a failed read of the latest jobs of a re-run a member's squash names ends the step and starts no run"
touch "$step_dir/refuse-jobs"
step_run "$step_dir/member-pulls.json"
rm "$step_dir/refuse-jobs"
mv "$step_dir/train-run.kept" "$step_dir/train-run.json"
printf '%s\n' sjawhar > "$step_dir/train-attempts"
check "the step fails" "$(if [ "$status" -ne 0 ]; then echo true; else echo false; fi)"
check "starts no run" "$(is "$dispatched" "")"
check "and gh's words are in its log" "$(contains "$err" '^gh: Bad Gateway (HTTP 502)$')"

echo "case: a failed read of an attempt of the run a member's squash names ends the step and starts no run"
touch "$step_dir/refuse-attempts"
step_run "$step_dir/member-pulls.json"
rm "$step_dir/refuse-attempts"
check "the step fails" "$(if [ "$status" -ne 0 ]; then echo true; else echo false; fi)"
check "starts no run" "$(is "$dispatched" "")"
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
step_sha=$landed step_message=$landed_subject step_before=$landed_before
printf '%s\n' "$landed_tree" > "$step_dir/tree"
jq -r '.[] | "\(.sha) \(.tree)"' <<<"$main_history_77" > "$step_dir/history"
jq -r '.[] | "\(.sha) \(.tree)"' <<<"$group_history_77" > "$step_dir/train-history"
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
step_sha=$member_landed step_message=$(member_message "$(trailers 49673787694)") step_before=$member_before
printf '%s\n' "$member_tree" > "$step_dir/tree"
jq -r '.[] | "\(.sha) \(.tree)"' <<<"$main_history_member" > "$step_dir/history"
printf '%s\n' 49673787694 > "$step_dir/train-run-id"
printf '%s\n' "$group_head" > "$step_dir/train-head"
cp "$script_dir/testdata/main-bypass-check/gm77-group-parents.txt" "$step_dir/train-parents"
printf '%s\n' "$pin" > "$step_dir/pull-head"
printf '%s\n' '{"total_count": 0, "check_runs": []}' > "$step_dir/merge-bot.json"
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
sed -i "s/$window_base/$(w dead 0)/; s/0d0d/0e0e/g" "$step_dir/train-parents"
step_run "$step_dir/window-pulls.json"
check "the step passes" "$(is "$status" 0)"
check "reads no deeper than 3,200 commits" "$(is "$(cat "$step_dir/depth-$(w a1a1 219)")" 3200)"
check "and starts ci.yaml on main" \
  "$(is "$dispatched" "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$(w 5e5e 149)")"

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

summary "the main bypass check's decision"
