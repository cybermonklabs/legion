#!/usr/bin/env bash
# Drives the pull request of a fork's parent through one whole Dispatch process (dispatch://INFRA-3663,
# W2-F): a real envoy-dispatch learns the parent's pull request from the fork's commit, keeps it
# under the parent's own repository with the fork it was read through (`read_via`), shows a pass
# recorded at the fork's commit standing at it, reads it on a timer with the fork's installation
# token, closes it once GitHub says it merged, and moves a row stored under the fork, as the release
# before stored such rows, to the parent's key.
#
# It starts one Dispatch server over an empty database of the run's own, which the server migrates
# at boot, with e2e/run-server.sh (lib-processes.sh's boot_server), on a port the kernel chooses, and
# the two fakes run-server.sh needs - e2e/fake-envoy.ts and e2e/fake-github.ts - each on a port the
# OS chooses; no secrets broker, which nothing here reads. The server runs with
# DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=3s and DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY=10s:
# a delivery reconcile pass every 3 s, which reads an open parent's pull request once 10 s have
# passed since its last read. It stops every process it started when it exits, also when a check
# fails, so the run can drop its database after it.
#
# The fake GitHub serves two repositories. acme/fork is installed (installation 1) and public, the
# issue resolves to it, and it holds the commit H1. acme-upstream/widgets is its parent: public, and
# the App is not installed on it, so its installation lookup is GitHub's 404; its pull request #7
# has its head at H1 on a branch of acme/fork, and acme/fork's read of H1's pull requests
# (`GET /repos/acme/fork/commits/H1/pulls`) names that pull request, as GitHub names a fork's
# parent's pull request. Setup: the project PPR, the issue PPR-1 resolving to acme/fork, its
# verification.md holding one ordinary before_merge check c1, and the tester role of PPR-1 for this
# run's session.
#
# Rows, each run whatever the rows before it showed:
#
#   - read-through-keys-parent: `dispatch result` records a pass of c1 at H1; the store holds pull
#     request 7 under acme-upstream/widgets alone, read via acme/fork, open, attributed to PPR-1.
#   - pass-stands-at-parent: `dispatch api --path /api/v1/issues/PPR-1/results` compares c1 with
#     {kind: pull_request, repo: acme-upstream/widgets, pull_request: 7, commit: H1} and its pass
#     stands; `dispatch results --issue PPR-1` names acme-upstream/widgets#7 on the line of that
#     head.
#   - timer-reads-with-fork-token: within 30 s the fake GitHub serves `pull` acme-upstream/widgets#7
#     at least once, and each such request carries installation 1's token, acme/fork's.
#   - metrics-caller: GET /metrics counts those calls in envoy_dispatch_github_requests_total
#     under caller="parent_pull_requests", installation="1".
#   - merged-upstream-closes: the fake answers pull request 7 merged at M1; within 30 s its row is
#     merged at M1, still read via acme/fork and attributed to PPR-1, branch_commits holds M1 on
#     acme-upstream/widgets's main, and the results read names the head merged.
#   - no-read-after-close: the fake served pull request 7 once since it merged, the read that
#     closed it, and still once 30 s (three periods) later.
#   - move-of-a-stored-fork-row: psql stores pull request 8 under acme/fork, open, its url the
#     parent's, read two days ago, as the release before stored such rows, and the fake answers it
#     merged with its head on acme/fork; within 30 s no row is under acme/fork, the row under
#     acme-upstream/widgets is merged and read via acme/fork, and the server's log holds
#     `"message":"dispatch delivery: a parent's pull request moved to its own repository"` with
#     `"number":8`.
#
# Inputs: DATABASE_URL (an empty database on this machine that the run created and may drop; the
# server migrates it and this driver reads and writes its rows), and optionally
# DISPATCH_E2E_SERVER_BIN (the envoy-dispatch binary to serve, default $TMPDIR/bin/envoy-dispatch,
# this head's build), DEV_SIGNIN_LOGIN (the person the dev sign-in route signs in to own the
# project, default alice) and PARENT_PULL_REQUESTS_EVIDENCE_DIR (a directory the run writes its
# evidence to: the server's log, server.log; each answer of GET /__fixture/requests it read, one
# JSON line each in fixture-requests.jsonl with the row that read it; each psql answer with its
# SQL, psql-answers.txt; and the scrape of /metrics, metrics.txt). The server accepts the bearer
# `e2e-token` (run-server.sh). Each unmet input is exit 2.
#
# Each passing check prints `PASS: <row> <what>`; a row's first failing check prints
# `FAIL: <row> <what>: <observed>` and ends that row, and the next row runs. A failing setup step
# (`boot`, `setup`) prints its FAIL line and exits 1, since no row can run without it. The last line
# is `PASS: parent-pull-requests.sh complete: 7 of 7 rows passed`, or a FAIL line naming each row
# that failed, and then the script exits 1.
#
# Negative control: DISPATCH_E2E_SERVER_BIN built from 70d2847f, the base, which keys the parent's
# pull request under the fork it was read through and has no read_via, no timer and no move. There
# read-through-keys-parent reads `acme/fork#7 read_via= state=open`, pass-stands-at-parent compares
# with a head that names no repository, timer-reads-with-fork-token sees no read of
# acme-upstream/widgets#7, metrics-caller counts no parent_pull_requests call,
# merged-upstream-closes finds no row of acme-upstream/widgets#7, no-read-after-close counts no read
# that closed it, and move-of-a-stored-fork-row reads `acme/fork#8 read_via= state=open`: every row
# FAILs.
#
# Every check is `cmd || fail …`, never part of an `&&` list. Each row runs in a subshell of its
# own, whose `fail` ends that row alone.

