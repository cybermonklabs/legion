#!/usr/bin/env bash
# Tests for cancel-started-act.sh in each of its uses. For ci.yaml's cancel-started job, which
# runs it over the merge-group runs the queue has replaced: what it does with a run list GitHub
# refuses. It reads the list through gh-read.sh's gh_read, so a refusal the next attempt gets past
# leaves it doing its work, and a list refused at every attempt still fails the step. Merge-group
# run 45467602844 went red whole for one HTTP 500 of that list, in job 138706588845. For
# merge-group-removed.yaml, which runs it with REMOVED_REF when the queue deletes a group's branch:
# which runs of that branch it force-cancels, and what a refused read or cancel does.
#
# Each case runs the real scripts with a stand-in `gh` first on PATH. It answers the routes the
# act calls - `runs`, the merge-group run list; `compare`, the comparison of a run's head with
# main's tip; and `cancel`, a force-cancel - and logs every call, so a case counts the attempts the
# ladder made and the cancels the act made. A case says per route how many of its calls are
# refused and with which of gh's own words. The removal act's `git ls-remote` reads a real bare
# repository served through file:// at $GITHUB_SERVER_URL/$GITHUB_REPOSITORY.git, whose refs a
# case sets, through a `git` that logs each call, and a stand-in `sleep` moves those refs at the
# act's pause between its two reads, as a case says. GH_RETRY_SECONDS is 0, so the attempts are
# made without the waits between them, and every case runs under `timeout`, so an act that hung
# would fail its case instead of hanging the job.
#
# Run from anywhere: .github/scripts/cancel-started-act.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# cancel-started-act.sh runs .github/scripts/merge-group-cancels.sh by that path, so each case
# runs the act from the root of the tree the harness is in.
repo_root=$(cd "$script_dir/../.." && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

mkdir "$work/bin"
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
# The stand-in GitHub: it counts each route's calls in <route>.count, refuses the first
# <route>.refuse of them (or every one, where that file holds \`always\`) with the words in
# <route>.words, and answers the rest with <route>.body. At each force-cancel it writes to
# <work>/posts whether the act's log, <work>/out, already holds the line \`cancel <run id>\`.
set -euo pipefail
echo "\$*" >> "$work/calls"
case "\$*" in
  *"--event merge_group"*) route=runs ;;
  *"/compare/"*) route=compare ;;
  *force-cancel*)
    route=cancel
    id=\$*
    id=\${id##*/runs/}
    id=\${id%%/force-cancel*}
    if grep -qx "cancel \$id" "$work/out" 2> /dev/null; then
      echo "\$id logged" >> "$work/posts"
    else
      echo "\$id unlogged" >> "$work/posts"
    fi
    ;;
  *) echo "unexpected gh \$*" >&2; exit 2 ;;
esac
count=\$((\$(cat "$work/\$route.count" 2> /dev/null || echo 0) + 1))
echo "\$count" > "$work/\$route.count"
refuse=\$(cat "$work/\$route.refuse" 2> /dev/null || echo 0)
if [ "\$refuse" = always ] || [ "\$count" -le "\$refuse" ]; then
  cat "$work/\$route.words" >&2
  exit 1
fi
[ ! -e "$work/\$route.body" ] || cat "$work/\$route.body"
GH
chmod +x "$work/bin/gh"

