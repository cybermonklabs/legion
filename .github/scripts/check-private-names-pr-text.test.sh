#!/usr/bin/env bash
# Tests for check-pr-text.sh, part one of three: which text of a pull request it reads (its title,
# body, branch name and commits, its text as it is now after an edit, the commits of the event's
# head), its receipt, Git reads for short comparisons and other target branches, incomplete
# histories, issue comments, reviews, review comments and bare internal hosts. The other
# parts are check-private-names-pr-lists.test.sh and check-private-names-pr-reads.test.sh; the
# fixtures, the name pieces and the stand-in GitHub API are check-private-names-test-lib.sh's.
#
# Every case names itself by an index or a neutral label, never the assembled form, since
# `check`'s PASS/FAIL line is this script's own stdout — the CI log; the last case runs the guard
# over that captured log.
#
# Run from anywhere: .github/scripts/check-private-names-pr-text.test.sh
# CI runs it as the Bazel test //:check_private_names_pr_text_test.
set -euo pipefail
shopt -s inherit_errexit
# No tracing: a traced run would print the placeholder terms the library sets.
set +x

# shellcheck source=.github/scripts/check-private-names-test-lib.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-private-names-test-lib.sh"

echo "case: a pull request's title, body, branch name and commits, which reach main and its release notes"
run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
check "a clean title, body and commits pass" "$(is "$status" 0)"
check "reads it all in one GraphQL call" "$(is "$(< "$work/calls")" "$(grep '^graphql PrText ' "$work/calls")")"
check "and that is the only call" "$(is "$(wc -l < "$work/calls")" 1)"

run_pr_text "fix(dispatch): keep the inbox order ($key-7)" "Refs LEGION-7" "fix: keep the order"
check "a title naming a deployment issue key fails" "$(is "$status" 1)"
check "names the title" "$(contains "$out" 'title:1: names the private deployment repository')"
check "does not print the key" "$(is "$(contains "$out" "$key")" false)"

run_pr_text "Keep the inbox order" "Refs LEGION-7" "fix: keep the order"
check "a title that is no conventional commit subject fails" "$(is "$status" 1)"
check "says the title must be one" \
  "$(contains "$out" '^::error::PR title must be a conventional commit subject (type(scope): summary)')"
check "does not print the title" "$(is "$(contains "$out" 'Keep the inbox order')" false)"

run_pr_text "feat!: keep the inbox order" "Refs LEGION-7" "fix: keep the order"
check "a breaking change with no scope passes" "$(is "$status" 0)"

for marker in '[skip ci]' '[CI Skip]' '[no ci]' '[skip actions]' '[actions skip]'; do
  run_pr_text "fix(dispatch): keep the inbox order $marker" "Refs LEGION-7" "fix: keep the order"
  check "a title holding $marker fails" "$(is "$status" 1)"
  check "  and says GitHub starts no push run of it" \
    "$(contains "$out" '^::error::PR title holds a CI skip marker')"
done
run_pr_text "fix(dispatch): skip ci in the inbox order" "Refs LEGION-7" "fix: keep the order"
check "a title that names skipping without a marker passes" "$(is "$status" 0)"

echo "case: an edit after the event: the pull request's title and body as they are now are checked"
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
jq --arg key "$key" '.title = "fix(dispatch): keep the inbox order (\($key)-7)"' "$work/pull" > "$work/pull.next"
mv "$work/pull.next" "$work/pull"
run_pr_text
check "a title edited to name a deployment issue key fails although the event's was clean" "$(is "$status" 1)"
check "names the title" "$(contains "$out" 'title:1: names the private deployment repository')"
write_pr_text "Keep the inbox order" "Refs LEGION-7" "fix: keep the order"
jq '.title = "fix(dispatch): keep the inbox order"' "$work/pull" > "$work/pull.next"
mv "$work/pull.next" "$work/pull"
run_pr_text
check "a title edited to a conventional one passes although the event's was not" "$(is "$status" 0)"

run_pr_text "fix(dispatch): keep the inbox order" "$(printf 'Line one.\nAs %s Labs found.\n' "$company_proper")" "fix: keep the order"
check "a body naming the company fails" "$(is "$status" 1)"
check "names the body's line" "$(contains "$out" 'body:2: names the company')"

