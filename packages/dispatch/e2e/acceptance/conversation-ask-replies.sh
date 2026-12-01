#!/usr/bin/env bash
# Second driver of check c-conversation-holds-the-discussion of the issue tree's Verification
# document: over a database an earlier release wrote, the tree read (GET /api/v1/issues/{key}/tree,
# across its cursor pages and its comments_before pages, with no new write after the boot) answers
# exactly R2's set of ask replies (comments carrying ask_id and no reply_to). It serves the spec's
# requirements r-queries and r-conversation-parent, and the root's r-document-tree.
#
# It runs over infra_1253_upgrade, which it drops and creates again. Sections:
#   setup    empties the database DATABASE_URL names, boots the earlier release (BASELINE_SHA or
#            BASELINE_BINARY) through lib-baseline.sh, signs DEV_SIGNIN_LOGIN in, and creates
#            PROJECT.
#   earlier  through the earlier release's HTTP API, creates one issue and writes six asks with
#            replies carrying ask_id and no reply_to:
#              - an ask the agent opened and the person answered, with an agent reply (written
#                first, before 205 newer person comments, so the reply sits on a comments_before
#                page rather than page 1);
#              - an ask the person opened, with an agent reply;
#              - an ask the agent opened and the person declined with a note, with an agent reply;
#              - an open ask the agent opened, with an agent reply and a person reply in its thread;
#              - an open ask the agent opened with an agent reply alone (no person wrote in it: R2
#                leaves the reply out);
#              - an ask the agent opened and the person declined with no note, with an agent reply
#                (a decline with no note holds no words: R2 leaves the reply out).
#            It verifies on the earlier release that GET /api/v1/issues/{key}/asks?state=all&thread=1
#            lists all seven replies in thread.replies with ask_id set and reply_to null, then stops
#            the earlier release's server.
#   boot     boots this head's server (the stamped envoy-dispatch on PATH) over that database with
#            the hold settings of lib-tree.sh, waits for the boot backfill and head projection marks
#            to settle (tree_wait_backfill), and asserts the issue holds its head mark.
#   read     with no new write on the issue, reads GET /api/v1/issues/{key}/tree across every cursor
#            page and every comments_before page until both cursors are null: the first read and
#            each comments_before page are each followed through their own cursor, with the same
#            comments_before beside it, until that cursor is null. It asserts that all
#            six asks are answered as ask nodes, that each of R2's five included ask replies is
#            answered once as a comment node in role tree under its ask (and that the oldest one,
#            under the answered ask, arrives on a comments_before page), that neither of R2's two
#            excluded ask replies appears on any cursor page or comments_before page, and that
#            GET /api/v1/issues/{key}/asks?state=all&thread=1 at the head still lists all seven
#            replies with ask_id set and reply_to null.
#
# Inputs: DATABASE_URL (a loopback database whose name ends _upgrade, which this driver drops and
# creates again), PROJECT (CORE), DEV_SIGNIN_LOGIN (alice), DISPATCH_TOKEN (the agent bearer both
# servers accept), BASELINE_SHA or BASELINE_BINARY (lib-baseline.sh's), and the stamped
# envoy-dispatch of this head on PATH. Each unmet input exits 2.
#
# Each passing check prints `PASS: <section> <what>`; the first failing one prints
# `FAIL: <section> <what>: <observed>` on stderr and the script exits 1. It prints no SKIP line, and
# its last line is `PASS: conversation-ask-replies.sh complete <N> sections`.
#
# Every check is `cmd || fail …`, never part of an `&&` list: under `set -e` a failing command
# anywhere but last in such a list does not stop the script.

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DATABASE_URL=postgres://<user>@127.0.0.1:<port>/infra_1253_upgrade?sslmode=disable \
         DISPATCH_TOKEN=e2e-token PROJECT=CORE DEV_SIGNIN_LOGIN=alice \
         {BASELINE_SHA=<commit> | BASELINE_BINARY=<path>} \
         bash e2e/acceptance/conversation-ask-replies.sh
       (run from packages/dispatch with the stamped envoy-dispatch of this head on PATH; the driver
       drops and creates the database DATABASE_URL names, whose name ends _upgrade)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
