#!/usr/bin/env bash
# Tests for check-pr-text.sh, part one of four: the title, body, branch name, commit messages,
# live edits, receipts, issue comments, reviews, review comments and bare internal hosts. The
# other parts are check-private-names-pr-{history,lists,reads}.test.sh. The fixtures, name pieces
# and stand-in GitHub API are check-private-names-test-lib.sh's.
#
# Every case names itself by an index or a neutral label, never the assembled form, since
# `check`'s PASS/FAIL line is this script's own stdout — the CI log; the last case runs the guard
# over that captured log.
#
# Run from anywhere: .github/scripts/check-private-names-pr-text.test.sh
# CI runs each part as a Bazel test, //:check_private_names_pr_text_<part>_test.
set -euo pipefail
shopt -s inherit_errexit
# No tracing: a traced run would print the placeholder terms the library sets.
set +x

# shellcheck source=.github/scripts/check-private-names-test-lib.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-private-names-test-lib.sh"

titles() {
  echo "case: a pull request's title, body, branch name and commits, which reach main and its release notes"
  run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
  check "a clean title, body and commits pass" "$(is "$status" 0)"
  check "reads the pull request metadata in one GraphQL call" "$(is "$(< "$work/calls")" "$(grep '^graphql PrText ' "$work/calls")")"
  check "and that is the only call" "$(is "$(wc -l < "$work/calls")" 1)"

  run_pr_text "fix(dispatch): keep the inbox order ($key-7)" "Refs LEGION-7" "fix: keep the order"
  check "a title naming a deployment issue key fails" "$(is "$status" 1)"
  check "names the title" "$(contains "$out" 'title:1: names the private deployment repository')"
  check "does not print the key" "$(is "$(contains "$out" "$key")" false)"

  run_pr_text "Keep the inbox order" "Refs LEGION-7" "fix: keep the order"
  check "a title that is no conventional commit subject fails" "$(is "$status" 1)"
  check "says the title must be one" \
    "$(contains "$out" '^::error::PR title must be a conventional commit subject (type(scope): summary)')"
  check "does not print the title" "$(is "$(contains "$out" 'Keep the inbox order')" false)"

  run_pr_text "feat!: keep the inbox order" "Refs LEGION-7" "fix: keep the order"
  check "a breaking change with no scope passes" "$(is "$status" 0)"

  for marker in '[skip ci]' '[CI Skip]' '[no ci]' '[skip actions]' '[actions skip]'; do
    run_pr_text "fix(dispatch): keep the inbox order $marker" "Refs LEGION-7" "fix: keep the order"
    check "a title holding $marker fails" "$(is "$status" 1)"
    check "  and says GitHub starts no push run of it" \
      "$(contains "$out" '^::error::PR title holds a CI skip marker')"
  done
  run_pr_text "fix(dispatch): skip ci in the inbox order" "Refs LEGION-7" "fix: keep the order"
  check "a title that names skipping without a marker passes" "$(is "$status" 0)"
}

