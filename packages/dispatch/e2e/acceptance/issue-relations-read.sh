#!/usr/bin/env bash
# The check c-issue-relations-read: every relation between issues is a tuple with one writer, read
# back in one read, and the issue read answers its query nodes. It runs against the server of
# `bun run dispatch:local`, on the database that server serves, and seeds every issue it reads.
#
#   R1 It creates, in PROJECT, a parent P, a sibling S, an issue D and a third issue T holding an
#      agent's comment and message; a project of the run's own holding an issue with a comment;
#      and the issue I under P, waiting on S, whose duplicate_of is D, written through the
#      duplicate_of field of POST /api/v1/issues.
#   R2 Through PATCH /api/v1/issues/{key} it sets I's filed_from to the comment's canonical
#      reference, and then sends five values the field refuses: an issue key, the comment's block
#      reference (#b-), a comment of the other project, a comment reference whose uuid no row holds
#      and a block of a spec. Each is 400 naming filed_from, and I's filed_from still names the
#      comment after each. A 200 fails naming the value that was taken.
#   R3 GET /api/v1/references?from=<I> answers child_of P, needs S, duplicate_of D and filed_from
#      the comment, one edge of each kind, each at its target. The read reaches no node through a
#      document row: each of the four edges is the store's current tuple of its kind out of I's
#      own node, no mention and no block of a document; and a document the driver uploads to I,
#      citing T and the message, to which I holds no relation, reaches both (the same read from
#      that document answers them), while the read of I answers neither.
#   R4 `dispatch read --issue I` prints the same four, once each, in its Links: section.
#   R5 `dispatch issue --duplicate-of I` creates I2, and `dispatch issue-update --filed-from` sets
#      its filed_from to the message's canonical reference; the store holds I2's current
#      duplicate_of tuple at I and its filed_from tuple at the message.
#   R6 PATCH /api/v1/issues/{I2} {needs: [S]} writes a dependency: the store holds the needs tuple
#      from I2 to S and issue_links holds the row (I2, blocked_by, S). A failure prints both reads.
#   R7 The issue read of I, which is converted, answers in verification_artifact_id and
#      plan_artifact_id the artifact ids of its verification and plan query nodes, and its spec as
#      its primary document, the store holding a query node for each of its four queries and the
#      read's `queries` naming each of them. Neither field reaches its node through a document row:
#      the driver gives two other documents of I the verification and the plan role in their rows
#      (the role a document row of an issue that has not converted carries), and the issue read of
#      I still answers the query nodes in both fields and in `queries`, never those documents; the
#      roles are cleared again before the section ends. While a server process that lists no
#      issue_room capability is live, an issue is born unconverted: the driver stands one in (a copy
#      of the server's own row of server_processes, with no capabilities and a heartbeat of its
#      own, removed again before the section ends) and creates U, whose issue read answers in those
#      two fields the ids of its role documents, neither of them a query node.
#   R8 It searches packages/dispatch/web/src, packages/envoy-client/src and packages/daemon for a
#      reader of either field, after finding a reader it plants in a scratch copy of one file and a
#      reader of each shape the search counts (a key or an index in single quotes, a renamed
#      destructuring, one across lines, a parameter's, a Go json tag, and a Go read of the daemon's
#      wire field by its Go name), and finds none that is not marked
#      `kept for one release: role-artifact-ids` on its line or the line above: the fallback each
#      keeps for one release where an issue read carries no `queries`, as a Dispatch of the release
#      before answers it. The results read's own member of that name (GET
#      /api/v1/issues/{key}/results, which answers {issue, verification_artifact_id, checks}) is no
#      field of the issue read, and the search leaves it out, as a results struct it plants beside
#      the Go json tag proves.
#
# Inputs: DATABASE_URL (the database the server serves, on this machine: the driver reads the store
# through psql and stands R7's process row there), DISPATCH_URL (the server), DISPATCH_TOKEN or
# DISPATCH_TOKEN_FILE (the agent bearer, read here and never printed) and PROJECT (an existing
# project key). `bun` runs the dispatch CLI of this checkout. Each unmet input is exit 2. The agent
# bearer writes every issue, comment and message, and closes the issues when the run ends, also
# when a check fails; the other project stays, since no route removes a project.
#
# It must run alone on its server: no other driver, test or person may write to that server while
# it runs. For the few seconds R7's stand-in process row is live, every issue that server creates
# is born unconverted, whoever creates it, so another run's issue would not be converted as that
# run expects; and another run that stood in a process row of its own, or waited on the fleet's
# build announcement, would read this row as a live process of an earlier build.
#
# Each passing check prints `PASS: <section> <what>`; the first failing one prints
# `FAIL: <section> <what>: <observed>` on stderr and the script exits 1. It prints no SKIP line. The
# last line is `PASS: issue-relations-read.sh complete 8 sections`. Every check is `cmd || fail …`,
# never part of an `&&` list.

# shellcheck disable=SC2016 # the single-quoted jq filters and SQL name jq and psql variables
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable DISPATCH_URL=http://127.0.0.1:8777 \
         DISPATCH_TOKEN=e2e-token PROJECT=CORE bash e2e/acceptance/issue-relations-read.sh
       (run from packages/dispatch against `bun run dispatch:local`; DATABASE_URL names the
       database that server serves, on this machine; DISPATCH_TOKEN_FILE may stand in for
       DISPATCH_TOKEN)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
