#!/usr/bin/env bash

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DATABASE_URL=postgres://user@127.0.0.1:5433/db DISPATCH_URL=http://127.0.0.1:8777 \
         DISPATCH_TOKEN=e2e-token PROJECT=CORE PRODUCTION_PROJECT=<gcp-project> \
         PRODUCTION_DATABASE_ID=<gcp-project>:<instance> graph-sizing.sh
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN; the built
       `envoy-dispatch` must be on PATH, and DATABASE_URL must name the database that server
       serves, on this machine. PRODUCTION_PROJECT is the Google Cloud project whose Cloud
       Monitoring holds production's disk use, and PRODUCTION_DATABASE_ID the Cloud SQL instance
       it reads; PRODUCTION_WINDOW_DAYS, at least 14, is the window that reading covers, 21 unset.)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL PROJECT DATABASE_URL PRODUCTION_PROJECT PRODUCTION_DATABASE_ID
require_commands awk curl envoy-dispatch jq psql
read_bearer

readonly production_days="${PRODUCTION_WINDOW_DAYS:-21}"
if [[ ! "$production_days" =~ ^[0-9]+$ ]] || [[ "$production_days" -lt 14 ]]; then
  printf 'PRODUCTION_WINDOW_DAYS is %s; it must be a whole number of days, at least 14\n' \
    "$production_days" >&2
  usage
  exit 2
fi

# shellcheck disable=SC2031 # the DISPATCH_URL lib.sh's `cli` exports is its own subshell's; this one is the caller's
readonly base="${DISPATCH_URL%/}"
base_host="${base#*://}"
readonly origin="${base%%://*}://${base_host%%/*}"
readonly login="${DEV_SIGNIN_LOGIN:-alice}"
# shellcheck disable=SC2153 # PROJECT is the caller's input, checked by name above
readonly project="$PROJECT"
# shellcheck disable=SC2153 # DATABASE_URL is the caller's input, checked by name above
readonly database_url="$DATABASE_URL"
script_dir="$(cd -- "$(dirname -- "$0")" && pwd)"
readonly script_dir
readonly defer_source="$script_dir/../../../envoy/internal/dispatch/docs/reference_excerpts.go"
readonly loop_source="$script_dir/../../../envoy/internal/dispatch/docs/block_index.go"
readonly lease_source="$script_dir/../../../envoy/internal/dispatch/store/advisorystore/statements.go"
# shellcheck disable=SC2153 # PRODUCTION_PROJECT is the caller's input, checked by name above
readonly production_project="$PRODUCTION_PROJECT"
readonly production_metric=cloudsql.googleapis.com/database/disk/bytes_used
# shellcheck disable=SC2153 # PRODUCTION_DATABASE_ID is the caller's input, checked by name above
readonly production_database_id="$PRODUCTION_DATABASE_ID"
readonly production_pages=20
readonly metadata_token_url="http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token"
readonly drain_documents=8
readonly lease_seconds=1800
readonly lease_polls=1500
readonly drain_wait=600
# shellcheck disable=SC2016 # $1, $2 and $3 are awk's fields, not this shell's arguments
readonly production_slope_program='
BEGIN { n = 0 }
{ at[n] = $1; iso[n] = $2; bytes[n] = $3 + 0; n++ }
function slope(from, to,   i, count, sx, sy, sxx, sxy, x) {
  count = to - from + 1
  for (i = from; i <= to; i++) {
    x = (at[i] - at[from]) / 86400
    sx += x; sy += bytes[i]; sxx += x * x; sxy += x * bytes[i]
  }
  if (count * sxx - sx * sx == 0) return 0
  return (count * sxy - sx * sy) / (count * sxx - sx * sx)
}
function gib(b) { return sprintf("%.2f GiB", b / 1073741824) }
END {
  if (n < 2) { print "a slope needs two points and this series holds " n; exit 1 }
  for (i = 0; i < n - 1; i++) { change[i] = bytes[i + 1] - bytes[i]; sorted[i] = change[i] }
  for (i = 1; i < n - 1; i++) {
    hold = sorted[i]
    for (j = i - 1; j >= 0 && sorted[j] > hold; j--) sorted[j + 1] = sorted[j]
    sorted[j + 1] = hold
  }
  half = int((n - 1) / 2)
  median = ((n - 1) % 2 == 1) ? sorted[half] : (sorted[half - 1] + sorted[half]) / 2
  best_from = 0; best_to = -1; run = -1
  for (i = 0; i < n - 1; i++) {
    if (change[i] <= median) {
      if (run < 0) run = i
      if (i - run >= best_to - best_from) { best_from = run; best_to = i }
    } else run = -1
  }
  printf "window_slope=%.0f\n", slope(0, n - 1)
  printf "window_slope_text=%s\n", gib(slope(0, n - 1))
  printf "used_slope=%.0f\n", slope(best_from, best_to + 1)
  printf "used_slope_text=%s\n", gib(slope(best_from, best_to + 1))
  printf "used_from=%s\n", substr(iso[best_from], 1, 10)
  printf "used_to=%s\n", substr(iso[best_to + 1], 1, 10)
  printf "used_points=%d\n", best_to + 2 - best_from
  printf "median_change=%.0f\n", median
  left = ""; count = 0; open = 0
  for (i = 0; i < n - 1; i++) {
    if (i >= best_from && i <= best_to) continue
    count++
    if (open == 0) { open = 1; from = i; total = 0 }
    total += change[i]
    if (i == n - 2 || (i + 1 >= best_from && i + 1 <= best_to)) {
      left = left (left == "" ? "" : ", ") substr(iso[from], 1, 10) ".." substr(iso[i + 1], 1, 10) \
        " +" gib(total) " over " (i + 1 - from) " day(s)"
      open = 0
    }
  }
  printf "excluded_days=%d\n", count
  printf "excluded=%s\n", (count == 0 ? "nothing" : left)
}
'
session="graph-sizing-$(date +%s)-$$"
readonly session

