#!/usr/bin/env bash
# Tests for check-pr-text.sh, part two of four: the lists GitHub's GraphQL API serves over several
# pages, a list it answers short of its total, a count that disagrees with the items it lists (read
# again, then refused), and a read it does not answer. The fixtures, the name pieces and the
# stand-in GitHub API are check-private-names-test-lib.sh's.
#
# Every case names itself by an index or a neutral label, never the assembled form, since
# `check`'s PASS/FAIL line is this script's own stdout — the CI log; the last case runs the guard
# over that captured log.
#
# Run from anywhere: .github/scripts/check-private-names-pr-lists.test.sh
# CI runs each part as a Bazel test, //:check_private_names_pr_lists_<part>_test.
set -euo pipefail
shopt -s inherit_errexit
# No tracing: a traced run would print the placeholder terms the library sets.
set +x

# shellcheck source=.github/scripts/check-private-names-test-lib.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-private-names-test-lib.sh"

second_read_lists() {
  sed -n '2s/^graphql PrText //p' "$work/calls" | jq -c '[to_entries[] | select(.value == true) | .key]'
}

pages() {
  echo "case: comment lists GitHub serves over several pages"
  clean_pr
  jq -nc --argjson author "$app" '[range(1; 101) | {id: (1000 + .), body: "fine"} + $author]' > "$work/comments.1"
  items 1101 "fine" 1102 "$company_proper Labs" > "$work/comments.2"
  run_pr_text
  check "a comment on the second page naming the company fails" "$(is "$status" 1)"
  check "names it" "$(contains "$out" 'comment:1102:1: names the company')"
  check "reads the second page by its cursor" \
    "$(contains "$(< "$work/calls")" '^graphql PrText .*"comments":true.*"commentsAfter":"1"')"
  check "stops at the second page, which says none follow" "$(is "$(grep -c '^graphql PrText ' "$work/calls")" 2)"
  check "asks the second round for the comments alone" \
    "$(is "$(second_read_lists)" '["comments"]')"

  clean_pr
  jq -nc --argjson author "$app" '[range(1; 101) | {id: (2000 + .), body: "fine"} + $author]' > "$work/reviews.1"
  run_pr_text
  check "a full first page of reviews with no second passes" "$(is "$status" 0)"
  check "reads it in one call, GitHub saying no more follow" "$(is "$(grep -c '^graphql PrText ' "$work/calls")" 1)"
  items 2101 "fine" 2102 "Blocking: see $key-7." > "$work/reviews.2"
  run_pr_text
  check "a review on the second page naming a deployment issue key fails" "$(is "$status" 1)"
  check "names it" "$(contains "$out" 'review:2102:1: names the private deployment repository')"

  clean_pr
  jq -nc --argjson author "$app" '[range(1; 101) | {id: (3000 + .), body: "fine"} + $author]' > "$work/review-comments.1"
  items 3101 "fine" 3102 "$(printf 'Nit.\n\nthe %s repository\n' "$repo")" > "$work/review-comments.2"
  run_pr_text
  check "a review comment in a review thread on the second page of threads fails" "$(is "$status" 1)"
  check "names it" "$(contains "$out" 'review-comment:3102:3: names the private deployment repository')"
  check "reads the second page of threads by its cursor" \
    "$(contains "$(< "$work/calls")" '^graphql PrText .*"threadsAfter":"1"')"

  clean_pr
  jq -nc --argjson author "$app" --arg body "$company_proper Labs" \
    '[[range(1; 102) | {id: (4000 + .), body: (if . == 101 then $body else "fine" end)} + $author]]' \
    > "$work/review-comments.1"
  run_pr_text
  check "the 101st review comment of one review thread naming the company fails" "$(is "$status" 1)"
  check "names it" "$(contains "$out" 'review-comment:4101:1: names the company')"
  check "reads that thread's comments past its first 20 by the thread's id" \
    "$(contains "$(< "$work/calls")" '^graphql ThreadComments {"thread":"thread-1-0","after":"1"}$')"
  check "and names none of the first 100" "$(is "$(contains "$out" 'review-comment:40[0-9][0-9]:')" false)"

  # A thread's first page holds 20 comments, so one answer holds at most 2,000 bodies; the rest come
  # 100 a page, here over two more reads. The stand-in pages a thread's first comments by the size
  # the query asks for, so a query that asked for 100 would read this thread in one more read.
  clean_pr
  jq -nc --argjson author "$app" --arg body "$company_proper Labs" \
    '[[range(1; 126) | {id: (4000 + .), body: (if . == 21 or . == 125 then $body else "fine" end)} + $author]]' \
    > "$work/review-comments.1"
  run_pr_text
  check "the 21st and 125th review comments of one thread naming the company fail" \
    "$(is "$(contains "$out" 'review-comment:4021:1: names the company')$(contains "$out" 'review-comment:4125:1: names the company')" truetrue)"
  check "reads that thread's two later pages by its id, the first page having held 20" \
    "$(is "$(grep -c '^graphql ThreadComments {"thread":"thread-1-0","after":"[12]"}$' "$work/calls")" 2)"

  clean_pr
  jq -nc --argjson author "$app" '[range(1; 101) | {id: (5000 + .), body: "fine"} + $author]' > "$work/comments.1"
  items 5101 "$company_proper Labs" > "$work/comments.2"
  jq -nc --argjson author "$app" '[range(1; 101) | {id: (6000 + .), body: "fine"} + $author]' > "$work/reviews.1"
  items 6101 "Blocking: see $key-7." > "$work/reviews.2"
  run_pr_text
  check "two lists with a second page each fail on both pages' items" \
    "$(is "$(contains "$out" 'comment:5101:1: names the company')$(contains "$out" 'review:6101:1: names the private')" truetrue)"
  check "read in one second round for both" "$(is "$(grep -c '^graphql PrText ' "$work/calls")" 2)"

  echo "case: a list GitHub's GraphQL API answers short of its total is refused by name"
  clean_pr
  jq -nc --argjson author "$app" '[range(1; 101) | {id: (1000 + .), body: "fine"} + $author]' > "$work/comments.1"
  items 1101 "$company_proper Labs" > "$work/comments.2"
  echo 1 > "$work/cut.comments"
  run_pr_text
  check "issue comments that stop short of their total fail" "$(is "$status" 1)"
  check "names the list and both counts" \
    "$(contains "$out" "^::error::GitHub's GraphQL API reports 101 issue comments of #7 but listed 100, so not every one can be checked")"
  clean_pr
  jq -nc --argjson author "$app" '[range(1; 101) | {id: (2000 + .), body: "fine"} + $author]' > "$work/reviews.1"
  items 2101 "fine" > "$work/reviews.2"
  echo 1 > "$work/cut.reviews"
  run_pr_text
  check "reviews that stop short fail" "$(is "$status" 1)"
  check "names them" "$(contains "$out" "^::error::GitHub's GraphQL API reports 101 reviews of #7 but listed 100")"
  clean_pr
  jq -nc --argjson author "$app" '[range(1; 101) | {id: (3000 + .), body: "fine"} + $author]' > "$work/review-comments.1"
  items 3101 "fine" > "$work/review-comments.2"
  echo 1 > "$work/cut.threads"
  run_pr_text
  check "review threads that stop short fail" "$(is "$status" 1)"
  check "names them" "$(contains "$out" "^::error::GitHub's GraphQL API reports 101 review threads of #7 but listed 100")"
  clean_pr
  jq -nc --argjson author "$app" '[[range(1; 102) | {id: (4000 + .), body: "fine"} + $author]]' > "$work/review-comments.1"
  echo 1 > "$work/cut.thread"
  run_pr_text
  check "a review thread's comments that stop short fail" "$(is "$status" 1)"
  check "names the thread and both counts" \
    "$(contains "$out" "^::error::GitHub's GraphQL API reports 101 comments in review thread 1 of #7 but listed 20,")"
}