# shellcheck source-path=SCRIPTDIR source=lib-baseline.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-baseline.sh"
# shellcheck source-path=SCRIPTDIR source=lib-tree.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-tree.sh"
# shellcheck source-path=SCRIPTDIR source=seed-corpus.sh
. "$(dirname "${BASH_SOURCE[0]}")/seed-corpus.sh"

readonly driver=conversation-ask-replies.sh
require_env DATABASE_URL PROJECT DEV_SIGNIN_LOGIN
require_commands curl jq psql
command -v envoy-dispatch >/dev/null || {
  printf '%s: envoy-dispatch is not on PATH: build ./cmd/dispatch of this head, stamped with its commit\n' "$driver" >&2
  usage
  exit 2
}
# shellcheck disable=SC2153 # PROJECT is the caller's input, checked by name above
project="$PROJECT"
readonly project
# Not readonly: lib-baseline.sh's baseline_boot takes a local of that name.
# shellcheck disable=SC2031 # the run's own DATABASE_URL, which no server's subshell changes
database_url="$DATABASE_URL"
readonly person_login="$DEV_SIGNIN_LOGIN"
loopback_database_url "$database_url" || {
  printf '%s: DATABASE_URL names no single loopback database: this driver drops and creates it\n' "$driver" >&2
  exit 2
}

# More than one comment page (200) of newer person comments written after the oldest ask reply, so
# that reply sits on a comments_before page and the read must follow comments_before to answer it.
readonly filler_comments=205