# shellcheck disable=SC2016 # the single-quoted jq filters and SQL name jq and psql variables
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DATABASE_URL=postgres://user@127.0.0.1:5433/parent_pull_requests?sslmode=disable \
         [DISPATCH_E2E_SERVER_BIN=$TMPDIR/bin/envoy-dispatch] [DEV_SIGNIN_LOGIN=alice] \
         [PARENT_PULL_REQUESTS_EVIDENCE_DIR=<directory>] parent-pull-requests.sh
       (DATABASE_URL names an empty database on this machine, which the server migrates)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib-processes.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-processes.sh"
require_env DATABASE_URL
require_commands bun curl jq openssl psql python3

readonly driver=parent-pull-requests.sh
# shellcheck disable=SC2153,SC2031 # the caller's DATABASE_URL, checked by name above, not a server's
readonly database_url="$DATABASE_URL"
require_local_database
require_server_bin
readonly login="${DEV_SIGNIN_LOGIN:-alice}"
readonly token=e2e-token
stamp="$(date +%s)-$$"
readonly stamp
readonly session="parent-pull-requests-$stamp"
readonly project=PPR
readonly fork=acme/fork parent=acme-upstream/widgets
# The commits of the run: pull request 7's head and merge commit, and pull request 8's. The
# database and the fake are the run's own, so fixed commits name nothing of another run.
readonly h1=a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1 m1=b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1
readonly h8=a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8 m8=b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8
readonly check_control="A wrong head leaves no pass standing."
# How long each poll reads, once a second.
readonly poll_limit=30
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
readonly cli_entry="$script_dir/../../../envoy-client/bin/dispatch.ts"

# The attribution rule the server stamps on each row it reads (delivery.AttributionRuleVersion),
# read from this checkout as ci-check.sh's stage_head mirrors it, so the reconcile's head pass,
# which reads again a row of an older rule, leaves the row move-of-a-stored-fork-row stores to the
# step under test.
readonly attribution_source="$script_dir/../../../envoy/internal/dispatch/delivery/attribution.go"
attribution_rule="$(sed -n 's/^const AttributionRuleVersion = \([0-9][0-9]*\)$/\1/p' "$attribution_source" 2>/dev/null)" || true
[[ "$attribution_rule" =~ ^[0-9]+$ ]] || {
  printf '%s declares no AttributionRuleVersion this driver can read\n' "$attribution_source" >&2
  exit 2
}
readonly attribution_rule

