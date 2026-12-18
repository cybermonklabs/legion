#!/usr/bin/env bash
# Drives Dispatch's CI reconcile pass end to end through the rig of ci-reconcile-reads.sh, for the
# heads a stamp from the read's answer must leave on their wait (INFRA-3663, W2-C, plan-md C3),
# and counts every GitHub request each head costs from the fake GitHub's own request log
# (`GET /__fixture/requests`, `.log`) across the first read, two more passes, the wait of
# UnrecordedRetry (10 minutes) and a process restart. The repository grants Commit statuses, so
# each read of a head is three requests: its check runs, its check suites and its combined status.
#
# It starts the fakes, natsd and the real envoy-listener as ci-reconcile-reads.sh does, posts G0's
# signed `check_run` delivery so the passes run beside a listener that marks records, boots this
# head's envoy-dispatch (or DISPATCH_E2E_SERVER_BIN's) with a CI reconcile pass every 20 s, and
# stages seven open rows of acme/gizmos, each event an hour ago:
#
#   G0 #80 marking         a completed run listing 80, whose signed delivery the listener recorded
#   G1 #81 fork            a fork's head: GitHub Actions' suite on the fork's branch `fork-topic`,
#                          its run `build` failed, no pull request listed
#   G2 #82 pending         a completed run and suite listing 82, and a commit status `pending`
#   G3 #83 other-base      a completed run listing 83 of upstream/gizmos, a suite listing nothing
#   G4 #84 named           a completed run and suite listing 84, a commit status `success`
#   G5 #85 empty           nothing
#   G6 #86 fork-pull-ref   a fork's head: GitHub Actions' suite on `fork-topic`, its run `test`
#                          failed, beside another App's suite on refs/pull/86/head holding its
#                          `pr-title` (an App that posts its check by the head's commit,
#                          cybermonklabs/legion#2784)
#
# After two more passes, GitHub changes: G1's and G6's failed jobs are rerun green, and each
# rerun's webhook, which names no pull request, is posted to the listener; G2's status ends
# `success`. The driver then waits for G1's, G2's and G3's reads on their wait, restarts the
# server, and reads the rows below. Each prints `== <row>`, then `ok <row>` or `FAIL <row> at
# <assertion>`; every row runs, and the driver exits 1 after the last where any failed.
#
#   beside-marking-listener  G0 stamped with 0 reads; every pass line reads listener_marks=true
#   first-read               G1-G5 each read once, 3 requests each in the log; G4 and G5 stamped
#                            with a deadline 7 d +- 10 min on, their stamp lines answer
#                            names_pull_request and empty; G1, G2 and G3 unstamped, each with its
#                            `reads a head again later` line and no stamp line
#   two-passes               2 more pass lines: no request for G1-G6 in the log
#   fork-read-on-wait        G1 read once more after its wait, 3 requests, and that read repaired
#                            its record (the green rerun): only Dispatch's reads change it
#   pending-read-on-wait     G2 read once more after its wait, and, its status ended, stamped then
#   other-base-read-on-wait  G3 read once more after its wait, still unstamped
#   stamped-not-read         G4 and G5: no request after the first read
#   restart                  after a restart and 2 pass lines: G1 and G3 read once more each (3
#                            requests), G2, G4 and G5 none
#   request-counts           the log's requests by head and window, against the expected matrix
#                            (G0 none, G1 3/0/3/3, G2 3/0/3/0, G3 3/0/3/3, G4 3/0/0/0, G5 3/0/0/0)
#   fork-pull-ref-waits      G6, as any fork head (C3): unstamped after its first read, read again
#                            on its wait, that read repaired its record (the green rerun no webhook
#                            names), and read once more after the restart: 3/0/3/3
#
# Inputs: DATABASE_URL (an empty database on this machine that the run created and may drop),
# optionally DISPATCH_E2E_SERVER_BIN (default $TMPDIR/bin/envoy-dispatch) and
# CI_RECONCILE_WAITS_EVIDENCE_DIR, which gets requests-<window>.json, heads.txt and the logs.

# shellcheck disable=SC2016 # the single-quoted jq filters and SQL name jq and psql variables
set -euo pipefail
set +x

# shellcheck source-path=SCRIPTDIR source=lib-processes.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-processes.sh"
require_env DATABASE_URL
require_commands bun curl go jq openssl psql python3

