#!/usr/bin/env bash

# shellcheck disable=SC2016 # the single-quoted jq filters and SQL name jq and psql variables
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DATABASE_URL=postgres://user@127.0.0.1:5433/parent_pull_requests?sslmode=disable \
         [DISPATCH_E2E_SERVER_BIN=$TMPDIR/bin/dispatchd-test] [DEV_SIGNIN_LOGIN=alice] \
         [PARENT_PULL_REQUESTS_LEGS=uninstalled,installed] \
         [PARENT_PULL_REQUESTS_EVIDENCE_DIR=<directory>] parent-pull-requests.sh
       (DATABASE_URL names an empty database on this machine, which the server migrates and
       which the run empties again between two legs)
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

IFS=', ' read -r -a legs <<<"${PARENT_PULL_REQUESTS_LEGS:-uninstalled,installed}"
((${#legs[@]} > 0)) || {
  printf 'PARENT_PULL_REQUESTS_LEGS names no leg; the legs are uninstalled and installed\n' >&2
  usage
  exit 2
}
declare -A leg_named=()
for leg in "${legs[@]}"; do
  case "$leg" in
    uninstalled | installed) ;;
    *)
      printf 'PARENT_PULL_REQUESTS_LEGS names %s; the legs are uninstalled and installed\n' "$leg" >&2
      usage
      exit 2
      ;;
  esac
  [[ -z "${leg_named[$leg]:-}" ]] || {
    printf 'PARENT_PULL_REQUESTS_LEGS names the leg %s twice\n' "$leg" >&2
    usage
    exit 2
  }
  leg_named[$leg]=1
done
readonly login="${DEV_SIGNIN_LOGIN:-alice}"
readonly token=e2e-token
stamp="$(date +%s)-$$"
readonly stamp
readonly session="parent-pull-requests-$stamp"
readonly project=PPR
readonly fork=acme/fork parent=acme-upstream/widgets renamed=acme/fork-renamed
readonly fork_id=4242
readonly h1=a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1 m1=b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1
readonly h8=a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8 m8=b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8
readonly h2=a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2
readonly fixture="$e2e_dir/../../envoy/scripts/fixtures/github/recorded/pull_request-opened.json"
readonly check_control="A wrong head leaves no pass standing."
readonly poll_limit=30
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
readonly cli_entry="$script_dir/../../../envoy-client/bin/dispatch.ts"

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

empty_database() {
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -X -q -v ON_ERROR_STOP=1 <<'SQL' 2>&1 >/dev/null
do $$
declare s name;
begin
  for s in select nspname from pg_namespace
           where nspname not in ('pg_catalog', 'information_schema') and nspname not like 'pg\_%'
  loop
    execute format('drop schema %I cascade', s);
  end loop;
end $$;
create schema public;
SQL
}

