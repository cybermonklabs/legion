#!/usr/bin/env bash
# Starts .github/workflows/private-names.yaml's scan on every open pull request into main that no
# Legion daemon tracks, or that is approved, and whose head carries no `private-names` check run, so
# none is held out of the merge queue once main's ruleset requires that check. Only a
# pull_request_target event posts the check on a head (opened, synchronize, reopened,
# ready_for_review, and an edit that changes the base into main), so a pull request that saw none of
# those since the workflow merged has no `private-names` row, and a required check with no row never
# passes.
#
# The start is a change of the base away from main and back: the return into main runs the scan
# once (an edit of the title or the body runs only the text check, under `pr-title`), and neither
# change runs ci.yaml. The other base is a branch the sweep makes at main's tip before its first
# change and deletes at its end (--temporary-base, default private-names-sweep/base; making it is a
# push, which starts ci-results-push.yaml once). Where that branch exists the sweep stops before any
# change, so it moves no pull request onto a branch it did not make. Each change sends the base
# alone, so the title and the body keep their bytes. A change away that fails with no refusal
# (HTTP 4xx) may have landed, so the base is set back all the same; a return that fails is tried
# once more, and one that fails again is named and its temporary base kept, as under an interrupt
# between the two changes, since deleting a pull request's base closes it.
#
# The change away runs pr-title.yaml on the merge into the temporary base, and its job skips a
# change of the base alone, so it posts no `pr-title` row; but while that run is queued or running,
# the repair helper would defer at it and never reach an older failed or cancelled row behind it,
# and pr-title-repair.yaml never takes a skipped run. So before each change away, after the read
# just before it, the sweep runs the repair helper of tools/ci/cmd/pr-title-repair, `edit repair
# --repo --pull-request --head --keep-calls <floor> --apply` with no --edited-at (the helper reads
# the newest title or body edit from the live history; a change of base is none), which re-runs
# the head's newest pr-title.yaml run only where it failed or was cancelled before a newer text
# edit, and prints its outcome. One still running is deferred:
# .github/workflows/pr-title-repair.yaml takes it when it ends. The helper runs as `go -C
# <repository root>/tools run ./ci/cmd/pr-title-repair`, or as the executable --repair-helper
# names (a wrapper that supplies a credential), from one fixed argument vector.
#
# It passes over a pull request from a fork, whose head the workflow skips (it posts no
# `private-names` there), a draft, which `ready_for_review` starts the workflow for, one in the merge
# queue, which a change of base would take out of it, and one whose review decision is not APPROVED
# on a branch a Legion daemon tracks (`packages/daemon/internal/claim/branch.go#BranchIssue`,
# TRACKED below): an issue's own, `legion/<KEY>`, or a task's, `legion/<KEY>.<slug>` at the first
# give of its slug and `legion/<KEY>.<slug>.<give>` at a later one. A new check run on such a head
# wakes or messages that issue's Legion roles, and the pull request takes the check at the push that
# answers its review. An approved one is moved all the same: main keeps an approval across pushes
# (`dismiss_stale_reviews_on_push` is false), and nothing else would start the check on its head
# before the merge. A tracked pull request approved after a sweep, with no push since the workflow
# merged, takes the check from the next run of the sweep, which moves only heads still without
# one: run it again until its --dry-run would move none. A head that carries a `private-names`
# check run of any state is passed over too: a failed one is a finding, not a missing row. The
# check runs read are those of the head's first SUITES GitHub Actions check suites (app 15368).
# Each pull request is read again just before its change, and passed over by the same rules, or
# where it is no longer open into main or its head is not the one listed.
#
# The listing is GraphQL, PAGE (10) pull requests a call, so a sweep of 480 open pull requests reads
# them in 48 calls. A larger page is refused live: 50 pull requests with 50 check suites each failed
# with "Resource limits for this query exceeded" on every try, and pages of 25 failed on the 13th
# page, where pages of 10 read every pull request. A page that fails with that answer or a server
# error (HTTP 5xx) is asked again after SWEEP_RETRY_SECONDS (default 20), up to RETRIES times in
# all, before it is UNKNOWN. --pull-request <number> reads that one pull request instead, and keeps
# every rule above.
#
# A pull request costs at least two REST calls, its two changes of base, and the helper's as many
# as it needs. The sweep reads X-RateLimit-Remaining and X-RateLimit-Limit off each REST answer and
# the `rate` the helper reports, passes the floor to the helper, and changes no base unless the
# calls left, less that change and its restoration, stay at or over SWEEP_KEEP_CALLS (a whole
# number; default a third of the limit): the REST budget is shared by every session the token
# serves. Otherwise it stops, naming the pull requests it left. A call GitHub refuses with 403 or
# 429, a spent budget or a secondary limit, stops it the same way. SWEEP_PAUSE_SECONDS (default 1)
# is the wait before each change, each repair, and the making and deleting of the branch, which
# keeps the run under GitHub's secondary limit on requests that create content (80 a minute).
#
# Usage: GH_REPO=<owner>/<repo> .github/scripts/private-names-sweep.sh [--dry-run]
#   [--pull-request <number>] [--temporary-base <branch>] [--repair-helper <executable>]
# --dry-run lists the pull requests it would move and calls no REST endpoint and no helper. gh needs
# a token that can read pull requests and checks and, without --dry-run, write pull requests and
# branches; the helper's own needs are its own.
#
# A read that fails, a page that holds no list or that says more follow and names no cursor, a head
# whose last commit is not the head, an answer or a helper outcome that carries no budget, or a
# listing short of the total GitHub reports is UNKNOWN, never passed over as carrying the check:
# all but the last stop the sweep, the last is named at the end with exit 1. A pull request that
# could not be read or moved, or set back to main, and a pr-title.yaml row the helper did not
# repair, refused or failed on, is named, the sweep goes on, and it exits 1 at the end. The last
# line counts what it listed and what it did with each, so a listing of none says 0.
#
# Run it with --dry-run before main's ruleset requires `private-names`, and without it right after.
# Its tests are private-names-sweep.test.sh.
set -euo pipefail