umask 077
google="$(mktemp -d -p /dev/shm)"
readonly google
work="$(mktemp -d)"
readonly work
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

key=""
lease_pid=""
cleanup() {
  local code=$?
  release_block_index
  if [[ -n "$key" ]]; then
    send PATCH "/api/v2/issues/$key" \
      "$(jq -cn --arg s "$session" '{status: "done", actor: {kind: "session", id: $s}}')"
    [[ "$status" == 200 ]] ||
      printf 'graph-sizing.sh: could not close %s: HTTP %s\n' "$key" "$status" >&2
    remove_corpus
  fi
  rm -rf "$work" "$google"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

send() {
  local -a data=()
  [[ $# -lt 3 ]] || data=(-H 'Content-Type: application/json' --data-binary "$3")
  status="$(curl -sS -X "$1" -o "$work/body" -w '%{http_code}' -H "@$work/auth" "${data[@]}" \
    "$base$2" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
}

remove_corpus() {
  local counted removed
  counted="$(env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -Atq -v ON_ERROR_STOP=1 2>"$work/psql" <<SQL
select (select count(*) from artifacts where issue_key = '$key'),
       (select count(*) from document_blocks b join artifacts a on a.id = b.artifact_id
          where a.issue_key = '$key')
SQL
  )" || {
    printf 'graph-sizing.sh: could not read the corpus it wrote under %s: %s\n' \
      "$key" "$(head -c 300 "$work/psql")" >&2
    return 0
  }
  [[ "$counted" != '0|0' ]] || return 0
  removed="$(env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -Atq -v ON_ERROR_STOP=1 2>"$work/psql" <<SQL
begin;
create temporary table corpus_documents as select id from artifacts where issue_key = '$key';
create temporary table corpus_nodes as
  select node_kind as kind, node_id as id from document_blocks
   where artifact_id in (select id from corpus_documents)
  union
  select kind, id from graph_nodes where id in (select id::text from corpus_documents)
  union
  -- A document's own node is addressed by its ref_key, not its id.
  select 'artifact', ref_key from artifacts where id in (select id from corpus_documents);
-- A temporary table the planner has no statistics for is read as a handful of rows, and both
-- deletes below then run as nested loops over the whole of graph_tuples and graph_nodes: 14
-- minutes and 2 against the 2 seconds an index and one analyze buy.
create index on corpus_nodes (kind, id);
analyze corpus_documents;
analyze corpus_nodes;
select (select count(*) from corpus_documents), (select count(*) from corpus_nodes),
       (select count(*) from graph_tuples t join corpus_nodes n
          on (t.from_kind = n.kind and t.from_id = n.id) or (t.to_kind = n.kind and t.to_id = n.id));
delete from graph_tuples t using corpus_nodes n
 where (t.from_kind = n.kind and t.from_id = n.id) or (t.to_kind = n.kind and t.to_id = n.id);
do \$\$
declare reference record;
begin
  for reference in
    select c.conrelid::regclass as owner, a.attname as column_name
      from pg_constraint c
      join pg_attribute a on a.attrelid = c.conrelid and a.attnum = c.conkey[1]
     where c.contype = 'f' and c.confrelid = 'artifacts'::regclass
       and c.confdeltype = 'a' and array_length(c.conkey, 1) = 1
  loop
    execute format('delete from %s where %I in (select id from corpus_documents)',
                   reference.owner, reference.column_name);
  end loop;
end \$\$;
delete from artifacts where id in (select id from corpus_documents);
commit;
-- The dead rows the deletes above left, so the foreign key read behind the last step passes
-- over them rather than through them. It is outside a transaction, as vacuum must be.
vacuum document_blocks, block_refs, comments;
-- The nodes last: document_blocks names its block node, so a node goes only once the row that
-- names it is gone with its document.
begin;
delete from graph_nodes g using corpus_nodes n where g.kind = n.kind and g.id = n.id;
commit;
SQL
  )" || {
    printf 'graph-sizing.sh: could not remove the corpus it wrote under %s: %s\n' \
      "$key" "$(head -c 300 "$work/psql")" >&2
    printf 'graph-sizing.sh: it leaves %s document(s) and %s block(s) of its own in this database, which a later run of this driver reads as growth\n' \
      "${counted%%|*}" "${counted##*|}" >&2
    return 0
  }
  printf 'graph-sizing.sh: removed the corpus it wrote under %s: %s document(s), %s block(s), %s node(s) and %s tuple(s), with every row that references those documents\n' \
    "$key" "${counted%%|*}" "${counted##*|}" \
    "$(echo "$removed" | cut -d'|' -f2)" "$(echo "$removed" | cut -d'|' -f3)"
  printf 'graph-sizing.sh: it leaves %s itself, closed and routed to its role, and the two comments C2 wrote with those comments'"'"' own nodes and tuples, which no run of this driver grows; the spec and the citing document this run wrote with the issue went with the corpus, as documents of that issue\n' "$key"
}

