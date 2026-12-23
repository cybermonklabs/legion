#!/usr/bin/env bash
# The move of the parent pull requests through a roll (dispatch://INFRA-3663, W2-F): two real
# envoy-dispatch processes of two builds over one database, each built with its commit stamped
# (-X main.buildCommit), as the image build stamps it. While a process of another build lives the
# move waits (processes.EveryLiveServes, delivery.Reconcile.ServesBuild, wired in
# cmd/dispatch/startup_delivery.go), since a process of the release before would write a moved row
# back under the fork; once only this build lives, it runs. It checks the wiring as well as the
# rule, which no Go test of the delivery package can: a server whose startup names no build commit
# compares the empty commit with its own stamped process, so it never moves and fails row `control`.
#
#   1. The new server (NEW_SERVER_BIN) learns acme-upstream/widgets#7 read via acme/fork (setup).
#   2. The old server (OLD_SERVER_BIN, the release before, another commit) starts beside it.
#   3. psql stores pull request 8 under acme/fork with the parent's url, read two days ago, as the
#      release before stores such a row. For 15 s (five passes of 3 s) the row must stay under the
#      fork, and the new server's log must hold "the parent pull requests move waits for the fleet".
#   4. The old server stops. Within 90 s the row must move to acme-upstream/widgets, read via
#      acme/fork (the control that the move works once only this build lives).
#
# Inputs: DATABASE_URL (an empty local database), NEW_SERVER_BIN and OLD_SERVER_BIN (two binaries of
# two commits, each stamped with its own), and optionally ROLL_EVIDENCE_DIR. Exit 0 only when every
# check passes. Its negative control is NEW_SERVER_BIN built from this head with the startup's
# `.ServesBuild(buildCommit)` dropped: row `control` then reads pull request 8 still under the fork
# 90 s after the old server stopped.

set -euo pipefail
set +x

usage() {
  printf 'Usage: DATABASE_URL=... NEW_SERVER_BIN=... OLD_SERVER_BIN=... [ROLL_EVIDENCE_DIR=...] parent-pull-requests-roll.sh\n' >&2
}

# shellcheck source-path=SCRIPTDIR source=lib-processes.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-processes.sh"
require_env DATABASE_URL
require_env NEW_SERVER_BIN
require_env OLD_SERVER_BIN
require_commands bun curl jq openssl psql python3

readonly driver=parent-pull-requests-roll.sh
readonly database_url="$DATABASE_URL"
require_local_database
export DISPATCH_E2E_SERVER_BIN="$NEW_SERVER_BIN"
require_server_bin
[[ -x "$OLD_SERVER_BIN" ]] || { printf 'OLD_SERVER_BIN %s is not executable\n' "$OLD_SERVER_BIN" >&2; exit 2; }
readonly login=alice token=e2e-token
stamp="$(date +%s)-$$"
readonly session="parent-pull-requests-roll-$stamp" project=RLP
readonly fork=acme/fork parent=acme-upstream/widgets
readonly h1=a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1
readonly check_control="A wrong head leaves no pass standing."
readonly poll_limit=30
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
readonly cli_entry="$script_dir/../../../envoy-client/bin/dispatch.ts"
evidence="${ROLL_EVIDENCE_DIR:-}"
[[ -z "$evidence" ]] || mkdir -p -- "$evidence"
readonly evidence

work_dir
cli_env
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"
new_pid=""

