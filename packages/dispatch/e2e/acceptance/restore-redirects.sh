#!/usr/bin/env bash
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DATABASE_URL=${LEGION_TEST_PG_DSN%/*}/infra_1150_restore_redirects?sslmode=disable \
         BASELINE_SHA=<the commit of the release this branch lands after> \
         [BASELINE_BINARY=$TMPDIR/base-dispatch] [HEAD_BINARY=$TMPDIR/bin/dispatchd-test] \
         bash e2e/acceptance/restore-redirects.sh
       (run from packages/dispatch; DATABASE_URL names a database on this machine whose name
       begins infra_1150_, which this run drops and creates again. BASELINE_SHA is required and
       has no default; BASELINE_BINARY must be the server built from it and stamped with it.
       The baseline must be older than e8ab7618 (6 December 2026): from that commit on no server
       keeps `decisions` as a gated step, and the seed needs it kept)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
# shellcheck source-path=SCRIPTDIR source=lib-baseline.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-baseline.sh"
# shellcheck source-path=SCRIPTDIR source=seed-decisions.sh
. "$(dirname "${BASH_SOURCE[0]}")/seed-decisions.sh"

require_env DATABASE_URL TMPDIR BASELINE_SHA
require_commands cmp curl git jq psql sed sort tr
# shellcheck disable=SC2031 # the run's own DATABASE_URL: only a server's subshell sets another
database_url="$DATABASE_URL"
if [[ -z "${BASELINE_BINARY:-}" ]]; then
  # shellcheck disable=SC2031 # this shell's own TMPDIR: only a server's subshell sets another
  BASELINE_BINARY="$TMPDIR/base-dispatch"
fi
# shellcheck disable=SC2031 # this shell's own TMPDIR
head_binary="${HEAD_BINARY:-$TMPDIR/bin/dispatchd-test}"
[[ -f "$head_binary" && -x "$head_binary" ]] || {
  printf 'HEAD_BINARY %s is not an executable file: build it with -tags testhooks as the Verification preamble does\n' "$head_binary" >&2
  exit 2
}
readonly head_binary
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
checkout="$(git -C "$script_dir" rev-parse --show-toplevel)" || {
  printf 'cannot find the checkout %s is part of\n' "$script_dir" >&2
  exit 2
}
readonly checkout
base_sha="$(git -C "$checkout" rev-parse --verify --quiet "${BASELINE_SHA}^{commit}")" || {
  printf 'BASELINE_SHA %s names no commit of %s\n' "$BASELINE_SHA" "$checkout" >&2
  exit 2
}
readonly base_sha
head_sha="$(git -C "$checkout" rev-parse --verify --quiet HEAD)" || {
  printf '%s stands on no commit (git rev-parse HEAD)\n' "$checkout" >&2
  exit 2
}
readonly head_sha
readonly project=SEED
readonly -a server_attributes=(state answered_by answered_at selected answer invalid copied_from copied_from_document)

work_dir
head_pid=""
cleanup() {
  local code=$?
  baseline_stop_pid "$head_pid"
  baseline_stop
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir "$work/capture" "$work/home"

send() {
  local -a data=()
  [[ $# -lt 4 ]] || data=(-H 'Content-Type: application/json' --data-binary "$4")
  status="$(curl -sS -X "$2" -o "$work/body" -w '%{http_code}' -H "@$work/auth" "${data[@]}" \
    "$server$3" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
}

field() {
  value="$(jq -er "$3" "$work/body" 2>/dev/null)" || fail "$1" "$2" "no $3 in: $(body)"
}

dispatch_command() {
  local name="$1"
  shift
  command_code=0
  # shellcheck disable=SC2031 # this shell's own PATH: only a server's subshell sets another
  env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work" DATABASE_URL="$database_url" \
    "$head_binary" "$@" >"$work/$name.out" 2>&1 || command_code=$?
}

census() {
  dispatch_command "$2" census --store --verbose
  [[ "$command_code" -le 1 ]] || fail "$1" "run the store census" "exited $command_code: $(<"$work/$2.out")"
  grep -E '^census: (store-only|dangling_citation|collisions|decisions)' "$work/$2.out" | sed 's/^/  /' || true
  local line
  line="$(grep '^census: dangling_citations ' "$work/$2.out" || true)"
  [[ "$line" =~ ^census:\ dangling_citations\ moved=([0-9,]+)\ returning=([0-9,]+)$ ]] ||
    fail "$1" "the counter prints its two sets" "${line:-no dangling_citations line}"
  moved="${BASH_REMATCH[1]//,/}"
  returning="${BASH_REMATCH[2]//,/}"
  awk -v target=" to=$nowhere_node" '
    index($0, "census: dangling_citation ") == 1 && substr($0, length($0) - length(target) + 1) == target { found = 1 }
    END { exit found }
  ' "$work/$2.out" ||
    fail "$1" "the counter counts no citation of $nowhere_address, which resolves to nothing and is in neither set" \
      "$(grep -F " to=$nowhere_node" "$work/$2.out")"
  pass "$1" "the counter counts no citation of $nowhere_address, which resolves to nothing and is in neither set"
}

counted() {
  sed -nE "s/^census: dangling_citation set=$1 from=([^ ]+) to=([^ ]+)\$/\\1 \\2/p" "$work/$2.out" | LC_ALL=C sort
}

same_set() {
  local got="$work/$4.$3"
  counted "$3" "$4" >"$got"
  [[ -s "$5" ]] || fail "$1" "$2" "the capture recorded no citation of the $3 set"
  [[ -s "$got" ]] || fail "$1" "$2" "$3=${!3}: the counter counted none, want $(tr '\n' ';' <"$5")"
  cmp -s "$got" "$5" || fail "$1" "$2" "$3=${!3}: $(tr '\n' ';' <"$got") want $(tr '\n' ';' <"$5")"
}

append_move() {
  query planted "append a moved_to tuple from $1 to $2, asserted=$3" \
    "insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
     values ('block', '$1', 'moved_to', 'block', '$2', now(), '{\"kind\":\"system\",\"id\":\"restore-redirects\"}'::jsonb, 0, null, $3)
     returning seq"
}

wait_settled() {
  local waited=0
  while true; do
    query "$1" "read what the documents owe" \
      "select (select count(*) from doc_settlements_pending) + (select count(*) from document_block_versions where version is null)"
    [[ "$answer" != 0 ]] || return 0
    [[ "$waited" -lt 1200 ]] || fail "$1" "every document settles" "$answer settlements and block indexes still owed after 120 s"
    sleep 0.1
    waited=$((waited + 1))
  done
}

resolve() {
  send agent GET "/api/v1/references?to=$(q "$2")"
  want_status 200 "$1" "resolve $2"
}

attribute_of() {
  if [[ "$1" =~ \ $2=\"([^\"]*)\" ]]; then
    printf '%s="%s"' "$2" "${BASH_REMATCH[1]}"
  elif [[ "$1" =~ \ $2=([^ }]*) ]]; then
    printf '%s=%s' "$2" "${BASH_REMATCH[1]}"
  fi
}

same_text() {
  local section="$1" what="$2" captured="$3" got="$4" old="$5" new="$6" name opening captured_opening want held
  printf '%s: the captured text:\n%s\n%s: the text now:\n%s\n' "$what" "$(<"$captured")" "$what" "$(<"$got")"
  opening="$(head -n 1 "$got")"
  captured_opening="$(head -n 1 "$captured")"
  cp "$captured" "$work/expected.txt"
  for name in "${server_attributes[@]}"; do
    want="$(attribute_of "$captured_opening" "$name")"
    held="$(attribute_of "$opening" "$name")"
    case "$name" in
      selected | answer)
        [[ -z "$held" ]] ||
          fail "$section" "$what" "the attribute $name, which R10 takes out of markdown, is still in the text: $opening"
        if [[ -n "$want" ]]; then
          printf '%s: allowed difference: the attribute %s is absent\n' "$what" "$want"
          sed -i -E "1s/ $name=\"[^\"]*\"//" "$work/expected.txt"
        fi
        ;;
      *)
        [[ "$held" == "$want" ]] ||
          fail "$section" "$what" "the text holds ${held:-no $name} and the captured text ${want:-no $name}: R10 keeps it, written from the same ask node"
        [[ -z "$want" ]] || printf '%s: kept as captured: %s\n' "$what" "$want"
        ;;
    esac
  done
  if [[ "$old" != "$new" ]]; then
    printf '%s: allowed difference: the block took the id %s in place of %s\n' "$what" "$new" "$old"
    sed -i "1s/{#$old /{#$new /; 1s/{#$old}/{#$new}/" "$work/expected.txt"
  fi
  cmp -s "$work/expected.txt" "$got" ||
    fail "$section" "$what" "the text differs beyond those two: want $(<"$work/expected.txt"), got $(<"$got")"
  pass "$section" "$what"
}

moved_to_rows() {
  env -u PGHOSTADDR psql "$database_url" -XAtq -F '|' -c \
    "select to_id, asserted, at, seq from graph_tuples where kind = 'moved_to' and from_kind = 'block' and from_id = '$1' order by seq" \
    >"$work/moved" 2>"$work/psql" || fail moved_to "read the moved_to tuples of $1" "psql: $(<"$work/psql")"
}

declare -A since_seq=() since_at=() until_seq=() until_at=()
mark() {
  query "$1" "read the newest tuple and the database's time, $2 the $3" \
    "select coalesce(max(seq), 0)::text || '|' || now()::text from graph_tuples"
  case "$2" in
    since) since_seq["$3"]="${answer%%|*}" since_at["$3"]="${answer#*|}" ;;
    until) until_seq["$3"]="${answer%%|*}" until_at["$3"]="${answer#*|}" ;;
  esac
}

one_move() {
  local section="$1" from="$2" target="$3" operation by="" to asserted at seq
  shift 3
  moved_to_rows "$from"
  [[ "$(wc -l <"$work/moved")" == 1 ]] ||
    fail "$section" "one moved_to tuple from $from" "$(wc -l <"$work/moved") rows: $(tr '\n' ' ' <"$work/moved")"
  IFS='|' read -r to asserted at seq <"$work/moved"
  [[ "$to" == "$target" && "$asserted" == t ]] ||
    fail "$section" "the moved_to tuple from $from reaches $target, asserting" "$(<"$work/moved")"
  for operation in "$@"; do
    if [[ "$seq" -gt "${since_seq[$operation]}" && "$seq" -le "${until_seq[$operation]}" ]]; then
      by="$operation"
    fi
  done
  [[ -n "$by" ]] ||
    fail "$section" "the moved_to tuple from $from is a row appended while the $* ran" \
      "it is row $seq; $(for operation in "$@"; do printf 'rows %s to %s were appended while the %s ran; ' "$((since_seq[$operation] + 1))" "${until_seq[$operation]}" "$operation"; done)"
  query "$section" "compare the time of the moved_to tuple from $from with the $by's run" \
    "select ('$at'::timestamptz between '${since_at[$by]}'::timestamptz and '${until_at[$by]}'::timestamptz)::text"
  [[ "$answer" == true ]] ||
    fail "$section" "the moved_to tuple from $from states the time of the move, within the $by's run" \
      "it states $at, and the $by ran from ${since_at[$by]} to ${until_at[$by]}"
  pass "$section" "one moved_to tuple from $from to $target, row $seq, appended while the $by ran, at $at, between ${since_at[$by]} and ${until_at[$by]}, and no second row"
}

moved_to_naming() {
  query moved_to "read the moved_to tuples naming $1" \
    "select count(*) from graph_tuples where kind = 'moved_to' and ((from_kind = 'block' and from_id = '$1') or (to_kind = 'block' and to_id = '$1'))"
}

seed_reset_database "$database_url"
DISPATCH_TOKEN=e2e-token
BASELINE_EXTRA_ENV=$'DISPATCH_TEST_HOOKS=1\nDISPATCH_TEST_HOLD_DECISIONS_STEP=1'
baseline_start
unset DISPATCH_TOKEN DATABASE_URL BASELINE_EXTRA_ENV
printf 'Authorization: Bearer %s\n' "$baseline_token" >"$work/auth"
server="$baseline_url"
send agent GET /healthz
want_status 200 capture "read the base release's /healthz"
base_commit="$(jq -r '.commit // ""' "$work/body")"
readonly base_commit
[[ "$base_commit" == "$base_sha" ]] ||
  fail capture "the base release is stamped with the commit BASELINE_SHA names" \
    "it serves '$base_commit', and BASELINE_SHA $BASELINE_SHA is $base_sha"
pass capture "the base release serves $base_commit, the commit BASELINE_SHA names"
seed_decisions

readonly issue_a="${seed_ids[issue_a]}" issue_b="${seed_ids[issue_b]}" issue_c="${seed_ids[issue_c]}"
readonly notes_a="${seed_ids[notes_a]}"
readonly moved_address="dispatch://$issue_a/artifact/decisions-md#b-q-doc-plain"
readonly moved_node="$issue_a/decisions-md#q-doc-plain"
readonly returning_address="dispatch://$issue_a/spec#b-q-left-format"
readonly returning_node="$issue_a/spec#q-left-format"
readonly collide_address="dispatch://$issue_a/artifact/decisions-md#b-q-doc-collide"
readonly collide_node="$issue_a/decisions-md#q-doc-collide"
readonly nowhere_address="dispatch://$issue_a/spec#b-r-never-written"
readonly nowhere_node="$issue_a/spec#r-never-written"

send agent POST "/api/v1/issues/$issue_c/comments" \
  "$(jq -cn --arg b "Issue C reads the answer of $moved_address." --argjson a "$(seed_actor)" '{body: $b, actor: $a}')"
want_status 201 capture "a comment on $issue_c cites $moved_address through the base release"
field capture "the comment's id" '.id'
readonly comment_c="$value"
send agent POST "/api/v1/issues/$issue_a/comments" \
  "$(jq -cn --arg b "The line that names a moved block is settled in $collide_address." --argjson a "$(seed_actor)" '{body: $b, actor: $a}')"
want_status 201 capture "a comment on $issue_a cites $collide_address through the base release"
send agent POST "/api/v1/issues/$issue_a/comments" \
  "$(jq -cn --arg b "No block was ever written at $nowhere_address." --argjson a "$(seed_actor)" '{body: $b, actor: $a}')"
want_status 201 capture "a comment on $issue_a cites $nowhere_address through the base release"
field capture "the comment's id" '.id'
readonly comment_nowhere="$value"
seed_wait_settled "the comments on $issue_c and $issue_a settle"

printf '%s\n' "comment:${seed_ids[comment_decisions_block]} $moved_node" "artifact:$notes_a $moved_node" \
  "comment:$comment_c $moved_node" | LC_ALL=C sort >"$work/capture/moved-set"
printf '%s\n' "comment:${seed_ids[comment_old_spec_address]} $returning_node" >"$work/capture/returning-set"
printf 'captured citations of the moved set:\n%s\ncaptured citations of the returning set:\n%s\n' \
  "$(<"$work/capture/moved-set")" "$(<"$work/capture/returning-set")"

resolve capture "$moved_address"
expect capture "the references read answers the block in the decisions document" "\"$moved_node\"" '.node.id'
expect capture "the references read lists its three citations" 3 '[.edges[] | select(.kind == "mentions")] | length'
jq -j '.node.text' "$work/body" >"$work/capture/text"
send agent GET "/api/v1/block-links?from=$(q "dispatch://$issue_a/artifact/notes-md")&to=$(q "dispatch://$issue_a/artifact/decisions-md")"
want_status 200 capture "read the block links from notes.md to decisions.md"
expect capture "the block-links leg answers the citing block of notes.md and the cited block" "[\"$moved_node\"]" \
  "[.links[] | select(.from.id | startswith(\"$issue_a/notes-md#\")) | .to.id]"
send agent GET "/api/v1/issues/$issue_c/references"
want_status 200 capture "read the closure of $issue_c"
readonly closure_filter='[.members[] | select(.depth == 1) | {ref_key: .artifact.ref_key, via: "\(.via.kind):\(.via.id)"}]'
expect capture "the closure of $issue_c answers the decisions document as the member the citation reaches" \
  "[{\"ref_key\":\"$issue_a/decisions-md\",\"via\":\"comment:$comment_c\"}]" "$closure_filter"
send agent GET "/api/v1/references?to=$(q "$returning_address")"
want_status 404 capture "the old spec address of the main shape answers 404 before the restore"
resolve capture "$collide_address"
expect capture "the references read answers the colliding ask's block in the decisions document" "\"$collide_node\"" '.node.id'
expect capture "the references read lists the one comment citing it" 1 '[.edges[] | select(.kind == "mentions")] | length'
jq -j '.node.text' "$work/body" >"$work/capture/collide-text"
send agent GET "/api/v1/references?to=$(q "$nowhere_address")"
want_status 404 capture "$nowhere_address, which no document holds, answers 404"

: >"$work/capture/sections"
for issue in "$issue_a" "$issue_b"; do
  send agent GET "/api/v1/issues/$issue/decisions"
  want_status 200 capture "read the Decisions of $issue through the base release"
  jq -r --arg i "$issue" '.decisions[] | "\($i) \(.block_id) \(.heading)"' "$work/body" >>"$work/capture/sections"
done
printf 'captured sections:\n%s\n' "$(<"$work/capture/sections")"
[[ "$(wc -l <"$work/capture/sections")" == 8 ]] ||
  fail capture "the two decisions documents hold eight sections" "$(wc -l <"$work/capture/sections") read"
baseline_stop_server

baseline_boot head "$head_binary" "$baseline_database_url"
head_pid="$baseline_boot_pid"
server="$baseline_boot_url"
send agent GET /healthz
want_status 200 head "read this head's /healthz"
head_commit="$(jq -r '.commit // ""' "$work/body")"
[[ "$head_commit" == "$head_sha" && "$head_commit" != "$base_commit" ]] ||
  fail head "this head is stamped with the commit this checkout stands on, not the base's" \
    "it serves '$head_commit', $checkout stands on '$head_sha', the base serves '$base_commit'"
pass head "this head serves $head_commit, the commit this checkout stands on, over the base release's database, the decisions step held"

dispatch_command backfill backfill-graph-store
[[ "$command_code" == 0 ]] || fail before "envoy-dispatch backfill-graph-store" "exited $command_code: $(<"$work/backfill.out")"
pass before "envoy-dispatch backfill-graph-store stated the rows the release before wrote"

census before census-before
grep -q '^census: store-only kind=moved_to tuples=0 unresolved=0 ' "$work/census-before.out" ||
  fail before "the moved_to kind answers, with no tuple yet" "$(grep 'kind=moved_to' "$work/census-before.out" || echo 'no line')"
for block in q-doc-collide q-left-store; do
  grep -q "^census: collisions issue=$issue_a block=$block\$" "$work/census-before.out" ||
    fail before "the collision census lists $issue_a's $block" "no such line"
done
pass before "the tuple kind answers and the collision census lists both colliding ids"
[[ "$moved" == 0 ]] || fail before "the first set reads zero before the first restore" "moved=$moved"
same_set before "the second set reads the captured citations of the old spec addresses" \
  returning census-before "$work/capture/returning-set"
pass before "the counter reads moved=0 and returning=$returning, the captured citation of $returning_address"
query before "read the stored citation of $nowhere_address" \
  "select (select count(*) from refs where from_kind = 'comment' and from_id::text = '$comment_nowhere' and to_kind = 'block' and to_id = '$nowhere_node')
     + (select count(*) from comment_block_refs where comment_id::text = '$comment_nowhere' and to_kind = 'block' and to_id = '$nowhere_node')"
[[ "$answer" -gt 0 ]] ||
  fail before "the comment $comment_nowhere's citation of $nowhere_address stands where the counter reads citations" "refs and comment_block_refs hold none"
send agent GET "/api/v1/references?to=$(q "$nowhere_address")"
want_status 404 before "$nowhere_address answers 404"
expect before "$nowhere_address answers NOT_FOUND" '"NOT_FOUND"' '.code'
pass before "the comment $comment_nowhere cites $nowhere_address, which resolves to nothing, as the store holds it ($answer rows), and the counter counts it in neither set"
resolve before "$moved_address"
expect before "the references read answers the block in the decisions document" "\"$moved_node\"" '.node.id'
send agent GET "/api/v1/block-links?from=$(q "dispatch://$issue_a/artifact/notes-md")&to=$(q "dispatch://$issue_a/artifact/decisions-md")"
want_status 200 before "read the block links from notes.md to decisions.md"
expect before "the block-links leg answers the cited block" "[\"$moved_node\"]" \
  "[.links[] | select(.from.id | startswith(\"$issue_a/notes-md#\")) | .to.id]"
send agent GET "/api/v1/issues/$issue_c/references"
want_status 200 before "read the closure of $issue_c"
expect before "the closure answers the decisions document" \
  "[{\"ref_key\":\"$issue_a/decisions-md\",\"via\":\"comment:$comment_c\"}]" "$closure_filter"
send agent GET "/api/v1/references?to=$(q "$returning_address")"
want_status 404 before "$returning_address answers 404 before the restore"
expect before "$returning_address answers NOT_FOUND" '"NOT_FOUND"' '.code'
pass before "the three resolvers answer, and $returning_address answers 404 NOT_FOUND, before one ask moves"

readonly restore_writes="select (select count(*) from graph_tuples where kind = 'moved_to')
  || ' ' || (select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.project_key = '$project')
  || ' ' || (select md5(coalesce(string_agg(k.id::text || ':' || coalesce(k.block_artifact_id::text, '') || ':' || coalesce(k.block_id, ''), ',' order by k.id), ''))
             from asks k join issues i on i.key = k.issue_key where i.project_key = '$project')"
query before "read what the restore writes, before its dry run" "$restore_writes"
writes_before="$answer"
dispatch_command dry restore-answered-asks --project "$project" --dry-run
grep '^restore-answered-asks: ' "$work/dry.out" | sed 's/^/  /' || true
[[ "$command_code" == 0 ]] || fail before "the restore's dry run" "exited $command_code: $(<"$work/dry.out")"
grep -q "^restore-answered-asks: issue=$issue_a restored=4 moved=2 new_ids=2 .* dry_run=true\$" "$work/dry.out" ||
  fail before "the dry run lists the second shape's two asks of $issue_a as about to move" "$(grep "issue=$issue_a " "$work/dry.out" || echo 'no line')"
query before "read what the restore writes, after its dry run" "$restore_writes"
[[ "${answer%% *}" == 0 ]] || fail before "the dry run writes no moved_to tuple" "the store holds ${answer%% *}"
[[ "$answer" == "$writes_before" ]] ||
  fail before "the dry run writes no version of a document of $project and no asks row's block" \
    "moved_to tuples, versions and the asks rows' blocks read '$writes_before' before it and '$answer' after"
pass before "the dry run lists the second shape's two asks as about to move, and wrote no moved_to tuple, no version and no asks row's block"

mark restore since restore
dispatch_command restore restore-answered-asks --project "$project"
mark restore until restore
grep '^restore-answered-asks: ' "$work/restore.out" | sed 's/^/  /' || true
[[ "$command_code" == 0 ]] || fail restore "envoy-dispatch restore-answered-asks --project $project" "exited $command_code: $(<"$work/restore.out")"
pass restore "envoy-dispatch restore-answered-asks --project $project ran from ${since_at[restore]} to ${until_at[restore]}, the newest graph_tuples row going from ${since_seq[restore]} to ${until_seq[restore]}"
wait_settled restore

query restore "read the new block of the colliding ask" "select block_id from asks where id = '${seed_ids[ask_doc_collide]}'"
readonly collide_id="$answer"
[[ "$collide_id" != q-doc-collide ]] || fail restore "the colliding ask takes a new block id" "it kept q-doc-collide"
readonly restored_node="$issue_a/spec#q-doc-plain"

resolve after "$moved_address"
expect after "the references read reaches the same ask at its new address" "\"$restored_node\"" '.node.id'
jq -j '.node.text' "$work/body" >"$work/text.got"
same_text after "the references read answers the captured text" "$work/capture/text" "$work/text.got" q-doc-plain q-doc-plain
send agent GET "/api/v1/block-links?from=$(q "dispatch://$issue_a/artifact/notes-md")&to=$(q "dispatch://$issue_a/spec")"
want_status 200 after "read the block links from notes.md to the spec"
expect after "the block-links leg answers the citing block of notes.md and the restored ask's block" "[\"$restored_node\"]" \
  "[.links[] | select(.from.id | startswith(\"$issue_a/notes-md#\")) | .to.id]"
field after "the reference of the block the block-links leg answers" '.links[0].to.ref'
resolve after "$value"
jq -j '.node.text' "$work/body" >"$work/text.got"
same_text after "the block the block-links leg answers holds the captured text" "$work/capture/text" "$work/text.got" q-doc-plain q-doc-plain
send agent GET "/api/v1/issues/$issue_c/references"
want_status 200 after "read the closure of $issue_c"
expect after "the closure answers the spec as the member the citation reaches" \
  "[{\"ref_key\":\"$issue_a/spec\",\"via\":\"comment:$comment_c\"}]" "$closure_filter"
resolve after "$collide_address"
expect after "the references read reaches the colliding ask at its new block id" "\"$issue_a/spec#$collide_id\"" '.node.id'
jq -j '.node.text' "$work/body" >"$work/text.got"
same_text after "the references read of $collide_address answers the captured text under the new block id $collide_id" \
  "$work/capture/collide-text" "$work/text.got" q-doc-collide "$collide_id"

one_move moved_to "$moved_node" "$restored_node" restore
one_move moved_to "$collide_node" "$issue_a/spec#$collide_id" restore
for block in q-left-format q-left-store; do
  moved_to_naming "$issue_a/spec#$block"
  [[ "$answer" == 0 ]] || fail moved_to "no moved_to tuple names $issue_a/spec#$block, an ask of the main shape" "$answer do"
done
pass moved_to "no moved_to tuple names an ask of the main shape"
resolve after "$returning_address"
expect after "$returning_address answers the restored ask block" "\"$returning_node\"" '.node.id'
expect after "$returning_address answers an ask block" '"ask"' '.node.text | capture("^:::(?<t>[a-z]+)").t'
pass after "$returning_address answers the restored ask block after the restore"

census after census-after
[[ "$moved" == 0 ]] ||
  fail after "the first set reads zero after the last restore" "moved=$moved: $(counted moved census-after | tr '\n' ';') old address $moved_address"
[[ "$returning" == 0 ]] ||
  fail after "the second set reads zero after the restore" "returning=$returning: $(counted returning census-after | tr '\n' ';')"
pass after "the counter reads moved=0 and returning=0 after the restore, over the $(wc -l <"$work/capture/moved-set") captured citations of the moved address and the $(wc -l <"$work/capture/returning-set") of the old spec address"

printf 'planted: this run retracts the moved_to tuple from %s to %s for one census, then puts it back\n' \
  "$moved_node" "$restored_node"
append_move "$moved_node" "$restored_node" false
printf 'planted: the moved_to tuple from %s is retracted (row %s)\n' "$moved_node" "$answer"
census planted census-planted
same_set planted "the first set reads the captured citations of $moved_address with its move retracted" \
  moved census-planted "$work/capture/moved-set"
pass planted "the first set reads moved=$moved, the $(wc -l <"$work/capture/moved-set") captured citations of $moved_address, with its moved_to tuple retracted"
append_move "$moved_node" "$restored_node" true
printf 'planted: the moved_to tuple from %s is asserted again (row %s): the planted state is put back\n' \
  "$moved_node" "$answer"
census planted census-put-back
[[ "$moved" == 0 ]] ||
  fail planted "the first set reads zero once the move is asserted again" "moved=$moved: $(counted moved census-put-back | tr '\n' ';')"
pass planted "the first set reads zero again once the moved_to tuple from $moved_node is asserted again"

mark convert since convert
dispatch_command convert convert-decisions --project "$project"
mark convert until convert
grep '^convert-decisions: ' "$work/convert.out" | sed 's/^/  /' || true
[[ "$command_code" == 0 ]] || fail convert "envoy-dispatch convert-decisions --project $project" "exited $command_code: $(<"$work/convert.out")"
pass convert "envoy-dispatch convert-decisions --project $project ran from ${since_at[convert]} to ${until_at[convert]}, the newest graph_tuples row going from ${since_seq[convert]} to ${until_seq[convert]}"
wait_settled convert

resolve convert "dispatch://$issue_a/artifact/decisions-md"
expect convert "dispatch://$issue_a/artifact/decisions-md resolves to the issue, whose Decisions read answers it" \
  "{\"id\":\"$issue_a\",\"kind\":\"issue\"}" '.node | {kind, id}'

query convert "read the block ids of the asks" "select string_agg(id::text || '=' || block_id, ' ') from asks where issue_key in ('$issue_a', '$issue_b')"
declare -A block_of=()
for pair in $answer; do
  block_of["${pair%%=*}"]="${pair#*=}"
done
declare -A target_of=(
  ["Readings come from the seeded database"]="$issue_a/spec#${block_of[${seed_ids[ask_left_store]}]}"
  ["How a reading is written: dispatch://$issue_a/ask/${seed_ids[ask_left_format]}"]="$issue_a/spec#${block_of[${seed_ids[ask_left_format]}]}"
  ["Which reader reads the corpus first"]="$issue_a/spec#${block_of[${seed_ids[ask_doc_plain]}]}"
  ["Which line names a moved block"]="$issue_a/spec#${block_of[${seed_ids[ask_doc_collide]}]}"
  ["The release before this one writes the corpus"]="$issue_b/spec#${block_of[${seed_ids[ask_b_left]}]}"
)
while read -r issue heading_id heading; do
  target="${target_of[$heading]:-$issue/spec#$heading_id}"
  resolve convert "dispatch://$issue/artifact/decisions-md#b-$heading_id"
  expect convert "the section \"$heading\" resolves to the node it became" "\"$target\"" '.node.id'
  one_move convert "$issue/decisions-md#$heading_id" "$target" restore convert
done <"$work/capture/sections"
pass convert "a citation of every section of both decisions documents resolves through one moved_to tuple"
census convert census-convert
[[ "$moved" == 0 && "$returning" == 0 ]] ||
  fail convert "the counter reads zero in both sets after the conversion" "moved=$moved returning=$returning"
pass convert "the counter reads zero in both sets after the conversion"
send agent GET "/api/v1/references?to=$(q "$nowhere_address")"
want_status 404 convert "$nowhere_address still answers 404 after the conversion"
expect convert "$nowhere_address still answers NOT_FOUND, uncounted by every census of this run" '"NOT_FOUND"' '.code'

rewrites() {
  local statement table set
  statement="$(tr '\n\t' '  ' <<<"$1" | tr -s ' ' | sed -E 's/^ //')"
  statement="${statement,,}"
  if [[ "$statement" =~ ^create\ table\ (if\ not\ exists\ )?(public\.)?\"?block_moves\"?([^a-z0-9_]|$) ]]; then
    printf 'creates the table block_moves'
    return 0
  fi
  [[ "$statement" =~ ^update\ (only\ )?(public\.)?\"?([a-z_]+)\"?(\ (as\ )?[a-z_]+)?\ set\ (.*)$ ]] || return 0
  table="${BASH_REMATCH[3]}"
  set="${BASH_REMATCH[6]}"
  set="${set%% where *}"
  set="${set%% from *}"
  set="${set%% returning *}"
  set=" ${set//,/ , }"
  case "$table" in
    comments | messages) [[ ! "$set" =~ [\ .\"]body\"?\ ?= ]] || printf 'sets %s.body' "$table" ;;
    block_refs) [[ ! "$set" =~ [\ .\"]to_id\"?\ ?= ]] || printf 'sets block_refs.to_id' ;;
    asks)
      if [[ "$set" =~ [\ .\"]block_id\"?\ ?= ]]; then
        printf 'sets asks.block_id'
      elif [[ "$set" =~ [\ .\"]block_artifact_id\"?\ ?= ]]; then
        printf 'sets asks.block_artifact_id'
      fi
      ;;
  esac
}

statements() {
  sed -E 's/--.*$//' "$1" | tr '\n' ' ' | tr ';' '\0'
}

planted=(
  "create table block_moves (id bigserial primary key, from_id text, to_id text)"
  "CREATE TABLE IF NOT EXISTS public.block_moves (id int)"
  "update comments set body = replace(body, 'decisions-md', 'spec') where issue_key = 'A'"
  "update messages m set edited_at = now(), body = '' where m.id = 1"
  "update block_refs set to_id = 'A/spec#x' where to_id = 'A/decisions-md#x'"
  "update asks set block_id = 'x' where id = '00000000-0000-0000-0000-000000000000'"
  "UPDATE asks SET node_kind = 'ask', block_artifact_id = null"
)
for statement in "${planted[@]}"; do
  found="$(rewrites "$statement")"
  [[ -n "$found" ]] || fail migrations "the matcher flags the planted statement: $statement" "it does not"
  printf 'control: the matcher flags the planted statement (%s): %s\n' "$found" "$statement"
done
readonly marking_like="update asks set node_kind = \$2, node_address = id::text where id = any(\$1::uuid[]) and node_kind is null"
[[ -z "$(rewrites "$marking_like")" ]] || fail migrations "the matcher passes a statement that sets only node_kind and node_address" "it flags it"
pass migrations "the matcher flags each of the ${#planted[@]} planted statements and passes one that marks asks rows"

readonly migrations_dir=packages/envoy/internal/dispatch/store/migrations
git -C "$checkout" ls-tree -r --name-only "$base_sha" -- "$migrations_dir" | sed 's#.*/##' | LC_ALL=C sort >"$work/base-migrations" ||
  fail migrations "list the migrations of $base_sha" "git ls-tree failed"
find "$checkout/$migrations_dir" -maxdepth 1 -name '*.sql' -printf '%f\n' | LC_ALL=C sort >"$work/head-migrations"
mapfile -t added < <(LC_ALL=C comm -13 "$work/base-migrations" "$work/head-migrations")
[[ "${#added[@]}" -gt 0 ]] || fail migrations "this branch adds migrations over $base_sha" "it adds none"
findings=0
read_statements=0
for migration in "${added[@]}"; do
  while IFS= read -r -d '' statement; do
    [[ "$statement" =~ [^[:space:]] ]] || continue
    read_statements=$((read_statements + 1))
    found="$(rewrites "$statement")"
    if [[ -n "$found" ]]; then
      printf 'finding: %s %s: %s\n' "$migration" "$found" "$statement"
      findings=$((findings + 1))
    fi
  done < <(statements "$checkout/$migrations_dir/$migration")
  printf 'read migration %s\n' "$migration"
done
[[ "$findings" == 0 ]] ||
  fail migrations "no migration of this branch creates block_moves or rewrites a citation's address" "$findings findings, each printed above"
pass migrations "the ${#added[@]} migrations this branch adds over $base_sha ($read_statements statements) create no block_moves table and set no comment or message body, block_refs.to_id, asks.block_id or asks.block_artifact_id"

mapfile -t backfill_go < <(find "$checkout/packages/envoy/internal/dispatch/graphcensus" -maxdepth 1 -name 'backfill*.go' ! -name '*_test.go' | sort)
[[ "${#backfill_go[@]}" -gt 0 ]] || fail backfill "find the backfill's files in graphcensus" "no graphcensus/backfill*.go"
mapfile -t marking < <(awk '
  /`/ { n = split($0, parts, "`"); for (i = 1; i <= n; i++) { if (i > 1) inside = !inside; if (inside) text = text " " parts[i]; if (i > 1 && !inside && text != "") { print text; text = "" } } next }
  inside { text = text " " $0 }
' "${backfill_go[@]}" | grep -i 'update asks ' || true)
[[ "${#marking[@]}" -gt 0 ]] || fail backfill "find the statement that marks asks rows in graphcensus/backfill*.go" "no update of asks read in ${backfill_go[*]##*/}"
for statement in "${marking[@]}"; do
  found="$(rewrites "$statement")"
  printf 'the backfill marks asks rows with: %s\n' "$(tr -s ' ' <<<"$statement")"
  [[ -z "$found" ]] || fail backfill "the backfill that marks asks rows sets no citation's address" "it $found"
  [[ "${statement,,}" =~ set\ node_kind ]] || fail backfill "the statement sets asks.node_kind" "$statement"
done
pass backfill "the backfill that marks asks rows with asks.node_kind and asks.node_address sets nothing else a citation reads"