want_line() {
  grep -Eq -- "$3" "$work/report" || fail "$1" "$2" "no line matching /$3/ in the report"
  pass "$1" "$2"
}

census() {
  census_code=0
  env -u DISPATCH_TOKEN -u DISPATCH_TOKEN_FILE DATABASE_URL="$database_url" \
    envoy-dispatch census --store --sizing >"$1" 2>&1 || census_code=$?
}

want_line_in() {
  line="$(grep -E -m 1 -- "$4" "$3")" || fail "$1" "$2" "no line matching /$4/ in $(basename "$3")"
  pass "$1" "$2: $line"
}

declared() {
  [[ -r "$3" ]] || fail "$1" "$2" "$3 is unreadable"
  answer="$(sed -n "$4" "$3")"
  [[ -n "$answer" ]] || fail "$1" "$2" "no such declaration in $3"
}

owed() {
  query "$1" "$2" 'select count(*) from document_block_versions where version is null'
}

hold_block_index() {
  local polls=0
  : >"$work/lease"
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -Atq -o /dev/null >/dev/null 2>"$work/lease" <<SQL &
select pg_advisory_lock($lease_namespace, hashtext('$lease_name'));
\\warn the $lease_name lease is held
select pg_sleep($lease_seconds);
SQL
  lease_pid=$!
  until grep -q "the $lease_name lease is held" "$work/lease"; do
    polls=$((polls + 1))
    [[ "$polls" -le "$lease_polls" ]] ||
      fail "$1" "hold the $lease_name lease" \
        "it was not given up inside $((lease_polls / 5))s: $(head -c 300 "$work/lease")"
    kill -0 "$lease_pid" 2>/dev/null ||
      fail "$1" "hold the $lease_name lease" "psql stopped: $(head -c 300 "$work/lease")"
    sleep 0.2
  done
  pass "$1" "this driver holds the $lease_name lease, so no tick runs inside the measured window"
}

release_block_index() {
  [[ -n "$lease_pid" ]] || return 0
  kill -INT "$lease_pid" 2>/dev/null || true
  wait "$lease_pid" 2>/dev/null || true
  lease_pid=""
}

a_minute() {
  awk -v count="$1" -v seconds="$2" \
    'BEGIN { printf("%.2f", seconds > 0 ? count * 60 / seconds : 0) }'
}

since() {
  awk -v from="$1" -v to="${2:-$(date +%s.%N)}" 'BEGIN { printf "%.2f", to - from }'
}

google_identity() {
  local status
  status="$(curl -sS -m 20 -H 'Metadata-Flavor: Google' -o "$google/metadata" -w '%{http_code}' \
    "$metadata_token_url" 2>"$work/curl")" ||
    fail "$1" "read this pod's own Google identity" "curl: $(<"$work/curl")"
  [[ "$status" == 200 ]] ||
    fail "$1" "read this pod's own Google identity" "the metadata server answered HTTP $status"
  jq -er '.access_token | select(length > 0)' "$google/metadata" >"$google/token" ||
    fail "$1" "read this pod's own Google identity" "the metadata server answer carries no access_token"
  { printf 'Authorization: Bearer '; cat "$google/token"; } >"$google/auth"
  pass "$1" "the metadata server gave this pod its own access token, $(($(wc -c <"$google/token") - 1)) characters beginning $(head -c 4 "$google/token")"
}

