#!/usr/bin/env bash
# The check c-redirects: no citation of a moved node dangles, and no migration rewrites a pointer
# (spec requirement r-move-safe).
#
# It empties the database DATABASE_URL names (infra_1253_upgrade on this machine, dropped and
# created again) and boots the release before this branch on it through lib-baseline.sh
# (BASELINE_SHA or BASELINE_BINARY). Through that server's API it writes the main issue, whose
# Verification document (two versions) holds the check c-target and the ask block a-verify, and
# whose notes.md cites dispatch://<main>/artifact/verification-md#b-c-target (a refs row and a
# block_refs row from the citation) and the address dispatch://<main>/artifact/notes-md#b-q-moved;
# an ask with block_artifact_id set on that document (a-verify's row); a comment whose anchor
# points at the document, at a quote of c-target; and a result on c-target (its check_results row
# holds the check_artifact_id and check_block_id pair). On a second issue, whose closure the
# closure leg reads (an issue's closure leaves its own documents out), it writes a comment citing
# c-target, a comment citing notes-md#b-q-moved, and one prose citation of a block no version
# holds, dispatch://<main>/artifact/verification-md#b-c-nowhere. On a third issue it writes one
# comment, citing notes-md#b-q-moved alone, so its closure reaches the Verification document only
# through the move appended below. On a fourth issue it writes one comment, citing c-target alone,
# so its closure reads that one citation: the second issue's closure keeps one row for the
# Verification document, which its citation of notes-md#b-q-moved reaches too once that move is
# appended.
#
# Through that server it records what each resolver answers for the citation of c-target: the
# reference read (GET /api/v1/references?to=, blockReferenceNode in api/references.go), the same
# reference pinned to the Verification document's newest version (`@v<n>`), the block-link read
# (GET /api/v1/block-links?from=<notes.md>&to=<verification.md>, refs.BlockLinks), the second
# issue's reference closure (GET /api/v1/issues/{key}/references, refs.Closure, which counts a
# cited block as the document holding it: documentOfTarget), and the backlink read of the same
# address; and the five pointer columns, refs.to_id, block_refs.to_id,
# asks.block_artifact_id, comments.anchor and the check_results pair. It stops that server, boots
# this head over the same database with the hold of R6's step, and waits for the backfill. Before
# the move it reads the five pointer columns as it captured them, so no migration rewrote one.
#
# The release before this branch writes no decisions document, so no move of the restore of the
# decisions step can be written through it: the driver appends, through psql, one moved_to tuple
# of the shape that restore writes (graphstore.TupleMovedTo, from a block address to a block, with
# the time of the move) from notes-md#q-moved to the node of a-verify, and resolves the second
# issue's citation of it through each resolver before the first node moves; the third issue's
# closure holds no link to the Verification document before that append and one after it.
#
# Then `envoy-dispatch census --store --verbose`: its `census: dangling_citations moved=<n>
# returning=<n>` line, whose citation lines never list the planted citation of c-nowhere; its
# `unresolved_citations n=<n>` line, which reads 1 or more, and whose citation lines list the
# planted citation; and its `census: versions …` line, which must read tree_mismatch=0 and
# tree_mismatch_repaired=0, or the run fails printing that line. Holding the block index's and the
# forms drain's leases, so no pass clears a mark it sets, it marks the Verification document owed
# its block index, by store_owed_at and then by a null version alone, and reads `n` one less each
# time, without the planted citation; it restores the row and gives the leases back. It waits for
# this head's build announcement and converts with `envoy-dispatch convert-issues --project
# PROJECT`, which moves the Verification document's blocks into the issue's tree: each block of
# that document holds one moved_to tuple, to its node in the tree, dated inside the conversion. It
# reads the citation again four ways: each resolver reaches the block at its new address, the far
# end of the one moved_to tuple that records the move (no second row for it), or the closure the
# document holding it, and answers the text captured before the upgrade; the backlink read answers
# the same links. The fourth issue's closure, whose one citation is of c-target, holds one link to
# the Verification document, whose fragment of the main issue's tree holds the block, and none to
# that tree. Each of the five pointers is a tuple of the store after the move, of the
# pointer's own kind (mentions, asked_on, anchored_in, result_of), from its owner to the node's new
# home, and each projection column names that home. Last `census --store --verbose` again, after
# the wait for every document's block index: the dangling line and `n` read as before the move,
# the planted citation still listed under `n` and never under the dangling line, and the versions
# line reads tree_mismatch=0 and tree_mismatch_repaired=0.
#
# Inputs: DATABASE_URL (infra_1253_upgrade on this machine), DISPATCH_TOKEN (e2e-token), PROJECT
# (CORE), DEV_SIGNIN_LOGIN (optional: the person the project's create names as its default assignee,
# alice where unset, as the Verification preamble signs her in), BASELINE_SHA or BASELINE_BINARY,
# and `envoy-dispatch` on PATH, built stamped with this head's commit.
#
# Each passing check prints `PASS: <section> <what>`; the first failing one prints
# `FAIL: <section> <what>: <observed>` on stderr and the run exits 1; a missing input exits 2. It
# prints no SKIP line. The last line is `PASS: issue-tree-redirects.sh complete <N> sections`.
# Every check is `cmd || fail …`, never part of an `&&` list.

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DATABASE_URL=${LEGION_TEST_PG_DSN%/*}/infra_1253_upgrade DISPATCH_TOKEN=e2e-token PROJECT=CORE \
         [DEV_SIGNIN_LOGIN=alice] BASELINE_SHA=<the commit of the release this branch lands after> \
         bash e2e/acceptance/issue-tree-redirects.sh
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

require_env DATABASE_URL DISPATCH_TOKEN PROJECT
require_commands curl date diff grep jq psql sed
readonly driver=issue-tree-redirects.sh
# shellcheck disable=SC2153 # PROJECT is the caller's input, checked by name above
project="$PROJECT"
readonly project
# Not readonly: lib-baseline.sh's baseline_boot takes a local of that name.
# shellcheck disable=SC2031 # the run's own DATABASE_URL, which no server's subshell changes
database_url="$DATABASE_URL"
readonly person_login="${DEV_SIGNIN_LOGIN:-alice}"
session="issue-tree-redirects-$(date +%s)-$$"
readonly session
# The words of c-target that the anchored comment quotes and every resolver answers.
readonly target_words="The redirect target check holds its words."

work_dir
cleanup() {
  local code=$?
  trap - EXIT INT TERM
  drop_index_leases
  tree_stop_head
  baseline_stop
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# issue_tree_redirects_resolve SECTION FILE NODE: what each resolver answers for the citation of
# c-target, written to FILE as one JSON object: `reference` and `pinned`, the node GET
# /api/v1/references?to= answers for the address and for the address pinned to version
# $pinned_version (its id and its text); `backlinks`, the edges that read answers (each edge's kind
# and its other end's kind, and the ids of the other ends); `block_links`, the links GET
# /api/v1/block-links answers from notes.md to the block whose node id is NODE (its id and its
# text, which neither release's block-link read fills: only the read of a node's own address
# answers its text, refs.Node); `closure`, the second issue's links to the Verification document
# `verification`, the node refs.Closure counts a cited block of it as (its id, its name and its
# text).
issue_tree_redirects_resolve() {
  local section="$1" file="$2" node="$3"
  tree_send GET "/api/v1/references?to=$(q "$target_address")"
  tree_want 200 "$section" "resolve $target_address through the reference read"
  cp "$work/body" "$work/resolve.reference"
  tree_send GET "/api/v1/references?to=$(q "$target_address@v$pinned_version")"
  tree_want 200 "$section" "resolve $target_address@v$pinned_version through the reference read pinned to a version"
  cp "$work/body" "$work/resolve.pinned"
  tree_send GET "/api/v1/block-links?from=$(q "dispatch://$main/artifact/notes-md")&to=$(q "dispatch://$main/artifact/verification-md")"
  tree_want 200 "$section" "read the block links from notes.md to verification.md of $main"
  cp "$work/body" "$work/resolve.links"
  tree_send GET "/api/v1/issues/$other/references"
  tree_want 200 "$section" "read the reference closure of $other"
  cp "$work/body" "$work/resolve.closure"
  jq -n --arg node "$node" --arg document "$verification" --slurpfile reference "$work/resolve.reference" \
    --slurpfile pinned "$work/resolve.pinned" --slurpfile links "$work/resolve.links" \
    --slurpfile closure "$work/resolve.closure" '{
      reference: ($reference[0].node | {id, text: (.text // "")}),
      pinned: ($pinned[0].node | {id, text: (.text // "")}),
      backlinks: {kinds: ([$reference[0].edges[] | "\(.kind) \(.node.kind)"] | sort),
                  ids: ([$reference[0].edges[] | .node.id] | sort)},
      block_links: [$links[0].links[] | select(.to.id == $node) | {id: .to.id, text: (.to.text // "")}],
      closure: [$closure[0].links[] | select(.node.kind == "artifact" and .node.id == $document)
                | {id: .node.id, name, text: (.node.text // "")}]
    }' >"$file" || fail "$section" "read what each resolver answers for $target_address" \
    "the answers do not read: $(head -c 300 "$work/resolve.reference")"
  printf 'resolvers of %s: %s\n' "$target_address" "$(jq -c . "$file")"
}

# issue_tree_redirects_pointers SECTION FILE: the five pointer columns, one line each, in FILE:
# the refs and block_refs rows of notes.md's citation of c-target, by the owners refs_owners and
# block_refs_owners name, the refs row the one whose block id is c-target at whichever address
# (the owner's citation of q-moved is no pointer at c-target), and the rows of the ask, the
# anchored comment and the result, by their ids.
issue_tree_redirects_pointers() {
  query "$1" "read the five pointer columns" "
    select concat_ws(E'\n',
      (select string_agg('refs ' || from_kind || ' ' || from_id || ' ' || to_kind || ' ' || to_id, E'\n' order by from_kind, from_id)
         from refs where (from_kind, from_id) in ($refs_owners) and split_part(to_id, '#', 2) = 'c-target'),
      (select string_agg('block_refs ' || artifact_id || ' ' || block_id || ' ' || from_node || ' ' || to_kind || ' ' || to_id, E'\n' order by artifact_id, block_id)
         from block_refs where (artifact_id, block_id) in ($block_refs_owners)),
      (select 'asks ' || id || ' ' || coalesce(block_artifact_id::text, 'null') || ' ' || coalesce(block_id, 'null') from asks where id = '$ask'),
      (select 'comments ' || id || ' ' || coalesce(anchor::text, 'null') from comments where id = '$anchored'),
      (select 'check_results ' || id || ' ' || coalesce(check_artifact_id::text, 'null') || ' ' || coalesce(check_block_id, 'null')
         from check_results where id = '$result'))"
  printf '%s\n' "$answer" >"$2"
}

# issue_tree_redirects_census SECTION [LABEL]: `envoy-dispatch census --store --verbose` over the
# database, which exits 0 or 1 (a refusal, whose reasons are other classes than the lines read
# here), its output in census_file, $work/census.LABEL (LABEL by default SECTION); its
# dangling_citations line in `dangling`, its unresolved_citations count in `unresolved`; and its
# `census: versions` line read by lib-tree.sh's tree_census_versions, which fails printing that
# line unless it reads tree_mismatch=0 and tree_mismatch_repaired=0. --verbose adds, under each of
# the two counters' lines, one line for each citation it counted, `census: dangling_citation
# set=<set> from=<kind>:<id> to=<address>` and `census: unresolved_citation from=<kind>:<id>
# to=<address>`, which issue_tree_redirects_lists reads.
issue_tree_redirects_census() {
  local section="$1" line
  census_file="$work/census.${2:-$1}"
  tree_envoy_dispatch_status census --store --verbose
  [[ "$tree_envoy_status" == 0 || "$tree_envoy_status" == 1 ]] ||
    fail "$section" "envoy-dispatch census --store is taken" "it exited $tree_envoy_status: $(tail -n 20 "$work/out")"
  cp "$work/out" "$census_file"
  grep -E '^census: dangling_citations|unresolved_citations|^census: (dangling|unresolved)_citation ' "$census_file" | sed 's/^/  /' || true
  line="$(grep -m 1 '^census: dangling_citations ' "$census_file")" ||
    fail "$section" "census --store prints its dangling_citations line" "it prints none: $(tail -n 20 "$census_file")"
  [[ "$line" =~ moved=([0-9,]+)\ returning=([0-9,]+) ]] ||
    fail "$section" "census --store prints its dangling_citations line" "the line reads: $line"
  dangling="moved=${BASH_REMATCH[1]} returning=${BASH_REMATCH[2]}"
  line="$(grep -m 1 -E 'unresolved_citations n=[0-9,]+' "$census_file")" ||
    fail "$section" "census --store prints its unresolved_citations line" "it prints none: $(tail -n 20 "$census_file")"
  [[ "$line" =~ unresolved_citations\ n=([0-9,]+) ]] ||
    fail "$section" "census --store prints its unresolved_citations line" "the line reads: $line"
  unresolved="${BASH_REMATCH[1]//,/}"
  tree_census_versions "$section" "each run of census --store reads tree_mismatch=0 and tree_mismatch_repaired=0" "" \
    "$census_file"
  pass "$section" "census --store reads dangling_citations $dangling and unresolved_citations n=$unresolved"
}

# issue_tree_redirects_lists COUNTER ADDRESS [FROM]: whether the census output census_file lists,
# under COUNTER (dangling_citation or unresolved_citation), a citation of ADDRESS, by the node FROM
# (<kind>:<id>) where given.
issue_tree_redirects_lists() {
  local counter="$1" address="$2" from="${3:-}" line
  while IFS= read -r line; do
    [[ "$line" == "census: $counter "* && "$line" == *" to=$address" ]] || continue
    [[ -n "$from" && "$line" != *" from=$from to=$address" ]] || return 0
  done <"$census_file"
  return 1
}

# issue_tree_redirects_listed COUNTER: the citation lines census_file holds under COUNTER, joined
# by ';', for a failure message.
issue_tree_redirects_listed() {
  grep "^census: $1 " "$census_file" | tr '\n' ';' || true
}

# issue_tree_redirects_planted SECTION WHEN: the census output census_file counts the planted
# citation of c-nowhere, the second issue's comment planted_comment citing planted_node, under
# unresolved_citations, and does not count it under the dangling_citations line, which reads only
# addresses a moved_to was stated from (dispatch://INFRA-1150's danglingRead).
issue_tree_redirects_planted() {
  issue_tree_redirects_lists unresolved_citation "$planted_node" "comment:$planted_comment" ||
    fail "$1" "unresolved_citations counts the planted citation of c-nowhere $2" \
      "it lists no citation from=comment:$planted_comment to=$planted_node: $(issue_tree_redirects_listed unresolved_citation)"
  ! issue_tree_redirects_lists dangling_citation "$planted_node" ||
    fail "$1" "the dangling_citations line does not count the planted citation of c-nowhere $2" \
      "it lists $(issue_tree_redirects_listed dangling_citation)"
  pass "$1" "unresolved_citations counts the planted citation of c-nowhere $2, and the dangling_citations line does not"
}

# issue_tree_redirects_tuple SECTION WHAT FROM_KIND FROM_ID KIND TO_ID: the pointer's own tuple, of
# KIND, which the store holds now from the node FROM_KIND FROM_ID to the node TO_ID: the newest
# tuple of KIND between the two asserts. A tuple of another kind between the two is not the
# pointer: a comment that answers nothing holds a part_of beside its anchored_in to the same node
# (graphstore.TupleAnchoredIn), and a result a part_of beside its result_of to its check.
issue_tree_redirects_tuple() {
  query "$1" "read the $5 tuples from $3 $4 to $6" "
    select count(*) from (
      select t.asserted from graph_tuples t
      where t.from_kind = '$3' and t.from_id = '$4' and t.kind = '$5' and t.to_id = '$6'
      order by t.seq desc limit 1
    ) newest where asserted"
  ((answer > 0)) || fail "$1" "$2 is a tuple of kind $5 in the store" "no current $5 tuple runs from $3 $4 to $6"
}

# --- setup and the corpus, through the earlier release ----------------------------------------------

tree_reset_database "$database_url" infra_1253_upgrade setup
baseline_start
token="$baseline_token"
unset DISPATCH_TOKEN DISPATCH_TOKEN_FILE
base="$baseline_url"
tree_init
tree_sign_in setup "$person_login"
tree_create_project setup "$project" "The citations the move keeps"

section=corpus
printf 'The main issue, whose Verification document moves.\n\n:::requirement{#r-main}\nThe main issue keeps every citation.\n:::\n' \
  >"$work/main-spec.md"
corpus_issue "$section" "The issue whose Verification document moves into its tree" "$work/main-spec.md"
readonly main="$corpus_key"
tree_key "$section" "create the main issue" "$main"
{
  printf 'How the main issue is proved.\n\n'
  printf ':::check{#c-target serves="dispatch://%s/spec#b-r-main" surface="cli" run="bash e2e/acceptance/issue-tree-redirects.sh" negative_control="Leave a moved_to tuple out and the citation dangles."}\n%s\n:::\n\n' \
    "$main" "$target_words"
  printf ':::ask{#a-verify urgency="low"}\nWhich store does the target check read?\n:::\n\n'
  corpus_shapes verification.md main-verification
} >"$work/main-verification.md"
corpus_upload "$section" "$main" verification.md "$work/main-verification.md"
readonly verification="$corpus_doc"
corpus_revise "$section" "$verification" verification.md 2
printf '# Notes\n\nThe notes cite dispatch://%s/artifact/verification-md#b-c-target.\n\nThe moved question was dispatch://%s/artifact/notes-md#b-q-moved.\n' \
  "$main" "$main" >"$work/main-notes.md"
corpus_upload "$section" "$main" notes.md "$work/main-notes.md"
readonly notes="$corpus_doc"
corpus_wait_settled "$section"
corpus_version "$section" "$verification"
readonly pinned_version="$tree_value"
query "$section" "read the ask of the block a-verify" \
  "select coalesce((select id::text from asks where block_artifact_id = '$verification' and block_id = 'a-verify'), '')"
readonly ask="$answer"
[[ -n "$ask" ]] || fail "$section" "the ask block a-verify of verification.md has its ask row" "asks holds none"
tree_send POST "/api/v1/issues/$main/comments" "$(jq -cn --arg v "$verification" --arg q "$target_words" --argjson a "$(tree_actor)" \
  '{body: "The quoted check is the one that moves.", anchor: {artifact: $v, quote: $q}, actor: $a}')"
tree_want 201 "$section" "write a comment anchored at a quote of c-target"
tree_field "$section" "write a comment anchored at a quote of c-target" .id
readonly anchored="$tree_value"
corpus_result "$section" "$main" c-target pass "$corpus_commit_one" tester
readonly result="$tree_value"
printf 'An issue whose comments cite the main issue.\n' >"$work/other-spec.md"
corpus_issue "$section" "The issue whose closure reads the citation" "$work/other-spec.md"
readonly other="$corpus_key"
corpus_comment agent "$section" "$other" "The check that moves is dispatch://$main/artifact/verification-md#b-c-target."
readonly cite_comment="$corpus_item"
corpus_comment agent "$section" "$other" "The moved question is dispatch://$main/artifact/notes-md#b-q-moved."
corpus_comment agent "$section" "$other" "A citation of dispatch://$main/artifact/verification-md#b-c-nowhere, which no version holds."
readonly planted_comment="$corpus_item"
# The third issue's one citation is of notes-md#b-q-moved, which no block holds until the moved_to
# tuple appended below runs from it, so its closure reaches verification.md through that move alone.
printf 'An issue whose one comment cites the moved question.\n' >"$work/third-spec.md"
corpus_issue "$section" "The issue whose closure reads the moved question alone" "$work/third-spec.md"
readonly third="$corpus_key"
corpus_comment agent "$section" "$third" "The moved question is dispatch://$main/artifact/notes-md#b-q-moved."
readonly third_comment="$corpus_item"
# The fourth issue's one citation is of c-target. The second issue's closure keeps one row for
# verification.md, with its lowest via (refs.Closure's oneRowPerNode), and from the append below
# its citation of notes-md#b-q-moved reaches that document too, so only this issue's closure reads
# what the citation of c-target alone reaches.
printf 'An issue whose one comment cites c-target.\n' >"$work/alone-spec.md"
corpus_issue "$section" "The issue whose closure reads the citation of c-target alone" "$work/alone-spec.md"
readonly alone="$corpus_key"
corpus_comment agent "$section" "$alone" "The check that moves is dispatch://$main/artifact/verification-md#b-c-target."
readonly alone_comment="$corpus_item"
corpus_wait_settled "$section"
query "$section" "read the node ids of the cited blocks" \
  "select (select ref_key from artifacts where id = '$verification') || ' ' || (select ref_key from artifacts where id = '$notes')"
read -r verification_ref notes_ref <<<"$answer"
readonly target_node="$verification_ref#c-target" ask_node="$verification_ref#a-verify" moved_node="$notes_ref#q-moved"
readonly planted_node="$verification_ref#c-nowhere"
readonly target_address="dispatch://$main/artifact/verification-md#b-c-target"
readonly moved_address="dispatch://$main/artifact/notes-md#b-q-moved"
pass "$section" "wrote $main (verification.md $verification at version $pinned_version, notes.md $notes, the ask $ask, the anchored comment $anchored, the result $result) and $other (the citation $cite_comment)"
pass "$section" "wrote $third, whose one comment $third_comment cites $moved_address, and $other's planted citation $planted_comment of $planted_node"
pass "$section" "wrote $alone, whose one comment $alone_comment cites $target_address"
# The owners of the refs and block_refs rows of the citations of c-target, as the earlier release
# wrote them: each pointer read after this one reads these rows by their owner, wherever they
# point.
# The refs pointer is notes.md's, the document citation: the conversion rewrites a document's refs
# row at a moved block (docs' movePointers), while the second issue's comment reaches the move
# through moved_to, which the closure and backlink reads take.
query "$section" "read the owners of the refs rows of the citations of c-target" \
  "select coalesce(string_agg('(' || quote_literal(from_kind) || ', ' || quote_literal(from_id) || ')', ', '), '')
   from refs where to_id = '$target_node' and from_kind = 'artifact' and from_id = '$notes'"
[[ -n "$answer" ]] || fail "$section" "the earlier release wrote the refs pointer of a citation of c-target" "refs holds no row to $target_node"
readonly refs_owners="$answer"
query "$section" "read the owners of the block_refs rows of the citations of c-target" \
  "select coalesce(string_agg('(' || quote_literal(artifact_id::text) || '::uuid, ' || quote_literal(block_id) || ')', ', '), '')
   from block_refs where to_id = '$target_node'"
[[ -n "$answer" ]] || fail "$section" "the earlier release wrote the block_refs pointer of a citation of c-target" "block_refs holds no row to $target_node"
readonly block_refs_owners="$answer"
issue_tree_redirects_resolve "$section" "$work/resolved.captured" "$target_node"
issue_tree_redirects_pointers "$section" "$work/pointers.captured"
sed 's/^/captured pointer: /' "$work/pointers.captured"
for pointer in refs block_refs asks comments check_results; do
  grep -q "^$pointer " "$work/pointers.captured" ||
    fail "$section" "the earlier release wrote the $pointer pointer" "the rows hold none: $(tr '\n' ';' <"$work/pointers.captured")"
done
# The reference read and its pinned read answer c-target with its words; the block-link read
# answers one link to it, and the closure one link to the document holding it.
readonly resolved_test='([.reference, .pinned] | all(. != null and .id == $n and (.text | contains($w))))
  and (.block_links | length == 1 and .[0].id == $n) and (.closure | length == 1 and .[0].id == $d)'
jq -e --arg n "$target_node" --arg w "$target_words" --arg d "$verification" "$resolved_test" \
  "$work/resolved.captured" >/dev/null ||
  fail "$section" "each resolver of the earlier release answers c-target at $target_node, the closure its document $verification" \
    "$(<"$work/resolved.captured")"
pass "$section" "captured what each resolver answers for $target_address and the five pointer columns, through the earlier release"
baseline_stop_server

# --- upgrade: before the first move ------------------------------------------------------------------

section=upgrade
tree_boot_head head
base="$tree_head_url"
tree_wait_backfill "$section"
issue_tree_redirects_pointers "$section" "$work/pointers.upgraded"
differs="$(diff "$work/pointers.captured" "$work/pointers.upgraded")" || true
[[ -z "$differs" ]] ||
  fail "$section" "no migration rewrote a pointer: the five columns read as captured" "they differ (< captured, > now): $(tr '\n' ';' <<<"$differs")"
pass "$section" "no migration rewrote a pointer: the five pointer columns read as captured"
issue_tree_redirects_resolve "$section" "$work/resolved.upgraded" "$target_node"
jq -e --arg n "$target_node" --arg w "$target_words" --arg d "$verification" "$resolved_test" \
  "$work/resolved.upgraded" >/dev/null ||
  fail "$section" "every resolver answers c-target at $target_node, the closure its document $verification, before the move" \
    "$(<"$work/resolved.upgraded")"
pass "$section" "every resolver answers c-target at $target_node, the closure its document $verification, before the move"
# The third issue cites notes-md#b-q-moved alone, so its closure reaches verification.md only once
# a moved_to tuple runs from that address; the second issue's closure already holds that link
# through its citation of c-target.
tree_send GET "/api/v1/issues/$third/references"
tree_want 200 "$section" "read the reference closure of $third before a moved_to tuple runs from $moved_node"
expect "$section" "the closure of $third, whose one citation is $moved_address, holds no link to $verification before a moved_to tuple runs from $moved_node" 0 \
  --arg d "$verification" '[.links[] | select(.node.kind == "artifact" and .node.id == $d)] | length'
# One move of the restore's shape, which the release before cannot write, resolved through each
# resolver before the first node of this child moves.
query "$section" "append a moved_to tuple of the restore's shape from $moved_node to $ask_node" "
  insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
  values ('block', '$moved_node', 'moved_to', 'block', '$ask_node', clock_timestamp(),
          jsonb_build_object('kind', 'session', 'id', '$session'), 0)
  returning seq"
pass "$section" "appended the moved_to tuple $answer from $moved_node to $ask_node"
tree_send GET "/api/v1/references?to=$(q "$moved_address")"
tree_want 200 "$section" "resolve $moved_address through the reference read"
expect "$section" "the reference read resolves the moved address $moved_address to $ask_node" "$(jq -cn --arg v "$ask_node" '$v')" '.node.id'
tree_send GET "/api/v1/block-links?from=$(q "dispatch://$main/artifact/notes-md")&to=$(q "dispatch://$main/artifact/verification-md")"
tree_want 200 "$section" "read the block links from notes.md to verification.md of $main"
expect "$section" "the block-link read resolves the moved address to $ask_node" true --arg n "$ask_node" '[.links[] | select(.to.id == $n)] | length >= 1'
tree_send GET "/api/v1/issues/$other/references"
tree_want 200 "$section" "read the reference closure of $other"
expect "$section" "the closure of $other resolves the moved address to the document holding $ask_node, $verification" true \
  --arg d "$verification" '[.links[] | select(.node.kind == "artifact" and .node.id == $d)] | length >= 1'
tree_send GET "/api/v1/issues/$third/references"
tree_want 200 "$section" "read the reference closure of $third"
expect "$section" "the closure of $third, whose one citation is $moved_address, resolves it through the moved_to tuple to the document holding $ask_node, $verification" true \
  --arg d "$verification" '[.links[] | select(.node.kind == "artifact" and .node.id == $d)] | length >= 1'
issue_tree_redirects_census "$section"
readonly dangling_before="$dangling" unresolved_before="$unresolved"
((unresolved_before >= 1)) ||
  fail "$section" "unresolved_citations reads 1 or more before the move, the planted citation of c-nowhere among them" "it reads $unresolved_before"
issue_tree_redirects_planted "$section" "before the move"
pass "$section" "unresolved_citations reads $unresolved_before before the move, the planted citation of c-nowhere among them"
# The counter leaves out a citation of a block of a document that owes its block index, by either
# mark (R13). Holding the block index's lease and the forms drain's (lib.sh's hold_index_leases),
# so no pass of this head clears a mark the driver sets, it marks verification.md, the document of
# the planted citation's target, owed by store_owed_at, then by a null version alone, and reads n
# one less each time, without the planted citation; then it restores the row as it stood, gives
# the leases back and waits again until nothing is owed.
hold_index_leases "$section"
query "$section" "read the indexed version of $verification" \
  "select coalesce((select version::text from document_block_versions
     where artifact_id = '$verification' and version is not null and store_owed_at is null), '')"
readonly indexed_version="$answer"
[[ -n "$indexed_version" ]] ||
  fail "$section" "$verification owes no block index before the driver marks it" \
    "its document_block_versions row holds a null version or store_owed_at, or it has none"
for mark in store_owed_at version; do
  case "$mark" in
    store_owed_at) owed_by="store_owed_at alone" assignments="store_owed_at = clock_timestamp()" ;;
    version) owed_by="a null version alone" assignments="store_owed_at = null, version = null" ;;
  esac
  query "$section" "mark $verification owed its block index by $owed_by" \
    "update document_block_versions set $assignments where artifact_id = '$verification' returning artifact_id"
  [[ "$answer" == "$verification" ]] ||
    fail "$section" "mark $verification owed its block index by $owed_by" "the update named no row: '$answer'"
  issue_tree_redirects_census "$section" "owed-$mark"
  ((unresolved == unresolved_before - 1)) ||
    fail "$section" "unresolved_citations leaves out the planted citation of c-nowhere while $verification owes its block index by $owed_by" \
      "it reads n=$unresolved, and read n=$unresolved_before with nothing owed"
  ! issue_tree_redirects_lists unresolved_citation "$planted_node" ||
    fail "$section" "unresolved_citations leaves out the planted citation of c-nowhere while $verification owes its block index by $owed_by" \
      "it lists it: $(issue_tree_redirects_listed unresolved_citation)"
  pass "$section" "unresolved_citations reads n=$unresolved, without the planted citation of c-nowhere, while $verification owes its block index by $owed_by"
done
query "$section" "restore the block index row of $verification" \
  "update document_block_versions set version = $indexed_version, store_owed_at = null where artifact_id = '$verification' returning version"
[[ "$answer" == "$indexed_version" ]] ||
  fail "$section" "restore the block index row of $verification" "the update answered '$answer', want version $indexed_version"
give_index_lease "$section"
tree_wait_backfill "$section"

# --- convert ------------------------------------------------------------------------------------------

section=convert
tree_wait_announcement "$section"
# Each block of verification.md as its block index holds it before the move, and the database's
# clock before and after the conversion, whose transaction dates the moved_to tuples it appends.
query "$section" "read the blocks of $verification before the move" \
  "select count(*) || ' ' || coalesce(string_agg(quote_literal(node_id), ',' order by node_id), '')
   from document_blocks where artifact_id = '$verification'"
read -r moving_count moving_nodes <<<"$answer"
((moving_count > 0)) ||
  fail "$section" "the block index of $verification holds its blocks before the move" "document_blocks holds none of it"
query "$section" "read the database's clock before the move" "select clock_timestamp()"
readonly move_started="$answer"
tree_convert "$section"
query "$section" "read the database's clock after the move" "select clock_timestamp()"
readonly move_ended="$answer"
sed 's/^/  /' "$work/out"
query "$section" "read the moved_to rows from $target_node" "
  select count(*) || ' ' || coalesce((select to_kind || ' ' || to_id || ' ' || at from graph_tuples
    where from_kind = 'block' and from_id = '$target_node' and kind = 'moved_to' and asserted order by seq desc limit 1), 'none none none')
  from graph_tuples where from_kind = 'block' and from_id = '$target_node' and kind = 'moved_to'"
read -r rows to_kind new_node moved_at <<<"$answer"
[[ "$rows" == 1 && "$to_kind" == block ]] ||
  fail "$section" "one moved_to tuple records the move of $target_node" "graph_tuples holds $rows rows from it, the newest asserted to $to_kind $new_node"
pass "$section" "one moved_to tuple records the move of $target_node to $new_node at $moved_at, and no second row"
query "$section" "read the new home of a-verify and the main issue's tree" "
  select coalesce((select to_id from graph_tuples where from_kind = 'block' and from_id = '$ask_node' and kind = 'moved_to'
                   and asserted order by seq desc limit 1), 'none')
         || ' ' || coalesce((select artifact_id::text from issue_trees where issue_key = '$main'), 'none')"
read -r new_ask_node tree_artifact <<<"$answer"
[[ "$new_ask_node" != none && "$tree_artifact" != none ]] ||
  fail "$section" "the move gives a-verify a new home in the tree of $main" "a-verify moved to $new_ask_node, and the issue's tree is $tree_artifact"
readonly new_node new_ask_node tree_artifact
query "$section" "read the moved_to rows from each block of $verification" "
  select count(*) || ' ' || coalesce(min(m.node || ': rows=' || m.rows || ' to_its_node_in_the_tree=' || m.held
                                          || ' dated_in_the_move=' || m.timed || ' at=' || coalesce(m.ats, 'none')), 'none')
  from (
    select old.node, count(t.seq) as rows,
           count(t.seq) filter (where t.asserted and t.to_kind = 'block' and exists (
             select 1 from document_blocks b
             join issue_room_blocks r on r.tree_artifact_id = b.artifact_id and r.block_id = b.block_id
             where b.artifact_id = '$tree_artifact' and b.node_id = t.to_id and r.document_id = '$verification')) as held,
           count(t.seq) filter (where t.at between '$move_started'::timestamptz and '$move_ended'::timestamptz) as timed,
           string_agg(t.at::text, ',' order by t.seq) as ats
    from unnest(array[$moving_nodes]::text[]) as old (node)
    left join graph_tuples t on t.from_kind = 'block' and t.from_id = old.node and t.kind = 'moved_to'
    group by old.node
  ) m
  where m.rows <> 1 or m.held <> 1 or m.timed <> 1"
read -r differing first_differing <<<"$answer"
[[ "$differing" == 0 ]] ||
  fail "$section" "one appended moved_to tuple records the move of each of the $moving_count blocks of $verification, to its node in the tree of $main, at the time of the move" \
    "$differing of them differ, first $first_differing; the move ran between $move_started and $move_ended"
pass "$section" "one appended moved_to tuple records the move of each of the $moving_count blocks of $verification, to its node in the tree of $main, between $move_started and $move_ended, and no second row"

# --- redirects: the citation after the move -------------------------------------------------------------

section=redirects
issue_tree_redirects_resolve "$section" "$work/resolved.moved" "$new_node"
for leg in reference pinned block_links closure; do
  # The one answer of each resolver for the node: the node itself, or the one link to it; the
  # closure's is the document holding it, at any address of the block.
  pick=".$leg"
  [[ "$leg" == reference || "$leg" == pinned ]] || pick=".$leg | if length == 1 then .[0] else null end"
  reach="$new_node"
  [[ "$leg" != closure ]] || reach="$verification"
  moved="$(jq -c "$pick" "$work/resolved.moved")"
  captured="$(jq -c "$pick" "$work/resolved.captured")"
  [[ "$(jq -r '.id // "none"' <<<"$moved")" == "$reach" ]] ||
    fail "$section" "the $leg resolver reaches c-target at its new address $new_node ($reach)" "it answers $moved"
  [[ "$(jq -c 'del(.id)' <<<"$moved")" == "$(jq -c 'del(.id)' <<<"$captured")" ]] ||
    fail "$section" "the $leg resolver answers the text captured before the upgrade" "it answers $moved, captured $captured"
  pass "$section" "the $leg resolver reaches c-target at $new_node ($reach) with the text captured before the upgrade"
done
# The citation of c-target alone after the move: the closure of the fourth issue, whose one
# citation it is, holds no link to the main issue's tree, tree_artifact as issue_trees names it, and
# one to verification.md, the document whose fragment of that tree holds the block, by the id its
# upload answered.
tree_send GET "/api/v1/issues/$alone/references"
tree_want 200 "$section" "read the reference closure of $alone"
alone_links="$(jq -c '[.links[] | {kind: .node.kind, id: .node.id, ref: .node.ref, name, via}]' "$work/body")" ||
  fail "$section" "read the reference closure of $alone" "its links do not read: $(body)"
jq -e --arg t "$tree_artifact" 'all(.[]; .id != $t)' <<<"$alone_links" >/dev/null ||
  fail "$section" "the closure of $alone, whose one citation is $target_address, never reaches the tree $tree_artifact of $main" \
    "it answers $(jq -c --arg t "$tree_artifact" '[.[] | select(.id == $t)]' <<<"$alone_links")"
jq -e --arg d "$verification" '[.[] | select(.kind == "artifact" and .id == $d)] | length == 1' <<<"$alone_links" >/dev/null ||
  fail "$section" "the closure of $alone, whose one citation is $target_address, reaches the Verification document $verification" \
    "it answers $alone_links"
pass "$section" "the closure of $alone, whose one citation is $target_address, reaches the Verification document $verification and never the tree $tree_artifact: $alone_links"
[[ "$(jq -c '.backlinks.kinds' "$work/resolved.moved")" == "$(jq -c '.backlinks.kinds' "$work/resolved.captured")" ]] ||
  fail "$section" "the backlink read of $target_address answers the links it answered before the upgrade" \
    "it answers $(jq -c '.backlinks' "$work/resolved.moved"), captured $(jq -c '.backlinks' "$work/resolved.captured")"
# The citation's end is a block of the comment, `comment/<id>#b<n>`, or the comment itself.
jq -e --arg c "$cite_comment" '.backlinks.ids | any(. == "comment/" + $c or startswith("comment/" + $c + "#"))' "$work/resolved.moved" >/dev/null ||
  fail "$section" "the backlink read of $target_address answers the comment $cite_comment" "it answers $(jq -c '.backlinks' "$work/resolved.moved")"
pass "$section" "the backlink read of $target_address answers the links it answered before the upgrade"

# --- pointers: each a tuple after the move, and its projection naming the node's new home ------------

section=pointers
issue_tree_redirects_pointers "$section" "$work/pointers.moved"
sed 's/^/pointer after the move: /' "$work/pointers.moved"
readonly new_block="${new_node##*#}" new_ask_block="${new_ask_node##*#}"
while read -r table rest; do
  case "$table" in
    refs)
      read -r from_kind from_id to_kind to_id <<<"$rest"
      [[ "$to_kind $to_id" == "block $new_node" ]] ||
        fail "$section" "refs.to_id of $from_kind $from_id names the node's new home" "it names $to_kind $to_id, want block $new_node"
      # The store addresses a document by its ref_key, where refs names it by its uuid.
      owner="$from_id"
      if [[ "$from_kind" == artifact ]]; then
        query "$section" "read the ref_key of the document $from_id" "select coalesce((select ref_key from artifacts where id::text = '$from_id'), '')"
        owner="$answer"
      fi
      # The pointer's tuple is of the row's own kind, mentions for a citation.
      query "$section" "read the kind of the refs row of $from_kind $from_id" \
        "select coalesce((select kind from refs where from_kind = '$from_kind' and from_id = '$from_id' and to_kind = 'block' and to_id = '$new_node'), '')"
      [[ -n "$answer" ]] || fail "$section" "read the kind of the refs row of $from_kind $from_id" "refs holds no row from it to $new_node"
      issue_tree_redirects_tuple "$section" "the citation of $from_kind $from_id" "$from_kind" "$owner" "$answer" "$new_node"
      ;;
    block_refs)
      read -r ref_artifact ref_block from_node to_kind to_id <<<"$rest"
      [[ "$to_kind $to_id" == "block $new_node" ]] ||
        fail "$section" "block_refs.to_id of $from_node names the node's new home" "it names $to_kind $to_id, want block $new_node"
      query "$section" "read the kind of the block_refs row of $from_node" \
        "select coalesce((select string_agg(kind, ' ' order by kind) from block_refs
           where artifact_id = '$ref_artifact' and block_id = '$ref_block' and to_kind = 'block' and to_id = '$new_node'), '')"
      [[ -n "$answer" ]] || fail "$section" "read the kind of the block_refs row of $from_node" "block_refs holds no row from it to $new_node"
      for ref_kind in $answer; do
        issue_tree_redirects_tuple "$section" "the citation of block $from_node" block "$from_node" "$ref_kind" "$new_node"
      done
      ;;
    asks)
      read -r id block_artifact block_id <<<"$rest"
      [[ "$block_artifact $block_id" == "$tree_artifact $new_ask_block" ]] ||
        fail "$section" "asks.block_artifact_id of $id names the new home of a-verify" \
          "it names $block_artifact $block_id, want $tree_artifact $new_ask_block"
      issue_tree_redirects_tuple "$section" "the ask $id's block" ask "$id" asked_on "$new_ask_node"
      ;;
    comments)
      # The anchor points at the document (its artifact_id) and at the block the quote stands
      # in, the paragraph inside c-target; the conversion keeps both, renaming only a reminted
      # block id (docs' moveAsks), and moves the anchored_in tuple to that block's node in the
      # room.
      read -r id anchor <<<"$rest"
      anchor_block="$(jq -r '.block_id // ""' <<<"$anchor")"
      captured_block="$(sed -n "s/^comments $id //p" "$work/pointers.captured" | jq -r '.block_id // ""')"
      [[ "$(jq -r '.artifact_id' <<<"$anchor")" == "$verification" && -n "$anchor_block" && "$anchor_block" == "$captured_block" ]] ||
        fail "$section" "comments.anchor of $id points at the document $verification and the block the quote stands in" \
          "it reads $anchor, want artifact_id $verification and block_id $captured_block, as captured"
      issue_tree_redirects_tuple "$section" "the anchor of the comment $id" comment "$id" anchored_in "${new_node%#*}#$anchor_block"
      ;;
    check_results)
      read -r id check_artifact check_block <<<"$rest"
      [[ "$check_artifact $check_block" == "$tree_artifact $new_block" ]] ||
        fail "$section" "the check_results pair of $id names the new home of c-target" \
          "it reads $check_artifact $check_block, want $tree_artifact $new_block"
      issue_tree_redirects_tuple "$section" "the result $id's check" result "$id" result_of "$new_node"
      ;;
    *) fail "$section" "read the five pointer columns" "a line names no pointer: $table $rest" ;;
  esac
  pass "$section" "the $table pointer is a tuple of the store and its projection names the node's new home"
done <"$work/pointers.moved"
for pointer in refs block_refs asks comments check_results; do
  grep -q "^$pointer " "$work/pointers.moved" ||
    fail "$section" "the $pointer pointer stands after the move" "the rows hold none: $(tr '\n' ';' <"$work/pointers.moved")"
done

# --- census: the counters after the move ---------------------------------------------------------------

section=census
tree_wait_backfill "$section"
issue_tree_redirects_census "$section"
[[ "$dangling" == "$dangling_before" ]] ||
  fail "$section" "the dangling_citations line reads after the move as before it" "it reads $dangling, and read $dangling_before before the move"
[[ "$unresolved" == "$unresolved_before" ]] ||
  fail "$section" "unresolved_citations reads after the move as before it, the planted citation still in it" \
    "it reads n=$unresolved, and read n=$unresolved_before before the move"
issue_tree_redirects_planted "$section" "after the move"
pass "$section" "no citation the move touched dangles: dangling_citations $dangling and unresolved_citations n=$unresolved, as before the move"

printf 'PASS: %s complete 7 sections\n' "$driver"
