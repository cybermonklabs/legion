#!/usr/bin/env bash
# Drives the GitHub reads of Dispatch's results read end to end as an operator reads them: the
# real envoy-dispatch processes' commit-pulls requests (GET /repos/{o}/{r}/commits/{sha}/pulls)
# for each result commit, across two processes over one database and a restart, while a real
# signed `pull_request` delivery through the real listener and intake moves a head, and the GitHub
# reads of a repeated deploy record. It starts, each on a port the kernel or the OS chooses:
#
#   - the two fakes run-server.sh needs, e2e/fake-envoy.ts and e2e/fake-github.ts, the GitHub
#     stand-in that counts each request by route and key (GET /__fixture/requests);
#   - packages/envoy's natsd, a NATS server with JetStream (lib-processes.sh's start_nats);
#   - the real envoy-listener over that NATS (start_ci_listener), healthy before it takes a signed
#     delivery (post_github_webhook);
#   - this head's envoy-dispatch (or DISPATCH_E2E_SERVER_BIN's) through run-server.sh, with that
#     NATS, so its intake applies what the listener publishes: process A, then process B over the
#     same database, and after both stop, process C.
#
# Setup, in order:
#
#   1. the fakes, natsd and the listener;
#   2. the fake GitHub holds acme/widgets, with pull requests #97 (open, head Y, the issue KEY's),
#      #96 (open, head Y6, of the base repository upstream/widgets), #98 (closed, head X1) and #99
#      (open, head X2, KEY's), whose deliveries the rows post, GitHub naming #97 for X1-X5, nothing
#      for N1 and #96 for P1, and the bare commits G1, D1 and D2; and acme/forked, a fork, with #95
#      (open, head F9), GitHub naming nothing for F1 and #95 for F2. Every commit is the sha1 of the
#      run's tag and its name;
#   3. process A migrates the run's empty database;
#   4. through A: the projects RCP (default repository acme/widgets) and RCF (acme/forked), the
#      issues KEY in RCP and FORK in RCF, each with a verification.md of one before_merge check k1,
#      and a pass of k1 on KEY at X1-X5, N1, G1 and P1 and on FORK at F1 and F2;
#   5. a signed `pull_request` `opened` delivery of #97 at Y, once A's intake has bound its
#      durable; setup waits (at most 30 s) until pull_request_heads holds #97 at Y for KEY and
#      applied_deliveries holds a `pull_request_head` effect, or fails: the real listener and
#      intake recorded the evidence that this deployment hears GitHub's pull_request events;
#   6. G1 becomes a commit GitHub no longer holds, and the fake's counts are cleared, so the reads
#      recording a result made are not counted;
#   7. process B.
#
# Each row prints `== <row>`, then `ok <row>`, or `FAIL <row> at <assertion>` with a line for each
# assertion that failed. Every row runs, whatever an earlier row did, and the driver exits 1 after
# the last row where any row failed. "Asks of S" is the fake's count of commit-pulls requests for
# S (`.routes.commit_pulls["<repo>@<S>"].requests`), and "reads of D" its count of commits
# requests for D (`.routes.commit["acme/widgets@<D>"].requests`). A pair's span is not_before -
# now() of its commit_pull_reads row: "held" is a span of 11 h 50 min to 24 h, and "ended" is no
# row. A result's standing is its commit_stands.answer in GET /api/v1/issues/<KEY>/results.
#
#   first-read-holds                A reads KEY's results, then FORK's (t0 is when both answered):
#                                   asks of X1-X5, N1, G1, P1, F1 and F2 are 1 each (asked-once);
#                                   X1-X5, N1 and G1 are held (held); F2's span is 55 to 65 min
#                                   and F1's 4 to 6 min (unheard-spans). P1's unrelated pull
#                                   request is stored nowhere and keeps only the 4 to 6 min claim
#                                   (unrelated-base). Each of KEY's eight results stands
#                                   other_commit (answers).
#   other-process-asks-nothing      B reads KEY's results: every ask unchanged (no-asks)
#   no-pull-request-past-the-claim  at t0 + 310 s, A and then B read KEY's results: asks of N1 and
#                                   G1 still 1 (held-past-claim); G1's result stands other_commit,
#                                   not unknown (gone-answer)
#   fork-keeps-the-span             A reads FORK's results: asks of F1 2 and of F2 1 (re-asked),
#                                   the control that the driver sees a re-ask where a span is kept
#   head-write-ends-the-hold        signed `opened` and `closed` (not merged) deliveries of #98 at
#                                   X1, naming no issue; once its row is closed at X1, X1 has no row
#                                   (ended); B and then A read KEY's results: asks of X1 2 after B's
#                                   read and still 2 after A's (asked-once-more); X1 held again
#                                   (held-again)
#   head-at-commit-is-a-basis       a signed `opened` delivery of #99 at X2, naming KEY; once its
#                                   row is stored, X2 has no row (ended); A reads KEY's results: X2's
#                                   result stands at_basis (basis); asks of X2 still 1 (no-ask)
#   restart-asks-nothing            A and B stopped, C booted: C reads KEY's results: asks of X3,
#                                   X4, X5, N1 and G1 unchanged (no-asks-after-restart)
#   deploy-repeat                   C records the deploy of e2e-held at D1 twice, then at D2 with
#                                   generation 3 twice: 201 then 200, and reads of D1 1 (plain);
#                                   201 then 200, and reads of D2 1 (generation)
#
# Inputs: DATABASE_URL (an empty database on this machine that the run created and may drop; the
# server migrates it and this driver reads and writes its rows), and optionally
# DISPATCH_E2E_SERVER_BIN (the envoy-dispatch every process serves, default
# $TMPDIR/bin/envoy-dispatch, this head's build; the fakes, natsd and the listener are always this
# tree's), DEV_SIGNIN_LOGIN (the person the dev sign-in route signs in to be the projects' default
# assignee, default alice) and RESULTS_COMMIT_PULLS_EVIDENCE_DIR, which gets commits.txt (each
# commit's name and sha), `requests-<row>.json` (the fake's GET /__fixture/requests after each
# row), `holds-<row>.txt` (commit_pull_reads with each pair's span, after each row),
# `metrics-<process>-<row>.txt` (the envoy_dispatch_github_requests_total lines of each live
# process's GET /metrics after each row, which no row asserts), and process-a.log, process-b.log,
# process-c.log, listener.log and nats.log. Each unmet input is exit 2. The servers accept the
# bearer `e2e-token` (run-server.sh). It stops every process it started when it exits, so the run
# can drop its database.
#
# acceptance/README.md ("results-commit-pulls.sh") names the negative controls, each of which fails
# at named rows, and the one that passes every row.