# shellcheck source-path=SCRIPTDIR source=lib-tree.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-tree.sh"
# shellcheck source-path=SCRIPTDIR source=seed-corpus.sh
. "$(dirname "${BASH_SOURCE[0]}")/seed-corpus.sh"

require_env DATABASE_URL DISPATCH_URL PROJECT
require_commands bun curl grep jq psql
# shellcheck disable=SC2031 # the run's own DATABASE_URL
loopback_database_url "$DATABASE_URL" || {
  printf 'issue-relations-read.sh: DATABASE_URL names no single loopback host; the driver writes a process row into the store it names\n' >&2
  usage
  exit 2
}
read_bearer

readonly driver=issue-relations-read.sh
# shellcheck disable=SC2031 # the caller's DISPATCH_URL; only lib.sh's `cli` exports another
readonly base="${DISPATCH_URL%/}"
# shellcheck disable=SC2153 # PROJECT is the caller's input, checked by name above
readonly project="$PROJECT"
# shellcheck disable=SC2031 # the run's own DATABASE_URL
readonly database_url="$DATABASE_URL"
stamp="$(date +%s)-$$"
readonly stamp
readonly session="issue-relations-read-$stamp"
# The checkout's root, whose three trees R8 searches.
repo_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../../.." && pwd)"
readonly repo_root

work_dir
tree_init
tree_cli_init

keys=()
hold_instance=""
hold_pid=""
# The documents of I whose rows R7 gives a role, cleared again before R7 ends or, after a failure,
# by cleanup.
role_documents=()
cleanup() {
  local code=$? closing
  trap - EXIT INT TERM
  issue_relations_read_release_room
  issue_relations_read_clear_roles
  for closing in "${keys[@]}"; do
    close_issue "$closing"
  done
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# issue_relations_read_create SECTION TITLE JSON: the agent creates an issue of `project` titled
# TITLE, the members of the JSON object JSON added to the create, forced past the near-copy check;
# sets issue_relations_read_key and adds it to the issues the run closes.
issue_relations_read_create() {
  tree_send POST /api/v1/issues "$(jq -cn --arg p "$project" --arg t "$2" --argjson more "$3" --argjson a "$(tree_actor)" \
    '{project: $p, title: $t, spec: ("The issue \"" + $t + "\" of the relations check."), force: true, actor: $a} + $more')"
  tree_want 201 "$1" "create the issue \"$2\""
  tree_field "$1" "create the issue \"$2\"" .key
  tree_key "$1" "create the issue \"$2\"" "$tree_value"
  issue_relations_read_key="$tree_value"
  keys+=("$tree_value")
}

# issue_relations_read_filed_from SECTION ISSUE WANT: the issue read of ISSUE answers filed_from
# WANT.
issue_relations_read_filed_from() {
  tree_send GET "/api/v1/issues/$2"
  tree_want 200 "$1" "read $2"
  expect "$1" "$2's filed_from names $3" "$(jq -cn --arg f "$3" '$f')" '.filed_from'
}

# issue_relations_read_hold_room SECTION: stands in a live server process of a build that lists
# no issue_room capability, so an issue created meanwhile is born unconverted (fleetServesIssueRoom
# in api/issue_create.go): a copy of the server's own row of server_processes under an instance of
# its own, its capabilities null, as a process of the release before writes them, and a heartbeat
# the driver stamps every 2 s, well inside the 15 s live window (processes.LiveWindow).
issue_relations_read_hold_room() {
  query "$1" "make an instance id" "select gen_random_uuid()"
  hold_instance="$answer"
  psql_run "$1" "stand in a live process that lists no issue_room" -v instance="$hold_instance" <<'SQL'
begin;
create temp table held on commit drop as
  select * from server_processes where heartbeat_at > now() - interval '15 seconds' order by started_at limit 1;
update held set instance = :'instance'::uuid, capabilities = null, started_at = now(), heartbeat_at = now();
insert into server_processes select * from held;
commit;
SQL
  (
    while :; do
      env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -X -q -At \
        -c "update server_processes set heartbeat_at = now() where instance = '$hold_instance'" >/dev/null 2>&1 || true
      sleep 2
    done
  ) &
  hold_pid=$!
  want_value "$1" "a live process lists no issue_room" 1 \
    "select count(*) from server_processes where instance = '$hold_instance' and capabilities is null and heartbeat_at > now() - interval '15 seconds'"
}

# issue_relations_read_release_room: removes the process issue_relations_read_hold_room stood in,
# its heartbeat first; safe to call twice and when none stands. A failure is printed on stderr.
issue_relations_read_release_room() {
  if [[ -n "$hold_pid" ]]; then
    kill "$hold_pid" 2>/dev/null || true
    wait "$hold_pid" 2>/dev/null || true
    hold_pid=""
  fi
  if [[ -n "$hold_instance" ]]; then
    env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -X -q -At \
      -c "delete from server_processes where instance = '$hold_instance'" >/dev/null 2>"$work/release" ||
      printf '%s: could not remove the process row %s: %s\n' "$driver" "$hold_instance" "$(<"$work/release")" >&2
    hold_instance=""
  fi
}