evidence="${PARENT_PULL_REQUESTS_EVIDENCE_DIR:-}"
if [[ -n "$evidence" ]]; then
  if ! mkdir -p -- "$evidence" || ! evidence="$(cd -- "$evidence" && pwd)"; then
    printf 'PARENT_PULL_REQUESTS_EVIDENCE_DIR names %s, which is no directory this run can write\n' \
      "$PARENT_PULL_REQUESTS_EVIDENCE_DIR" >&2
    usage
    exit 2
  fi
fi
readonly evidence

work_dir
cli_env
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"
# The rows that printed a FAIL line, one a line: rows run in subshells, so the runner reads it here.
: >"$work/failed"
readonly server_log="$work/the server.log"

cleanup() {
  local code=$?
  if [[ -n "$evidence" ]]; then
    [[ ! -f "$server_log" ]] || cp -- "$server_log" "$evidence/server.log" || true
    if [[ -n "${github_port:-}" ]]; then
      curl -sS --max-time 10 "http://127.0.0.1:$github_port/__fixture/requests" 2>/dev/null |
        jq -c --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" '{row: "exit", at: $at, answer: .}' \
          >>"$evidence/fixture-requests.jsonl" 2>/dev/null || true
    fi
  fi
  stop_processes
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# fail SECTION WHAT OBSERVED: lib.sh's `fail`, which also notes SECTION in $work/failed, so the row
# runner reads that a row it ran in a subshell printed its verdict.
fail() {
  printf 'FAIL: %s %s: %s\n' "$1" "$2" "$3" >&2
  [[ -z "$work" ]] || printf '%s\n' "$1" >>"$work/failed"
  exit 1
}

# keep FILE NAME: copies FILE into the evidence directory as NAME, where the run keeps one.
keep() {
  [[ -z "$evidence" ]] || cp -- "$1" "$evidence/$2"
}

# db SECTION WHAT SQL: the one value SQL reads, into $answer (lib.sh's `query`), kept with its SQL in
# the evidence's psql answers.
db() {
  query "$1" "$2" "$3"
  [[ -z "$evidence" ]] ||
    printf -- '-- %s: %s (%s)\n%s\n=> %s\n\n' "$1" "$2" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$3" "$answer" \
      >>"$evidence/psql-answers.txt"
}

# want_db SECTION WHAT WANT SQL: the one value SQL reads (db) is WANT.
want_db() {
  db "$1" "$2" "$4"
  [[ "$answer" == "$3" ]] || fail "$1" "$2" "read '$answer', want '$3'"
  pass "$1" "$2"
}

# await_value SECTION WHAT WANT SQL: reads SQL (db) once a second until it answers WANT, for at most
# $poll_limit seconds, and passes; else fails with the last answer.
await_value() {
  local deadline=$((SECONDS + poll_limit))
  while :; do
    db "$1" "$2" "$4"
    if [[ "$answer" == "$3" ]]; then
      pass "$1" "$2"
      return 0
    fi
    ((SECONDS < deadline)) || fail "$1" "$2" "read '$answer' for $poll_limit s, want '$3'"
    sleep 1
  done
}

# heads_of NUMBER: the SQL of every row of pull request NUMBER, whatever its repository, as one
# value, `<repo>#<number> read_via=<read_via> state=<state>` each in repository order, or `no row`.
# It reads read_via through to_jsonb, so a server of a build before the column (the negative
# control's) answers its rows with an empty read_via rather than a psql error.
heads_of() {
  printf "select coalesce(string_agg(h.repo || '#' || h.number || ' read_via=' || coalesce(to_jsonb(h) ->> 'read_via', '') || ' state=' || h.state, '; ' order by h.repo), 'no row') from pull_request_heads h where h.number = %d" "$1"
}

# --- the fake GitHub ----------------------------------------------------------------------------

# The two repositories the fake serves, as e2e/fake-github.ts takes them, keyed by full name: the
# fork, whose read names the parent as GitHub's `parent` does, and the parent. fake rewrites them
# with a jq filter and gives the fake both whole, which replaces every repository it served and
# empties its request log and its counts (PUT /__fixture/repos).
jq -cn --arg f "$fork" --arg p "$parent" --arg h "$h1" \
  '{($f): {installation_id: 1, contents: "read", pull_requests: "read", visibility: "PUBLIC", commits: [$h], parent: $p},
    ($p): {installation_missing: true, installation_id: 2, contents: "read", visibility: "PUBLIC"}}' \
  >"$work/fixture.json"