counts() {
  echo "case: a list GitHub's GraphQL API counts other than it lists is read again, then refused"
  # GitHub's count of a list and the items it lists can disagree for a moment while an item lands:
  # run 46114422660 refused #5960 with its reviews counted 5 and listed 6, and a run of the same head
  # passed 84 s later. The stand-in counts a list one short of its items in its first N answers that
  # carry it (miscount.<list>); the check reads the list again, whole, from its first page, and
  # refuses it only when its third read still disagrees.
  for list in comments reviews threads; do
    case $list in
      comments) pages=comments name="issue comments" ;;
      reviews) pages=reviews name=reviews ;;
      threads) pages=review-comments name="review threads" ;;
    esac
    clean_pr
    items 9001 "fine" 9002 "fine" > "$work/$pages.1"
    echo 1 > "$work/miscount.$list"
    run_pr_text
    asking=$(grep "^graphql PrText .*\"$list\":true" "$work/calls" || true)
    check "$name counted one short at their first read pass at their second" "$(is "$status" 0)"
    check "$name: says they are read again, naming both counts" \
      "$(contains "$out" "^check-pr-text: GitHub's GraphQL API reports 1 $name of #7 but listed 2, so they are read again in 0 s\$")"
    check "$name: two reads ask for them" "$(is "$(wc -l <<< "$asking")" 2)"
    check "$name: the second asks for them alone" \
      "$(is "$(second_read_lists)" "$(jq -nc --arg list "$list" '[$list]')")"
    check "$name: the second asks for them from their first page, with no cursor" \
      "$(is "$(contains "$(sed -n 2p <<< "$asking")" "\"${list}After\"")" false)"
    echo 3 > "$work/miscount.$list"
    run_pr_text
    check "$name counted one short at all three reads fail" "$(is "$status" 1)"
    check "$name: the refusal names the list and both counts" \
      "$(contains "$out" "^::error::GitHub's GraphQL API reports 1 $name of #7 but listed 2, so not every one can be checked")"
    check "$name: three reads asked for them" "$(is "$(grep -c "^graphql PrText .*\"$list\":true" "$work/calls")" 3)"
    clean_pr
    jq -nc --argjson author "$app" '[range(1; 101) | {id: (9300 + .), body: "fine"} + $author]' \
      > "$work/$pages.1"
    jq -nc --argjson author "$app" '[range(101; 201) | {id: (9300 + .), body: "fine"} + $author]' \
      > "$work/$pages.2"
    items 9501 "fine" > "$work/$pages.3"
    echo 1 > "$work/cut.$list"
    echo 1 > "$work/miscount.$list"
    run_pr_text
    check "$name counted short at their first read and listed short at all three fail" \
      "$(is "$status" 1)"
    check "$name: says the first read's counts" \
      "$(contains "$out" "^check-pr-text: GitHub's GraphQL API reports 200 $name of #7 but listed 100, so they are read again in 0 s\$")"
    check "$name: and the second read's, which differ" \
      "$(contains "$out" "^check-pr-text: GitHub's GraphQL API reports 201 $name of #7 but listed 100, so they are read again in 0 s\$")"
    check "$name: the refusal names the last read's counts, which differ from the first read's" \
      "$(contains "$out" "^::error::GitHub's GraphQL API reports 201 $name of #7 but listed 100, so not every one can be checked")"
    check "$name: and no refusal names the first read's" \
      "$(is "$(contains "$out" '^::error::.*[^0-9]200[^0-9]')" false)"
  done
}