edits() {
  echo "case: an edit after the event: the pull request's title and body as they are now are checked"
  write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
  jq --arg key "$key" '.title = "fix(dispatch): keep the inbox order (\($key)-7)"' "$work/pull" > "$work/pull.next"
  mv "$work/pull.next" "$work/pull"
  run_pr_text
  check "a title edited to name a deployment issue key fails although the event's was clean" "$(is "$status" 1)"
  check "names the title" "$(contains "$out" 'title:1: names the private deployment repository')"
  write_pr_text "Keep the inbox order" "Refs LEGION-7" "fix: keep the order"
  jq '.title = "fix(dispatch): keep the inbox order"' "$work/pull" > "$work/pull.next"
  mv "$work/pull.next" "$work/pull"
  run_pr_text
  check "a title edited to a conventional one passes although the event's was not" "$(is "$status" 0)"

  run_pr_text "fix(dispatch): keep the inbox order" "$(printf 'Line one.\nAs %s Labs found.\n' "$company_proper")" "fix: keep the order"
  check "a body naming the company fails" "$(is "$status" 1)"
  check "names the body's line" "$(contains "$out" 'body:2: names the company')"

  run_pr_text "fix(dispatch): keep the inbox order" "" "fix: keep the order"
  check "an empty body passes" "$(is "$status" 0)"

  run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order" "fix/$key-7"
  check "a branch naming a deployment issue key fails" "$(is "$status" 1)"
  check "names the branch" "$(contains "$out" 'branch:1: names the private deployment repository')"
  check "does not print the key" "$(is "$(contains "$out" "$key")" false)"

  run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" \
    "$(printf 'fix: keep the order\n\nCo-authored-by: A <a@%s%s.example>\n' "$company" "$labs")"
  check "a commit message naming the company fails" "$(is "$status" 1)"
  check "names the commit messages' line" "$(contains "$out" 'commits:3: names the company')"

  run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order" "fix/keep-the-order" \
    "a@$company$labs.example"
  check "a commit's author email naming the company passes, with a clean message" "$(is "$status" 0)"
  check "does not print the domain" "$(is "$(contains "$out" "$company$labs")" false)"

  run_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order" "fix/keep-the-order" \
    "dev@example.com" "a@$company$labs.example"
  check "a commit's committer email naming the company passes, with a clean message and author" "$(is "$status" 0)"
  check "does not print the domain" "$(is "$(contains "$out" "$company$labs")" false)"

  echo "case: each scan records the pull request, the event head and the live updated_at"
  # A later reading tells which edits a run covered from this line alone, by the pull request's
  # updatedAt from the answer the run read its text from. The pull request as GitHub has it now
  # differs from the event's here, so the receipt is the answer's.
  write_pr_text "fix(dispatch): keep the inbox order" "Refs LEGION-7" "fix: keep the order"
  jq '.title = "fix(dispatch): keep the edited order" | .body = "Line one.\nRefs LEGION-7\n"
    | .updated_at = "2026-12-18T10:11:12Z"' "$work/pull" > "$work/pull.next"
  mv "$work/pull.next" "$work/pull"
  run_pr_text
  check "passes" "$(is "$status" 0)"
  check "prints one receipt for the event and the live updated_at" \
    "$(receipt_is "$out" 2026-12-18T10:11:12Z)"
  check "the receipt holds no text of the title or the body" \
    "$(is "$(contains "$(receipt "$out")" 'edited order'):$(contains "$(receipt "$out")" 'Line one')" false:false)"
  edited_receipt=$(receipt "$out")
  check "one marker cannot contain another value before the receipt" \
    "$(is "$(receipt_is "PR_TEXT_RECEIPT {} $edited_receipt" 2026-12-18T10:11:12Z)" false)"
  check "one marker cannot contain another value after the receipt" \
    "$(is "$(receipt_is "PR_TEXT_RECEIPT $edited_receipt {}" 2026-12-18T10:11:12Z)" false)"
  bad_mode=$(jq -c '.mode = false' <<< "$edited_receipt")
  check "a receipt with a non-string mode is rejected" \
    "$(is "$(receipt_is "PR_TEXT_RECEIPT $bad_mode" 2026-12-18T10:11:12Z)" false)"
  PRIVATE_NAME_PUBLIC_ONLY=yes run_pr_text
  check "a job's PRIVATE_NAME_PUBLIC_ONLY=yes leaves the scan result and receipt intact" \
    "$(is "$status:$(receipts "$out"):$(receipt "$out")" "0:1:$edited_receipt")"
  run_pr_text "Keep the inbox order" "Refs LEGION-7" "fix: keep the order"
  check "a run whose title fails prints its receipt too" \
    "$(is "$status:$(receipt_is "$out" 2026-12-18T09:30:00Z)" 1:true)"

  long_body=$(printf '%.0s–' {1..50000})
  run_pr_text "fix(dispatch): keep the inbox order" "$long_body" "fix: keep the order"
  check "a body larger than one environment variable may hold is read" "$(is "$status" 0)"
}