readonly driver=ci-reconcile-waits.sh
# shellcheck disable=SC2153,SC2031 # the caller's DATABASE_URL, checked by name above
readonly database_url="$DATABASE_URL"
require_local_database
require_server_bin
readonly evidence="${CI_RECONCILE_WAITS_EVIDENCE_DIR:-}"
readonly repo=acme/gizmos
declare -A sha
for number in 80 81 82 83 84 85 86; do
  sha[$number]="$(printf 'acce55%034x' "$number")"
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
}

# snapshot NAME: the fake's GET /__fixture/requests in $work/requests-NAME.json (and the evidence).
# Where the fake does not answer 200 with its log, the file holds no log, and every count read from
# it is `unread`, never 0.
snapshot() {
  local status file="$work/requests-$1.json"
  status="$(curl -sS --max-time 10 -o "$file" -w '%{http_code}' \
    "http://127.0.0.1:$github_port/__fixture/requests" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
  if [[ "$status" != 200 ]] || ! jq -e '(.log | type == "array") and .log_dropped == 0' "$file" >/dev/null 2>&1; then
    jq -n --arg status "$status" '{unreadable: $status}' >"$file"
  fi
  [[ -z "$evidence" ]] || cp "$file" "$evidence/requests-$1.json"
}

# requests_of NAME N: the requests of head N's three reads (check runs, check suites, combined
# status) in snapshot NAME's log, or `unread`.
requests_of() {
  jq -r --arg key "$repo@${sha[$2]}" '
    if (.log | type) == "array" then
      [.log[] | select(.key == $key and (.route == "check_runs" or .route == "check_suites" or .route == "commit_status"))] | length | tostring
    else "unread" end' "$work/requests-$1.json"
}

# all_requests NAME: every request in snapshot NAME's log, or `unread`.
all_requests() {
  jq -r 'if (.log | type) == "array" then .log | length | tostring else "unread" end' "$work/requests-$1.json"
}

# window FROM TO N: head N's requests between snapshots FROM and TO, or `unread`.
window() {
  local from to
  from="$(requests_of "$1" "$3")"
  to="$(requests_of "$2" "$3")"
  if [[ "$from" =~ ^[0-9]+$ && "$to" =~ ^[0-9]+$ ]]; then printf '%s' $((to - from)); else printf 'unread'; fi
}

# reads N: the check-runs reads of head N's commit in the fake's live counts, or `unread`.
reads() {
  curl -sS --max-time 10 "http://127.0.0.1:$github_port/__fixture/requests" 2>/dev/null |
    jq -r --arg repo "$repo" --arg sha "${sha[$1]}" \
      'if (.check_runs | type) == "object" then (.check_runs[$repo][$sha] // 0 | tostring) else "unread" end' 2>/dev/null ||
    printf 'unread'
}

# stamp N: head N's row as `<ci_read_sha>|<seconds to ci_record_expires_at>`, or `absent`.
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

wait_passes() {
  local waited=0
  while [[ "$(pass_lines "$1" | wc -l)" -lt "$2" && "$waited" -lt "$3" ]]; do
    sleep 1
    waited=$((waited + 1))
  done
}

# line_for LOG MSG N: whether LOG holds a line whose msg starts MSG and that names pr=N.
line_for() {
  grep -F "msg=\"$2" "$1" 2>/dev/null | grep -qE "(^| )pr=$3( |$)"
}

# repairs LOG N: how many `ci reconcile repaired a head's CI record` lines of LOG name pr=N. The first
# read of a head with no record writes one too, so a later read that repaired the record makes two.
repairs() {
  grep -F "msg=\"ci reconcile repaired a head's CI record\"" "$1" 2>/dev/null | grep -cE "(^| )pr=$2( |$)" || true
}