read_production_series() {
  local page="" status pages=0
  : >"$work/points"
  production_series=0
  while :; do
    local -a paging=()
    if [[ -n "$page" ]]; then
      printf '%s' "$page" >"$work/page-token"
      paging=(--data-urlencode "pageToken@$work/page-token")
    fi
    status="$(curl -sS -m 60 -G -H "@$google/auth" \
      --data-urlencode "filter=metric.type=\"$production_metric\" AND resource.labels.database_id=\"$production_database_id\"" \
      --data-urlencode "interval.startTime=$production_start" \
      --data-urlencode "interval.endTime=$production_end" \
      --data-urlencode 'aggregation.alignmentPeriod=86400s' \
      --data-urlencode 'aggregation.perSeriesAligner=ALIGN_MEAN' \
      "${paging[@]}" -o "$work/series" -w '%{http_code}' \
      "https://monitoring.googleapis.com/v3/projects/$production_project/timeSeries" 2>"$work/curl")" ||
      fail "$1" "read production disk use" "curl: $(<"$work/curl")"
    [[ "$status" == 200 ]] ||
      fail "$1" "read production disk use" \
        "Cloud Monitoring answered HTTP $status: $(head -c 300 "$work/series")"
    production_series=$((production_series + $(jq -r '(.timeSeries // []) | length' "$work/series")))
    jq -r '.timeSeries[]?.points[]? | "\(.interval.endTime | fromdateiso8601) \(.interval.endTime) \(.value.doubleValue // .value.int64Value)"' \
      "$work/series" >>"$work/points" ||
      fail "$1" "read production disk use" \
        "the answer carries no point this driver can read: $(head -c 300 "$work/series")"
    pages=$((pages + 1))
    page="$(jq -r '.nextPageToken // ""' "$work/series")"
    [[ -n "$page" ]] || break
    [[ "$pages" -lt "$production_pages" ]] ||
      fail "$1" "follow every page of production series" \
        "page $pages carried a nextPageToken, and this driver reads at most $production_pages pages, so this reading is short of the series"
  done
  production_read_pages="$pages"
}

loopback_database_url "$database_url" ||
  fail C1 "DATABASE_URL names this machine" "the URL must name one loopback host with no connection override; this driver reads this pod's own test database, never a deployment's"
pass C1 "DATABASE_URL names this machine"

send POST "/api/v2/issues" "$(jq -cn --arg p "$project" --arg s "$session" \
  '{project: $p, title: "Store sizing check", spec: "The growth pass of the store census.", actor: {kind: "session", id: $s}}')"
want_status 201 C2 "create the issue"
key="$(jq -er '.key' "$work/body")" || fail C2 "create the issue" "no key: $(body)"
pass C2 "created $key in $project"
send POST "/api/v1/issues/$key/comments" "$(jq -cn --arg s "$session" \
  '{body: "A write of this run, so the sizing window holds one.", actor: {kind: "session", id: $s}}')"
want_status 201 C2 "write a comment"
comment="$(jq -er '.id' "$work/body")" || fail C2 "write a comment" "no id: $(body)"
query C2 "read that comment through DATABASE_URL" \
  "select count(*) from comments where id = '$comment'"
[[ "$answer" == 1 ]] ||
  fail C2 "read that comment through DATABASE_URL" \
    "the comment the server wrote is not in the database DATABASE_URL names (count $answer)"
pass C2 "DATABASE_URL is the database the server serves"

readonly census_role="graph-sizing-reader"
send POST "/api/v1/issues/$key/artifacts" "$(jq -cn --arg s "$session" --arg key "$key" \
  '{name: "sizing-cites.md", content: ("# Cites\n\nThe block reference of this run, to " + $key + ".\n"), actor: {kind: "session", id: $s}}')"
want_status 201 C2 "write a document of $key that cites it"
send PATCH "/api/v2/issues/$key" "$(jq -cn --arg r "role:$census_role" --arg s "$session" \
  '{route: $r, actor: {kind: "session", id: $s}}')"
want_status 200 C2 "route $key to role $census_role"
curl -sS -o /dev/null -c "$work/jar" -G --data-urlencode "login=$login" "$base/auth/_dev/signin" 2>"$work/curl" ||
  fail C2 "sign $login in" "curl: $(<"$work/curl")"
[[ -s "$work/jar" ]] ||
  fail C2 "sign $login in" "the dev sign-in route left no cookie; this driver needs a person to write a comment"