retries() {
  clean_pr
  items 9101 "fine" 9102 "fine" 9103 "fine" | jq -c '[.]' > "$work/review-comments.1"
  echo 1 > "$work/miscount.thread"
  run_pr_text
  check "a review thread's comments counted one short at their first read pass at their second" \
    "$(is "$status" 0)"
  check "says the thread's comments are read again, naming both counts" \
    "$(contains "$out" "^check-pr-text: GitHub's GraphQL API reports 2 comments in review thread 1 of #7 but listed 3, so they are read again in 0 s\$")"
  check "reads them again once, by the thread's id from their first page" \
    "$(is "$(grep '^graphql ThreadComments ' "$work/calls")" 'graphql ThreadComments {"thread":"thread-1-0","after":null}')"
  echo 3 > "$work/miscount.thread"
  run_pr_text
  check "a review thread's comments counted one short at all three reads fail" "$(is "$status" 1)"
  check "the refusal names the thread and both counts" \
    "$(contains "$out" "^::error::GitHub's GraphQL API reports 2 comments in review thread 1 of #7 but listed 3,")"
  check "after two reads again by the thread's id from their first page" \
    "$(is "$(grep -c '^graphql ThreadComments {"thread":"thread-1-0","after":null}$' "$work/calls")" 2)"
  clean_pr
  jq -nc --argjson author "$app" '[[range(1; 23) | {id: (9600 + .), body: "fine"} + $author]]' \
    > "$work/review-comments.1"
  echo 1 > "$work/cut.thread"
  echo 1 > "$work/miscount.thread"
  run_pr_text
  check "a review thread's comments counted short at their first read and listed short at all three fail" \
    "$(is "$status" 1)"
  check "says the thread's first read's counts" \
    "$(contains "$out" "^check-pr-text: GitHub's GraphQL API reports 21 comments in review thread 1 of #7 but listed 20, so they are read again in 0 s\$")"
  check "and the second read's, which differ" \
    "$(contains "$out" "^check-pr-text: GitHub's GraphQL API reports 22 comments in review thread 1 of #7 but listed 20, so they are read again in 0 s\$")"
  check "the refusal names the thread and the last read's counts, which differ from the first read's" \
    "$(contains "$out" "^::error::GitHub's GraphQL API reports 22 comments in review thread 1 of #7 but listed 20,")"
  check "and no refusal names the first read's" \
    "$(is "$(contains "$out" '^::error::.*[^0-9]21[^0-9]')" false)"
  mkdir -p "$work/sleepbin"
  cat > "$work/sleepbin/sleep" <<'SLEEP'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$(dirname "$0")/slept"
SLEEP
  chmod +x "$work/sleepbin/sleep"
  clean_pr
  items 9201 "fine" 9202 "fine" > "$work/reviews.1"
  echo 3 > "$work/miscount.reviews"
  PATH="$work/sleepbin:$PATH" GH_RETRY_SECONDS=1 run_pr_text
  check "reviews counted one short at all three reads, with waits of GH_RETRY_SECONDS=1, fail" \
    "$(is "$status" 1)"
  check "waits 1 s before the second read" \
    "$(contains "$out" "^check-pr-text: GitHub's GraphQL API reports 1 reviews of #7 but listed 2, so they are read again in 1 s\$")"
  check "and 2 s before the third" \
    "$(contains "$out" "^check-pr-text: GitHub's GraphQL API reports 1 reviews of #7 but listed 2, so they are read again in 2 s\$")"
  check "sleeps exactly those two waits, 1 s and then 2 s" \
    "$(is "$(cat "$work/sleepbin/slept" 2> /dev/null)" "$(printf '1\n2')")"

  echo "case: a read GitHub's GraphQL API does not answer is refused by name"
  clean_pr
  jq -nc --argjson author "$app" '[range(1; 101) | {id: (1000 + .), body: "fine"} + $author]' > "$work/comments.1"
  items 1101 "$company_proper Labs" > "$work/comments.2"
  echo 2 > "$work/graphql-fails"
  run_pr_text
  check "a second round that fails is refused" "$(is "$status" 1)"
  check "names the read and gh's message" \
    "$(contains "$out" "^::error::GitHub's GraphQL API did not answer the PrText read of #7 (gh: Something went wrong while executing your query.), so its text cannot be checked")"
  check "scans nothing" "$(is "$(contains "$out" 'comment:1101')" false)"
  clean_pr
  jq -nc --argjson author "$app" '[[range(1; 102) | {id: (4000 + .), body: "fine"} + $author]]' > "$work/review-comments.1"
  echo 2 > "$work/graphql-fails"
  run_pr_text
  check "a review thread's later page that fails is refused" "$(is "$status" 1)"
  check "names the read" "$(contains "$out" "^::error::GitHub's GraphQL API did not answer the ThreadComments read of #7")"

  echo "case: a list page whose total is no whole number is refused by name"
  for total in null '"300"' 300.5; do
    clean_pr
    items 101 "fine" > "$work/comments.1"
    printf '%s\n' "$total" > "$work/total.comments"
    run_pr_text
    check "comments counted as $total fail" "$(is "$status" 1)"
    check "names the list" \
      "$(contains "$out" "^::error::GitHub's GraphQL API answered no page 1 of the issue comments of #7")"
    check "and reads no REST route" "$(is "$(contains "$(< "$work/calls")" '^api ')" false)"
  done
}

run_pr_parts 'pages counts retries' "$@"
finish_self_log
summary "check-pr-text.sh's lists"
