#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

# The queue fixture uses its own repository, not the git environment Legion gives the job.
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin" "$work/runner-temp"

# Record and refuse every GitHub request that is not the live title query.
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
unexpected() {
  echo 'unexpected gh request' >> "$PR_TITLE_TEST_DIR/calls"
  exit 2
}
[ "$#" -eq 10 ] && [ "$1 $2 $3 $5 $6 $7 $8 $9" = 'api graphql -f -f owner=example -f repo=repo -F' ] || unexpected
[[ ${10} =~ ^number=([1-9][0-9]*)$ ]] || unexpected
pull=${BASH_REMATCH[1]}
read -r -a query <<< "${4//$'\n'/ }"
[ "${query[*]}" = 'query=query PrTitle($owner: String!, $repo: String!, $number: Int!) { repository(owner: $owner, name: $repo) { pullRequest(number: $number) { title } } }' ] || unexpected
printf 'PrTitle %s\n' "$pull" >> "$PR_TITLE_TEST_DIR/calls"
if [ -f "$PR_TITLE_TEST_DIR/pr-$pull.error" ]; then
  cat "$PR_TITLE_TEST_DIR/pr-$pull.error" >&2
  exit 2
fi
cat "$PR_TITLE_TEST_DIR/pr-$pull.json"
GH
chmod +x "$work/bin/gh"

answer_title() {
  jq -n --arg title "$2" '{data: {repository: {pullRequest: {title: $title}}}}' > "$work/pr-$1.json"
}

event_title() {
  jq -n --arg title "$1" '{number: 7, pull_request: {number: 7, title: $title}}' > "$work/event.json"
}

run_title() {
  : > "$work/calls"
  status=0
  out=$(env PATH="$work/bin:$PATH" GH_READ_GH="$work/bin/gh" PR_TITLE_TEST_DIR="$work" \
    GITHUB_EVENT_NAME=pull_request GITHUB_REPOSITORY=example/repo RUNNER_TEMP="$work/runner-temp" \
    GITHUB_EVENT_PATH="$work/event.json" "$script_dir/pr-title-check.sh" 2>&1) || status=$?
}

echo 'case: conventional titles pass, nonconventional titles and skip markers fail without logging them'
event_title 'fix: a title from the event'
answer_title 7 'Keep the inbox order zebracorn-fixture'
run_title
check 'nonconventional title fails' "$(is "$status" 1)"
check 'the error states the format' "$(contains "$out" '^::error::PR title must be a conventional commit subject')"
check 'the error omits the title' "$(is "$(contains "$out" 'zebracorn-fixture')" false)"

for marker in '[skip ci]' '[CI Skip]' '[no ci]' '[skip actions]' '[actions skip]'; do
  answer_title 7 "fix(dispatch): keep the inbox order $marker zebracorn-fixture"
  run_title
  check "title with $marker fails" "$(is "$status" 1)"
  check 'the error names the skip marker rule, not the title' \
    "$(is "$(contains "$out" '^::error::PR title holds a CI skip marker')|$(contains "$out" 'zebracorn-fixture')" 'true|false')"
done

for title in 'fix(dispatch): skip ci in the inbox order zebracorn-fixture' 'feat!: keep the inbox order'; do
  answer_title 7 "$title"
  run_title
  check 'conventional title without a marker passes' "$(is "$status" 0)"
  check 'it reads only the title in one request' "$(is "$(<"$work/calls")" 'PrTitle 7')"
  check 'it prints the number, not the title' "$(is "$out" 'pr-title: the title of #7')"
done

echo 'case: an edit wins over the title at the time of the event'
answer_title 7 'Keep the inbox order'
run_title
check 'a clean event title does not hide a bad live title' "$(is "$status" 1)"
event_title 'Keep the inbox order'
answer_title 7 'fix(dispatch): keep the inbox order'
run_title
check 'a bad event title does not hide a clean live title' "$(is "$status" 0)"

echo 'case: a missing title or an API error refuses the title without printing the response'
printf '%s\n' '{"data":{"repository":{"pullRequest":{"title":null}}}}' > "$work/pr-7.json"
run_title
check 'a missing title fails and names the pull request' \
  "$(is "$status|$(grep '^::error::GitHub' <<< "$out")" "1|::error::GitHub's GraphQL API returned no title for #7")"
