#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit
set +x

# shellcheck source=.github/scripts/check-private-names-test-lib.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-private-names-test-lib.sh"

co_authored=$(printf 'fix: keep the order\n\nCo-authored-by: A <a@%s%s.example>\n' "$company" "$labs")
root_refusal='^::error::UNKNOWN: the Git history includes roots outside the default branch,'
head_target_base='^::error::UNKNOWN: Git could not find a merge base for the event head and the target branch,'
default_target_base='^::error::UNKNOWN: Git could not find a merge base for the default branch and the target branch,'
shallow_refusal='^::error::UNKNOWN: the Git history is shallow'

merge_base_status() {
  local result=0
  pr_git merge-base "$1" "$2" > /dev/null || result=$?
  printf '%s\n' "$result"
}

commits() {
  echo "case: the commits of the event's head when the pull request ref moves to a later commit"
  clean_pr
  event_head=$(pr_git rev-parse HEAD)
  pr_git_commit "fix: a later push ($key-7)"
  pr_git push -q --force "$pr_remote" HEAD:refs/pull/7/head
  check "the pull request's ref has moved past the event's head" \
    "$(is "$(pr_git -C "$pr_remote" rev-parse refs/pull/7/head):$event_head" \
      "$(pr_git rev-parse HEAD):$(pr_git rev-parse HEAD~1)")"
  run_pr_text
  check "a pull request whose head moved on mid-run passes" "$(is "$status" 0)"
  check "its receipt names the event's head" "$(receipt_is "$out" 2026-12-18T09:30:00Z)"
  pr_push
  run_pr_text
  check "that same commit, on the run's own head, fails" "$(is "$status" 1)"
  check "names its line" "$(contains "$out" 'commits:2: names the private deployment repository')"
  check "does not print the key" "$(is "$(contains "$out" "$key")" false)"

  echo "case: git reads every commit of a pull request into main"
  clean_pr
  pr_git_commit "$co_authored"
  pr_push
  run_pr_text
  check "a second commit naming the company fails" "$(is "$status" 1)"
  check "names its line, counting the first commit's" "$(contains "$out" 'commits:4: names the company')"
  check "reads the text in one GraphQL call and makes no other call" \
    "$(is "$(wc -l < "$work/calls"):$(grep -c '^graphql PrText ' "$work/calls")" 1:1)"

  clean_pr
  pr_start
  pr_many 1000 "fix: keep the order"
  pr_git_commit "$co_authored"
  pr_push
  check "the origin holds 1001 commits outside main" \
    "$(is "$(pr_git -C "$pr_remote" rev-list --count refs/heads/main..refs/pull/7/head)" 1001)"
  run_pr_text
  check "a 1001st commit naming the company fails" "$(is "$status" 1)"
  check "names its line" "$(contains "$out" 'commits:1003: names the company')"
  check "prints one completed receipt" "$(receipt_is "$out" 2026-12-18T09:30:00Z)"
  check "reads the text in one GraphQL call and makes no other call" \
    "$(is "$(wc -l < "$work/calls"):$(grep -c '^graphql PrText ' "$work/calls")" 1:1)"

  echo "case: a commit list git cannot read whole is UNKNOWN, refused, never passed"
  mv "$work/remote" "$work/remote.held"
  run_pr_text
  mv "$work/remote.held" "$work/remote"
  check "a base branch git cannot clone exits 2" "$(is "$status" 2)"
  check "says UNKNOWN, naming the branch" "$(contains "$out" "^::error::UNKNOWN: git could not read main's history (")"
  check "prints no receipt" "$(is "$(receipts "$out")" 0)"
  short_git "$work/short-git"
  PATH="$work/short-git:$PATH" run_pr_text
  check "a git log that exits 0 with one record of the 1001 exits 2" "$(is "$status" 2)"
  check "says UNKNOWN, naming both counts" \
    "$(contains "$out" "UNKNOWN: git could not read the commits from main to [0-9a-f]\{40\} whole (git lists 1001 commits and 1 of its records parse)")"
  check "prints no receipt for a short read" "$(is "$(receipts "$out")" 0)"
  failing_git "$work/git-log-fails" log -z
  : > "$work/git-trace"
  PATH="$work/git-log-fails:$PATH" GIT_TRACE="$work/git-trace" run_pr_text
  check "a git log that fails exits 2" "$(is "$status" 2)"
  check "says UNKNOWN, naming the commits" \
    "$(contains "$out" "UNKNOWN: git could not read the commits from main to [0-9a-f]\{40\} (fatal: the case refuses this read)")"
  check "and scans nothing" "$(is "$(contains "$out" '^check-private-names:')" false)"
  # A fetch can start git's automatic maintenance in the background. If it creates an entry after
  # the EXIT trap's rm lists its parent, rm can fail and replace the run's exit code under errexit.
  # GIT_TRACE writes each command git starts to the file, each record starting a line with its time
  # and source line. A path argument holding a newline and then a whole launch record would read as
  # a launch and fail this check; it cannot hide a real one.
  trace=$(< "$work/git-trace")
  trace_record='^[^[:space:]]\{1,\}[[:space:]][^[:space:]]\{1,\}[[:space:]]*trace: '
  check "the trace holds the fetch of the pull request's ref, so it saw the run's git" \
    "$(contains "$trace" "${trace_record}built-in: git fetch -q --filter=tree:0 --no-tags origin +refs/pull/7/head:refs/pull/7/head\$")"
  maintenance_launch="${trace_record}run_command: git maintenance run --auto\([[:space:]]\|\$\)"
  check "a fetch path containing git maintenance is not a maintenance launch" \
    "$(is "$(contains '0 run-command.c:1 trace: run_command: git fetch /tmp/git maintenance/repo' "$maintenance_launch")" false)"
  check "a maintenance launch is recognized" \
    "$(contains '0 run-command.c:1 trace: run_command: git maintenance run --auto --quiet --detach' "$maintenance_launch")"
  check "and that fetch starts no git maintenance, which would outlive the run" \
    "$(is "$(contains "$trace" "$maintenance_launch")" false)"
  # A jq that fails whenever it is handed -R and -s, which only the reading of git's records is.
  mkdir -p "$work/records-jq"
  {
    printf '#!/usr/bin/env bash\nREAL_JQ=%q\n' "$(command -v jq)"
    cat <<'JQ'
raw=no slurp=no
for a in "$@"; do case $a in -R) raw=yes ;; -s) slurp=yes ;; esac; done
[ "$raw" = yes ] && [ "$slurp" = yes ] || exec "$REAL_JQ" "$@"
echo "jq: the case refuses this read" >&2
exit 5
JQ
  } > "$work/records-jq/jq"
  chmod +x "$work/records-jq/jq"
  PATH="$work/records-jq:$PATH" run_pr_text
  check "git's records that jq cannot read exit 2" "$(is "$status" 2)"
  check "says UNKNOWN, naming the records" \
    "$(contains "$out" "^::error::UNKNOWN: git could not read the commits from main to [0-9a-f]\{40\} as records (jq: the case refuses this read)")"
  jq '.pull_request.head.sha = "0000000000000000000000000000000000000001"' "$work/event.json" > "$work/event.next"
  mv "$work/event.next" "$work/event.json"
  run_pr_text
  check "a head the remote does not hold exits 2" "$(is "$status" 2)"
  check "says UNKNOWN, naming the head" \
    "$(contains "$out" "^::error::UNKNOWN: git could not read #7's head 0000000000000000000000000000000000000001 (")"
  check "prints no receipt for a missing head" "$(is "$(receipts "$out")" 0)"

  echo "case: a head in neither the target branch nor the pull request's ref is fetched by its id"
  # A push after the event moves refs/pull/7/head to a commit that does not hold the event's head,
  # which the remote still holds (here under refs/keep/event-head). The clone is partial, so a read
  # that met the missing head would fetch it by itself, with every tree of its history, and the
  # script's fetch by id would never run. GIT_TRACE writes each git command and fetch to a file.
  clean_pr
  pr_git_commit "$co_authored"
  pr_push
  event_head=$(pr_git rev-parse HEAD)
  pr_git push -q --force "$pr_remote" HEAD:refs/keep/event-head
  pr_git commit -q --amend --allow-empty -m "fix: a later push"
  pr_git push -q --force "$pr_remote" HEAD:refs/pull/7/head
  : > "$work/git-trace"
  GIT_TRACE="$work/git-trace" run_pr_text
  trace=$(< "$work/git-trace")
  check "the event's head, past its pull request's ref, is read: a commit naming the company fails" \
    "$(is "$status" 1)"
  check "names its line" "$(contains "$out" 'commits:4: names the company')"
  check "the trace holds the script's clone, so it saw the run" \
    "$(contains "$trace" 'built-in: git clone -q --bare --filter=tree:0 ')"
  check "git fetched no missing object by itself" "$(is "$(contains "$trace" 'fetch.*--stdin')" false)"
  check "the script fetched the event's head by its id, with no tree" \
    "$(contains "$trace" "built-in: git fetch -q --filter=tree:0 --no-tags origin $event_head\$")"
  check "its receipt names the event's head" "$(receipt_is "$out" 2026-12-18T09:30:00Z)"

  echo "case: the event head is already in the target branch"
  clean_pr
  pr_start
  pr_push
  check "the origin's target and pull request refs point to the same commit" \
    "$(is "$(pr_git -C "$pr_remote" rev-parse refs/heads/main)" "$(pr_git -C "$pr_remote" rev-parse refs/pull/7/head)")"
  run_pr_text
  check "a complete empty range passes and produces a receipt" \
    "$(is "$status:$(receipt_is "$out" 2026-12-18T09:30:00Z)" 0:true)"
}

