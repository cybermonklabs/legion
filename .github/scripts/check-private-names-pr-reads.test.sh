#!/usr/bin/env bash
# Tests for check-pr-text.sh, part three of four: a spent GraphQL budget waited out within the
# job's limit and refused past it, a comment list it cannot read whole, and whose comments count
# (an App installed here, or the repository's own people). The fixtures, the name pieces and the
# stand-in GitHub API are check-private-names-test-lib.sh's.
#
# Every case names itself by an index or a neutral label, never the assembled form, since
# `check`'s PASS/FAIL line is this script's own stdout — the CI log; the last case runs the guard
# over that captured log.
#
# Run from anywhere: .github/scripts/check-private-names-pr-reads.test.sh
# CI runs it as the Bazel test //:check_private_names_pr_reads_test.
set -euo pipefail
shopt -s inherit_errexit
# No tracing: a traced run would print the placeholder terms the library sets.
set +x

# shellcheck source=.github/scripts/check-private-names-test-lib.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-private-names-test-lib.sh"

echo "case: a spent GraphQL budget is waited out within the job's limit, and refused by name past it"
# GraphQL answers a spent budget with HTTP 200 and an error of type RATE_LIMITED; gh fails on it.
# This stand-in gh writes no GH_DEBUG log, so gh-read.sh's gh_wait_reset, which every read goes
# through, has no answer of its own to read: it reads GET /rate_limit, finds the graphql budget the
# read spends at 0, waits for its reset when that falls inside the job's limit, and calls once more.
# Here the budget is back 3 s after the refusal, inside a one-minute job.
clean_pr
echo "1 3" > "$work/graphql-rate-limited"
export GITHUB_ENV="$work/github-env" RUNNER_TEMP="$work/runner-temp" GITHUB_ACTIONS=true GH_TOKEN=fixture-actions-token
rm -rf "$GITHUB_ENV" "$RUNNER_TEMP"
mkdir -p "$RUNNER_TEMP"
run_pr_text_in_job 1
check "a clean pull request whose first read meets a spent budget passes" "$(is "$status" 0)"
check "says it waits for the reset, within the job's limit" \
  "$(contains "$out" "^::warning::the API budget is spent until .*; waiting [0-9]* s for it, within this job's limit at ")"
check "reads the reset off the rate_limit route once" "$(is "$(grep -c '^api rate_limit ' "$work/calls")" 1)"
check "asks the same read again after the wait" \
  "$(is "$(grep -c '^graphql PrText {"full":true,' "$work/calls")" 2)"