# issue_relations_read_clear_roles: clears the role R7 gave the rows of the documents in
# role_documents; safe to call twice and when none holds one. A failure is printed on stderr.
issue_relations_read_clear_roles() {
  local list
  ((${#role_documents[@]} > 0)) || return 0
  list="$(printf "'%s'," "${role_documents[@]}")"
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -X -q -At \
    -c "update artifacts set role = null where id in (${list%,})" >/dev/null 2>"$work/clear" ||
    printf '%s: could not clear the role of %s: %s\n' "$driver" "${role_documents[*]}" "$(<"$work/clear")" >&2
  role_documents=()
}

# issue_relations_read_reached FILE: the edges of the references read in FILE at the third issue or
# at the message, each as `<kind> <node kind> <node id>`.
issue_relations_read_reached() {
  jq -c --arg t "$third" --arg m "$message_id" --arg mr "$message_ref" \
    '[.edges[] | select((.node.kind == "issue" and (.node.id == $t or .node.ref == ("dispatch://" + $t)))
      or (.node.kind == "message" and (.node.id == $m or .node.ref == $mr))) | "\(.kind) \(.node.kind) \(.node.id)"]' "$1"
}

# issue_relations_read_readers DIR…: prints each reader of the issue read's verification_artifact_id
# or plan_artifact_id under DIR, as file:line:text: a line of a TypeScript or Go file that is no
# test and no comment and names either field in snake case, whatever its shape - a member read
# (`.field`, `?.field`), a key in double or single quotes (a Pick of the type, an index, a Go json
# tag), a destructuring on one line or across lines, renamed or not, a parameter's - or that reads,
# by its Go name (`.VerificationArtifactID`), the Go field a json tag of either name declares, in a
# file of the package that declares it (issue_relations_read_go_fields). It leaves out a member that
# writes a string to the field (a fixture's `plan_artifact_id: ""`) and the results read's own member
# of that name (GET /api/v1/issues/{key}/results): in TypeScript its read off the results
# (`results.verification_artifact_id`), and in Go the field that decodes it, of a struct that also
# declares `checks` (issue_relations_read_results_members). A reader
# whose line or the line above it carries the marker `kept for one release: role-artifact-ids`,
# the id last on its line, is the fallback R8 keeps for one release for a Dispatch of the release
# before, which answers no `queries` (root-deletes.txt lists the id), and is admitted, not printed:
# the rule decisions-gone.sh's kept_comment_id reads a marker by.
issue_relations_read_readers() {
  local hit path rest number from marked written results
  written='^[^:]+:[0-9]+:[[:space:]]*"?(verification_artifact_id|plan_artifact_id)"?[[:space:]]*:[[:space:]]*("[^"]*"|'"'[^']*'"')[[:space:]]*,?[[:space:]]*$'
  results="$(issue_relations_read_results_members "$@")"
  while IFS= read -r hit; do
    path="${hit%%:*}"
    rest="${hit#*:}"
    number="${rest%%:*}"
    [[ $'\n'"$results"$'\n' != *$'\n'"$path:$number"$'\n'* ]] || continue
    from=$((number - 1))
    [[ "$from" -ge 1 ]] || from=1
    marked="$(sed -n "${from},${number}p" "$path" |
      sed -nE 's/.*kept for one release: ([a-z0-9-]+)[[:space:]]*$/\1/p' | tail -n 1)"
    if [[ "$marked" != role-artifact-ids ]]; then
      printf '%s\n' "$hit"
    fi
  done < <(
    {
      grep -rnwE --include='*.ts' --include='*.tsx' --include='*.go' \
        --exclude='*.test.ts' --exclude='*.test.tsx' --exclude='*_test.go' --exclude-dir=__tests__ \
        --exclude-dir=node_modules \
        'verification_artifact_id|plan_artifact_id' "$@" 2>/dev/null || true
      issue_relations_read_go_fields "$@"
    } |
      sort -u |
      grep -vE '^[^:]+:[0-9]+:[[:space:]]*(//|/?\*|#)' |
      grep -vE "$written" |
      grep -vE 'results(\.data)?\??\.verification_artifact_id' || true
  )
}