run_pr_text "fix(dispatch): keep the inbox order" "" "fix: keep the order"
check "an empty body passes" "$(is "$status" 0)"

run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order" "fix/$key-7"
check "a branch naming a deployment issue key fails" "$(is "$status" 1)"
check "names the branch" "$(contains "$out" 'branch:1: names the private deployment repository')"
check "does not print the key" "$(is "$(contains "$out" "$key")" false)"

run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" \
  "$(printf 'fix: keep the order\n\nCo-authored-by: A <a@%s%s.example>\n' "$company" "$labs")"
check "a commit message naming the company fails" "$(is "$status" 1)"
check "names the commit messages' line" "$(contains "$out" 'commits:3: names the company')"

run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order" "fix/keep-the-order" \
  "a@$company$labs.example"
check "a commit's author email naming the company passes, with a clean message" "$(is "$status" 0)"
check "does not print the domain" "$(is "$(contains "$out" "$company$labs")" false)"

run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order" "fix/keep-the-order" \
  "dev@example.com" "a@$company$labs.example"
check "a commit's committer email naming the company passes, with a clean message and author" "$(is "$status" 0)"
check "does not print the domain" "$(is "$(contains "$out" "$company$labs")" false)"

echo "case: each run prints a receipt: its mode, the rules it applied, the pull request, the head and updated_at"
# A later reading tells which edits a run covered from this line alone, by the pull request's
# updatedAt from the answer the run read its text from. The pull request as GitHub has it now
# differs from the event's here, so the receipt is the answer's.
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
jq '.title = "fix(dispatch): keep the edited order" | .body = "Line one.\nRefs LEGION-7\n"
  | .updated_at = "2026-12-18T10:11:12Z"' "$work/pull" > "$work/pull.next"
mv "$work/pull.next" "$work/pull"
run_pr_text
check "passes" "$(is "$status" 0)"
check "prints one receipt: a run with the list, the title rule and rules 1 to 4, #7 at the event's head, the answer's updated_at" \
  "$(receipt_is "$out" with-list '["title","1","2","3","4"]' 2026-12-18T10:11:12Z)"
check "the receipt holds no text of the title or the body" \
  "$(is "$(contains "$(receipt "$out")" 'edited order'):$(contains "$(receipt "$out")" 'Line one')" false:false)"
PRIVATE_NAME_PUBLIC_ONLY=yes run_pr_text
check "a job's PRIVATE_NAME_PUBLIC_ONLY=yes does not turn the list off: its receipt names rules 1 to 4" \
  "$(receipt_is "$out" with-list '["title","1","2","3","4"]' 2026-12-18T10:11:12Z)"
run_pr_text "Keep the inbox order" "Refs LEGION-7" "fix: keep the order"
check "a run whose title fails prints its receipt too" \
  "$(is "$status:$(receipt_is "$out" with-list '["title","1","2","3","4"]' 2026-12-18T09:30:00Z)" 1:true)"

echo "case: the commits of the head the run checks, when a later push lands while it runs"
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
later_commit=$(pr_commit "fix: a later push ($key-7)")
jq -c --argjson later "$later_commit" '. + [$later]' "$work/pr-commits" > "$work/pr-commits.next"
mv "$work/pr-commits.next" "$work/pr-commits"
run_pr_text
check "a pull request whose head moved on mid-run passes" "$(is "$status" 0)"

jq -c --argjson later "$later_commit" '{total_commits: 2, commits: (.commits + [$later])}' \
  "$work/compare" > "$work/compare.next"
mv "$work/compare.next" "$work/compare"
run_pr_text
check "that same commit, on the run's own head, fails" "$(is "$status" 1)"
check "names its line" "$(contains "$out" 'commits:2: names the private deployment repository')"
check "does not print the key" "$(is "$(contains "$out" "$key")" false)"

echo "case: a commit list GitHub cut short, and one spread over pages"
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
jq -c '.total_commits = 300' "$work/compare" > "$work/compare.next"
mv "$work/compare.next" "$work/compare"
run_pr_text
check "a list shorter than its total, which git cannot read either, fails loudly" "$(is "$status" 2)"
check "says git reads it once GitHub's GraphQL comparison came back short" \
  "$(contains "$out" 'listed 1 of its 300 commits, so git reads them instead')"
