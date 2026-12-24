#!/usr/bin/env bash

# shellcheck disable=SC2016 # the single-quoted jq filters and SQL name jq and psql variables
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DATABASE_URL=postgres://user@127.0.0.1:5433/ci_reconcile_reads?sslmode=disable \
         [DISPATCH_E2E_SERVER_BIN=$TMPDIR/bin/envoy-dispatch] \
         [CI_RECONCILE_READS_EVIDENCE_DIR=$TMPDIR/ci-reconcile-reads] ci-reconcile-reads.sh
       (DATABASE_URL names an empty database on this machine, which the server migrates)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib-processes.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-processes.sh"
require_env DATABASE_URL
require_commands bun curl go jq openssl psql python3

readonly driver=ci-reconcile-reads.sh
# shellcheck disable=SC2153,SC2031 # the caller's DATABASE_URL, checked by name above, not a server's
readonly database_url="$DATABASE_URL"
require_local_database
require_server_bin
readonly evidence="${CI_RECONCILE_READS_EVIDENCE_DIR:-}"
readonly repo=acme/widgets
declare -A sha
for number in 90 91 92 93 94 95 96; do
  sha[$number]="$(printf 'c1ec0de%033x' "$number")"
done
readonly -A sha
readonly max_age_seconds=$((7 * 24 * 3600))

work_dir
[[ -z "$evidence" ]] || mkdir -p "$evidence"