# issue_relations_read_go_fields DIR…: each read under DIR, as file:line:text, of a Go struct field
# whose json tag names verification_artifact_id or plan_artifact_id, by the field's Go name
# (`.VerificationArtifactID`), in a file of the package that declares the field. Go code reads the
# wire field by that name, which no snake-case search finds; the package scope keeps out another
# package's struct that only shares the name (the daemon's dispatch.Issue, read in its api package).
issue_relations_read_go_fields() {
  local declared path field
  while IFS= read -r declared; do
    path="${declared%%:*}"
    field="$(sed -nE 's/^[^:]+:[0-9]+:[[:space:]]*([A-Z][A-Za-z0-9_]*)[[:space:]].*/\1/p' <<<"$declared")"
    [[ -n "$field" ]] || continue
    grep -HnE --exclude='*_test.go' "\\.$field\\b" "$(dirname "$path")"/*.go 2>/dev/null || true
  done < <(grep -rnE --include='*.go' --exclude='*_test.go' --exclude-dir=node_modules \
    '`json:"(verification_artifact_id|plan_artifact_id)[",]' "$@" 2>/dev/null)
}

# issue_relations_read_results_members DIR…: each Go struct field under DIR, as file:line, that
# decodes the results read's own verification_artifact_id: a field whose json tag names it, in a
# top-level struct that also declares `checks`. That is the shape GET /api/v1/issues/{key}/results
# answers, {issue, verification_artifact_id, checks} (Dispatch's issueCheckResults, which the
# daemon's dispatch.IssueResults decodes), and the issue read answers no `checks`, so no field that
# decodes the issue read is left out. A results decode of another form, such as a struct declared
# inside a function, is no top-level struct, and the search counts it.
issue_relations_read_results_members() {
  local path
  while IFS= read -r path; do
    awk -v path="$path" '
      /^type [A-Za-z0-9_]+ struct [{]/ { inside = 1; checks = 0; count = 0; next }
      inside && /^[}]/ { if (checks) for (i = 1; i <= count; i++) print path ":" fields[i]; inside = 0; next }
      inside && /`json:"checks[",]/ { checks = 1 }
      inside && /`json:"verification_artifact_id[",]/ { fields[++count] = NR }
    ' "$path"
  done < <(grep -rlE --include='*.go' --exclude='*_test.go' --exclude-dir=node_modules \
    '`json:"verification_artifact_id[",]' "$@" 2>/dev/null)
}

# --- R1: the issues, the items and the relations of the create -------------------------------------

issue_relations_read_create R1 "Relations check: the parent $stamp" '{}'
readonly parent="$issue_relations_read_key"
issue_relations_read_create R1 "Relations check: the sibling it waits on $stamp" '{}'
readonly sibling="$issue_relations_read_key"
issue_relations_read_create R1 "Relations check: the issue it repeats $stamp" '{}'
readonly repeated="$issue_relations_read_key"
issue_relations_read_create R1 "Relations check: the third issue, holding the items $stamp" '{}'
readonly third="$issue_relations_read_key"
corpus_comment agent R1 "$third" "The comment the relations check's issue is filed from."
readonly comment_id="$corpus_item"
readonly comment_ref="dispatch://$third/comment/$comment_id"
corpus_message agent R1 "$third" "The message the relations check's second issue is filed from."
readonly message_id="$corpus_item"
readonly message_ref="dispatch://$third/message/$message_id"
pass R1 "created $parent, $sibling, $repeated and $third, which holds the comment $comment_ref and the message $message_ref"

with_vars R1 "read the default assignee of $project" \
  "select coalesce((select default_assignee from projects where key = :'p'), '')" p="$project"
[[ -n "$answer" ]] || fail R1 "read the default assignee of $project" "the project names none"
another_project R1 "$answer"
tree_send POST /api/v1/issues "$(jq -cn --arg p "$other_project" --argjson a "$(tree_actor)" \
  '{project: $p, title: "Relations check: an issue of another project", force: true, actor: $a}')"
tree_want 201 R1 "create an issue of $other_project"
tree_field R1 "create an issue of $other_project" .key
readonly foreign="$tree_value"
keys+=("$foreign")
corpus_comment agent R1 "$foreign" "A comment of another project, which no issue of $project is filed from."
readonly foreign_ref="dispatch://$foreign/comment/$corpus_item"
pass R1 "created $foreign in $other_project, holding the comment $foreign_ref"

cat >"$work/issue-spec.md" <<'SPEC'
The issue whose relations the check reads back in one read.

:::requirement{#r1}
The issue reads its relations back as tuples.
:::
SPEC
tree_send POST /api/v1/issues "$(jq -cn --arg p "$project" --rawfile s "$work/issue-spec.md" --arg parent "$parent" \
  --arg needs "$sibling" --arg d "$repeated" --argjson a "$(tree_actor)" \
  '{project: $p, title: "Relations check: the issue whose relations are read", spec: $s, parent: $parent,
    needs: [$needs], duplicate_of: $d, force: true, actor: $a}')"
tree_want 201 R1 "create the issue under $parent, waiting on $sibling, a duplicate of $repeated"
tree_field R1 "create the issue" .key
# Not readonly: seed-corpus.sh's and lib-tree.sh's writers and reads take a local of that name.
issue="$tree_value"
keys+=("$issue")
pass R1 "created $issue under $parent, waiting on $sibling, its duplicate_of $repeated written by the create"

# --- R2: filed_from takes a conversation item of the project, and nothing else ---------------------

tree_send PATCH "/api/v1/issues/$issue" "$(jq -cn --arg f "$comment_ref" --argjson a "$(tree_actor)" '{filed_from: $f, actor: $a}')"
tree_want 200 R2 "set $issue's filed_from to $comment_ref"
issue_relations_read_filed_from R2 "$issue" "$comment_ref"
query R2 "make a comment id no row holds" \
  "select u::text from gen_random_uuid() u where not exists (select 1 from comments where id = u)"
readonly unheld_id="$answer"
[[ -n "$unheld_id" ]] || fail R2 "make a comment id no row holds" "the store holds the id it made"
refused_values=(
  "$third"
  "$comment_ref#b-b1"
  "$foreign_ref"
  "dispatch://$third/comment/$unheld_id"
  "dispatch://$issue/spec#b-r1"
)
refused_words=(
  "an issue key"
  "the comment's block reference"
  "a comment of another project"
  "a comment reference no row holds"
  "a block of a spec"
)
for index in "${!refused_values[@]}"; do
  value="${refused_values[$index]}"
  tree_send PATCH "/api/v1/issues/$issue" "$(jq -cn --arg f "$value" --argjson a "$(tree_actor)" '{filed_from: $f, actor: $a}')"
  [[ "$status" != 2?? ]] ||
    fail R2 "filed_from refuses ${refused_words[$index]}" \
      "PATCH /api/v1/issues/$issue answered HTTP $status for filed_from $value, want 400 naming filed_from: $(body)"
  tree_want 400 R2 "filed_from refuses ${refused_words[$index]}, $value"
  jq -e '.error | type == "string" and contains("filed_from")' "$work/body" >/dev/null ||
    fail R2 "the refusal of $value names filed_from" "it reads $(body)"
  pass R2 "filed_from refuses ${refused_words[$index]}, $value, with 400 naming filed_from"
  issue_relations_read_filed_from R2 "$issue" "$comment_ref"
done

# --- R3: one read answers the four relations -------------------------------------------------------

# The node each relation's edge names: an issue by its key, the comment by its uuid; each beside
# its canonical reference.
declare -A relation_id=([child_of]="$parent" [needs]="$sibling" [duplicate_of]="$repeated" [filed_from]="$comment_id")
declare -A relation_ref=([child_of]="dispatch://$parent" [needs]="dispatch://$sibling" [duplicate_of]="dispatch://$repeated" [filed_from]="$comment_ref")
declare -A relation_node=([child_of]=issue [needs]=issue [duplicate_of]=issue [filed_from]=comment)
readonly relations=(child_of needs duplicate_of filed_from)
tree_send GET "/api/v1/references?from=$(q "dispatch://$issue")"
tree_want 200 R3 "read the relations of $issue"
cp "$work/body" "$work/references.json"
for kind in "${relations[@]}"; do
  got="$(jq -c --arg k "$kind" '[.edges[] | select(.kind == $k) | {kind: .node.kind, id: .node.id, ref: (.node.ref // null)}]' \
    "$work/references.json")" || fail R3 "read the $kind edges of $issue" "unreadable: $(head -c 600 "$work/references.json")"
  jq -e --arg n "${relation_node[$kind]}" --arg i "${relation_id[$kind]}" --arg r "${relation_ref[$kind]}" \
    'length == 1 and .[0].kind == $n and (.[0].id == $i or .[0].ref == $r)' <<<"$got" >/dev/null ||
    fail R3 "GET /api/v1/references?from=dispatch://$issue answers $kind once, at ${relation_ref[$kind]}" "its $kind edges are $got"
  pass R3 "GET /api/v1/references?from=dispatch://$issue answers $kind once, at ${relation_ref[$kind]}"
done
# Neither read reaches a node through a document row. This one answers each relation out of the
# issue's own node: each edge is the store's current tuple of its kind out of issue/<I>, no mention
# (a mention carries the event that introduced it, source_seq) and no block of a document.
for kind in "${relations[@]}"; do
  tree_node_far R3 "issue/$issue" "$kind"
  [[ "$answer" == "${relation_node[$kind]}/${relation_id[$kind]}" ]] ||
    fail R3 "the $kind edge the read of $issue answers is the store's current $kind tuple out of issue/$issue" \
      "the store's current $kind tuples out of issue/$issue name '$answer'; the read answers ${relation_ref[$kind]}"
  edge="$(jq -c --arg k "$kind" '[.edges[] | select(.kind == $k) | {direction, source_seq, block: (.block // null)}]' \
    "$work/references.json")"
  jq -e 'length == 1 and .[0].direction == "out" and .[0].source_seq == null and .[0].block == null' <<<"$edge" >/dev/null ||
    fail R3 "the $kind edge of $issue goes out of the issue's own node, no mention and no block of a document" "it reads $edge"
  pass R3 "the $kind edge of $issue is the store's current tuple out of issue/$issue at '$answer', no mention and no block of a document"
done
# A document of I that cites the third issue and the message, to neither of which I holds a
# relation: the same read from that document reaches both, and the read of I reaches neither and
# answers its four relations as before.
readonly relation_kinds_json='["child_of","needs","duplicate_of","filed_from"]'
jq -cS --argjson kinds "$relation_kinds_json" \
  '[.edges[] | select(.kind as $k | $kinds | index($k)) | {kind, node: .node.kind, id: .node.id}] | sort' \
  "$work/references.json" >"$work/relations.before"
printf 'A document of %s citing dispatch://%s and %s, to neither of which the issue holds a relation.\n' \
  "$issue" "$third" "$message_ref" >"$work/cited.md"
corpus_upload R3 "$issue" relations-cited.md "$work/cited.md"
readonly cited_ref="dispatch://$issue/artifact/$corpus_slug"
deadline=$((SECONDS + tree_wait_seconds))
while true; do
  tree_send GET "/api/v1/references?from=$(q "$cited_ref")"
  tree_want 200 R3 "read the edges of $cited_ref"
  reached="$(issue_relations_read_reached "$work/body")"
  if jq -e 'map(split(" ")[1]) | unique == ["issue", "message"]' <<<"$reached" >/dev/null; then
    break
  fi
  ((SECONDS < deadline)) ||
    fail R3 "the document $cited_ref reaches $third and the message $message_id it cites" \
      "after ${tree_wait_seconds} s its references read answers $reached of them: $(head -c 600 "$work/body")"
  sleep "$tree_poll_seconds"
done
pass R3 "the document $cited_ref reaches what it cites: $reached"
tree_send GET "/api/v1/references?from=$(q "dispatch://$issue")"
tree_want 200 R3 "read the relations of $issue again"
reached="$(issue_relations_read_reached "$work/body")"
[[ "$reached" == "[]" ]] ||
  fail R3 "the read of $issue reaches no node through its document $cited_ref" "it answers $reached"
jq -cS --argjson kinds "$relation_kinds_json" \
  '[.edges[] | select(.kind as $k | $kinds | index($k)) | {kind, node: .node.kind, id: .node.id}] | sort' \
  "$work/body" >"$work/relations.after"
[[ "$(<"$work/relations.after")" == "$(<"$work/relations.before")" ]] ||
  fail R3 "the read of $issue answers its four relations as before its document cited anything" \
    "before: $(<"$work/relations.before"); after: $(<"$work/relations.after")"
pass R3 "the read of $issue reaches neither $third nor the message its document $cited_ref cites, and answers its four relations as before"

# --- R4: dispatch read --issue prints them under Links: --------------------------------------------

run R4 "read $issue" read --issue "$issue"
awk 'found && /^- / { print; next } found { exit } /^Links:$/ { found = 1 }' "$work/out" >"$work/links"
[[ -s "$work/links" ]] || fail R4 "dispatch read --issue $issue prints a Links: section" "it prints: $(<"$work/out")"
for kind in "${relations[@]}"; do
  target="${relation_id[$kind]}"
  of_kind="$(grep -c -- "^- $kind " "$work/links" || true)"
  at_target="$(grep -cE -- "^- $kind ${relation_node[$kind]} (dispatch://([^ ]*/)?)?$target \\(" "$work/links" || true)"
  [[ "$of_kind" == 1 && "$at_target" == 1 ]] ||
    fail R4 "the Links: section of $issue prints $kind once, at ${relation_ref[$kind]}" \
      "it prints $of_kind $kind lines, $at_target of them at the target: $(<"$work/links")"
  pass R4 "the Links: section of $issue prints $kind once, at ${relation_ref[$kind]}"
done

# --- R5: the CLI's two flags write tuples ------------------------------------------------------------

printf 'A second issue the relations check writes through the CLI.\n' >"$work/duplicate-spec.md"
run R5 "create a duplicate of $issue" issue --project "$project" --title "Relations check: a duplicate of $issue" \
  --duplicate-of "$issue" --spec-file "$work/duplicate-spec.md" --force
[[ "$(<"$work/out")" =~ Created\ ([A-Z][A-Z0-9]*-[0-9]+): ]] ||
  fail R5 "create a duplicate of $issue" "no issue key in: $(<"$work/out")"
readonly duplicate="${BASH_REMATCH[1]}"
keys+=("$duplicate")
pass R5 "dispatch issue --duplicate-of $issue created $duplicate"
run R5 "set $duplicate's filed_from" issue-update --issue "$duplicate" --filed-from "$message_ref"
pass R5 "dispatch issue-update --filed-from $message_ref wrote $duplicate"
tree_node_far R5 "issue/$duplicate" duplicate_of
[[ "$answer" == "issue/$issue" ]] ||
  fail R5 "the store holds $duplicate's duplicate_of tuple at $issue" "its current duplicate_of tuples name '$answer'"
pass R5 "the store holds $duplicate's duplicate_of tuple at $issue"
tree_node_far R5 "issue/$duplicate" filed_from
[[ "$answer" == "message/$message_id" ]] ||
  fail R5 "the store holds $duplicate's filed_from tuple at the message $message_id" "its current filed_from tuples name '$answer'"
pass R5 "the store holds $duplicate's filed_from tuple at the message $message_id"

# --- R6: a dependency written through the issue route is a needs tuple, and issue_links its row ------

tree_send PATCH "/api/v1/issues/$duplicate" "$(jq -cn --arg s "$sibling" --argjson a "$(tree_actor)" '{needs: [$s], actor: $a}')"
tree_want 200 R6 "make $duplicate wait on $sibling"
tree_node_far R6 "issue/$duplicate" needs
readonly tuples_read="$answer"
with_vars R6 "read the issue_links rows of $duplicate" \
  "select coalesce(string_agg(issue_key || ' ' || kind || ' ' || target_key, ',' order by target_key), '')
   from issue_links where issue_key = :'k'" k="$duplicate"
readonly links_read="$answer"
[[ "$tuples_read" == "issue/$sibling" && "$links_read" == "$duplicate blocked_by $sibling" ]] ||
  fail R6 "the dependency $duplicate -> $sibling is a needs tuple, and issue_links holds its row" \
    "issue_links holds '$links_read'; the current needs tuples out of $duplicate name '$tuples_read'; want '$duplicate blocked_by $sibling' beside 'issue/$sibling'"
pass R6 "the dependency $duplicate -> $sibling is the needs tuple 'issue/$sibling', and issue_links holds '$links_read'"

# --- R7: the issue read answers its query nodes ------------------------------------------------------

printf 'How %s is proved.\n\n:::check{#c1 serves="dispatch://%s/spec#b-r1"}\nThe relations read back.\n:::\n' \
  "$issue" "$issue" >"$work/verification.md"
corpus_upload R7 "$issue" verification.md "$work/verification.md"
printf 'How %s is built.\n' "$issue" >"$work/plan.md"
corpus_upload R7 "$issue" plan.md "$work/plan.md"
tree_read agent "$issue"
tree_want 200 R7 "read the tree of $issue"
expect R7 "$issue is converted" true '.converted'
with_vars R7 "read the query nodes of $issue" \
  "select coalesce(json_object_agg(n.attributes->>'query', a.id::text)::text, '{}')
   from artifacts a join graph_nodes n on n.kind = 'artifact' and n.id = a.ref_key and n.supertag = 'query'
   where a.issue_key = :'k'" k="$issue"
queries="$answer"
readonly queries
jq -e '(keys | sort) == ["decisions", "plan", "spec", "verification"]' <<<"$queries" >/dev/null ||
  fail R7 "the store holds a query node for each of $issue's four queries" "it holds $queries"
pass R7 "the store holds a query node for each of $issue's four queries: $queries"
tree_send GET "/api/v1/issues/$issue"
tree_want 200 R7 "read $issue"
expect R7 "the issue read of $issue answers its query nodes in primary_artifact_id, verification_artifact_id and plan_artifact_id" \
  "$(jq -cS '{primary: .spec, verification: .verification, plan: .plan}' <<<"$queries")" \
  '{primary: .primary_artifact_id, verification: .verification_artifact_id, plan: .plan_artifact_id}'
expect R7 "the issue read of $issue names a query node for each of its four queries in queries" \
  "$(jq -cS . <<<"$queries")" '[.queries[] | {key: .query, value: .artifact_id}] | from_entries'
# Neither field reaches its node through a document row: two other documents of I, whose rows the
# driver gives the verification and the plan role (the column a role document of an issue that has
# not converted is found by), answer neither field and no query.
printf 'A document of %s whose row the relations check gives the verification role.\n' "$issue" >"$work/role-verification.md"
corpus_upload R7 "$issue" relations-role-verification.md "$work/role-verification.md"
readonly role_verification="$corpus_doc"
printf 'A document of %s whose row the relations check gives the plan role.\n' "$issue" >"$work/role-plan.md"
corpus_upload R7 "$issue" relations-role-plan.md "$work/role-plan.md"
readonly role_plan="$corpus_doc"
role_documents=("$role_verification" "$role_plan")
with_vars R7 "give the rows of $role_verification and $role_plan the verification and the plan role" \
  "with given as (update artifacts set role = case when id = :'v'::uuid then 'verification' else 'plan' end
     where id in (:'v'::uuid, :'p'::uuid) returning 1)
   select count(*) from given" v="$role_verification" p="$role_plan"