check "and refuses it as UNKNOWN when git cannot" "$(contains "$out" "^::error::UNKNOWN: git could not read main's history (")"

write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
second_commit=$(pr_commit "$(printf 'fix: keep the order\n\nCo-authored-by: A <a@%s%s.example>\n' "$company" "$labs")")
jq -c '.total_commits = 2' "$work/compare" > "$work/compare.next"
jq -nc --argjson second "$second_commit" '{total_commits: 2, commits: [$second]}' >> "$work/compare.next"
mv "$work/compare.next" "$work/compare"
run_pr_text
check "a commit on the comparison's second page naming the company fails" "$(is "$status" 1)"
check "names its line, counting the first page's commit" "$(contains "$out" 'commits:4: names the company')"
check "counts both pages' commits as the whole list" "$(is "$(contains "$out" 'but listed')" false)"
check "reads the comparison's second page by its cursor" \
  "$(contains "$(< "$work/calls")" '^graphql PrText .*"commitsAfter":"1"')"
check "and from GraphQL alone" "$(is "$(contains "$(< "$work/calls")" '^api ')" false)"

echo "case: a comparison GitHub's GraphQL API lists short of its total is read from git, as past 1000 commits"
# GitHub's GraphQL comparison stops at 1000 commits and says no more follow while its total counts
# them all (pull request 4259 of this repository on 2026-11-22: 1000 listed of its 1872). git, over
# a clone of the base branch and the pull request's head, lists them all, with no REST read.
co_authored=$(printf 'fix: keep the order\n\nCo-authored-by: A <a@%s%s.example>\n' "$company" "$labs")
check "a run of 1000 commits or fewer clones nothing: no remote exists yet for git to read" \
  "$(is "$([ -e "$work/remote" ] && echo yes || echo no)" no)"
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
pr_start
pr_git_commit "fix: keep the order"
pr_git_commit "$co_authored"
pr_push
jq -c '.commits[] | {total_commits: 2, commits: [.]}' "$work/compare" > "$work/compare.next"
mv "$work/compare.next" "$work/compare"
echo 1 > "$work/cut.commits"
run_pr_text
check "a commit past GraphQL's cut naming the company still fails" "$(is "$status" 1)"
check "names its line" "$(contains "$out" 'commits:4: names the company')"
check "says git reads them instead" \
  "$(contains "$out" '^check-pr-text: GitHub.s GraphQL comparison of main with [0-9a-f]\{40\} listed 1 of its 2 commits, so git reads them instead')"
check "and makes no REST call" "$(is "$(grep -c -v '^graphql ' "$work/calls" || true)" 0)"
# GitHub answers a comparison it cannot make with an error, null at its path, on which gh fails: the
# run is refused by name, never passed on no commits.
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
touch "$work/compare-not-found"
run_pr_text
check "a comparison GitHub cannot make is refused" "$(is "$status" 1)"
check "names the read and gh's message" \
  "$(contains "$out" "^::error::GitHub's GraphQL API did not answer the PrText read of #7 (gh: Could not resolve to a commit.)")"
# gh-read.sh reads the rate_limit route after a read that fails with no answer it can read, so the
# row looks for the compare route itself.
check "reads no compare route" "$(is "$(contains "$(< "$work/calls")" '^api repos/example/repo/compare/')" false)"
# A total above 1000 goes to git after the first page: the pages GraphQL would serve after it
# cannot make the list whole.
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
pr_start
pr_many 1000 "fix: keep the order"
pr_git_commit "$co_authored"
pr_push
run_pr_text
check "a 1001st commit naming the company fails" "$(is "$status" 1)"
check "names its line" "$(contains "$out" 'commits:1003: names the company')"
check "reads one page of the comparison, then git, in one call" "$(is "$(grep -c '' "$work/calls") $(grep -c '^graphql PrText ' "$work/calls")" '1 1')"
check "says git lists them all, past the 1000 GitHub's comparison lists" \
  "$(contains "$out" '^check-pr-text: git lists 1001 commits from main to [0-9a-f]\{40\}, past the 1000 that GitHub.s comparison lists; every one is read$')"