status="$(curl -sS -X POST -o "$work/body" -w '%{http_code}' -b "$work/jar" -H "Origin: $origin" \
  -H 'Content-Type: application/json' --data-binary '{"body":"A remark the person wrote, for the census of persons."}' \
  "$base/api/v1/issues/$key/comments" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
want_status 201 C2 "$login comments on $key"
populated_polls=0
while :; do
  query C2 "read the block reference and the role's node and page" \
    "select (select count(*) from block_refs r join artifacts a on a.id = r.artifact_id
              where a.issue_key = '$key' and r.node_kind is not null)
         || '|' || (select count(*) from graph_nodes
              where (kind = 'role' and id = '$census_role') or (kind = 'page' and id = 'role/$census_role'))"
  [[ "${answer%%|*}" -gt 0 && "${answer##*|}" == 2 ]] && break
  populated_polls=$((populated_polls + 1))
  [[ "$populated_polls" -le 150 ]] ||
    fail C2 "give every census kind a row" \
      "after 30s $key's documents hold ${answer%%|*} block reference(s) naming their node and the store ${answer##*|} of role $census_role's node and page, want at least 1 and 2"
  sleep 0.2
done
pass C2 "$key's documents hold ${answer%%|*} block reference(s), and the store holds role $census_role's node and its page"

backfill_code=0
env -u DISPATCH_TOKEN -u DISPATCH_TOKEN_FILE DATABASE_URL="$database_url" \
  envoy-dispatch backfill-graph-store >"$work/backfill" 2>&1 || backfill_code=$?
[[ "$backfill_code" == 0 ]] ||
  fail C2 "run the backfill before the census" "envoy-dispatch backfill-graph-store exited $backfill_code: $(tail -n 5 "$work/backfill")"
pass C2 "envoy-dispatch backfill-graph-store ran, so every row the census reads has its node"

query C3 "read the highest tuple sequence" "select coalesce(max(seq), 0) from graph_tuples"
tuples_before="$answer"
query C3 "count the tuples" "select count(*) from graph_tuples"
tuple_rows_before="$answer"
query C3 "count the nodes" "select count(*) from graph_nodes"
node_rows_before="$answer"
pass C3 "the store holds $tuple_rows_before tuple(s) through seq $tuples_before and $node_rows_before node(s)"

census "$work/report"
[[ "$census_code" == 0 ]] ||
  fail C4 "run the sizing census" "envoy-dispatch census --store --sizing exited $census_code: $(cat "$work/report")"
pass C4 "envoy-dispatch census --store --sizing exited 0"

want_line C5 "the window the rate is read over" \
  "^census: sizing window_days=28 year_days=365\$"
want_line C5 "the write rate by kind" '^census: sizing write-rate type=[^ ]+ per_day=[0-9]+\.[0-9]+$'

for table in graph_nodes graph_tuples block_index_event_cursors graph_backfill_horizon \
  block_refs comments document_block_versions document_blocks server_build_announcements; do
  want_line C6 "the size of $table" \
    "^census: sizing table name=$table altered=(true|false) rows=[0-9,]+ bytes=[0-9]+\$"
done
grep -E '^census: sizing table name=[^ ]+ held=false' "$work/report" >"$work/over" ||
  true
[[ ! -s "$work/over" ]] ||
  fail C6 "every table is held" "$(<"$work/over")"
pass C6 "no table of this branch is missing"

for kind in comment block block_ref delivery; do
  want_line C7 "the tuples a $kind write states" \
    "^census: sizing tuples-a-write kind=$kind tuples=[0-9]+ nodes=[0-9]+ rows_a_day=[0-9]+\.[0-9]+ tuples_a_day=[0-9]+\.[0-9]+ nodes_a_day=[0-9]+\.[0-9]+ driver=.+\$"
done
for table in graph_tuples graph_nodes; do
  want_line C7 "the rows a day of $table" \
    "^census: sizing rows-a-day table=$table rows_a_day=[0-9]+\.[0-9]+\$"
  want_line C7 "the bytes a row of $table" \
    "^census: sizing bytes-a-row table=$table bytes_a_row=[0-9]+ source=.+\$"
  want_line C7 "the year ahead of $table" \
    "^census: sizing year table=$table bytes_now=[0-9]+ bytes_at_a_year=[0-9]+\$"
done
want_line C7 "the sizing's own verdict" '^census: sizing ok$'

census "$work/report2"
[[ "$census_code" == 0 ]] ||
  fail C8 "run the sizing census again" "the second run exited $census_code: $(cat "$work/report2")"
diff -u "$work/report" "$work/report2" >"$work/diff" ||
  fail C8 "two runs over one unchanged database agree" "$(head -c 800 "$work/diff")"