if ((${#legs[@]} > 1)); then
  legs_failed=()
  for leg in "${legs[@]}"; do
    if [[ "$leg" != "${legs[0]}" ]] && ! emptied="$(empty_database)"; then
      printf 'FAIL: %s empty the database before the %s leg: psql: %s\n' "$driver" "$leg" "$emptied" >&2
      exit 1
    fi
    printf -- '=== leg %s\n' "$leg"
    code=0
    PARENT_PULL_REQUESTS_LEGS="$leg" PARENT_PULL_REQUESTS_EVIDENCE_DIR="${evidence:+$evidence/$leg}" \
      DISPATCH_E2E_SERVER_BIN="$server_bin" bash "${BASH_SOURCE[0]}" || code=$?
    if ((code == 0)); then
      pass "$driver" "leg $leg: every row passed"
    else
      printf 'FAIL: %s leg %s: it exited %s\n' "$driver" "$leg" "$code" >&2
      legs_failed+=("$leg")
    fi
  done
  if ((${#legs_failed[@]} > 0)); then
    printf 'FAIL: %s every leg passes: %s of %s legs failed: %s\n' "$driver" "${#legs_failed[@]}" "${#legs[@]}" \
      "${legs_failed[*]}" >&2
    exit 1
  fi
  pass "$driver" "complete: the legs ${legs[*]} passed"
  exit 0
fi
readonly leg="${legs[0]}"
[[ "$leg" != installed ]] || require_commands go

work_dir
cli_env
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"
: >"$work/failed"
readonly server_log="$work/the server.log"

cleanup() {
  local code=$?
  if [[ -n "$evidence" ]]; then
    [[ ! -f "$server_log" ]] || cp -- "$server_log" "$evidence/server.log" || true
    [[ ! -f "$work/listener.log" ]] || cp -- "$work/listener.log" "$evidence/listener.log" || true
    [[ ! -f "$work/nats.log" ]] || cp -- "$work/nats.log" "$evidence/nats.log" || true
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

fail() {
  printf 'FAIL: %s %s: %s\n' "$1" "$2" "$3" >&2
  [[ -z "$work" ]] || printf '%s\n' "$1" >>"$work/failed"
  exit 1
}

keep() {
  [[ -z "$evidence" ]] || cp -- "$1" "$evidence/$2"
}

db() {
  query "$1" "$2" "$3"
  [[ -z "$evidence" ]] ||
    printf -- '-- %s: %s (%s)\n%s\n=> %s\n\n' "$1" "$2" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$3" "$answer" \
      >>"$evidence/psql-answers.txt"
}

want_db() {
  db "$1" "$2" "$4"
  [[ "$answer" == "$3" ]] || fail "$1" "$2" "read '$answer', want '$3'"
  pass "$1" "$2"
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
  printf "select coalesce(string_agg(h.repo || '#' || h.number || ' read_via=' || coalesce(to_jsonb(h) ->> 'read_via', '') || ' state=' || h.state, '; ' order by h.repo), 'no row') from pull_request_heads h where h.number = %d" "$1"
}

installed_heads_of() {
  printf "select coalesce(string_agg(h.repo || '#' || h.number || ' read_via=' || coalesce(to_jsonb(h) ->> 'read_via', '') || ' head_repo=' || coalesce(to_jsonb(h) ->> 'head_repo', '') || ' head_repo_id=' || coalesce(to_jsonb(h) ->> 'head_repo_id', '') || ' state=' || h.state || ' issue=' || coalesce(h.issue_key, ''), '; ' order by h.repo), 'no row') from pull_request_heads h where h.number = %d" "$1"
}

parent_row_of() {
  printf "select coalesce((select 'issue=' || coalesce(h.issue_key, '') || ' head_repo=' || coalesce(to_jsonb(h) ->> 'head_repo', '') || ' head_repo_id=' || coalesce(to_jsonb(h) ->> 'head_repo_id', '') || ' rule=' || coalesce(h.attribution_rule::text, '') || ' title=' || coalesce(h.title, '') from pull_request_heads h where h.repo = '%s' and h.number = %d), 'no row of %s#%d')" \
    "$parent" "$1" "$parent" "$1"
}

uuid() { python3 -c 'import uuid; print(uuid.uuid4())'; }

sql() {
  local section="$1" what="$2"
  shift 2
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -X -q -A -t -v ON_ERROR_STOP=1 "$@" \
    >"$work/sql" 2>&1 || fail "$section" "$what" "psql: $(<"$work/sql")"
}


case "$leg" in
  uninstalled)
    jq -cn --arg f "$fork" --arg p "$parent" --arg h "$h1" --argjson id "$fork_id" \
      '{($f): {installation_id: 1, contents: "read", pull_requests: "read", visibility: "PUBLIC", database_id: $id,
               commits: [$h], parent: $p},
        ($p): {installation_missing: true, installation_id: 2, contents: "read", visibility: "PUBLIC"}}' \
      >"$work/fixture.json"
    ;;
  installed)
    jq -cn --arg f "$fork" --arg p "$parent" --arg h "$h2" --argjson id "$fork_id" \
      '{($f): {installation_id: 1, contents: "read", pull_requests: "read", visibility: "PUBLIC", database_id: $id,
               commits: [$h], parent: $p},
        ($p): {installation_id: 2, contents: "read", pull_requests: "read", visibility: "PUBLIC"}}' \
      >"$work/fixture.json"
    ;;
esac

fake_repos() {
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

fake() { fake_repos "$@"; }

fixture_requests() {
  local code
  code="$(curl -sS --max-time 60 -o "$work/requests.json" -w '%{http_code}' \
    "http://127.0.0.1:$github_port/__fixture/requests" 2>"$work/curl")" || fail "$1" "$2" "$(<"$work/curl")"
  [[ "$code" == 200 ]] || fail "$1" "$2" "the fake GitHub answered HTTP $code: $(head -c 600 "$work/requests.json")"
  [[ -z "$evidence" ]] ||
    jq -c --arg row "$1" --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" '{row: $row, at: $at, answer: .}' \
      "$work/requests.json" >>"$evidence/fixture-requests.jsonl"
}

pull_reads() {
  fixture_requests "$1" "read the fake GitHub's request log"
  reads="$(jq -c --arg k "$parent#$2" '[.log[] | select(.route == "pull" and .key == $k) | .installation]' \
    "$work/requests.json")" || fail "$1" "read the fake GitHub's request log" "unreadable: $(head -c 600 "$work/requests.json")"
}


results_json() {
  cli api --path "/api/v1/issues/$key/results" >"$work/api.out" 2>"$work/api.err" ||
    fail "$1" "dispatch api --path /api/v1/issues/$key/results" "it exited $?: $(<"$work/api.out") $(<"$work/api.err")"
  sed -n '/^{/,$p' "$work/api.out" >"$work/body"
  jq -e '.checks | arrays' "$work/body" >/dev/null 2>&1 ||
    fail "$1" "dispatch api --path /api/v1/issues/$key/results" "no checks in: $(head -c 600 "$work/api.out")"
  keep "$work/body" "$1-results.json"
}


db boot "read the run's database before the server starts" \
  "select count(*) from information_schema.tables where table_schema = 'public'"
[[ "$answer" == 0 ]] ||
  fail boot "the run's database is empty before the server starts" "it holds $answer tables"
pass boot "the run's database held no table before the server started"

start_fakes
if [[ "$leg" == installed ]]; then
  start_nats
  start_ci_listener
  fake setup "seed the fake GitHub with $fork (installation 1, public, id $fork_id, holding $h2) and $parent (installation 2, public)" '.'
  fixture_requests setup "read $parent's id from the fake GitHub"
  parent_id="$(jq -er --arg p "$parent" '.repositories[$p].database_id | numbers' "$work/requests.json")" ||
    fail setup "read $parent's id from the fake GitHub" "$(head -c 600 "$work/requests.json")"
  readonly parent_id
  pass setup "the fake GitHub gives $parent the id $parent_id"
  DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=3s DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY=10s \
    DISPATCH_E2E_NATS_URLS="$nats_url" boot_server setup "the server" "$server_bin"
else
  fake setup "seed the fake GitHub with $fork (installation 1, public, holding $h1) and $parent (public, the App not installed)" '.'
  DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=3s DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY=10s \
    boot_server setup "the server" "$server_bin"
fi


sign_in setup "$login" ", the project's default assignee"
send POST /api/v1/projects "$(jq -cn --arg k "$project" --arg l "$login" --argjson a "$(actor)" \
  '{key: $k, name: "Parent pull requests", default_assignee: $l, actor: $a}')"
want_status 201 setup "create the project $project"
pass setup "created the project $project"
record_fixture_repository_id "$project" "$fork" "$fork_id"

printf 'The parent-pull-requests acceptance run of a pull request of a fork'"'"'s parent.\n' >"$work/spec.md"
create_issue() {
  run setup "create the issue \"$1\"" issue --project "$project" --title "$1" --spec-file "$work/spec.md" --force
  [[ "$(<"$work/out")" =~ Created\ ([A-Z][A-Z0-9]*-[0-9]+): ]] ||
    fail setup "create the issue \"$1\"" "no issue key in: $(<"$work/out")"
  created="${BASH_REMATCH[1]}"
  pass setup "created $created in $project"
  run setup "resolve $created to $fork" issue-update --issue "$created" --repo "$fork"
  pass setup "$created resolves to $fork: $(head -n 1 "$work/out")"
}
create_issue "A pull request of a fork's parent"
readonly key="$created"

{
  printf 'How %s is proved.\n\n:::check{#c1 surface="cli" run="true" negative_control="%s"}\nA pass at the fork'"'"'s commit stands at the head of the parent'"'"'s pull request.\n:::\n' \
    "$key" "$check_control"
  if [[ "$leg" == installed ]]; then
    printf '\n:::check{#c2 surface="cli" ci_check="build" negative_control="Break the build job and its run fails."}\nThe build job passes at the head of the parent'"'"'s pull request.\n:::\n'
    printf '\n:::check{#c3 surface="cli" ci_check="build" ci_repo="%s" negative_control="Break the build job and its run fails."}\nThe build job of %s passes at the head of the parent'"'"'s pull request.\n:::\n' \
      "$fork" "$fork"
  fi
} >"$work/verification.md"
run setup "upload verification.md to $key" artifact --issue "$key" --name verification.md \
  --path "$work/verification.md" --force
if [[ "$leg" == installed ]]; then
  pass setup "uploaded verification.md to $key, holding the before_merge check c1 and the CI checks c2 and c3"
else
  pass setup "uploaded verification.md to $key, holding the before_merge check c1"
fi
hold_roles setup "$key" "tester=$session"

if [[ "$leg" == installed ]]; then
  create_issue "Another issue of the fork"
  readonly other_key="$created"
  readonly installed_title="Fix the widget"
  fake setup "the fake names $parent#9, headed at $h2 on $fork's branch $key-widget (head repository id $fork_id), for $fork's commit $h2" \
    '.[$p].pulls = {"9": {head_sha: $h, state: "open", title: $t, head_repo: $f, head_repo_id: $id,
                          head_ref: $ref, base_ref: "main", updated_at: "2026-12-10T05:13:17Z"}}
     | .[$f].commit_pulls = {($h): ["\($p)#9"]}' \
    --arg f "$fork" --arg p "$parent" --arg h "$h2" --arg ref "$key-widget" --arg t "$installed_title" \
    --argjson id "$fork_id"
  run_tag="$stamp"
  run_base=$((($(date +%s) % 10000000 * 1000 + $$ % 1000) * 100000))
  readonly run_tag run_base
  driven_repo="$parent"
  # shellcheck source-path=SCRIPTDIR source=ci-check-feed.sh
  . "$(dirname "${BASH_SOURCE[0]}")/ci-check-feed.sh"
  # ci-check-feed.sh signs a delivery with a secret of its own; this run's listener is
  # start_ci_listener's, which takes listener_secret.
  post_delivery() {
    local signature
    signature="$(LISTENER_SECRET="$listener_secret" python3 -c 'import hashlib, hmac, os, sys
print(hmac.new(os.environ["LISTENER_SECRET"].encode(), sys.stdin.buffer.read(), hashlib.sha256).hexdigest())' <"$2")" ||
      return 1
    curl -sS -o "$work/listener-body" -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
      -H "X-GitHub-Event: $1" -H "X-GitHub-Delivery: $3" -H "X-Hub-Signature-256: sha256=$signature" \
      --data-binary "@$2" "$listener_url/webhook/github" 2>"$work/curl"
  }
  # ci-check-feed.sh's intake_bound waits for a position of the durable dispatch-ci on
  # ENVOY_NOTIFICATIONS; this server binds the dedicated copy stream, whose position is
  # dispatch-ci-copies (bus.DispatchCICopiesPosition), as the listener's -ci-evidence provisions it.
  await_value setup "the server's CI intake holds a position of the CI copy stream" 1 \
    "select count(*) from ci_event_positions where durable = 'dispatch-ci-copies'"
  lane_active