echo "case: a commit list git cannot read whole is UNKNOWN, refused, never passed"
mv "$work/remote" "$work/remote.held"
run_pr_text
mv "$work/remote.held" "$work/remote"
check "a base branch git cannot clone exits 2" "$(is "$status" 2)"
check "says UNKNOWN, naming the branch" "$(contains "$out" "^::error::UNKNOWN: git could not read main's history (")"
short_git "$work/short-git"
PATH="$work/short-git:$PATH" run_pr_text
check "a git log that exits 0 with one record of the 1001 exits 2" "$(is "$status" 2)"
check "says UNKNOWN, naming both counts" \
  "$(contains "$out" "UNKNOWN: git could not read the commits from main to [0-9a-f]\{40\} whole (git lists 1001 commits and 1 of its records parse)")"
failing_git "$work/git-log-fails" log -z
# The trace checks below read each record by the time and source line it starts with, which a
# GIT_TRACE_BARE in the harness's environment would drop.
unset GIT_TRACE_BARE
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
for answer in '{"commits": []}' '{"total_commits": "300", "commits": []}' '{"total_commits": 300.5, "commits": []}'; do
  write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
  printf '%s\n' "$answer" > "$work/compare"
  run_pr_text
  check "a comparison of $answer fails" "$(is "$status" 1)"
  check "names the list" \
    "$(contains "$out" "^::error::GitHub's GraphQL API answered no page 1 of the commits from main to event-head-sha")"
  check "and reads no compare route" "$(is "$(contains "$(< "$work/calls")" '^api ')" false)"
done

long_body=$(printf '%.0s–' {1..50000})
run_pr_text "fix(dispatch): keep the inbox order" "$long_body" "fix: keep the order"
check "a body larger than one environment variable may hold is read" "$(is "$status" 0)"

echo "case: a head in neither the base branch nor the pull request's ref is fetched by its id, and git fetches nothing by itself"
# A push after the event moves refs/pull/7/head to a commit that does not hold the event's head,
# which the remote still holds (here under refs/keep/event-head). The clone is partial, so a read
# that met the missing head would fetch it by itself, with every tree of its history, and the
# script's fetch by id would never run. GIT_TRACE writes each git command and fetch to a file.
write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
pr_start
pr_git_commit "fix: keep the order"
pr_git_commit "$co_authored"
pr_push
event_head=$(pr_git rev-parse HEAD)
pr_git push -q --force "$pr_remote" HEAD:refs/keep/event-head
pr_git commit -q --amend --allow-empty -m "fix: a later push"
pr_git push -q --force "$pr_remote" HEAD:refs/pull/7/head
jq -c '.commits[] | {total_commits: 2, commits: [.]}' "$work/compare" > "$work/compare.next"
mv "$work/compare.next" "$work/compare"
echo 1 > "$work/cut.commits"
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
check "the scan reads the published comparison's first page only" \
  "$(is "$(grep -c '^graphql PrText ' "$work/calls")" 1)"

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

echo "case: a successful Git transport reports only shallow history"
mkdir -p "$work/shallow-git"
{
  printf '#!/usr/bin/env bash\nREAL_GIT=%q\n' "$(command -v git)"
  cat <<'GIT'
if [[ $1 = clone ]]; then
  exec "$REAL_GIT" clone --depth=1 "${@:2}"
fi
if [[ $1 = -C && $3 = fetch ]]; then
  exec "$REAL_GIT" -C "$2" fetch --depth=1 "${@:4}"
fi
exec "$REAL_GIT" "$@"
GIT
} > "$work/shallow-git/git"
chmod +x "$work/shallow-git/git"
PATH="$work/shallow-git:$PATH" run_pr_text
check "a shallow graph refuses the scan" "$(is "$status" 2)"
check "reports that the Git history was shallow" "$(contains "$out" '^::error::UNKNOWN: .*shallow')"
check "a shallow scan produces no receipt" "$(is "$(receipts "$out")" 0)"

failing_git "$work/git-fetch-main-fails" fetch refs/heads/main:refs/remotes/origin/main
PATH="$work/git-fetch-main-fails:$PATH" run_pr_text
check "an unreadable main history refuses the scan" "$(is "$status" 2)"
check "reports that main could not be fetched" "$(contains "$out" "^::error::UNKNOWN: git could not read main's history (")"
check "an incomplete scan produces no receipt" "$(is "$(receipts "$out")" 0)"