targets() {
  short_git "$work/short-git"
  echo "case: a pull request into a branch other than main only scans its own commit messages"
  clean_pr
  pr_start
  pr_git branch prototype HEAD
  same_message="fix: refer to $planted"
  pr_git_commit "$same_message"
  pr_many 100 "fix: keep a published change"
  pr_git_commit "fix: keep the order"
  pr_git branch -f main HEAD
  pr_git checkout -q prototype
  pr_git_commit "fix: refer to $planted_dotted"
  pr_git checkout -q pr
  pr_git merge -q --no-ff prototype -m "Merge the prototype"
  pr_push prototype
  run_pr_text
  check "a name in an ancestor of main does not fail the text scan" "$(is "$status" 0)"
  check "the complete scan produces a receipt" "$(is "$(receipts "$out")" 1)"
  check "reads the text in one GraphQL call" "$(is "$(grep -c '^graphql PrText ' "$work/calls")" 1)"

  pr_git checkout -q -B pr prototype
  pr_git_commit "$same_message"
  early_commit=$(pr_git rev-parse HEAD)
  pr_git merge -q --no-ff main -m "Merge the changes for $company_proper"
  pr_git_commit "fix: document $planted_dotted"
  check "the third commit has the same tree as main and a different message" \
    "$(is "$(pr_git rev-parse 'HEAD^{tree}'):$(pr_git show -s --format=%B HEAD)" \
      "$(pr_git rev-parse 'main^{tree}'):fix: document $planted_dotted")"
  check "the early commit precedes the merge of main" \
    "$(is "$(pr_git rev-parse 'HEAD~1^1'):$(pr_git rev-parse 'HEAD~1^2')" "$early_commit:$(pr_git rev-parse main)")"
  pr_git_commit "fix: keep the final change"
  pr_push prototype
  run_pr_text
  check "the new messages fail" "$(is "$status" 1)"
  check "names the new commit before the incoming main commits" "$(contains "$out" '::commits:1:.*PRIVATE_NAME_TERMS')"
  check "names the message of the merge commit" "$(contains "$out" '::commits:2: names the company')"
  check "names the different message on the same tree" "$(contains "$out" '::commits:3:.*PRIVATE_NAME_TERMS')"
  check "only the three new messages are reported" "$(contains "$out" '^check-private-names: 3 finding(s)')"
  check "the report keeps the terms masked" "$(is "$(names_planted "$out")" false)"
  PATH="$work/short-git:$PATH" run_pr_text
  check "a git log that exits 0 with one record of four exits 2" "$(is "$status" 2)"
  check "says UNKNOWN, naming both counts for another target" \
    "$(contains "$out" 'whole (git lists 4 commits and 1 of its records parse)')"
  check "prints no receipt for a short read into another target" "$(is "$(receipts "$out")" 0)"

  echo "case: a successful Git transport reports only shallow history"
  mkdir -p "$work/shallow-git"
  {
    printf '#!/usr/bin/env bash\nREAL_GIT=%q\n' "$(command -v git)"
    cat <<'GIT'
if [[ $1 = clone ]]; then
  exec "$REAL_GIT" clone --depth=1 "${@:2}"
fi
if [[ $1 = -C && $3 = fetch ]]; then
  "$REAL_GIT" -C "$2" fetch --depth=1 "${@:4}" || exit $?
  if [[ ${@: -1} = +refs/pull/7/head:refs/pull/7/head ]]; then
    shallow=$("$REAL_GIT" -C "$2" rev-parse --is-shallow-repository) || exit $?
    if [ -s "$2/shallow" ]; then printf '%s\n' "$shallow" > "$PR_TEXT_TEST_DIR/shallow-effect"; fi
  fi
  exit 0
fi
exec "$REAL_GIT" "$@"
GIT
  } > "$work/shallow-git/git"
  chmod +x "$work/shallow-git/git"
  check "the full range outside both branches contains four commits" \
    "$(is "$(pr_git rev-list --count prototype..HEAD ^main)" 4)"
  : > "$work/shallow-effect"
  PATH="$work/shallow-git:$PATH" run_pr_text
  check "the other target's clone is shallow after the pull request fetch" "$(is "$(< "$work/shallow-effect")" true)"
  check "a shallow graph refuses the scan" "$(is "$status" 2)"
  check "reports that the Git history was shallow" "$(contains "$out" "$shallow_refusal")"
  check "a shallow scan produces no receipt" "$(is "$(receipts "$out")" 0)"

  failing_git "$work/git-fetch-main-fails" fetch refs/heads/main:refs/remotes/origin/main
  PATH="$work/git-fetch-main-fails:$PATH" run_pr_text
  check "an unreadable main history refuses the scan" "$(is "$status" 2)"
  check "reports that main could not be fetched" "$(contains "$out" "^::error::UNKNOWN: git could not read main's history (")"
  check "an incomplete scan produces no receipt" "$(is "$(receipts "$out")" 0)"

  clean_pr
  pr_start
  pr_git_commit "fix: refer to $planted"
  pr_git_commit "fix: update the notes"
  pr_push
  check "the default-target range holds two commits, so one level of depth cuts it" \
    "$(is "$(pr_git rev-list --count main..HEAD)" 2)"
  : > "$work/shallow-effect"
  PATH="$work/shallow-git:$PATH" run_pr_text
  check "the default target's clone is shallow after the pull request fetch" "$(is "$(< "$work/shallow-effect")" true)"
  check "a shallow default-target graph refuses the scan" "$(is "$status" 2)"
  check "reports that the default-target history was shallow" "$(contains "$out" "$shallow_refusal")"
  check "a shallow default-target scan produces no receipt" "$(is "$(receipts "$out")" 0)"

  echo "case: a repository's default branch is trunk and main holds a new message for this pull request"
  clean_pr
  pr_start
  pr_git branch trunk HEAD
  pr_git_commit "fix: add a note about $planted_owner"
  pr_git branch -f main HEAD
  pr_git merge -q --no-ff prototype -m "Merge the prototype"
  pr_push prototype
  pr_git push -q "$pr_remote" trunk
  pr_git -C "$pr_remote" symbolic-ref HEAD refs/heads/trunk
  jq '.repository.default_branch = "trunk"' "$work/event.json" > "$work/event.next"
  mv "$work/event.next" "$work/event.json"
  run_pr_text
  check "a term on the non-default main branch still fails" "$(is "$status" 1)"
  check "only the message outside the target and trunk is reported" \
    "$(contains "$out" '::commits:1:.*PRIVATE_NAME_TERMS')"
  check "the message inherited from trunk is excluded" \
    "$(contains "$out" '^check-private-names: 1 finding(s)')"

  jq 'del(.repository.default_branch)' "$work/event.json" > "$work/event.next"
  mv "$work/event.next" "$work/event.json"
  run_pr_text
  check "a missing default branch refuses the scan" "$(is "$status" 2)"
  check "an unreadable default branch produces no receipt" "$(is "$(receipts "$out")" 0)"
  pr_git -C "$pr_remote" symbolic-ref HEAD refs/heads/main

  echo "case: the event head and the target branch have no merge base"
  clean_pr
  pr_start
  orphan_head=$(printf 'fix: publish an unrelated tree\n' | pr_git commit-tree 'HEAD^{tree}')
  pr_git reset -q --hard "$orphan_head"
  pr_push prototype
  check "the target and main share a merge base while the event head shares none with the target" \
    "$(is "$(merge_base_status prototype main):$(merge_base_status HEAD prototype)" 0:1)"
  run_pr_text
  check "an unrelated event head refuses the scan" "$(is "$status" 2)"
  check "names the event head and target pair" "$(contains "$out" "$head_target_base")"
  check "an unrelated history produces no receipt" "$(is "$(receipts "$out")" 0)"

  pr_push
  check "the default-target event head shares no merge base with main" "$(is "$(merge_base_status HEAD main)" 1)"
  run_pr_text
  check "an unrelated event head into main refuses the scan" "$(is "$status" 2)"
  check "names the event head and main pair" "$(contains "$out" "$head_target_base")"
  check "an unrelated head into main produces no receipt" "$(is "$(receipts "$out")" 0)"
}

