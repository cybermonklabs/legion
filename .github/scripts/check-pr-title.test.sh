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

# Refuse requests for anything but the title or the queue resolver's commit IDs.
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
[ "${1:-} ${2:-}" = 'api graphql' ] || exit 2
case ${3:-} in
  --input)
    [ "$#" -eq 4 ] || exit 2
    pull=$(jq -er 'select(.operationName == "QueuedPull" and
      .query == "query QueuedPull($owner: String!, $repo: String!, $number: Int!) { repository(owner: $owner, name: $repo) { pullRequest(number: $number) { number baseRefOid headRefOid } } }")
      | .variables.number' "$4")
    printf 'QueuedPull %s\n' "$pull" >> "$PR_TITLE_TEST_DIR/calls"
    jq -n --argjson number "$pull" --arg base 1111111111111111111111111111111111111111 \
      --arg head 2222222222222222222222222222222222222222 \
      '{data: {repository: {pullRequest: {number: $number, baseRefOid: $base, headRefOid: $head}}}}'
    ;;
  -f)
    [ "$#" -eq 10 ] && [ "$5 $6 $7 $8 $9" = '-f owner=example -f repo=repo -F' ] || exit 2
    pull=${10#number=}
    [[ $pull =~ ^[0-9]+$ ]] || exit 2
    read -r -a query <<< "${4//$'\n'/ }"
    [ "${query[*]}" = 'query=query PrTitle($owner: String!, $repo: String!, $number: Int!) { repository(owner: $owner, name: $repo) { pullRequest(number: $number) { title } } }' ] || exit 2
    printf 'PrTitle %s\n' "$pull" >> "$PR_TITLE_TEST_DIR/calls"
    if [ -f "$PR_TITLE_TEST_DIR/pr-$pull.error" ]; then
      cat "$PR_TITLE_TEST_DIR/pr-$pull.error" >&2
      exit 2
    fi
    cat "$PR_TITLE_TEST_DIR/pr-$pull.json"
    ;;
  *) exit 2 ;;
esac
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
    GITHUB_REPOSITORY=example/repo RUNNER_TEMP="$work/runner-temp" \
    GITHUB_EVENT_PATH="$work/event.json" "$script_dir/check-pr-text.sh" 2>&1) || status=$?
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
  check 'it prints no title' "$(is "$out" '')"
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
  "$(is "$status|$out" "1|::error::GitHub's GraphQL API returned no title for #7")"
printf '%s\n' 'zebracorn-fixture' > "$work/pr-7.error"
run_title
check 'an API failure names the read' \
  "$(is "$status|$(contains "$out" "could not read the title of #7\$")" '1|true')"
check 'the API diagnostic value stays out of the log' "$(is "$(contains "$out" 'zebracorn-fixture')" false)"
rm -f "$work/pr-7.error"

echo 'case: the ready-for-review step checks the live title of the event pull request'
jq -n '{action: "ready_for_review", pull_request: {number: 7, title: "fix: old title"}}' > "$work/event.json"
answer_title 7 'fix: do not skip CI [skip ci]'
status=0
out=$(env PATH="$work/bin:$PATH" GH_READ_GH="$work/bin/gh" PR_TITLE_TEST_DIR="$work" \
  GITHUB_EVENT_NAME=pull_request GITHUB_REPOSITORY=example/repo RUNNER_TEMP="$work/runner-temp" \
  GITHUB_EVENT_PATH="$work/event.json" "$script_dir/pr-title-check.sh" 2>&1) || status=$?
check 'the job fails and names the pull request' \
  "$(is "$status|$(contains "$out" '^::error::the title of #7 fails the check above$')" '1|true')"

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
(cd "$group_checkout" && PATH="$work/history-stubs:$PATH" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
  "$script_dir/fetch-main-history.sh") > /dev/null
jq -n --arg ref "refs/heads/$group_branch" --arg sha "$group_head" \
  '{merge_group: {head_ref: $ref, head_sha: $sha}}' > "$work/group-event.json"

run_group() {
  : > "$work/calls"
  status=0
  out=$(cd "$group_checkout" && env PATH="$work/bin:$PATH" GH_READ_GH="$work/bin/gh" PR_TITLE_TEST_DIR="$work" \
    GITHUB_EVENT_NAME=merge_group GITHUB_EVENT_PATH="$work/group-event.json" GITHUB_SHA="$group_head" \
    GITHUB_REPOSITORY=example/repo RUNNER_TEMP="$work/runner-temp" \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 "$script_dir/pr-title-check.sh" 2>&1) || status=$?
}

answer_title 6 'Keep the inbox order zebracorn-fixture'
answer_title 7 'fix(dispatch): keep the inbox order'
run_group
check 'the group fails for the entry ahead' "$(is "$status" 1)"
check 'it names both entries in order' \
  "$(is "$(grep '^pr-title: the title of #' <<< "$out")" $'pr-title: the title of #6\npr-title: the title of #7')"
check 'it names only the entry ahead as bad' \
  "$(is "$(grep '^::error::the title of #' <<< "$out")" '::error::the title of #6 fails the check above')"
check 'it reads each live title even after the first one fails' \
  "$(is "$(<"$work/calls")" $'QueuedPull 6\nQueuedPull 7\nPrTitle 6\nPrTitle 7')"
check 'it prints no failing title' "$(is "$(contains "$out" 'zebracorn-fixture')" false)"
answer_title 6 'fix: keep the inbox order'
run_group
check 'the same group passes with both live titles fixed' "$(is "$status" 0)"

# A check that reads stdin must not be able to consume the next group member's payload.
echo 'case: reading stdin in one check leaves all the other payloads intact'
stdin_dir="$work/pr-title-stdin"
mkdir "$stdin_dir"
cp "$script_dir/pr-title-check.sh" "$stdin_dir/"
for pull in 6 7; do
  jq -n --argjson number "$pull" '{pull_request: {number: $number}}' > "$stdin_dir/payload-$pull.json"
done
cat > "$stdin_dir/find-pr-payload.sh" <<GH
#!/usr/bin/env bash
printf '%s\n' "$stdin_dir/payload-6.json" "$stdin_dir/payload-7.json"
GH
cat > "$stdin_dir/check-pr-text.sh" <<'GH'
#!/usr/bin/env bash
cat > /dev/null
jq -r '.pull_request.number' "$GITHUB_EVENT_PATH" >> "$(dirname "$0")/checked"
GH
chmod +x "$stdin_dir/pr-title-check.sh" "$stdin_dir/find-pr-payload.sh" "$stdin_dir/check-pr-text.sh"
status=0
out=$("$stdin_dir/pr-title-check.sh" 2>&1 < /dev/null) || status=$?
check 'the step passes' "$(is "$status" 0)"
check 'it handed both payloads to the checker' "$(is "$(cat "$stdin_dir/checked" 2> /dev/null)" $'6\n7')"

summary 'pull request title checks'