# stamp_answer LOG N: the answer= of LOG's stamp lines naming pr=N, space-separated, or empty.
stamp_answer() {
  grep -F 'msg="ci reconcile stamped a head from its read"' "$1" 2>/dev/null | grep -E "(^| )pr=$2( |$)" |
    sed -nE 's/.*(^| )answer=([a-z_]+)( |$).*/\2/p' | tr '\n' ' ' | sed 's/ $//'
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

# ci_of PHASE: acme/gizmos's CI as GitHub holds it `before` or `after` the reruns and the status's
# end, as a JSON object of the three maps a PATCH replaces.
ci_of() {
  jq -n --arg phase "$1" \
    --arg g0 "${sha[80]}" --arg g1 "${sha[81]}" --arg g2 "${sha[82]}" --arg g3 "${sha[83]}" \
    --arg g4 "${sha[84]}" --arg g6 "${sha[86]}" '
  def done($id; $name; $suite; $conclusion): {id: $id, name: $name, status: "completed", conclusion: $conclusion,
    check_suite_id: $suite, started_at: "2026-12-01T00:00:00Z", completed_at: "2026-12-01T00:05:00Z"};
  def suite($id; $conclusion): {id: $id, status: "completed", conclusion: $conclusion, latest_check_runs_count: 1,
    updated_at: "2026-12-01T00:05:00Z"};
  ($phase == "after") as $after |
  {
    check_runs: {
      ($g0): [done(8001; "ci-ok"; 8010; "success") + {pull_requests: [80]}],
      ($g1): [if $after then done(8102; "build"; 8110; "success") else done(8101; "build"; 8110; "failure") end],
      ($g2): [done(8201; "ci-ok"; 8210; "success") + {pull_requests: [82]}],
      ($g3): [done(8301; "ci-ok"; 8310; "success") + {pull_requests: [83], pull_requests_base: "upstream/gizmos"}],
      ($g4): [done(8401; "ci-ok"; 8410; "success") + {pull_requests: [84]}],
      ($g6): [if $after then done(8603; "test"; 8610; "success") else done(8601; "test"; 8610; "failure") end,
              done(8602; "pr-title"; 8620; "success") + {app_id: 777}]
    },
    check_suites: {
      ($g1): [suite(8110; if $after then "success" else "failure" end) + {head_branch: "fork-topic"}],
      ($g2): [suite(8210; "success") + {pull_requests: [82]}],
      ($g3): [suite(8310; "success") + {head_branch: "topic-83"}],
      ($g4): [suite(8410; "success") + {pull_requests: [84]}],
      ($g6): [suite(8610; if $after then "success" else "failure" end) + {head_branch: "fork-topic"},
              suite(8620; "success") + {app_id: 777, head_branch: "refs/pull/86/head"}]
    },
    commit_statuses: {
      ($g2): [{id: 1, context: "ci/legacy", state: (if $after then "success" else "pending" end)}],
      ($g4): [{id: 2, context: "ci/legacy", state: "success"}]
    }
  }'
}

# fixture METHOD PATH FILE WHAT: sends FILE to the fake's fixture route, failing setup unless 200.
fixture() {
  local status
  status="$(curl -sS --max-time 10 -o "$work/body" -w '%{http_code}' -X "$1" -H 'Content-Type: application/json' \
    --data-binary "@$3" "http://127.0.0.1:$github_port$2" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
  [[ "$status" == 200 ]] || fail setup "$4" "the fake answered $status: $(cat "$work/body" 2>/dev/null)"
  pass setup "$4"
}

# rerun_delivery N RUN NAME SUITE: the check_run delivery of head N's rerun RUN, which GitHub
# Actions sends for a fork's job: no pull request, its suite on the fork's branch.
rerun_delivery() {
  jq -cn --arg sha "${sha[$1]}" --argjson run "$2" --arg name "$3" --argjson suite "$4" '{
    action: "completed",
    check_run: {id: $run, name: $name, head_sha: $sha, status: "completed", conclusion: "success",
      started_at: "2026-12-01T01:00:00Z", completed_at: "2026-12-01T01:05:00Z",
      html_url: ("https://github.com/acme/gizmos/runs/" + ($run | tostring)), app: {id: 15368, slug: "github-actions"},
      check_suite: {id: $suite, head_branch: "fork-topic"}, pull_requests: []},
    repository: {name: "gizmos", owner: {login: "acme"}, full_name: "acme/gizmos", default_branch: "main"},
    sender: {login: "octocat", type: "User"}}'
}

# --- setup --------------------------------------------------------------------------------------

start_fakes
start_nats
start_ci_listener