roots() {
  echo "case: the event head merges a history with a second root"
  clean_pr
  pr_start
  related_base=$(pr_git rev-parse HEAD)
  pr_git branch -f prototype "$related_base"
  second_root=$(printf 'fix: start a second history\n' | pr_git commit-tree 'HEAD^{tree}')
  pr_git merge -q --no-ff --allow-unrelated-histories "$second_root" -m "Merge imported history"
  check "the head has two roots while main has one" \
    "$(is "$(pr_git rev-list --max-parents=0 --count HEAD):$(pr_git rev-list --max-parents=0 --count main)" 2:1)"
  pr_push prototype
  run_pr_text
  check "a new root at the event head refuses the scan" "$(is "$status" 2)"
  check "names the extra root" "$(contains "$out" "$root_refusal")"
  check "the extra root produces no receipt" "$(is "$(receipts "$out")" 0)"

  pr_push
  run_pr_text
  check "a new root at a default-target head refuses the scan" "$(is "$status" 2)"
  check "names the root outside main" "$(contains "$out" "$root_refusal")"
  check "the default-target extra root produces no receipt" "$(is "$(receipts "$out")" 0)"

  pr_git branch -f prototype HEAD
  pr_git checkout -q -B pr "$related_base"
  pr_git_commit "fix: edit the notes after the import"
  check "only the target has the second root" \
    "$(is "$(pr_git rev-list --max-parents=0 --count HEAD):$(pr_git rev-list --max-parents=0 --count prototype)" 1:2)"
  pr_push prototype
  run_pr_text
  check "a new root already in the target also refuses the scan" "$(is "$status" 2)"
  check "names the extra root in the history being excluded" "$(contains "$out" "$root_refusal")"
  check "the extra root in the target produces no receipt" "$(is "$(receipts "$out")" 0)"

  echo "case: a three-parent merge adds an outside root for either target branch"
  clean_pr
  pr_start
  pr_git branch -f prototype HEAD
  pr_git_commit 'fix: update the notes'
  first_parent=$(pr_git rev-parse HEAD)
  pr_git_commit 'fix: correct the heading'
  second_parent=$(pr_git rev-parse HEAD)
  extra_root=$(printf 'fix: initialize imported notes\n' | pr_git commit-tree 'HEAD^{tree}')
  merge_head=$(printf 'Merge the notes\n' | pr_git commit-tree 'HEAD^{tree}' \
    -p "$first_parent" -p "$second_parent" -p "$extra_root")
  pr_git reset -q --hard "$merge_head"
  check "the head has three parents" "$(is "$(pr_git rev-list --parents -n 1 HEAD | wc -w)" 4)"
  check "the default-target range holds all four commits" "$(is "$(pr_git rev-list --count main..HEAD)" 4)"
  check "the default-target head holds exactly one root outside main" \
    "$(is "$(pr_git rev-list --max-parents=0 HEAD ^main --)" "$extra_root")"
  check "the default-target head and main share a merge base" "$(is "$(merge_base_status HEAD main)" 0)"
  pr_push
  run_pr_text
  check "a three-parent merge into main with an outside root refuses the scan" "$(is "$status" 2)"
  check "names the root outside main for the three-parent merge" "$(contains "$out" "$root_refusal")"
  check "the three-parent merge into main produces no receipt" "$(is "$(receipts "$out")" 0)"

  check "the range outside both branches holds all four commits" \
    "$(is "$(pr_git rev-list --count prototype..HEAD ^main)" 4)"
  check "the head holds exactly one root outside both branches" \
    "$(is "$(pr_git rev-list --max-parents=0 HEAD ^prototype ^main --)" "$extra_root")"
  check "the head, the target and main share merge bases" \
    "$(is "$(merge_base_status HEAD prototype):$(merge_base_status main prototype)" 0:0)"
  pr_push prototype
  run_pr_text
  check "a three-parent merge into another branch with an outside root refuses the scan" "$(is "$status" 2)"
  check "names the root outside both branches for the three-parent merge" "$(contains "$out" "$root_refusal")"
  check "the three-parent merge into another branch produces no receipt" "$(is "$(receipts "$out")" 0)"

  echo "case: the default branch is force-pushed to an unrelated history"
  clean_pr
  pr_git branch -f prototype "$related_base"
  pr_git checkout -q -B pr prototype
  pr_git_commit "fix: update the notes"
  pr_git branch -f main "$second_root"
  pr_push prototype
  check "the event head and the target share a merge base while main shares none with the target" \
    "$(is "$(merge_base_status HEAD prototype):$(merge_base_status main prototype)" 0:1)"
  run_pr_text
  check "a disconnected default branch refuses the scan" "$(is "$status" 2)"
  check "names the default branch and target pair" "$(contains "$out" "$default_target_base")"
  check "a disconnected default branch produces no receipt" "$(is "$(receipts "$out")" 0)"

  echo "case: the scanner's clone contains a graft or a packed replacement ref"
  mkdir -p "$work/override-git"
  {
    printf '#!/usr/bin/env bash\nREAL_GIT=%q\n' "$(command -v git)"
    cat <<'GIT'
printf '%s\n' "${GIT_NO_REPLACE_OBJECTS:-off}" >> "$PR_TEXT_TEST_DIR/replace-env"
if [[ $1 != -C || $3 != fetch || ${@: -1} != +refs/pull/7/head:refs/pull/7/head ]]; then
  exec "$REAL_GIT" "$@"
fi
"$REAL_GIT" "$@" || exit $?
clone=$2
tip=$("$REAL_GIT" -C "$clone" rev-parse refs/pull/7/head) || exit $?
base=$("$REAL_GIT" -C "$clone" rev-parse "refs/heads/$HISTORY_OVERRIDE_TARGET") || exit $?
count() {
  env -u GIT_NO_REPLACE_OBJECTS "$REAL_GIT" -c advice.graftFileDeprecated=false \
    -C "$clone" rev-list --count "$base..$tip"
}
before=$(count) || exit $?
case "$HISTORY_OVERRIDE" in
  graft)
    mkdir -p "$clone/info" && printf '%s %s\n' "$tip" "$base" > "$clone/info/grafts" ;;
  replace)
    "$REAL_GIT" -C "$clone" replace --graft "$tip" "$base" &&
      "$REAL_GIT" -C "$clone" pack-refs --all &&
      grep -qE "^[0-9a-f]+ refs/replace/$tip\$" "$clone/packed-refs" &&
      [ ! -e "$clone/refs/replace/$tip" ] ;;