else
  fake setup "the fake names $parent#7, headed at $h1 on $fork's branch $key-popup, for $fork's commit $h1" \
    '.[$p].pulls = {"7": {head_sha: $h, state: "open", title: "Fix the popup", head_repo: $f, head_repo_id: $id,
                          head_ref: $ref, base_ref: "main", updated_at: "2026-12-10T05:13:17Z"}}
     | .[$f].commit_pulls = {($h): ["\($p)#7"]}' \
    --arg f "$fork" --arg p "$parent" --arg h "$h1" --arg ref "$key-popup" --argjson id "$fork_id"
fi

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

pass_stands_at() {
  local row="$1" number="$2" commit="$3" want compared line named=""
  results_json "$row"
  want="$(jq -cn --arg p "$parent" --argjson n "$number" --arg h "$commit" \
    '{kind: "pull_request", repo: $p, pull_request: $n, commit: $h}')"
  compared="$(jq -c '[.checks[] | select(.block_id == "c1") | .compared_with[]? | {kind, repo, pull_request, commit}]' \
    "$work/body")" || fail "$row" "read c1's compared_with" "unreadable: $(body)"
  jq -e --argjson want "$want" 'any(.[]; . == $want)' <<<"$compared" >/dev/null ||
    fail "$row" "c1 is compared with the head of $parent#$number at $commit" "it is compared with $compared"
  pass "$row" "c1 is compared with $want"
  expect "$row" "a pass of c1 stands: pass_stands.answer is yes" '["yes"]' \
    '[.checks[] | select(.block_id == "c1") | .pass_stands.answer]'
  run "$row" "read the results of $key" results --issue "$key"
  keep "$work/out" "$row-results.txt"
  while IFS= read -r line; do
    if [[ "$line" == *"$parent#$number"*"$commit"* ]]; then
      named="$line"
    fi
  done <"$work/out"
  [[ -n "$named" ]] ||
    fail "$row" "dispatch results names $parent#$number on the line of c1's head" "it printed: $(<"$work/out")"
  pass "$row" "dispatch results names $parent#$number on the line of c1's head:$named"
}

