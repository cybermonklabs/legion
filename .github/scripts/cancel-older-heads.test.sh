#!/usr/bin/env bash
# Tests for cancel-older-heads.sh, the act of ci.yaml's targets step "Cancel the runs of this pull
# request's older heads": which runs of the pull request it force-cancels, the two heads it never
# cancels (the pull request's current head, and the head its own run tests), that it reads the
# pull request after the run list and cancels nothing for a pull request that is not open, what a
# refused read or cancel does, and, in the `workflow:` row, that the step ci.yaml runs makes the
# act's force-cancel, so that a change that removes the step, or makes its `run:` stop calling the
# act or its env: stop handing the act the pull request, fails the row. The row does not evaluate
# the `if:` of the step or of its job.
#
# The fault-injection controls: a read of the pull request that lags the push (it names an older
# head than the run's own), a run whose head a newer push replaced (the read names a newer head), a
# push between the act's two reads, and a re-run of a closed pull request whose branch a later pull
# request took. Each is run against the real act and against a broken copy of it that drops the
# guard for that case (or reads the pull request first), and the copy must cancel the run the guard
# spares: so the case that says the act spares it is shown able to fail.
#
# Each case runs the real scripts with a stand-in `gh` first on PATH. It answers the routes the act
# calls - `pull`, the pull request; `runs`, ci.yaml's pull_request runs of a branch; `cancel`, a
# force-cancel; and `rate_limit`, which gh-read.sh asks after a refusal it cannot read - and logs
# every call. A case says per route how many of its calls are refused and with which of gh's own
# words. GH_RETRY_SECONDS is 0, so the ladder's attempts are made without the waits between them,
# and every case runs under `timeout`, so an act that hung would fail its case.
#
# Run from anywhere: .github/scripts/cancel-older-heads.test.sh
# CI runs it in ci.yaml's test-arm64 job, as //.github/scripts:cancel_older_heads_test.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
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
# <route>.words, refuses a force-cancel of run <id> with the words in cancel.<id>.words, and answers
# the rest with <route>.body, through the call's --jq filter as gh does; the pull request with
# pull.after-runs.body instead, where it exists, once the run list has been read (a push between
# the two reads). At each force-cancel it writes to <work>/posts whether the act's log, <work>/out,
# already holds \`cancel <run id> ...\`.
set -euo pipefail
echo "\$*" >> "$work/calls"
case "\$*" in
  *"/pulls/"*) route=pull ;;
  *"/actions/workflows/ci.yaml/runs"*) route=runs ;;
  *force-cancel*)
    route=cancel
    id=\$*
    id=\${id##*/runs/}
    id=\${id%%/force-cancel*}
    if grep -q "^cancel \$id " "$work/out" 2> /dev/null; then
      echo "\$id logged" >> "$work/posts"
    else
      echo "\$id unlogged" >> "$work/posts"
    fi
    if [ -e "$work/cancel.\$id.words" ]; then
      cat "$work/cancel.\$id.words" >&2
      exit 1
    fi
    ;;
  *rate_limit*) route=rate_limit ;;
  *) echo "unexpected gh \$*" >&2; exit 2 ;;
esac
count=\$((\$(cat "$work/\$route.count" 2> /dev/null || echo 0) + 1))
echo "\$count" > "$work/\$route.count"
refuse=\$(cat "$work/\$route.refuse" 2> /dev/null || echo 0)
if [ "\$refuse" = always ] || [ "\$count" -le "\$refuse" ]; then
  cat "$work/\$route.words" >&2
  exit 1
fi
filter='' previous=''
for argument in "\$@"; do
  [ "\$previous" != --jq ] || filter=\$argument
  previous=\$argument
done
body=$work/\$route.body
if [ "\$route" = pull ] && [ -e "$work/pull.after-runs.body" ] && [ -e "$work/runs.count" ]; then
  body=$work/pull.after-runs.body
fi
[ -e "\$body" ] || exit 0
if [ -n "\$filter" ]; then
  jq -r "\$filter" "\$body"
else
  cat "\$body"
fi
GH
chmod +x "$work/bin/gh"