cleanup() {
  local code=$?
  if [[ -n "$evidence" ]]; then
    cp -- "$work"/*.log "$evidence/" 2>/dev/null || true
    [[ -z "${github_port:-}" ]] || curl -sS --max-time 10 "http://127.0.0.1:$github_port/__fixture/requests" \
      >"$evidence/fixture-requests-at-exit.json" 2>/dev/null || true
  fi
  [[ -z "$new_pid" ]] || baseline_stop_pid "$new_pid"
  stop_processes
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

keep() { [[ -z "$evidence" ]] || cp -- "$1" "$evidence/$2"; }

db() {
  query "$1" "$2" "$3"
  [[ -z "$evidence" ]] || printf -- '-- %s: %s\n%s\n=> %s\n\n' "$1" "$2" "$3" "$answer" >>"$evidence/psql-answers.txt"
}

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

heads_of() {
  printf "select coalesce(string_agg(h.repo || '#' || h.number || ' read_via=' || coalesce(to_jsonb(h) ->> 'read_via', '') || ' state=' || h.state || ' issue=' || coalesce(h.issue_key, ''), '; ' order by h.repo), 'no row') from pull_request_heads h where h.number = %d" "$1"
}

jq -cn --arg f "$fork" --arg p "$parent" --arg h "$h1" \
  '{($f): {installation_id: 1, contents: "read", pull_requests: "read", visibility: "PUBLIC", commits: [$h], parent: $p},
    ($p): {installation_missing: true, installation_id: 2, contents: "read", visibility: "PUBLIC"}}' \
  >"$work/fixture.json"

fake() {
  local section="$1" what="$2" filter="$3" code
  shift 3
  jq -c "$@" "$filter" "$work/fixture.json" >"$work/fixture.next" 2>&1 || fail "$section" "$what" "jq: $(<"$work/fixture.next")"
  mv "$work/fixture.next" "$work/fixture.json"
  code="$(curl -sS --max-time 60 -o "$work/fake-body" -w '%{http_code}' -X PUT \
    -H 'Content-Type: application/json' --data-binary "@$work/fixture.json" \
    "http://127.0.0.1:$github_port/__fixture/repos" 2>"$work/curl")" || fail "$section" "$what" "$(<"$work/curl")"
  [[ "$code" == 2?? ]] || fail "$section" "$what" "the fake GitHub answered HTTP $code: $(<"$work/fake-body")"
  pass "$section" "$what"
}

results_json() {
  cli api --path "/api/v1/issues/$key/results" >"$work/api.out" 2>"$work/api.err" ||
    fail "$1" "dispatch api --path /api/v1/issues/$key/results" "it exited $?: $(<"$work/api.out") $(<"$work/api.err")"
  sed -n '/^{/,$p' "$work/api.out" >"$work/body"
  jq -e '.checks | arrays' "$work/body" >/dev/null 2>&1 ||
    fail "$1" "dispatch api --path /api/v1/issues/$key/results" "no checks in: $(head -c 600 "$work/api.out")"
  keep "$work/body" "$1-results.json"
}

# stands SECTION CHECK: CHECK is compared with the head of parent#7 at H1, and a pass of it stands.
stands() {
  local want compared
  want="$(jq -cn --arg p "$parent" --arg h "$h1" '{kind: "pull_request", repo: $p, pull_request: 7, commit: $h}')"
  compared="$(jq -c --arg c "$2" '[.checks[] | select(.block_id == $c) | .compared_with[]? | {kind, repo, pull_request, commit}]' "$work/body")"
  jq -e --argjson want "$want" 'any(.[]; . == $want)' <<<"$compared" >/dev/null ||
    fail "$1" "$2 is compared with the head of $parent#7 at $h1" "it is compared with $compared"
  pass "$1" "$2 is compared with $want"
  printf 'OBSERVED: %s %s pass_stands and commit_stands of its results: %s\n' "$1" "$2" \
    "$(jq -c --arg c "$2" '[.checks[] | select(.block_id == $c) | {pass_stands, results: [.results[]? | {id, commit_repo, commit_stands}]}]' "$work/body")"
  expect "$1" "a pass of $2 stands: pass_stands.answer is yes" '["yes"]' \
    --arg c "$2" '[.checks[] | select(.block_id == $c) | .pass_stands.answer]'
}

# --- boot and setup -----------------------------------------------------------------------------

db boot "read the run's database before the servers start" \
  "select count(*) from information_schema.tables where table_schema = 'public'"
[[ "$answer" == 0 ]] || fail boot "the run's database is empty" "it holds $answer tables"
start_fakes
# One dev sign-in key for both servers (lib-baseline.sh's upgrade checks boot an old and a new server
# over one database the same way): a server refuses to register beside a live one that signs its
# cookies with another key.
baseline_signin_key="$(openssl rand -hex 32)"
fake setup "seed the fake GitHub with $fork and its parent $parent" '.'
DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=3s DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY=10s \
  boot_server setup "the new server" "$NEW_SERVER_BIN"
new_base="$base" new_pid="$server_pid"
sign_in setup "$login" ", the project's default assignee"
send POST /api/v1/projects "$(jq -cn --arg k "$project" --arg l "$login" --argjson a "$(actor)" \
  '{key: $k, name: "Parent pull requests through a roll", default_assignee: $l, actor: $a}')"
want_status 201 setup "create the project $project"
printf 'The move of a parent pull request through a roll.\n' >"$work/spec.md"
run setup "create the issue" issue --project "$project" --title "A pull request of a fork's parent, through a roll" \
  --spec-file "$work/spec.md" --force
[[ "$(<"$work/out")" =~ Created\ ([A-Z][A-Z0-9]*-[0-9]+): ]] || fail setup "create the issue" "no issue key in: $(<"$work/out")"
key="${BASH_REMATCH[1]}"
readonly key
run setup "resolve $key to $fork" issue-update --issue "$key" --repo "$fork"
printf 'How %s is proved.\n\n:::check{#c1 surface="cli" run="true" negative_control="%s"}\nThe new release'"'"'s pass at the fork'"'"'s commit stands.\n:::\n\n:::check{#c2 surface="cli" run="true" negative_control="%s"}\nThe release before'"'"'s pass at the fork'"'"'s commit stands.\n:::\n' \
  "$key" "$check_control" "$check_control" >"$work/verification.md"
run setup "upload verification.md to $key" artifact --issue "$key" --name verification.md --path "$work/verification.md" --force
pass setup "uploaded verification.md to $key, holding the before_merge checks c1 and c2"
hold_roles setup "$key" "tester=$session"
fake setup "the fake names $parent#7, headed at $h1 on $fork's branch $key-popup, for $fork's commit $h1" \
  '.[$p].pulls = {"7": {head_sha: $h, state: "open", title: "Fix the popup", head_repo: $f,
                        head_ref: $ref, base_ref: "main", updated_at: "2026-12-10T05:13:17Z"}}
   | .[$f].commit_pulls = {($h): ["\($p)#7"]}' \
  --arg f "$fork" --arg p "$parent" --arg h "$h1" --arg ref "$key-popup"

# --- 1. the new server learns the parent's pull request -----------------------------------------
run learn "the new server records a pass of c1 at $h1" result --issue "$key" --check c1 --verdict pass \
  --commit "$h1" --surface cli --run true --observed "the new server of parent-pull-requests-roll.sh" --negative-control "$check_control"
pass learn "the new server recorded a pass of c1 at $h1"
await_value learn "pull request 7 is stored under $parent alone, read via $fork, open, credited to $key" \
  "$parent#7 read_via=$fork state=open issue=$key" "$(heads_of 7)"

# --- 2. the old server, of another build, starts beside the new one --------------------------------
DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=3s boot_server old "the old server" "$OLD_SERVER_BIN"
old_pid="$server_pid"
db observed "the live processes' commits" \
  "select string_agg(coalesce(nullif(commit, ''), '<none>'), ' ' order by started_at) from server_processes where heartbeat_at > now() - interval '15 seconds'"
printf 'OBSERVED: live processes by commit: %s\n' "$answer"
[[ "$answer" == *" "* ]] || fail old "two live processes" "read '$answer'"
pass old "two live processes of two builds: $answer"

# --- 3. a row the release before keyed under the fork stays there while the old build lives -----
readonly attribution_source="$script_dir/../../../envoy/internal/dispatch/delivery/attribution.go"
attribution_rule="$(sed -n 's/^const AttributionRuleVersion = \([0-9][0-9]*\)$/\1/p' "$attribution_source")"
[[ "$attribution_rule" =~ ^[0-9]+$ ]] || fail guard "read AttributionRuleVersion" "none in $attribution_source"
readonly h8=a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8 m8=b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8
fake guard "the fake answers $parent#8 merged at $m8, headed at $h8 on $fork's branch $key-second" \
  '.[$p].pulls["8"] = {head_sha: $h, state: "closed", merged: true, merged_at: $at, merge_commit_sha: $m,
                       title: "Fix the menu", head_repo: $f, head_ref: $ref, base_ref: "main", updated_at: $at}' \
  --arg f "$fork" --arg p "$parent" --arg h "$h8" --arg m "$m8" --arg ref "$key-second" --arg at "2026-12-12T09:00:00Z"
psql_run guard "store pull request 8 under $fork" -v fork="$fork" -v sha="$h8" -v ref="$key-second" -v issue="$key" \
  -v url="https://github.com/$parent/pull/8" -v rule="$attribution_rule" <<'SQL'
insert into pull_request_heads
  (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, attribution_rule, checked_at)
values (:'fork', 8, :'sha', :'ref', 'main', 'open', :'issue', 'branch', 'Fix the menu', :'url', :rule, now() - interval '2 days')
returning repo || '#' || number;
SQL
pass guard "stored $(<"$work/psql.out")"
sleep 15
db guard "the rows of pull request 8 after 15 s beside the old build" "$(heads_of 8)"
printf 'OBSERVED: rows of pull request 8 after 15 s beside the old build: %s\n' "$answer"
[[ "$answer" == "$fork#8 read_via= state=open issue=$key" ]] ||
  fail guard "pull request 8 stays under $fork while a process of another build lives" "read '$answer'"
pass guard "pull request 8 stays under $fork while a process of another build lives"
waits="$(jq -Rn --arg m "dispatch delivery: the parent pull requests move waits for the fleet to serve one build" \
  "$entry_fields"'[inputs | line_fields | select(.message == $m)] | length' "$work/the new server.log" || true)"
[[ "$waits" -ge 1 ]] || fail guard "the new server logs that the move waits for the fleet" "it logged it $waits times"
pass guard "the new server logged $waits times that the move waits for the fleet to serve one build"

# --- 4. once the old build is gone, the row moves (control) -----------------------------------------
baseline_stop_pid "$old_pid"
server_pid="$new_pid"
deadline=$((SECONDS + 90))
while :; do
  db control "the rows of pull request 8 after the old build stopped" "$(heads_of 8)"
  [[ "$answer" != "$parent#8 read_via=$fork state=merged issue=$key" ]] || break
  ((SECONDS < deadline)) || fail control "pull request 8 moves to $parent once only this build lives" "read '$answer' for 90 s"
  sleep 2
done
pass control "pull request 8 moved to $parent, read via $fork, once only this build lives: $answer"
pass "$driver" "complete: the move waits while a process of another build lives, and moves once it is gone"
