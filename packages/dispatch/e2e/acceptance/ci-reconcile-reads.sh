#!/usr/bin/env bash
# Drives Dispatch's CI reconcile pass end to end as an operator reads it (INFRA-3663, W2-C): the
# deployed envoy-dispatch's `ci reconcile pass` lines and the GitHub requests it sends for each
# head, beside the real GitHub webhook listener, which marks the records it writes, across a real
# process restart. It starts, each on a port the kernel or the OS chooses:
#
#   - the two fakes run-server.sh needs, e2e/fake-envoy.ts and e2e/fake-github.ts, the GitHub
#     stand-in that answers each head's check runs and check suites and counts each check-runs read
#     by commit (GET /__fixture/requests);
#   - packages/envoy's natsd, a NATS server with JetStream (lib-processes.sh's start_nats);
#   - the real envoy-listener over that NATS (start_ci_listener), healthy before it takes H0's signed
#     `check_run` delivery, which writes H0's record with the webhook mark, so Dispatch's passes run
#     beside a listener that marks records;
#   - this head's envoy-dispatch (or DISPATCH_E2E_SERVER_BIN's) through run-server.sh, with that
#     NATS and a CI reconcile pass every 20 s from its start (DISPATCH_TEST_CI_RECONCILE_INTERVAL,
#     DISPATCH_TEST_CI_RECONCILE_AT_START), over the run's empty database, which it migrates.
#
# It then stages seven open rows of pull_request_heads with psql, as `ci-check.sh` stages a head,
# each event an hour ago (past UnreadGrace) and checked now (so the delivery reconcile reads none),
# one head each, as the fake answers it:
#
#   H0 #90 marking      a completed run listing 90, whose signed delivery the listener recorded
#   H1 #91 named        a completed run and a completed GitHub Actions suite, each listing 91
#   H2 #92 empty        nothing
#   H3 #93 fork         a completed run and suite listing no pull request (the pull request's head
#                       is fork-owner/widgets)
#   H4 #94 running      an in_progress run listing 94
#   H5 #95 head-branch  a completed run listing nothing, a completed suite on refs/pull/95/head
#   H6 #96 parent-pr    no run, two completed suites of another App on legion/topic-96, each
#                       listing 96 of upstream/widgets: what GitHub answered for the stored row
#                       cybermonklabs/oh-my-pi#22415, a parent repository's pull request
#
# Each row below prints `== <row>`, then `ok <row>`, or `FAIL <row> at <assertion>` with a line
# for each assertion that failed. Every row runs, whatever an earlier row did, and the driver exits
# 1 after the last row where any row failed. "Reads of Hn" is the fake's count of check-runs reads
# of Hn's commit (`.check_runs["acme/widgets"]["<sha>"]`); a head's stamp is its row's ci_read_sha,
# ci_record_expires_at, and ci_record_expires_at - now().
#
#   beside-marking-listener  H0 is stamped with 0 reads (carried-no-read); every pass line of
#                            process 1 reads listener_marks=true (marks)
#   named-stamped            H1: 1 read, ci_read_sha = H1, a deadline 7 d +- 10 min on (stamped)
#   empty-stamped            H2: 1 read, stamped, a deadline 7 d +- 10 min on (stamped)
#   head-branch-stamped      H5: 1 read, stamped (stamped)
#   fork-waits               H3: 1 read, ci_read_sha null (unstamped); process 1's log holds `ci
#                            reconcile reads a head again later` naming pr=93 (wait-line)
#   parent-pr-waits          H6: 1 read, ci_read_sha null (unstamped)
#   running-waits            H4: 1 read, ci_read_sha null (unstamped); process 1's log holds `ci
#                            reconcile repaired a head's CI record` naming pr=94 (recorded)
#   pass-line                over process 1's pass lines, sum(heads_answered) = 3 and
#                            sum(heads_waiting) = 3 (counts); 3 lines `ci reconcile stamped a head
#                            from its read`, 2 with answer=names_pull_request and 1 with
#                            answer=empty (stamp-lines)
#   no-read-within-process   after 2 more pass lines of process 1, H0-H6 reads unchanged (no-reads)
#   restart-keeps-stamps     process 1 stopped and process 2 booted the same way; after 2 pass
#                            lines of process 2, H0, H1, H2 and H5 reads unchanged
#                            (no-reads-after-restart)
#   restart-forgets-waits    the control: H3, H4 and H6 each read exactly once more (read-again),
#                            which shows the instrument sees a read after a restart
#
# Inputs: DATABASE_URL (an empty database on this machine that the run created and may drop; the
# server migrates it and this driver reads and writes its rows), and optionally
# DISPATCH_E2E_SERVER_BIN (the envoy-dispatch to serve, default $TMPDIR/bin/envoy-dispatch, this
# head's build; the fakes, natsd and the listener are always this tree's) and
# CI_RECONCILE_READS_EVIDENCE_DIR, which gets `requests-<row>.json` (the fake's GET
# /__fixture/requests after each row), `heads.txt` (the seven rows after process 1's rows and
# after process 2's), and process-1.log, process-2.log, listener.log and nats.log. Each unmet input
# is exit 2. It stops every process it started when it exits, so the run can drop its database.
#
# acceptance/README.md ("ci-reconcile-reads.sh") names the negative controls, each of which fails
# at named rows.

