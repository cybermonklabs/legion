#!/usr/bin/env bash
# The check c-old-versions-render: every version written before the cutover still answers the
# bytes it holds, and every standing approval still covers them (spec requirements
# r-render-at-version and r-approval-bytes).
#
# It empties the database DATABASE_URL names (infra_1253_upgrade on this machine, dropped and
# created again), boots the release before this branch on it through lib-baseline.sh (BASELINE_SHA
# or BASELINE_BINARY), and writes through that server's API an issue whose spec, verification.md,
# plan.md and notes.md hold the shapes the tree census reads (seed-corpus.sh's corpus_shapes), with
# several versions each, and one image upload, whose version holds no markdown. The person
# DEV_SIGNIN_LOGIN writes one more document, private.md, holding a callout, #author-only, and
# approves the newest version of the spec, the verification.md and the notes.md, and an older
# version of the plan.md, which its next version supersedes: so the corpus holds standing
# approvals. A second person, bob, signs in through the same server, so that this head's half reads
# as a reader the block is hidden from and writes nothing through the API. It stops that server,
# boots this head over the same database with the hold of R6's step, waits for the backfill, and
# writes nothing through the API until its last section.
#
# Before it stops the earlier release it reads what that release stored: each artifact_versions row
# with a markdown body, with the digest of its bytes, and each standing approval (the newest review
# of a document an approval of its newest version), with the version and the digest it pins. It
# prints the two counts of R19 over that corpus, each with the database's time: the
# artifact_versions rows with a markdown body, and the standing approvals; a count of zero fails,
# and so does a reading of those rows that is not, line for line, the one the earlier release
# stored, so the upgrade lost, added or changed none of them. Before it renders anything it
# makes #author-only a block written author-only: the earlier release writes every block at the
# visibility `project` and refuses a `visibility` attribute (seed-corpus.sh's head comment), so the
# driver sets that block's graph_nodes row to visibility author in the store, its one write after
# the upgrade. It reads the versions that hold a block written author-only (a block node of
# visibility author whose fence the version's markdown holds): at least one must stand. It renders
# every version row with a markdown body through the one renderer
# (GET /api/v1/artifacts/{id}/versions/{number}, as the person, who wrote #author-only and so may
# see every block of the version) and compares the answer's markdown with artifact_versions.markdown
# byte for byte, and the answer's Dispatch-Render-Source with `stored`: one mismatch fails, printing
# the artifact, the version number and the offset of the first byte that differs, and the block
# written author-only where the version holds it. Before it renders a version that holds that
# block it reads the block's visibility, and counts the version as compared while the block stands
# author-only only where that read answers author: every version that holds the block must be so
# counted, so the byte comparison covers the block while it stands author-only. It prints how
# many it rendered, and reads no version_renders row for any of them, so the set is the
# pre-cutover side. For each standing approval over a rendered version it recomputes the digest
# artifact_version_text_sha256 takes of the stored markdown (the sha256 of its UTF-8 bytes) and
# compares it with artifact_reviews.content_sha256; one difference fails. It reads the update
# trigger on that column, artifact_reviews_content_sha256_update, out of the catalog, enabled and
# firing before each update of content_sha256, for each row, through
# artifact_review_content_sha256_update(). It reads the version whose markdown is null, the image's,
# and finds it served as plain file bytes (the image's own, as image/png) with no
# Dispatch-Render-Source header, rather than rendered as an empty document (Verification v231).
# Last it renders each version that holds the block written author-only for bob, with that block
# absent and the rest of the version byte for byte as stored: the text the version's record of
# block texts gives #author-only must be the whole block the corpus wrote, its opening fence, its
# paragraph and its closing fence, and the bytes left out are that text's.
#
# Then, through this head's API, it writes a parent whose spec holds a requirement and under it a
# child born converted whose spec holds its memo callout and a criterion: the child is a view of
# the parent (R23), so the record of its spec query takes the memo alone. Once version 1 of the
# child's spec holds its record's digest, it reads GET /api/v1/issues/{child}/tree?view=spec&v=1,
# the view_of it answers and the nodes it answers as the query's, and the digest
# GET /api/v1/artifacts/{spec}/versions/1 answers. It closes the parent, reads the child's tree at
# the head answering no view, and reads the version again: the same view_of, the same nodes and the
# same digest, the one its version_renders row records. A read that answers the criterion or no
# view_of fails, naming the version and the sha256 of both answers.
#
# Inputs: DATABASE_URL (infra_1253_upgrade on this machine), DISPATCH_TOKEN (e2e-token), PROJECT
# (CORE), DEV_SIGNIN_LOGIN (alice), BASELINE_SHA or BASELINE_BINARY, and `envoy-dispatch` on PATH,
# built stamped with this head's commit.
#
# Each passing check prints `PASS: <section> <what>`; the first failing one prints
# `FAIL: <section> <what>: <observed>` on stderr and the run exits 1; a missing input exits 2. It
# prints no SKIP line. The last line is `PASS: version-render-boundary.sh complete <N> sections`.
# Every check is `cmd || fail …`, never part of an `&&` list.

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DATABASE_URL=${LEGION_TEST_PG_DSN%/*}/infra_1253_upgrade DISPATCH_TOKEN=e2e-token PROJECT=CORE \
         DEV_SIGNIN_LOGIN=alice BASELINE_SHA=<the commit of the release this branch lands after> \
         bash e2e/acceptance/version-render-boundary.sh
       (run from packages/dispatch, with envoy-dispatch on PATH built stamped with this head's
       commit; DATABASE_URL names infra_1253_upgrade on this machine, which this run drops and
       creates again)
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

require_env DATABASE_URL DISPATCH_TOKEN PROJECT DEV_SIGNIN_LOGIN
require_commands base64 cmp curl date grep jq psql sha256sum tr
readonly driver=version-render-boundary.sh
# shellcheck disable=SC2153 # PROJECT is the caller's input, checked by name above
project="$PROJECT"
readonly project
# Not readonly: lib-baseline.sh's baseline_boot takes a local of that name.
# shellcheck disable=SC2031 # the run's own DATABASE_URL, which no server's subshell changes
database_url="$DATABASE_URL"
readonly person_login="$DEV_SIGNIN_LOGIN"
# The reader the author-only block is hidden from.
readonly hidden_from=bob
session="version-render-boundary-$(date +%s)-$$"
readonly session
# The fence that opens the block the hidden section makes author-only, and its words.
readonly author_only_open=':::callout{#author-only kind="note" title=""}'
readonly author_only_words="A paragraph the author alone reads."

work_dir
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

# version_render_boundary_read JAR PATH: GET PATH at `base` with the session cookie JAR holds, its
# body in $work/body, its headers in $work/headers, its status in `status`, and its
# Dispatch-Render-Source in `render_source` ("" where it names none). A read writes nothing.
render_source=""
version_render_boundary_read() {
  tree_last_request="GET $2"
  status="$(curl -sS -o "$work/body" -D "$work/headers" -w '%{http_code}' -b "$1" "$base$2" 2>"$work/curl")" ||
    status="curl failed: $(<"$work/curl")"
  render_source="$(grep -i '^Dispatch-Render-Source:' "$work/headers" | tail -n 1 | cut -d: -f2- | tr -d ' \r')" || render_source=""
}

# version_render_boundary_stored ID NUMBER FILE: the stored markdown of version NUMBER of ID, byte
# for byte, in FILE.
version_render_boundary_stored() {
  query render "read the stored markdown of $1 v$2" \
    "select encode(convert_to(markdown, 'UTF8'), 'base64') from artifact_versions where artifact_id = '$1' and number = $2"
  base64 -d <<<"$answer" >"$3" || fail render "read the stored markdown of $1 v$2" "base64 could not decode it"
}

# version_render_boundary_first_difference A B: the offset, from 0, of the first byte at which the
# files A and B differ, in tree_value: where one is a prefix of the other, the length of the shorter.
version_render_boundary_first_difference() {
  local said
  said="$(cmp "$1" "$2" 2>&1)" || true
  if [[ "$said" =~ after\ byte\ ([0-9]+) ]]; then
    tree_value="${BASH_REMATCH[1]}"
  elif [[ "$said" =~ EOF\ on\ .*\ which\ is\ empty ]]; then
    tree_value=0
  elif [[ "$said" =~ byte\ ([0-9]+) ]]; then
    tree_value=$((BASH_REMATCH[1] - 1))
  else
    tree_value="unknown ($said)"
  fi
}

# The standing approvals: the newest review of each document, where it is an approval of the
# document's newest version, with the version and the digest it pins.
readonly standing_sql="with newest as (
    select distinct on (artifact_id) artifact_id, state, version, content_sha256
    from artifact_reviews
    order by artifact_id, event_seq desc nulls last, created_at desc, id desc
  )
  select n.artifact_id, n.version, n.content_sha256 from newest n
  where n.state = 'approved'
    and n.version = (select max(number) from artifact_versions v where v.artifact_id = n.artifact_id)"
# The rows R19 counts, one line each, read the same way before the upgrade and after it: each
# version with a markdown body and the digest of its bytes, and each standing approval with the
# version and the digest it pins.
readonly versions_sql="select coalesce(string_agg(artifact_id || ' v' || number || ' ' ||
    encode(sha256(convert_to(markdown, 'UTF8')), 'hex'), E'\n' order by artifact_id, number), '')
  from artifact_versions where markdown is not null"
readonly approvals_sql="select coalesce(string_agg(artifact_id || ' v' || version || ' ' || coalesce(content_sha256, 'null'),
    E'\n' order by artifact_id), '')
  from ($standing_sql) standing"

# version_render_boundary_kept SECTION WHAT BEFORE NOW COUNT: NOW, this head's reading of rows, is
# BEFORE, the release before's reading of the same rows, line for line; else it fails, printing
# COUNT, this head's count of them, beside the release before's, and each line the upgrade lost or
# changed and each it added.
version_render_boundary_kept() {
  local section="$1" what="$2" before="$3" now="$4" count="$5" before_count line gone="" added=""
  [[ "$before" != "$now" ]] || return 0
  before_count="$(grep -c . <<<"$before")" || true
  while IFS= read -r line; do
    [[ -z "$line" ]] || grep -qxF -- "$line" <<<"$now" || gone+=" [$line]"
  done <<<"$before"
  while IFS= read -r line; do
    [[ -z "$line" ]] || grep -qxF -- "$line" <<<"$before" || added+=" [$line]"
  done <<<"$now"
  fail "$section" "$what" \
    "this head counts $count, and the release before stored $before_count; lost or changed:${gone:- none}; added:${added:- none}"
}

# --- setup and the corpus, through the earlier release ----------------------------------------------

tree_reset_database "$database_url" infra_1253_upgrade setup
baseline_start
token="$baseline_token"
unset DISPATCH_TOKEN DISPATCH_TOKEN_FILE
base="$baseline_url"
tree_init
tree_sign_in setup "$person_login"
tree_create_project setup "$project" "The versions written before the cutover"
# The reader the author-only block is hidden from, signed in now so this head's half writes
# nothing: every server this run boots signs cookies with the one key (lib-baseline.sh).
tree_last_request="GET /auth/_dev/signin?login=$hidden_from"
status="$(curl -sS -o "$work/body" -w '%{http_code}' -c "$work/jar.$hidden_from" \
  "$base/auth/_dev/signin?login=$(q "$hidden_from")" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
tree_want 302 setup "dev sign-in as $hidden_from"
grep -q $'\tdsession\t' "$work/jar.$hidden_from" || fail setup "dev sign-in as $hidden_from" "the answer set no session cookie"
pass setup "signed in as $hidden_from, the reader the author-only block is hidden from"

section=corpus
{
  printf 'The issue whose versions were written before the cutover.\n\n:::requirement{#r-bytes}\nEvery version answers the bytes it holds.\n:::\n\n'
  corpus_shapes spec boundary-spec
} >"$work/spec.md"
corpus_issue "$section" "The versions written before the cutover" "$work/spec.md"
# Not readonly: seed-corpus.sh's corpus_upload takes a local of that name.
issue="$corpus_key"
readonly spec="$corpus_spec"
corpus_revise "$section" "$spec" spec 2
corpus_revise "$section" "$spec" spec 3
{
  printf 'How the boundary is proved.\n\n:::check{#c-bytes serves="dispatch://%s/spec#b-r-bytes" surface="cli" run="bash e2e/acceptance/version-render-boundary.sh" negative_control="Render a version from the tuples and its bytes differ."}\nEvery version renders the bytes it holds.\n:::\n\n' "$issue"
  corpus_shapes verification.md boundary-verification
} >"$work/verification.md"
corpus_upload "$section" "$issue" verification.md "$work/verification.md"
readonly verification="$corpus_doc"
corpus_revise "$section" "$verification" verification.md 2
corpus_revise "$section" "$verification" verification.md 3
{
  printf 'How the boundary is built.\n\n:::plan_task{#t-bytes serves="dispatch://%s/spec#b-r-bytes"}\nWrite the versions.\n:::\n\n' "$issue"
  corpus_shapes plan.md boundary-plan
} >"$work/plan.md"
corpus_upload "$section" "$issue" plan.md "$work/plan.md"
readonly plan="$corpus_doc"
corpus_revise "$section" "$plan" plan.md 2
{
  printf '# Notes\n\nThe boundary meets dispatch://%s/spec#b-r-bytes.\n\n' "$issue"
  corpus_shapes notes.md boundary-notes
} >"$work/notes.md"
corpus_upload "$section" "$issue" notes.md "$work/notes.md"
readonly notes="$corpus_doc"
corpus_revise "$section" "$notes" notes.md 2
corpus_revise "$section" "$notes" notes.md 3
corpus_image "$section" "$issue" diagram.png
readonly image="$corpus_doc"
pass "$section" "wrote $issue: its spec, verification.md and notes.md in three versions each, its plan.md in two, and the image $image"
# The document holding the block the hidden section makes author-only, written by the person, who
# may see it.
printf '%s\n%s\n:::' "$author_only_open" "$author_only_words" >"$work/author-only-block"
printf '# Private\n\nA paragraph every reader reads.\n\n%s\n%s\n:::\n\nA closing paragraph every reader reads.\n' \
  "$author_only_open" "$author_only_words" >"$work/private.md"
tree_person_send POST "/api/v1/issues/$issue/artifacts" "$(jq -cn --rawfile c "$work/private.md" '{name: "private.md", content: $c}')"
tree_want 201 "$section" "$person_login writes private.md"
tree_field "$section" "write private.md" .artifact.id
readonly author_only_written="$tree_value"
pass "$section" "$person_login wrote private.md ($author_only_written), holding the block #author-only"
corpus_wait_settled "$section"
corpus_review "$section" "$spec" approved
corpus_review "$section" "$verification" approved
corpus_review "$section" "$notes" approved
corpus_review "$section" "$plan" approved
corpus_revise "$section" "$plan" plan.md 3
unset 'corpus_approved[$plan]'
corpus_wait_settled "$section"
corpus_approvals_stand "$section"
# What the release before stored, read before this head boots: the counts section holds this
# head's reading of the same rows to it.
query "$section" "read the versions with a markdown body the release before stored" "$versions_sql"
readonly versions_before="$answer"
query "$section" "read the standing approvals the release before stored" "$approvals_sql"
readonly approvals_before="$answer"
approvals_before_count="$(grep -c . <<<"$approvals_before")" || true
readonly approvals_before_count
[[ "$approvals_before_count" == "${#corpus_approved[@]}" ]] ||
  fail "$section" "the release before stores each approval the corpus wrote as standing" \
    "it stores $approvals_before_count standing approvals, and ${#corpus_approved[@]} the corpus wrote stand: $approvals_before"
pass "$section" "the release before stores $(grep -c . <<<"$versions_before") versions with a markdown body and the $approvals_before_count standing approvals the corpus wrote"
baseline_stop_server

# --- upgrade: this head over those rows, writing nothing ---------------------------------------------

section=upgrade
tree_boot_head head
base="$tree_head_url"
tree_wait_backfill "$section"

# --- counts: R19's two counts over the corpus --------------------------------------------------------

section=counts
query "$section" "count the versions with a markdown body" \
  "select clock_timestamp(), (select count(*) from artifact_versions where markdown is not null)"
IFS='|' read -r at versions <<<"$answer"
corpus_count pre_cutover_versions "$versions" "$at"
((versions > 0)) || fail "$section" "the corpus holds versions with a markdown body" "the count reads $versions"
query "$section" "count the standing approvals" "select clock_timestamp(), (select count(*) from ($standing_sql) standing)"
IFS='|' read -r at approvals <<<"$answer"
corpus_count standing_approvals "$approvals" "$at"
((approvals > 0)) || fail "$section" "the corpus holds standing approvals" "the count reads $approvals"
pass "$section" "the corpus holds $versions versions with a markdown body and $approvals standing approvals"
# Each counted row is one the release before stored, as it stored it: no version the upgrade lost,
# added or changed, and no standing approval it ended, added or moved.
query "$section" "read the versions with a markdown body this head holds" "$versions_sql"
version_render_boundary_kept "$section" "the upgrade kept each version with a markdown body the release before stored, byte for byte" \
  "$versions_before" "$answer" "$versions"
query "$section" "read the standing approvals this head holds" "$approvals_sql"
version_render_boundary_kept "$section" "the upgrade kept each standing approval the release before stored, on the version and the digest it pinned" \
  "$approvals_before" "$answer" "$approvals"
pass "$section" "the $versions versions and the $approvals standing approvals are the ones the release before stored, each as it stored it"

# --- render: every version with a markdown body, byte for byte ---------------------------------------

section=render
# No API write of the earlier release can make a block author-only, so the store's row of
# #author-only is set to visibility author here, before any version is rendered: the byte
# comparison below then reads that block while it stands author-only, as the person who wrote it.
with_vars "$section" "set the block #author-only of private.md to visibility author" \
  "update graph_nodes set visibility = 'author'
   where kind = 'block' and id = (select ref_key from artifacts where id = :'doc'::uuid) || '#author-only'
   returning id" doc="$author_only_written"
[[ -n "$answer" && "$answer" != *$'\n'* ]] ||
  fail "$section" "the block #author-only of private.md stands at visibility author" \
    "the update changed '$answer', want the one node of that block"
readonly author_only_node="$answer"
pass "$section" "the block $author_only_node of private.md stands at visibility author"
query "$section" "read the versions that hold the block written author-only" "
  select coalesce(string_agg(v.artifact_id || ' ' || v.number, E'\n' order by v.number), '')
  from artifact_versions v join artifacts a on a.id = v.artifact_id
  join graph_nodes n on n.kind = 'block' and n.id = a.ref_key || '#author-only' and n.visibility = 'author'
  where v.artifact_id = '$author_only_written' and v.markdown like '%{#author-only %'"
readonly held="$answer"
[[ -n "$held" ]] ||
  fail "$section" "at least one rendered version holds a block written author-only" \
    "private.md ($author_only_written) holds no block node of visibility author"
held_count="$(grep -c . <<<"$held")"
readonly held_count
query "$section" "list the versions with a markdown body" \
  "select coalesce(string_agg(artifact_id || ' ' || number, E'\n' order by artifact_id, number), '') from artifact_versions where markdown is not null"
readonly rendered_versions="$answer"
rendered=0
rendered_author_only=0
while read -r id number; do
  [[ -n "$number" ]] || continue
  holds_author_only=""
  author_only_visibility=""
  if grep -qxF "$id $number" <<<"$held"; then
    holds_author_only=", which holds the block $author_only_node written author-only"
    # The block's visibility just before this render: the version counts as compared while the
    # block stood author-only where it reads author, and not otherwise.
    with_vars "$section" "read the visibility of $author_only_node before rendering version $number of $id" \
      "select coalesce((select visibility from graph_nodes where kind = 'block' and id = :'node'), 'no node')" \
      node="$author_only_node"
    author_only_visibility="$answer"
  fi
  version_render_boundary_read "$work/jar" "/api/v1/artifacts/$id/versions/$number"
  tree_want 200 "$section" "render version $number of $id"
  jq -j '.markdown' "$work/body" >"$work/rendered" || fail "$section" "render version $number of $id" "no markdown in the answer: $(body)"
  version_render_boundary_stored "$id" "$number" "$work/stored"
  if ! cmp -s "$work/stored" "$work/rendered"; then
    version_render_boundary_first_difference "$work/stored" "$work/rendered"
    fail "$section" "every version written before the cutover renders as artifact_versions.markdown, byte for byte" \
      "artifact $id version $number differs from byte $tree_value (stored $(wc -c <"$work/stored") bytes, rendered $(wc -c <"$work/rendered"))$holds_author_only"
  fi
  [[ "$render_source" == stored ]] ||
    fail "$section" "the renderer says version $number of $id answers its stored bytes" "Dispatch-Render-Source reads '$render_source', want stored"
  rendered=$((rendered + 1))
  [[ -z "$holds_author_only" || "$author_only_visibility" != author ]] || rendered_author_only=$((rendered_author_only + 1))
done <<<"$rendered_versions"
((rendered == versions)) ||
  fail "$section" "the renderer rendered every version with a markdown body" "it rendered $rendered of $versions"
pass "$section" "rendered $rendered versions, each byte for byte as artifact_versions.markdown and answered as its stored bytes"
((rendered_author_only == held_count)) ||
  fail "$section" "the byte comparison covered every version that holds the block written author-only, while it stood author-only" \
    "it compared $rendered_author_only of the $held_count versions of private.md ($author_only_written) that hold $author_only_node"
pass "$section" "the byte comparison read each of the $held_count versions of private.md that hold the block $author_only_node while it stood author-only, as $person_login, who wrote it"
query "$section" "count the version_renders rows of the rendered versions" \
  "select count(*) from version_renders r join artifact_versions v on v.artifact_id = r.artifact_id and v.number = r.number
   where v.markdown is not null"
[[ "$answer" == 0 ]] ||
  fail "$section" "no rendered version holds a version_renders row: the set is the pre-cutover side" "$answer of them hold one"
pass "$section" "no rendered version holds a version_renders row: the set is the pre-cutover side"

# --- approvals: each standing approval still covers the stored bytes ---------------------------------

section=approvals
query "$section" "recompute the digest of the stored markdown of each standing approval" "
  select coalesce(string_agg(s.artifact_id || ' v' || s.version || ' ' || coalesce(s.content_sha256, 'null') || ' ' ||
           coalesce(encode(sha256(convert_to(v.markdown, 'UTF8')), 'hex'), 'no-markdown'), E'\n' order by s.artifact_id), '')
  from ($standing_sql) s join artifact_versions v on v.artifact_id = s.artifact_id and v.number = s.version"
covered=0
while read -r id version pinned recomputed; do
  [[ -n "$recomputed" ]] || continue
  printf 'approval of %s %s: content_sha256 %s, the stored markdown digests to %s\n' "$id" "$version" "$pinned" "$recomputed"
  [[ "$pinned" == "$recomputed" ]] ||
    fail "$section" "every standing approval covers the stored bytes of its version" \
      "the approval of $id $version pins $pinned, and its stored markdown digests to $recomputed"
  covered=$((covered + 1))
done <<<"$answer"
((covered == approvals)) ||
  fail "$section" "every standing approval is over a rendered version" "$covered of $approvals approvals read a version with a markdown body"
pass "$section" "each of the $covered standing approvals pins the digest of its version's stored markdown"
query "$section" "read the update trigger on artifact_reviews.content_sha256 out of the catalog" \
  "select count(*) from pg_trigger where tgrelid = 'artifact_reviews'::regclass
     and tgname = 'artifact_reviews_content_sha256_update' and not tgisinternal and tgenabled <> 'D'"
[[ "$answer" == 1 ]] ||
  fail "$section" "the update trigger artifact_reviews_content_sha256_update stands on artifact_reviews" "the catalog holds $answer such enabled triggers"
pass "$section" "the update trigger artifact_reviews_content_sha256_update stands on artifact_reviews"
# The trigger in place, as its migration (20261105084017) declares it: enabled, before each update
# of content_sha256, for each row, through artifact_review_content_sha256_update(). Its name alone
# would read the same of a trigger on another event or column, or through another function.
query "$section" "read what the update trigger artifact_reviews_content_sha256_update fires on out of the catalog" "
  select coalesce((select pg_get_triggerdef(t.oid) from pg_trigger t
                   where t.tgrelid = 'artifact_reviews'::regclass and t.tgname = 'artifact_reviews_content_sha256_update'), '(none)')
    || '|' || (select count(*) from pg_trigger t
               where t.tgrelid = 'artifact_reviews'::regclass and t.tgname = 'artifact_reviews_content_sha256_update'
                 and not t.tgisinternal and t.tgenabled <> 'D'
                 and t.tgtype & 16 = 16 and t.tgtype & 3 = 3
                 and (select a.attnum from pg_attribute a
                      where a.attrelid = 'artifact_reviews'::regclass and a.attname = 'content_sha256') = any(t.tgattr::int2[])
                 and (select p.proname from pg_proc p where p.oid = t.tgfoid) = 'artifact_review_content_sha256_update')"
trigger_definition="${answer%|*}"
[[ "${answer##*|}" == 1 ]] ||
  fail "$section" "the update trigger artifact_reviews_content_sha256_update fires before each update of artifact_reviews.content_sha256, for each row, through artifact_review_content_sha256_update()" \
    "the catalog reads it as: $trigger_definition"
pass "$section" "the update trigger artifact_reviews_content_sha256_update fires before each update of artifact_reviews.content_sha256, for each row: $trigger_definition"

# --- none: a version that holds no markdown ------------------------------------------------------------

section=none
query "$section" "read a version whose markdown is null" \
  "select coalesce((select artifact_id || ' ' || number from artifact_versions where markdown is null order by artifact_id, number limit 1), '')"
read -r null_id null_number <<<"$answer"
[[ -n "$null_number" ]] || fail "$section" "the corpus holds a version whose markdown is null" "artifact_versions holds none"
version_render_boundary_read "$work/jar" "/api/v1/artifacts/$null_id/versions/$null_number"
tree_want 200 "$section" "read version $null_number of $null_id, which holds no markdown"
content_type="$(sed -nE 's/^[Cc]ontent-[Tt]ype: *([^;[:space:]]+).*$/\1/p' "$work/headers" | tail -n 1)"
[[ -z "$render_source" && "$content_type" == image/png ]] ||
  fail "$section" "version $null_number of $null_id is served as plain file bytes with no Dispatch-Render-Source header" \
    "Dispatch-Render-Source reads '$render_source', want no header; Content-Type reads '$content_type', want image/png"
printf '%s' "$corpus_png" | base64 -d | cmp -s - "$work/body" ||
  fail "$section" "version $null_number of $null_id answers the image's own bytes" "it answers $(wc -c <"$work/body") bytes that are not the PNG uploaded"
! jq -e '.markdown == ""' "$work/body" >/dev/null 2>&1 ||
  fail "$section" "version $null_number of $null_id answers no empty document" "it answers an empty markdown: $(body)"
pass "$section" "version $null_number of $null_id ($image is the image) is served as its own bytes, image/png, with no Dispatch-Render-Source header, and as no empty document"

# --- hidden: a block written author-only, read by a reader it is hidden from ----------------------------

section=hidden
# #author-only stands at visibility author since the render section set it so; each version that
# holds it renders for the reader it is hidden from.
while read -r id number; do
  [[ -n "$number" ]] || continue
  version_render_boundary_stored "$id" "$number" "$work/stored"
  # The block is its text as the version's record of block texts holds it (document_block_texts,
  # the latest row at or before the version), which the renderer leaves out at its place in the
  # stored bytes (docs' withoutHiddenBlocks); every other byte, the blank lines around it among
  # them, stays as stored.
  query "$section" "read the text version $number of $id records of #author-only" "
    select coalesce((select encode(convert_to(t.text, 'UTF8'), 'base64') from document_block_texts t
                     where t.artifact_id = '$id' and t.block_id = 'author-only' and t.version <= $number and t.text is not null
                     order by t.version desc limit 1), '')"
  base64 -d <<<"$answer" >"$work/hidden-block" ||
    fail "$section" "read the text version $number of $id records of #author-only" "base64 could not decode it"
  [[ -s "$work/hidden-block" ]] ||
    fail "$section" "version $number of $id records the text of #author-only" "document_block_texts holds none at or before it"
  # That text is the whole block the corpus section wrote, its opening fence, its paragraph and
  # its closing fence: a record short of it would leave the rest of the block in the cut below.
  cmp -s "$work/author-only-block" "$work/hidden-block" ||
    fail "$section" "version $number of $id records #author-only as the whole block the corpus section wrote" \
      "it records $(wc -c <"$work/hidden-block") bytes, $(jq -Rsc . <"$work/hidden-block"), want the $(wc -c <"$work/author-only-block") bytes $(jq -Rsc . <"$work/author-only-block")"
  jq -R -s -j --rawfile block "$work/hidden-block" \
    '(index($block)) as $from | if $from == null then error("no such block") else .[:$from] + .[$from + ($block | length):] end' \
    "$work/stored" >"$work/expected" ||
    fail "$section" "cut the author-only block out of version $number of $id" "its stored markdown does not hold the text its record holds"
  version_render_boundary_read "$work/jar.$hidden_from" "/api/v1/artifacts/$id/versions/$number"
  tree_want 200 "$section" "render version $number of $id as $hidden_from"
  jq -j '.markdown' "$work/body" >"$work/rendered" || fail "$section" "render version $number of $id as $hidden_from" "no markdown: $(body)"
  ! grep -qF "$author_only_words" "$work/rendered" ||
    fail "$section" "version $number of $id renders for $hidden_from without the block written author-only" "the answer holds its words"
  if ! cmp -s "$work/expected" "$work/rendered"; then
    version_render_boundary_first_difference "$work/expected" "$work/rendered"
    fail "$section" "version $number of $id renders for $hidden_from as stored, with the author-only block absent" \
      "artifact $id version $number differs from byte $tree_value of the stored bytes less that block"
  fi
  pass "$section" "version $number of $id renders for $hidden_from as stored, with the block written author-only absent"
done <<<"$held"

# --- view: a view's version answers the record it was written with after its ancestor closes -------

section=view
# Written through this head's API once every read of the corpus above has run: a parent whose spec
# holds a requirement, and under it a child born converted whose spec holds its memo and a
# criterion, a view of the parent (R23) whose spec query takes the memo alone while it is one.
printf ':::requirement{#r-view}\nThe parent states the work its view does.\n:::\n' >"$work/view-parent.md"
corpus_issue "$section" "The parent of a view" "$work/view-parent.md"
readonly view_parent="$corpus_key"
printf ':::callout{#memo}\nThe view builds what its parent states.\n:::\n\n:::criterion{#k-view}\nI want the version of the view kept.\n:::\n' \
  >"$work/view-child.md"
corpus_issue "$section" "A view of the parent" "$work/view-child.md" "$view_parent"
readonly view_child="$corpus_key" view_spec="$corpus_spec"
tree_read agent "$view_child"
tree_want 200 "$section" "read the tree of $view_child"
tree_field "$section" "read the tree of $view_child" '.view_of // "none"'
[[ "$tree_value" == "$view_parent" ]] ||
  fail "$section" "$view_child is a view of $view_parent" "its tree read answers view_of $tree_value"
pass "$section" "$view_child is a view of $view_parent"
# Version 1 of the view's spec holds its record's digest once the fill after the create's COMMIT
# has run.
for ((waited = 0; ; waited++)); do
  with_vars "$section" "read the version_renders row of version 1 of $view_spec" "
    select coalesce((select coalesce(record_sha256, 'none') || ' ' || digest_owed from version_renders
                     where artifact_id = :'spec'::uuid and number = 1), 'no row')" spec="$view_spec"
  [[ ! "$answer" =~ ^[0-9a-f]{64}\ f ]] || break
  ((waited < 60)) ||
    fail "$section" "version 1 of the spec of $view_child holds its record's digest" "its version_renders row reads '$answer' after ${waited} s"
  sleep 1
done
readonly view_row_digest="${answer%% *}"
# version_render_boundary_view_read WHEN: the spec query of the view at version 1, as
# GET /api/v1/issues/{child}/tree?view=spec&v=1 answers it - its view_of and the address and type
# of each node it answers as the query's - in view_read, and the sha256 of that answer in
# view_read_sha; and the digest GET /api/v1/artifacts/{spec}/versions/1 answers, in view_digest.
version_render_boundary_view_read() {
  tree_read agent "$view_child" spec 1
  tree_want 200 "$section" "read version 1 of the spec of $view_child $1"
  view_read="$(jq -cS '{view_of, query: [.nodes[] | select(.role == "query") | "\(.kind):\(.id) \(.supertag)"]}' "$work/body")" ||
    fail "$section" "read version 1 of the spec of $view_child $1" "no tree read: $(body)"
  view_read_sha="$(printf '%s' "$view_read" | sha256sum | cut -d' ' -f1)"
  tree_send GET "/api/v1/artifacts/$view_spec/versions/1"
  tree_want 200 "$section" "read the digest of version 1 of $view_spec $1"
  tree_field "$section" "read the digest of version 1 of $view_spec $1" .digest
  view_digest="$tree_value"
}
version_render_boundary_view_read "while $view_parent is open"
readonly view_before="$view_read" view_before_sha="$view_read_sha" view_before_digest="$view_digest"
jq -e --arg p "$view_parent" '.view_of == $p and (.query | length) == 1 and (.query[0] | endswith(" callout"))' \
  <<<"$view_before" >/dev/null ||
  fail "$section" "version 1 of the spec of $view_child, a view of $view_parent, answers its memo alone" "it answers $view_before"
[[ "$view_before_digest" == "$view_row_digest" ]] ||
  fail "$section" "version 1 of $view_spec answers the digest its row records" "it answers $view_before_digest, and its row records $view_row_digest"
pass "$section" "version 1 of the spec of $view_child answers view_of $view_parent and its memo alone, digest $view_before_digest"
tree_send PATCH "/api/v1/issues/$view_parent" "$(jq -cn --argjson a "$(tree_actor)" '{status: "done", actor: $a}')"
tree_want 200 "$section" "close $view_parent"
tree_read agent "$view_child"
tree_want 200 "$section" "read the tree of $view_child once $view_parent is done"
tree_field "$section" "read the tree of $view_child once $view_parent is done" '.view_of // "none"'
[[ "$tree_value" == none ]] ||
  fail "$section" "$view_child is no view once $view_parent is done" "its tree read answers view_of $tree_value at the head"
pass "$section" "$view_child is no view at the head once $view_parent is done"
version_render_boundary_view_read "once $view_parent is done"
[[ "$view_read" == "$view_before" && "$view_digest" == "$view_before_digest" ]] ||
  fail "$section" "version 1 of the spec of $view_child answers the record it was written with once $view_parent is done" \
    "it answers $view_read (sha256 $view_read_sha) and the digest $view_digest, and while $view_parent was open $view_before (sha256 $view_before_sha) and the digest $view_before_digest"
pass "$section" "version 1 of the spec of $view_child answers the record it was written with once $view_parent is done: $view_read (sha256 $view_read_sha), digest $view_digest"

printf 'PASS: %s complete 9 sections\n' "$driver"