printf '%s\n' 'zebracorn-fixture' > "$work/pr-7.error"
run_title
check 'an API failure names the read' \
  "$(is "$status|$(contains "$out" "could not read the title of #7\$")" '1|true')"
check 'the API diagnostic value stays out of the log' "$(is "$(contains "$out" 'zebracorn-fixture')" false)"
rm -f "$work/pr-7.error"

echo 'case: the ready-for-review step checks the live title of the event pull request'
jq -n '{action: "ready_for_review", pull_request: {number: 7, title: "fix: old title"}}' > "$work/event.json"
answer_title 7 'fix: do not skip CI [skip ci]'
run_title
check 'the job fails and names the pull request' \
  "$(is "$status|$(contains "$out" '^::error::the title of #7 fails the check above$')" '1|true')"

echo 'case: an event without a valid pull request number is refused before any title read'
for number in null '"7"' 0 1.5; do
  jq -n --argjson number "$number" '{number: 7, pull_request: {number: $number}}' > "$work/event.json"
  run_title
  check "it refuses pull_request.number=$number" \
    "$(is "$status|$out|$(<"$work/calls")" '1|::error::the event payload carries no pull request number|')"
done

echo 'case: the merge-group step checks the current titles of every entry in queue order'
group_git() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name='CI test' \
    -c user.email=ci-test@example.com "$@"
}
group_origin="$work/group-origin.git"
group_fixture="$work/group-fixture"
group_git init -q --bare "$group_origin"
group_git -C "$group_origin" config uploadpack.allowAnySHA1InWant true
group_git -C "$group_origin" config uploadpack.allowFilter true
group_git init -q -b main "$group_fixture"
for subject in 'main, its tip' 'fix: keep the order (#6)' 'fix: keep the order (#7)'; do
  printf '%s\n' "$subject" > "$group_fixture/file.txt"
  group_git -C "$group_fixture" add -A
  group_git -C "$group_fixture" commit -q -m "$subject"
done
group_main=$(group_git -C "$group_fixture" rev-parse HEAD~2)
group_ahead=$(group_git -C "$group_fixture" rev-parse HEAD~1)
group_head=$(group_git -C "$group_fixture" rev-parse HEAD)
group_branch="gh-readonly-queue/main/pr-7-$group_ahead"
group_git -C "$group_fixture" push -q "$group_origin" "$group_main:refs/heads/main" \
  "$group_head:refs/heads/$group_branch"
group_checkout="$work/group-checkout"
group_git clone -q --depth=1 --no-tags --single-branch --branch "$group_branch" \
  "file://$group_origin" "$group_checkout"
# The history step's process cleanup must not touch the host's other git processes.
mkdir "$work/history-stubs"
for tool in pkill pgrep; do
  printf '#!/usr/bin/env bash\nexit 1\n' > "$work/history-stubs/$tool"
  chmod +x "$work/history-stubs/$tool"
done

group_event() {
  jq -n --arg ref "$1" --arg sha "$group_head" \
    '{merge_group: {head_ref: $ref, head_sha: $sha}}' > "$work/group-event.json"
}

run_group() {
  local checker=${1:-"$script_dir/pr-title-check.sh"}
  : > "$work/calls"
  status=0
  out=$(cd "$group_checkout" && env PATH="$work/bin:$PATH" GH_READ_GH="$work/bin/gh" PR_TITLE_TEST_DIR="$work" \
    GITHUB_EVENT_NAME=merge_group GITHUB_EVENT_PATH="$work/group-event.json" GITHUB_SHA="$group_head" \
    GITHUB_REPOSITORY=example/repo RUNNER_TEMP="$work/runner-temp" \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 "$checker" 2>&1 < /dev/null) || status=$?
}

group_event "refs/heads/$group_branch"
run_group
check 'a shallow checkout fails without reading a title' "$(is "$status|$(<"$work/calls")" '1|')"
check 'the failure says the range is unknown' \
  "$(contains "$out" "^::error::edited-migrations-base.sh exited 2, so main's commit under the merge group of #7, ")"
(cd "$group_checkout" && PATH="$work/history-stubs:$PATH" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
  "$script_dir/fetch-main-history.sh") > /dev/null

