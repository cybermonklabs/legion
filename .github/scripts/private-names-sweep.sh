#!/usr/bin/env bash
# Starts .github/workflows/private-names.yaml on every open pull request into main whose head
# carries no `private-names` check run, so none is held out of the merge queue once main's ruleset
# requires that check. Only a pull_request_target event posts the check on a head (opened,
# synchronize, reopened, ready_for_review, edited), so a pull request that saw none of those since
# the workflow merged has no `private-names` row, and a required check with no row never passes.
#
# The start is a body edit, the cheapest event the workflow takes: an `edited` event runs that
# workflow and pr-title.yaml, and not ci.yaml, so no suite runs again and no pull request leaves the
# queue. Each edit changes the body exactly once: it appends MARKER, an HTML comment a reader of the
# rendered page does not see, after a blank line, or removes it where the body already ends with
# it, so a second sweep of a pull request whose run never started changes its body back. The body
# is read again just before its edit, so an edit a person made since the listing is kept.
#
# It passes over a pull request from a fork, whose head the workflow skips (it posts no
# `private-names` there, so the ruleset keeps a fork's change out of the queue until its branch is
# in this repository), and a draft, which `ready_for_review` starts the workflow for. A head that
# carries a `private-names` check run of any state is passed over too: a failed one is a finding,
# not a missing row.
#
# The listing is GraphQL, 50 pull requests a call with each head's check runs of that name, so a
# sweep of 500 open pull requests reads them in 10 calls. Each edit costs two REST calls, and the
# sweep reads X-RateLimit-Remaining off each edit's own answer and stops, naming what it left,
# when fewer than SWEEP_KEEP_CALLS (default 5000) remain: the REST budget is shared by every
# session the token serves. SWEEP_PAUSE_SECONDS (default 1) is the wait after each edit, which
# keeps the run under GitHub's secondary limit on requests that create content (80 a minute).
#
# Usage: GH_REPO=<owner>/<repo> .github/scripts/private-names-sweep.sh [--dry-run]
# --dry-run lists the pull requests it would edit and edits none. gh needs a token that can read
# pull requests and checks and, without --dry-run, write pull requests.
#
# A read that fails, a page that holds no list, a head whose check suites the listing could not
# see whole, or a listing short of the total GitHub reports is UNKNOWN, never passed over as
# carrying the check: the first three stop the sweep, the last is named at the end with exit 1. A
# failed edit is named, the sweep goes on, and it exits 1 at the end. The last line counts what it
# listed and what it did with each, so a listing of none says 0.
#
# Run it right after main's ruleset requires `private-names` (dispatch://INFRA-6739's plan,
# administrator step 6). Its tests are private-names-sweep.test.sh.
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
keep=${SWEEP_KEEP_CALLS:-5000}
MARKER='<!-- private-names: a sweep edited this body to start the private-names check -->'
CHECK=private-names
SUITES=50

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

unknown() {
  echo "::error::private-names-sweep: UNKNOWN: $*" >&2
  exit 1
}

read -r -d '' query << GRAPHQL || true
query(\$owner: String!, \$repo: String!, \$after: String) {
  repository(owner: \$owner, name: \$repo) {
    pullRequests(states: OPEN, baseRefName: "main", first: 50, after: \$after) {
      totalCount
      pageInfo { hasNextPage endCursor }
      nodes {
        number isDraft isCrossRepository headRefOid
        commits(last: 1) { nodes { commit { oid
          checkSuites(first: $SUITES) { totalCount nodes { checkRuns(filterBy: {checkName: "$CHECK"}, first: 1) { totalCount } } }
        } } }
      }
    }
  }
}
GRAPHQL