[[ "$answer" == 2 ]] || fail R7 "give two documents of $issue a role in their rows" "the update wrote $answer rows"
want_value R7 "the rows of $issue that hold the verification and the plan role are $role_verification and $role_plan" \
  "$role_verification $role_plan" \
  "select coalesce((select id::text from artifacts where issue_key = '$issue' and role = 'verification'), 'none') || ' ' ||
          coalesce((select id::text from artifacts where issue_key = '$issue' and role = 'plan'), 'none')"
tree_send GET "/api/v1/issues/$issue"
tree_want 200 R7 "read $issue while two documents of it hold the verification and the plan role in their rows"
expect R7 "the issue read of $issue answers its query nodes in verification_artifact_id and plan_artifact_id, not $role_verification and $role_plan, whose rows hold those roles" \
  "$(jq -cS '{verification: .verification, plan: .plan}' <<<"$queries")" \
  '{verification: .verification_artifact_id, plan: .plan_artifact_id}'
expect R7 "the issue read of $issue names its query nodes in queries, not $role_verification and $role_plan" \
  "$(jq -cS . <<<"$queries")" '[.queries[] | {key: .query, value: .artifact_id}] | from_entries'
want_value R7 "clear the role of $role_verification and $role_plan" 2 \
  "with cleared as (update artifacts set role = null where id in ('$role_verification', '$role_plan') returning 1)
   select count(*) from cleared"