# fresh: a case's stand-in GitHub, with no refusal, no answer and no call behind it. GitHub's
# rate_limit route shows both budgets far from 0, so a refusal is never read as a spent budget.
fresh() {
  rm -f "$work"/*.count "$work"/*.refuse "$work"/*.words "$work"/*.body "$work/posts" "$work/out"
  : > "$work/calls"
  echo '{"resources": {"core": {"remaining": 4000, "reset": 0}, "graphql": {"remaining": 4000, "reset": 0}}}' \
    > "$work/rate_limit.body"
}
# refuses <route> <how many|always> <gh's words>: how that route is refused.
refuses() { printf '%s\n' "$2" > "$work/$1.refuse"; printf '%s\n' "$3" > "$work/$1.words"; }
# answers <route> <body>: what that route says when it is not refused.
answers() { printf '%s\n' "$2" > "$work/$1.body"; }
calls() { grep -c -- "$1" "$work/calls" || true; }
reads() { cat "$work/$1.count" 2> /dev/null || echo 0; }
# lines <text>: how many lines of the act's log are exactly that text.
lines() { grep -cx -- "$1" <<<"$out" || true; }

number=9800
branch=infra-3570/ci-head-groups
older=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
old=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
new=cccccccccccccccccccccccccccccccccccccccc

# pull <head sha> [<head repository> [<state>]]: the pull request as GitHub's REST answer has it. A
# head repository of `null` is a deleted fork's.
pull() {
  jq -nc --argjson number "$number" --arg sha "$1" --arg branch "$branch" --arg repository "${2:-o/r}" \
    --arg state "${3:-open}" \
    '{number: $number, state: $state, head: {sha: $sha, ref: $branch,
      repo: (if $repository == "null" then null else {full_name: $repository} end)}}'
}
# runs <id> <head sha> <status> [<repository> [<branch>]]...: ci.yaml's runs as the REST list of a
# workflow's runs answers them, each with its pull_requests list empty, as GitHub leaves it on
# many runs. A tuple of fewer than five words ends at a `-`.
runs() {
  local id sha status repository head_branch
  while [ $# -gt 0 ]; do
    id=$1 sha=$2 status=$3 repository=o/r head_branch=$branch
    shift 3
    if [ $# -gt 0 ] && [ "$1" != - ] && ! [[ $1 =~ ^[0-9]+$ ]]; then repository=$1; shift; fi
    if [ $# -gt 0 ] && [ "$1" != - ] && ! [[ $1 =~ ^[0-9]+$ ]]; then head_branch=$1; shift; fi
    [ "${1:-}" != - ] || shift
    jq -nc --argjson id "$id" --arg sha "$sha" --arg status "$status" --arg repository "$repository" \
      --arg branch "$head_branch" \
      '{id: $id, head_sha: $sha, head_branch: $branch, status: $status, event: "pull_request",
        pull_requests: [], head_repository: {full_name: $repository}}'
  done | jq -sc '{total_count: length, workflow_runs: .}'
}

# act [<script>] [<NAME=value>...]: the act (or a copy of it), run from the repository root with
# the step's variables over the defaults: this run is 103, of the new head. Its log, stdout and
# stderr together, goes to <work>/out as it runs, where the stand-in reads it at each force-cancel;
# `out` holds it after, and `status` the exit status.
act() {
  local script=$script_dir/cancel-older-heads.sh
  if [ $# -gt 0 ] && [[ $1 == */* ]]; then script=$1; shift; fi
  set +e
  (cd "$repo_root" && env PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GH_RETRY_SECONDS=0 \
    PR_NUMBER="$number" HEAD_SHA="$new" HEAD_REF="$branch" HEAD_REPOSITORY=o/r RUN_ID=103 "$@" \
    timeout 60 "$script") > "$work/out" 2>&1
  status=$?
  set -e
  out=$(cat "$work/out")
}

echo "case: the act force-cancels the unfinished runs of the older heads, and no other run"
# 105 is a late run of an older head, with a higher id than this run's; 104 waits in this head's
# group; 102 has completed.
fresh
answers pull "$(pull "$new")"
answers runs "$(runs 101 "$older" in_progress 102 "$older" completed 103 "$new" in_progress \
  104 "$new" queued 105 "$old" queued)"