esac || exit $?
after=$(count) || exit $?
printf '%s %s %s\n' "$HISTORY_OVERRIDE" "$before" "$after" >> "$PR_TEXT_TEST_DIR/override-effect"
GIT
  } > "$work/override-git/git"
  chmod +x "$work/override-git/git"

  run_override() {
    GIT_NO_REPLACE_OBJECTS=0 HISTORY_OVERRIDE=$1 HISTORY_OVERRIDE_TARGET=$2 \
      PATH="$work/override-git:$PATH" run_pr_text
  }

  clean_pr
  pr_git branch -f main prototype
  pr_start
  pr_git_commit "fix: refer to $planted"
  pr_git_commit "fix: update the notes"
  pr_push prototype
  run_pr_text
  check "the unchanged history reports the planted message" \
    "$(is "$status:$(receipts "$out"):$(contains "$out" '::commits:1:.*PRIVATE_NAME_TERMS')" 1:1:true)"

  : > "$work/override-effect"
  : > "$work/replace-env"
  run_override graft prototype
  check "a graft refuses the scan" "$(is "$status" 2)"
  check "mentions the graft file" "$(contains "$out" '^::error::UNKNOWN: .*info/grafts')"
  check "a graft produces no receipt" "$(is "$(receipts "$out")" 0)"

  run_override replace prototype
  check "a packed replacement ref refuses the scan" "$(is "$status" 2)"
  check "mentions the replacement refs" "$(contains "$out" '^::error::UNKNOWN: .*refs/replace')"
  check "a replacement ref produces no receipt" "$(is "$(receipts "$out")" 0)"
  check "a graft and a packed-only replacement ref each hid the planted commit in the scanner's clone" \
    "$(is "$(< "$work/override-effect")" $'graft 2 1\nreplace 2 1')"
  check "scanner Git calls before refusal disable replacement objects" "$(is "$(sort -u "$work/replace-env")" 1)"

  pr_push
  run_pr_text
  check "the unchanged default-target history reports the planted message" \
    "$(is "$status:$(receipts "$out"):$(contains "$out" '::commits:1:.*PRIVATE_NAME_TERMS')" 1:1:true)"

  : > "$work/override-effect"
  : > "$work/replace-env"
  run_override graft main
  check "a graft in a default-target clone refuses the scan" "$(is "$status" 2)"
  check "mentions the graft file for a default target" "$(contains "$out" '^::error::UNKNOWN: .*info/grafts')"
  check "a default-target graft produces no receipt" "$(is "$(receipts "$out")" 0)"

  run_override replace main
  check "a packed replacement ref in a default-target clone refuses the scan" "$(is "$status" 2)"
  check "mentions the replacement refs for a default target" "$(contains "$out" '^::error::UNKNOWN: .*refs/replace')"
  check "a default-target replacement ref produces no receipt" "$(is "$(receipts "$out")" 0)"
  check "a graft and a packed-only replacement ref each hid the planted commit for the default target" \
    "$(is "$(< "$work/override-effect")" $'graft 2 1\nreplace 2 1')"
  check "default-target scanner Git calls disable replacement objects" "$(is "$(sort -u "$work/replace-env")" 1)"

  echo "case: both roots are already in the default branch"
  clean_pr
  pr_start
  pr_git merge -q --no-ff --allow-unrelated-histories "$second_root" -m "Merge imported history"
  pr_git branch -f main HEAD
  pr_git_commit "fix: update the notes"
  pr_push
  check "main holds two roots and the head adds none" \
    "$(is "$(pr_git rev-list --max-parents=0 --count main):$(pr_git rev-list --max-parents=0 --count HEAD ^main)" 2:0)"
  run_pr_text
  check "a pull request into main whose roots main holds passes" "$(is "$status:$(receipts "$out")" 0:1)"
  pr_git branch -f prototype main
  pr_git checkout -q -B pr prototype
  pr_git_commit "fix: keep the imported notes"
  pr_push prototype
  run_pr_text
  check "a pull request into another branch whose roots main holds passes" "$(is "$status:$(receipts "$out")" 0:1)"

  echo "case: an edit retargets the pull request"
  clean_pr
  pr_start
  pr_git_commit "fix: refer to $planted"
  pr_git branch -f prototype HEAD
  pr_git_commit "fix: keep the order"
  pr_push prototype
  run_pr_text
  check "before the retarget, a commit only the target holds is excluded" "$(is "$status:$(receipts "$out")" 0:1)"

  jq '.action = "edited" | .changes = {base: {ref: {from: "prototype"}}}' "$work/event.json" > "$work/event.next"
  mv "$work/event.next" "$work/event.json"
  jq '.base.ref = "main" | .updated_at = "2026-12-18T11:00:00Z"' "$work/pull" > "$work/pull.next"
  mv "$work/pull.next" "$work/pull"
  run_pr_text
  check "after a retarget into main, that commit fails although the event still names the old target" "$(is "$status" 1)"
  check "names the commit the old target held" "$(contains "$out" '::commits:1:.*PRIVATE_NAME_TERMS')"
  check "the retargeted run's receipt names the event's head and the live updated_at" \
    "$(receipt_is "$out" 2026-12-18T11:00:00Z)"

  jq '.pull_request.base.ref = "main" | .changes.base.ref.from = "main"' "$work/event.json" > "$work/event.next"
  mv "$work/event.next" "$work/event.json"
  jq '.base.ref = "prototype"' "$work/pull" > "$work/pull.next"
  mv "$work/pull.next" "$work/pull"
  run_pr_text
  check "a retarget back passes although the event names main" "$(is "$status:$(receipts "$out")" 0:1)"

  echo "case: the remote no longer holds the target branch GitHub names"
  pr_git -C "$pr_remote" update-ref -d refs/heads/prototype
  run_pr_text
  check "a target branch the remote no longer holds exits 2" "$(is "$status" 2)"
  check "says UNKNOWN, naming the target branch" "$(contains "$out" "^::error::UNKNOWN: git could not read prototype's history (")"
  check "prints no receipt for a missing target" "$(is "$(receipts "$out")" 0)"
}