echo "case: a repository's default branch is trunk and main holds a new message for this pull request"
clean_pr
pr_start
pr_git branch trunk HEAD
pr_git_commit "fix: add a note about $planted_owner"
pr_git branch -f main HEAD
pr_git merge -q --no-ff prototype -m "Merge the prototype"
pr_push prototype
pr_git push -q "$pr_remote" trunk
GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -C "$pr_remote" symbolic-ref HEAD refs/heads/trunk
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

echo "case: the event head and the target branch have no merge base"
clean_pr
pr_start
orphan_head=$(printf 'fix: publish an unrelated tree\n' | pr_git commit-tree 'HEAD^{tree}')
pr_git reset -q --hard "$orphan_head"
pr_push prototype
run_pr_text
check "an unrelated event head refuses the scan" "$(is "$status" 2)"
check "names the missing merge base" "$(contains "$out" '^::error::UNKNOWN: .*merge base')"
check "an unrelated history produces no receipt" "$(is "$(receipts "$out")" 0)"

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
check "names the extra root" "$(contains "$out" '^::error::UNKNOWN: .*root')"
check "the extra root produces no receipt" "$(is "$(receipts "$out")" 0)"

pr_git branch -f prototype HEAD
pr_git checkout -q -B pr "$related_base"
pr_git_commit "fix: edit the notes after the import"
check "only the target has the second root" \
  "$(is "$(pr_git rev-list --max-parents=0 --count HEAD):$(pr_git rev-list --max-parents=0 --count prototype)" 1:2)"
pr_push prototype
run_pr_text
check "a new root already in the target also refuses the scan" "$(is "$status" 2)"
check "names the extra root in the history being excluded" "$(contains "$out" '^::error::UNKNOWN: .*root')"
check "the extra root in the target produces no receipt" "$(is "$(receipts "$out")" 0)"

echo "case: the default branch is force-pushed to an unrelated history"
clean_pr
pr_git branch -f prototype "$related_base"
pr_git checkout -q -B pr prototype
pr_git_commit "fix: update the notes"
pr_git branch -f main "$second_root"
pr_push prototype
run_pr_text
check "a disconnected default branch refuses the scan" "$(is "$status" 2)"
check "names the missing default and target merge base" \
  "$(contains "$out" '^::error::UNKNOWN: .*merge base.*default branch.*target branch')"
check "a disconnected default branch produces no receipt" "$(is "$(receipts "$out")" 0)"

echo "case: the scanner's clone contains a graft or a packed replacement ref"
clean_pr
pr_git branch -f main prototype
pr_start
pr_git_commit "fix: refer to $planted"
pr_git_commit "fix: update the notes"
pr_push prototype
run_pr_text
check "the unchanged history reports the planted message" \
  "$(is "$status:$(receipts "$out"):$(contains "$out" '::commits:1:.*PRIVATE_NAME_TERMS')" 1:1:true)"

mkdir -p "$work/override-git"
{
  printf '#!/usr/bin/env bash\nREAL_GIT=%q\n' "$(command -v git)"
  cat <<'GIT'
printf '%s\n' "${GIT_NO_REPLACE_OBJECTS:-off}" >> "$PR_TEXT_TEST_DIR/replace-env"
if [[ $1 != -C || $3 != fetch || ${@: -1} != refs/heads/main:refs/remotes/origin/main ]]; then
  exec "$REAL_GIT" "$@"
fi
"$REAL_GIT" "$@" || exit $?
tip=$("$REAL_GIT" -C "$2" rev-parse refs/pull/7/head) || exit $?
base=$("$REAL_GIT" -C "$2" rev-parse refs/heads/prototype) || exit $?
case "$HISTORY_OVERRIDE" in
  graft)
    mkdir -p "$2/info" && printf '%s %s\n' "$tip" "$base" > "$2/info/grafts" ;;
  replace)
    "$REAL_GIT" -C "$2" replace --graft "$tip" "$base" && "$REAL_GIT" -C "$2" pack-refs --all ;;