# shellcheck disable=SC2016 # the single-quoted jq filters and SQL name jq and psql variables
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DATABASE_URL=postgres://user@127.0.0.1:5433/results_commit_pulls?sslmode=disable \
         [DISPATCH_E2E_SERVER_BIN=$TMPDIR/bin/envoy-dispatch] [DEV_SIGNIN_LOGIN=alice] \
         [RESULTS_COMMIT_PULLS_EVIDENCE_DIR=$TMPDIR/results-commit-pulls] results-commit-pulls.sh
       (DATABASE_URL names an empty database on this machine, which the server migrates)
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
# A held answer stands 12 to 24 hours; read some minutes after its claim, its span is at least
# 11 h 50 min. An unheard answer keeps the settle's hour or the claim's five minutes.
readonly held_least=$((11 * 3600 + 50 * 60)) held_most=$((24 * 3600))

# The commits of the run, by name: the sha1 of the run's tag and the name, as ci-check.sh makes
# them, so no two runs share one.
declare -A sha
for name in X1 X2 X3 X4 X5 N1 G1 P1 Y Y6 F1 F2 F9 D1 D2; do
  sha[$name]="$(printf '%s %s' "$stamp" "$name" | sha1sum | cut -c1-40)"
done
readonly -A sha
# The commits KEY's results are at, and FORK's.
readonly key_commits=(X1 X2 X3 X4 X5 N1 G1 P1) fork_commits=(F1 F2)

work_dir
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"
[[ -z "$evidence" ]] || mkdir -p "$evidence"
# Every process signs its cookies with one key, which boot_server hands each of them: a server
# refuses to start beside a live process that signs with a key it does not hold.
baseline_signin_key="$(openssl rand -hex 32)"

# Each server the driver started, by process name, and the live ones in the order they started.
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

# boot NAME: boots process NAME (boot_server) with the run's NATS, which run-server.sh hands it as
# NATS_URLS, so its intake applies the deliveries the listener publishes.
boot() {
  DISPATCH_E2E_NATS_URLS="$nats_url" boot_server setup "process-$1" "$server_bin"
  pid_of[$1]="$server_pid"
  base_of[$1]="$base"
  live+=("$1")
}