repo=${GH_REPO:?GH_REPO must name the repository as owner/repo}
usage="private-names-sweep: usage: GH_REPO=<owner>/<repo> $0 [--dry-run] [--pull-request <number>] [--temporary-base <branch>] [--repair-helper <executable>]"
dry_run=no only='' temp_base=private-names-sweep/base helper_path=''
while [ $# -gt 0 ]; do
  if [ "$1" = --dry-run ]; then
    dry_run=yes
    shift
    continue
  fi
  if [ $# -lt 2 ]; then
    echo "$usage" >&2
    exit 2
  fi
  case $1 in
    --pull-request) only=$2 ;;
    --temporary-base) temp_base=$2 ;;
    --repair-helper) helper_path=$2 ;;
    *)
      echo "$usage" >&2
      exit 2
      ;;
  esac
  shift 2
done
if [ -n "$only" ] && ! [[ $only =~ ^[1-9][0-9]*$ ]]; then
  echo "private-names-sweep: --pull-request must be a pull request's number, not '$only'" >&2
  exit 2
fi
if [ "$temp_base" = main ] || ! [[ $temp_base =~ ^[A-Za-z0-9][A-Za-z0-9._/-]*$ ]] || [[ $temp_base == *..* ]]; then
  echo "private-names-sweep: --temporary-base must name a branch other than main, not '$temp_base'" >&2
  exit 2
fi
if [ -n "$helper_path" ] && ! { [ -f "$helper_path" ] && [ -x "$helper_path" ]; }; then
  echo "private-names-sweep: --repair-helper must name an executable file, not '$helper_path'" >&2
  exit 2
fi
if [ -n "$helper_path" ]; then
  helper=("$helper_path")
else
  helper=(go -C "$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)/tools" run ./ci/cmd/pr-title-repair)
