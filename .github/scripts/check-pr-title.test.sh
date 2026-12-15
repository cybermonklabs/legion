#!/usr/bin/env bash
# Tests for `check-pr-title.sh`, which requires a pull request's title, as GitHub has it now, to be
# a conventional commit subject, and for `pr-title-check.sh`, the pr-title step, on a merge group
# behind an entry whose title fails and beside a check that reads stdin.
#
# A stand-in `gh` first on PATH answers the script's one GraphQL read (`gh api graphql --input
# <file>`, operation PrTitle) from `$work/title.<number>`, the title the pull request has now, and
# refuses a read of another operation, repository or pull request as GitHub refuses one it cannot
# resolve. `$work/no-title` answers the read with no title; `$work/graphql-fails` holding N fails the
# Nth GraphQL call as gh fails on an answer that carries an error; and `$work/graphql-rate-limited`
# holding `N SECONDS` answers the Nth GraphQL call as GraphQL answers a spent budget (HTTP 200, an
# error of type RATE_LIMITED, "API rate limit already exceeded", gh failing on it), the budget back
# SECONDS later, and with `N SECONDS type` the same error with words that name no rate limit
# (gh-read.sh reads neither: the rate_limit route decides). GET /rate_limit (`gh api rate_limit
# --jq <filter>`, as gh-read.sh reads it) answers that reset for the graphql budget at 0 until it
# passes, and both budgets whole otherwise. Any other call is refused. The stand-in logs each call
# to `$work/calls`, a GraphQL call as `graphql <operation> <variables>`.
#
# Run from anywhere: .github/scripts/check-pr-title.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
title_script="$script_dir/check-pr-title.sh"
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
command -v git > /dev/null || { echo "  FAIL: git is required" >&2; exit 1; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# gh-read.sh's knob for the waits of its retry ladder: no case waits for one.
export GH_RETRY_SECONDS=0

mkdir -p "$work/bin"
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
dir=$PR_TITLE_TEST_DIR
if [ "$1 $2" = "api graphql" ]; then
  # gh-read.sh calls once more after a wait, so the script sends the request as a file.
  [ "$3" = --input ] && [ $# -eq 4 ] || { echo "graphql read not sent as --input <file>: $*" >&2; exit 3; }
  request=$(cat "$4")
  operation=$(jq -r '.operationName' <<< "$request")
  variables=$(jq -c '.variables' <<< "$request")
  printf 'graphql %s %s\n' "$operation" "$variables" >> "$dir/calls"
  calls=$(grep -c '^graphql ' "$dir/calls")
  if [ -e "$dir/graphql-fails" ] && [ "$calls" -eq "$(< "$dir/graphql-fails")" ]; then
    echo '{"data": null, "errors": [{"message": "Something went wrong while executing your query."}]}'
    echo 'gh: Something went wrong while executing your query.' >&2
    exit 1
  fi
  if [ -e "$dir/graphql-rate-limited" ]; then
    read -r nth seconds words < "$dir/graphql-rate-limited"
    if [ "$calls" -eq "$nth" ]; then
      echo $(($(date +%s) + seconds)) > "$dir/rate-reset"
      message='API rate limit already exceeded for installation ID 1.'
      [ "${words:-}" != type ] || message='Something went wrong while executing your query.'
      jq -nc --arg message "$message" '{data: null, errors: [{type: "RATE_LIMITED", message: $message}]}'
      echo "gh: $message" >&2
      exit 1
    fi
  fi
  number=$(jq -r '.number' <<< "$variables")
  if [ "$operation" != PrTitle ] || [ "$(jq -c '[.owner, .repo]' <<< "$variables")" != '["example","repo"]' ] ||
    [ ! -e "$dir/title.$number" ]; then
    echo '{"data": {"repository": {"pullRequest": null}}, "errors": [{"type": "NOT_FOUND", "message": "Could not resolve to a PullRequest."}]}'
    echo 'gh: Could not resolve to a PullRequest.' >&2
    exit 1
  fi
  if [ -e "$dir/no-title" ]; then
    echo '{"data": {"repository": {"pullRequest": {"title": null}}}}'
    exit 0
  fi
  jq -n --rawfile title "$dir/title.$number" '{data: {repository: {pullRequest: {title: $title}}}}'
  exit 0
fi
printf '%s\n' "$*" >> "$dir/calls"
case "$1 $2" in
  "api rate_limit")
    [ "$3" = --jq ] && [ $# -eq 4 ] || { echo "rate_limit read with no --jq filter: $*" >&2; exit 3; }
    now=$(date +%s) reset=$((now + 3600)) remaining=5000
    if [ -e "$dir/rate-reset" ] && [ "$(< "$dir/rate-reset")" -gt "$now" ]; then
      reset=$(< "$dir/rate-reset") remaining=0
    fi
    jq -n --argjson reset "$reset" --argjson remaining "$remaining" --argjson now "$now" \
      '{resources: {core: {limit: 15000, remaining: 15000, reset: ($now + 3600)},
        graphql: {limit: 10000, remaining: $remaining, reset: $reset}}}' | jq -r "$4" ;;
  *) echo "unexpected gh call: $*" >&2; exit 3 ;;