# fake SECTION WHAT FILTER JQ-ARGS...: applies FILTER to the two repositories and seeds the fake with
# them (ci-check.sh's `fake`, over two repositories).
fake() {
  local section="$1" what="$2" filter="$3" code
  shift 3
  jq -c "$@" "$filter" "$work/fixture.json" >"$work/fixture.next" 2>&1 ||
    fail "$section" "$what" "jq: $(<"$work/fixture.next")"
  mv "$work/fixture.next" "$work/fixture.json"
  code="$(curl -sS --max-time 60 -o "$work/fake-body" -w '%{http_code}' -X PUT \
    -H 'Content-Type: application/json' --data-binary "@$work/fixture.json" \
    "http://127.0.0.1:$github_port/__fixture/repos" 2>"$work/curl")" || fail "$section" "$what" "$(<"$work/curl")"
  [[ "$code" == 2?? ]] || fail "$section" "$what" "the fake GitHub answered HTTP $code: $(<"$work/fake-body")"
  pass "$section" "$what"
}

# fixture_requests SECTION WHAT: the fake's request log and counts since its last seed
# (GET /__fixture/requests), in $work/requests.json, and kept as one line of the evidence.
fixture_requests() {
  local code
  code="$(curl -sS --max-time 60 -o "$work/requests.json" -w '%{http_code}' \
    "http://127.0.0.1:$github_port/__fixture/requests" 2>"$work/curl")" || fail "$1" "$2" "$(<"$work/curl")"
  [[ "$code" == 200 ]] || fail "$1" "$2" "the fake GitHub answered HTTP $code: $(head -c 600 "$work/requests.json")"
  [[ -z "$evidence" ]] ||
    jq -c --arg row "$1" --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" '{row: $row, at: $at, answer: .}' \
      "$work/requests.json" >>"$evidence/fixture-requests.jsonl"
}

# pull_reads SECTION NUMBER: fixture_requests, and sets $reads to the installations the fake's log
# names for each read of pull request NUMBER of the parent (route `pull`), as a JSON array.
pull_reads() {
  fixture_requests "$1" "read the fake GitHub's request log"
  reads="$(jq -c --arg k "$parent#$2" '[.log[] | select(.route == "pull" and .key == $k) | .installation]' \
    "$work/requests.json")" || fail "$1" "read the fake GitHub's request log" "unreadable: $(head -c 600 "$work/requests.json")"
}

# --- Dispatch -----------------------------------------------------------------------------------

# results_json SECTION: `dispatch api --path /api/v1/issues/<key>/results`, the answer's JSON in
# $work/body. A note the CLI prints before a JSON answer is left out of it.
results_json() {
  cli api --path "/api/v1/issues/$key/results" >"$work/api.out" 2>"$work/api.err" ||
    fail "$1" "dispatch api --path /api/v1/issues/$key/results" "it exited $?: $(<"$work/api.out") $(<"$work/api.err")"
  sed -n '/^{/,$p' "$work/api.out" >"$work/body"
  jq -e '.checks | arrays' "$work/body" >/dev/null 2>&1 ||
    fail "$1" "dispatch api --path /api/v1/issues/$key/results" "no checks in: $(head -c 600 "$work/api.out")"
  keep "$work/body" "$1-results.json"
}

# --- boot ---------------------------------------------------------------------------------------

db boot "read the run's database before the server starts" \
  "select count(*) from information_schema.tables where table_schema = 'public'"
[[ "$answer" == 0 ]] ||
  fail boot "the run's database is empty before the server starts" "it holds $answer tables"
pass boot "the run's database held no table before the server started"

start_fakes
fake setup "seed the fake GitHub with $fork (installation 1, public, holding $h1) and $parent (public, the App not installed)" '.'
DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=3s DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY=10s \
  boot_server setup "the server" "$server_bin"

# --- setup: the person, the project, the issue, its check and the tester's role -----------------

sign_in setup "$login" ", the project's default assignee"
send POST /api/v1/projects "$(jq -cn --arg k "$project" --arg l "$login" --argjson a "$(actor)" \
  '{key: $k, name: "Parent pull requests", default_assignee: $l, actor: $a}')"