# shellcheck disable=SC2016 # the single-quoted jq filters and SQL name jq and psql variables
set -euo pipefail
set +x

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
# The heads of the rows, by pull request number, each a commit of its own.
declare -A sha
for number in 90 91 92 93 94 95 96; do
  sha[$number]="$(printf 'c1ec0de%033x' "$number")"
done
readonly -A sha
# The bucket's MaxAge (internal/bus/stream.go, the CI state bucket fixturebuckets makes): seven days.
readonly max_age_seconds=$((7 * 24 * 3600))

work_dir

cleanup() {
  local code=$?
  stop_processes
  if [[ -n "$evidence" ]]; then
    mkdir -p "$evidence"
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

# --- the rows' bookkeeping ----------------------------------------------------------------------

failed_rows=()
row=""
row_failure=""

# begin ROW: prints the row's line and starts its assertions.
begin() {
  row="$1"
  row_failure=""
  printf '== %s\n' "$row"
}

# miss ASSERTION OBSERVED: records that ASSERTION of the row failed, the first one naming the row.
miss() {
  [[ -n "$row_failure" ]] || row_failure="$1"
  printf '  %s: %s\n' "$1" "$2"
}

# finish: prints the row's verdict and keeps the requests the fake counted after it.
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

# read_requests: the fake's GET /__fixture/requests, in $work/requests.json, or an empty object
# where it does not answer, which reads every count as 0.
read_requests() {
  curl -sS --max-time 10 -o "$work/requests.json" "http://127.0.0.1:$github_port/__fixture/requests" 2>"$work/curl" ||
    printf '{}' >"$work/requests.json"
}

# reads N: the check-runs reads of head N's commit in the last read_requests.
reads() {
  jq -r --arg repo "$repo" --arg sha "${sha[$1]}" '.check_runs[$repo][$sha] // 0' "$work/requests.json"
}

# stamp N: head N's row as `<ci_read_sha>|<seconds from now to ci_record_expires_at>`, the seconds
# `infinity` for a deadline of infinity and empty for none.
stamp() {
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -Atqc "
    select coalesce(ci_read_sha, '') || '|' || case
      when ci_record_expires_at is null then ''
      when ci_record_expires_at = 'infinity' then 'infinity'
      else extract(epoch from ci_record_expires_at - now())::bigint::text end
    from pull_request_heads where repo = '$repo' and number = $1" 2>"$work/psql" ||
    printf 'psql failed: %s' "$(<"$work/psql")"
}

# pass_lines LOG: every `ci reconcile pass` line of LOG.
pass_lines() {
  grep -F 'msg="ci reconcile pass"' "$1" 2>/dev/null || true
}

# sum_field LOG FIELD: the sum of FIELD, read as a whole word, over LOG's pass lines; a line that
# lacks FIELD adds nothing.
sum_field() {
  local total=0 line pattern="(^| )$2=([0-9]+)( |$)"
  while IFS= read -r line; do
    [[ "$line" =~ $pattern ]] && total=$((total + BASH_REMATCH[2]))
  done < <(pass_lines "$1")
  printf '%s' "$total"
}

# count_lines LOG TEXT: how many lines of LOG hold TEXT.
count_lines() {
  grep -cF -- "$2" "$1" 2>/dev/null || true
}

# wait_passes LOG COUNT LIMIT: waits, polling each second for at most LIMIT seconds, until LOG holds
# at least COUNT pass lines.
wait_passes() {
  local waited=0
  while [[ "$(pass_lines "$1" | wc -l)" -lt "$2" && "$waited" -lt "$3" ]]; do
    sleep 1
    waited=$((waited + 1))
  done
}

# write_heads WHEN: appends the seven rows as they stand, WHEN, to the evidence's heads.txt.
write_heads() {
  [[ -n "$evidence" ]] || return 0
  mkdir -p "$evidence"
  {
    printf '# %s\n' "$1"
    env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -Atqc "
      select number, head_sha, coalesce(ci_read_sha, ''), coalesce(ci_record_expires_at::text, '')
      from pull_request_heads where repo = '$repo' order by number" 2>&1
  } >>"$evidence/heads.txt"
}

# --- setup --------------------------------------------------------------------------------------

start_fakes
start_nats
start_ci_listener

# The repository: no Commit statuses granted, so no read lists statuses. Seven open pull requests,
# #93's head in a fork, and one head's CI each.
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

# H0's signed check_run delivery, which the listener writes into H0's record with the webhook mark.
# The listener needs the run's head_sha, id and name (contracts.GithubCIObservation).
post_github_webhook check_run h0-ci-ok "$(jq -cn --arg sha "${sha[90]}" '{
  action: "completed",
  check_run: {id: 9001, name: "ci-ok", head_sha: $sha, status: "completed", conclusion: "success",
    started_at: "2026-12-01T00:00:00Z", completed_at: "2026-12-01T00:05:00Z",
    html_url: "https://github.com/acme/widgets/runs/9001", app: {id: 15368},
    check_suite: {id: 9900, head_branch: "topic-90"}, pull_requests: [{number: 90}]},
  repository: {name: "widgets", owner: {login: "acme"}, full_name: "acme/widgets", default_branch: "main"},
  sender: {login: "ci", type: "Bot"}}')"