settings() {
  echo "case: inherited Git settings cannot change the history the scanner reads"
  clean_pr
  pr_start
  shared_tip=$(pr_git rev-parse main)
  pr_git_commit "fix: refer to $planted"
  marked_tip=$(pr_git rev-parse HEAD)
  pr_git branch -f prototype "$shared_tip"
  pr_git checkout -q main
  pr_git_commit "fix: update the index"
  main_tip=$(pr_git rev-parse HEAD)
  pr_git checkout -q pr
  pr_push
  printf '%s %s\n' "$main_tip" "$marked_tip" > "$work/external-graft"
  printf '%s\n' "$marked_tip" > "$work/external-shallow"
  pr_git clone -q --bare "$pr_remote" "$work/redirect.git"
  pr_git -C "$work/redirect.git" update-ref refs/heads/main "$marked_tip"
  pr_git -C "$work/redirect.git" config --file "$work/redirect.conf" \
    "url.file://$work/redirect.git.insteadOf" "file://$pr_remote"
  pr_git clone -q --bare "$pr_remote" "$work/foreign.git"
  outside_object=$(printf 'outside the clone\n' | pr_git -C "$work/foreign.git" hash-object -w --stdin)
  printf '%s\n' "$outside_object" > "$work/outside-object"
  mkdir -p "$work/ambient-template/info" "$work/check-history"
  cp "$work/external-graft" "$work/ambient-template/info/grafts"

  {
    printf '#!/usr/bin/env bash\nREAL_GIT=%q\n' "$(command -v git)"
    cat <<'GIT'
set -euo pipefail
dir=$PR_TEXT_TEST_DIR
input=$(< "$dir/history-input")
name=${input%%=*}
sentinel=$(< "$dir/history-sentinel")
if [[ ${!name-} == "${input#*=}" || -v $sentinel || ${GIT_TRACE:-} != "$dir/history-trace" ]]; then
  echo inherited
else
  echo isolated
fi >> "$dir/history-settings"

clone=
case "${HISTORY_ALTERNATE_STAGE:-}:$1" in
  clone:clone) clone=${@: -1} ;;
  pull:-C)
    if [[ $3 == fetch && ${@: -1} == +refs/pull/7/head:refs/pull/7/head ]]; then clone=$2; fi ;;
  default:-C)
    if [[ $3 == fetch && ${@: -1} == refs/heads/main:refs/remotes/origin/main ]]; then clone=$2; fi ;;