ci_of before >"$work/ci-before.json"
jq --arg repo "$repo" \
  --arg g0 "${sha[80]}" --arg g1 "${sha[81]}" --arg g2 "${sha[82]}" --arg g3 "${sha[83]}" \
  --arg g4 "${sha[84]}" --arg g5 "${sha[85]}" --arg g6 "${sha[86]}" '
  {($repo): ({
    installation_id: 1, contents: "read", pull_requests: "read", statuses: "read",
    pulls: {
      "80": {head_sha: $g0, state: "open", title: "marking"},
      "81": {head_sha: $g1, state: "open", title: "fork", head_repo: "fork-owner/gizmos"},
      "82": {head_sha: $g2, state: "open", title: "pending"},
      "83": {head_sha: $g3, state: "open", title: "other-base"},
      "84": {head_sha: $g4, state: "open", title: "named"},
      "85": {head_sha: $g5, state: "open", title: "empty"},
      "86": {head_sha: $g6, state: "open", title: "fork-pull-ref", head_repo: "fork-owner/gizmos"}
    }
  } + .)}' "$work/ci-before.json" >"$work/seed.json"
fixture PUT /__fixture/repos "$work/seed.json" "seeded the fake GitHub with $repo's seven heads, Commit statuses granted"

post_github_webhook check_run g0-ci-ok "$(jq -cn --arg sha "${sha[80]}" '{
  action: "completed",
  check_run: {id: 8001, name: "ci-ok", head_sha: $sha, status: "completed", conclusion: "success",
    started_at: "2026-12-01T00:00:00Z", completed_at: "2026-12-01T00:05:00Z",
    html_url: "https://github.com/acme/gizmos/runs/8001", app: {id: 15368},
    check_suite: {id: 8010, head_branch: "topic-80"}, pull_requests: [{number: 80}]},
  repository: {name: "gizmos", owner: {login: "acme"}, full_name: "acme/gizmos", default_branch: "main"},
  sender: {login: "ci", type: "Bot"}}')"

DISPATCH_E2E_NATS_URLS="$nats_url" DISPATCH_TEST_CI_RECONCILE_INTERVAL=20s DISPATCH_TEST_CI_RECONCILE_AT_START=1 \
  boot_server setup process-1 "$server_bin"
for number in 80 81 82 83 84 85 86; do
  psql_run setup "stage the open row of $repo#$number" -v repo="$repo" -v number="$number" -v sha="${sha[$number]}" <<'SQL'
insert into pull_request_heads
  (repo, number, head_sha, state, head_ref, base_ref, attribution_source, title, attribution_rule,
   url, event_at, checked_at)
values (:'repo', :'number', :'sha', 'open', 'topic-' || :'number', 'main', 'none', 'the CI reconcile waits driver', 14,
  'https://github.com/' || :'repo' || '/pull/' || :'number', now() - interval '1 hour', now());
SQL
done
pass setup "staged the seven open rows of $repo, each event an hour ago"

# --- process 1: the first read ------------------------------------------------------------------

waited=0
while [[ "$waited" -lt 180 ]]; do
  all_read=1
  for number in 81 82 83 84 85 86; do
    got="$(reads "$number")"
    [[ "$got" =~ ^[0-9]+$ && "$got" -ge 1 ]] || all_read=0
  done
  counted=$(($(sum_field "$work/process-1.log" heads_answered) + $(sum_field "$work/process-1.log" heads_waiting)))
  [[ "$all_read" == 1 && "$counted" -ge 6 ]] && break
  sleep 1
  waited=$((waited + 1))
done
printf '%s: process 1 read the heads in %s s\n' "$driver" "$waited"
snapshot first
first_read_at=$SECONDS

begin beside-marking-listener
[[ "$(reads 80)" == 0 && "$(stamp 80)" == "${sha[80]}|"* ]] ||
  miss carried-no-read "G0 has $(reads 80) reads and the stamp $(stamp 80), want 0 reads and ci_read_sha ${sha[80]}"
unmarked="$(pass_lines "$work/process-1.log" | grep -cv -E '(^| )listener_marks=true( |$)' || true)"
[[ "$(pass_lines "$work/process-1.log" | wc -l)" -ge 1 && "$unmarked" == 0 ]] ||
  miss marks "$unmarked of process 1's pass lines do not read listener_marks=true"
finish

begin first-read
for number in 81 82 83 84 85; do
  got="$(requests_of first "$number")"
  [[ "$got" == 3 ]] || miss requests "G$((number - 80)) sent $got requests at its first read, want 3 (check runs, check suites, combined status)"
done
for number in 84 85; do
  got="$(stamp "$number")"
  seconds="${got#*|}"
  if ! [[ "${got%%|*}" == "${sha[$number]}" && "$seconds" =~ ^[0-9]+$ ]] ||
    ((seconds < max_age_seconds - 600 || seconds > max_age_seconds + 600)); then
    miss stamped "G$((number - 80))'s row is $got, want ci_read_sha ${sha[$number]} and a deadline $max_age_seconds +- 600 s on"
  fi
