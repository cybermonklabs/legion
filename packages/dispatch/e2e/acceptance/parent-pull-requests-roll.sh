#!/usr/bin/env bash

# shellcheck disable=SC2016 # the single-quoted jq filters and SQL name jq and psql variables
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
require_commands bun curl go jq openssl psql python3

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
readonly fork_id=4242
readonly h1=a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1 h10=a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0
readonly fixture="$e2e_dir/../../envoy/scripts/fixtures/github/recorded/pull_request-opened.json"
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
new_pid="" old_pid=""

cleanup() {
  local code=$?
  if [[ -n "$evidence" ]]; then
    cp -- "$work"/*.log "$evidence/" 2>/dev/null || true
    [[ -z "${github_port:-}" ]] || curl -sS --max-time 10 "http://127.0.0.1:$github_port/__fixture/requests" \
      >"$evidence/fixture-requests-at-exit.json" 2>/dev/null || true
  fi
  [[ -z "$new_pid" ]] || baseline_stop_pid "$new_pid"
  [[ -z "$old_pid" ]] || baseline_stop_pid "$old_pid"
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
  printf "select coalesce(string_agg(h.repo || '#' || h.number || ' read_via=' || coalesce(to_jsonb(h) ->> 'read_via', '') || ' head_repo=' || coalesce(to_jsonb(h) ->> 'head_repo', '') || ' state=' || h.state || ' issue=' || coalesce(h.issue_key, ''), '; ' order by h.repo), 'no row') from pull_request_heads h where h.number = %d" "$1"
}

jq -cn --arg f "$fork" --arg p "$parent" --arg h "$h1" --argjson id "$fork_id" \
  '{($f): {installation_id: 1, contents: "read", pull_requests: "read", visibility: "PUBLIC", database_id: $id, commits: [$h], parent: $p},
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


db boot "read the run's database before the servers start" \
  "select count(*) from information_schema.tables where table_schema = 'public'"
[[ "$answer" == 0 ]] || fail boot "the run's database is empty" "it holds $answer tables"
start_fakes
start_nats
baseline_signin_key="$(openssl rand -hex 32)"
fake setup "seed the fake GitHub with $fork and its parent $parent" '.'
DISPATCH_E2E_NATS_URLS="$nats_url" DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=3s \
  DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY=10s boot_server setup "the new server" "$NEW_SERVER_BIN"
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
  '.[$p].pulls = {"7": {head_sha: $h, state: "open", title: "Fix the popup", head_repo: $f, head_repo_id: $id,
                        head_ref: $ref, base_ref: "main", updated_at: "2026-12-10T05:13:17Z"}}
   | .[$f].commit_pulls = {($h): ["\($p)#7"]}' \
  --arg f "$fork" --arg p "$parent" --arg h "$h1" --arg ref "$key-popup" --argjson id "$fork_id"

run learn "the new server records a pass of c1 at $h1" result --issue "$key" --check c1 --verdict pass \
  --commit "$h1" --surface cli --run true --observed "the new server of parent-pull-requests-roll.sh" --negative-control "$check_control"
pass learn "the new server recorded a pass of c1 at $h1"
await_value learn "pull request 7 is stored under $parent alone, read via $fork, its head $fork, open, credited to $key" \
  "$parent#7 read_via=$fork head_repo=$fork state=open issue=$key" "$(heads_of 7)"

old_server="$(cd -- "$(dirname -- "$OLD_SERVER_BIN")" && printf '%s/%s' "$PWD" "$(basename -- "$OLD_SERVER_BIN")")"
printf '#!/usr/bin/env bash\nDISPATCH_ROLES=api exec %q "$@"\n' "$old_server" >"$work/old-api"
chmod +x "$work/old-api"
DISPATCH_E2E_NATS_URLS="$nats_url" DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=3s boot_server old "the old server" "$work/old-api"
grep -Eq 'msg="dispatch: roles".* roles=api( |$)' "$work/the old server.log" ||
  fail old "the old server serves only the API" "its startup log did not report roles=api"
pass old "the old server serves only the API"
old_pid="$server_pid"
db observed "the live processes' commits" \
  "select string_agg(coalesce(nullif(commit, ''), '<none>'), ' ' order by started_at) from server_processes where heartbeat_at > now() - interval '15 seconds'"
printf 'OBSERVED: live processes by commit: %s\n' "$answer"
[[ "$answer" == *" "* ]] || fail old "two live processes" "read '$answer'"
pass old "two live processes of two builds: $answer"

readonly attribution_source="$script_dir/../../../envoy/internal/dispatch/delivery/attribution.go"
attribution_rule="$(sed -n 's/^const AttributionRuleVersion = \([0-9][0-9]*\)$/\1/p' "$attribution_source")"
[[ "$attribution_rule" =~ ^[0-9]+$ ]] || fail guard "read AttributionRuleVersion" "none in $attribution_source"
readonly h8=a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8 m8=b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8
fake guard "the fake answers $parent#8 merged at $m8, headed at $h8 on $fork's branch $key-second" \
  '.[$p].pulls["8"] = {head_sha: $h, state: "closed", merged: true, merged_at: $at, merge_commit_sha: $m,
                       title: "Fix the menu", head_repo: $f, head_repo_id: $id, head_ref: $ref, base_ref: "main", updated_at: $at}' \
  --arg f "$fork" --arg p "$parent" --arg h "$h8" --arg m "$m8" --arg ref "$key-second" --arg at "2026-12-12T09:00:00Z" \
  --argjson id "$fork_id"
psql_run guard "store pull request 8 under $fork" -v fork="$fork" -v sha="$h8" -v ref="$key-second" -v issue="$key" \
  -v url="https://github.com/$parent/pull/8" -v rule="$attribution_rule" <<'SQL'
insert into pull_request_heads
  (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, attribution_rule, checked_at)
values (:'fork', 8, :'sha', :'ref', 'main', 'open', :'issue', 'branch', 'Fix the menu', :'url', :rule, now() - interval '2 days')
returning repo || '#' || number;
SQL
pass guard "stored $(<"$work/psql.out")"
guard_message='the parent pull requests move waits for the fleet to serve one build'
waits_before="$(grep -c -F "$guard_message" "$work/the new server.log" || true)"
deadline=$((SECONDS + poll_limit))
while :; do
  waits="$(grep -c -F "$guard_message" "$work/the new server.log" || true)"
  db guard "the rows of pull request 8 while the old build serves" "$(heads_of 8)"
  [[ "$answer" == "$fork#8 read_via= head_repo= state=open issue=$key" ]] ||
    fail guard "pull request 8 stays under $fork while a process of another build lives" "read '$answer'"
  ((waits > waits_before)) && break
  ((SECONDS < deadline)) || fail guard "the new server logs that the move waits for the fleet" "no new entry for $poll_limit s"
  sleep 1
done
printf 'OBSERVED: rows of pull request 8 beside the old build after the new build checked the fleet: %s\n' "$answer"
pass guard "pull request 8 stays under $fork while a process of another build lives"
pass guard "the new server logged that the move waits for the fleet to serve one build"

baseline_stop_pid "$old_pid"
old_pid=""
server_pid="$new_pid"
deadline=$((SECONDS + 90))
while :; do
  db control "the rows of pull request 8 after the old build stopped" "$(heads_of 8)"
  [[ "$answer" != "$parent#8 read_via=$fork head_repo=$fork state=merged issue=$key" ]] || break
  ((SECONDS < deadline)) || fail control "pull request 8 moves to $parent once only this build lives" "read '$answer' for 90 s"
  sleep 2
done
pass control "pull request 8 moved to $parent, read via $fork, its head $fork, once only this build lives: $answer"

# The installed parent: the release before keys its pull request under the fork it was read
# through, and its own event of the parent credits nobody. One process at a time holds the
# delivery intake's lease, and the new server has held it since it started on the stack bus, so
# the new server stops first: the old server starts alone, takes the intake and alone takes the
# event. The new server then starts again beside it, and moves the row once the old build stops.
start_ci_listener
fake installed "the fake answers $parent installed (installation 2) and names $parent#10, headed at $h10 on $fork's branch $key-widget, for $fork's commit $h10" \
  'del(.[$p].installation_missing) | .[$p].pull_requests = "read"
   | .[$p].pulls["10"] = {head_sha: $h, state: "open", title: "Fix the widget", head_repo: $f, head_repo_id: $id,
                          head_ref: $ref, base_ref: "main", updated_at: "2026-12-13T09:00:00Z"}
   | .[$f].commits += [$h] | .[$f].commit_pulls[$h] = ["\($p)#10"]' \
  --arg f "$fork" --arg p "$parent" --arg h "$h10" --arg ref "$key-widget" --argjson id "$fork_id"
curl -sS --max-time 60 -o "$work/requests.json" "http://127.0.0.1:$github_port/__fixture/requests" 2>"$work/curl" ||
  fail installed "read $parent's id from the fake GitHub" "$(<"$work/curl")"
parent_id="$(jq -er --arg p "$parent" '.repositories[$p].database_id | numbers' "$work/requests.json")" ||
  fail installed "read $parent's id from the fake GitHub" "$(head -c 600 "$work/requests.json")"
readonly parent_id
baseline_stop_pid "$new_pid"
new_pid="" server_pid=""
DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=3s DISPATCH_E2E_NATS_URLS="$nats_url" \
  boot_server installed "the old server, again" "$OLD_SERVER_BIN"
old_base="$base" old_pid="$server_pid"
base="$old_base" run installed "the old server records a pass of c2 at $h10" result --issue "$key" --check c2 \
  --verdict pass --commit "$h10" --surface cli --run true \
  --observed "the old server of parent-pull-requests-roll.sh" --negative-control "$check_control"
pass installed "the old server recorded a pass of c2 at $h10"
deadline=$((SECONDS + poll_limit))
while :; do
  db installed "the rows of pull request 10 after the old server's read-through" "$(heads_of 10)"
  [[ "$answer" != *"$fork#10 read_via= head_repo= "* ]] || break
  ((SECONDS < deadline)) ||
    fail installed "the old server keys $parent#10 under $fork by its read-through" "read '$answer' for $poll_limit s"
  sleep 1
done
printf 'OBSERVED: rows of pull request 10 after the old server'"'"'s read-through: %s\n' "$answer"
pass installed "the old server keyed $parent#10 under $fork by its read-through: $answer"
db installed "the pull request id the old server verified" \
  "select pull_request_id from pull_request_heads where repo = '$fork' and number = 10"
[[ "$answer" =~ ^[1-9][0-9]*$ ]] || fail installed "the old server verified a positive pull request id" "read '$answer'"
readonly pull_id="$answer"
at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
fake installed "the fake answers $parent#10 retitled \"Fix the widget again\"" \
  '.[$p].pulls["10"] += {title: "Fix the widget again", updated_at: $at}' --arg p "$parent" --arg at "$at"
post_github_webhook pull_request "$(python3 -c 'import uuid; print(uuid.uuid4())')" "$(jq -c --arg p "$parent" \
  --argjson pid "$parent_id" --argjson pullid "$pull_id" --arg head "$fork" --argjson hid "$fork_id" --arg sha "$h10" --arg ref "$key-widget" \
  --arg at "$at" '
  def named($full): .full_name = $full | .name = ($full | split("/") | .[1]) | .owner.login = ($full | split("/") | .[0]);
  .action = "edited" | .changes = {title: {from: "Fix the widget"}} | .number = 10 | .installation.id = 2
  | .repository |= (named($p) | .id = $pid | .fork = false)
  | .pull_request |= (.id = $pullid | .number = 10 | .state = "open" | .merged = false | .merged_at = null | .merge_commit_sha = null
      | .closed_at = null | .title = "Fix the widget again" | .body = "" | .updated_at = $at
      | .html_url = "https://github.com/\($p)/pull/10"
      | .head.sha = $sha | .head.ref = $ref | .head.repo |= (named($head) | .id = $hid | .fork = true)
      | .base.ref = "main" | .base.repo |= (named($p) | .id = $pid | .fork = false))' "$fixture")"
await_value installed "the old server's event of $parent#10 writes it under $parent, credited to nobody" \
  "issue= title=Fix the widget again" \
  "select coalesce((select 'issue=' || coalesce(issue_key, '') || ' title=' || coalesce(title, '') from pull_request_heads where repo = '$parent' and number = 10), 'no row of $parent#10')"

DISPATCH_E2E_NATS_URLS="$nats_url" DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=3s \
  DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY=10s boot_server installed "the new server, again" "$NEW_SERVER_BIN"
new_pid="$server_pid" server_pid=""
db installed "the live processes' commits" \
  "select string_agg(coalesce(nullif(commit, ''), '<none>'), ' ' order by started_at) from server_processes where heartbeat_at > now() - interval '15 seconds'"
[[ "$answer" == *" "* ]] || fail installed "two live processes" "read '$answer'"
pass installed "two live processes of two builds: $answer"

baseline_stop_pid "$old_pid"
old_pid=""
server_pid="$new_pid"
deadline=$((SECONDS + 90))
while :; do
  db installed "the rows of pull request 10 after the old build stopped" "$(heads_of 10)"
  [[ "$answer" != "$parent#10 read_via= head_repo=$fork state=open issue=$key" ]] || break
  ((SECONDS < deadline)) ||
    fail installed "pull request 10 moves to $parent, read via no fork, its head $fork, and the rule term credits $key again, once only this build lives" \
      "read '$answer' for 90 s"
  sleep 2
done
pass installed "pull request 10 moved to $parent, read via no fork, its head $fork, credited to $key again: $answer"
pass "$driver" "complete: the move waits while a process of another build lives, and moves once it is gone, an installed parent's row too"
