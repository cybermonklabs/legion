#!/usr/bin/env bash
# Starts .github/workflows/private-names.yaml on every open pull request into main that no Legion
# daemon tracks, or that is approved, and whose head carries no `private-names` check run, so none
# is held out of the merge queue once main's ruleset requires that check. Only a pull_request_target
# event posts the check on a head (opened, synchronize, reopened, ready_for_review, edited), so a
# pull request that saw none of those since the workflow merged has no `private-names` row, and a
# required check with no row never passes.
#
# The start is a body edit, the cheapest event the workflow takes: an `edited` event runs that
# workflow and pr-title.yaml, not
# ci.yaml, so no suite runs again and no pull request leaves the queue. Each edit changes the body
# exactly once: it appends MARKER, an HTML comment a reader of the rendered page does not see, after
# a blank line, or removes it where the body already ends with it, so a second sweep of a pull
# request whose run never started changes its body back. The body is read again just before its
# edit, so an edit a person made since the listing is kept.
#
# It passes over a pull request from a fork, whose head the workflow skips (it posts no
# `private-names` there), a draft, which `ready_for_review` starts the workflow for, and one on a
# `legion/<KEY>` branch, the one shape of branch a Legion daemon tracks
# (`packages/daemon/internal/claim/branch.go#BranchIssue`), whose review decision is not APPROVED: a
# new check run on such a head wakes or messages that issue's Legion roles, and the pull request
# takes the check at the push or edit that answers its review. An approved one is edited all the
# same: main keeps an approval across pushes (`dismiss_stale_reviews_on_push` is false), and
# nothing else would start the check on its head before the merge. A tracked pull request approved
# after a sweep, with no push since the workflow merged, takes the check from the next run of the
# sweep, which edits only heads still without one: run it again until its --dry-run would edit
# none. A head that carries a `private-names` check run of any state is passed over too: a failed
# one is a finding, not a missing row. The check runs read are those of the head's first SUITES
# GitHub Actions check suites (app 15368).
#
# The listing is GraphQL, PAGE (10) pull requests a call, so a sweep of 480 open pull requests reads
# them in 48 calls. A larger page is refused live: 50 pull requests with 50 check suites each failed
# with "Resource limits for this query exceeded" on every try, and pages of 25 failed on the 13th
# page, where pages of 10 read every pull request. A page that fails with that answer or a server
# error (HTTP 5xx) is asked again after SWEEP_RETRY_SECONDS (default 20), up to RETRIES times in
# all, before it is UNKNOWN.
#
# Each edit costs two REST calls. The sweep reads X-RateLimit-Remaining and X-RateLimit-Limit off
# each edit's own answer and stops, naming what it left, when fewer than SWEEP_KEEP_CALLS remain
# (a whole number; default a third of the limit): the REST budget is shared by every session the
# token serves. A read or an edit GitHub refuses with 403 or 429, a spent budget or a secondary
# limit, stops it the same way. SWEEP_PAUSE_SECONDS (default 1) is the wait after each edit, which
# keeps the run under GitHub's secondary limit on requests that create content (80 a minute).
#
# Usage: GH_REPO=<owner>/<repo> .github/scripts/private-names-sweep.sh [--dry-run]
# --dry-run lists the pull requests it would edit and edits none. gh needs a token that can read
# pull requests and checks and, without --dry-run, write pull requests.
#
# A read that fails, a page that holds no list or that says more follow and names no cursor, a head
# whose last commit is not the head, an edit whose answer carries no budget, or a listing short of
# the total GitHub reports is UNKNOWN, never passed over as carrying the check: all but the last
# stop the sweep, the last is named at the end with exit 1. Any other failed edit is named, the
# sweep goes on, and it exits 1 at the end. The last line counts what it listed and what it did with
# each, so a listing of none says 0.
#
# Run it with --dry-run before main's ruleset requires `private-names`, and without it right after.
# Its tests are private-names-sweep.test.sh.
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail

