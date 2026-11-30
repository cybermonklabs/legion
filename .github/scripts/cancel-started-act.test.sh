#!/usr/bin/env bash
# Tests for cancel-started-act.sh in each of its uses. For ci.yaml's cancel-started job, which
# runs it over the merge-group runs the queue has replaced: what it does with a run list GitHub
# refuses. It reads the list through retry_fetch's ladder (.github/scripts/ci-retry.sh), run
# through gh-read.sh's gh_wait_reset, so a refusal the next attempt gets past leaves it doing its
# work, and a list refused at every attempt still fails the step. Merge-group run 45467602844
# went red whole for one HTTP 500 of that list, in job 138706588845. For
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
# act's pause between its two reads, as a case says. That `sleep` sleeps for none, so retry_fetch's
# waits of 10, 20, 40 and 80 s between its attempts, which ci-retry.test.sh measures, cost a case
# nothing; and every case runs under `timeout`, so an act that hung would fail its case instead of
# hanging the job.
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
# The real sleep, for a call of the stand-in below that a case makes slow (<route>.delay).
real_sleep=$(type -P sleep)
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
# The stand-in GitHub: it counts each route's calls in <route>.count, refuses the first
# <route>.refuse of them (or every one, where that file holds \`always\`) with the words in
# <route>.words, and answers the rest with <route>.body, through the call's --jq filter as gh
# does. At each force-cancel it writes to <work>/posts whether the act's log, <work>/out, already
# holds the line \`cancel <run id>\`. As gh 2.106.0 does, it refuses a job log, which holds the
# runner's colour codes, unless the call passes --allow-escape-sequences; and it puts the
# answer's status line and rate-limit headers in front of a \`gh api -i\` answer, with
# <work>/budget (10000 when absent) as X-RateLimit-Remaining and <work>/budget-limit (15000 when
# absent) as X-RateLimit-Limit. A case may give the n-th call of a route words or a body of its
# own, <route>.words.<n> or <route>.body.<n> (n counting that route's calls from 1), which answer
# that call alone in place of <route>.words or <route>.body. gh-read.sh's read of a spent budget,
# \`gh api rate_limit --jq <filter>\`, is the route rate_limit where a case wrote rate_limit.body,
# and a call this stand-in does not know in every other case, which gh-read.sh reads as a route
# that did not answer, so as no budget at 0. A case may make each call of a route take
# <route>.delay seconds of the real sleep, as calls take on a busy runner.
set -euo pipefail
echo "\$*" >> "$work/calls"
body=''
case "\$*" in
  *"--event merge_group"*) route=runs ;;
  *"run list"*) route=cancellers ;;
  *"/compare/"*) route=compare ;;
  *"/actions/runs/"*"/jobs"*)
    route=jobs
    run=\$*
    run=\${run##*/actions/runs/}
    run=\${run%%/jobs*}
    [ ! -e "$work/jobs.\$run.body" ] || body="$work/jobs.\$run.body"
    ;;
  *"/actions/jobs/"*"/logs"*) route=logs ;;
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
  "api rate_limit "*)
    [ -e "$work/rate_limit.body" ] || { echo "unexpected gh \$*" >&2; exit 2; }
    route=rate_limit
    ;;
  *) echo "unexpected gh \$*" >&2; exit 2 ;;
esac
count=\$((\$(cat "$work/\$route.count" 2> /dev/null || echo 0) + 1))
echo "\$count" > "$work/\$route.count"
[ ! -e "$work/\$route.delay" ] || "$real_sleep" "\$(cat "$work/\$route.delay")"
refuse=\$(cat "$work/\$route.refuse" 2> /dev/null || echo 0)
if [ "\$refuse" = always ] || [ "\$count" -le "\$refuse" ]; then
  words="$work/\$route.words"
  [ ! -e "\$words.\$count" ] || words=\$words.\$count
  cat "\$words" >&2
  exit 1
fi
filter='' include='' escapes='' previous=''
for argument in "\$@"; do
  [ "\$previous" != --jq ] || filter=\$argument
  [ "\$argument" != -i ] || include=1
  [ "\$argument" != --allow-escape-sequences ] || escapes=1
  previous=\$argument
done
if [ "\$route" = logs ] && [ -z "\$escapes" ]; then
  echo "the response contains terminal escape sequences; pass --allow-escape-sequences to output it anyway" >&2
  exit 1
fi
# A jobs answer carries GitHub's rate-limit headers; a log answer is the blob store's, which carries
# none, as GitHub's own does after its redirect. Each jobs or log call spends one unit of
# <work>/budget when that file exists.
if [ -n "\$include" ]; then
  printf 'HTTP/2.0 200 OK\r\nContent-Type: application/json; charset=utf-8\r\n'
  [ "\$route" = logs ] ||
    printf 'X-Ratelimit-Limit: %s\r\nX-Ratelimit-Remaining: %s\r\nX-Ratelimit-Reset: 1795946115\r\n' \
      "\$(cat "$work/budget-limit" 2> /dev/null || echo 15000)" "\$(cat "$work/budget" 2> /dev/null || echo 10000)"
  printf '\r\n'
fi
case \$route in
  jobs | logs) [ ! -e "$work/budget" ] || echo \$((\$(cat "$work/budget") - 1)) > "$work/budget" ;;
esac
body=\${body:-$work/\$route.body}
[ ! -e "\$body.\$count" ] || body=\$body.\$count
[ -e "\$body" ] || exit 0
if [ -n "\$filter" ]; then
  jq -r "\$filter" "\$body"
else
  cat "\$body"