esac
if [ -n "$clone" ]; then
  "$REAL_GIT" "$@"
  case "$HISTORY_ALTERNATE" in
    alternates)
      object=$(< "$dir/outside-object")
      if GIT_NO_LAZY_FETCH=1 "$REAL_GIT" -C "$clone" cat-file -e "$object" 2> /dev/null; then exit 97; fi
      printf '%s\n' "$dir/foreign.git/objects" > "$clone/objects/info/alternates"
      GIT_NO_LAZY_FETCH=1 "$REAL_GIT" -C "$clone" cat-file -e "$object"
      ;;
    http-alternates)
      printf 'file://%s\n' "$dir/foreign.git/objects" > "$clone/objects/info/http-alternates"
      [ -s "$clone/objects/info/http-alternates" ]
      ;;
    dangling)
      path="$clone/objects/info/alternates"
      ln -s "$dir/missing-alternate" "$path"
      [ -L "$path" ] && [ ! -e "$path" ]
      ;;
  esac
  printf '%s:%s\n' "$HISTORY_ALTERNATE_STAGE" "$HISTORY_ALTERNATE" >> "$dir/history-alternate-effect"
elif [[ $1 == -C && $3 == log && $4 == -z ]]; then
  "$REAL_GIT" "$@" > "$dir/history-records"
  cat "$dir/history-records"