check "after the reset" "$(is "$([ "$seconds" -ge 3 ] && echo true || echo false)" true)"
# The mark names the answer by its number in the job and gh's words for it: this stand-in writes no
# GH_DEBUG log, so there is no request ID to name.
mark="github-rate-refusal class=primary credential=actions-job-token answer=1 words=gh: API rate limit already exceeded for installation ID 1."
check "marks the refusal it waited out for the job-log reader, as a spent budget (primary, GraphQL's too), with the job's token, its number and gh's words" \
  "$(contains "$out" "^${mark//./\\.}$")"
check "and keeps the line for the job's refusal receipt to count and print" \
  "$(is "$(cat "$RUNNER_TEMP/github-rate-refusals" 2> /dev/null)" "$mark")"
check "and writes nothing to the job's environment" "$(is "$([ -e "$GITHUB_ENV" ] && echo set || echo unset)" unset)"
rm -f "$GITHUB_ENV" "$RUNNER_TEMP/github-rate-refusals"

# GitHub's words for it are "API rate limit already exceeded"; neither the words nor the error's
# type decide, since the rate_limit route does.
clean_pr
echo "1 3 type" > "$work/graphql-rate-limited"
run_pr_text_in_job 1
check "a RATE_LIMITED answer whose words name no rate limit is waited out the same way: passes" "$(is "$status" 0)"
check "and says so" "$(contains "$out" '^::warning::the API budget is spent until ')"

# A later round's read: the first page is kept, and the round is asked again from its cursor.
clean_pr
jq -nc --argjson author "$app" '[range(1; 101) | {id: (1000 + .), body: "fine"} + $author]' > "$work/comments.1"
items 1101 "fine" 1102 "$company_proper Labs" > "$work/comments.2"
echo "2 3" > "$work/graphql-rate-limited"
run_pr_text_in_job 1
check "a second round that meets a spent budget is waited out, and its refused comment named" \
  "$(is "$status|$(contains "$out" 'comment:1102:1: names the company')" '1|true')"
check "asks that round again from its cursor" \
  "$(is "$(grep -c '^graphql PrText .*"commentsAfter":"1"' "$work/calls")" 2)"

# A reset an hour away does not fit a one-minute job: no wait, and a refusal that names both. The
# marks the cases above kept are cleared, so this refusal is the job's first answer.
rm -f "$RUNNER_TEMP/github-rate-refusals"
clean_pr
echo "1 3600" > "$work/graphql-rate-limited"
run_pr_text_in_job 1
check "a budget spent past the job's limit is refused" "$(is "$status" 1)"
check "with no wait" "$(is "$([ "$seconds" -lt 30 ] && echo true || echo false)" true)"
check "names the reset and the job's limit" \
  "$(contains "$out" "^::error::the API budget is spent until .*, past this job's limit at ")"
check "names the read it could not make, with gh's words" \
  "$(contains "$out" "^::error::GitHub's GraphQL API did not answer the PrText read of #7 (gh: API rate limit already exceeded for installation ID 1.)")"
check "asks that read once" "$(is "$(grep -c '^graphql PrText ' "$work/calls")" 1)"
check "marks the refusal it could not wait for" \
  "$(contains "$out" "^${mark//./\\.}$")"
rm -f "$GITHUB_ENV" "$RUNNER_TEMP/github-rate-refusals"
clean_pr
run_pr_text_in_job 1
check "a read GitHub answers leaves no refusal mark" \
  "$(is "$(contains "$out" 'github-rate-refusal')|$([ -e "$GITHUB_ENV" ] || [ -e "$RUNNER_TEMP/github-rate-refusals" ] && echo set || echo unset)" 'false|unset')"

echo "case: an answer with no limit header is marked by gh's words, and a permission 403 not at all"
# A stand-in gh writes the GH_DEBUG trace of one answer (its status, any header, an empty body)
# and then gh's own words for it, and fails as gh fails on an answer it refuses.
mkdir -p "$work/fake-gh"
cat > "$work/fake-gh/gh" << 'SH'
#!/usr/bin/env bash
echo call >> "${FAKE_GH_CALLS:?}"
{
  printf '* Request at 2026-12-28 03:00:00.000000000 +0000 UTC\n'
  printf '* Request to https://api.github.com/repos/example/widgets\n'
  printf '< HTTP/2.0 %s\n' "$FAKE_GH_STATUS"
  [ -z "${FAKE_GH_HEADER:-}" ] || printf '< %s\n' "$FAKE_GH_HEADER"
  printf '< Content-Type: application/json\n\n{}\n* Request took 1ms\n'
  printf 'gh: %s\n' "$FAKE_GH_WORDS"
} >&2
exit 1
SH
chmod +x "$work/fake-gh/gh"
# fake_read <status> <header or ''> <words> [--once]: one gh_wait_reset read of the stand-in, in a
# job, with gh_wait_reset's --once where given.
fake_read() {
  rm -rf "$RUNNER_TEMP" "$GITHUB_ENV" "$work/fake-gh/calls"
  mkdir -p "$RUNNER_TEMP"
  status=0
  out=$(FAKE_GH_CALLS="$work/fake-gh/calls" FAKE_GH_STATUS=$1 FAKE_GH_HEADER=$2 FAKE_GH_WORDS=$3 \
    PATH="$work/fake-gh:$PATH" bash -c 'source "$1" && shift && gh_wait_reset "$@" gh api repos/example/widgets' _ \
    "$script_dir/gh-read.sh" ${4:+"$4"} 2>&1) || status=$?
  marks=$(cat "$RUNNER_TEMP/github-rate-refusals" 2> /dev/null || :)
  calls=$(wc -l < "$work/fake-gh/calls")
}
export GITHUB_ENV="$work/github-env" RUNNER_TEMP="$work/runner-temp" GITHUB_ACTIONS=true GH_TOKEN=fixture-actions-token
fake_read '429 Too Many Requests' '' 'Too Many Requests (HTTP 429)'
check "a 429 with no limit header and no words of a limit fails as gh failed, asked once" "$(is "$status|$calls" '1|1')"
check "and is marked unclassified" \
  "$(is "$marks" 'github-rate-refusal class=unclassified credential=actions-job-token answer=1 words=gh: Too Many Requests (HTTP 429)')"
fake_read '429 Too Many Requests' '' 'You have exceeded a secondary rate limit. Please wait a few minutes before you try again. (HTTP 429)'
check "a 429 with no limit header and a secondary limit's words is marked secondary, asked once" \
  "$(is "$marks|$calls" 'github-rate-refusal class=secondary credential=actions-job-token answer=1 words=gh: You have exceeded a secondary rate limit. Please wait a few minutes before you try again. (HTTP 429)|1')"
fake_read '403 Forbidden' '' 'API rate limit exceeded for installation ID 1. (HTTP 403)'
check "a 403 with no limit header and the limit's sentence is marked primary, asked once" \
  "$(is "$marks|$calls" 'github-rate-refusal class=primary credential=actions-job-token answer=1 words=gh: API rate limit exceeded for installation ID 1. (HTTP 403)|1')"
# The headers decide the wait, as before gh-read.sh marked: a permission 403's retry-after asks for
# one, which this job (no JOB_TIMEOUT_MINUTES) has no limit to wait within, so it fails by name.
fake_read '403 Forbidden' 'Retry-After: 1' 'Resource not accessible by integration (HTTP 403)'
check "a permission 403 with a retry-after is no refusal: no mark; its retry-after is read as before, asked once" \
  "$(is "$status|$marks|$calls|$(contains "$out" "^::error::GitHub's secondary rate limit asks this call to wait 1 s")" '75||1|true')"
fake_read '403 Forbidden' 'X-Ratelimit-Remaining: 0' 'API rate limit exceeded for installation ID 1. (HTTP 403)' --once
check "with --once, a spent budget's 403 is marked primary and fails as gh failed: no rate_limit read, no wait, asked once" \
  "$(is "$status|$marks|$calls|$(contains "$out" rate_limit)|$(contains "$out" waiting)" '1|github-rate-refusal class=primary credential=actions-job-token answer=1 words=gh: API rate limit exceeded for installation ID 1. (HTTP 403)|1|false|false')"
fake_read '403 Forbidden' '' 'Must have admin rights to Repository. (HTTP 403)'
check "a permission 403 with no header is no refusal either" "$(is "$status|$marks" '1|')"
unset GITHUB_ENV RUNNER_TEMP GITHUB_ACTIONS GH_TOKEN

echo "case: a comment list the script cannot read whole"
clean_pr
printf '{"message": "Not Found"}\n' > "$work/review-comments.1"
run_pr_text
check "an answer that is no page of review threads fails" "$(is "$status" 1)"
check "names the list" "$(contains "$out" "^::error::GitHub's GraphQL API answered no page 1 of the review threads of #7")"

clean_pr
items 4001 "fine" > "$work/review-comments.1"
echo 1 > "$work/null.thread"
run_pr_text
check "a review thread GitHub answers no page of comments for fails" "$(is "$status" 1)"
check "names the thread's comments" \
  "$(contains "$out" "^::error::GitHub's GraphQL API answered a review thread of #7 with no page of its comments, so they cannot all be checked$")"
clean_pr
jq -nc --argjson author "$app" '[[range(1; 102) | {id: (4000 + .), body: "fine"} + $author]]' > "$work/review-comments.1"
echo 2 > "$work/null.thread"
run_pr_text
check "a review thread whose comments past its first page GitHub answers no page for fails" "$(is "$status" 1)"
check "names the thread and how many came before" \
  "$(contains "$out" "^::error::GitHub's GraphQL API answered no page of the comments of review thread 1 of #7 past its first 20, so they cannot all be checked$")"

clean_pr
items 101 "fine" > "$work/comments.1"
jq -c '.[0].id = "IC_kwDOexample"' "$work/comments.1" > "$work/comments.next" && mv "$work/comments.next" "$work/comments.1"
run_pr_text
check "an item whose id is GraphQL's node id, not a whole number, fails" "$(is "$status" 1)"
check "names the cause" "$(contains "$out" 'whose id is not a whole number')"

clean_pr
jq '{action: "created", comment: {id: 101, body: "fine"}, issue: {number: 7, title: "a plain issue"}}' \
  "$work/event.json" > "$work/event.next"
mv "$work/event.next" "$work/event.json"
run_pr_text
check "a payload with no pull_request is refused" "$(is "$status" 1)"
check "names the cause" "$(contains "$out" 'carries no pull request')"

clean_pr
jq '.title = null' "$work/pull" > "$work/pull.next"
mv "$work/pull.next" "$work/pull"
run_pr_text
check "a pull request GitHub answers no title for is refused" "$(is "$status" 1)"
check "says what the answer lacks" \
  "$(contains "$out" "^::error::GitHub's GraphQL API answered no title and head branch for #7$")"

echo "case: only the comments of an App installed here or of the repository's own people count"
# On a public repository anyone signed in can comment or review, and every run reports the required
# check, so a run that read a stranger's text would let them turn it red on anyone's head.
# three_items: a comment, a review and a review comment, each naming something private.
three_items() {
  items 401 "As $company_proper Labs found." > "$work/comments.1"
  items 402 "Blocking: see $key-7." > "$work/reviews.1"
  items 403 "$(printf 'Nit.\n\nthe %s repository\n' "$repo")" > "$work/review-comments.1"
}
clean_pr
three_items
by drive-by User NONE "$work/comments.1"
by drive-by User NONE "$work/reviews.1"
by drive-by User CONTRIBUTOR "$work/review-comments.1"
run_pr_text
check "a stranger's comment, review and review comment naming private things pass" "$(is "$status" 0)"
check "names the skipped comment and its author's association" \
  "$(contains "$out" '^skipped comment:401: its author (NONE) is not trusted$')"
check "names the skipped review" "$(contains "$out" '^skipped review:402: its author (NONE) is not trusted$')"
check "names the skipped review comment, whose author contributed before" \
  "$(contains "$out" '^skipped review-comment:403: its author (CONTRIBUTOR) is not trusted$')"
check "does not print the stranger's login" "$(is "$(contains "$out" 'drive-by')" false)"
check "does not print the company" "$(is "$(contains "$out" "$company_proper")" false)"
check "does not print the key" "$(is "$(contains "$out" "$key")" false)"
check "does not print the repository" "$(is "$(contains "$out" "$repo")" false)"

clean_pr
items 404 "fine" > "$work/comments.1"
jq -c '.[0].user = null | .[0].author_association = "NONE"' "$work/comments.1" > "$work/comments.next"
mv "$work/comments.next" "$work/comments.1"
run_pr_text
check "a comment GitHub names no author for is skipped" \
  "$(contains "$out" '^skipped comment:404: its author (NONE) is not trusted$')"

for author in "dev-app[bot] Bot CONTRIBUTOR" "new-app[bot] Bot NONE" "owner User OWNER" \
  "member User MEMBER" "collaborator User COLLABORATOR"; do
  read -r login type association <<< "$author"
  clean_pr
  three_items
  for page in comments.1 reviews.1 review-comments.1; do by "$login" "$type" "$association" "$work/$page"; done
  run_pr_text
  check "the same three from $login ($type, $association) fail" "$(is "$status" 1)"
  check "names the comment" "$(contains "$out" 'comment:401:1: names the company')"
  check "names the review" "$(contains "$out" 'review:402:1: names the private deployment repository')"
  check "names the review comment" "$(contains "$out" 'review-comment:403:3: names the private deployment repository')"
  check "skips none" "$(is "$(contains "$out" '^skipped ')" false)"
done

clean_pr
items 405 "As $company_proper Labs found." 406 "All clear now." > "$work/comments.1"
by drive-by User NONE "$work/comments.1" 1
run_pr_text
check "a stranger's clean comment after an App's red one still fails, so it clears nothing" "$(is "$status" 1)"
check "names the App's comment" "$(contains "$out" 'comment:405:1: names the company')"
check "skips the stranger's" "$(contains "$out" '^skipped comment:406: its author (NONE) is not trusted$')"

finish_self_log
summary "check-pr-text.sh's reads"