done
[[ "$(stamp_answer "$work/process-1.log" 84)" == names_pull_request ]] ||
  miss stamp-lines "G4's stamp lines answer '$(stamp_answer "$work/process-1.log" 84)', want one names_pull_request"
[[ "$(stamp_answer "$work/process-1.log" 85)" == empty ]] ||
  miss stamp-lines "G5's stamp lines answer '$(stamp_answer "$work/process-1.log" 85)', want one empty"
for number in 81 82 83; do
  [[ "$(stamp "$number")" == "|"* ]] || miss unstamped "G$((number - 80))'s row is $(stamp "$number"), want no ci_read_sha"
  line_for "$work/process-1.log" "ci reconcile reads a head again later" "$number" ||
    miss wait-line "process 1 logged no 'reads a head again later' line naming pr=$number"
  [[ -z "$(stamp_answer "$work/process-1.log" "$number")" ]] ||
    miss unstamped "process 1 logged a stamp line for pr=$number: $(stamp_answer "$work/process-1.log" "$number")"
done
finish
write_heads "after the first read"

begin two-passes
before_passes="$(pass_lines "$work/process-1.log" | wc -l)"
wait_passes "$work/process-1.log" $((before_passes + 2)) 120
snapshot passes
[[ "$(pass_lines "$work/process-1.log" | wc -l)" -ge $((before_passes + 2)) ]] ||
  miss requests "process 1 logged no 2 more pass lines in 120 s"
for number in 80 81 82 83 84 85 86; do
  got="$(window first passes "$number")"
  [[ "$got" == 0 ]] || miss requests "G$((number - 80)) sent $got requests in the 2 passes after its first read, want 0"
done
finish

# GitHub changes: G1's and G6's jobs are rerun green, and G2's status ends.
ci_of after >"$work/ci-after.json"
fixture PATCH "/__fixture/repos/$repo" "$work/ci-after.json" "GitHub holds G1's and G6's green reruns and G2's status ended"
post_github_webhook check_run g1-rerun "$(rerun_delivery 81 8102 build 8110)"
post_github_webhook check_run g6-rerun "$(rerun_delivery 86 8603 test 8610)"
printf '%s: the listener on the reruns:\n' "$driver"
grep -E 'g1-rerun|g6-rerun' "$work/listener.log" 2>/dev/null | sed 's/^/  /' || printf '  (no line names either delivery)\n'

# --- process 1: the wait ------------------------------------------------------------------------

waited=0
while [[ "$waited" -lt 900 ]]; do
  again=1
  for number in 81 82 83; do
    got="$(reads "$number")"
    [[ "$got" =~ ^[0-9]+$ && "$got" -ge 2 ]] || again=0
  done
  [[ "$again" == 1 ]] && break
  sleep 5
  waited=$((waited + 5))
done
before_passes="$(pass_lines "$work/process-1.log" | wc -l)"
wait_passes "$work/process-1.log" $((before_passes + 1)) 60
printf '%s: G1, G2 and G3 were read again %s s after their first read\n' "$driver" $((SECONDS - first_read_at))
snapshot wait

begin fork-read-on-wait
[[ "$(window passes wait 81)" == 3 ]] || miss read-again "G1 sent $(window passes wait 81) requests on its wait, want 3"
[[ "$(repairs "$work/process-1.log" 81)" -ge 2 ]] ||
  miss repaired "process 1 logged $(repairs "$work/process-1.log" 81) 'repaired a head's CI record' lines naming pr=81, want 2 (the first read's and the one on its wait): its read did not bring the rerun"
[[ "$(stamp 81)" == "|"* ]] || miss unstamped "G1's row is $(stamp 81), want no ci_read_sha"
finish

begin pending-read-on-wait
[[ "$(window passes wait 82)" == 3 ]] || miss read-again "G2 sent $(window passes wait 82) requests on its wait, want 3"
[[ "$(stamp 82)" == "${sha[82]}|"* ]] || miss stamped "G2's row is $(stamp 82), want ci_read_sha ${sha[82]} once its status ended"
[[ "$(stamp_answer "$work/process-1.log" 82)" == names_pull_request ]] ||
  miss stamped "G2's stamp lines answer '$(stamp_answer "$work/process-1.log" 82)', want one names_pull_request"