fi
pause=${SWEEP_PAUSE_SECONDS:-1}
retry_wait=${SWEEP_RETRY_SECONDS:-20}
keep=${SWEEP_KEEP_CALLS:-}
if [ -n "$keep" ] && ! [[ $keep =~ ^[0-9]+$ ]]; then
  echo "private-names-sweep: SWEEP_KEEP_CALLS must be a whole number of REST calls, not '$keep'" >&2
  exit 2
fi
CHECK=private-names
ACTIONS_APP=15368
# TRACKED: a branch a Legion daemon tracks (`packages/daemon/internal/claim/branch.go#BranchTask`):
# legion/ and an issue key (`packages/daemon/internal/claim/token.go#issueKey`), then for a task a
# dot and its slug, then for a later give of that slug a dot and the give, 2 or more with no leading
# zero. Its second group is the slug, and a branch whose slug is one of NOT_SLUGS is no task's:
# those are the words of a slug's shape that no slug may be
# (`packages/daemon/internal/claim/branch.go#notSlugs`).
TRACKED='^legion/[A-Z][A-Z0-9]*-[0-9]+(\.([a-z0-9][a-z0-9-]{0,39})(\.([2-9]|[1-9][0-9]+))?)?$'
NOT_SLUGS='^(lock|removing|join)$'
SUITES=50
PAGE=10
RETRIES=3

work=$(mktemp -d)
temp_made=no
stranded=()
pending=''

