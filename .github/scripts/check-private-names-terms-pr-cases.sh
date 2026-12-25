# Sourced by check-private-names-terms.test.sh after the fixture library.

echo "case: a pull request's clean text passes with the list set"
run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
check "a clean title, body, branch, commit and no comment pass" "$(is "$status" 0)"

echo "case: a pull request's title naming a term"
run_pr_text "fix(dispatch): keep the $planted order" "Refs LEGION-7" "fix: keep the order"
check "a title naming a term fails" "$(is "$status" 1)"
check "names the title" "$(contains "$out" 'title:1: names a term')"
check "does not print the term" "$(is "$(names_planted "$out")" false)"

echo "case: a pull request's commit message naming a term"
run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" \
  "$(printf 'fix: keep the order\n\nAs the %s runbook says.\n' "$planted_dotted")"
check "a commit message naming a term fails" "$(is "$status" 1)"
check "names the commit text's line" "$(contains "$out" 'commits:3: names a term')"
check "does not print the term" "$(is "$(names_planted "$out")" false)"

echo "case: a pull request's text naming a term of the deployment's own list"
run_pr_text "fix(dispatch): keep the inbox order" "$(printf 'Line one.\nThe %s runbook says so.\n' "$planted")" \
  "fix: keep the order"
check "a body naming a term fails" "$(is "$status" 1)"
check "names the body's line" "$(contains "$out" "body:2: names a term of the deployment's own list (PRIVATE_NAME_TERMS)")"
check "does not print the term" "$(is "$(names_planted "$out")" false)"

run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order" "fix/$planted-steps"
check "a branch naming a term fails" "$(is "$status" 1)"
check "names the branch" "$(contains "$out" 'branch:1: names a term')"
check "does not print the term" "$(is "$(names_planted "$out")" false)"

clean_pr
items 101 "Looks good." 102 "Owned by ${planted_owner^^}." > "$work/comments.1"
run_pr_text
check "an issue comment naming a term fails" "$(is "$status" 1)"
check "names the comment by its id and line" "$(contains "$out" 'comment:102:1: names a term')"
check "tells the reader to delete the comment, which stays public on the page" \
  "$(contains "$out" 'delete each comment and review comment')"
check "prints neither half of the term" "$(is "$(names_planted "$out")" false)"

echo "case: a stranger whose login holds a term is skipped without the login"
clean_pr
items 407 "fine" > "$work/comments.1"
by "${planted}-fan" User NONE "$work/comments.1"
run_pr_text
check "a stranger's clean comment passes" "$(is "$status" 0)"
check "names the skipped comment by its author's association" \
  "$(contains "$out" '^skipped comment:407: its author (NONE) is not trusted$')"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"

echo "case: a pull request's text with the list unset, on a pull request and on the merge queue"
# check-pr-text.sh runs only with the list: a run whose check read no term has no verdict.
clean_pr
GITHUB_EVENT_NAME=pull_request PRIVATE_NAME_TERMS='' run_pr_text
check "a pull request's run with no list fails with exit 2" "$(is "$status" 2)"
check "and warns that the list did not run" "$(contains "$out" "$unset_warning")"
check "says the check read no term" \
  "$(contains "$out" "^::error::check-pr-text: the check did not read the private term list")"
check "prints no receipt" "$(is "$(receipts "$out")" 0)"
clean_pr
GITHUB_EVENT_NAME=merge_group PRIVATE_NAME_TERMS='' run_pr_text
check "a merge group's run fails with exit 2" "$(is "$status" 2)"
check "says the list is missing" \
  "$(contains "$out" '::error::check-private-names: PRIVATE_NAME_TERMS is unset or empty on a merge_group run')"
check "prints no receipt, since the check refused the run and applied no rule" "$(is "$(receipts "$out")" 0)"
clean_pr
export PRIVATE_NAME_PUBLIC_ONLY=yes
GITHUB_EVENT_NAME=merge_group PRIVATE_NAME_TERMS='' run_pr_text
unset PRIVATE_NAME_PUBLIC_ONLY
check "a job's PRIVATE_NAME_PUBLIC_ONLY=yes turns no rule off: with no list the run still fails" \
  "$(is "$status:$(receipts "$out")" 2:0)"