# stop NAME: stops process NAME and drops it from the live ones.
stop() {
  local kept=() name
  baseline_stop_pid "${pid_of[$1]}"
  unset 'pid_of[$1]'
  for name in "${live[@]}"; do
    [[ "$name" == "$1" ]] || kept+=("$name")
  done
  live=("${kept[@]}")
}

# on NAME METHOD PATH [JSON]: the agent bearer's request to process NAME (lib.sh's send).
on() {
  base="${base_of[$1]}"
  shift
  send "$@"
}

# sql_value SQL: the one value SQL reads, or `psql failed: <why>`; it never stops the driver.
sql_value() {
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql -X "$database_url" -Atqc "$1" 2>"$work/psql" ||
    printf 'psql failed: %s' "$(<"$work/psql")"
}

# wait_value LIMIT SQL WANT: reads SQL each second, for at most LIMIT seconds, until it reads WANT,
# and fails where it never did; $answer holds the last value read.
wait_value() {
  local waited=0
  until answer="$(sql_value "$2")" && [[ "$answer" == "$3" ]]; do
    ((waited < $1)) || return 1
    sleep 1
    waited=$((waited + 1))
  done
}

# uuid: a fresh delivery id, as GitHub gives each delivery.
uuid() { python3 -c 'import uuid; print(uuid.uuid4())'; }

# pull_request_event ACTION NUMBER HEAD STATE BODY: the body of GitHub's `pull_request` delivery of
# acme/widgets#NUMBER, recorded/pull_request-opened.json with the run's repository, the head HEAD
# in acme/widgets itself, the state STATE (never merged), the body BODY and the time now.
pull_request_event() {
  jq -c --arg action "$1" --argjson number "$2" --arg sha "$3" --arg state "$4" --arg body "$5" \
    --arg repo "$repo" --argjson id "$widgets_id" --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" '
    def here: .full_name = $repo | .name = ($repo | split("/") | .[1]) | .owner.login = ($repo | split("/") | .[0]);
    .action = $action | .number = $number | .installation.id = 1 | .repository |= (here | .id = $id)
    | .pull_request |= (.number = $number | .state = $state | .merged = false | .merged_at = null
        | .merge_commit_sha = null | .closed_at = (if $state == "closed" then $at else null end)
        | .title = "the held commits driver, pull request \($number)" | .body = $body
        | .updated_at = $at | .html_url = "https://github.com/\($repo)/pull/\($number)"
        | .head.sha = $sha | .head.ref = "topic-\($number)" | .head.repo |= here
        | .base.ref = "main" | .base.repo |= (here | .id = $id))' "$fixture"
}

# deliver ACTION NUMBER HEAD STATE BODY: posts that delivery, signed, through the real listener
# (post_github_webhook, which stops the driver where the listener refuses it).
deliver() {
  post_github_webhook pull_request "$(uuid)" "$(pull_request_event "$@")"
}

# row_deliver ACTION NUMBER HEAD STATE BODY: deliver, in a subshell, so a refusal fails the row's
# assertion `delivered` and the rows after it still run.
row_deliver() {
  (deliver "$@") || miss delivered "the listener did not take the $1 delivery of #$2"
}

# head_of NUMBER: acme/widgets#NUMBER's row as `<state>|<head_sha>|<issue_key>`, the SQL a wait
# reads.
head_of() {
  printf "select coalesce((select state || '|' || head_sha || '|' || coalesce(issue_key, '') from pull_request_heads where lower(repo) = '%s' and number = %s), 'absent')" \
    "$repo" "$1"
}

# --- the rows' bookkeeping ----------------------------------------------------------------------

failed_rows=()
rows=0
row=""
row_failure=""

# begin ROW: prints the row's line and starts its assertions.
begin() {
  row="$1"
  rows=$((rows + 1))
  row_failure=""
  printf '== %s\n' "$row"
}

# miss ASSERTION OBSERVED: records that ASSERTION of the row failed, the first one naming the row.
miss() {
  [[ -n "$row_failure" ]] || row_failure="$1"
  printf '  %s: %s\n' "$1" "$2"
}

# finish: prints the row's verdict and keeps the evidence of it: the fake's counts, the
# commit_pull_reads rows and each live process's GitHub request counters.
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