cleanup() {
  local code=$?
  stop_processes
  if [[ -n "$evidence" ]]; then
    for log in process-1.log process-2.log listener.log nats.log; do
      [[ ! -f "$work/$log" ]] || cp "$work/$log" "$evidence/$log"
    done
  fi
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM


failed_rows=()
rows=0
row=""
row_failure=""

begin() {
  row="$1"
  rows=$((rows + 1))
  row_failure=""
  printf '== %s\n' "$row"
}

miss() {
  [[ -n "$row_failure" ]] || row_failure="$1"
  printf '  %s: %s\n' "$1" "$2"
}

finish() {
  if [[ -n "$row_failure" ]]; then
    printf 'FAIL %s at %s\n' "$row" "$row_failure"
    failed_rows+=("$row")
  else
    printf 'ok %s\n' "$row"
  fi
  read_requests
  [[ -z "$evidence" ]] || cp "$work/requests.json" "$evidence/requests-$row.json"
}

read_requests() {
  local status
  status="$(curl -sS --max-time 10 -o "$work/requests.json" -w '%{http_code}' \
    "http://127.0.0.1:$github_port/__fixture/requests" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
  if [[ "$status" != 200 ]] || ! jq -e '.check_runs | type == "object"' "$work/requests.json" >/dev/null 2>&1; then
    jq -n --arg status "$status" '{unreadable: $status}' >"$work/requests.json"
  fi
}

reads_in() {
  jq -r --arg repo "$repo" --arg sha "${sha[$2]}" \
    'if (.check_runs | type) == "object" then (.check_runs[$repo][$sha] // 0 | tostring) else "unread" end' "$1"
}

reads() {
  reads_in "$work/requests.json" "$1"
}

stamp() {
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql -X "$database_url" -Atqc "
    select coalesce((select coalesce(ci_read_sha, '') || '|' || case
      when ci_record_expires_at is null then ''
      when ci_record_expires_at = 'infinity' then 'infinity'
      else extract(epoch from ci_record_expires_at - now())::bigint::text end
    from pull_request_heads where repo = '$repo' and number = $1), 'absent')" 2>"$work/psql" ||
    printf 'psql failed: %s' "$(<"$work/psql")"
}

pass_lines() {
  grep -F 'msg="ci reconcile pass"' "$1" 2>/dev/null || true
}

sum_field() {
  local total=0 line pattern="(^| )$2=([0-9]+)( |$)"
  while IFS= read -r line; do
    [[ "$line" =~ $pattern ]] && total=$((total + BASH_REMATCH[2]))
  done < <(pass_lines "$1")
  printf '%s' "$total"
}

count_lines() {
  grep -cF -- "$2" "$1" 2>/dev/null || true
}

wait_passes() {
  local waited=0
  while [[ "$(pass_lines "$1" | wc -l)" -lt "$2" && "$waited" -lt "$3" ]]; do
    sleep 1
    waited=$((waited + 1))
  done
}

write_heads() {
  [[ -n "$evidence" ]] || return 0
  {
    printf '# %s\n' "$1"
    env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql -X "$database_url" -Atqc "
      select number, head_sha, coalesce(ci_read_sha, ''), coalesce(ci_record_expires_at::text, '')
      from pull_request_heads where repo = '$repo' order by number" 2>&1 || printf 'psql failed\n'
  } >>"$evidence/heads.txt"
}


start_fakes
start_nats
start_ci_listener

jq -n --arg repo "$repo" \
  --arg h0 "${sha[90]}" --arg h1 "${sha[91]}" --arg h2 "${sha[92]}" --arg h3 "${sha[93]}" \
  --arg h4 "${sha[94]}" --arg h5 "${sha[95]}" --arg h6 "${sha[96]}" '
  def done($id; $name; $suite): {id: $id, name: $name, status: "completed", conclusion: "success",
    check_suite_id: $suite, started_at: "2026-12-01T00:00:00Z", completed_at: "2026-12-01T00:05:00Z"};
  def suite($id): {id: $id, status: "completed", conclusion: "success", latest_check_runs_count: 1,
    updated_at: "2026-12-01T00:05:00Z"};
  {($repo): {
    installation_id: 1, contents: "read", pull_requests: "read",
    pulls: {
      "90": {head_sha: $h0, state: "open", title: "marking"},
      "91": {head_sha: $h1, state: "open", title: "named"},
      "92": {head_sha: $h2, state: "open", title: "empty"},
      "93": {head_sha: $h3, state: "open", title: "fork", head_repo: "fork-owner/widgets"},
      "94": {head_sha: $h4, state: "open", title: "running"},
      "95": {head_sha: $h5, state: "open", title: "head-branch"},
      "96": {head_sha: $h6, state: "open", title: "parent-pr"}
    },
    check_runs: {
      ($h0): [done(9001; "ci-ok"; 9900) + {pull_requests: [90]}],
      ($h1): [done(9101; "ci-ok"; 9910) + {pull_requests: [91]}],
      ($h3): [done(9301; "ci-ok"; 9930)],
      ($h4): [{id: 9401, name: "deploy", status: "in_progress", conclusion: null, check_suite_id: 9940,
        started_at: "2026-12-01T00:00:00Z", completed_at: null, pull_requests: [94]}],
      ($h5): [done(9501; "ci-ok"; 9950)]
    },
    check_suites: {
      ($h1): [suite(9910) + {pull_requests: [91]}],
      ($h3): [suite(9930) + {head_branch: null}],
      ($h5): [suite(9950) + {head_branch: "refs/pull/95/head"}],
      ($h6): [suite(9961) + {app_id: 777, head_branch: "legion/topic-96", pull_requests: [96], pull_requests_base: "upstream/widgets"},
              suite(9962) + {app_id: 777, head_branch: "legion/topic-96", pull_requests: [96], pull_requests_base: "upstream/widgets"}]
    }
  }}' >"$work/seed.json"
status="$(curl -sS --max-time 10 -o "$work/body" -w '%{http_code}' -X PUT -H 'Content-Type: application/json' \
  --data-binary "@$work/seed.json" "http://127.0.0.1:$github_port/__fixture/repos" 2>"$work/curl")" ||
  status="curl failed: $(<"$work/curl")"
[[ "$status" == 200 ]] || fail setup "seed the fake GitHub with the seven heads" "it answered $status: $(cat "$work/body" 2>/dev/null)"
pass setup "seeded the fake GitHub with $repo's seven heads"

post_github_webhook check_run h0-ci-ok "$(jq -cn --arg sha "${sha[90]}" '{
  action: "completed",
  check_run: {id: 9001, name: "ci-ok", head_sha: $sha, status: "completed", conclusion: "success",
    started_at: "2026-12-01T00:00:00Z", completed_at: "2026-12-01T00:05:00Z",
    html_url: "https://github.com/acme/widgets/runs/9001", app: {id: 15368},
    check_suite: {id: 9900, head_branch: "topic-90"}, pull_requests: [{number: 90}]},
  repository: {name: "widgets", owner: {login: "acme"}, full_name: "acme/widgets", default_branch: "main"},
  sender: {login: "ci", type: "Bot"}}')"