act
check "the act ends green" "$(is "$status" 0)"
check "it read the pull request once, by its number" \
  "$(is "$(reads pull)/$(calls "repos/o/r/pulls/$number")" 1/1)"
check "it read ci.yaml's pull_request runs of the pull request's head branch once" \
  "$(is "$(reads runs)" 1)"
check "  as a GET with event=pull_request, branch=$branch and the newest 100" \
  "$(contains "$(cat "$work/calls")" "--method GET repos/o/r/actions/workflows/ci.yaml/runs -f event=pull_request -f branch=$branch -f exclude_pull_requests=true -f per_page=100")"
check "it read the list before the pull request" \
  "$(is "$(grep -n -m1 actions/workflows "$work/calls" | cut -d: -f1)/$(grep -n -m1 /pulls/ "$work/calls" | cut -d: -f1)" 1/2)"
check "it force-cancels the older heads' unfinished runs, 101 and the late 105" \
  "$(is "$(calls "runs/101/force-cancel")/$(calls "runs/105/force-cancel")" 1/1)"
check "and only those two" "$(is "$(calls force-cancel)" 2)"
check "each force-cancel is logged before its call" "$(is "$(sort "$work/posts" | paste -sd, -)" "101 logged,105 logged")"
check "  and after GitHub accepted it" "$(is "$(lines 'cancelled 101')/$(lines 'cancelled 105')" 1/1)"
check "it names the pull request's head and this run's" \
  "$(is "$(lines "pull request #$number: head $new of o/r:$branch; this run, 103, tests $new")" 1)"
check "it keeps this run and the other run of the current head, saying why" \
  "$(is "$(lines "keep 103 $new: the current head of the pull request")/$(lines "keep 104 $new: the current head of the pull request")" 1/1)"
check "it says nothing of the completed run" "$(is "$(contains "$out" ' 102 ')" false)"
check "it warns of nothing" "$(is "$(contains "$out" '::warning::\|::error::')" false)"

echo "case: a run of another repository's branch of the same name, or of another branch, is kept"
# The list is read by branch, which a fork's branch of the same name shares, and a run's repository
# is compared whatever its case, as GitHub compares it.
fresh
answers pull "$(pull "$new")"
answers runs "$(runs 101 "$older" in_progress fork/r - 102 "$older" queued o/r other-branch \
  103 "$new" in_progress 106 "$older" in_progress O/R -)"
act
check "the act ends green" "$(is "$status" 0)"
check "it keeps the fork's run, naming its head" \
  "$(is "$(lines "keep 101 $older: its head is fork/r:$branch, not that of the pull request")" 1)"
check "it keeps the other branch's run, naming its head" \
  "$(is "$(lines "keep 102 $older: its head is o/r:other-branch, not that of the pull request")" 1)"
check "it force-cancels the run of the same repository named in other letters, and nothing else" \
  "$(is "$(calls "runs/106/force-cancel")/$(calls force-cancel)" 1/1)"

# The fault injections. lag: the read of the pull request names the old head while this run, 103,
# tests the new one. replaced: this run, 105, tests the old head, and the read names the new one.
lag_runs=$(runs 101 "$older" in_progress 103 "$new" in_progress 105 "$old" in_progress)
replaced_runs=$(runs 101 "$older" in_progress 105 "$old" in_progress 110 "$new" queued)

echo "case: fault injection: a read of the pull request that lags the push never cancels this run"
fresh
answers pull "$(pull "$old")"
answers runs "$lag_runs"
act
check "the act ends green" "$(is "$status" 0)"
check "it never force-cancels this run, 103, whose head the read does not name" \
  "$(is "$(calls "runs/103/force-cancel")" 0)"
check "  and says it keeps it as the head of this run" "$(is "$(lines "keep 103 $new: the head of this run")" 1)"
check "it keeps the run of the head the read names" \
  "$(is "$(lines "keep 105 $old: the current head of the pull request")" 1)"
check "it force-cancels the oldest head's run alone" \
  "$(is "$(calls "runs/101/force-cancel")/$(calls force-cancel)" 1/1)"

