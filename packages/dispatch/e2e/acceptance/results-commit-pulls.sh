#!/usr/bin/env bash

# shellcheck disable=SC2016 # the single-quoted jq filters and SQL name jq and psql variables
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DATABASE_URL=postgres://user@127.0.0.1:5433/results_commit_pulls?sslmode=disable \
         [DISPATCH_E2E_SERVER_BIN=$TMPDIR/bin/dispatchd-test] [DEV_SIGNIN_LOGIN=alice] \
         [RESULTS_COMMIT_PULLS_EVIDENCE_DIR=$TMPDIR/results-commit-pulls] results-commit-pulls.sh
       (DATABASE_URL names an empty database on this machine, which the server migrates)
       RESULTS_COMMIT_PULLS_IDLE_ONLY=1 runs the idle recovery row by itself.
       RESULTS_COMMIT_PULLS_IDLE_SECONDS sets that row's observation time (default 620).
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib-processes.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-processes.sh"
require_env DATABASE_URL
require_commands bun curl go jq openssl psql python3 sha1sum

readonly driver=results-commit-pulls.sh
# shellcheck disable=SC2153,SC2031 # the caller's DATABASE_URL, checked by name above, not a server's
readonly database_url="$DATABASE_URL"
require_local_database
require_server_bin
readonly login="${DEV_SIGNIN_LOGIN:-alice}"
readonly token=e2e-token
readonly evidence="${RESULTS_COMMIT_PULLS_EVIDENCE_DIR:-}"
stamp="$(date +%s)-$$"
readonly stamp
readonly session="results-commit-pulls-$stamp"
readonly repo=acme/widgets fork_repo=acme/forked
readonly fixture="$e2e_dir/../../envoy/scripts/fixtures/github/recorded/pull_request-opened.json"
readonly held_least=$((35 * 3600 + 50 * 60)) held_most=$((72 * 3600))

declare -A sha
for name in X1 X2 X3 X4 X5 N1 G1 P1 I1 Y Y6 F1 F2 F9 D1 D2; do
  sha[$name]="$(printf '%s %s' "$stamp" "$name" | sha1sum | cut -c1-40)"
done
readonly -A sha
readonly key_commits=(X1 X2 X3 X4 X5 N1 G1 P1) fork_commits=(F1 F2)

work_dir
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"
[[ -z "$evidence" ]] || mkdir -p "$evidence"
baseline_signin_key="$(openssl rand -hex 32)"

declare -A pid_of=() base_of=()
live=()