esac
GIT
} > "$work/override-git/git"
chmod +x "$work/override-git/git"

GIT_NO_REPLACE_OBJECTS=0 HISTORY_OVERRIDE=graft PATH="$work/override-git:$PATH" run_pr_text
check "a graft refuses the scan" "$(is "$status" 2)"
check "mentions the graft file" "$(contains "$out" '^::error::UNKNOWN: .*info/grafts')"
check "a graft produces no receipt" "$(is "$(receipts "$out")" 0)"

GIT_NO_REPLACE_OBJECTS=0 HISTORY_OVERRIDE=replace PATH="$work/override-git:$PATH" run_pr_text
check "a packed replacement ref refuses the scan" "$(is "$status" 2)"
check "mentions the replacement refs" "$(contains "$out" '^::error::UNKNOWN: .*refs/replace')"
check "a replacement ref produces no receipt" "$(is "$(receipts "$out")" 0)"
check "scanner Git calls before refusal disable replacement objects" "$(is "$(sort -u "$work/replace-env")" 1)"

echo "case: a pull request's issue comments, reviews and review comments, public on its page"
clean_pr
items 101 "Looks good." 102 "$(printf 'Two lines.\nThe second is clean too.')" > "$work/comments.1"
items 201 "Approved." 202 "" > "$work/reviews.1"
jq -c '.[1].body = null' "$work/reviews.1" > "$work/reviews.next" && mv "$work/reviews.next" "$work/reviews.1"
items 301 "A nit on this line." > "$work/review-comments.1"
run_pr_text
check "a clean set of comments, reviews (one with no body) and review comments passes" "$(is "$status" 0)"
check "reads them in one GraphQL call" "$(is "$(grep -c '^graphql PrText ' "$work/calls")" 1)"
check "asks for the issue comments" "$(contains "$(< "$work/calls")" '^graphql PrText .*"comments":true')"
check "asks for the reviews" "$(contains "$(< "$work/calls")" '^graphql PrText .*"reviews":true')"
check "asks for the review threads, each with its review comments" \
  "$(contains "$(< "$work/calls")" '^graphql PrText .*"threads":true')"
check "makes no REST call" "$(is "$(contains "$(< "$work/calls")" '^api ')" false)"

clean_pr
items 101 "Looks good." 102 "$(printf 'Line one.\nAs %s Labs found.\n' "$company_proper")" > "$work/comments.1"
run_pr_text
check "an issue comment naming the company fails" "$(is "$status" 1)"
check "names the comment by its id and line" "$(contains "$out" 'comment:102:2: names the company')"
check "names no other comment" "$(is "$(contains "$out" 'comment:101')" false)"
check "does not print the name" "$(is "$(contains "$out" "$company_proper")" false)"
check "says how to take a comment down" "$(contains "$out" 'delete each comment')"

clean_pr
items 201 "Approved." 202 "Blocking: see $key-7." > "$work/reviews.1"
run_pr_text
check "a review body naming a deployment issue key fails" "$(is "$status" 1)"
check "names the review by its id and line" "$(contains "$out" 'review:202:1: names the private deployment repository')"
check "does not call it a review comment" "$(is "$(contains "$out" 'review-comment:202')" false)"
check "does not print the key" "$(is "$(contains "$out" "$key")" false)"

clean_pr
items 301 "A nit." 302 "$(printf 'Nit.\n\nSee https://listener.%s.%s/x\n' "$internal" "$private_host_suffix")" > "$work/review-comments.1"
run_pr_text
check "a review comment naming a private host fails" "$(is "$status" 1)"
check "names the review comment by its id and line" "$(contains "$out" 'review-comment:302:3: names a private internal host')"
check "does not print the host" "$(is "$(contains "$out" "$private_host_suffix")" false)"
check "says how to take a review comment down" "$(contains "$out" 'delete each comment and review comment')"