role_documents=()

issue_relations_read_hold_room R7
issue_relations_read_create R7 "Relations check: an issue born while a process lists no issue room $stamp" '{}'
readonly unconverted="$issue_relations_read_key"
printf 'How %s is proved.\n' "$unconverted" >"$work/verification.md"
corpus_upload R7 "$unconverted" verification.md "$work/verification.md"
printf 'How %s is built.\n' "$unconverted" >"$work/plan.md"
corpus_upload R7 "$unconverted" plan.md "$work/plan.md"
tree_read agent "$unconverted"
tree_want 200 R7 "read the tree of $unconverted"
expect R7 "$unconverted, born while a process listed no issue room, is not converted" false '.converted'
with_vars R7 "read the role documents of $unconverted" \
  "select json_build_object(
     'verification', (select id::text from artifacts where issue_key = :'k' and role = 'verification'),
     'plan', (select id::text from artifacts where issue_key = :'k' and role = 'plan'),
     'queries', (select count(*) from artifacts a join graph_nodes n on n.kind = 'artifact' and n.id = a.ref_key
                 and n.supertag = 'query' where a.issue_key = :'k' and a.role in ('verification', 'plan')))::text" \
  k="$unconverted"
roles="$answer"
readonly roles
jq -e '.verification != null and .plan != null and .queries == 0' <<<"$roles" >/dev/null ||
  fail R7 "$unconverted holds a verification and a plan role document, neither a query node" "it holds $roles"