cleanup() {
  local code=$? name log
  for name in "${!pid_of[@]}"; do
    baseline_stop_pid "${pid_of[$name]}"
  done
  stop_processes
  if [[ -n "$evidence" ]]; then
    for log in process-a.log process-b.log process-c.log listener.log nats.log; do
      [[ ! -f "$work/$log" ]] || cp "$work/$log" "$evidence/$log"
    done
  fi
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

boot() {
  DISPATCH_E2E_NATS_URLS="$nats_url" boot_server setup "process-$1" "$server_bin"
  pid_of[$1]="$server_pid"
  base_of[$1]="$base"
  live+=("$1")
}

stop() {
  local kept=() name
  baseline_stop_pid "${pid_of[$1]}"
  unset 'pid_of[$1]'
  for name in "${live[@]}"; do
    [[ "$name" == "$1" ]] || kept+=("$name")
  done
  live=("${kept[@]}")
}

on() {
  base="${base_of[$1]}"
  shift
  send "$@"
}

sql_value() {
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql -X "$database_url" -Atqc "$1" 2>"$work/psql" ||
    printf 'psql failed: %s' "$(<"$work/psql")"
}

wait_value() {
  local waited=0
  until answer="$(sql_value "$2")" && [[ "$answer" == "$3" ]]; do
    ((waited < $1)) || return 1
    sleep 1
    waited=$((waited + 1))
  done
}

uuid() { python3 -c 'import uuid; print(uuid.uuid4())'; }

pull_request_id() {
  bun -e '
    const { pullRequestIdOf } = await import(process.argv[1]);
    console.log(pullRequestIdOf(Number(process.argv[2]), Number(process.argv[3])));
  ' "$e2e_dir/fake-github-ids.ts" "$widgets_id" "$1"
}

pull_request_event() {
  jq -c --arg action "$1" --argjson number "$2" --arg sha "$3" --arg state "$4" --arg body "$5" \
    --arg repo "$repo" --argjson id "$widgets_id" --argjson pull_id "$(pull_request_id "$2")" \
    --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" '
    def here: .id = $id | .full_name = $repo | .name = ($repo | split("/") | .[1]) | .owner.login = ($repo | split("/") | .[0]);
    .action = $action | .number = $number | .installation.id = 1 | .repository |= here
    | .pull_request |= (.id = $pull_id | .number = $number | .state = $state | .merged = false | .merged_at = null
        | .merge_commit_sha = null | .closed_at = (if $state == "closed" then $at else null end)
        | .title = "the held commits driver, pull request \($number)" | .body = $body
        | .updated_at = $at | .html_url = "https://github.com/\($repo)/pull/\($number)"
        | .head.sha = $sha | .head.ref = "topic-\($number)" | .head.repo |= here
        | .base.ref = "main" | .base.repo |= here)' "$fixture"
}

deliver() {
  post_github_webhook pull_request "$(uuid)" "$(pull_request_event "$@")"
}

row_deliver() {
  (deliver "$@") || miss delivered "the listener did not take the $1 delivery of #$2"
}

head_of() {
  printf "select coalesce((select state || '|' || head_sha || '|' || coalesce(issue_key, '') from pull_request_heads where lower(repo) = '%s' and number = %s), 'absent')" \
    "$repo" "$1"
}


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
  local name
  if [[ -n "$row_failure" ]]; then
    printf 'FAIL %s at %s\n' "$row" "$row_failure"
    failed_rows+=("$row")
  else
    printf 'ok %s\n' "$row"
  fi
  read_requests
  [[ -n "$evidence" ]] || return 0
  cp "$work/requests.json" "$evidence/requests-$row.json"
  sql_value "select coalesce(string_agg(repo || ' ' || sha || ' answered=' || answered || ' not_before=' || not_before
      || ' span_seconds=' || extract(epoch from not_before - now())::bigint, E'\n' order by repo, sha), '(no rows)')
    from commit_pull_reads" >"$evidence/holds-$row.txt"
  for name in "${live[@]}"; do
    { curl -sS --max-time 10 "${base_of[$name]}/metrics" 2>&1 || printf 'GET /metrics failed\n'; } |
      grep -E '^(envoy_dispatch_github_requests_total|GET /metrics failed|curl: )' \
        >"$evidence/metrics-$name-$row.txt" || true
  done
}

read_requests() {
  local status
  status="$(curl -sS --max-time 10 -o "$work/requests.json" -w '%{http_code}' \
    "http://127.0.0.1:$github_port/__fixture/requests" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
  if [[ "$status" != 200 ]] || ! jq -e '.routes | type == "object"' "$work/requests.json" >/dev/null 2>&1; then
    jq -n --arg status "$status" '{unreadable: $status}' >"$work/requests.json"
  fi
}