echo "case: fault injection: a run whose head a newer push replaced never cancels the current head"
fresh
answers pull "$(pull "$new")"
answers runs "$replaced_runs"
act HEAD_SHA="$old" RUN_ID=105
check "the act ends green" "$(is "$status" 0)"
check "it never force-cancels the current head's run, 110" "$(is "$(calls "runs/110/force-cancel")" 0)"
check "  and says it keeps it as the current head" \
  "$(is "$(lines "keep 110 $new: the current head of the pull request")" 1)"
check "it keeps its own run, 105" "$(is "$(lines "keep 105 $old: the head of this run")" 1)"
check "it force-cancels the oldest head's run alone" \
  "$(is "$(calls "runs/101/force-cancel")/$(calls force-cancel)" 1/1)"

echo "case: fault injection: a head pushed between the two reads is the current head, never a stranger"
# This run, 105, tests the old head. GitHub took the push of the new head, and created its run, 110,
# just before the act listed the runs: the pull request names the old head to a read made before
# the list, and the new head to one made after it.
fresh
answers pull "$(pull "$old")"
answers pull.after-runs "$(pull "$new")"
answers runs "$replaced_runs"
act HEAD_SHA="$old" RUN_ID=105
check "the act ends green" "$(is "$status" 0)"
check "it never force-cancels the new head's run, 110" "$(is "$(calls "runs/110/force-cancel")" 0)"
check "  and keeps it as the current head" "$(is "$(lines "keep 110 $new: the current head of the pull request")" 1)"
check "it force-cancels the oldest head's run alone" \
  "$(is "$(calls "runs/101/force-cancel")/$(calls force-cancel)" 1/1)"

# closed: pull request 9800 was closed at the old head, and a later pull request of the same branch
# has a run, 120, at the new head; this run, 105, is a re-run of the closed pull request's run.
closed_runs=$(runs 101 "$older" in_progress 105 "$old" in_progress 120 "$new" in_progress)

echo "case: fault injection: a re-run of a closed pull request cancels nothing"
fresh
answers pull "$(pull "$old" o/r closed)"
answers runs "$closed_runs"
act HEAD_SHA="$old" RUN_ID=105
check "the act ends green" "$(is "$status" 0)"
check "it says the pull request is closed" "$(is "$(lines "pull request #$number is closed, so no run is cancelled")" 1)"
check "it cancels nothing, the later pull request's run 120 above all" "$(is "$(calls force-cancel)" 0)"