# read_requests: the fake's GET /__fixture/requests, in $work/requests.json. Where the fake does
# not answer 200 with its counts, the file holds no `routes`, so every count read from it is
# `unread`, never 0.
read_requests() {
  local status
  status="$(curl -sS --max-time 10 -o "$work/requests.json" -w '%{http_code}' \
    "http://127.0.0.1:$github_port/__fixture/requests" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
  if [[ "$status" != 200 ]] || ! jq -e '.routes | type == "object"' "$work/requests.json" >/dev/null 2>&1; then
    jq -n --arg status "$status" '{unreadable: $status}' >"$work/requests.json"
  fi
}

# fake_github WHAT METHOD PATH [BODY]: one request to the fake GitHub's /__fixture/PATH, with the
# JSON BODY where it is given (`@FILE` for a file's), which stops the driver at setup step WHAT
# where it does not answer 200.
fake_github() {
  local what="$1" method="$2" path="$3" data=()
  [[ $# -lt 4 ]] || data=(-H 'Content-Type: application/json' --data-binary "$4")
  status="$(curl -sS --max-time 10 -o "$work/body" -w '%{http_code}' -X "$method" "${data[@]}" \
    "http://127.0.0.1:$github_port/__fixture/$path" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
  [[ "$status" == 200 ]] || fail setup "$what" "the fake GitHub answered $status: $(body)"
}

# count_in FILE ROUTE KEY: the requests of ROUTE for KEY in FILE, a read_requests answer, or
# `unread` where FILE holds no counts.
count_in() {
  jq -r --arg route "$2" --arg key "$3" \
    'if (.routes | type) == "object" then (.routes[$route][$key].requests // 0 | tostring) else "unread" end' "$1"
}

# asks NAME: the commit-pulls requests for commit NAME, of acme/forked for F1 and F2 and of
# acme/widgets for every other, in the last read_requests.
asks() {
  local of="$repo"
  [[ "$1" != F* ]] || of="$fork_repo"
  count_in "$work/requests.json" commit_pulls "$of@${sha[$1]}"
}

# want_asks ASSERTION COUNT NAME...: each commit NAME has COUNT asks in the last read_requests.
want_asks() {
  local assertion="$1" want="$2" name got
  shift 2
  for name in "$@"; do
    got="$(asks "$name")"
    [[ "$got" == "$want" ]] || miss "$assertion" "$name has $got asks, want $want"
  done
}

# span NAME: the seconds from now to not_before of commit NAME's commit_pull_reads row, the latest
# where spellings of its repository hold several; `none` where it has no row.
span() {
  local of="$repo"
  [[ "$1" != F* ]] || of="$fork_repo"
  sql_value "select coalesce(max(extract(epoch from not_before - now()))::bigint::text, 'none')
    from commit_pull_reads where lower(repo) = '$of' and sha = '${sha[$1]}'"
}

# want_span ASSERTION LEAST MOST NAME...: each commit NAME's span is LEAST to MOST seconds.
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

# want_ended ASSERTION NAME: commit NAME has no commit_pull_reads row.
want_ended() {
  local got
  got="$(span "$2")"
  [[ "$got" == none ]] || miss "$1" "$2 still has a row, its span $got s"
}

# results NAME KEY: process NAME reads KEY's results into $work/results.json; a read that does not
# answer 200 fails ASSERTION `read`.
results() {
  on "$1" GET "/api/v1/issues/$2/results"
  if [[ "$status" == 200 ]]; then
    cp "$work/body" "$work/results.json"
  else
    printf '{}' >"$work/results.json"
    miss read "process $1's GET /api/v1/issues/$2/results answered $status: $(body)"
  fi
}

# standing NAME: the commit_stands answer of the result recorded at commit NAME, in the last
# results read; `absent` where that read holds no such result.
standing() {
  jq -r --arg id "${result_id[$1]}" \
    'first(.checks[]?.results[]? | select(.id == $id) | .commit_stands.answer // "none") // "absent"' \
    "$work/results.json" 2>/dev/null || printf 'unreadable'
}

# --- setup --------------------------------------------------------------------------------------

# 1. The fakes, the bus and the listener.
start_fakes
start_nats
start_ci_listener

# 2. The fake GitHub. widgets_pulls KEY is acme/widgets' pull requests, #97's and #99's bodies
# naming KEY where it is given; the issue does not exist before process A writes it.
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
  --arg n1 "${sha[N1]}" --arg p1 "${sha[P1]}" --arg g1 "${sha[G1]}" \
  --arg d1 "${sha[D1]}" --arg d2 "${sha[D2]}" \
  --arg f1 "${sha[F1]}" --arg f2 "${sha[F2]}" --arg f9 "${sha[F9]}" '
  {($repo): {installation_id: 1, contents: "read", pull_requests: "read", pulls: $pulls,
     commit_pulls: {($x1): [97], ($x2): [97], ($x3): [97], ($x4): [97], ($x5): [97], ($n1): [], ($p1): [96]},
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

# 3. Process A migrates the run's empty database as it boots.
boot a

# 4. The projects, the issues, their checks and the results, through A.
base="${base_of[a]}"
sign_in setup "$login" ", the projects' default assignee"
for pair in "RCP $repo" "RCF $fork_repo"; do
  read -r project project_repo <<<"$pair"
  on a POST /api/v1/projects "$(jq -cn --arg k "$project" --arg l "$login" --argjson a "$(actor)" \
    '{key: $k, name: "The held commits driver, \($k)", default_assignee: $l, actor: $a}')"
  want_status 201 setup "create the project $project"
  # The default repository is a setting, which needs the settings scope: the signed-in person
  # holds it, and the agent bearer does not.
  person_send PUT "/api/v1/projects/$project/default-repository" "$(jq -cn --arg r "$project_repo" '{repo: $r}')"
  want_status 200 setup "set $project_repo as $project's default repository"
  pass setup "created the project $project, whose default repository is $project_repo"
done
# checked PROJECT: an issue of PROJECT whose verification.md holds the before_merge check k1, in
# $checked.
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
# #97's and #99's bodies name KEY from here on, as GitHub answers them.
fake_github "name $key in the bodies of #97 and #99" PATCH "repos/$repo" \
  "$(jq -cn --argjson pulls "$(widgets_pulls "$key")" '{pulls: $pulls}')"
declare -A result_id=()
# record ISSUE NAME: a pass of k1 on ISSUE at commit NAME, its id in result_id[NAME].
record() {
  on a POST "/api/v1/issues/$1/results" "$(jq -cn --arg c "${sha[$2]}" --argjson a "$(actor)" \
    '{check: "k1", verdict: "pass", commit: $c, negative_control: "Broke the check and saw it fail.", actor: $a}')"
  want_status 201 setup "record a pass of k1 on $1 at $2"
  result_id[$2]="$(jq -er '.result.id' "$work/body")" || fail setup "record a pass of k1 on $1 at $2" "no id: $(body)"
}
for name in "${key_commits[@]}"; do record "$key" "$name"; done
for name in "${fork_commits[@]}"; do record "$fork_key" "$name"; done
pass setup "recorded a pass of k1 on $key at ${key_commits[*]} and on $fork_key at ${fork_commits[*]}"

# 5. #97 opened at Y, delivered once A's intake has bound its durable, which takes new messages
# only. The durable is read by its name: its filter subjects are this build's or, under an older
# NATS grant, generation 2's one filter.
await_entry setup "process A's intake binds its durable" "${pid_of[a]}" "$work/process-a.log" \
  '.message == "dispatch delivery: NATS consumer bound" and .name == "delivery-events"'
deliver opened 97 "${sha[Y]}" open "Dispatch: $key"
wait_value 30 "select ($(head_of 97)) || ' ' || (select (count(*) >= 1)::text from applied_deliveries where effect = 'pull_request_head')" \
  "open|${sha[Y]}|$key true" ||
  fail setup "the intake writes #97 at Y for $key and records its delivery" \
    "after 30 s the row and the count of pull_request_head effects read: $answer"
pass setup "the intake wrote #97 open at Y for $key and recorded its pull_request_head effect"

# 6. G1 gone, and every count cleared.
fake_github "make G1 a commit GitHub no longer holds" PATCH "repos/$repo" \
  "$(jq -cn --arg g1 "${sha[G1]}" '{gone_commits: [$g1]}')"
fake_github "clear the fake GitHub's counts" PUT requests
pass setup "G1 is gone from $repo, and the fake's counts are cleared"

# 7. Process B, over the same database.
boot b

# --- rows ---------------------------------------------------------------------------------------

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
# deploy WHAT COMMIT [GENERATION]: process C records the deploy of e2e-held at COMMIT twice; the
# first answers 201 and the repeat 200, and the fake counts one read of COMMIT.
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
