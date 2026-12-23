#!/usr/bin/env bash
# Exercise the real pull-request text checker with edited events and a stand-in GitHub API.
set -euo pipefail
set +x

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin"
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
[[ $# = 4 && $1 = api && $2 = graphql && $3 = --input ]]
jq -e '.operationName == "PrText" and .variables.owner == "example" and
  .variables.repo == "repo" and .variables.number == 7 and
  .variables.head == "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"' "$4" > /dev/null
cat "$PR_TEXT_TEST_ANSWER"
GH
chmod +x "$work/bin/gh"

head_sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
updated_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
term=zephyr-orchard
body_edit='{"body":{"from":"Previous description"}}'
title_and_body_edit='{"title":{"from":"fix: old title"},"body":{"from":"Previous description"}}'

run_edit() {
  local changes=$1 title=$2 body=$3 terms=$4
  jq -n --arg head "$head_sha" --argjson changes "$changes" '
    {action: "edited", changes: $changes, pull_request: {number: 7, head: {sha: $head}}}
  ' > "$work/event.json"
  jq -n --arg title "$title" --arg body "$body" --arg at "$updated_at" '
    def page($nodes): {nodes: $nodes, totalCount: ($nodes | length),
      pageInfo: {hasNextPage: false, endCursor: null}};
    {data: {repository: {pullRequest: {
      title: $title, body: $body, headRefName: "fix/order", baseRefName: "main", updatedAt: $at,
      baseRef: {compare: {commits: page([{message: "fix: order"}])}},
      comments: page([]), reviews: page([]), reviewThreads: page([])
    }}}}
  ' > "$work/answer.json"
  status=0
  out=$(env -u PRIVATE_NAME_SCAN_ROOT PATH="$work/bin:$PATH" GH_READ_GH="$work/bin/gh" \
    GITHUB_EVENT_NAME=pull_request_target GITHUB_EVENT_PATH="$work/event.json" \
    GITHUB_REPOSITORY=example/repo PR_TEXT_TEST_ANSWER="$work/answer.json" \
    PR_TEXT_LIST_ONLY="${PR_TEXT_LIST_ONLY:-no}" PRIVATE_NAME_TERMS="$terms" \
    bash "$script_dir/check-pr-text.sh" 2>&1) || status=$?
}

all_rules_receipt() {
  if jq -se --arg head "$head_sha" --arg at "$updated_at" '
    . == [{mode: "with-list", rules: ["title","1","2","3","4"],
      pull_request: 7, head_sha: $head, updated_at: $at}]
  ' < <(sed -n 's/^PR_TEXT_RECEIPT //p' <<< "$out") > /dev/null 2>&1; then
    echo true
  else
    echo false
  fi
}

echo 'case: a body-only edit does not skip the public rules'
# Assemble the public-rule match so the fixture source itself does not contain it.
company='T''rajectory'
PR_TEXT_LIST_ONLY=yes run_edit "$body_edit" 'fix: keep the order' "As $company Labs found." "$term"
check 'the public rule refuses the body' "$(is "$status" 1)"
check 'the finding names the body line' "$(contains "$out" 'body:1: names the company')"
check 'the receipt records all rules' "$(all_rules_receipt)"

echo 'case: a title-and-body edit checks both the title rule and the private term list'
run_edit "$title_and_body_edit" 'fix: keep the order [skip ci]' "See the $term runbook." "$term"
check 'the check refuses the edit' "$(is "$status" 1)"
check 'the title rule refuses the skip marker' "$(contains "$out" 'PR title holds a CI skip marker')"
check 'the term rule refuses the body' "$(contains "$out" 'body:1: names a term')"
check 'the report does not print the term' "$(is "$(contains "$out" "$term")" false)"
check 'the receipt records all rules' "$(all_rules_receipt)"

echo 'case: a clean edit passes only with the private term list'
run_edit "$body_edit" 'fix: keep the order' 'Update the notes.' "$term"
check 'the edit passes' "$(is "$status" 0)"
check 'the receipt records all rules' "$(all_rules_receipt)"
run_edit "$body_edit" 'fix: keep the order' 'Update the notes.' ''
check 'an empty list fails' "$(is "$status" 2)"
check 'the guard reports the absent list' "$(contains "$out" 'PRIVATE_NAME_TERMS is unset or empty')"
check 'the failed run emits no receipt' "$(is "$(contains "$out" '^PR_TEXT_RECEIPT ')" false)"

summary 'pull-request edit checks'