tree_send GET "/api/v1/issues/$unconverted"
tree_want 200 R7 "read $unconverted"
expect R7 "the issue read of $unconverted answers its role documents in verification_artifact_id and plan_artifact_id" \
  "$(jq -cS '{verification, plan}' <<<"$roles")" '{verification: .verification_artifact_id, plan: .plan_artifact_id}'
readonly stood_in="$hold_instance"
issue_relations_read_release_room
want_value R7 "the process $stood_in the driver stood in is gone" 0 \
  "select count(*) from server_processes where instance = '$stood_in'"

# --- R8: no page, CLI or daemon reads either field but through a kept fallback ----------------------

mkdir "$work/planted"
readonly planted_from="$repo_root/packages/envoy-client/src/dispatch-commands/issues.ts"
[[ -r "$planted_from" ]] || fail R8 "read the file a reader is planted in" "$planted_from cannot be read"
cp "$planted_from" "$work/planted/issues.ts"
printf '\nexport const plantedReader = (issue: { plan_artifact_id: string }) => issue.plan_artifact_id;\n' >>"$work/planted/issues.ts"
planted="$(issue_relations_read_readers "$work/planted")"
[[ "$planted" == *plantedReader* ]] ||
  fail R8 "the search finds the reader planted in a scratch copy of $planted_from" "it finds '$planted'"