# One line a pull request: its number, its head sha, `same` or `fork`, `draft` or `ready`, the
# sha its last commit holds, how many check suites that commit has, and how many of their check
# runs are named CHECK.
: > "$work/pulls"
after=() total=''
while :; do
  if ! gh api graphql -f query="$query" -F owner="${repo%%/*}" -F repo="${repo#*/}" "${after[@]}" > "$work/page.json"; then
    unknown "the open pull requests into main of $repo could not be listed, so none was edited"
  fi
  if ! jq -e '.data.repository.pullRequests | (.nodes | type) == "array" and (.totalCount | type) == "number"' \
    "$work/page.json" > /dev/null; then
    unknown "GitHub answered the listing of $repo's open pull requests with no list, so none was edited"
  fi
  jq -r '.data.repository.pullRequests.nodes[] | [.number, .headRefOid,
    (if .isCrossRepository then "fork" else "same" end), (if .isDraft then "draft" else "ready" end),
    (.commits.nodes[0].commit.oid // ""), (.commits.nodes[0].commit.checkSuites.totalCount // 0),
    ([.commits.nodes[0].commit.checkSuites.nodes[]?.checkRuns.totalCount] | add // 0)] | @tsv' \
    "$work/page.json" >> "$work/pulls"
  total=$(jq -r '.data.repository.pullRequests.totalCount' "$work/page.json")
  [ "$(jq -r '.data.repository.pullRequests.pageInfo.hasNextPage' "$work/page.json")" = true ] || break
  cursor=$(jq -r '.data.repository.pullRequests.pageInfo.endCursor // empty' "$work/page.json")
  [ -n "$cursor" ] || unknown "a page of $repo's open pull requests says more follow and names no cursor, so none was edited"
  after=(-f after="$cursor")
done

listed=0 forks=0 drafts=0 carried=0 edited=0
failed=()
while IFS=$'\t' read -r number sha origin state oid suites runs; do
  listed=$((listed + 1))
  if [ "$origin" = fork ]; then
    forks=$((forks + 1))
    continue
  fi
  if [ "$state" = draft ]; then
    drafts=$((drafts + 1))
    continue
  fi
  [ "$oid" = "$sha" ] || unknown "#$number's last commit read ${oid:-none}, not its head $sha, so the sweep stopped there"
  [ "$suites" -le "$SUITES" ] || unknown "#$number's head $sha has $suites check suites, more than the $SUITES the listing reads, so the sweep stopped there"
  if [ "$runs" -gt 0 ]; then
    carried=$((carried + 1))
    continue
  fi
  if [ "$dry_run" = yes ]; then
    echo "private-names-sweep: would edit #$number (head $sha carries no $CHECK check run)"
    edited=$((edited + 1))
    continue
  fi
  if gh api "repos/$repo/pulls/$number" > "$work/pull.json" &&
    jq --arg m "$MARKER" '(.body // "") as $b | {body: (
      if $b == $m then ""
      elif ($b | endswith("\n\n" + $m)) then $b[0:($b | length) - ($m | length) - 2]
      elif $b == "" then $m
      else $b + "\n\n" + $m end)}' "$work/pull.json" > "$work/edit.json" &&
    gh api --include --method PATCH "repos/$repo/pulls/$number" --input "$work/edit.json" > "$work/answer"; then
    echo "private-names-sweep: edited #$number's body, which starts $CHECK on head $sha"
    edited=$((edited + 1))
    remaining=$(tr -d '\r' < "$work/answer" | awk -F': *' 'tolower($1) == "x-ratelimit-remaining" { print $2; exit }')
    if ! [[ $remaining =~ ^[0-9]+$ ]]; then
      unknown "the edit of #$number answered no X-RateLimit-Remaining, so the budget left is unknown and the sweep stopped"
    fi
    if [ "$remaining" -lt "$keep" ]; then
      echo "::error::private-names-sweep: stopped after #$number: $remaining REST calls are left this hour, under the $keep kept for other sessions; run the sweep again after the reset" >&2
      exit 1
    fi
    sleep "$pause"
  else
    echo "::error::private-names-sweep: #$number's body could not be edited, so its head $sha still carries no $CHECK check run" >&2
    failed+=("#$number")
  fi
done < "$work/pulls"

if [ "$dry_run" = yes ]; then did="would edit"; else did="edited"; fi
summary="$listed open pull requests into main listed: $forks from forks and $drafts drafts passed over,"
summary+=" $carried already carry a $CHECK check run, $edited $did"
status=0
if [ ${#failed[@]} -gt 0 ]; then
  summary+=", ${#failed[@]} could not be edited (${failed[*]})"
  status=1
fi
if [ "$listed" != "$total" ]; then
  echo "::error::private-names-sweep: UNKNOWN: listed $listed of the $total open pull requests GitHub counts, since the list changed while it was read; run the sweep again" >&2
  status=1
fi
echo "private-names-sweep: $summary"
exit "$status"