want_status 201 setup "create the project $project"
pass setup "created the project $project"

printf 'The parent-pull-requests acceptance run of a pull request of a fork'"'"'s parent.\n' >"$work/spec.md"
run setup "create the issue" issue --project "$project" --title "A pull request of a fork's parent" \
  --spec-file "$work/spec.md" --force
[[ "$(<"$work/out")" =~ Created\ ([A-Z][A-Z0-9]*-[0-9]+): ]] ||
  fail setup "create the issue" "no issue key in: $(<"$work/out")"
key="${BASH_REMATCH[1]}"
readonly key
pass setup "created $key in $project"
run setup "resolve $key to $fork" issue-update --issue "$key" --repo "$fork"
pass setup "$key resolves to $fork: $(head -n 1 "$work/out")"

printf 'How %s is proved.\n\n:::check{#c1 surface="cli" run="true" negative_control="%s"}\nA pass at the fork'"'"'s commit stands at the head of the parent'"'"'s pull request.\n:::\n' \
  "$key" "$check_control" >"$work/verification.md"
run setup "upload verification.md to $key" artifact --issue "$key" --name verification.md \
  --path "$work/verification.md" --force
pass setup "uploaded verification.md to $key, holding the before_merge check c1"
hold_roles setup "$key" "tester=$session"

fake setup "the fake names $parent#7, headed at $h1 on $fork's branch $key-popup, for $fork's commit $h1" \
  '.[$p].pulls = {"7": {head_sha: $h, state: "open", title: "Fix the popup", head_repo: $f,
                        head_ref: $ref, base_ref: "main", updated_at: "2026-12-10T05:13:17Z"}}
   | .[$f].commit_pulls = {($h): ["\($p)#7"]}' \
  --arg f "$fork" --arg p "$parent" --arg h "$h1" --arg ref "$key-popup"

# --- the rows -----------------------------------------------------------------------------------

row_read_through_keys_parent() {
  local row="$1"
  run "$row" "record a pass of c1 at $h1" result --issue "$key" --check c1 --verdict pass \
    --commit "$h1" --surface cli --run true \
    --observed "the parent-pull-requests acceptance run recorded it at the fork's commit" \
    --negative-control "$check_control"
  pass "$row" "dispatch result recorded a pass of c1 at $h1"
  await_value "$row" "pull request 7 is stored under $parent alone, read via $fork, open" \
    "$parent#7 read_via=$fork state=open" "$(heads_of 7)"
  want_db "$row" "the row of $parent#7 is attributed to $key" "$key" \
    "select coalesce((select coalesce(issue_key, 'none') from pull_request_heads where repo = '$parent' and number = 7), 'no row')"
}

row_pass_stands_at_parent() {
  local row="$1" want compared line named=""
  results_json "$row"
  want="$(jq -cn --arg p "$parent" --arg h "$h1" '{kind: "pull_request", repo: $p, pull_request: 7, commit: $h}')"
  compared="$(jq -c '[.checks[] | select(.block_id == "c1") | .compared_with[]? | {kind, repo, pull_request, commit}]' \
    "$work/body")" || fail "$row" "read c1's compared_with" "unreadable: $(body)"
  jq -e --argjson want "$want" 'any(.[]; . == $want)' <<<"$compared" >/dev/null ||
    fail "$row" "c1 is compared with the head of $parent#7 at $h1" "it is compared with $compared"
  pass "$row" "c1 is compared with $want"
  expect "$row" "a pass of c1 stands: pass_stands.answer is yes" '["yes"]' \
    '[.checks[] | select(.block_id == "c1") | .pass_stands.answer]'
  run "$row" "read the results of $key" results --issue "$key"
  keep "$work/out" "$row-results.txt"
  while IFS= read -r line; do
    if [[ "$line" == *"$parent#7"*"$h1"* ]]; then
      named="$line"
    fi
  done <"$work/out"
  [[ -n "$named" ]] ||
    fail "$row" "dispatch results names $parent#7 on the line of c1's head" "it printed: $(<"$work/out")"
  pass "$row" "dispatch results names $parent#7 on the line of c1's head:$named"
}