# Process 1 migrates the run's empty database as it boots, so the rows are staged once it serves:
# its first pass, at its start, may find none, and the pass 20 s on takes them up.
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

# --- process 1 ----------------------------------------------------------------------------------

# Process 1's passes, until each of H1-H6 has one read and the pass that read them has logged its
# line, polled each second for at most 180 s.
waited=0
while [[ "$waited" -lt 180 ]]; do
  read_requests
  all_read=1
  for number in 91 92 93 94 95 96; do
    [[ "$(reads "$number")" -ge 1 ]] || all_read=0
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

# want_stamped N [deadline]: head N has 1 read and its row is stamped at its commit; with
# `deadline`, its deadline is 7 days on, give or take 10 minutes.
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

# want_unstamped N: head N has 1 read and its row has no ci_read_sha.
want_unstamped() {
  local got
  got="$(stamp "$1")"
  [[ "$(reads "$1")" == 1 ]] || miss unstamped "H$(($1 - 90)) has $(reads "$1") reads, want 1"
  [[ "${got%%|*}" == "" ]] || miss unstamped "H$(($1 - 90))'s row is $got, want no ci_read_sha"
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

begin pass-line
answered="$(sum_field "$work/process-1.log" heads_answered)"
waiting="$(sum_field "$work/process-1.log" heads_waiting)"
[[ "$answered" == 3 && "$waiting" == 3 ]] ||
  miss counts "process 1's pass lines sum heads_answered=$answered and heads_waiting=$waiting, want 3 and 3"
stamped_total="$(count_lines "$work/process-1.log" 'msg="ci reconcile stamped a head from its read"')"
stamped_named="$(grep -F 'msg="ci reconcile stamped a head from its read"' "$work/process-1.log" 2>/dev/null | grep -cE '(^| )answer=names_pull_request( |$)' || true)"
stamped_empty="$(grep -F 'msg="ci reconcile stamped a head from its read"' "$work/process-1.log" 2>/dev/null | grep -cE '(^| )answer=empty( |$)' || true)"
[[ "$stamped_total" == 3 && "$stamped_named" == 2 && "$stamped_empty" == 1 ]] ||
  miss stamp-lines "process 1 logged $stamped_total stamp lines, $stamped_named answer=names_pull_request and $stamped_empty answer=empty, want 3, 2 and 1"
finish

begin no-read-within-process
cp "$work/requests.json" "$work/requests-before.json"
before_passes="$(pass_lines "$work/process-1.log" | wc -l)"
wait_passes "$work/process-1.log" $((before_passes + 2)) 120
read_requests
for number in 90 91 92 93 94 95 96; do
  then_reads="$(jq -r --arg repo "$repo" --arg sha "${sha[$number]}" '.check_runs[$repo][$sha] // 0' "$work/requests-before.json")"
  [[ "$(reads "$number")" == "$then_reads" ]] ||
    miss no-reads "H$((number - 90)) has $(reads "$number") reads after 2 more passes, want $then_reads"
done
[[ "$(pass_lines "$work/process-1.log" | wc -l)" -ge $((before_passes + 2)) ]] ||
  miss no-reads "process 1 logged no 2 more pass lines in 120 s"
finish
write_heads "after process 1's rows"

# --- process 2: a restart -----------------------------------------------------------------------

cp "$work/requests.json" "$work/requests-before-restart.json"
baseline_stop_pid "$server_pid"
server_pid=""
DISPATCH_E2E_NATS_URLS="$nats_url" DISPATCH_TEST_CI_RECONCILE_INTERVAL=20s DISPATCH_TEST_CI_RECONCILE_AT_START=1 \
  boot_server setup process-2 "$server_bin"
wait_passes "$work/process-2.log" 2 180

begin restart-keeps-stamps
read_requests
for number in 90 91 92 95; do
  then_reads="$(jq -r --arg repo "$repo" --arg sha "${sha[$number]}" '.check_runs[$repo][$sha] // 0' "$work/requests-before-restart.json")"
  [[ "$(reads "$number")" == "$then_reads" ]] ||
    miss no-reads-after-restart "H$((number - 90)) has $(reads "$number") reads after the restart, want $then_reads"
done
[[ "$(pass_lines "$work/process-2.log" | wc -l)" -ge 2 ]] ||
  miss no-reads-after-restart "process 2 logged no 2 pass lines in 180 s"
finish

begin restart-forgets-waits
for number in 93 94 96; do
  then_reads="$(jq -r --arg repo "$repo" --arg sha "${sha[$number]}" '.check_runs[$repo][$sha] // 0' "$work/requests-before-restart.json")"
  [[ "$(reads "$number")" == $((then_reads + 1)) ]] ||
    miss read-again "H$((number - 90)) has $(reads "$number") reads after the restart, want $((then_reads + 1))"
done
finish
write_heads "after process 2's rows"

if [[ "${#failed_rows[@]}" -gt 0 ]]; then
  printf 'FAIL: %s %s of 11 rows failed: %s\n' "$driver" "${#failed_rows[@]}" "${failed_rows[*]}"
  exit 1
fi
pass "$driver" "complete: every row ok"