row_pass_stands_at_parent() { pass_stands_at "$1" 7 "$h1"; }

row_installed_read_through_keys_parent() {
  local row="$1"
  run "$row" "record a pass of c1 at $h2" result --issue "$key" --check c1 --verdict pass \
    --commit "$h2" --surface cli --run true \
    --observed "the parent-pull-requests acceptance run recorded it at the fork's commit" \
    --negative-control "$check_control"
  pass "$row" "dispatch result recorded a pass of c1 at $h2"
  await_value "$row" "pull request 9 is stored under $parent alone, read via no fork, its head $fork (id $fork_id), open, credited to $key" \
    "$parent#9 read_via= head_repo=$fork head_repo_id=$fork_id state=open issue=$key" "$(installed_heads_of 9)"
}

row_installed_pass_stands() { pass_stands_at "$1" 9 "$h2"; }

parent_event() {
  jq -c --arg p "$parent" --argjson pid "$parent_id" --arg head "$1" --argjson hid "$fork_id" --arg sha "$h2" \
    --arg ref "$key-widget" --arg title "$2" --arg was "$3" --arg at "$4" '
    def named($full): .full_name = $full | .name = ($full | split("/") | .[1]) | .owner.login = ($full | split("/") | .[0]);
    .action = "edited" | .changes = {title: {from: $was}} | .number = 9 | .installation.id = 2
    | .repository |= (named($p) | .id = $pid | .fork = false)
    | .pull_request |= (.number = 9 | .state = "open" | .merged = false | .merged_at = null
        | .merge_commit_sha = null | .closed_at = null | .title = $title | .body = "" | .updated_at = $at
        | .html_url = "https://github.com/\($p)/pull/9"
        | .head.sha = $sha | .head.ref = $ref | .head.repo |= (named($head) | .id = $hid | .fork = true)
        | .base.ref = "main" | .base.repo |= (named($p) | .id = $pid | .fork = false))' "$fixture"
}