finish

begin other-base-read-on-wait
[[ "$(window passes wait 83)" == 3 ]] || miss read-again "G3 sent $(window passes wait 83) requests on its wait, want 3"
[[ "$(stamp 83)" == "|"* ]] || miss unstamped "G3's row is $(stamp 83), want no ci_read_sha"
[[ -z "$(stamp_answer "$work/process-1.log" 83)" ]] || miss unstamped "process 1 logged a stamp line for pr=83"
finish

begin stamped-not-read
for number in 84 85; do
  [[ "$(window first wait "$number")" == 0 ]] ||
    miss no-reads "G$((number - 80)) sent $(window first wait "$number") requests after its first read, want 0"
done
finish
write_heads "after process 1's wait"

# --- process 2: a restart -----------------------------------------------------------------------

baseline_stop_pid "$server_pid"
server_pid=""
DISPATCH_E2E_NATS_URLS="$nats_url" DISPATCH_TEST_CI_RECONCILE_INTERVAL=20s DISPATCH_TEST_CI_RECONCILE_AT_START=1 \
  boot_server setup process-2 "$server_bin"
wait_passes "$work/process-2.log" 2 180
snapshot restart

begin restart
[[ "$(pass_lines "$work/process-2.log" | wc -l)" -ge 2 ]] || miss reads "process 2 logged no 2 pass lines in 180 s"
for number in 81 83; do
  [[ "$(window wait restart "$number")" == 3 ]] ||
    miss read-again "G$((number - 80)) sent $(window wait restart "$number") requests after the restart, want 3"
done
for number in 82 84 85; do
  [[ "$(window wait restart "$number")" == 0 ]] ||
    miss no-reads "G$((number - 80)) sent $(window wait restart "$number") requests after the restart, want 0"
done
finish
write_heads "after process 2's passes"

begin request-counts
declare -A want=([80]="0 0 0 0" [81]="3 0 3 3" [82]="3 0 3 0" [83]="3 0 3 3" [84]="3 0 0 0" [85]="3 0 0 0" [86]="3 0 3 3")
printf '  %-6s %-14s %6s %6s %6s %6s   %s\n' head row first passes wait restart want
for number in 80 81 82 83 84 85 86; do
  read -r first passes wait restart <<<"$(requests_of first "$number") $(window first passes "$number") $(window passes wait "$number") $(window wait restart "$number")"
  got="$first $passes $wait $restart"
  printf '  G%-5s #%-13s %6s %6s %6s %6s   %s\n' $((number - 80)) "$number" "$first" "$passes" "$wait" "$restart" "${want[$number]}"
  [[ "$number" == 86 || "$got" == "${want[$number]}" ]] ||
    miss matrix "G$((number - 80)) sent $got requests (first, passes, wait, restart), want ${want[$number]}"
done
printf '  every request the fake answered, all routes: %s by the first read, %s by the 2 passes, %s by the wait, %s by the restart\n' \
  "$(all_requests first)" "$(all_requests passes)" "$(all_requests wait)" "$(all_requests restart)"
finish

begin fork-pull-ref-waits
got="$(requests_of first 86) $(window first passes 86) $(window passes wait 86) $(window wait restart 86)"
[[ "$got" == "${want[86]}" ]] ||
  miss requests "G6 sent $got requests (first, passes, wait, restart), want ${want[86]}: a fork head's rerun reaches its record only by Dispatch's read"
[[ -z "$(stamp_answer "$work/process-1.log" 86)" ]] ||
  miss unstamped "process 1 stamped G6 from its read (answer=$(stamp_answer "$work/process-1.log" 86)), though GitHub Actions' suite on its fork's branch names no pull request"
[[ "$(repairs "$work/process-1.log" 86)" -ge 2 ]] ||
  miss repaired "process 1 logged $(repairs "$work/process-1.log" 86) 'repaired a head's CI record' lines naming pr=86, want 2 (the first read's and the one on its wait): the green rerun never reached its record"
finish

if [[ "${#failed_rows[@]}" -gt 0 ]]; then
  printf 'FAIL: %s %s of %s rows failed: %s\n' "$driver" "${#failed_rows[@]}" "$rows" "${failed_rows[*]}"
  exit 1
fi
pass "$driver" "complete: every row ok"