# The repository the removal act reads refs from: a bare repository served through file://, at
# the path GITHUB_SERVER_URL=file://<work>/server and GITHUB_REPOSITORY=o/r name.
real_git=$(command -v git)
server=$work/server
bare=$server/o/r.git
git init -q --bare "$bare"
empty_tree=$(git -C "$bare" mktree < /dev/null)
# commit <message>: a commit of the bare repository, for a ref or a run's head to name.
commit() {
  GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.com GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.com \
    git -C "$bare" commit-tree "$empty_tree" -m "$1"
}
# set_refs <branch> <sha|-> ...: sets each branch of the bare repository to that commit, or
# deletes it for `-`.
set_refs() {
  while [ $# -gt 0 ]; do
    if [ "$2" = - ]; then
      git -C "$bare" update-ref -d "refs/heads/$1" 2> /dev/null || true
    else
      git -C "$bare" update-ref "refs/heads/$1" "$2"
    fi
    shift 2
  done
}
# The stand-in pause: at the removal act's 10-second pause between its two reads it sets the
# bare repository's refs as <work>/pause.refs says, one `<branch> <sha|->` a line, so a case
# can change what the second read sees. It logs every call and sleeps for none.
cat > "$work/bin/sleep" <<SLEEP
#!/usr/bin/env bash
echo "sleep \$*" >> "$work/calls"
if [ "\$*" = 10 ] && [ -e "$work/pause.refs" ]; then
  while read -r branch sha; do
    if [ "\$sha" = - ]; then
      "$real_git" -C "$bare" update-ref -d "refs/heads/\$branch" 2> /dev/null || true
    else
      "$real_git" -C "$bare" update-ref "refs/heads/\$branch" "\$sha"
    fi
  done < "$work/pause.refs"
fi
SLEEP
# The real git, with every call logged beside gh's.
cat > "$work/bin/git" <<GIT
#!/usr/bin/env bash
echo "git \$*" >> "$work/calls"
exec "$real_git" "\$@"
GIT
chmod +x "$work/bin/sleep" "$work/bin/git"

# fresh: a case's stand-in GitHub, with no refusal, no answer and no call behind it, and a bare
# repository with no branch.
fresh() {
  rm -f "$work"/*.count "$work"/*.refuse "$work"/*.words "$work"/*.body "$work/calls" \
    "$work/posts" "$work/out" "$work/pause.refs"
  git -C "$bare" for-each-ref --format='delete %(refname)' refs/heads | git -C "$bare" update-ref --stdin
}
# refuses <route> <how many|always> <gh's words>: how that route is refused.
refuses() { printf '%s\n' "$2" > "$work/$1.refuse"; printf '%s\n' "$3" > "$work/$1.words"; }
# answers <route> <body>: what that route says when it is not refused.
answers() { printf '%s\n' "$2" > "$work/$1.body"; }
# calls <text>: how many gh calls the case made whose words hold that text.
calls() { grep -c -- "$1" "$work/calls" || true; }
# reads <route>: how many calls that route took.
reads() { cat "$work/$1.count" 2> /dev/null || echo 0; }

# What `gh run list` prints for the refusal of run 45467602844, job 138706588845, with this
# repository's name in place of that one's.
runs_500="failed to get runs: HTTP 500 (https://api.github.com/repos/o/r/actions/workflows/397779729/runs?event=merge_group&exclude_pull_requests=true&per_page=100)"

# The merge-group run list ci.yaml's cancel-started job reads: the asking run, and the group of
# the same pull request the queue replaced with it, whose branches carry the real shapes
# (`gh-readonly-queue/main/pr-<n>-<parent sha>`).
main_tip=04cec161128c5a1cdada47ba40626f02b1fdbe38
main_older=7f3b9c2d5e8a1b4c6d9e0f2a3b5c7d8e9f0a1b2c
queue_branch=gh-readonly-queue/main/pr-5331-$main_tip
asking_run=45467602844
replaced_run=45467300100
merge_group_runs=$(jq -nc --arg newer "$queue_branch" --arg older "gh-readonly-queue/main/pr-5331-$main_older" \
  --argjson asking "$asking_run" --argjson replaced "$replaced_run" \
  '[{databaseId: $replaced, headBranch: $older, status: "in_progress", createdAt: "2026-11-24T18:50:00Z"},
    {databaseId: $asking, headBranch: $newer, status: "in_progress", createdAt: "2026-11-24T19:05:00Z"}]')

# run_started: the act, its stdout and stderr together in `out` (the job log holds both) and its
# exit status in `status`.
run_started() {
  set +e
  out=$(cd "$repo_root" && PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r \
    GH_RETRY_SECONDS=0 HEAD_BRANCH="$queue_branch" RUN_ID="$asking_run" \
    timeout 60 "$script_dir/cancel-started-act.sh" 2>&1)
  status=$?
  set -e
}

echo "case: the act reads the run list and force-cancels the group the queue replaced"
fresh
answers runs "$merge_group_runs"
run_started
check "the act ends green" "$(is "$status" 0)"
check "it read the list once" "$(is "$(reads runs)" 1)"
check "it force-cancels the replaced group and nothing else" \
  "$(is "$(calls "runs/$replaced_run/force-cancel")" 1)"
check "and only that one run" "$(is "$(calls force-cancel)" 1)"

echo "case: a 500 the next attempt of the ladder gets past leaves the act doing its work"
fresh
answers runs "$merge_group_runs"
refuses runs 1 "$runs_500"
run_started
check "the act ends green" "$(is "$status" 0)"
check "it read the list twice" "$(is "$(reads runs)" 2)"
check "and still force-cancels the replaced group" \
  "$(is "$(calls "runs/$replaced_run/force-cancel")" 1)"
check "the log holds gh's own words for the refused attempt" "$(contains "$out" '^failed to get runs: HTTP 500')"

echo "case: a 500 at every attempt still fails the step"
fresh
answers runs "$merge_group_runs"
refuses runs always "$runs_500"
run_started
check "the act fails" "$(is "$(test "$status" -ne 0 && echo failed || echo "$status")" failed)"
check "gh-read.sh made its three attempts" "$(is "$(reads runs)" 3)"
check "it cancels nothing" "$(is "$(calls force-cancel)" 0)"

# The removal act: merge-group-removed.yaml runs it with the deleted branch in REMOVED_REF. The
# branch is pull request 5400's group on main; its runs' heads and main's two tips are commits of
# the bare repository.
removed_ref=gh-readonly-queue/main/pr-5400-$main_tip
main_first=$(commit "main's tip at the first read")
main_second=$(commit "main's tip at the second read")
group_head=$(commit "the removed group's head")
other_head=$(commit "an earlier group's head under the same branch")

# removal_runs <id> <head> <status> [...]: the merge-group runs of the removed branch, as the
# act's `gh run list --branch` gives them.
removal_runs() {
  while [ $# -gt 0 ]; do
    jq -nc --argjson id "$1" --arg branch "$removed_ref" --arg head "$2" --arg status "$3" \
      '{databaseId: $id, headBranch: $branch, headSha: $head, status: $status, createdAt: "2026-11-28T10:00:00Z"}'
    shift 3
  done | jq -sc '.'
}

# run_removed [<NAME=value>...]: the removal act, with those settings over the defaults. Its log,
# stdout and stderr together, goes to <work>/out as it runs, where the stand-in gh reads it at
# each force-cancel; `out` holds it after, and `status` the exit status.
run_removed() {
  set +e
  (cd "$repo_root" && env PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r \
    GITHUB_SERVER_URL="file://$server" GH_RETRY_SECONDS=0 REMOVED_REF="$removed_ref" "$@" \
    timeout 60 "$script_dir/cancel-started-act.sh") > "$work/out" 2>&1
  status=$?
  set -e
  out=$(cat "$work/out")
}
# lines <text>: how many lines of the act's log are exactly that text.
lines() { grep -cx -- "$1" <<<"$out" || true; }

echo "case: removed: one unfinished run, branch gone"
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare diverged
run_removed
check "the act ends green" "$(is "$status" 0)"
check "it force-cancels that run" "$(is "$(calls "runs/45500000100/force-cancel")" 1)"
check "and nothing else" "$(is "$(calls force-cancel)" 1)"

echo "case: removed: each POST is logged as cancel <id>"
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress 45500000200 "$other_head" queued)"
answers compare diverged
run_removed
check "the act ends green" "$(is "$status" 0)"
check "it force-cancels both runs" "$(is "$(calls force-cancel)" 2)"
check "the log holds cancel 45500000100 once" "$(is "$(lines 'cancel 45500000100')" 1)"
check "the log holds cancel 45500000200 once" "$(is "$(lines 'cancel 45500000200')" 1)"
check "each line was in the log before its POST reached GitHub" \
  "$(is "$(sort "$work/posts" 2> /dev/null | tr '\n' ' ')" '45500000100 logged 45500000200 logged ')"

echo "case: removed: compare uses the second read's main tip"
fresh
set_refs main "$main_first"
printf 'main %s\n' "$main_second" > "$work/pause.refs"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare diverged
run_removed
check "the act ends green" "$(is "$status" 0)"
check "it compares the run's head with main's tip at the second read" \
  "$(is "$(calls "compare/$group_head...$main_second")" 1)"
check "and never with the first read's" "$(is "$(calls "compare/$group_head...$main_first")" 0)"

echo "case: removed: no unfinished run"
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" completed)"
run_removed
check "the act ends green" "$(is "$status" 0)"
check "it names the branch" "$(contains "$out" "^no ci.yaml merge-group run of $removed_ref is still going")"
check "it reads no refs" "$(is "$(calls 'git ls-remote')" 0)"
check "and makes no call after the list" "$(is "$(wc -l < "$work/calls" | tr -d ' ')" 1)"

echo "case: removed: refs unread"
fresh
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare diverged
run_removed GITHUB_SERVER_URL="file://$work/nowhere"
check "the act fails" "$(is "$(test "$status" -ne 0 && echo failed || echo "$status")" failed)"
check "it says UNKNOWN: read refused, naming the read and the branch" \
  "$(contains "$out" "^::error::UNKNOWN: read refused: .*refs/heads/$removed_ref")"
check "it read the refs at each of gh-read.sh's three attempts" "$(is "$(calls 'git ls-remote')" 3)"
check "it cancels nothing" "$(is "$(calls force-cancel)" 0)"

echo "case: removed: list refused"
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
refuses runs always "$runs_500"
run_removed
check "the act fails" "$(is "$(test "$status" -ne 0 && echo failed || echo "$status")" failed)"
check "it says UNKNOWN: read refused, naming the list and the branch" \
  "$(contains "$out" "^::error::UNKNOWN: read refused: the list of ci.yaml merge-group runs of $removed_ref")"
check "it reads no refs and cancels nothing" "$(is "$(calls 'git ls-remote')/$(calls force-cancel)" 0/0)"

echo "case: removed: cancel 409"
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare diverged
refuses cancel always "gh: Cannot cancel a workflow run that is completed. (HTTP 409)"
run_removed
check "the act ends green" "$(is "$status" 0)"
check "it warns, naming the run" "$(contains "$out" '^::warning::.*run 45500000100.*409')"

echo "case: removed: cancel 403"
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare diverged
refuses cancel always "gh: Resource not accessible by integration (HTTP 403)"
run_removed
check "the act fails" "$(is "$(test "$status" -ne 0 && echo failed || echo "$status")" failed)"
check "it names the run" "$(contains "$out" '^::error::.*run 45500000100')"

echo "case: removed: merged"
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare ahead
run_removed
check "the act ends green" "$(is "$status" 0)"
check "it cancels nothing" "$(is "$(calls force-cancel)" 0)"
check "it says the group merged" "$(contains "$out" 'the group merged')"

echo "case: removed: second read sees the branch back"
fresh
set_refs main "$main_first"
printf '%s %s\n' "$removed_ref" "$group_head" > "$work/pause.refs"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare diverged
run_removed
check "the act ends green" "$(is "$status" 0)"
check "it cancels nothing" "$(is "$(calls force-cancel)" 0)"

echo "case: removed: DRY_RUN"
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare diverged
run_removed DRY_RUN=1
check "the act ends green" "$(is "$status" 0)"
check "it says what it would cancel" "$(is "$(lines 'would cancel 45500000100')" 1)"
check "it logs no cancel line" "$(is "$(lines 'cancel 45500000100')" 0)"
check "no POST reaches GitHub" "$(is "$(calls force-cancel)" 0)"

summary "cancel-started-act.sh's read of the run list and its removal act"