row_installed_event_keeps_credit() {
  local row="$1" title="Fix $other_key" at
  at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  fake "$row" "the fake answers $parent#9 retitled \"$title\", the key of another issue of $fork" \
    '.[$p].pulls["9"] += {title: $t, updated_at: $at}' --arg p "$parent" --arg t "$title" --arg at "$at"
  post_github_webhook pull_request "$(uuid)" "$(parent_event "$fork" "$title" "$installed_title" "$at")"
  await_value "$row" "$parent#9 keeps $key after its own event retitled it \"$title\": head $fork (id $fork_id), rule $attribution_rule" \
    "issue=$key head_repo=$fork head_repo_id=$fork_id rule=$attribution_rule title=$title" "$(parent_row_of 9)"
}

row_installed_renamed_fork_keeps_credit() {
  local row="$1" title="Fix $other_key, from the renamed fork" at
  at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  fake "$row" "the fake renames $fork to $renamed, its id still $fork_id, and answers $parent#9 headed on $renamed" \
    '.[$r] = .[$f] | del(.[$f]) | .[$p].pulls["9"] += {head_repo: $r, title: $t, updated_at: $at}' \
    --arg f "$fork" --arg r "$renamed" --arg p "$parent" --arg t "$title" --arg at "$at"
  post_github_webhook pull_request "$(uuid)" "$(parent_event "$renamed" "$title" "Fix $other_key" "$at")"
  await_value "$row" "$parent#9 keeps $key after an event names its head $renamed, id $fork_id" \
    "issue=$key head_repo=$renamed head_repo_id=$fork_id rule=$attribution_rule title=$title" "$(parent_row_of 9)"
}