esac
GH
chmod +x "$work/bin/gh"

# pull_request <live title> [event title]: #7 as GitHub has it now, and the pull_request event
# payload of an earlier event, whose title is the live one unless a case gives another.
pull_request() {
  printf '%s' "$1" > "$work/title.7"
  jq -n --arg title "${2-$1}" '{action: "edited", number: 7, pull_request: {number: 7, title: $title}}' \
    > "$work/event.json"
  rm -f "$work/no-title" "$work/graphql-fails" "$work/graphql-rate-limited" "$work/rate-reset"
}
# run_title [live title] [event title]: runs the script as CI runs it; sets out and status.
run_title() {
  if [ $# -gt 0 ]; then pull_request "$@"; fi
  : > "$work/calls"
  set +e
  out=$(GITHUB_EVENT_PATH="$work/event.json" GITHUB_REPOSITORY=example/repo \
    PR_TITLE_TEST_DIR="$work" PATH="$work/bin:$PATH" "$title_script" 2>&1)
  status=$?
  set -e
}
# run_title_in_job <minutes>: run_title as a job's step, under a job limit of that many minutes
# (JOB_TIMEOUT_MINUTES, no step limit) and a stand-in Runner.Worker (bash under the name GitHub's
# runner starts each job as), whose start gh-read.sh reads as the job's: the job starts when the
# case does. Also sets `seconds`, the run's wall time.
mkdir -p "$work/job"
ln -s "$(command -v bash)" "$work/job/Runner.Worker"
run_title_in_job() {
  local started
  : > "$work/calls"
  started=$(date +%s)
  set +e
  # `; exit $?` keeps the worker from replacing itself with the script, which would take it out
  # of the process tree the helper reads.
  out=$(env -u STEP_TIMEOUT_MINUTES JOB_TIMEOUT_MINUTES="$1" GITHUB_EVENT_PATH="$work/event.json" \
    GITHUB_REPOSITORY=example/repo PR_TITLE_TEST_DIR="$work" \
    PATH="$work/bin:$PATH" "$work/job/Runner.Worker" -c '"$@"; exit $?' worker "$title_script" 2>&1)
  status=$?
  set -e
  seconds=$(($(date +%s) - started))
}
read_of() { echo "graphql PrTitle {\"owner\":\"example\",\"repo\":\"repo\",\"number\":$1}"; }
conventional_error='^::error::PR title must be a conventional commit subject (type(scope): summary)'

echo "case: a conventional title passes, read in one GraphQL call that asks for the title alone"
run_title "fix(dispatch): keep the inbox order"
check "exits 0" "$(is "$status" 0)"
check "reads #7 once, by its number" "$(is "$(< "$work/calls")" "$(read_of 7)")"
run_title "feat!: keep the inbox order"
check "a breaking change with no scope passes" "$(is "$status" 0)"
run_title "fix(dispatch): keep Theorem's inbox order for INFRA-4192 at theorem-labs/agent-infra (listener.internal.example.com, nats.realtailnet.ts.net)"
check "a title naming the company, its repository, a Dispatch key and hosts passes" "$(is "$status" 0)"

echo "case: a title that is no conventional commit subject fails, and the log does not print it"
run_title "Keep the inbox order"
check "exits 1" "$(is "$status" 1)"
check "says the title must be one" "$(contains "$out" "$conventional_error")"
check "does not print the title" "$(is "$(contains "$out" 'Keep the inbox order')" false)"
for title in "fix: " "fix(): keep the order" "Fix(dispatch): keep the order" "fix(dispatch) keep the order"; do
  run_title "$title"
  check "a near form fails: $(printf '%q' "$title")" "$(is "$status" 1)"
done

echo "case: the title is GitHub's as it is now, not the event payload's"
run_title "fix(dispatch): keep the inbox order" "Keep the inbox order"
check "an edit to a conventional title passes although the event's was not" "$(is "$status" 0)"
run_title "Keep the inbox order" "fix(dispatch): keep the inbox order"
check "an edit to a title that is not conventional fails although the event's was" "$(is "$status" 1)"
check "says the title must be one" "$(contains "$out" "$conventional_error")"

echo "case: a payload with no pull request is refused"
pull_request "fix(dispatch): keep the inbox order"
jq '{action: "created", comment: {id: 101, body: "fine"}, issue: {number: 7, title: "a plain issue"}}' \
  "$work/event.json" > "$work/event.next"
mv "$work/event.next" "$work/event.json"
run_title
check "exits 1" "$(is "$status" 1)"
check "names the cause" "$(contains "$out" '^::error::the event payload carries no pull request$')"
check "reads nothing" "$(is "$(< "$work/calls")" "")"

echo "case: a read GitHub's GraphQL API does not answer, or answers with no title, is refused by name"
pull_request "fix(dispatch): keep the inbox order"
echo 1 > "$work/graphql-fails"
run_title
check "a read that fails is refused" "$(is "$status" 1)"
check "names the read and gh's message" \
  "$(contains "$out" "^::error::GitHub's GraphQL API did not answer the PrTitle read of #7 (gh: Something went wrong while executing your query.), so its title cannot be checked$")"
pull_request "fix(dispatch): keep the inbox order"
rm "$work/title.7"
run_title
check "a pull request GitHub cannot resolve is refused" "$(is "$status" 1)"
check "names gh's message" "$(contains "$out" "^::error::GitHub's GraphQL API did not answer the PrTitle read of #7 (gh: Could not resolve to a PullRequest.)")"
pull_request "fix(dispatch): keep the inbox order"
touch "$work/no-title"
run_title
check "an answer with no title is refused" "$(is "$status" 1)"
check "names it" "$(contains "$out" "^::error::GitHub's GraphQL API answered no title for #7$")"

echo "case: a spent GraphQL budget is waited out within the job's limit, and refused by name past it"
# GraphQL answers a spent budget with HTTP 200 and an error of type RATE_LIMITED; gh fails on it.
# This stand-in gh writes no GH_DEBUG log, so gh-read.sh's gh_wait_reset has no answer of its own to
# read: it reads GET /rate_limit, finds the graphql budget the read spends at 0, waits for its
# reset when that falls inside the job's limit, and calls once more. Here the budget is back 3 s
# after the refusal, inside a one-minute job.
pull_request "fix(dispatch): keep the inbox order"
echo "1 3" > "$work/graphql-rate-limited"
run_title_in_job 1
check "a conventional title whose read meets a spent budget passes" "$(is "$status" 0)"
check "says it waits for the reset, within the job's limit" \
  "$(contains "$out" "^::warning::the API budget is spent until .*; waiting [0-9]* s for it, within this job's limit at ")"
check "reads the reset off the rate_limit route once" "$(is "$(grep -c '^api rate_limit ' "$work/calls")" 1)"
check "asks the same read again after the wait" "$(is "$(grep -c '^graphql PrTitle ' "$work/calls")" 2)"
check "after the reset" "$(is "$([ "$seconds" -ge 3 ] && echo true || echo false)" true)"
# GitHub's words for it are "API rate limit already exceeded"; neither the words nor the error's
# type decide, since the rate_limit route does.
pull_request "fix(dispatch): keep the inbox order"
echo "1 3 type" > "$work/graphql-rate-limited"
run_title_in_job 1
check "a RATE_LIMITED answer whose words name no rate limit is waited out the same way: passes" "$(is "$status" 0)"
check "and says so" "$(contains "$out" '^::warning::the API budget is spent until ')"
# A reset an hour away does not fit a one-minute job: no wait, and a refusal that names both.
pull_request "fix(dispatch): keep the inbox order"
echo "1 3600" > "$work/graphql-rate-limited"
run_title_in_job 1
check "a budget spent past the job's limit is refused" "$(is "$status" 1)"
check "with no wait" "$(is "$([ "$seconds" -lt 30 ] && echo true || echo false)" true)"
check "names the reset and the job's limit" \
  "$(contains "$out" "^::error::the API budget is spent until .*, past this job's limit at ")"
check "names the read it could not make, with gh's words" \
  "$(contains "$out" "^::error::GitHub's GraphQL API did not answer the PrTitle read of #7 (gh: API rate limit already exceeded for installation ID 1.)")"
check "asks that read once" "$(is "$(grep -c '^graphql PrTitle ' "$work/calls")" 1)"

# The pr-title step on a merge group: #7's group is built on #6's, which lands with it when it
# passes. #6's title is no conventional commit subject; #7's is one. The step runs as CI runs it,
# in a checkout one commit deep of a fixture origin whose main is the commit under both entries.
echo "case: the pr-title step on a merge group behind an entry whose title fails names that entry and fails"
group_git() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name='CI test' \
    -c user.email=ci-test@example.com "$@"
}
group_origin="$work/group-origin.git"
group_fixture="$work/group-fixture"
group_git init -q --bare "$group_origin"
group_git -C "$group_origin" config uploadpack.allowAnySHA1InWant true
group_git init -q -b main "$group_fixture"
for subject in 'main, its tip' 'Keep the inbox order (#6)' 'fix(dispatch): keep the inbox order (#7)'; do
  echo "$subject" > "$group_fixture/file.txt"
  group_git -C "$group_fixture" add -A
  group_git -C "$group_fixture" commit -q -m "$subject"