elif [[ $1 == -C && $3 == rev-list && $4 == --count ]]; then
  "$REAL_GIT" "$@" > "$dir/history-count"
  cat "$dir/history-count"
else
  exec "$REAL_GIT" "$@"
fi
GIT
  } > "$work/check-history/git"
  chmod +x "$work/check-history/git"
  sentinel="GIT_SENTINEL_${RANDOM}_${RANDOM}"
  printf '%s\n' "$sentinel" > "$work/history-sentinel"

  run_inherited_git() {
    printf '%s\n' "${1:-GIT_GRAFT_FILE=absent}" > "$work/history-input"
    : > "$work/history-settings"
    : > "$work/history-records"
    : > "$work/history-count"
    : > "$work/history-alternate-effect"
    : > "$work/history-trace"
    : > "$work/calls"
    status=0
    out=$(env GITHUB_EVENT_PATH="$work/event.json" GITHUB_REPOSITORY=example/repo \
      GITHUB_SERVER_URL="file://$work/remote" PR_TEXT_TEST_DIR="$work" \
      PATH="$work/check-history:$work/bin:$PATH" GIT_TRACE="$work/history-trace" \
      GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 "$sentinel=planted" "$@" "$pr_text_script" 2>&1) || status=$?
  }

  marked_history() {
    local ids
    ids=$(jq -Rrs 'split("\u0000")[:-1][] | split("\n")[0]' "$work/history-records")
    check "$1 retains the exact marked history and completed verdict" \
      "$(is "$ids:$(< "$work/history-count"):$status:$(receipt "$out"):$(contains "$out" '::commits:1:.*PRIVATE_NAME_TERMS')" \
        "$marked_tip:1:1:$marked_receipt:true")"
    check "$1 clears inherited settings and retains the trace" "$(is "$(sort -u "$work/history-settings")" isolated)"
  }

  run_inherited_git
  marked_receipt=$(receipt "$out")
  check "the unmodified graph produces one exact finding receipt" \
    "$(is "$status:$(receipt_is "$out" 2026-12-18T09:30:00Z)" 1:true)"
  for target in main prototype; do
    pr_push "$target"
    check "the ordinary range for $target holds the event head alone" \
      "$(is "$(pr_git rev-list "$target..$marked_tip" ^main --)" "$marked_tip")"
    check "the external graft hides the event head for $target when allowed" \
      "$(is "$(GIT_GRAFT_FILE="$work/external-graft" pr_git -c advice.graftFileDeprecated=false \
        rev-list --count "$target..$marked_tip" ^main --)" 0)"
    run_inherited_git "GIT_GRAFT_FILE=$work/external-graft"
    marked_history "the external graft for $target"
  done

  pr_push
  for input in \
    "GIT_DIR=$work/foreign.git" \
    "GIT_OBJECT_DIRECTORY=$work/foreign.git/objects" \
    "GIT_ALTERNATE_OBJECT_DIRECTORIES=$work/foreign.git/objects" \
    "GIT_REPLACE_REF_BASE=refs/fixture-replacements/" \
    "GIT_COMMON_DIR=$work/foreign.git" \
    "GIT_SHALLOW_FILE=$work/external-shallow" \
    "GIT_TEMPLATE_DIR=$work/ambient-template" \
    "GIT_CONFIG_PARAMETERS='url.file://$work/redirect.git.insteadOf'='file://$pr_remote'" \
    "GIT_CONFIG_GLOBAL=$work/redirect.conf"; do
    run_inherited_git "$input"
    marked_history "${input%%=*}"
  done
  run_inherited_git GIT_CONFIG_COUNT=1 "GIT_CONFIG_KEY_0=url.file://$work/redirect.git.insteadOf" \
    "GIT_CONFIG_VALUE_0=file://$pr_remote"
  marked_history "the counted Git options"
  run_inherited_git "GIT_CONFIG_SYSTEM=$work/redirect.conf" GIT_CONFIG_NOSYSTEM=0
  marked_history "the inherited Git system file"

  echo "case: alternate stores in the scanner's clone refuse the history"
  for placement in clone:alternates clone:http-alternates pull:alternates pull:http-alternates pull:dangling default:alternates; do
    stage=${placement%:*}
    alternate=${placement#*:}
    if [ "$stage" = default ]; then pr_push prototype; else pr_push; fi
    run_inherited_git "HISTORY_ALTERNATE_STAGE=$stage" "HISTORY_ALTERNATE=$alternate"
    path=${alternate/dangling/alternates}
    check "the real clone holds the $placement fixture" "$(is "$(< "$work/history-alternate-effect")" "$placement")"
    check "$placement gives an unknown verdict and no receipt" \
      "$(is "$status:$(contains "$out" "^::error::UNKNOWN: .*objects/info/$path,"):$(receipts "$out")" 2:true:0)"
  done
}

run_pr_parts 'commits targets roots settings' "$@"
finish_self_log
summary "check-pr-text.sh's history"