fi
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
# set-refs <branch> <sha|-> ...: sets each branch of the bare repository to that commit, or
# deletes it for `-`. The harness's set_refs and the stand-in pause both run it.
cat > "$work/bin/set-refs" <<SETREFS
#!/usr/bin/env bash
while [ \$# -gt 0 ]; do
  if [ "\$2" = - ]; then
    "$real_git" -C "$bare" update-ref -d "refs/heads/\$1" 2> /dev/null || true
  else
    "$real_git" -C "$bare" update-ref "refs/heads/\$1" "\$2"
  fi
  shift 2
done
SETREFS
set_refs() { "$work/bin/set-refs" "$@"; }
# The stand-in pause: at the removal act's 10-second pause between its two reads it sets the
# bare repository's refs as <work>/pause.refs says, one `<branch> <sha|->` a line, so a case
# can change what the second read sees. At any pause, a wait of retry_fetch's included, it makes
# <work>/pause.cancellers.body the canceller list the next read gets, so a case can have a
# canceller run appear while the report waits. It logs every call and sleeps for none,
# retry_fetch's waits between attempts included. retry_fetch's first wait is a `sleep 10` too, so
# a case that writes pause.refs refuses no call before the act's pause.
cat > "$work/bin/sleep" <<SLEEP
#!/usr/bin/env bash
echo "sleep \$*" >> "$work/calls"
if [ "\$*" = 10 ] && [ -e "$work/pause.refs" ]; then
  # One pair a line, split into words on purpose.
  # shellcheck disable=SC2046
  "$work/bin/set-refs" \$(cat "$work/pause.refs")
fi
[ ! -e "$work/pause.cancellers.body" ] || mv "$work/pause.cancellers.body" "$work/cancellers.body"
SLEEP
# The real git, with every call logged beside gh's.
cat > "$work/bin/git" <<GIT
#!/usr/bin/env bash
echo "git \$*" >> "$work/calls"
exec "$real_git" "\$@"
GIT
chmod +x "$work/bin/set-refs" "$work/bin/sleep" "$work/bin/git"
# The stand-in for the runner's per-job process, which gh-read.sh reads the job's start off before
# it waits for a spent budget: bash under the name Runner.Worker.
ln -s "$(type -P bash)" "$work/bin/Runner.Worker"

# fresh: a case's stand-in GitHub, with no refusal, no answer and no call behind it, and a bare
# repository with no branch.
fresh() {
  rm -f "$work"/*.count "$work"/*.refuse "$work"/*.words "$work"/*.body "$work/calls" \
    "$work/posts" "$work/out" "$work/pause.refs" "$work/budget" "$work/budget-limit" \
    "$work"/*.words.* "$work"/*.body.* "$work"/*.delay
  rm -rf "$work/cache"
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
    HEAD_BRANCH="$queue_branch" RUN_ID="$asking_run" \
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
check "retry_fetch made its five attempts" "$(is "$(reads runs)" 5)"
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
    GITHUB_SERVER_URL="file://$server" REMOVED_REF="$removed_ref" "$@" \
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
answers compare '{"status": "diverged"}'
run_removed
# The log of this act, which the report's cases read as a canceller's job log.
cp "$work/out" "$work/act.one-cancel"
check "the act ends green" "$(is "$status" 0)"
check "it force-cancels that run" "$(is "$(calls "runs/45500000100/force-cancel")" 1)"
check "and nothing else" "$(is "$(calls force-cancel)" 1)"
check "it logs cancelled <id> once the force-cancel succeeded" "$(is "$(lines 'cancelled 45500000100')" 1)"

echo "case: removed: each POST is logged as cancel <id>"
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress 45500000200 "$other_head" queued)"
answers compare '{"status": "diverged"}'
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
answers compare '{"status": "diverged"}'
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
cp "$work/out" "$work/act.no-unfinished"
check "the act ends green" "$(is "$status" 0)"
check "it names the branch" "$(contains "$out" "^no ci.yaml merge-group run of $removed_ref is still going")"
check "it reads no refs" "$(is "$(calls 'git ls-remote')" 0)"
check "and makes no call after the list" "$(is "$(wc -l < "$work/calls" | tr -d ' ')" 1)"

echo "case: removed: refs unread"
fresh
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare '{"status": "diverged"}'
run_removed GITHUB_SERVER_URL="file://$work/nowhere"
cp "$work/out" "$work/act.refs-unread"
check "the act fails" "$(is "$(test "$status" -ne 0 && echo failed || echo "$status")" failed)"
check "it says UNKNOWN: read refused, naming the read and the branch" \
  "$(contains "$out" "^::error::UNKNOWN: read refused: .*refs/heads/$removed_ref")"
check "it read the refs at each of retry_fetch's five attempts" "$(is "$(calls 'git ls-remote')" 5)"
check "it cancels nothing" "$(is "$(calls force-cancel)" 0)"

echo "case: removed: a read lists no main"
# A ref read that lists no base branch read nothing a missing branch can be judged by.
fresh
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare '{"status": "diverged"}'
run_removed
cp "$work/out" "$work/act.no-base"
check "the act fails" "$(is "$(test "$status" -ne 0 && echo failed || echo "$status")" failed)"
check "it says UNKNOWN, naming the base branch" \
  "$(contains "$out" '^::error::UNKNOWN: a read of the refs listed no refs/heads/main')"
check "it compares nothing and cancels nothing" "$(is "$(calls /compare/)/$(calls force-cancel)" 0/0)"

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

echo "case: removed: REMOVED_REF not a queue branch"
fresh
run_removed REMOVED_REF=feature/not-a-queue-branch
check "the act fails" "$(is "$(test "$status" -ne 0 && echo failed || echo "$status")" failed)"
check "it names the branch" "$(contains "$out" '^::error::REMOVED_REF is not a gh-readonly-queue/<base>/pr-<n>-<parent sha> branch: feature/not-a-queue-branch$')"
check "it refuses before any call to GitHub or git" "$(is "$(cat "$work/calls" 2> /dev/null | wc -l | tr -d ' ')" 0)"

echo "case: removed: cancel 409"
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare '{"status": "diverged"}'
refuses cancel always "gh: Cannot cancel a workflow run that is completed. (HTTP 409)"
run_removed
check "the act ends green" "$(is "$status" 0)"
check "it warns, naming the run" "$(contains "$out" '^::warning::.*run 45500000100.*409')"
check "it logs no cancelled line for a run it did not cancel" "$(is "$(lines 'cancelled 45500000100')" 0)"
cp "$work/out" "$work/act.cancel-409"

echo "case: removed: cancel 403"
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare '{"status": "diverged"}'
refuses cancel always "gh: Resource not accessible by integration (HTTP 403)"
run_removed
cp "$work/out" "$work/act.cancel-403"
check "the act fails" "$(is "$(test "$status" -ne 0 && echo failed || echo "$status")" failed)"
check "it names the run" "$(contains "$out" '^::error::.*run 45500000100')"
check "with gh's words from the ladder's last attempt, not a marker of its block" \
  "$(contains "$out" '^::error::force-cancel of run 45500000100 failed: gh: Resource not accessible by integration (HTTP 403)$')"

echo "case: removed: cancel 403 whose words open with a blank line"
# The first line of the last attempt's words is a blank one here, so the act drops the blank lines
# of those words before it quotes the first: the `::error::` names the refusal, not an empty line.
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare '{"status": "diverged"}'
refuses cancel always $'\ngh: Resource not accessible by integration (HTTP 403)'
run_removed
check "the act fails" "$(is "$(test "$status" -ne 0 && echo failed || echo "$status")" failed)"
check "it quotes the first of gh's words that is not blank" \
  "$(contains "$out" '^::error::force-cancel of run 45500000100 failed: gh: Resource not accessible by integration (HTTP 403)$')"
check "and not the blank line in front of it" \
  "$(is "$(contains "$out" '^::error::force-cancel of run 45500000100 failed: *$')" false)"

# How far ahead of the case's start the spent budget's reset lies, in the two cases below. It must
# lie past the act's reads and the force-cancel's first run of the ladder on a loaded runner, which
# can take more than 5 s there (the second case below was red at 5): a reset that has passed by the
# time gh-read.sh would sleep for it leaves it no wait, so it runs the ladder again at once, logs
# no wait, and neither case proves anything of the wait. At 60 s the suite passed whole on such a
# runner, 172 passed and 0 failed
# (dispatch://INFRA-2037/comment/eba104dc-04df-451c-8be1-41e120e537a9). A later reset costs the
# suite no time: gh-read.sh waits with `sleep`, and the stand-in `sleep` first on each case's PATH
# sleeps for none. It must still leave the wait and one more ladder of the force-cancel
# (gh-read.sh's margin, 5 x 30 + 150 + 30 s) within the case's job limit of 10 minutes, or
# gh-read.sh fails by name instead of waiting.
spent_budget_reset_after=60

echo "case: removed: cancel 409 after a wait for a spent rate limit"
# The first run of the force-cancel's ladder is refused for the spent budget at each of its five
# attempts. gh-read.sh then reads the rate_limit route, which shows the core budget at 0 until a
# reset seconds away, waits for it (the stand-in `sleep` waits for none) and runs the ladder again,
# and GitHub answers each attempt of that run 409: the run completed meanwhile. The words the act
# reads are the last attempt's of the run the wait ended on, so it warns of the 409 and does not
# fail. The wait needs a limit to wait within, so the act runs under a job's limit and the
# stand-in Runner.Worker, with no step limit.
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare '{"status": "diverged"}'
refuses cancel always "gh: API rate limit exceeded for installation ID 1. (HTTP 403)"
for n in 6 7 8 9 10; do
  printf '%s\n' "gh: Cannot cancel a workflow run that is completed. (HTTP 409)" > "$work/cancel.words.$n"
done
printf '{"resources": {"core": {"remaining": 0, "reset": %s}}}\n' "$(($(date +%s) + spent_budget_reset_after))" \
  > "$work/rate_limit.body.1"
answers rate_limit '{"resources": {"core": {"remaining": 5000, "reset": 0}}}'
run_removed JOB_TIMEOUT_MINUTES=10 STEP_TIMEOUT_MINUTES= "$work/bin/Runner.Worker" -c '"$@"; exit $?' worker
check "the act ends green" "$(is "$status" 0)"
check "gh-read.sh waited for the reset" "$(contains "$out" '^::warning::the API budget is spent until ')"
check "the force-cancel took the ladder's five attempts, then five more after the wait" \
  "$(is "$(reads cancel)" 10)"
check "the rate_limit route was read after each run" "$(is "$(reads rate_limit)" 2)"
check "it warns of the 409 the run after the wait ended on, naming the run" \
  "$(contains "$out" '^::warning::force-cancel of run 45500000100 was answered 409: the run completed between the list and the call$')"
check "and does not call the force-cancel failed" \
  "$(is "$(contains "$out" '^::error::force-cancel of run')" false)"
check "it logs no cancelled line for a run it did not cancel" "$(is "$(lines 'cancelled 45500000100')" 0)"

echo "case: removed: cancel 409 after a wait for a spent rate limit, each force-cancel taking a second"
# The case above on a busy runner, where each of the force-cancel's calls takes a second, as a
# runner that runs other harnesses beside this file can make it take (harness-pool.sh runs one a
# processor). The budget's reset must still lie past the first run and the rate_limit read after
# it: where it does not, gh-read.sh finds the budget back, never waits, and the case above proves
# nothing of the wait.
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare '{"status": "diverged"}'
refuses cancel always "gh: API rate limit exceeded for installation ID 1. (HTTP 403)"
for n in 6 7 8 9 10; do
  printf '%s\n' "gh: Cannot cancel a workflow run that is completed. (HTTP 409)" > "$work/cancel.words.$n"
done
printf '1\n' > "$work/cancel.delay"
printf '{"resources": {"core": {"remaining": 0, "reset": %s}}}\n' "$(($(date +%s) + spent_budget_reset_after))" \
  > "$work/rate_limit.body.1"
answers rate_limit '{"resources": {"core": {"remaining": 5000, "reset": 0}}}'
run_removed JOB_TIMEOUT_MINUTES=10 STEP_TIMEOUT_MINUTES= "$work/bin/Runner.Worker" -c '"$@"; exit $?' worker
check "the act ends green" "$(is "$status" 0)"
check "gh-read.sh waited for the reset" "$(contains "$out" '^::warning::the API budget is spent until ')"
check "it warns of the 409 the run after the wait ended on, naming the run" \
  "$(contains "$out" '^::warning::force-cancel of run 45500000100 was answered 409: the run completed between the list and the call$')"

echo "case: removed: merged"
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare '{"status": "ahead"}'
run_removed
check "the act ends green" "$(is "$status" 0)"
check "it cancels nothing" "$(is "$(calls force-cancel)" 0)"
check "it says the group merged" "$(contains "$out" 'the group merged')"

echo "case: removed: second read sees the branch back"
fresh
set_refs main "$main_first"
printf '%s %s\n' "$removed_ref" "$group_head" > "$work/pause.refs"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare '{"status": "diverged"}'
run_removed
check "the act ends green" "$(is "$status" 0)"
check "it cancels nothing" "$(is "$(calls force-cancel)" 0)"

echo "case: removed: DRY_RUN"
fresh
set_refs main "$main_first"
answers runs "$(removal_runs 45500000100 "$group_head" in_progress)"
answers compare '{"status": "diverged"}'
run_removed DRY_RUN=1
check "the act ends green" "$(is "$status" 0)"
check "it says what it would cancel" "$(is "$(lines 'would cancel 45500000100')" 1)"
check "it logs no cancel line" "$(is "$(lines 'cancel 45500000100')" 0)"
check "no POST reaches GitHub" "$(is "$(calls force-cancel)" 0)"

# The report: `cancel-started-act.sh report <since>` over the stand-in's two run lists, the bare
# repository's refs and the canceller's job logs. Its times are relative to now, as GitHub's are
# to the moment a person runs it: a deleted branch's run must have been last updated 600 s before
# the report reads the canceller's runs to be judged.
now=$(date -u +%s)
iso() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }
# ago <seconds>: the RFC3339 time that many seconds before now.
ago() { iso $((now - $1)); }
since=$(ago 7200)
# A group the queue still holds, and a second removed group.
held_ref=gh-readonly-queue/main/pr-5401-$main_tip
other_ref=gh-readonly-queue/main/pr-5402-$main_tip

# ci_run <id> <branch> <conclusion> <createdAt> <updatedAt>: one run of ci.yaml's merge-group list.
ci_run() {
  jq -nc --argjson id "$1" --arg branch "$2" --arg conclusion "$3" --arg created "$4" --arg updated "$5" \
    '{databaseId: $id, headBranch: $branch, status: "completed", conclusion: $conclusion, createdAt: $created, updatedAt: $updated}'
}
# canceller_run <id> <title> <conclusion> <createdAt>: one run of the canceller's list, titled
# with the ref it was started for. An empty conclusion is a run that has not concluded: `gh run
# list` gives it a status other than completed and the conclusion "".
canceller_run() {
  jq -nc --argjson id "$1" --arg title "$2" --arg conclusion "$3" --arg created "$4" \
    '{databaseId: $id, displayTitle: $title, conclusion: $conclusion, createdAt: $created,
      status: (if $conclusion == "" then "queued" else "completed" end)}'
}
# list <run>...: a run list.
list() { printf '%s\n' "$@" | jq -sc '.'; }
# job_log <act log> [<line>...]: the log GitHub stores for the canceller job that wrote that act
# log (and those lines after it): a timestamp in front of each line, the runner's `##[error]` and
# `##[warning]` for the act's `::error::` and `::warning::`, and the step's script line in the
# runner's colour codes, which make gh refuse to print the log without --allow-escape-sequences.
job_log() {
  local file=$1 stamp=2026-11-28T10:00:05.1234567Z
  shift
  printf '%s ##[group]Run .github/scripts/cancel-started-act.sh\n' "$stamp"
  printf '%s \e[36;1m.github/scripts/cancel-started-act.sh\e[0m\n' "$stamp"
  printf '%s ##[endgroup]\n' "$stamp"
  { cat "$file"; [ "$#" -eq 0 ] || printf '%s\n' "$@"; } |
    sed -e 's/^::error::/##[error]/' -e 's/^::warning::/##[warning]/' -e "s/^/$stamp /"
}

# The canceller run of removed_ref was created an hour ago, its job started 10 s later, and the run
# it cancelled was last updated 7 s after that: acquisition 10, processing 7, latency 17.
canceller_created=$((now - 3600))
canceller_job="{\"jobs\": [{\"id\": 141300000100, \"started_at\": \"$(iso $((canceller_created + 10)))\"}]}"
# removed_run <conclusion> [<processing seconds>]: the ci.yaml run of removed_ref.
removed_run() { ci_run 45500000100 "$removed_ref" "$1" "$(ago 5400)" "$(iso $((canceller_created + 10 + ${2:-7})))"; }
held_run=$(ci_run 45500000300 "$held_ref" success "$(ago 5000)" "$(ago 4000)")

# one_cancel [<processing seconds>]: a fresh stand-in where the queue removed removed_ref, whose
# run the act cancelled, and holds held_ref; the canceller's log is the act's own.
one_cancel() {
  fresh
  set_refs main "$main_first" "$held_ref" "$group_head"
  answers runs "$(list "$(removed_run cancelled "${1:-7}")" "$held_run")"
  answers cancellers "$(list "$(canceller_run 46000000100 "$removed_ref" success "$(iso "$canceller_created")")")"
  answers jobs "$canceller_job"
  job_log "$work/act.one-cancel" > "$work/logs.body"
}

# run_report <since> [<NAME=value>...]: the report, its stdout and stderr together in `out`, its
# exit status in `status`. Its store of read-4 answers is under <work>/cache.
run_report() {
  local from=$1
  shift
  set +e
  out=$(cd "$repo_root" && env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=o/r GITHUB_SERVER_URL="file://$server" \
    XDG_CACHE_HOME="$work/cache" "$@" \
    timeout 60 "$script_dir/cancel-started-act.sh" report "$from" 2>&1)
  status=$?
  set -e
}

echo "case: report: no deletion yet"
fresh
set_refs main "$main_first" "$held_ref" "$group_head"
answers runs "$(list "$held_run")"
answers cancellers '[]'
run_report "$since"
check "it is UNKNOWN" "$(is "$status" 3)"
check "it counts no deletion" "$(contains "$out" '^deleted 0$')"
check "and judges none" "$(contains "$out" '^judged 0$')"
check "it says UNKNOWN" "$(contains "$out" '^UNKNOWN: ')"

echo "case: report: ci list empty"
fresh
set_refs main "$main_first"
answers runs '[]'
answers cancellers '[]'
run_report "$since"
check "it is UNKNOWN" "$(is "$status" 3)"
check "it names read 2" "$(contains "$out" '^UNKNOWN: read 2 ')"

echo "case: report: refs read without main"
fresh
set_refs "$held_ref" "$group_head"
answers runs "$(list "$(removed_run cancelled)" "$held_run")"
answers cancellers '[]'
run_report "$since"
check "it is UNKNOWN" "$(is "$status" 3)"
check "it names read 1 and main" "$(contains "$out" '^UNKNOWN: read 1 .*listed no refs/heads/main')"

echo "case: report: refs unread"
one_cancel
run_report "$since" GITHUB_SERVER_URL="file://$work/nowhere"
check "it is UNKNOWN" "$(is "$status" 3)"
check "it names read 1 as refused" "$(contains "$out" '^UNKNOWN: read 1 (.*) refused: ')"

echo "case: report: read 3 refused"
one_cancel
refuses cancellers always "HTTP 404: workflow merge-group-removed.yaml not found on the default branch (https://api.github.com/repos/o/r/actions/workflows/merge-group-removed.yaml)"
run_report "$since"
check "it is UNKNOWN" "$(is "$status" 3)"
check "it names read 3 and GitHub's 404" \
  "$(contains "$out" '^UNKNOWN: read 3 (.*) refused: HTTP 404: workflow merge-group-removed.yaml not found on the default branch')"

echo "case: report: read 4 refused"
one_cancel
refuses logs always "HTTP 502: Bad Gateway (https://api.github.com/repos/o/r/actions/jobs/141300000100/logs)"
run_report "$since"
check "it is UNKNOWN" "$(is "$status" 3)"
check "it names read 4" "$(contains "$out" '^UNKNOWN: read 4 (.*) refused: HTTP 502')"
check "it stores no answer it was refused" "$(is "$(find "$work/cache" -name '*.log' | wc -l | tr -d ' ')" 0)"

echo "case: report: a read refused with gh's words and a blank line after them"
# The last line of the last attempt's words is a blank one here, so the report drops the blank
# lines of those words before it quotes the last: the UNKNOWN line names the refusal, not
# `gh printed nothing`.
one_cancel
refuses logs always $'HTTP 502: Bad Gateway (https://api.github.com/repos/o/r/actions/jobs/141300000100/logs)\n'
run_report "$since"
check "it is UNKNOWN" "$(is "$status" 3)"
check "it quotes the last of gh's words that is not blank" \
  "$(contains "$out" '^UNKNOWN: read 4 (the log of job 141300000100 of merge-group-removed.yaml run 46000000100) refused: HTTP 502: Bad Gateway (https://api.github.com/repos/o/r/actions/jobs/141300000100/logs)$')"

echo "case: report: a read refused with no words"
one_cancel
refuses logs always ''
: > "$work/logs.words"
run_report "$since"
check "it is UNKNOWN" "$(is "$status" 3)"
check "it says gh printed nothing" \
  "$(contains "$out" '^UNKNOWN: read 4 (the log of job 141300000100 of merge-group-removed.yaml run 46000000100) refused: gh printed nothing$')"

echo "case: report: window at the cap"
fresh
set_refs main "$main_first"
answers runs "$(jq -nc --arg created "$(ago 5400)" \
  '[range(1000) | {databaseId: (45600000000 + .), headBranch: "gh-readonly-queue/main/pr-1-abc1234", status: "completed", conclusion: "success", createdAt: $created, updatedAt: $created}]')"
answers cancellers '[]'
run_report "$since"
check "it is UNKNOWN" "$(is "$status" 3)"
check "it names the window and the cap" "$(contains "$out" "^UNKNOWN: read 2 returned 1,000 runs for $since\\.\\.")"

echo "case: report: deletions, no canceller runs"
one_cancel
answers cancellers '[]'
run_report "$since"
check "it exits 1" "$(is "$status" 1)"
check "it judged the deletion" "$(contains "$out" '^judged 1$')"
check "it says the trigger starts no run" "$(contains "$out" '^the delete trigger starts no run')"

echo "case: report: canceller skipped"
one_cancel
answers cancellers "$(list "$(canceller_run 46000000100 "$removed_ref" skipped "$(iso "$canceller_created")")")"
run_report "$since"
check "it exits 2" "$(is "$status" 2)"
check "it names the branch and skipped" "$(contains "$out" "^not acted $removed_ref: run 46000000100 skipped")"

echo "case: report: canceller failed"
one_cancel
answers cancellers "$(list "$(canceller_run 46000000100 "$removed_ref" failure "$(iso "$canceller_created")")")"
job_log "$work/act.cancel-403" > "$work/logs.body"
run_report "$since"
check "it exits 2" "$(is "$status" 2)"
check "it names the branch and failure" "$(contains "$out" "^not acted $removed_ref: run 46000000100 failure")"
check "it calls the canceller's first error line a defect" \
  "$(contains "$out" '^  run 46000000100 failure, a defect: ##\[error\]force-cancel of run 45500000100 failed')"

echo "case: report: canceller failed on a refused read"
one_cancel
answers cancellers "$(list "$(canceller_run 46000000100 "$removed_ref" failure "$(iso "$canceller_created")")")"
job_log "$work/act.refs-unread" > "$work/logs.body"
run_report "$since"
check "it exits 2" "$(is "$status" 2)"
check "it calls the refused read a read stop, and prints it" \
  "$(contains "$out" '^  run 46000000100 failure, stopped on a read: ##\[error\]UNKNOWN: read refused: ')"

echo "case: report: canceller stopped on a read that listed no base"
one_cancel
answers cancellers "$(list "$(canceller_run 46000000100 "$removed_ref" failure "$(iso "$canceller_created")")")"
job_log "$work/act.no-base" > "$work/logs.body"
run_report "$since"
check "it exits 2" "$(is "$status" 2)"
check "it calls it a read stop, and prints the act's line" \
  "$(contains "$out" '^  run 46000000100 failure, stopped on a read: ##\[error\]UNKNOWN: a read of the refs listed no refs/heads/main')"
check "it calls nothing a defect" "$(is "$(contains "$out" 'a defect')" false)"

echo "case: report: canceller stopped on a spent budget"
# gh-read.sh's own line comes first in the log, then the act's UNKNOWN line.
one_cancel
answers cancellers "$(list "$(canceller_run 46000000100 "$removed_ref" failure "$(iso "$canceller_created")")")"
printf '%s\n' "::error::the API budget is spent until 2026-11-28T10:10:00Z, past this job's limit at 2026-11-28T10:05:00Z; re-run the job after that time" \
  "::error::UNKNOWN: read refused: the list of ci.yaml merge-group runs of $removed_ref, at every attempt retry_fetch made, so no run of $removed_ref is cancelled" \
  > "$work/act.budget"
job_log "$work/act.budget" > "$work/logs.body"
run_report "$since"
check "it exits 2" "$(is "$status" 2)"
check "it calls it a read stop, and prints the act's UNKNOWN line" \
  "$(contains "$out" '^  run 46000000100 failure, stopped on a read: ##\[error\]UNKNOWN: read refused: the list of ci.yaml')"
check "it calls nothing a defect" "$(is "$(contains "$out" 'a defect')" false)"

echo "case: report: answers from the store"
one_cancel
run_report "$since"
first_status=$status
jobs_before=$(reads jobs) logs_before=$(reads logs)
run_report "$since"
check "both runs end green" "$(is "$first_status/$status" 0/0)"
check "the second run calls neither the jobs nor the log route" \
  "$(is "$(reads jobs)/$(reads logs)" "$jobs_before/$logs_before")"
check "and still prints the row" "$(contains "$out" "^$removed_ref run=45500000100 ")"

echo "case: report: budget below 5,000 of a 15,000 limit"
one_cancel
echo 4999 > "$work/budget"
run_report "$since"
check "it is UNKNOWN" "$(is "$status" 3)"
check "it names the budget, the limit and the floor" \
  "$(contains "$out" '^UNKNOWN: GitHub API budget at 4999 of 15000, below 5000; run the report again after ')"

echo "case: report: budget below half of a 5,000 limit"
one_cancel
echo 5000 > "$work/budget-limit"
echo 2499 > "$work/budget"
run_report "$since"
check "it is UNKNOWN" "$(is "$status" 3)"
check "it names the floor of 2,500" "$(contains "$out" '^UNKNOWN: GitHub API budget at 2499 of 5000, below 2500; ')"

echo "case: report: a 5,000-call token with 4,999 left"
one_cancel
echo 5000 > "$work/budget-limit"
echo 4999 > "$work/budget"
run_report "$since"
check "it ends green" "$(is "$status" 0)"
check "it prints the row" "$(contains "$out" "^$removed_ref run=45500000100 ")"

echo "case: report: budget under the floor between two cancels"
# Two cancels, each a jobs read and a log read. The budget allows the first cancel's two reads and
# the second's jobs read, which answers 4,999: the report stops before the second log read.
one_cancel
answers runs "$(list "$(removed_run cancelled)" "$held_run" \
  "$(ci_run 45500000400 "$other_ref" cancelled "$(ago 5400)" "$(iso $((canceller_created + 17)))")")"
answers cancellers "$(list "$(canceller_run 46000000100 "$removed_ref" success "$(iso "$canceller_created")")" \
  "$(canceller_run 46000000200 "$other_ref" success "$(iso "$canceller_created")")")"
printf '%s\n' "$canceller_job" > "$work/jobs.46000000100.body"
printf '{"jobs": [{"id": 141300000200, "started_at": "%s"}]}\n' "$(iso $((canceller_created + 10)))" \
  > "$work/jobs.46000000200.body"
echo 5001 > "$work/budget"
run_report "$since"
check "it is UNKNOWN" "$(is "$status" 3)"
check "it names the budget it read at the second jobs read" \
  "$(contains "$out" '^UNKNOWN: GitHub API budget at 4999 of 15000, below 5000; run the report again after ')"
check "it made the first log read and not the second" "$(is "$(reads logs)" 1)"

echo "case: report: run at a window boundary"
one_cancel
run_report "$(ago $((13 * 3600)))"
check "it ends green" "$(is "$status" 0)"
check "it read two windows" "$(is "$(reads runs)" 2)"
check "it counts the run they both return once" "$(is "$(grep -c "^$removed_ref run=" <<<"$out")" 1)"
check "and its cancel once" "$(contains "$out" '^cancels 1$')"

echo "case: report: one deletion without a canceller"
one_cancel
answers runs "$(list "$(removed_run cancelled)" "$held_run" "$(ci_run 45500000400 "$other_ref" failure "$(ago 5400)" "$(ago 3000)")")"
run_report "$since"
check "it exits 2" "$(is "$status" 2)"
check "it names it missing" "$(contains "$out" "^missing $other_ref\$")"

echo "case: report: non-queue deletion not skipped"
one_cancel
answers cancellers "$(list "$(canceller_run 46000000100 "$removed_ref" success "$(iso "$canceller_created")")" \
  "$(canceller_run 46000000200 feature/a-branch success "$(ago 3000)")")"
run_report "$since"
check "it exits 2" "$(is "$status" 2)"
check "it counts it" "$(contains "$out" '^non-queue deletions: 0 skipped, 1 other$')"
check "it names the run" "$(contains "$out" '^  run 46000000200 success: feature/a-branch$')"

echo "case: report: deletion too recent to judge"
fresh
set_refs main "$main_first"
answers runs "$(list "$(ci_run 45500000100 "$removed_ref" cancelled "$(ago 900)" "$(ago 120)")")"
answers cancellers '[]'
run_report "$since"
check "it is UNKNOWN" "$(is "$status" 3)"
check "it counts the deletion" "$(contains "$out" '^deleted 1$')"
check "and does not judge it" "$(contains "$out" '^judged 0$')"

echo "case: report: one cancel"
one_cancel
run_report "$since"
check "it ends green" "$(is "$status" 0)"
check "it counts the deletion it judged and the canceller that acted" \
  "$(is "$(grep -cx -e 'deleted 1' -e 'judged 1' -e 'acted 1' <<<"$out")" 3)"
check "it prints the row with its three numbers" \
  "$(contains "$out" "^$removed_ref run=45500000100 acquisition=10 processing=7 latency=17\$")"
check "and the totals" "$(is "$(grep -cx -e 'cancels 1' -e 'median latency 17' -e 'median processing 7' -e 'max processing 7' <<<"$out")" 4)"

echo "case: report: slow row with a ladder warning"
one_cancel 50
ladder="::warning::the API budget is spent until 2026-11-28T10:00:40Z; waiting 35 s for it, within this job's limit at 2026-11-28T10:05:00Z, then calling once more"
job_log "$work/act.one-cancel" "$ladder" > "$work/logs.body"
run_report "$since"
check "it ends green" "$(is "$status" 0)"
check "the row names the warning as its cause" \
  "$(contains "$out" "^$removed_ref run=45500000100 acquisition=10 processing=50 latency=60 cause: ##\[warning\]the API budget is spent")"

echo "case: report: slow row with an attempt that reached its bound"
# retry_fetch bounds each attempt of the act's ref reads at 30 s, and says so in the log when one
# hangs there.
one_cancel 50
hung="the first read of refs/heads/$removed_ref and refs/heads/main: attempt 1 of 5 reached its 30s bound (exit 124); 4 attempts left"
job_log "$work/act.one-cancel" "$hung" > "$work/logs.body"
run_report "$since"
check "it ends green" "$(is "$status" 0)"
check "the row names the attempt that reached its bound as its cause" \
  "$(contains "$out" "^$removed_ref run=45500000100 acquisition=10 processing=50 latency=60 cause: the first read of refs/heads/$removed_ref and refs/heads/main: attempt 1 of 5 reached its 30s bound")"

echo "case: report: slow row without a cause"
one_cancel 50
run_report "$since"
check "it exits 2" "$(is "$status" 2)"
check "the row says NO CAUSE" "$(contains "$out" "^$removed_ref run=45500000100 acquisition=10 processing=50 latency=60 NO CAUSE\$")"

echo "case: report: cancel by cancel-started"
one_cancel
job_log "$work/act.no-unfinished" > "$work/logs.body"
run_report "$since"
check "it ends green" "$(is "$status" 0)"
check "it prints no row" "$(is "$(grep -c "^$removed_ref run=" <<<"$out")" 0)"
check "it counts no cancel" "$(contains "$out" '^cancels 0$')"
check "it says no removal cancelled a run" "$(contains "$out" "^UNKNOWN: no removal since $since cancelled a run\$")"

echo "case: report: cancel answered 409"
# The act's log of a force-cancel GitHub answered 409: another act ended that run first.
one_cancel
job_log "$work/act.cancel-409" > "$work/logs.body"
run_report "$since"
check "it prints no row" "$(is "$(grep -c "^$removed_ref run=" <<<"$out")" 0)"
check "it counts no cancel" "$(contains "$out" '^cancels 0$')"

echo "case: report: non-queue run too recent to judge"
# A non-queue deletion's canceller created a minute before read 3 may not have concluded yet.
one_cancel
answers cancellers "$(list "$(canceller_run 46000000100 "$removed_ref" success "$(iso "$canceller_created")")" \
  "$(canceller_run 46000000300 feature/b-branch '' "$(ago 60)")")"
run_report "$since"
check "it ends green" "$(is "$status" 0)"
check "it leaves that run out" "$(contains "$out" '^non-queue deletions: 0 skipped, 0 other$')"

echo "case: report: read 3 comes after read 1"
# A branch deleted after read 3's last window and before read 1 would have its canceller run
# outside read 3, and count as missing.
one_cancel
run_report "$since"
refs_line=$(grep -n -m 1 'git ls-remote' "$work/calls" | cut -d: -f1)
cancellers_line=$(grep -n -m 1 'workflow merge-group-removed.yaml' "$work/calls" | cut -d: -f1)
check "it reads the refs before the canceller's runs" "$(is "$([ "${refs_line:-0}" -gt 0 ] && [ "${refs_line:-0}" -lt "${cancellers_line:-0}" ] && echo yes)" yes)"

echo "case: report: a canceller's error line in colour"
# The report prints lines of a log gh hands over with its escape sequences allowed: a colour, a
# terminal link (ESC ] 8 ;; <url> ESC \ <text> ESC ] 8 ;; ESC \) and a terminal reset (ESC c).
one_cancel
answers cancellers "$(list "$(canceller_run 46000000100 "$removed_ref" failure "$(iso "$canceller_created")")")"
printf '::error::UNKNOWN: read refused: \e[31mthe list\e[0m of runs \e]8;;https://example.com/run\e\\the run\e]8;;\e\\ \ecend\n' \
  > "$work/act.coloured"
job_log "$work/act.coloured" > "$work/logs.body"
run_report "$since"
check "it prints the line with its colour off" \
  "$(contains "$out" '^  run 46000000100 failure, stopped on a read: ##\[error\]UNKNOWN: read refused: the list of runs ')"
check "and no escape character at all" "$(is "$(grep -c $'\e' <<<"$out" || true)" 0)"

echo "case: report: canceller run not concluded yet"
# A canceller run can wait many minutes for a runner (12 on 2026-11-29): its branch is pending,
# neither acted nor not acted, until the run concludes or turns 1,800 s old.
one_cancel
answers cancellers "$(list "$(canceller_run 46000000100 "$removed_ref" success "$(iso "$canceller_created")")" \
  "$(canceller_run 46000000400 "$other_ref" '' "$(ago 900)")")"
answers runs "$(list "$(removed_run cancelled)" "$held_run" \
  "$(ci_run 45500000400 "$other_ref" success "$(ago 5400)" "$(ago 1800)")")"
run_report "$since"
check "it ends green" "$(is "$status" 0)"
check "it lists the branch as pending, with its run's status and age" \
  "$(contains "$out" "^pending $other_ref: run 46000000400 queued for [0-9][0-9]* s\$")"
check "it does not call it not acted" "$(is "$(contains "$out" '^not acted')" false)"
check "it judges only the branch whose canceller concluded" "$(contains "$out" '^judged 1$')"

echo "case: report: canceller run not concluded after 1,800 s"
# A canceller run that has not started 1,800 s after it was created never got a runner in time:
# its branch is not acted, so a runner outage cannot read as a pass.
one_cancel
answers cancellers "$(list "$(canceller_run 46000000100 "$removed_ref" success "$(iso "$canceller_created")")" \
  "$(canceller_run 46000000400 "$other_ref" '' "$(ago 2400)")")"
answers runs "$(list "$(removed_run cancelled)" "$held_run" \
  "$(ci_run 45500000400 "$other_ref" success "$(ago 5400)" "$(ago 3000)")")"
run_report "$since"
check "it exits 2" "$(is "$status" 2)"
check "it names the branch not acted, with the run's status and age" \
  "$(contains "$out" "^not acted $other_ref: run 46000000400 queued for [0-9][0-9]* s\$")"
check "it lists nothing as pending" "$(is "$(contains "$out" '^pending ')" false)"
check "it judges both branches" "$(contains "$out" '^judged 2$')"

echo "case: report: every aged branch pending"
one_cancel
answers cancellers "$(list "$(canceller_run 46000000100 "$removed_ref" '' "$(ago 900)")")"
run_report "$since"
check "it is UNKNOWN" "$(is "$status" 3)"
check "it judges none" "$(contains "$out" '^judged 0$')"
check "it lists the branch as pending" "$(contains "$out" "^pending $removed_ref: run 46000000100 queued for [0-9][0-9]* s\$")"

echo "case: report: a missing branch beside a pending one"
# One aged branch has no canceller run and another's is still queued: the trigger does start runs,
# so this is one branch missing, not a silent trigger.
missing_ref=gh-readonly-queue/main/pr-5403-$main_tip
fresh
set_refs main "$main_first" "$held_ref" "$group_head"
answers runs "$(list "$held_run" "$(ci_run 45500000500 "$missing_ref" failure "$(ago 5400)" "$(ago 3000)")" \
  "$(ci_run 45500000400 "$other_ref" failure "$(ago 5400)" "$(ago 3000)")")"
answers cancellers "$(list "$(canceller_run 46000000400 "$other_ref" '' "$(ago 900)")")"
run_report "$since"
check "it exits 2" "$(is "$status" 2)"
check "it names the missing branch" "$(contains "$out" "^missing $missing_ref\$")"
check "it lists the other as pending" "$(contains "$out" "^pending $other_ref: ")"
check "it does not say the trigger starts no run" "$(is "$(contains "$out" 'the delete trigger starts no run')" false)"

echo "case: report: a canceller run that appears after read 3"
# A branch deleted just before read 1 has its canceller run created seconds later, maybe after
# read 3: the report reads read 3 again before it calls a branch missing.
one_cancel
answers cancellers '[]'
list "$(canceller_run 46000000100 "$removed_ref" success "$(iso "$canceller_created")")" > "$work/pause.cancellers.body"
run_report "$since"
check "it ends green" "$(is "$status" 0)"
check "it calls nothing missing" "$(is "$(contains "$out" '^missing ')" false)"
check "it counts the canceller run that acted" "$(contains "$out" '^acted 1$')"
check "it waited, then read the canceller's runs again" \
  "$(is "$(grep -c '^sleep ' "$work/calls")/$(reads cancellers)" 1/2)"

echo "case: report: non-queue run not concluded yet"
# Created 600 s or more before read 3, and still queued for a runner: a job the canceller's `if:`
# skipped would have concluded within seconds, so the census names it.
one_cancel
answers cancellers "$(list "$(canceller_run 46000000100 "$removed_ref" success "$(iso "$canceller_created")")" \
  "$(canceller_run 46000000500 feature/c-branch '' "$(ago 900)")")"
run_report "$since"
check "it exits 2" "$(is "$status" 2)"
check "it counts it as other" "$(contains "$out" '^non-queue deletions: 0 skipped, 1 other$')"
check "it names the run and its state" "$(contains "$out" '^  run 46000000500 not concluded (queued): feature/c-branch$')"

summary "cancel-started-act.sh: the started act's read of the run list, the removal act and the report"