pass C8 "two runs over one unchanged database print one report"

query C9 "read the highest tuple sequence again" "select coalesce(max(seq), 0) from graph_tuples"
[[ "$answer" == "$tuples_before" ]] ||
  fail C9 "the census appended no tuple" "the highest tuple sequence moved from $tuples_before to $answer"
query C9 "count the tuples again" "select count(*) from graph_tuples"
[[ "$answer" == "$tuple_rows_before" ]] ||
  fail C9 "the census removed no tuple" "graph_tuples went from $tuple_rows_before rows to $answer"
query C9 "count the nodes again" "select count(*) from graph_nodes"
[[ "$answer" == "$node_rows_before" ]] ||
  fail C9 "the census wrote no node" "graph_nodes went from $node_rows_before rows to $answer"
pass C9 "the census wrote nothing: the log's highest sequence and both tables' rows are where they were"

declared C10 "read the block index's deferral bound" "$defer_source" \
  's/^const deferBlockIndexBlocks = \([0-9]*\)$/\1/p'
defer_blocks="$answer"
declared C10 "read one tick's document batch" "$loop_source" \
  's/^\tblockIndexDocumentBatch *= *\([0-9]*\)$/\1/p'
document_batch="$answer"
declared C10 "read the reconciliation's interval" "$loop_source" \
  's/^\tBlockIndexReconcileInterval = \([0-9]*\) \* time\.Second$/\1/p'
reconcile_seconds="$answer"
declared C10 "read the block index's lease" "$loop_source" \
  's/^const BlockIndexLease = "\(.*\)"$/\1/p'
lease_name="$answer"
declared C10 "read the first key of a loop lease" "$lease_source" \
  's/^\tLeaseNamespace  *int32 = \(0x[0-9A-Fa-f]*\)$/\1/p'
lease_namespace=$(( answer ))
[[ "$drain_documents" -le "$document_batch" ]] ||
  fail C10 "one tick carries the whole corpus" \
    "this driver writes $drain_documents documents and one tick reads $document_batch"
pass C10 "a write defers above $defer_blocks block(s); one tick reads $document_batch document(s) under the $lease_name lease"

hold_block_index C10
owed C10 "count the documents owed an index before the corpus"
owed_before="$answer"

write_document() {
  {
    printf '# The corpus the block-index reconciliation drains\n\n'
    printf 'Each item below is a block of this document.\n\n'
    seq 1 "$(($1 - 3))" | sed 's/^/- item /'
  } >"$2"
}
write_document "$((defer_blocks + 1))" "$work/document.md"
write_document "$((defer_blocks - 1))" "$work/inline.md"
for index in $(seq 1 "$drain_documents"); do
  jq -cn --arg name "sizing-drain-$index.md" --rawfile content "$work/document.md" --arg s "$session" \
    '{name: $name, content: $content, actor: {kind: "session", id: $s}}' >"$work/drain-$index.json"
  jq -cn --arg name "sizing-inline-$index.md" --rawfile content "$work/inline.md" --arg s "$session" \
    '{name: $name, content: $content, actor: {kind: "session", id: $s}}' >"$work/inline-$index.json"
done
write_started="$(date +%s.%N)"
for index in $(seq 1 "$drain_documents"); do
  send POST "/api/v1/issues/$key/artifacts" "@$work/drain-$index.json"
  want_status 201 C10 "write document $index of the corpus"
done
write_seconds="$(since "$write_started")"
owed C10 "count the documents owed an index after the corpus"
[[ "$answer" == "$((owed_before + drain_documents))" ]] ||
  fail C10 "every document of the corpus is owed an index" \
    "$answer document(s) are owed, want the $owed_before of before and this run's $drain_documents: a write that indexed its own blocks is no corpus for the reconciliation"
pass C10 "the window wrote $drain_documents document(s) in ${write_seconds}s, every one of them owed an index"

census "$work/backlog"
[[ "$census_code" == 0 ]] ||
  fail C11 "run the sizing census over the owed corpus" \
    "envoy-dispatch census --store --sizing exited $census_code: $(cat "$work/backlog")"
for report in report backlog; do
  want_line_in C11 "the owed count in the $report" "$work/$report" \
    '^census: sizing backlog owed_documents=[0-9]+ dated_by=.+$'
  want_line_in C11 "the oldest owed document in the $report" "$work/$report" \
    '^census: sizing backlog oldest_owed_at=[^ ]+ oldest_owed_age_seconds=[0-9]+\.[0-9]+ against=[^ ]+$'