row_timer_reads_with_fork_token() {
  local row="$1" deadline=$((SECONDS + poll_limit)) reads=""
  while :; do
    pull_reads "$row" 7
    [[ "$reads" == "[]" ]] || break
    ((SECONDS < deadline)) ||
      fail "$row" "the server reads $parent#7 on its timer within $poll_limit s" \
        "the fake GitHub served no request of route pull for it; it served $(jq -c '[.log[] | "\(.route) \(.key)"] | unique' "$work/requests.json")"
    sleep 1
  done
  pass "$row" "the server read $parent#7 on its timer, $(jq 'length' <<<"$reads") times so far"
  jq -e 'all(.[]; . == 1)' <<<"$reads" >/dev/null ||
    fail "$row" "each read of $parent#7 carries the token of installation 1, $fork's" "they carried the installations $reads"
  pass "$row" "each read of $parent#7 carries the token of installation 1, $fork's: $reads"
}

row_metrics_caller() {
  local row="$1" code samples sum
  code="$(curl -sS --max-time 60 -o "$work/metrics" -w '%{http_code}' "$base/metrics" 2>"$work/curl")" ||
    fail "$row" "GET /metrics" "$(<"$work/curl")"
  [[ "$code" == 200 ]] || fail "$row" "GET /metrics" "HTTP $code: $(head -c 600 "$work/metrics")"
  keep "$work/metrics" metrics.txt
  samples="$(awk '/^envoy_dispatch_github_requests_total\{/ && /caller="parent_pull_requests"/ && /installation="1"/' "$work/metrics")"
  sum="$(awk '{s += $NF} END {print s + 0}' <<<"$samples")"
  [[ "$sum" =~ ^[0-9]+$ && "$sum" -ge 1 ]] ||
    fail "$row" "envoy_dispatch_github_requests_total counts the step's calls under caller=\"parent_pull_requests\", installation=\"1\"" \
      "it counts $sum; the callers it counts: $(sed -n 's/^envoy_dispatch_github_requests_total{.*caller="\([^"]*\)".*/\1/p' "$work/metrics" | sort -u | paste -sd ' ')"
  pass "$row" "envoy_dispatch_github_requests_total counts $sum of the step's calls under caller=\"parent_pull_requests\", installation=\"1\": $(paste -sd ';' <<<"$samples")"
}

row_merged_upstream_closes() {
  local row="$1"
  fake "$row" "the fake answers $parent#7 merged at $m1" \
    '.[$p].pulls["7"] += {state: "closed", merged: true, merged_at: $at, merge_commit_sha: $m, updated_at: $at}' \
    --arg p "$parent" --arg m "$m1" --arg at "2026-12-11T09:00:00Z"
  await_value "$row" "the row of $parent#7 is merged at $m1, still read via $fork and attributed to $key" \
    "merged $m1 read_via=$fork issue=$key" \
    "select coalesce((select h.state || ' ' || h.merge_commit_sha || ' read_via=' || coalesce(to_jsonb(h) ->> 'read_via', '') || ' issue=' || coalesce(h.issue_key, '') from pull_request_heads h where h.repo = '$parent' and h.number = 7), 'no row of $parent#7')"
  want_db "$row" "branch_commits holds $m1 on $parent's main" true \
    "select coalesce((select on_branch::text from branch_commits where repo = '$parent' and branch = 'main' and sha = '$m1'), 'no row')"
  results_json "$row"
  expect "$row" "the results read compares c1 with the head of $parent#7, merged" '[true]' \
    --arg p "$parent" '[.checks[] | select(.block_id == "c1") | .compared_with[]? | select(.repo == $p and .pull_request == 7) | .merged]'
}

row_no_read_after_close() {
  local row="$1" first
  pull_reads "$row" 7
  first="$reads"
  [[ "$(jq 'length' <<<"$first")" == 1 ]] ||
    fail "$row" "the fake served $parent#7 once since it merged, the read that closed it" \
      "it served it $(jq 'length' <<<"$first") times since then, with the installations $first"
  pass "$row" "the fake served $parent#7 once since it merged, the read that closed it"
  sleep "$poll_limit"
  pull_reads "$row" 7
  [[ "$reads" == "$first" ]] ||
    fail "$row" "no read of $parent#7 in the $poll_limit s after it closed, three periods" \
      "the fake served it with the installations $first before them and $reads after"
  pass "$row" "no read of $parent#7 in the $poll_limit s after it closed, three periods"
}

row_move_of_a_stored_fork_row() {
  local row="$1" moved lines
  fake "$row" "the fake answers $parent#8 merged at $m8, headed at $h8 on $fork's branch $key-second" \
    '.[$p].pulls["8"] = {head_sha: $h, state: "closed", merged: true, merged_at: $at, merge_commit_sha: $m,
                         title: "Fix the menu", head_repo: $f, head_ref: $ref, base_ref: "main", updated_at: $at}' \
    --arg f "$fork" --arg p "$parent" --arg h "$h8" --arg m "$m8" --arg ref "$key-second" \
    --arg at "2026-12-12T09:00:00Z"
  psql_run "$row" "store pull request 8 under $fork, as the release before stored a parent's pull request" \
    -v fork="$fork" -v sha="$h8" -v ref="$key-second" -v issue="$key" -v url="https://github.com/$parent/pull/8" \
    -v rule="$attribution_rule" <<'SQL'
insert into pull_request_heads
  (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url,
   attribution_rule, checked_at)
values (:'fork', 8, :'sha', :'ref', 'main', 'open', :'issue', 'branch', 'Fix the menu', :'url',
   :rule, now() - interval '2 days')
returning repo || '#' || number || ' ' || state || ' ' || url || ' rule=' || attribution_rule || ' checked_at=' || checked_at;
SQL
  [[ -z "$evidence" ]] ||
    printf -- '-- %s: store pull request 8 under %s (%s)\n=> %s\n\n' "$row" "$fork" \
      "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$(<"$work/psql.out")" >>"$evidence/psql-answers.txt"
  pass "$row" "stored $(<"$work/psql.out")"
  await_value "$row" "no row of pull request 8 is under $fork, and the one under $parent is merged, read via $fork" \
    "$parent#8 read_via=$fork state=merged" "$(heads_of 8)"
  moved="$(jq -Rrn --arg m "dispatch delivery: a parent's pull request moved to its own repository" "$entry_fields"'
    first(inputs | . as $raw | line_fields | select(.message == $m and (.number | tostring) == "8") | $raw)' "$server_log")"
  if [[ -z "$moved" ]]; then
    lines="$(jq -Rrn "$entry_fields"'inputs | . as $raw | line_fields
      | select(.message | strings | contains("moved to its own repository")) | $raw' "$server_log")"
    fail "$row" "the server's log holds \"a parent's pull request moved to its own repository\" with number 8" \
      "its lines of the move: ${lines:-none}"
  fi
  pass "$row" "the server's log holds the move: $moved"
}

readonly rows=(
  read-through-keys-parent
  pass-stands-at-parent
  timer-reads-with-fork-token
  metrics-caller
  merged-upstream-closes
  no-read-after-close
  move-of-a-stored-fork-row
)
rows_failed=()

# run_row NAME: runs row_NAME, dashes read as underscores, in a subshell of its own, so a check that
# fails ends that row and no other. A row that ends non-zero with no FAIL line of its own, as bash
# ends it on an unset variable, gets one here.
run_row() {
  local before code=0
  before="$(wc -l <"$work/failed")"
  printf -- '--- %s\n' "$1"
  ("row_${1//-/_}" "$1") || code=$?
  if ((code == 0)); then
    return 0
  fi
  if (($(wc -l <"$work/failed") == before)); then
    printf 'FAIL: %s the row: it ended with exit %s and no verdict, a fault of this driver: its error is on stderr above\n' \
      "$1" "$code" >&2
  fi
  rows_failed+=("$1")
}

for name in "${rows[@]}"; do
  run_row "$name"
done

if ((${#rows_failed[@]} > 0)); then
  fail "$driver" "every row passes" "${#rows_failed[@]} of ${#rows[@]} rows failed: ${rows_failed[*]}"
fi
pass "$driver" "complete: ${#rows[@]} of ${#rows[@]} rows passed"