DISPATCH_E2E_NATS_URLS="$nats_url" DISPATCH_TEST_CI_RECONCILE_INTERVAL=20s DISPATCH_TEST_CI_RECONCILE_AT_START=1 \
  boot_server setup process-1 "$server_bin"
for number in 90 91 92 93 94 95 96; do
  psql_run setup "stage the open row of $repo#$number" -v repo="$repo" -v number="$number" -v sha="${sha[$number]}" <<'SQL'
insert into pull_request_heads
  (repo, number, head_sha, state, head_ref, base_ref, attribution_source, title, attribution_rule,
   url, event_at, checked_at)
values (:'repo', :'number', :'sha', 'open', 'topic-' || :'number', 'main', 'none', 'the CI reconcile driver', 14,
  'https://github.com/' || :'repo' || '/pull/' || :'number', now() - interval '1 hour', now());
SQL
done
pass setup "staged the seven open rows of $repo, each event an hour ago"


waited=0
while [[ "$waited" -lt 180 ]]; do
  read_requests
  all_read=1
  for number in 91 92 93 94 95 96; do
    got="$(reads "$number")"
    [[ "$got" =~ ^[0-9]+$ && "$got" -ge 1 ]] || all_read=0
  done
  counted=$(($(sum_field "$work/process-1.log" heads_answered) + $(sum_field "$work/process-1.log" heads_waiting)))
  [[ "$all_read" == 1 && "$counted" -ge 6 ]] && break
  sleep 1
  waited=$((waited + 1))
done
printf '%s: process 1 read the heads in %s s\n' "$driver" "$waited"
read_requests

begin beside-marking-listener
[[ "$(reads 90)" == 0 && "$(stamp 90)" == "${sha[90]}|"* ]] ||
  miss carried-no-read "H0 has $(reads 90) reads and the stamp $(stamp 90), want 0 reads and ci_read_sha ${sha[90]}"
pass_count="$(pass_lines "$work/process-1.log" | wc -l)"
unmarked="$(pass_lines "$work/process-1.log" | grep -cv -E '(^| )listener_marks=true( |$)' || true)"
[[ "$pass_count" -ge 1 && "$unmarked" == 0 ]] ||
  miss marks "$unmarked of process 1's $pass_count pass lines do not read listener_marks=true"
finish

want_stamped() {
  local got seconds
  got="$(stamp "$1")"
  seconds="${got#*|}"
  [[ "$(reads "$1")" == 1 ]] || miss stamped "H$(($1 - 90)) has $(reads "$1") reads, want 1"
  [[ "${got%%|*}" == "${sha[$1]}" ]] || miss stamped "H$(($1 - 90))'s row is $got, want ci_read_sha ${sha[$1]}"
  if [[ "${2:-}" == deadline ]] && ! { [[ "$seconds" =~ ^[0-9]+$ ]] &&
    ((seconds >= max_age_seconds - 600 && seconds <= max_age_seconds + 600)); }; then
    miss stamped "H$(($1 - 90))'s deadline is $seconds s from now, want $max_age_seconds +- 600"
  fi
}

want_unstamped() {
  local got
  got="$(stamp "$1")"
  [[ "$(reads "$1")" == 1 ]] || miss unstamped "H$(($1 - 90)) has $(reads "$1") reads, want 1"
  [[ "$got" == "|"* ]] || miss unstamped "H$(($1 - 90))'s row is $got, want a stored row with no ci_read_sha"
}

want_reads() {
  local assertion="$1" before="$2" more="$3" what="$4" number earlier now
  shift 4
  for number in "$@"; do
    earlier="$(reads_in "$before" "$number")"
    now="$(reads "$number")"
    if [[ ! "$earlier" =~ ^[0-9]+$ || ! "$now" =~ ^[0-9]+$ ]]; then
      miss "$assertion" "the fake's counts of H$((number - 90)) could not be read: $earlier before, $now $what"
    elif [[ "$now" != $((earlier + more)) ]]; then
      miss "$assertion" "H$((number - 90)) has $now reads $what, want $((earlier + more))"
    fi
  done
}

begin named-stamped
want_stamped 91 deadline
finish

begin empty-stamped
want_stamped 92 deadline
finish

begin head-branch-stamped
want_stamped 95
finish