done
backlog_owed="$(sed -n 's/^census: sizing backlog owed_documents=\([0-9]*\) .*$/\1/p' "$work/backlog")"
[[ "$backlog_owed" == "$((owed_before + drain_documents))" ]] ||
  fail C11 "the report counts the corpus as owed" \
    "the report says $backlog_owed document(s) are owed where the database holds $((owed_before + drain_documents))"
backlog_oldest="$(sed -n 's/^census: sizing backlog oldest_owed_at=\([^ ]*\) .*$/\1/p' "$work/backlog")"
[[ "$backlog_oldest" != none ]] ||
  fail C11 "the report dates the oldest owed document" \
    "the report reads oldest_owed_at=none while $backlog_owed document(s) are owed"
pass C11 "the report owes $backlog_owed document(s), the oldest since $backlog_oldest"

release_block_index
released="$(date +%s.%N)"
drain_started=""
drain_finished=""
drained=""
while :; do
  owed C12 "count the documents still owed an index"
  left="$answer"
  now="$(date +%s.%N)"
  if [[ "$left" == "$owed_before" ]]; then
    drain_finished="$now"
    break
  fi
  if [[ -z "$drain_started" && "$left" -lt "$((owed_before + drain_documents))" ]]; then
    drain_started="$now"
    drained=$((left - owed_before))
  fi
  awk -v from="$released" -v to="$now" -v limit="$drain_wait" 'BEGIN { exit !(to - from <= limit) }' ||
    fail C12 "the loop drains the corpus" \
      "$((left - owed_before)) document(s) of the corpus were still owed an index ${drain_wait}s after the lease was given back"
  sleep 0.2
done
[[ -n "$drain_started" ]] ||
  fail C12 "the loop drains the corpus" \
    "the loop settled the whole corpus between two polls a fifth of a second apart, so this reading would be of the poll and not of the drain"
drain_seconds="$(since "$drain_started" "$drain_finished")"
query C12 "count the blocks the loop wrote" \
  "select count(*) from document_blocks b join artifacts a on a.id = b.artifact_id
     where a.issue_key = '$key' and a.name like 'sizing-drain-%'"
drain_blocks="$answer"
[[ "$drain_blocks" -gt "$((defer_blocks * drain_documents))" ]] ||
  fail C12 "the corpus is past the deferral bound" \
    "the loop indexed $drain_blocks block(s) over $drain_documents document(s), which is not more than $defer_blocks each"
blocks_each=$((drain_blocks / drain_documents))
[[ "$((blocks_each * drain_documents))" == "$drain_blocks" ]] ||
  fail C12 "every document of the corpus holds the same blocks" \
    "the loop indexed $drain_blocks block(s) over $drain_documents copies of one document, which no one count a document divides"
drained_blocks=$((blocks_each * drained))
drain_rate="$(a_minute "$drained" "$drain_seconds")"
pass C12 "the window wrote $drain_documents document(s) and $drain_blocks block(s) over the ${write_seconds}s it held the lease: $(a_minute "$drain_documents" "$write_seconds") documents a minute, $(a_minute "$drain_blocks" "$write_seconds") blocks a minute"
pass C12 "the loop drained $drained of those document(s), $drained_blocks block(s), over the ${drain_seconds}s from the first poll that found one settled to its last: $drain_rate documents a minute, $(a_minute "$drained_blocks" "$drain_seconds") blocks a minute (the $((drain_documents - drained)) it settled before that poll are outside the window; it began $(since "$released" "$drain_started")s after the lease went back, which is the reconciliation's interval and no part of this rate)"
pass C12 "a deferring write spends $(awk -v s="$write_seconds" -v n="$drain_documents" 'BEGIN { printf("%.2f", s / n) }')s on one of these documents where the loop spends $(awk -v s="$drain_seconds" -v n="$drained" 'BEGIN { printf("%.2f", s / n) }')s, which is the deferral working: the write leaves the index to the loop, so a burst of such writes always outruns it and is no rate a deployment sustains"
pass C12 "the loop is built to settle $document_batch document(s) every ${reconcile_seconds}s, which is $(a_minute "$document_batch" "$reconcile_seconds") documents a minute against the $drain_rate it drained: a reading of how near its own ceiling the loop ran, and no gate"
window_days="$(sed -n 's/^census: sizing window_days=\([0-9]*\) .*$/\1/p' "$work/report")"
[[ -n "$window_days" ]] ||
  fail C12 "read the window the write rate is measured over" "no window_days line in the report"
query C12 "count the documents a write deferred over that window" \
  "select count(*) from artifacts a
     where a.created_at > now() - make_interval(days => $window_days)
       and (select count(*) from document_blocks b where b.artifact_id = a.id) > $defer_blocks"
deferred_arrivals="$answer"
arrival_a_minute="$(awk -v count="$deferred_arrivals" -v days="$window_days" \
  'BEGIN { printf("%.5f", count / (days * 1440)) }')"