echo "case: a pull request's own text refuses a host that ends in .internal, which the tree passes"
# Each form of the ending in the body, one a line: a port, a path, a blank, a quote, a bracket, a
# sentence's full stop, and the end of the line; and one in the title, a commit message, a comment,
# a review and a review comment.
bare="wobble.$internal"
bare_forms=(
  "Point it at $bare:4000 now."
  "See https://$bare/x for it."
  "Reach $bare over the VPN."
  "The host is \"$bare\" today."
  "(or $bare)"
  "Reach it at $bare. Then go."
  "It answers at $bare"
)
write_pr_text "fix(dispatch): reach $bare:4000" "$(printf '%s\n' "${bare_forms[@]}")" \
  "fix: keep the order at https://$bare/x"
items 801 "Seen at $bare:4000." > "$work/comments.1"
items 802 "Blocking: $bare/x answers." > "$work/reviews.1"
items 803 "Nit: ($bare)" > "$work/review-comments.1"
run_pr_text
check "fails" "$(is "$status" 1)"
for index in "${!bare_forms[@]}"; do
  check "body form $index is named at its line" "$(contains "$out" "body:$((index + 1)): names a private internal host")"
done
check "names the title" "$(contains "$out" 'title:1: names a private internal host')"
check "names the commit message" "$(contains "$out" 'commits:1: names a private internal host')"
check "names the comment" "$(contains "$out" 'comment:801:1: names a private internal host')"
check "names the review" "$(contains "$out" 'review:802:1: names a private internal host')"
check "names the review comment" "$(contains "$out" 'review-comment:803:1: names a private internal host')"
check "counts the twelve" "$(contains "$out" '^check-private-names: 12 finding(s)')"
write_pr_text "fix(dispatch): keep the inbox order" \
  "$(printf 'http://metadata.google.%s/computeMetadata/v1/\nhost.docker.%s:8080\nwobble.%s.%s:4000\nwobble.%sx is one word\n' \
    "$internal" "$internal" "$internal" "$example_host_suffix" "$internal")" "fix: keep the order"
run_pr_text
check "the two well-known names, the example host and a longer word pass" "$(is "$status" 0)"
write_pr_text "fix(dispatch): keep the inbox order" \
  "$(printf 'x-metadata.google.%s/\na.host.docker.%s:8080\n' "$internal" "$internal")" "fix: keep the order"
run_pr_text
check "a longer name that holds one of them fails" "$(is "$status" 1)"
check "names both lines" \
  "$(is "$(contains "$out" 'body:1: names a private')$(contains "$out" 'body:2: names a private')" truetrue)"
dollar='$'
write_pr_text "fix(dispatch): keep the inbox order" \
  "$(printf '%s\n' "${dollar}{GCE_METADATA_HOST:-metadata.google.$internal}" "set nats.${internal}_url first" \
    "import Std.${internal^}.UV.System" "it ends with Std.${internal^}." "see -metadata.google.$internal:80")" \
  "fix: keep the order"
run_pr_text
check "a shell default and a lone hyphen before the metadata server, an identifier and two namespaces pass" \
  "$(is "$status" 0)"
bare_edges=(
  "see _${bare}_ there"
  "see -$bare:80 there"
  "vm-1.c.$bare--then"
  "see Std.${internal^} here"
)
write_pr_text "fix(dispatch): keep the inbox order" "$(printf '%s\n' "${bare_edges[@]}")" "fix: keep the order"
run_pr_text
check "the edge forms fail" "$(is "$status" 1)"
for index in "${!bare_edges[@]}"; do
  check "edge form $index is named at its line" "$(contains "$out" "body:$((index + 1)): names a private internal host")"
done
root=$(fixture bare-host-value)
PRIVATE_NAME_BARE_HOSTS=maybe run_check "$root"
check "a PRIVATE_NAME_BARE_HOSTS that is neither yes nor no exits 2" "$(is "$status" 2)"
check "and says so" "$(contains "$out" '^check-private-names: PRIVATE_NAME_BARE_HOSTS must be yes or no')"

clean_pr
printf 'A NUL here:\0 the %s repository\n' "$repo" > "$work/comment-body"
jq -nc --rawfile body "$work/comment-body" --argjson author "$app" '[{id: 103, body: $body} + $author]' \
  > "$work/comments.1"
run_pr_text
check "a comment holding a NUL byte is still read" "$(is "$status" 1)"
check "names it" "$(contains "$out" 'comment:103:1: names the private deployment repository')"

finish_self_log
summary "check-pr-text.sh's text"