begin fork-waits
want_unstamped 93
grep -F 'msg="ci reconcile reads a head again later' "$work/process-1.log" 2>/dev/null | grep -qE '(^| )pr=93( |$)' ||
  miss wait-line "process 1's log holds no line ci reconcile reads a head again later naming pr=93"
finish

begin parent-pr-waits
want_unstamped 96
finish

begin running-waits
want_unstamped 94
grep -F "msg=\"ci reconcile repaired a head's CI record\"" "$work/process-1.log" 2>/dev/null | grep -qE '(^| )pr=94( |$)' ||
  miss recorded "process 1's log holds no line ci reconcile repaired a head's CI record naming pr=94"
finish

pass_totals() {
  printf '%s %s %s %s %s' "$(sum_field "$work/process-1.log" heads_answered)" \
    "$(sum_field "$work/process-1.log" heads_waiting)" \
    "$(count_lines "$work/process-1.log" 'msg="ci reconcile stamped a head from its read"')" \
    "$(grep -F 'msg="ci reconcile stamped a head from its read"' "$work/process-1.log" 2>/dev/null | grep -cE '(^| )answer=names_pull_request( |$)' || true)" \
    "$(grep -F 'msg="ci reconcile stamped a head from its read"' "$work/process-1.log" 2>/dev/null | grep -cE '(^| )answer=empty( |$)' || true)"
}

begin pass-line
read -r answered waiting stamped named empty <<<"$(pass_totals)"
[[ "$answered" == 3 && "$waiting" == 3 ]] ||
  miss counts "process 1's pass lines sum heads_answered=$answered and heads_waiting=$waiting, want 3 and 3"
[[ "$stamped" == 3 && "$named" == 2 && "$empty" == 1 ]] ||
  miss stamp-lines "process 1 logged $stamped stamp lines, $named answer=names_pull_request and $empty answer=empty, want 3, 2 and 1"
totals_before="$(pass_totals)"
finish

begin no-read-within-process
cp "$work/requests.json" "$work/requests-before.json"
before_passes="$(pass_lines "$work/process-1.log" | wc -l)"
wait_passes "$work/process-1.log" $((before_passes + 2)) 120
read_requests
want_reads no-reads "$work/requests-before.json" 0 "after 2 more passes" 90 91 92 93 94 95 96
[[ "$(pass_lines "$work/process-1.log" | wc -l)" -ge $((before_passes + 2)) ]] ||
  miss no-reads "process 1 logged no 2 more pass lines in 120 s"
pass_count="$(pass_lines "$work/process-1.log" | wc -l)"
unmarked="$(pass_lines "$work/process-1.log" | grep -cv -E '(^| )listener_marks=true( |$)' || true)"
[[ "$unmarked" == 0 ]] || miss marks "$unmarked of process 1's $pass_count pass lines do not read listener_marks=true"
[[ "$(pass_totals)" == "$totals_before" ]] ||
  miss counted-nothing "process 1's totals (heads_answered heads_waiting stamp-lines named empty) moved from $totals_before to $(pass_totals) in the 2 more passes"
finish
write_heads "after process 1's rows"


cp "$work/requests.json" "$work/requests-before-restart.json"
baseline_stop_pid "$server_pid"
server_pid=""
DISPATCH_E2E_NATS_URLS="$nats_url" DISPATCH_TEST_CI_RECONCILE_INTERVAL=20s DISPATCH_TEST_CI_RECONCILE_AT_START=1 \
  boot_server setup process-2 "$server_bin"
wait_passes "$work/process-2.log" 2 180

begin restart-keeps-stamps
read_requests
want_reads no-reads-after-restart "$work/requests-before-restart.json" 0 "after the restart" 90 91 92 95
[[ "$(pass_lines "$work/process-2.log" | wc -l)" -ge 2 ]] ||
  miss no-reads-after-restart "process 2 logged no 2 pass lines in 180 s"
finish

begin restart-forgets-waits
want_reads read-again "$work/requests-before-restart.json" 1 "after the restart" 93 94 96
finish
write_heads "after process 2's rows"

if [[ "${#failed_rows[@]}" -gt 0 ]]; then
  printf 'FAIL: %s %s of %s rows failed: %s\n' "$driver" "${#failed_rows[@]}" "$rows" "${failed_rows[*]}"
  exit 1
fi
pass "$driver" "complete: every row ok"