work_dir
sections=0
cleanup() {
  local code=$?
  trap - EXIT INT TERM
  tree_stop_head
  baseline_stop
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# car_ask_reply AS SECTION ASK BODY: posts a reply in ASK's thread (ask_id set, reply_to omitted)
# as AS (agent or person), asserts the response carries ask_id=ASK and reply_to=null, and sets
# corpus_item to the reply's id.
car_ask_reply() {
  local as="$1" section="$2" ask="$3" body_text="$4" actor='null'
  [[ "$as" != agent ]] || actor="$(tree_actor)"
  tree_request "$as" POST "/api/v1/issues/$key/comments" "$(jq -cn --arg a "$ask" --arg b "$body_text" \
    --argjson actor "$actor" \
    '{body: $b, ask_id: $a} + (if $actor == null then {} else {actor: $actor} end)')"
  tree_want 201 "$section" "$as replies under ask $ask"
  tree_field "$section" "$as replies under ask $ask" .id
  corpus_item="$tree_value"
  expect "$section" "reply $corpus_item carries ask_id=$ask and reply_to=null" \
    "$(jq -cn --arg a "$ask" '[$a, null]')" '[.ask_id, .reply_to]'
}

# car_check_asks_thread SECTION FILE: asserts that the asks?state=all&thread=1 response in FILE
# lists every seeded ask reply in its ask's thread.replies with ask_id set and reply_to null.
car_check_asks_thread() {
  local section="$1" file="$2" pair ask_id reply_id shape held
  for pair in \
    "answered:$answered_ask:$answered_reply" \
    "person-authored:$person_ask:$person_ask_reply" \
    "declined-with-note:$noted_ask:$noted_reply" \
    "person-commented-agent:$person_thread_ask:$person_thread_agent_reply" \
    "person-commented-user:$person_thread_ask:$person_thread_user_reply" \
    "agent-only:$open_agent_ask:$open_agent_reply" \
    "declined-no-note:$silent_ask:$silent_reply"; do
    IFS=':' read -r shape ask_id reply_id <<<"$pair"
    held="$(jq -c --arg a "$ask_id" --arg r "$reply_id" \
      '[.[] | select(.id == $a) | .thread.replies[]? | select(.id == $r) | {ask_id, reply_to}]' "$file")"
    [[ "$held" == "[{\"ask_id\":\"$ask_id\",\"reply_to\":null}]" ]] ||
      fail "$section" "asks?state=all&thread=1 lists the $shape reply $reply_id under ask $ask_id with ask_id set and reply_to null" \
        "got $held"
  done
  pass "$section" "asks?state=all&thread=1 lists all 7 ask replies in thread.replies with ask_id set and reply_to null"
}

# car_reply_present FILE SHAPE ASK REPLY: asserts that the JSONL node list in FILE holds REPLY once
# as a comment node in role tree whose parent is ask ASK.
car_reply_present() {
  local file="$1" shape="$2" ask_id="$3" reply_id="$4" held want
  held="$(jq -cs --arg r "$reply_id" \
    '[.[] | select(.kind == "comment" and .id == $r) | {role, parent_kind: .parent.kind, parent_id: .parent.id}]' "$file")"
  want="$(jq -cn --arg a "$ask_id" '[{role: "tree", parent_kind: "ask", parent_id: $a}]')"
  [[ "$held" == "$want" ]] ||
    fail read "the tree read answers the $shape reply $reply_id under ask $ask_id" \
      "the answer holds comment $reply_id as $held, want $want"
  pass read "the tree read answers the $shape reply $reply_id once under ask $ask_id"
}

# car_reply_absent FILE SHAPE ASK REPLY: asserts that the JSONL node list in FILE holds no node for
# REPLY.
car_reply_absent() {
  local file="$1" shape="$2" ask_id="$3" reply_id="$4" held
  held="$(jq -cs --arg r "$reply_id" \
    '[.[] | select(.kind == "comment" and .id == $r) | {kind, id, role, parent}]' "$file")"
  [[ "$held" == "[]" ]] ||
    fail read "the tree read leaves out the $shape reply $reply_id under ask $ask_id" \
      "the answer holds comment $reply_id (under ask $ask_id), a node R2 must leave out: $held"
  pass read "the tree read leaves out the $shape reply $reply_id under ask $ask_id"
}

# car_read_pages FILE POSITION WHAT: reads the tree of $key from the comment position POSITION
# ("" for the first read, else a comments_before) across every cursor page that read answers,
# POSITION beside each cursor, until the cursor is null, and appends each page's nodes to FILE as
# JSONL. It sets car_pages to the number of pages it read and car_before to the comments_before its
# first page answers, "" where that is null.
car_read_pages() {
  local file="$1" position="$2" what="$3" cursor="" query
  car_pages=0
  car_before=""
  while true; do
    query=""
    [[ -z "$position" ]] || query="comments_before=$(q "$position")"
    [[ -z "$cursor" ]] || query="${query:+$query&}cursor=$(q "$cursor")"
    tree_send GET "/api/v1/issues/$key/tree${query:+?$query}"
    tree_want 200 read "read cursor page $((car_pages + 1)) of $what of $key's tree, following its cursor until null"
    car_pages=$((car_pages + 1))
    if ((car_pages == 1)); then
      car_before="$(jq -r '.comments_before // empty' "$work/body")"
    fi
    jq -c '.nodes[]' "$work/body" >>"$file"
    cursor="$(jq -r '.cursor // empty' "$work/body")"
    [[ -n "$cursor" ]] || break
  done
}

# --- setup -----------------------------------------------------------------------------------------

tree_section setup
tree_reset_database "$database_url" '?*_upgrade' setup
baseline_start
token="$baseline_token"
unset DISPATCH_TOKEN DISPATCH_TOKEN_FILE
session="conversation-ask-replies-$(date +%s)-$$"
readonly session
base="$baseline_url"
tree_init
tree_sign_in setup "$person_login"
tree_create_project setup "$project" "Ask replies across upgrade"

# --- earlier release writes asks and replies -------------------------------------------------------

tree_section earlier
cat >"$work/spec.md" <<'SPEC'
:::requirement{#r-ask-replies}
The tree read answers every ask reply R2 admits, on cursor pages or comments_before pages, after a boot over rows an earlier release wrote.
:::
SPEC
corpus_issue earlier "Ask replies across upgrade" "$work/spec.md"
key="$corpus_key"
readonly key

# 1. Answered ask (written first, so its reply sits behind filler_comments on a comments_before page).
corpus_ask earlier "$key" "Which store holds the answered ask?"
readonly answered_ask="$corpus_item"
corpus_answer earlier "$answered_ask" "Postgres, the database the pod runs." Postgres
car_ask_reply agent earlier "$answered_ask" "The agent acknowledges the person's answer on the earlier build."
readonly answered_reply="$corpus_item"

# 205 newer person comments push answered_reply past the 200-comment first page.
for ((index = 1; index <= filler_comments; index++)); do
  corpus_comment person earlier "$key" "Person filler comment $index on the earlier build."
done
pass earlier "wrote $filler_comments newer person comments after answered ask reply $answered_reply"

# 2. Person-authored ask, with an agent reply.
tree_person_send POST "/api/v1/issues/$key/asks" \
  '{"question":"Which store holds the person-authored ask?","options":[{"label":"Postgres","description":"The database the pod runs."}]}'
tree_want 201 earlier "$person_login opens an ask on $key"
tree_field earlier "$person_login opens an ask on $key" .id
readonly person_ask="$tree_value"
car_ask_reply agent earlier "$person_ask" "The agent replies under the ask the person opened."
readonly person_ask_reply="$corpus_item"

# 3. Declined-with-note ask, with an agent reply.
corpus_ask earlier "$key" "Which store holds the ask declined with a note?"
readonly noted_ask="$corpus_item"
tree_person_send POST "/api/v1/asks/$noted_ask/decline" \
  '{"note":"Not mine to choose: take the store the pod runs."}'
tree_want 200 earlier "$person_login declines ask $noted_ask with a note"
car_ask_reply agent earlier "$noted_ask" "The agent replies to the person's decline note."
readonly noted_reply="$corpus_item"

# 4. Open ask with an agent reply and a person reply in its thread.
corpus_ask earlier "$key" "Which store holds the open ask with a person reply?"
readonly person_thread_ask="$corpus_item"
car_ask_reply agent earlier "$person_thread_ask" "The agent adds context before the person writes in the thread."
readonly person_thread_agent_reply="$corpus_item"
car_ask_reply person earlier "$person_thread_ask" "The person writes in the open ask's thread."
readonly person_thread_user_reply="$corpus_item"

# 5. Open ask with an agent reply alone (no person wrote in it: R2 leaves it out).
corpus_ask earlier "$key" "Which store holds the open ask with agent replies alone?"
readonly open_agent_ask="$corpus_item"
car_ask_reply agent earlier "$open_agent_ask" "An agent note on an open ask no person has written in."
readonly open_agent_reply="$corpus_item"

# 6. Declined-with-no-note ask, with an agent reply (no words from the person: R2 leaves it out).
corpus_ask earlier "$key" "Which store holds the ask declined with no note?"
readonly silent_ask="$corpus_item"
tree_person_send POST "/api/v1/asks/$silent_ask/decline" '{}'
tree_want 200 earlier "$person_login declines ask $silent_ask with no note"
car_ask_reply agent earlier "$silent_ask" "An agent note under an ask declined with no note."
readonly silent_reply="$corpus_item"

tree_keep earlier "/api/v1/issues/$key/asks?state=all&thread=1" "$work/earlier-asks.json"
car_check_asks_thread earlier "$work/earlier-asks.json"

baseline_stop_server
pass earlier "stopped the earlier release server after writing 6 asks, 7 ask replies and $filler_comments filler comments on $key"

# --- head boots over the earlier release's database ------------------------------------------------

tree_section boot
tree_boot_head head held
base="$tree_head_url"
tree_wait_backfill boot
want_value boot "$key holds its head mark after the boot backfill" 1 \
  "select count(*) from issue_head_marks where issue_key = '$key'"

# --- tree read across cursor and comments_before pages, with no new write --------------------------

tree_section read
: >"$work/cursor-nodes.jsonl"
: >"$work/before-nodes.jsonl"

car_read_pages "$work/cursor-nodes.jsonl" "" "the first read"
cursor_pages="$car_pages"
before="$car_before"
pass read "read $cursor_pages cursor page(s) of $key's tree with no new write"

[[ -n "$before" ]] ||
  fail read "page 1 of $key's tree returns a comments_before cursor for older comments" \
    "comments_before was null after $filler_comments filler comments"

before_pages=0 before_cursor_pages=0
while [[ -n "$before" ]]; do
  before_pages=$((before_pages + 1))
  car_read_pages "$work/before-nodes.jsonl" "$before" "comments_before page $before_pages"
  before_cursor_pages=$((before_cursor_pages + car_pages))
  before="$car_before"
done
((before_pages >= 1)) ||
  fail read "followed at least one comments_before page" "read $before_pages pages"
pass read "followed $before_pages comments_before page(s) until null, $before_cursor_pages cursor page(s) in all, each until its cursor is null"

cat "$work/cursor-nodes.jsonl" "$work/before-nodes.jsonl" >"$work/all-nodes.jsonl"

# Every one of the six asks is answered as an ask node on the cursor pages.
for ask_id in "$answered_ask" "$person_ask" "$noted_ask" "$person_thread_ask" "$open_agent_ask" "$silent_ask"; do
  held="$(jq -cs --arg a "$ask_id" '[.[] | select(.kind == "ask" and .id == $a) | .role]' "$work/cursor-nodes.jsonl")"
  [[ "$held" == '["tree"]' ]] ||
    fail read "the tree read answers ask $ask_id once as a node of the tree" "got $held"
done
pass read "the tree read answers all 6 asks as tree nodes"

# R2's five included ask replies are all answered, once each, under their asks.
car_reply_present "$work/all-nodes.jsonl" "answered-ask" "$answered_ask" "$answered_reply"
car_reply_present "$work/all-nodes.jsonl" "person-authored-ask" "$person_ask" "$person_ask_reply"
car_reply_present "$work/all-nodes.jsonl" "declined-with-note" "$noted_ask" "$noted_reply"
car_reply_present "$work/all-nodes.jsonl" "person-commented-ask (agent)" "$person_thread_ask" "$person_thread_agent_reply"
car_reply_present "$work/all-nodes.jsonl" "person-commented-ask (person)" "$person_thread_ask" "$person_thread_user_reply"

# The oldest ask reply (under the answered ask) came specifically from a comments_before page.
car_reply_absent "$work/cursor-nodes.jsonl" "older answered-ask (not on page 1)" "$answered_ask" "$answered_reply"
car_reply_present "$work/before-nodes.jsonl" "older answered-ask (on comments_before)" "$answered_ask" "$answered_reply"

# R2's two excluded ask replies are on no cursor page and no comments_before page.
car_reply_absent "$work/all-nodes.jsonl" "agent-only-ask" "$open_agent_ask" "$open_agent_reply"
car_reply_absent "$work/all-nodes.jsonl" "declined-with-no-note" "$silent_ask" "$silent_reply"

# The head's asks?state=all&thread=1 still lists all seven replies with ask_id set and reply_to null.
tree_keep read "/api/v1/issues/$key/asks?state=all&thread=1" "$work/head-asks.json"
car_check_asks_thread read "$work/head-asks.json"

printf 'PASS: %s complete %d sections\n' "$driver" "$sections"