done
group_main=$(group_git -C "$group_fixture" rev-parse HEAD~2)
group_ahead=$(group_git -C "$group_fixture" rev-parse HEAD~1)
group_head=$(group_git -C "$group_fixture" rev-parse HEAD)
group_git -C "$group_fixture" push -q "$group_origin" "$group_main:refs/heads/main" \
  "$group_head:refs/heads/gh-readonly-queue/main/pr-7-$group_ahead"
group_checkout="$work/group-checkout"
group_git init -q "$group_checkout"
group_git -C "$group_checkout" remote add origin "file://$group_origin"
group_git -C "$group_checkout" fetch -q --no-tags --depth=1 origin "$group_head"
group_git -C "$group_checkout" checkout -q --detach FETCH_HEAD
jq -n --arg ref "refs/heads/gh-readonly-queue/main/pr-7-$group_ahead" --arg sha "$group_head" \
  '{merge_group: {head_ref: $ref, head_sha: $sha}}' > "$work/group-event.json"
pull_request "fix(dispatch): keep the inbox order"
printf '%s' "Keep the inbox order" > "$work/title.6"
mkdir -p "$work/group-temp"
: > "$work/calls"
set +e
out=$(cd "$group_checkout" && GITHUB_EVENT_NAME=merge_group \
  GITHUB_EVENT_PATH="$work/group-event.json" GITHUB_SHA="$group_head" GITHUB_REPOSITORY=example/repo \
  RUNNER_TEMP="$work/group-temp" \
  PR_TITLE_TEST_DIR="$work" PATH="$work/bin:$PATH" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
  "$script_dir/pr-title-check.sh" 2>&1)