conversation() {
  echo "case: a pull request's issue comments, reviews and review comments, public on its page"
  clean_pr
  items 101 "Looks good." 102 "$(printf 'Two lines.\nThe second is clean too.')" > "$work/comments.1"
  items 201 "Approved." 202 "" > "$work/reviews.1"
  jq -c '.[1].body = null' "$work/reviews.1" > "$work/reviews.next" && mv "$work/reviews.next" "$work/reviews.1"
  items 301 "A nit on this line." > "$work/review-comments.1"
  run_pr_text
  check "a clean set of comments, reviews (one with no body) and review comments passes" "$(is "$status" 0)"
  check "reads them in one GraphQL call" "$(is "$(grep -c '^graphql PrText ' "$work/calls")" 1)"
  check "asks for the issue comments" "$(contains "$(< "$work/calls")" '^graphql PrText .*"comments":true')"
  check "asks for the reviews" "$(contains "$(< "$work/calls")" '^graphql PrText .*"reviews":true')"
  check "asks for the review threads, each with its review comments" \
    "$(contains "$(< "$work/calls")" '^graphql PrText .*"threads":true')"
  check "makes no REST call" "$(is "$(contains "$(< "$work/calls")" '^api ')" false)"

  clean_pr
  items 101 "Looks good." 102 "$(printf 'Line one.\nAs %s Labs found.\n' "$company_proper")" > "$work/comments.1"
  run_pr_text
  check "an issue comment naming the company fails" "$(is "$status" 1)"
  check "names the comment by its id and line" "$(contains "$out" 'comment:102:2: names the company')"
  check "names no other comment" "$(is "$(contains "$out" 'comment:101')" false)"
  check "does not print the name" "$(is "$(contains "$out" "$company_proper")" false)"
  check "says how to take a comment down" "$(contains "$out" 'delete each comment')"

  clean_pr
  items 201 "Approved." 202 "Blocking: see $key-7." > "$work/reviews.1"
  run_pr_text
  check "a review body naming a deployment issue key fails" "$(is "$status" 1)"
  check "names the review by its id and line" "$(contains "$out" 'review:202:1: names the private deployment repository')"
  check "does not call it a review comment" "$(is "$(contains "$out" 'review-comment:202')" false)"
  check "does not print the key" "$(is "$(contains "$out" "$key")" false)"

  clean_pr
  items 301 "A nit." 302 "$(printf 'Nit.\n\nSee https://listener.%s.%s/x\n' "$internal" "$private_host_suffix")" > "$work/review-comments.1"
  run_pr_text
  check "a review comment naming a private host fails" "$(is "$status" 1)"
  check "names the review comment by its id and line" "$(contains "$out" 'review-comment:302:3: names a private internal host')"
  check "does not print the host" "$(is "$(contains "$out" "$private_host_suffix")" false)"
  check "says how to take a review comment down" "$(contains "$out" 'delete each comment and review comment')"

  echo "case: a pull request's own text refuses a host that ends in .internal, which the tree passes"
  # Each form of the ending in the body, one a line: a port, a path, a blank, a quote, a bracket, a
  # sentence's full stop, and the end of the line; and one in the title, a commit message, a comment,
  # a review and a review comment.
  bare="wobble.$internal"
  bare_forms=(
    "Point it at $bare:4000 now."
    "See https://$bare/x for it."
    "Reach $bare over the VPN."
    "The host is \"$bare\" today."
    "(or $bare)"
    "Reach it at $bare. Then go."
    "It answers at $bare"
  )
  write_pr_text "fix(dispatch): reach $bare:4000" "$(printf '%s\n' "${bare_forms[@]}")" \
    "fix: keep the order at https://$bare/x"
  items 801 "Seen at $bare:4000." > "$work/comments.1"
  items 802 "Blocking: $bare/x answers." > "$work/reviews.1"
  items 803 "Nit: ($bare)" > "$work/review-comments.1"
  run_pr_text
  check "fails" "$(is "$status" 1)"
  for index in "${!bare_forms[@]}"; do
    check "body form $index is named at its line" "$(contains "$out" "body:$((index + 1)): names a private internal host")"
  done
  check "names the title" "$(contains "$out" 'title:1: names a private internal host')"
  check "names the commit message" "$(contains "$out" 'commits:1: names a private internal host')"
  check "names the comment" "$(contains "$out" 'comment:801:1: names a private internal host')"
  check "names the review" "$(contains "$out" 'review:802:1: names a private internal host')"
  check "names the review comment" "$(contains "$out" 'review-comment:803:1: names a private internal host')"
  check "counts the twelve" "$(contains "$out" '^check-private-names: 12 finding(s)')"
  write_pr_text "fix(dispatch): keep the inbox order" \
    "$(printf 'http://metadata.google.%s/computeMetadata/v1/\nhost.docker.%s:8080\nwobble.%s.%s:4000\nwobble.%sx is one word\n' \
      "$internal" "$internal" "$internal" "$example_host_suffix" "$internal")" "fix: keep the order"
  run_pr_text
  check "the two well-known names, the example host and a longer word pass" "$(is "$status" 0)"
  write_pr_text "fix(dispatch): keep the inbox order" \
    "$(printf 'x-metadata.google.%s/\na.host.docker.%s:8080\n' "$internal" "$internal")" "fix: keep the order"
  run_pr_text
  check "a longer name that holds one of them fails" "$(is "$status" 1)"
  check "names both lines" \
    "$(is "$(contains "$out" 'body:1: names a private')$(contains "$out" 'body:2: names a private')" truetrue)"
  dollar='$'
  write_pr_text "fix(dispatch): keep the inbox order" \
    "$(printf '%s\n' "${dollar}{GCE_METADATA_HOST:-metadata.google.$internal}" "set nats.${internal}_url first" \
      "import Std.${internal^}.UV.System" "it ends with Std.${internal^}." "see -metadata.google.$internal:80")" \
    "fix: keep the order"
  run_pr_text
  check "a shell default and a lone hyphen before the metadata server, an identifier and two namespaces pass" \
    "$(is "$status" 0)"
  bare_edges=(
    "see _${bare}_ there"
    "see -$bare:80 there"
    "vm-1.c.$bare--then"
    "see Std.${internal^} here"
  )
  write_pr_text "fix(dispatch): keep the inbox order" "$(printf '%s\n' "${bare_edges[@]}")" "fix: keep the order"
  run_pr_text
  check "the edge forms fail" "$(is "$status" 1)"
  for index in "${!bare_edges[@]}"; do
    check "edge form $index is named at its line" "$(contains "$out" "body:$((index + 1)): names a private internal host")"
  done
  root=$(fixture bare-host-value)
  PRIVATE_NAME_BARE_HOSTS=maybe run_check "$root"
  check "a PRIVATE_NAME_BARE_HOSTS that is neither yes nor no exits 2" "$(is "$status" 2)"
  check "and says so" "$(contains "$out" '^check-private-names: PRIVATE_NAME_BARE_HOSTS must be yes or no')"

  clean_pr
  printf 'A NUL here:\0 the %s repository\n' "$repo" > "$work/comment-body"
  jq -nc --rawfile body "$work/comment-body" --argjson author "$app" '[{id: 103, body: $body} + $author]' \
    > "$work/comments.1"
  run_pr_text
  check "a comment holding a NUL byte is still read" "$(is "$status" 1)"
  check "names it" "$(contains "$out" 'comment:103:1: names the private deployment repository')"
}

run_pr_parts 'titles edits conversation' "$@"
finish_self_log
summary "check-pr-text.sh's text"