echo "case: a pull request's text check that did not reach its verdict prints no receipt"
# check-pr-text.sh and gh-read.sh copied beside a stand-in check-private-names.sh, so the check can
# end as no finished run of it does: killed after it read the list, not started, or stopped partway
# before its closing line.
stubbed="$work/stubbed-check"
mkdir -p "$stubbed"
cp "$script_dir/check-pr-text.sh" "$script_dir/gh-read.sh" "$stubbed/"
real_pr_text_script=$pr_text_script
pr_text_script="$stubbed/check-pr-text.sh"
# stub_check <shell text>: the stand-in check, which runs that text.
stub_check() {
  printf '#!/usr/bin/env bash\n%s\n' "$1" > "$stubbed/check-private-names.sh"
  chmod +x "$stubbed/check-private-names.sh"
}
stub_check 'echo "check-private-names: PRIVATE_NAME_TERMS: 3 terms read"; kill -KILL $$'
clean_pr
GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a check killed after it read the list: the run fails with the check's exit" "$(is "$status" 137)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
stub_check 'echo "check-private-names: PRIVATE_NAME_TERMS: 3 terms read"; exit 1'
GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a check that stops partway with exit 1, before its closing line: the run fails" "$(is "$status" 1)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
chmod -x "$stubbed/check-private-names.sh"
GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a check that does not start: the run fails with the shell's exit" "$(is "$status" 126)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
pr_text_script=$real_pr_text_script
# The report's sed fails on a temporary directory whose name holds a parenthesis, and loses the
# check's report with it: the run has no verdict, whatever the check's own exit was.
mkdir -p "$work/tmp(x"
TMPDIR="$work/tmp(x" GITHUB_EVENT_NAME=merge_group PRIVATE_NAME_TERMS='' run_pr_text
check "a lost report: exits 2, the check's refusal, not sed's 1" "$(is "$status" 2)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
TMPDIR="$work/tmp(x" GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a lost report from a check that passed: exits 2, no verdict" "$(is "$status" 2)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
# A read of the check's report that fails (grep's exit 2) is no "absent", and a receipt jq cannot
# write is no empty receipt: each leaves the run with no verdict. Shims put first on PATH fail only
# the receipt's own grep and jq calls and run the real tools for every other call.
shims="$work/receipt-shims"
mkdir -p "$shims"
printf '#!/usr/bin/env bash\nif [ "${1-}" = -qE ] && [[ ${2-} == *"PRIVATE_NAME_TERMS: [1-9][0-9]* terms? read"* ]]; then exit 2; fi\nexec %q "$@"\n' \
  "$(command -v grep)" > "$shims/grep"
chmod +x "$shims/grep"
clean_pr
PATH="$shims:$PATH" GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a failed read of the report's term count: exits 2, no verdict" "$(is "$status" 2)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
check "and says why" "$(contains "$out" "^::error::check-pr-text: the check's report could not be read")"
rm "$shims/grep"
printf '#!/usr/bin/env bash\nfor a in "$@"; do if [ "$a" = updated_at ]; then exit 5; fi; done\nexec %q "$@"\n' \
  "$(command -v jq)" > "$shims/jq"
chmod +x "$shims/jq"
PATH="$shims:$PATH" GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a receipt jq cannot write: exits 2, no verdict" "$(is "$status" 2)"
check "and prints no receipt, not an empty one" "$(is "$(grep -c '^PR_TEXT_RECEIPT' <<< "$out" || true)" 0)"
check "and says why" "$(contains "$out" "^::error::check-pr-text: the receipt could not be written")"
rm "$shims/jq"
# A report the script cannot print (its cat fails), and a receipt line it cannot print, each leave
# exit 2 too, not set -e's 1. The cat shim fails only on the report; BASH_ENV defines a printf that
# fails only for the receipt's format, and runs the builtin otherwise.
printf '#!/usr/bin/env bash\nif [ "${1-}" != "${1%%/report}" ]; then exit 1; fi\nexec %q "$@"\n' \
  "$(command -v cat)" > "$shims/cat"
chmod +x "$shims/cat"
PATH="$shims:$PATH" GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a report cat cannot print: exits 2, no verdict" "$(is "$status" 2)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
check "and says why" "$(contains "$out" "^::error::check-pr-text: the check's report could not be printed")"
rm "$shims/cat"
printf '%s\n' "printf() { if [ \"\${1-}\" = 'PR_TEXT_RECEIPT %s\\n' ]; then return 1; fi; builtin printf \"\$@\"; }" \
  > "$shims/no-receipt-printf.sh"