status=$?
set -e
check "the step fails" "$(is "$status" 1)"
check "it checks #6, the entry ahead, and #7, the group's own" \
  "$(is "$(grep '^pr-title: the title of #' <<<"$out")" $'pr-title: the title of #6\npr-title: the title of #7')"
check "it names #6 as the one whose title fails" "$(contains "$out" '^::error::the title of #6 fails the check above$')"
check "for its title" "$(contains "$out" "$conventional_error")"
check "and names no other" "$(is "$(grep -c '^::error::the title of #' <<<"$out")" 1)"
check "it read each pull request's title once" "$(is "$(< "$work/calls")" "$(read_of 6)"$'\n'"$(read_of 7)")"
check "it does not print the title" "$(is "$(contains "$out" 'Keep the inbox order')" false)"

# pr-title-check.sh reads its list of payloads on fd 3, so a check of one pull request's title that
# reads stdin cannot take the rest of the list. The case runs a copy of the script beside two
# stand-ins: a find-pr-payload.sh that prints #6's payload and #7's, and a check-pr-title.sh that
# reads all of stdin and records the pull request of the payload it is handed. The step's stdin is
# empty, so a stand-in that reads it ends at once.
echo "case: the pr-title step checks every pull request, though the check of one reads stdin"
stdin_dir="$work/pr-title-stdin"
mkdir "$stdin_dir"
cp "$script_dir/pr-title-check.sh" "$stdin_dir/"
for pull in 6 7; do
  jq -n --argjson number "$pull" '{pull_request: {number: $number}}' > "$stdin_dir/payload-$pull.json"
done
cat > "$stdin_dir/find-pr-payload.sh" <<STANDIN
#!/usr/bin/env bash
printf '%s\n' "$stdin_dir/payload-6.json" "$stdin_dir/payload-7.json"
STANDIN
cat > "$stdin_dir/check-pr-title.sh" <<'STANDIN'
#!/usr/bin/env bash
cat > /dev/null
jq -r '.pull_request.number' "$GITHUB_EVENT_PATH" >> "$(dirname "$0")/checked"
STANDIN
chmod +x "$stdin_dir/pr-title-check.sh" "$stdin_dir/find-pr-payload.sh" "$stdin_dir/check-pr-title.sh"
set +e
out=$("$stdin_dir/pr-title-check.sh" 2>&1 < /dev/null)
status=$?
set -e
check "the step passes" "$(is "$status" 0)"
check "it handed check-pr-title.sh both payloads" "$(is "$(cat "$stdin_dir/checked" 2> /dev/null)" $'6\n7')"
check "it names both pull requests" \
  "$(is "$(grep '^pr-title: the title of #' <<<"$out")" $'pr-title: the title of #6\npr-title: the title of #7')"

summary "check-pr-title.sh and pr-title-check.sh"