pass R8 "the search finds the reader planted in a scratch copy of $planted_from"
# Every shape of reader the search counts, each planted unmarked in a scratch copy, each tagged
# `planted: <shape>` on its own line: a key in single quotes, an index in single quotes, a renamed
# destructuring, a destructuring across lines, a parameter's destructuring, a Go json tag of a
# struct that declares no `checks`, and a read in Go of the daemon's wire field by its Go name, in
# a scratch copy of the file that declares it. Beside them a struct of the results read's shape,
# which declares `checks`, holds the results read's own member, which the search leaves out.
mkdir "$work/shapes" "$work/shapes-go"
readonly shapes_go_from="$repo_root/packages/daemon/internal/dispatch/wire.go"
[[ -r "$shapes_go_from" ]] || fail R8 "read the file a Go reader is planted in" "$shapes_go_from cannot be read"
cp "$planted_from" "$work/shapes/issues.ts"
cp "$shapes_go_from" "$work/shapes-go/wire.go"
cat >>"$work/shapes/issues.ts" <<'SHAPES'

export type PlantedQuoted = Pick<IssueDetails, 'verification_artifact_id'>; // planted: a key in single quotes
export const plantedIndexed = (issue: Record<string, string>) => issue['plan_artifact_id']; // planted: an index in single quotes
export const plantedRenamed = (issue: IssueDetails) => {
  const { plan_artifact_id: planned } = issue; // planted: a renamed destructuring
  return planned;
};
export const plantedSpread = (issue: IssueDetails) => {
  const {
    verification_artifact_id, // planted: a destructuring across lines
  } = issue;
  return verification_artifact_id;
};
export const plantedParameter = ({ plan_artifact_id }: IssueDetails) => plan_artifact_id; // planted: a parameter's destructuring
SHAPES
printf '\nfunc (r issueResponse) plantedVerification() string { return r.VerificationArtifactID } // planted: a Go read by the Go name\n' >>"$work/shapes-go/wire.go"
cat >>"$work/shapes-go/wire.go" <<'SHAPES_GO'

type plantedIssueRead struct {
	VerificationArtifactID string `json:"verification_artifact_id"` // planted: a Go json tag
}

type plantedResults struct {
	Checks                 []string `json:"checks"`
	VerificationArtifactID string   `json:"verification_artifact_id"` // planted: the results read's own member
}
SHAPES_GO
shapes="$(issue_relations_read_readers "$work/shapes" "$work/shapes-go")"
for shape in "a key in single quotes" "an index in single quotes" "a renamed destructuring" "a destructuring across lines" \
  "a parameter's destructuring" "a Go json tag" "a Go read by the Go name"; do
  [[ "$shapes" == *"planted: $shape"* ]] ||
    fail R8 "the search finds the reader planted as $shape in a scratch copy of $planted_from or $shapes_go_from" "it finds '$shapes'"
done
pass R8 "the search finds a reader planted as each shape it counts: a key or an index in single quotes, a renamed destructuring, one across lines, a parameter's, a Go json tag, and a Go read by the Go name"
[[ "$shapes" != *"planted: the results read's own member"* ]] ||
  fail R8 "the search leaves out the results read's own verification_artifact_id, planted in a struct that declares checks in a scratch copy of $shapes_go_from" "it finds '$shapes'"
pass R8 "the search leaves out the results read's own verification_artifact_id (GET /api/v1/issues/{key}/results), planted in a struct that declares checks"
searched=()
for tree in packages/dispatch/web/src packages/envoy-client/src packages/daemon; do
  [[ -d "$repo_root/$tree" ]] || fail R8 "search $tree" "$repo_root/$tree is no directory"
  searched+=("$repo_root/$tree")
done
readers="$(issue_relations_read_readers "${searched[@]}")"
[[ -z "$readers" ]] ||
  fail R8 "no page, CLI or daemon reads verification_artifact_id or plan_artifact_id of the issue read but through a reader marked kept for one release (role-artifact-ids)" "$readers"
pass R8 "no file of packages/dispatch/web/src, packages/envoy-client/src or packages/daemon reads verification_artifact_id or plan_artifact_id of the issue read but through a reader marked kept for one release (role-artifact-ids)"

pass "$driver" "complete 8 sections"