repo=${GH_REPO:?GH_REPO must name the repository as owner/repo}
usage="private-names-sweep: usage: GH_REPO=<owner>/<repo> $0 [--dry-run]"
dry_run=no
if [ $# -gt 1 ] || { [ $# -eq 1 ] && [ "$1" != --dry-run ]; }; then
  echo "$usage" >&2
  exit 2
fi
[ $# -eq 1 ] && dry_run=yes
pause=${SWEEP_PAUSE_SECONDS:-1}
retry_wait=${SWEEP_RETRY_SECONDS:-20}
keep=${SWEEP_KEEP_CALLS:-}
if [ -n "$keep" ] && ! [[ $keep =~ ^[0-9]+$ ]]; then
  echo "private-names-sweep: SWEEP_KEEP_CALLS must be a whole number of REST calls, not '$keep'" >&2
  exit 2
fi
MARKER='<!-- private-names: a sweep edited this body to start the private-names check -->'
CHECK=private-names
ACTIONS_APP=15368
TRACKED='^legion/[A-Z][A-Z0-9]*-[0-9]+$'
SUITES=50
PAGE=10
RETRIES=3

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

unknown() {
  { printf '%s' "private-names-sweep: UNKNOWN: $*" | ci_log_command error || exit "$?"; }
  exit 1
}

# refused <file holding gh's error output> <what was asked>: stops the sweep when GitHub refused
# the call with 403 or 429, as the budget floor does, and does nothing otherwise.
refused() {
  if grep -q -E 'HTTP (403|429)' "$1"; then
    { printf '%s' "private-names-sweep: stopped: GitHub refused $2 with $(grep -o -E 'HTTP (403|429)' "$1" | head -n 1), a spent budget or a secondary limit; run the sweep again after the reset" | ci_log_command error || exit "$?"; }
    exit 1
  fi
}

read -r -d '' query << GRAPHQL || true
query(\$owner: String!, \$repo: String!, \$after: String) {
  repository(owner: \$owner, name: \$repo) {
    pullRequests(states: OPEN, baseRefName: "main", first: $PAGE, after: \$after) {
      totalCount
      pageInfo { hasNextPage endCursor }
      nodes {
        number isDraft isCrossRepository headRefName headRefOid reviewDecision
        commits(last: 1) { nodes { commit { oid
          checkSuites(first: $SUITES, filterBy: {appId: $ACTIONS_APP}) { nodes { checkRuns(filterBy: {checkName: "$CHECK"}, first: 1) { totalCount } } }
        } } }
      }
    }
  }
}
GRAPHQL

# One line a pull request: its number, its head sha, `same` or `fork`, `draft` or `ready`, its head
# branch, its review decision (`none` for none), the sha its last commit holds, and how many of the
# check runs of its first SUITES Actions check suites are named CHECK.
: > "$work/pulls"
after=() total=''
while :; do
  for ((try = 1; ; try++)); do
    if gh api graphql -f query="$query" -F owner="${repo%%/*}" -F repo="${repo#*/}" "${after[@]}" \
      > "$work/page.json" 2> "$work/error"; then
      break
    fi
    if [ "$try" -lt "$RETRIES" ] && grep -q -E 'Resource limits for this query exceeded|HTTP 5[0-9][0-9]' "$work/error"; then
      echo "private-names-sweep: a page of the listing failed ($(head -n 1 "$work/error")); asking again in ${retry_wait}s (try $((try + 1)) of $RETRIES)" >&2
      sleep "$retry_wait"
      continue
    fi
    unknown "the open pull requests into main of $repo could not be listed ($(head -n 1 "$work/error"), try $try of $RETRIES), so none was edited"
  done
  if ! jq -e '.data.repository.pullRequests | (.nodes | type) == "array" and (.totalCount | type) == "number"' \
    "$work/page.json" > /dev/null; then
    unknown "GitHub answered the listing of $repo's open pull requests with no list, so none was edited"
  fi
  jq -r '.data.repository.pullRequests.nodes[] | [.number, .headRefOid,
    (if .isCrossRepository then "fork" else "same" end), (if .isDraft then "draft" else "ready" end),
    .headRefName, (.reviewDecision // "none"), (.commits.nodes[0].commit.oid // ""),
    ([.commits.nodes[0].commit.checkSuites.nodes[]?.checkRuns.totalCount] | add // 0)] | @tsv' \
    "$work/page.json" >> "$work/pulls"
  total=$(jq -r '.data.repository.pullRequests.totalCount' "$work/page.json")
  [ "$(jq -r '.data.repository.pullRequests.pageInfo.hasNextPage' "$work/page.json")" = true ] || break
  cursor=$(jq -r '.data.repository.pullRequests.pageInfo.endCursor // empty' "$work/page.json")
  [ -n "$cursor" ] || unknown "a page of $repo's open pull requests says more follow and names no cursor, so none was edited"
  after=(-f after="$cursor")
done

listed=0 forks=0 drafts=0 tracked=0 carried=0 edited=0 approved=0
failed=()
while IFS=$'\t' read -r number sha origin state branch decision oid runs; do
  listed=$((listed + 1))
  if [ "$origin" = fork ]; then
    forks=$((forks + 1))
    continue
  fi
  if [ "$state" = draft ]; then
    drafts=$((drafts + 1))
    continue
  fi
  on_tracked=no
  if [[ $branch =~ $TRACKED ]]; then
    if [ "$decision" != APPROVED ]; then
      tracked=$((tracked + 1))
      continue
    fi
    on_tracked=yes
  fi
  if [ "$runs" -gt 0 ]; then
    carried=$((carried + 1))
    continue
  fi
  [ "$oid" = "$sha" ] || unknown "#$number's last commit read ${oid:-none}, not its head $sha, so the sweep stopped there"
  if [ "$dry_run" = yes ]; then
    echo "private-names-sweep: would edit #$number (head $sha carries no $CHECK check run)"
    edited=$((edited + 1))
    [ "$on_tracked" = no ] || approved=$((approved + 1))
    continue
  fi
  if gh api "repos/$repo/pulls/$number" > "$work/pull.json" 2> "$work/error" &&
    jq --arg m "$MARKER" '(.body // "") as $b | {body: (
      if $b == $m then ""
      elif ($b | endswith("\n\n" + $m)) then $b[0:($b | length) - ($m | length) - 2]
      elif $b == "" then $m
      else $b + "\n\n" + $m end)}' "$work/pull.json" > "$work/edit.json" &&
    gh api --include --method PATCH "repos/$repo/pulls/$number" --input "$work/edit.json" \
      > "$work/answer" 2> "$work/error"; then
    echo "private-names-sweep: edited #$number's body, which starts $CHECK on head $sha"
    edited=$((edited + 1))
    [ "$on_tracked" = no ] || approved=$((approved + 1))
    tr -d '\r' < "$work/answer" > "$work/headers"
    remaining=$(awk -F': *' 'tolower($1) == "x-ratelimit-remaining" { print $2; exit }' "$work/headers")
    limit=$(awk -F': *' 'tolower($1) == "x-ratelimit-limit" { print $2; exit }' "$work/headers")
    if ! [[ $remaining =~ ^[0-9]+$ && $limit =~ ^[0-9]+$ ]]; then
      unknown "the edit of #$number answered no X-RateLimit-Remaining or X-RateLimit-Limit, so the budget left is unknown and the sweep stopped"
    fi
    floor=${keep:-$((limit / 3))}
    if [ "$remaining" -lt "$floor" ]; then
      { printf '%s' "private-names-sweep: stopped after #$number: $remaining of the $limit REST calls of this hour are left, under the $floor kept for other sessions; run the sweep again after the reset" | ci_log_command error || exit "$?"; }
      exit 1
    fi
    sleep "$pause"
  else
    refused "$work/error" "#$number's read or edit"
    { printf '%s' "private-names-sweep: #$number's body could not be edited ($(head -n 1 "$work/error")), so its head $sha still carries no $CHECK check run" | ci_log_command error || exit "$?"; }
    failed+=("#$number")
    sleep "$pause"
  fi
done < "$work/pulls"

if [ "$dry_run" = yes ]; then did="would edit"; else did="edited"; fi
summary="$listed open pull requests into main listed: $forks from forks, $drafts drafts and $tracked not yet"
summary+=" approved on a legion/<KEY> branch a Legion daemon tracks passed over, $carried already carry a $CHECK"
summary+=" check run, $edited $did, $approved of them approved on a tracked branch"
status=0
if [ ${#failed[@]} -gt 0 ]; then
  summary+=", ${#failed[@]} could not be edited (${failed[*]})"
  status=1
fi
if [ "$listed" != "$total" ]; then
  { printf '%s' "private-names-sweep: UNKNOWN: listed $listed of the $total open pull requests GitHub counts, since the list changed while it was read; run the sweep again" | ci_log_command error || exit "$?"; }
  status=1
fi
echo "private-names-sweep: $summary"
exit "$status"
