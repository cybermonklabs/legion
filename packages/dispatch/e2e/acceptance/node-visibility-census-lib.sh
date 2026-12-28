# shellcheck shell=bash

cleanup() {
  local code=$?
  baseline_stop_pid "$beside_pid"
  stop_processes
  baseline_stop
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

stop_server() {
  baseline_stop_pid "$server_pid"
  server_pid=""
  want_value "$1" "$2: server_processes holds no row once it stopped" 0 "select count(*) from server_processes"
}

registered_commit() {
  query "$1" "$2" "select count(*) || '|' || coalesce(min(commit), '') from server_processes"
  [[ "$answer" == 1\|* ]] || fail "$1" "$2" "server_processes holds '$answer', want one row"
  answer="${answer#1|}"
}

ask() {
  request "cookie:$2" POST /api/v2/going-requests "$(jq -cn --arg w "$3" --arg p "$project" '{words: $w, project: $p}')"
  want_status 201 "$1" "$2 asks the command bar"
  asked="$(jq -er '.id' "$work/body")" || fail "$1" "$2 asks the command bar" "no id: $(body)"
  pass "$1" "$2 asked the command bar \"$3\" (run $asked)"
}

read_stream() {
  status="$(curl -sS -N --max-time 60 -o "$work/stream" -w '%{http_code}' -b "$work/jar.$2" \
    "$base/api/v2/going-requests/$3/stream" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
  want_status 200 "$1" "$2 reads the stream of run $3"
  grep -Eq '^event: (end|error)$' "$work/stream" ||
    fail "$1" "$2 reads the stream of run $3 to its terminal frame" "the stream holds no terminal frame: $(head -c 600 "$work/stream")"
  pass "$1" "$2 read run $3's stream to its terminal frame ($(grep -E '^event: ' "$work/stream" | tr '\n' ' '))"
}

run_cli() {
  local section="$1" what="$2"
  shift 2
  cli_code=0
  env -u PGHOSTADDR DATABASE_URL="$database_url" "$server_bin" "$@" >"$work/cli.out" 2>&1 || cli_code=$?
  [[ "$cli_code" -lt 2 ]] || fail "$section" "$what" "envoy-dispatch $* exited $cli_code: $(<"$work/cli.out")"
}

backfill() {
  run_cli "$1" "run envoy-dispatch backfill-graph-store" backfill-graph-store
  [[ "$cli_code" == 0 ]] || fail "$1" "envoy-dispatch backfill-graph-store exits 0" "exited $cli_code: $(<"$work/cli.out")"
  sed 's/^/  /' "$work/cli.out"
  pass "$1" "envoy-dispatch backfill-graph-store ran over the run's database"
}

take_census() {
  local verdict want
  run_cli "$1" "run envoy-dispatch census --store" census --store
  cp "$work/cli.out" "$work/census.$2"
  grep -E '^census: store (kind=[a-z_]+ (nodes|tuples)=|rows_checked=|ok|REFUSED|absent)|^census: store kind=[a-z_]+ (difference|and |holds no row|checked no row)|^census: (store-only|project) ' \
    "$work/census.$2" >"$work/census.$2.lines" ||
    fail "$1" "envoy-dispatch census --store prints its report" "it printed no census line (exit $cli_code): $(<"$work/census.$2")"
  sed 's/^/  /' "$work/census.$2.lines"
  verdict="$(grep -E '^census: store (ok|REFUSED|absent)' "$work/census.$2" | tail -n 1)" || verdict=""
  if [[ "$3" == 0 ]]; then
    want='^census: store ok$'
  else
    want='^census: store REFUSED \([0-9,]+ difference\(s\)\)$'
  fi
  [[ "$cli_code" == "$3" ]] ||
    fail "$1" "envoy-dispatch census --store, run whole, exits $3" "it exited $cli_code: ${verdict:-it printed no verdict}"
  [[ "$verdict" =~ $want ]] ||
    fail "$1" "envoy-dispatch census --store, run whole, ends on the verdict /$want/" "its verdict reads: ${verdict:-none}"
  pass "$1" "envoy-dispatch census --store, run whole, exited $3: $verdict"
}

boot_head() {
  DISPATCH_E2E_NATS_URLS="$nats_url" boot_server "$1" "$2" "$server_bin"
}

fleet_reads() {
  local tries=0
  while true; do
    status="$(curl -sS --max-time 10 -o "$work/body" -w '%{http_code}' "$base/healthz" 2>"$work/curl")" ||
      status="curl failed: $(<"$work/curl")"
    if [[ "$status" == 200 ]] && jq -e --arg c "$2" '.commit == $c and .fleet_commit == $c' "$work/body" >/dev/null 2>&1; then
      break
    fi
    tries=$((tries + 1))
    [[ "$tries" -lt 60 ]] ||
      fail "$1" "processes.Live reads every live server process as the one build $2: /healthz names it as the commit served and as fleet_commit" \
        "HTTP $status: $(body)"
    sleep 0.5
  done
  pass "$1" "processes.Live reads every live server process as the one build $2: /healthz answers $(jq -c '{commit, fleet_commit}' "$work/body")"
}

move_state() {
  if [[ "$5" == settled ]]; then
    request "cookie:$alice" POST "/api/v1/issues/$key/nodes/$(q "$3")/settle"
  else
    request "cookie:$alice" POST "/api/v1/issues/$key/nodes/$(q "$3")/state" "$(jq -cn --arg s "$5" '{state: $s}')"
  fi
  want_status 200 "$1" "$alice moves $2 from $4 to $5"
  expect "$1" "$alice moves $2 from $4 to $5" \
    "$(jq -cnS --arg a "$2" --arg f "$4" --arg t "$5" '{address: $a, previous: $f, state: $t}')" \
    '{address: .node.address, previous, state: .node.state}'
}

at() {
  local base="$1"
  shift
  "$@"
}

census_kind() {
  local line
  line="$(grep -m 1 -E "^census: store kind=$2 (nodes|tuples)=" "$1")" || return 1
  [[ "$line" =~ (node|tuple)s=([0-9,]+)\ rows=([0-9,]+)\ .*\ rows_without_a_(node|tuple)=([0-9,]+)\ (node|tuple)s_without_a_row=([0-9,]+) ]] || return 1
  c_side="${BASH_REMATCH[1]}"
  c_store="${BASH_REMATCH[2]//,/}"
  c_rows="${BASH_REMATCH[3]//,/}"
  c_row_differences="${BASH_REMATCH[5]//,/}"
  c_store_differences="${BASH_REMATCH[7]//,/}"
}

census_zero() {
  census_kind "$work/census.$2" "$3" || fail "$1" "the census reads the kind $3" "no line of it in: $(<"$work/census.$2")"
  [[ "$c_row_differences" == 0 && "$c_store_differences" == 0 ]] ||
    fail "$1" "the census reads $3 at zero differences" \
      "$c_row_differences row(s) without a $c_side and $c_store_differences $c_side(s) without a row: $(grep -E "^census: store kind=$3 " "$work/census.$2" | tr '\n' ' ')"
  [[ "$c_rows" -gt 0 ]] ||
    fail "$1" "the census checked more than zero rows of the kind $3" "it checked $c_rows rows of $3, so it proves nothing of it"
  pass "$1" "the census reads $3 at zero differences: it checked $c_rows row(s) against $c_store $c_side(s)"
}

readonly -a decision_kinds=(shaped from_ask decided_by followed_by reading_parent ask_parent ask_anchor ask_answer)
readonly -a edge_kinds=(shaped_edge from_ask_edge decided_by_edge followed_by_edge ask_parent_edge ask_anchor_edge)
readonly -a populated_kinds=("${decision_kinds[@]}" "${edge_kinds[@]}")

readonly owed_sql="select (select count(*) from doc_settlements_pending)
  + (select count(*) from document_block_versions where version is null)"
wait_settled() {
  local waited=0
  query "$1" "read what the documents owe" "$owed_sql"
  until [[ "$answer" == 0 ]]; do
    [[ "$waited" -lt 120 ]] ||
      fail "$1" "$2: every document settles within 120 s" "$answer settlement(s) and block index(es) still owed"
    sleep 1
    waited=$((waited + 1))
    query "$1" "read what the documents owe" "$owed_sql"
  done
}

wait_ask() {
  local waited=0
  while true; do
    request agent GET "/api/v1/issues/$2/asks?state=all"
    want_status 200 "$1" "read the asks of $2"
    ask_id="$(jq -r --arg b "$3" '[.[] | select(.block_id == $b)] | if length == 1 then .[0].id else "" end' "$work/body")" ||
      fail "$1" "read the asks of $2" "unreadable: $(body)"
    [[ -z "$ask_id" ]] || return 0
    [[ "$waited" -lt 60 ]] || fail "$1" "the ask of block $3 of $2 opens within 60 s" "no single ask of $2 names block $3: $(body)"
    sleep 1
    waited=$((waited + 1))
  done
}

census_differences() {
  local line
  line="$(grep -m 1 -E '^census: store rows_checked=' "$work/census.$2")" ||
    fail "$1" "the census reads zero differences" "no total in: $(<"$work/census.$2")"
  [[ "$line" =~ differences=0\ read_seq=[0-9]+$ ]] ||
    fail "$1" "the census reads zero differences over every kind" "$line: $(grep -E '^census: store kind=[a-z_]+ difference' "$work/census.$2" | tr '\n' ' ')"
  pass "$1" "the census reads zero differences over every kind ($line)"
}

readonly runs_sql="select coalesce(json_agg(json_build_object(
    'id', r.id::text, 'author', r.author, 'project', r.project, 'words', r.words,
    'frames', coalesce((select json_agg(json_build_object('sequence', e.sequence, 'name', e.name, 'data', e.data)
                                  order by e.sequence)
                        from going_events e where e.request_id = r.id), '[]'::json))
  order by r.created_at, r.id), '[]'::json)
  from going_requests r"