awk -v drained="$drain_rate" -v arriving="$arrival_a_minute" \
  'BEGIN { exit !(drained >= arriving) }' ||
  fail C12 "the loop drains no slower than deferred work arrives" \
    "the loop drains $drain_rate documents a minute where this database took $deferred_arrivals document(s) past the $defer_blocks-block bound over $window_days days, which is $arrival_a_minute a minute"
pass C12 "the loop drains no slower than deferred work arrives: $drain_rate documents a minute against the $deferred_arrivals document(s) past the $defer_blocks-block bound this database took over $window_days days, $arrival_a_minute a minute"

inline_started="$(date +%s.%N)"
for index in $(seq 1 "$drain_documents"); do
  send POST "/api/v1/issues/$key/artifacts" "@$work/inline-$index.json"
  want_status 201 C13 "write document $index of the in-request corpus"
done
inline_seconds="$(since "$inline_started")"
owed C13 "count the documents owed an index after the in-request corpus"
[[ "$answer" == "$owed_before" ]] ||
  fail C13 "every in-request document indexed its own blocks" \
    "$((answer - owed_before)) of the $drain_documents document(s) one block under the bound are owed an index, so their writes deferred and this is no measurement of the request path"
query C13 "count the blocks those writes indexed" \
  "select count(*) from document_blocks b join artifacts a on a.id = b.artifact_id
     where a.issue_key = '$key' and a.name like 'sizing-inline-%'"
inline_blocks="$answer"
[[ "$inline_blocks" -gt 0 ]] ||
  fail C13 "the request path indexed those documents" "their writes left no block in document_blocks"
pass C13 "the request path wrote and indexed $drain_documents document(s) of $inline_blocks block(s) over ${inline_seconds}s: $(a_minute "$drain_documents" "$inline_seconds") documents a minute, $(a_minute "$inline_blocks" "$inline_seconds") blocks a minute"
loop_each="$(awk -v s="$drain_seconds" -v n="$drained" 'BEGIN { printf("%.2f", s / n) }')"
request_each="$(awk -v s="$inline_seconds" -v n="$drain_documents" 'BEGIN { printf("%.2f", s / n) }')"
pass C13 "a reading that gates nothing: the loop spent ${loop_each}s on each of the $drained document(s) of $((defer_blocks + 1)) blocks it drained in its window, and a request indexing a document of $((defer_blocks - 1)) blocks spent ${request_each}s on each of the $drain_documents it wrote"

google_identity C14
midnight=$(( $(date -u +%s) / 86400 * 86400 ))
production_end="$(date -u -d "@$midnight" +%Y-%m-%dT%H:%M:%SZ)"
production_start="$(date -u -d "@$((midnight - production_days * 86400))" +%Y-%m-%dT%H:%M:%SZ)"
read_production_series C14
[[ "$production_series" -gt 0 ]] ||
  fail C14 "production's series answers this filter" \
    "the filter matched no series: metric.type=$production_metric resource.labels.database_id=$production_database_id over $production_start..$production_end"
production_points="$(wc -l <"$work/points")"
[[ "$production_points" -gt 0 ]] ||
  fail C14 "production's series holds points" \
    "the $production_series series this filter matched hold no point over $production_start..$production_end"
[[ "$production_points" -ge 14 ]] ||
  fail C14 "production's series holds a fortnight of days" \
    "the series holds $production_points aligned daily point(s) over $production_days days, which is short of the fortnight this reading is taken over"
sort -n -u -o "$work/points" "$work/points"
awk "$production_slope_program" "$work/points" >"$work/slope" ||
  fail C14 "read a slope out of production's series" "$(head -c 300 "$work/slope")"
reading() { sed -n "s/^$1=//p" "$work/slope"; }
pass C14 "production's disk use, read as this pod from Cloud Monitoring: metric=$production_metric database_id=$production_database_id window=$production_start..$production_end days=$production_days points=$production_points pages=$production_read_pages aligned=86400s aligner=ALIGN_MEAN"
pass C14 "the whole window's slope is $(reading window_slope) bytes a day ($(reading window_slope_text)), least squares over every point it read"
pass C14 "the slope this check uses is $(reading used_slope) bytes a day ($(reading used_slope_text)), least squares over the $(reading used_points) point(s) of $(reading used_from)..$(reading used_to): the longest run of days whose growth is at most the window's median day-over-day change of $(reading median_change) bytes"
pass C14 "it leaves out $(reading excluded_days) day(s), which an instance filling for the first time and an unexplained rise are and organic growth is not: $(reading excluded)"

printf 'graph-sizing.sh: every check passed\n'