fake_github() {
  local what="$1" method="$2" path="$3" data=()
  [[ $# -lt 4 ]] || data=(-H 'Content-Type: application/json' --data-binary "$4")
  status="$(curl -sS --max-time 10 -o "$work/body" -w '%{http_code}' -X "$method" "${data[@]}" \
    "http://127.0.0.1:$github_port/__fixture/$path" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
  [[ "$status" == 200 ]] || fail setup "$what" "the fake GitHub answered $status: $(body)"
}

count_in() {
  jq -r --arg route "$2" --arg key "$3" \
    'if (.routes | type) == "object" then (.routes[$route][$key].requests // 0 | tostring) else "unread" end' "$1"
}

asks() {
  local of="$repo"
  [[ "$1" != F* ]] || of="$fork_repo"
  count_in "$work/requests.json" commit_pulls "$of@${sha[$1]}"
}

want_asks() {
  local assertion="$1" want="$2" name got
  shift 2
  for name in "$@"; do
    got="$(asks "$name")"
    [[ "$got" == "$want" ]] || miss "$assertion" "$name has $got asks, want $want"
  done
}

span() {
  local of="$repo"
  [[ "$1" != F* ]] || of="$fork_repo"
  sql_value "select coalesce(max(extract(epoch from not_before - now()))::bigint::text, 'none')
    from commit_pull_reads where lower(repo) = '$of' and sha = '${sha[$1]}'"
}

want_span() {
  local assertion="$1" least="$2" most="$3" name got
  shift 3
  for name in "$@"; do
    got="$(span "$name")"
    if ! [[ "$got" =~ ^-?[0-9]+$ ]] || ((got < least || got > most)); then
      miss "$assertion" "$name's span is $got s, want $least to $most s"
    fi
  done
}

want_ended() {
  local got
  got="$(span "$2")"
  [[ "$got" == none ]] || miss "$1" "$2 still has a row, its span $got s"
}

results() {
  on "$1" GET "/api/v1/issues/$2/results"
  if [[ "$status" == 200 ]]; then
    cp "$work/body" "$work/results.json"
  else
    printf '{}' >"$work/results.json"
    miss read "process $1's GET /api/v1/issues/$2/results answered $status: $(body)"
  fi
}

standing() {
  jq -r --arg id "${result_id[$1]}" \
    'first(.checks[]?.results[]? | select(.id == $id) | .commit_stands.answer // "none") // "absent"' \
    "$work/results.json" 2>/dev/null || printf 'unreadable'
}


start_fakes
start_nats
start_ci_listener

widgets_pulls() {
  jq -cn --arg key "$1" --arg y "${sha[Y]}" --arg y6 "${sha[Y6]}" --arg x1 "${sha[X1]}" --arg x2 "${sha[X2]}" '
    def names: if $key == "" then "" else "Dispatch: \($key)" end;
    {"97": {head_sha: $y, state: "open", title: "the held commits driver, pull request 97", head_ref: "topic-97", body: names},
     "96": {head_sha: $y6, state: "open", title: "the held commits driver, pull request 96", head_ref: "topic-96",
            base_repo: "upstream/widgets"},
     "98": {head_sha: $x1, state: "closed", title: "the held commits driver, pull request 98", head_ref: "topic-98",
            body: "Dispatch: NOPE-1"},
     "99": {head_sha: $x2, state: "open", title: "the held commits driver, pull request 99", head_ref: "topic-99", body: names}}'
}
jq -n --arg repo "$repo" --arg fork "$fork_repo" --argjson pulls "$(widgets_pulls "")" \
  --arg x1 "${sha[X1]}" --arg x2 "${sha[X2]}" --arg x3 "${sha[X3]}" --arg x4 "${sha[X4]}" --arg x5 "${sha[X5]}" \
  --arg i1 "${sha[I1]}" --arg n1 "${sha[N1]}" --arg p1 "${sha[P1]}" --arg g1 "${sha[G1]}" \
  --arg d1 "${sha[D1]}" --arg d2 "${sha[D2]}" \
  --arg f1 "${sha[F1]}" --arg f2 "${sha[F2]}" --arg f9 "${sha[F9]}" '
  {($repo): {installation_id: 1, contents: "read", pull_requests: "read", pulls: $pulls,
     commit_pulls: {($x1): [97], ($x2): [97], ($x3): [97], ($x4): [97], ($x5): [97], ($n1): [], ($p1): [96], ($i1): []},
     commits: [$g1, $d1, $d2]},
   ($fork): {installation_id: 1, contents: "read", pull_requests: "read", fork: true,
     pulls: {"95": {head_sha: $f9, state: "open", title: "the held commits driver, pull request 95", head_ref: "topic-95"}},
     commit_pulls: {($f1): [], ($f2): [95]}}}' >"$work/seed.json"
fake_github "seed the fake GitHub with $repo and $fork_repo" PUT repos "@$work/seed.json"
read_requests
widgets_id="$(jq -er --arg repo "$repo" '.repositories[$repo].database_id' "$work/requests.json")" ||
  fail setup "read $repo's numeric id from the fake GitHub" "$(<"$work/requests.json")"
readonly widgets_id
pass setup "seeded the fake GitHub with $repo (id $widgets_id) and $fork_repo, a fork"
if [[ -n "$evidence" ]]; then
  for name in "${!sha[@]}"; do printf '%s %s\n' "$name" "${sha[$name]}"; done | sort >"$evidence/commits.txt"
fi

boot a

base="${base_of[a]}"
sign_in setup "$login" ", the projects' default assignee"
for pair in "RCP $repo" "RCF $fork_repo"; do
  read -r project project_repo <<<"$pair"
  on a POST /api/v1/projects "$(jq -cn --arg k "$project" --arg l "$login" --argjson a "$(actor)" \
    '{key: $k, name: "The held commits driver, \($k)", default_assignee: $l, actor: $a}')"
  want_status 201 setup "create the project $project"
  person_send PUT "/api/v1/projects/$project/default-repository" "$(jq -cn --arg r "$project_repo" '{repo: $r}')"
  want_status 200 setup "set $project_repo as $project's default repository"
  pass setup "created the project $project, whose default repository is $project_repo"
done
checked() {
  on a POST /api/v1/issues "$(jq -cn --arg p "$1" --argjson a "$(actor)" \
    '{project: $p, title: "The held commits driver", spec: "Results whose commits GitHub is asked about.", force: true, actor: $a}')"
  want_status 201 setup "create an issue in $1"
  checked="$(jq -er '.key' "$work/body")" || fail setup "create an issue in $1" "no key: $(body)"
  on a POST "/api/v1/issues/$checked/artifacts" "$(jq -cn --arg k "$checked" --argjson a "$(actor)" \
    '{name: "verification.md", content: "How \($k) is proved.\n\n:::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe one check of \($k).\n:::\n", actor: $a}')"
  want_status 201 setup "write the verification document of $checked"
  pass setup "created $checked in $1, whose verification.md holds the check k1"
}
checked RCP
readonly key="$checked"
checked RCF
readonly fork_key="$checked"
fake_github "name $key in the bodies of #97 and #99" PATCH "repos/$repo" \
  "$(jq -cn --argjson pulls "$(widgets_pulls "$key")" '{pulls: $pulls}')"
declare -A result_id=()
record() {
  on a POST "/api/v1/issues/$1/results" "$(jq -cn --arg c "${sha[$2]}" --argjson a "$(actor)" \
    '{check: "k1", verdict: "pass", commit: $c, negative_control: "Broke the check and saw it fail.", actor: $a}')"
  want_status 201 setup "record a pass of k1 on $1 at $2"
  result_id[$2]="$(jq -er '.result.id' "$work/body")" || fail setup "record a pass of k1 on $1 at $2" "no id: $(body)"
}
for name in "${key_commits[@]}"; do record "$key" "$name"; done
for name in "${fork_commits[@]}"; do record "$fork_key" "$name"; done
pass setup "recorded a pass of k1 on $key at ${key_commits[*]} and on $fork_key at ${fork_commits[*]}"

await_entry setup "process A's intake binds its durable" "${pid_of[a]}" "$work/process-a.log" \
  '.message == "dispatch delivery: NATS consumer bound" and .name == "delivery-events"'
deliver opened 97 "${sha[Y]}" open "Dispatch: $key"
wait_value 30 "select ($(head_of 97)) || ' ' || (select (count(*) >= 1)::text from applied_deliveries where effect = 'pull_request_head')" \
  "open|${sha[Y]}|$key true" ||
  fail setup "the intake writes #97 at Y for $key and records its delivery" \
    "after 30 s the row and the count of pull_request_head effects read: $answer"
pass setup "the intake wrote #97 open at Y for $key and recorded its pull_request_head effect"

fake_github "make G1 a commit GitHub no longer holds" PATCH "repos/$repo" \
  "$(jq -cn --arg g1 "${sha[G1]}" '{gone_commits: [$g1]}')"
fake_github "clear the fake GitHub's counts" PUT requests
pass setup "G1 is gone from $repo, and the fake's counts are cleared"

if [[ "${RESULTS_COMMIT_PULLS_IDLE_ONLY:-}" == 1 ]]; then
  begin idle-api-repairs-only-on-a-results-read
  checked RCP
  readonly idle_key="$checked"
  record "$idle_key" I1
  fake_github 'clear the receiver counts after recording the result' PUT requests
  results a "$idle_key"
  read_requests
  want_asks receiver-control 1 I1
  [[ "$(standing I1)" == other_commit ]] || miss initial-answer 'the first result must stand at another commit'
  results a "$idle_key"
  read_requests
  want_asks still-held 1 I1
  stop a

  idled="$(sql_value "update commit_pull_reads set not_before = now() - interval '1 second'
    where lower(repo) = '$repo' and sha = '${sha[I1]}' and answered
    returning 'seeded'")"
  [[ "$idled" == seeded ]] || fail "$row" 'expire the stored answer' "wanted one expired answer, got $idled"
  fake_github "open #100 without delivering its webhook" PATCH "repos/$repo" \
    "$(jq -cn --arg repo "$repo" --arg sha "${sha[I1]}" --arg issue "$idle_key" --argjson pulls "$(widgets_pulls "$key")" \
      --slurpfile seed "$work/seed.json" '
      {pulls: ($pulls + {"100": {head_sha:$sha, state:"open", title:"Missed webhook", head_ref:"topic-100", body:("Dispatch: " + $issue)}}),
       commit_pulls: ($seed[0][$repo].commit_pulls + {($sha):[100]})}')"
  DISPATCH_E2E_SERVER_ROLES=api boot b
  await_entry "$row" 'process B starts with the API role alone' "${pid_of[b]}" "$work/process-b.log" \
    '.message == "dispatch: roles" and .roles == "api"'
  sleep "${RESULTS_COMMIT_PULLS_IDLE_SECONDS:-620}"
  kill -0 "${pid_of[b]}" 2>/dev/null || fail "$row" 'observe an idle API process' 'the API process stopped during the observation'
  read_requests
  want_asks no-idle-receive 1 I1
  [[ "$(sql_value "$(head_of 100)")" == absent ]] || miss no-idle-write 'the idle process already stored the missed head'
  if [[ -n "$evidence" ]]; then cp "$work/requests.json" "$evidence/requests-idle-before-results.json"; fi

  results b "$idle_key"
  read_requests
  want_asks requested-repair 2 I1
  [[ "$(standing I1)" == at_basis ]] || miss repaired-answer 'the result must stand at the head of the missed pull request'
  [[ "$(sql_value "$(head_of 100)")" == "open|${sha[I1]}|$idle_key" ]] ||
    miss repaired-head 'the Results read did not store the missed head'
  results b "$idle_key"
  read_requests
  want_asks stored-head 2 I1
  finish
  [[ ${#failed_rows[@]} -eq 0 ]]
  exit
fi

boot b


begin first-read-holds
results a "$key"
cp "$work/results.json" "$work/results-key.json"
results a "$fork_key"
t0="$(date +%s)"
read_requests
want_asks asked-once 1 "${key_commits[@]}" "${fork_commits[@]}"
want_span held "$held_least" "$held_most" X1 X2 X3 X4 X5 N1 G1
want_span unheard-spans $((55 * 60)) $((65 * 60)) F2
want_span unheard-spans $((4 * 60)) $((6 * 60)) F1
want_span unrelated-base $((4 * 60)) $((6 * 60)) P1
got="$(sql_value "select count(*) from pull_request_heads where head_sha = '${sha[Y6]}'")"
[[ "$got" == 0 ]] || miss unrelated-base "the unrelated pull request produced $got head rows, want 0"
cp "$work/results-key.json" "$work/results.json"
for name in "${key_commits[@]}"; do
  got="$(standing "$name")"
  [[ "$got" == other_commit ]] || miss answers "$name's result stands $got, want other_commit"
done
finish

begin other-process-asks-nothing
cp "$work/requests.json" "$work/requests-before.json"
results b "$key"
read_requests
before="$(jq -cS '.routes.commit_pulls // "unread"' "$work/requests-before.json")"
after="$(jq -cS '.routes.commit_pulls // "unread"' "$work/requests.json")"
[[ "$before" != '"unread"' && "$before" == "$after" ]] ||
  miss no-asks "the asks moved from $before to $after"
finish

begin no-pull-request-past-the-claim
until_s=$((t0 + 310))
now_s="$(date +%s)"
if ((now_s < until_s)); then
  printf '%s: waiting %s s, to t0 + 310 s, past the claim'"'"'s five minutes\n' "$driver" $((until_s - now_s))
  sleep $((until_s - now_s))
fi
results a "$key"
results b "$key"
read_requests
want_asks held-past-claim 1 N1 G1
got="$(standing G1)"
[[ "$got" == other_commit ]] || miss gone-answer "G1's result stands $got, want other_commit"
finish

begin fork-keeps-the-span
results a "$fork_key"
read_requests
want_asks re-asked 2 F1
want_asks re-asked 1 F2
finish

begin head-write-ends-the-hold
row_deliver opened 98 "${sha[X1]}" open "Dispatch: NOPE-1"
sleep 1
row_deliver closed 98 "${sha[X1]}" closed "Dispatch: NOPE-1"
wait_value 30 "$(head_of 98)" "closed|${sha[X1]}|" ||
  miss delivered "after 30 s #98's row reads $answer, want closed at X1 crediting nobody"
want_ended ended X1
results b "$key"
read_requests
want_asks asked-once-more 2 X1
results a "$key"
read_requests
want_asks asked-once-more 2 X1
want_span held-again "$held_least" "$held_most" X1
finish

begin head-at-commit-is-a-basis
row_deliver opened 99 "${sha[X2]}" open "Dispatch: $key"
wait_value 30 "$(head_of 99)" "open|${sha[X2]}|$key" ||
  miss delivered "after 30 s #99's row reads $answer, want open at X2 for $key"
want_ended ended X2
results a "$key"
read_requests
got="$(standing X2)"
[[ "$got" == at_basis ]] || miss basis "X2's result stands $got, want at_basis"
want_asks no-ask 1 X2
finish

begin restart-asks-nothing
cp "$work/requests.json" "$work/requests-before.json"
stop a
stop b
boot c
results c "$key"
read_requests
for name in X3 X4 X5 N1 G1; do
  earlier="$(count_in "$work/requests-before.json" commit_pulls "$repo@${sha[$name]}")"
  got="$(asks "$name")"
  [[ "$earlier" =~ ^[0-9]+$ && "$got" == "$earlier" ]] ||
    miss no-asks-after-restart "$name has $got asks after the restart, $earlier before"
done
finish

begin deploy-repeat
deploy() {
  local deployed first
  deployed="$(jq -cn --arg r "$repo" --arg c "${sha[$2]}" --arg g "${3:-}" \
    '{repo: $r, program: "e2e-held", commit: $c} + (if $g == "" then {} else {generation: ($g | tonumber)} end)')"
  on c POST /api/v1/deploys "$deployed"
  first="$status"
  on c POST /api/v1/deploys "$deployed"
  [[ "$first" == 201 && "$status" == 200 ]] ||
    miss "$1" "the deploy at $2 answered $first, then $status: $(body); want 201, then 200"
  read_requests
  got="$(count_in "$work/requests.json" commit "$repo@${sha[$2]}")"
  [[ "$got" == 1 ]] || miss "$1" "$2 has $got commit reads, want 1"
}
deploy plain D1
deploy generation D2 3
finish

if [[ "${#failed_rows[@]}" -gt 0 ]]; then
  printf 'FAIL: %s %s of %s rows failed: %s\n' "$driver" "${#failed_rows[@]}" "$rows" "${failed_rows[*]}"
  exit 1
fi
pass "$driver" "complete: every row ok"