# drop_temp_base: deletes the temporary base, unless a pull request still stands on it; fails,
# naming why, where it is kept.
drop_temp_base() {
  temp_made=no
  if [ ${#stranded[@]} -gt 0 ]; then
    echo "::error::private-names-sweep: kept $temp_base, still the base of ${stranded[*]}: set each one's base to main, then delete the branch" >&2
    return 1
  fi
  sleep "$pause"
  if ! gh api --method DELETE "repos/$repo/git/refs/heads/$temp_base" > /dev/null 2> "$work/error"; then
    echo "::error::private-names-sweep: $temp_base could not be deleted ($(head -n 1 "$work/error")); delete it by hand" >&2
    return 1
  fi
  echo "private-names-sweep: deleted $temp_base"
}

# shellcheck disable=SC2329 # the EXIT trap runs it (ShellCheck 0.11 misses that before a last `exit`)
finish() {
  local status=$?
  if [ "$temp_made" = yes ] && ! drop_temp_base; then
    status=1
  fi
  rm -rf "$work"
  exit "$status"
}
trap finish EXIT

# left: the pull requests a stop leaves unswept, for its message.
left() { [ -z "$pending" ] || printf '; left unswept: %s' "$pending"; }

unknown() {
  echo "::error::private-names-sweep: UNKNOWN: $*$(left)" >&2
  exit 1
}

# refused <file holding gh's error output> <what was asked>: stops the sweep when GitHub refused
# the call with 403 or 429, as the budget floor does, and does nothing otherwise.
refused() {
  if grep -q -E 'HTTP (403|429)' "$1"; then
    echo "::error::private-names-sweep: stopped: GitHub refused $2 with $(grep -o -E 'HTTP (403|429)' "$1" | head -n 1), a spent budget or a secondary limit; run the sweep again after the reset$(left)" >&2
    exit 1
  fi
}

# take_budget <remaining> <limit>: sets `remaining` and `limit`; fails where either is no whole
# number.
take_budget() {
  [[ $1 =~ ^[0-9]+$ && $2 =~ ^[0-9]+$ ]] || return 1
  remaining=$1 limit=$2
}

# budget_of <answer of gh api --include>: sets `remaining` and `limit` from its headers; fails where
# it carries either not.
budget_of() {
  local r l
  tr -d '\r' < "$1" > "$work/headers"
  r=$(awk -F': *' 'tolower($1) == "x-ratelimit-remaining" { print $2; exit }' "$work/headers")
  l=$(awk -F': *' 'tolower($1) == "x-ratelimit-limit" { print $2; exit }' "$work/headers")
  take_budget "$r" "$l"
}

# budget_or_unknown <the call> <what came of it>: budget_of the last answer ($work/answer); where
# that carries no budget, the sweep stops UNKNOWN, naming the call and what came of it.
budget_or_unknown() {
  budget_of "$work/answer" ||
    unknown "$1 answered no X-RateLimit-Remaining or X-RateLimit-Limit, so the budget left is unknown and $2"
}

# body_of <answer of gh api --include>: its JSON body, the lines after the headers.
body_of() { tr -d '\r' < "$1" | awk 'body; /^$/ { body = 1 }'; }

# floor_now: sets `floor`, the calls kept for other sessions: SWEEP_KEEP_CALLS, or a third of the
# limit GitHub last reported.
floor_now() { floor=${keep:-$((limit / 3))}; }

# room <calls>: whether the calls GitHub last reported left, less <calls>, stay at or over the
# floor, which it sets.
room() {
  floor_now
  [ $((remaining - $1)) -ge "$floor" ]
}

# stop <where> <what the calls would buy>: stops the sweep at the floor.
stop() {
  echo "::error::private-names-sweep: stopped $1: $remaining of the $limit REST calls of this hour are left, and $2 would take them under the $floor kept for other sessions; run the sweep again after the reset$(left)" >&2
  exit 1
}

fields="number state baseRefName isDraft isCrossRepository isInMergeQueue headRefName headRefOid reviewDecision
        commits(last: 1) { nodes { commit { oid
          checkSuites(first: $SUITES, filterBy: {appId: $ACTIONS_APP}) { nodes { checkRuns(filterBy: {checkName: \"$CHECK\"}, first: 1) { totalCount } } }
        } } }"
read -r -d '' list_query << GRAPHQL || true
query(\$owner: String!, \$repo: String!, \$after: String) {
  repository(owner: \$owner, name: \$repo) {
    pullRequests(states: OPEN, baseRefName: "main", first: $PAGE, after: \$after) {
      totalCount
      pageInfo { hasNextPage endCursor }
      nodes { $fields }
    }
  }
}
GRAPHQL
read -r -d '' one_query << GRAPHQL || true
query(\$owner: String!, \$repo: String!, \$number: Int!) {
  repository(owner: \$owner, name: \$repo) { pullRequest(number: \$number) { $fields } }
}
GRAPHQL

# One line a pull request: its number, its head sha, `same` or `fork`, `draft` or `ready`, its head
# branch, its review decision (`none` for none), the sha its last commit holds, how many of the
# check runs of its first SUITES Actions check suites are named CHECK, `queued` or `unqueued`, its
# state and its base.
row='[.number, .headRefOid, (if .isCrossRepository then "fork" else "same" end),
  (if .isDraft then "draft" else "ready" end), .headRefName, (.reviewDecision // "none"),
  (.commits.nodes[0].commit.oid // "none"), ([.commits.nodes[0].commit.checkSuites.nodes[]?.checkRuns.totalCount] | add // 0),
  (if .isInMergeQueue then "queued" else "unqueued" end), (.state // "none"), (.baseRefName // "none")] | @tsv'

# read_pull <number>: reads one pull request into $work/pull as one line of that form; fails, with
# the reason in $work/error.
read_pull() {
  gh api graphql -f query="$one_query" -F owner="${repo%%/*}" -F repo="${repo#*/}" -F number="$1" \
    > "$work/one.json" 2> "$work/error" || return 1
  if ! jq -r ".data.repository.pullRequest | select(type == \"object\") | $row" "$work/one.json" > "$work/pull" 2> /dev/null ||
    ! [ -s "$work/pull" ]; then
    echo "GitHub answered with no pull request #$1" > "$work/error"
    return 1
  fi
}

# classify <line> [head]: reads a line of that form into its fields, and sets `why` to what passes
# the pull request over, or to nothing: changed (not open into main, or a head other than [head]),
# fork, draft, queued, tracked (on a tracked branch, not approved) or carried.
classify() {
  local LC_ALL=C # BranchTask's issue key and task slug use ASCII ranges, in every caller's locale.
  IFS=$'\t' read -r number sha origin state branch decision oid runs queue pr_state base <<< "$1"
  why='' on_tracked=no
  if [[ $branch =~ $TRACKED ]] && ! [[ ${BASH_REMATCH[2]} =~ $NOT_SLUGS ]]; then
    on_tracked=yes
  fi
  if [ "$pr_state" != OPEN ] || [ "$base" != main ] || [ "$sha" != "${2:-$sha}" ]; then
    why=changed
  elif [ "$origin" = fork ]; then
    why=fork
  elif [ "$state" = draft ]; then
    why=draft
  elif [ "$queue" = queued ]; then
    why=queued
  elif [ "$on_tracked" = yes ] && [ "$decision" != APPROVED ]; then
    why=tracked
  elif [ "$runs" -gt 0 ]; then
    why=carried
  fi
}

listed=0 forks=0 drafts=0 queued=0 tracked=0 carried=0 changed=0 swept=0 approved=0
repaired=0 untouched=0 deferred=0
failed=() unrepaired=() candidates=() numbers=()

pass_over() {
  case $why in
    changed) changed=$((changed + 1)) ;;
    fork) forks=$((forks + 1)) ;;
    draft) drafts=$((drafts + 1)) ;;
    queued) queued=$((queued + 1)) ;;
    tracked) tracked=$((tracked + 1)) ;;
    carried) carried=$((carried + 1)) ;;
  esac
}

: > "$work/pulls"
total=''
if [ -n "$only" ]; then
  if ! read_pull "$only"; then
    refused "$work/error" "the read of #$only"
    unknown "#$only of $repo could not be read ($(head -n 1 "$work/error")), so none was moved"
  fi
  classify "$(cat "$work/pull")"
  if [ "$pr_state" = OPEN ] && [ "$base" = main ]; then
    cp "$work/pull" "$work/pulls"
    total=1
  else
    echo "private-names-sweep: #$only is not an open pull request into main (state $pr_state, base $base), so it was passed over"
    total=0
  fi
else
  after=()
  while :; do
    for ((try = 1; ; try++)); do
      if gh api graphql -f query="$list_query" -F owner="${repo%%/*}" -F repo="${repo#*/}" "${after[@]}" \
        > "$work/page.json" 2> "$work/error"; then
        break
      fi
      if [ "$try" -lt "$RETRIES" ] && grep -q -E 'Resource limits for this query exceeded|HTTP 5[0-9][0-9]' "$work/error"; then
        echo "private-names-sweep: a page of the listing failed ($(head -n 1 "$work/error")); asking again in ${retry_wait}s (try $((try + 1)) of $RETRIES)" >&2
        sleep "$retry_wait"
        continue
      fi
      unknown "the open pull requests into main of $repo could not be listed ($(head -n 1 "$work/error"), try $try of $RETRIES), so none was moved"
    done
    if ! jq -e '.data.repository.pullRequests | (.nodes | type) == "array" and (.totalCount | type) == "number"' \
      "$work/page.json" > /dev/null; then
      unknown "GitHub answered the listing of $repo's open pull requests with no list, so none was moved"
    fi
    jq -r ".data.repository.pullRequests.nodes[] | $row" "$work/page.json" >> "$work/pulls"
    total=$(jq -r '.data.repository.pullRequests.totalCount' "$work/page.json")
    [ "$(jq -r '.data.repository.pullRequests.pageInfo.hasNextPage' "$work/page.json")" = true ] || break
    cursor=$(jq -r '.data.repository.pullRequests.pageInfo.endCursor // empty' "$work/page.json")
    [ -n "$cursor" ] || unknown "a page of $repo's open pull requests says more follow and names no cursor, so none was moved"
    after=(-f after="$cursor")
  done
fi

while IFS= read -r line; do
  listed=$((listed + 1))
  classify "$line"
  if [ -n "$why" ]; then
    pass_over
    continue
  fi
  [ "$oid" = "$sha" ] || unknown "#$number's last commit read $oid, not its head $sha, so the sweep stopped there"
  if [ "$dry_run" = yes ]; then
    echo "private-names-sweep: would move #$number to $temp_base and back (head $sha carries no $CHECK check run)"
    swept=$((swept + 1))
    [ "$on_tracked" = no ] || approved=$((approved + 1))
    continue
  fi
  candidates+=("$line")
  numbers+=("#$number")
done < "$work/pulls"

if [ ${#candidates[@]} -gt 0 ]; then
  pending=${numbers[*]}
  if ! gh api --include "repos/$repo/git/ref/heads/main" > "$work/answer" 2> "$work/error"; then
    refused "$work/error" "the read of main's tip"
    unknown "main's tip could not be read ($(head -n 1 "$work/error")), so no base was changed"
  fi
  budget_or_unknown "the read of main's tip" "no base was changed"
  tip=$(body_of "$work/answer" | jq -r '.object.sha // empty' 2> /dev/null || true)
  [[ $tip =~ ^[0-9a-f]{40}$ ]] || unknown "the read of main's tip named no commit, so no base was changed"
  room 3 || stop "before it made $temp_base" "making it, one change of base and its restoration"
  sleep "$pause"
  if ! gh api --include --method POST "repos/$repo/git/refs" -f ref="refs/heads/$temp_base" -f sha="$tip" \
    > "$work/answer" 2> "$work/error"; then
    refused "$work/error" "the making of $temp_base"
    echo "::error::private-names-sweep: $temp_base could not be made at main's tip $tip ($(head -n 1 "$work/error")), so no base was changed: the sweep moves pull requests only onto a branch it made, so delete a $temp_base an earlier sweep left, or pass another --temporary-base$(left)" >&2
    exit 1
  fi
  temp_made=yes
  echo "private-names-sweep: made $temp_base at main's tip $tip"
  budget_or_unknown "the making of $temp_base" "no base was changed"

  for ((i = 0; i < ${#candidates[@]}; i++)); do
    pending=${numbers[*]:i}
    classify "${candidates[i]}"
    listed_sha=$sha
    if ! read_pull "$number"; then
      refused "$work/error" "the read of #$number"
      echo "::error::private-names-sweep: #$number could not be read ($(head -n 1 "$work/error")), so its base was not changed and its head $listed_sha still carries no $CHECK check run" >&2
      failed+=("#$number")
      continue
    fi
    classify "$(cat "$work/pull")" "$listed_sha"
    if [ -n "$why" ]; then
      pass_over
      echo "private-names-sweep: passed over #$number at its read before the change: $why (state $pr_state, base $base, head $sha, $queue)"
      continue
    fi
    [ "$oid" = "$sha" ] || unknown "#$number's last commit read $oid, not its head $sha, so the sweep stopped there"

    # The repair comes first: a run the change away starts would defer it while queued or running.
    floor_now
    sleep "$pause"
    helper_status=0
    "${helper[@]}" edit repair --repo "$repo" --pull-request "$number" --head "$sha" --keep-calls "$floor" --apply \
      > "$work/repair.json" 2> "$work/repair.error" || helper_status=$?
    result='' reason='' r='' l=''
    if [ "$helper_status" -eq 0 ]; then
      IFS=$'\x1f' read -r result reason r l <<< "$(jq -r '[.result, .reason, .rate.remaining, .rate.limit] |
        map(. // "" | tostring) | join("\u001f")' "$work/repair.json" 2> /dev/null || true)"
    fi
    if [ -z "$result" ]; then
      result=failed reason="the helper exited $helper_status with no outcome ($(head -n 1 "$work/repair.error"))"
    fi
    echo "private-names-sweep: #$number's pr-title.yaml row: $result: $reason"
    case $result in
      repaired | already-handled) repaired=$((repaired + 1)) ;;
      legacy-passed | no-legacy-run) untouched=$((untouched + 1)) ;;
      deferred) deferred=$((deferred + 1)) ;;
      *) unrepaired+=("#$number $result") ;;
    esac
    take_budget "$r" "$l" ||
      unknown "the repair helper reported no budget after #$number, so the budget left is unknown and the sweep stopped"

    room 2 || stop "before #$number" "its change of base and the restoration"
    sleep "$pause"
    away=yes
    # Stranded until it stands on main again: an interrupt before then keeps the temporary base.
    stranded+=("#$number")
    if ! gh api --include --method PATCH "repos/$repo/pulls/$number" -f base="$temp_base" > "$work/answer" 2> "$work/error"; then
      if grep -q -E 'HTTP 4[0-9][0-9]' "$work/error"; then
        unset 'stranded[-1]'
        refused "$work/error" "#$number's change of base to $temp_base"
        echo "::error::private-names-sweep: GitHub refused #$number's change of base to $temp_base ($(head -n 1 "$work/error")), so its base is main and its head $sha still carries no $CHECK check run" >&2
        failed+=("#$number")
        continue
      fi
      away=no
      cp "$work/error" "$work/away-error"
    fi
    for try in 1 2; do
      sleep "$pause"
      if gh api --include --method PATCH "repos/$repo/pulls/$number" -f base=main > "$work/answer" 2> "$work/error"; then
        back=yes
        break
      fi
      back=no
      echo "private-names-sweep: #$number's return to main failed ($(head -n 1 "$work/error")), try $try of 2" >&2
    done
    if [ "$back" = no ]; then
      echo "::error::private-names-sweep: #$number's base could not be set back to main ($(head -n 1 "$work/error")): it is still $temp_base; set it to main by hand" >&2
      refused "$work/error" "#$number's return to main"
      continue
    fi
    unset 'stranded[-1]'
    pending=${numbers[*]:i+1}
    if [ "$away" = no ]; then
      echo "::error::private-names-sweep: #$number's change of base to $temp_base failed ($(head -n 1 "$work/away-error")), and its base was set back to main; whether its head $sha took the $CHECK check is unknown, so run the sweep again" >&2
      failed+=("#$number")
      budget_or_unknown "#$number's change of base" "the sweep stopped"
      continue
    fi
    swept=$((swept + 1))
    [ "$on_tracked" = no ] || approved=$((approved + 1))
    head=$(body_of "$work/answer" | jq -r '.head.sha // empty' 2> /dev/null || true)
    head=${head:-$sha}
    echo "private-names-sweep: moved #$number to $temp_base and back to main, which starts $CHECK on head $head"
    [ "$head" = "$sha" ] || echo "private-names-sweep: #$number's head moved from $sha to $head after its read; the return to main scans $head"
    budget_or_unknown "#$number's change of base" "the sweep stopped"
  done
  pending=''
fi

status=0
if [ "$temp_made" = yes ] && ! drop_temp_base; then
  status=1
fi
if [ "$dry_run" = yes ]; then did="would move to the temporary base and back"; else did="moved to the temporary base and back"; fi
summary="$listed open pull requests into main listed: $forks from forks, $drafts drafts, $queued in the merge queue and"
summary+=" $tracked not yet approved on a branch a Legion daemon tracks passed over, $carried already carry a"
summary+=" $CHECK check run, $changed changed since the listing, $swept $did, $approved of them approved on a tracked branch"
if [ ${#failed[@]} -gt 0 ]; then
  summary+=", ${#failed[@]} could not be moved (${failed[*]})"
  status=1
fi
if [ ${#stranded[@]} -gt 0 ]; then
  summary+=", ${#stranded[@]} could not be moved back to main (${stranded[*]})"
  status=1
fi
if [ "$dry_run" = no ]; then
  summary+="; of their pr-title.yaml rows $repaired repaired, $untouched needed no repair, $deferred were still running"
  if [ ${#unrepaired[@]} -gt 0 ]; then
    printf -v list '%s, ' "${unrepaired[@]}"
    summary+=", ${#unrepaired[@]} were not repaired (${list%, })"
    status=1
  fi
fi
if [ "$listed" != "$total" ]; then
  echo "::error::private-names-sweep: UNKNOWN: listed $listed of the $total open pull requests GitHub counts, since the list changed while it was read; run the sweep again" >&2
  status=1
fi
echo "private-names-sweep: $summary"
exit "$status"