BASH_ENV="$shims/no-receipt-printf.sh" GITHUB_EVENT_NAME=pull_request_target run_pr_text
check "a receipt line that cannot be printed: exits 2, no verdict" "$(is "$status" 2)"
check "and prints no receipt" "$(is "$(receipts "$out")" 0)"
check "and says why" "$(contains "$out" "^::error::check-pr-text: the receipt could not be printed")"
rm "$shims/no-receipt-printf.sh"
# An edit of the title or the body, as private-names.yaml's pull_request_target run reads it: a
# stand-in gh of its own, under $edit_dir, that answers PrText for #7 at a fixed head and refuses
# any other read.
edit_dir="$work/edit"
mkdir -p "$edit_dir/bin"
cat > "$edit_dir/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
[[ $# = 4 && $1 = api && $2 = graphql && $3 = --input ]]
jq -e '.operationName == "PrText" and .variables.owner == "example" and
  .variables.repo == "repo" and .variables.number == 7 and
  .variables.head == "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"' "$4" > /dev/null
cat "$PR_TEXT_TEST_ANSWER"
GH
chmod +x "$edit_dir/bin/gh"

edit_head=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
edit_updated_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
body_edit='{"body":{"from":"Previous description"}}'
title_and_body_edit='{"title":{"from":"fix: old title"},"body":{"from":"Previous description"}}'

# run_edit <changes> <title> <body> <terms>: check-pr-text.sh over an edited event whose text is
# now that title and body, with that list.
run_edit() {
  local changes=$1 title=$2 body=$3 terms=$4
  jq -n --arg head "$edit_head" --argjson changes "$changes" '
    {action: "edited", changes: $changes, pull_request: {number: 7, head: {sha: $head}}}
  ' > "$edit_dir/event.json"
  jq -n --arg title "$title" --arg body "$body" --arg at "$edit_updated_at" '
    def page($nodes): {nodes: $nodes, totalCount: ($nodes | length),
      pageInfo: {hasNextPage: false, endCursor: null}};
    {data: {repository: {pullRequest: {
      title: $title, body: $body, headRefName: "fix/order", baseRefName: "main", updatedAt: $at,
      baseRef: {compare: {commits: page([{message: "fix: order"}])}},
      comments: page([]), reviews: page([]), reviewThreads: page([])
    }}}}
  ' > "$edit_dir/answer.json"
  status=0
  out=$(env -u PRIVATE_NAME_SCAN_ROOT PATH="$edit_dir/bin:$PATH" GH_READ_GH="$edit_dir/bin/gh" \
    GITHUB_EVENT_NAME=pull_request_target GITHUB_EVENT_PATH="$edit_dir/event.json" \
    GITHUB_REPOSITORY=example/repo PR_TEXT_TEST_ANSWER="$edit_dir/answer.json" \
    PR_TEXT_LIST_ONLY="${PR_TEXT_LIST_ONLY:-no}" PRIVATE_NAME_TERMS="$terms" \
    bash "$pr_text_script" 2>&1) || status=$?
}

all_rules_receipt() {
  if jq -se --arg head "$edit_head" --arg at "$edit_updated_at" '
    . == [{mode: "with-list", rules: ["title","1","2","3","4"],
      pull_request: 7, head_sha: $head, updated_at: $at}]
  ' < <(sed -n 's/^PR_TEXT_RECEIPT //p' <<< "$out") > /dev/null 2>&1; then
    echo true
  else
    echo false
  fi
}

echo "case: a body-only edit does not skip the public rules"
PR_TEXT_LIST_ONLY=yes run_edit "$body_edit" 'fix: keep the order' "As $company_proper Labs found." "$planted"
check 'the public rule refuses the body' "$(is "$status" 1)"
check 'the finding names the body line' "$(contains "$out" 'body:1: names the company')"
check 'the receipt records all rules' "$(all_rules_receipt)"

echo "case: a title-and-body edit checks both the title rule and the private term list"
run_edit "$title_and_body_edit" 'fix: keep the order [skip ci]' "See the $planted runbook." "$planted"
check 'the check refuses the edit' "$(is "$status" 1)"
check 'the title rule refuses the skip marker' "$(contains "$out" 'PR title holds a CI skip marker')"
check 'the term rule refuses the body' "$(contains "$out" 'body:1: names a term')"
check 'the report does not print the term' "$(is "$(names_planted "$out")" false)"
check 'the receipt records all rules' "$(all_rules_receipt)"

echo "case: a clean edit passes only with the private term list"
run_edit "$body_edit" 'fix: keep the order' 'Update the notes.' "$planted"
check 'the edit passes' "$(is "$status" 0)"
check 'the receipt records all rules' "$(all_rules_receipt)"
run_edit "$body_edit" 'fix: keep the order' 'Update the notes.' ''
check 'an empty list fails' "$(is "$status" 2)"
check 'the guard reports the absent list' "$(contains "$out" 'PRIVATE_NAME_TERMS is unset or empty')"
check 'the failed run emits no receipt' "$(is "$(contains "$out" '^PR_TEXT_RECEIPT ')" false)"