row_installed_ci_from_parent() {
  local row="$1" deadline=$((SECONDS + poll_limit)) driven_repo_id verdicts
  # ci-check-feed.sh's feed seeds one repository and names it by driven_repo, with id_of 0
  # as its id. Here a run is of one of two repositories, so in this row's subshell fake
  # writes into the driven repository and id_of 0 answers its GitHub id.
  fake() {
    local section="$1" what="$2" filter="$3"
    shift 3
    fake_repos "$section" "$what" ".[\$driven] |= ($filter)" --arg driven "$driven_repo" "$@"
  }
  id_of() {
    if [[ "$1" == 0 ]]; then printf '%s' "$driven_repo_id"; else printf '%s' "$((run_base + $1))"; fi
  }
  driven_repo="$parent" driven_repo_id="$parent_id"
  runs_at "$row" "a build run of $parent at $h2 that passed" "$h2" "[$(check_run 9001 build success)]"
  driven_repo="$fork" driven_repo_id="$fork_id"
  runs_at "$row" "a build run of $fork at $h2 that failed" "$h2" "[$(check_run 9002 build failure)]"
  while :; do
    results_json "$row"
    verdicts="$(jq -c '[("c2", "c3") as $c | [.checks[] | select(.block_id == $c) | .results[]? | select(.role == "ci")
      | .verdict] | first // "none"]' "$work/body")" || fail "$row" "read the CI results of c2 and c3" "unreadable: $(body)"
    [[ "$verdicts" != '["pass","fail"]' ]] || break
    ((SECONDS < deadline)) ||
      fail "$row" "c2 (ci_check build, no ci_repo) reads pass from $parent's run and c3 (ci_repo $fork) reads fail from $fork's" \
        "they read $verdicts for $poll_limit s: $(jq -c '[.checks[] | select(.block_id == "c2" or .block_id == "c3")
          | {block_id, pass_stands, results: [.results[]? | {role, verdict, commit_sha}]}]' "$work/body")"
    sleep 1
  done
  pass "$row" "c2 (ci_check build, no ci_repo) reads pass from $parent's run, and c3 (ci_repo $fork) reads fail from $fork's"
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
  local row="$1" moved
  fake "$row" "the fake answers $parent#8 merged at $m8, headed at $h8 on $fork's branch $key-second" \
    '.[$p].pulls["8"] = {head_sha: $h, state: "closed", merged: true, merged_at: $at, merge_commit_sha: $m,
                         title: "Fix the menu", head_repo: $f, head_repo_id: $id, head_ref: $ref, base_ref: "main", updated_at: $at}' \
    --arg f "$fork" --arg p "$parent" --arg h "$h8" --arg m "$m8" --arg ref "$key-second" \
    --arg at "2026-12-12T09:00:00Z" --argjson id "$fork_id"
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
  moved="$(grep -F "dispatch delivery: a parent's pull request moved to its own repository" "$server_log" |
    grep -E '(^| )number=8( |$)')" ||
    fail "$row" "the server's log holds \"a parent's pull request moved to its own repository\" with number=8" \
      "its lines of the move: $(grep -F 'moved to its own repository' "$server_log" || printf 'none')"
  pass "$row" "the server's log holds the move: $moved"
}

if [[ "$leg" == installed ]]; then
  # installed-ci-from-parent runs before the rename, since its c3 names the fork by its first name.
  readonly rows=(
    installed-read-through-keys-parent
    installed-pass-stands
    installed-event-keeps-credit
    installed-ci-from-parent
    installed-renamed-fork-keeps-credit
  )
else
  readonly rows=(
    read-through-keys-parent
    pass-stands-at-parent
    timer-reads-with-fork-token
    metrics-caller
    merged-upstream-closes
    no-read-after-close
    move-of-a-stored-fork-row
  )
fi
rows_failed=()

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