answer_title 6 'Keep the inbox order zebracorn-fixture'
answer_title 7 'fix(dispatch): keep the inbox order'
run_group
check 'the group fails for the entry ahead' "$(is "$status" 1)"
check 'it names both entries in order' \
  "$(is "$(grep '^pr-title: the title of #' <<< "$out")" $'pr-title: the title of #6\npr-title: the title of #7')"
check 'it names only the entry ahead as bad' \
  "$(is "$(grep '^::error::the title of #' <<< "$out")" '::error::the title of #6 fails the check above')"
check 'it reads each live title even after the first one fails' \
  "$(is "$(<"$work/calls")" $'PrTitle 6\nPrTitle 7')"
check 'it prints no failing title' "$(is "$(contains "$out" 'zebracorn-fixture')" false)"
answer_title 6 'fix: keep the inbox order'
run_group
check 'the same group passes with both live titles fixed' "$(is "$status" 0)"
check 'the group only reads the two titles' "$(is "$(<"$work/calls")" $'PrTitle 6\nPrTitle 7')"

group_event "$group_branch"
run_group
check 'the unprefixed queue ref gives the same titles' "$(is "$status|$(<"$work/calls")" $'0|PrTitle 6\nPrTitle 7')"

echo 'case: invalid queue refs and ranges are refused before any title read'
for ref in refs/heads/main "refs/heads/${group_branch%?}" "refs/heads/gh-readonly-queue/main/pr-0-$group_ahead"; do
  group_event "$ref"
  run_group
  check "it refuses $ref without reading a title" "$(is "$status|$(<"$work/calls")" '1|')"
  check 'the error names the ref and the expected shape' \
    "$(contains "$out" "^::error::merge_group.head_ref '$ref' names no queued pull request (want refs/heads/gh-readonly-queue/<base>/pr-<number>-<40 hex>)\$")"
done
group_event "refs/heads/gh-readonly-queue/main/pr-8-$group_ahead"
run_group
check 'a range without the named member fails without reading a title' "$(is "$status|$(<"$work/calls")" '1|')"
check 'the error names the missing pull request' "$(contains "$out" 'and not #8, the pull request its branch names$')"

echo 'case: an unread title fails the group without hiding a later title check'
group_event "refs/heads/$group_branch"
printf '%s\n' 'zebracorn-fixture' > "$work/pr-6.error"
run_group
check 'the group fails but still reads both titles' "$(is "$status|$(<"$work/calls")" $'1|PrTitle 6\nPrTitle 7')"
check 'the error names the unread title without printing the API response' \
  "$(is "$(contains "$out" "could not read the title of #6\$")|$(contains "$out" 'zebracorn-fixture')" 'true|false')"
rm -f "$work/pr-6.error"

# A checker that reads stdin must not be able to consume the next group member's number.
echo 'case: reading stdin in one check leaves the other member numbers available'
stdin_dir="$work/pr-title-stdin"
mkdir "$stdin_dir"
cp "$script_dir/pr-title-check.sh" "$stdin_dir/"
ln -s "$script_dir/merge-group-entries.sh" "$script_dir/edited-migrations-base.sh" "$stdin_dir/"
cat > "$stdin_dir/check-pr-text.sh" <<'GH'
#!/usr/bin/env bash
cat > /dev/null
printf '%s\n' "${1:?the checker must be given a pull request number}" >> "$(dirname "$0")/checked"
GH
chmod +x "$stdin_dir/pr-title-check.sh" "$stdin_dir/check-pr-text.sh"
run_group "$stdin_dir/pr-title-check.sh"
check 'the step passes' "$(is "$status" 0)"
check 'it handed both numbers to the checker' "$(is "$(cat "$stdin_dir/checked" 2> /dev/null)" $'6\n7')"

group_git -C "$group_checkout" commit -q --allow-empty -m 'zebracorn-fixture names no pull request'
group_head=$(group_git -C "$group_checkout" rev-parse HEAD)
group_event "refs/heads/$group_branch"
run_group
check 'a range with an unnamed commit fails without reading a title' "$(is "$status|$(<"$work/calls")" '1|')"
check 'the error names the commit without logging its subject' \
  "$(is "$(contains "$out" "^::error::commit $group_head of the merge group of #7 names no pull request: ")|$(contains "$out" 'zebracorn-fixture')" 'true|false')"

summary 'pull request title checks'