runs_json() {
  query "$1" "$2" "$runs_sql"
  printf '%s\n' "$answer" >"$3"
}

readonly nodes_sql="select coalesce(json_agg(json_build_object(
    'id', n.id, 'author', n.made_by, 'words', n.attributes->>'words', 'state', n.state,
    'visibility', n.visibility,
    'frames', coalesce((select json_agg(f.value order by (f.value->>'sequence')::integer)
                        from (select distinct t.to_id::jsonb as value from graph_tuples t
                              where t.from_kind = 'interaction' and t.from_id = n.id and t.kind = 'frame'
                                and t.to_kind = 'value' and t.asserted) f), '[]'::json))
  order by n.id), '[]'::json)
  from graph_nodes n where n.kind = 'interaction'"
nodes_json() {
  query "$1" "$2" "$nodes_sql"
  printf '%s\n' "$answer" >"$3"
}

readonly ends_at_moved="
  update going_requests set ends_at = now() + :'by'::interval where id = :'run'::uuid;
  with moved as (
    select r.id::text as id,
           to_char(r.ends_at at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS')
             || coalesce('.' || nullif(rtrim(to_char(r.ends_at at time zone 'UTC', 'US'), '0'), ''), '')
             || 'Z' as ends_at
    from going_requests r where r.id = :'run'::uuid
  ),
  node as (
    update graph_nodes n set attributes = jsonb_set(n.attributes, '{ends_at}', to_jsonb(moved.ends_at))
    from moved where n.kind = 'interaction' and n.id = moved.id
    returning n.id, n.made_by
  )
  insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
  select 'interaction', node.id, 'ends_at', 'value', moved.ends_at, now(), node.made_by, 0, null, true
  from node join moved on moved.id = node.id;"

want_ends_at() {
  want_value "$1" "$2" "true|true|true" \
    "select ($4)::text || '|' || (r.ends_at = (n.attributes->>'ends_at')::timestamptz)::text || '|'
            || (r.ends_at = (select t.to_id::timestamptz from graph_tuples t
                             where t.from_kind = 'interaction' and t.from_id = n.id and t.kind = 'ends_at'
                               and t.to_kind = 'value' and t.asserted
                             order by t.seq desc limit 1))::text
     from going_requests r join graph_nodes n on n.kind = 'interaction' and n.id = r.id::text
     where r.id = '$3'"
}

readonly against_inventory_jq='
  def keyed: map({key: .id, value: .}) | from_entries;
  def framed($have; $want): ($have | length) >= ($want | length) and $have[0:($want | length)] == $want;
  def held($side; $run; $what):
    [ (if $side.author != $run.author then "\($what) records the author \($side.author | tojson), the inventory \($run.author | tojson)" else empty end),
      (if $side.words != $run.words then "\($what) holds the words \($side.words | tojson), the inventory \($run.words | tojson)" else empty end),
      (if framed($side.frames; $run.frames) | not
       then "\($what) holds the frames \($side.frames | tojson), the inventory \($run.frames | tojson)" else empty end) ];
  ($store[0] | keyed) as $s | ($table[0] | keyed) as $t
  | .[] as $run
  | (if $s[$run.id] == null and $t[$run.id] == null
     then ["it is missing from both sides: the store holds no interaction node of it and going_requests holds no row of it"]
     else (if $s[$run.id] == null then ["the store holds no interaction node of it"] else held($s[$run.id]; $run; "its node") end)
          + (if $t[$run.id] == null then ["going_requests holds no row of it"] else held($t[$run.id]; $run; "its row") end)
     end) as $found
  | select($found | length > 0)
  | "run \($run.id) (\($run.words | tojson)): \($found | join("; "))"'