# broken <name> <text> <replacement>: a copy of the act, beside a copy of gh-read.sh, with the one
# place that holds the text replaced, its path in `copy`. A text the act does not hold exactly once
# fails a check, leaves `copy` empty and returns 1.
broken() {
  local root=$work/broken/$1 text rest count
  text=$(<"$script_dir/cancel-older-heads.sh")
  rest=${text//"$2"/}
  count=$(((${#text} - ${#rest}) / ${#2}))
  copy=''
  check "control $1: the act holds its guard exactly once (it holds it $count times)" "$(is "$count" 1)"
  [ "$count" = 1 ] || return 1
  mkdir -p "$root"
  printf '%s\n' "${text/"$2"/"$3"}" > "$root/cancel-older-heads.sh"
  cp "$script_dir/gh-read.sh" "$root/"
  chmod +x "$root/cancel-older-heads.sh"
  copy=$root/cancel-older-heads.sh
}
current_guard=$'    elif .head_sha == $current then\n      "keep \\(.id) \\(.head_sha): the current head of the pull request"\n'
own_guard=$'    elif .head_sha == $own then\n      "keep \\(.id) \\(.head_sha): the head of this run"\n'

echo "case: control: a copy of the act without its current-head guard cancels the current head"
if broken no-current-guard "$current_guard" ''; then
  fresh
  answers pull "$(pull "$new")"
  answers runs "$replaced_runs"
  act "$copy" HEAD_SHA="$old" RUN_ID=105
  check "the copy force-cancels the current head's run, 110, which the act spares" \
    "$(is "$(calls "runs/110/force-cancel")" 1)"
fi

echo "case: control: a copy of the act without its own-head guard cancels its own run"
if broken no-own-guard "$own_guard" ''; then
  fresh
  answers pull "$(pull "$old")"
  answers runs "$lag_runs"
  act "$copy"
  check "the copy force-cancels this run, 103, which the act spares" "$(is "$(calls "runs/103/force-cancel")" 1)"
fi

echo "case: control: a copy of the act that reads the pull request before the list cancels the new head"
if broken pull-first $'list_runs\nread_pull\n' $'read_pull\nlist_runs\n'; then
  fresh
  answers pull "$(pull "$old")"
  answers pull.after-runs "$(pull "$new")"
  answers runs "$replaced_runs"
  act "$copy" HEAD_SHA="$old" RUN_ID=105
  check "the copy force-cancels the new head's run, 110, which the act spares" \
    "$(is "$(calls "runs/110/force-cancel")" 1)"
fi

echo "case: control: a copy of the act that acts on a closed pull request cancels another one's run"
# shellcheck disable=SC2016 # the act's own text, which no shell here expands
if broken no-open-guard 'if [ "$state" != open ]; then' 'if false; then'; then
  fresh
  answers pull "$(pull "$old" o/r closed)"
  answers runs "$closed_runs"
  act "$copy" HEAD_SHA="$old" RUN_ID=105
  check "the copy force-cancels the later pull request's run, 120, which the act spares" \
    "$(is "$(calls "runs/120/force-cancel")" 1)"
fi

echo "case: a 500 the next attempt of the ladder gets past leaves the act doing its work"
fresh
answers pull "$(pull "$new")"
answers runs "$(runs 101 "$older" in_progress 103 "$new" in_progress)"
refuses pull 1 'gh: Server Error (HTTP 500)'
act
check "the act ends green" "$(is "$status" 0)"
check "it read the pull request twice" "$(is "$(reads pull)" 2)"
check "and still force-cancels the older head's run" "$(is "$(calls "runs/101/force-cancel")" 1)"

echo "case: a read of the pull request refused at every attempt cancels nothing"
fresh
answers pull "$(pull "$new")"
answers runs "$(runs 101 "$older" in_progress 103 "$new" in_progress)"
refuses pull always 'gh: Server Error (HTTP 500)'
act
check "the act fails" "$(is "$status" 1)"
check "gh-read.sh made its three attempts, after the one list" "$(is "$(reads pull)/$(reads runs)" 3/1)"
check "it cancels nothing" "$(is "$(calls force-cancel)" 0)"
check "it says UNKNOWN, naming the read" \
  "$(is "$(lines "::error::UNKNOWN: read refused: pull request #$number, at every attempt gh-read.sh made, so no run is cancelled")" 1)"

echo "case: a list of runs refused at every attempt cancels nothing"
fresh
answers pull "$(pull "$new")"
answers runs "$(runs 101 "$older" in_progress 103 "$new" in_progress)"
refuses runs always 'gh: Server Error (HTTP 502)'
act
check "the act fails" "$(is "$status" 1)"
check "gh-read.sh made its three attempts, and the act read no pull request" "$(is "$(reads runs)/$(reads pull)" 3/0)"
check "it cancels nothing" "$(is "$(calls force-cancel)" 0)"
check "it says UNKNOWN, naming the list" \
  "$(contains "$out" "^::error::UNKNOWN: read refused: ci.yaml's pull_request runs of $branch")"

echo "case: a force-cancel answered 409 warns; any other refusal fails the act, after the rest"
fresh
answers pull "$(pull "$new")"
answers runs "$(runs 101 "$older" in_progress 102 "$old" in_progress 103 "$new" in_progress 104 "$old" queued)"
echo 'gh: Cannot cancel a workflow run that is completed. (HTTP 409)' > "$work/cancel.101.words"
echo 'gh: Resource not accessible by integration (HTTP 403)' > "$work/cancel.102.words"
act
check "the act fails" "$(is "$status" 1)"
check "it warns of the 409, naming the run" \
  "$(contains "$out" '^::warning::force-cancel of run 101 was answered 409')"
check "it names the refused run in an error, with gh's words" \
  "$(contains "$out" '^::error::force-cancel of run 102 failed: gh: Resource not accessible by integration (HTTP 403)')"
check "it still force-cancels the run after them" "$(is "$(lines 'cancelled 104')" 1)"

echo "case: a list that does not hold this run says UNKNOWN, and acts on the runs it holds"
fresh
answers pull "$(pull "$new")"
answers runs "$(runs 101 "$older" in_progress)"
act
check "the act ends green" "$(is "$status" 0)"
check "it says the list does not hold this run" \
  "$(contains "$out" "^::warning::UNKNOWN: the list of ci.yaml's pull_request runs of $branch does not hold this run, 103")"
check "it force-cancels the older head's run it holds" "$(is "$(calls "runs/101/force-cancel")" 1)"

echo "case: a pull request that names no head repository cancels nothing"
fresh
answers pull "$(pull "$new" null)"
answers runs "$(runs 101 "$older" in_progress 103 "$new" in_progress)"
act
check "the act fails" "$(is "$status" 1)"
check "it says UNKNOWN, naming the missing repository" \
  "$(contains "$out" "^::error::UNKNOWN: pull request #$number names the head (no repository):$branch, where the event names o/r:$branch, so no run is cancelled")"
check "it cancels nothing" "$(is "$(calls force-cancel)" 0)"

echo "case: a pull request whose head branch is not the event's cancels nothing"
fresh
answers pull "$(pull "$new")"
answers runs "$(runs 101 "$older" in_progress o/r other-branch 103 "$new" in_progress o/r other-branch)"
act HEAD_REF=other-branch
check "the act fails" "$(is "$status" 1)"
check "it says UNKNOWN, naming both heads" \
  "$(contains "$out" "^::error::UNKNOWN: pull request #$number names the head o/r:$branch, where the event names o/r:other-branch")"
check "it cancels nothing" "$(is "$(calls force-cancel)" 0)"

for setting in HEAD_SHA=cccc PR_NUMBER= RUN_ID=abc HEAD_REF= HEAD_REPOSITORY=o; do
  echo "case: an input that is no SHA, number, run id, branch or owner/name is refused before any call ($setting)"
  fresh
  answers pull "$(pull "$new")"
  act "$setting"
  check "the act fails" "$(is "$status" 1)"
  check "it makes no call" "$(is "$(wc -l < "$work/calls" | tr -d ' ')" 0)"
  check "it says UNKNOWN, naming the input" "$(contains "$out" "^::error::UNKNOWN: ${setting%%=*} ")"
done

# The workflow row: the one step of ci.yaml whose `run:` calls cancel-older-heads.sh, run as
# GitHub's runner runs it on a pull request's run. CI_YAML names another copy of ci.yaml, for the
# check that a copy whose step runs `true` in place of the act, or hands it no head, fails.
ci_yaml=${CI_YAML:-$repo_root/.github/workflows/ci.yaml}
# shellcheck disable=SC2034 # the workflow test library reads it
act_script=cancel-older-heads.sh
# shellcheck source=.github/scripts/cancel-started-act-workflow-test-lib.sh
source "$script_dir/cancel-started-act-workflow-test-lib.sh"

echo "case: workflow: the step that ci.yaml runs on a pull request force-cancels the older head's run"
fresh
answers pull "$(pull "$new")"
answers runs "$(runs 101 "$older" in_progress 103 "$new" in_progress)"
run_step "$ci_yaml" pull_request GITHUB_EVENT_NAME=pull_request GITHUB_RUN_ID=103 GITHUB_REPOSITORY=o/r \
  github.event.pull_request.number="$number" github.event.pull_request.head.sha="$new" \
  github.event.pull_request.head.ref="$branch" github.event.pull_request.head.repo.full_name=o/r
check "the step ends green" "$(is "$status" 0)"
check "it read the pull request by the number the event names" "$(is "$(calls "repos/o/r/pulls/$number")" 1)"
check "it makes one write, the force-cancel of the older head's run" \
  "$(is "$(calls "runs/101/force-cancel")/$(calls force-cancel)" 1/1)"

summary "cancel-older-heads.sh: the runs it cancels and spares, its controls, its refusals and the ci.yaml step"
