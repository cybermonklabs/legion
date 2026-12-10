#!/usr/bin/env bash
# The check c-paged-page: each load of the priority page sends a first page of at most 200 rows
# beside one whole read, the reads its first rows come from answer within 75 ms at p90 on R1's
# corpus of production's counts, and filters and sorts apply over the whole result. The priorities
# page's two fault lists keep the same per-request bound. listAll, which the issues table actions
# call, must send exactly main's single request; its time beside main's single read is printed as
# information. The 75 ms lab bound stands for production's 200 ms: production's server answers
# these reads slower than the lab's by a factor measured on the same statements.
#
# The paged work table starts its first page and one whole read together. It draws the first page
# as soon as it answers, and swaps to the whole list when the whole read answers; what waits for
# the whole read is written once, on `AllInContext`
# (web/src/features/project/issues-table-columns.tsx). Once the whole list is in, nothing reads
# the first page again: a refresh, listAll and Start next use the whole read. The wait adds no
# request to an ordinary load or to an action on a table whose whole read is in.
#
# Run from packages/dispatch, where Postgres, Go, Bun and Playwright's Chromium are installed: it
# runs in a build Job. DISPATCH_TEST_DATABASE_URL names a loopback Postgres server on which this
# run makes a database of its own and drops it at its end. NODE_NAME, which the build Job sets to
# its node's name (the downward API's spec.nodeName), names the node in the listAll timing line;
# unset, the line names it `unnamed`.
#
# The form in which the checkout's web app reads the in-flight fault list is an input of the run,
# read before the seed; listAll is the whole read in both forms. By default the list draws a first
# page of ISSUE_PAGE_ROWS rows, the count web/src/api/issue-pages.ts exports, beside its whole read,
# and the run times listAll beside such a first page and checks the requests it sends. The run
# cannot measure a checkout that does not export the count, however the import fails: a moved
# module, a renamed constant or a broken import would otherwise read as a checkout whose app reads
# the list whole, and the run would time reads the app no longer sends. READS_WHOLE=1, which only
# the check's control at the merge base sets, names the whole form, whose web app holds no such
# module; the run then cannot measure a checkout that does export the count, whose app draws a
# first page of what the run would read whole. It prints the form it reads in.
#
# Its steps, in order:
#   1. The seed: TestWriteTheListCorpusForABrowser (packages/envoy/internal/dispatch/api) writes
#      the corpus and fills priority_members into that database, and leaves it there.
#   2. The server: e2e/harness-up.ts, whose Dispatch server is e2e/run-server.sh over that
#      database with the web app this step builds; the server's access log goes to a file of the
#      run. The last open issue of priority-01 in the server's order (status, then rank) is given
#      an assignee no other issue has: a closed issue takes none (409 ISSUE_CLOSED).
#   3. The browser: e2e/priority-page-lab.e2e.ts opens /priorities/priority-01 in 20 fresh
#      contexts, one at a time, each with `User-Agent: priority-page-lab/<n>`, lets every read of
#      the work through - the first page and the whole read beside it - each under its own user
#      agent (`priority-page-lab/<n>/<place>`), and records the reads its first rows come from
#      (the first to answer among the reads whose rows hold them: the first page, unless the
#      whole read answered first) and the time from navigation to the first row. This script
#      reads each read's elapsed_ms from the access log by that user agent. One more context
#      waits until the table says every issue is in, filters by that assignee, then opens the page
#      with every status, waits again and sorts by
#      Key, descending. A third opens the page twice with the view already set - the Key sort,
#      then that sort with the assignee filter - holds each load's whole read in the browser until
#      it has read the table drawn from the first page alone, then lets it through and reads the
#      table again: the table must draw no part of the result as the whole. It counts the whole
#      reads held for each load and writes the counts to its JSON. Without READS_WHOLE a load that
#      held none cannot be measured (exit 2), unless an earlier line already missed, which keeps
#      exit 1.
#   4. The callers outside the first rows, 20 runs each. The in-flight fault list sends its first
#      page and one whole read together, as the web app does; the parked list stays whole. listAll
#      is timed where the app calls it (`listall_spans` in lib.sh): the checkout's own client sends
#      each read through a fetch that passes it on to the server, and a read's span runs from its
#      first request to the end of its last answer, on that one process's clock. Each run first
#      sends main's single read of the listing alone, then the checkout's own listAll
#      (`everyAdvancesIssue`) beside its own first page. The verdict on listAll is that it sends
#      exactly main's single request (`listall_check` in lib.sh); its time against the single
#      read's in the same run is information (`listall_line`), with both server times and the
#      node. READS_WHOLE=1 times main's single read alone, as information too.
#
# It prints the check's lines, each exactly as the check's `run` greps it:
#   the first rows: p90 N ms over 20 loads, at most 75 ms          (or `, over 75 ms`)
#     (and, where a read of a load answered other than 200, `the first rows: reads answered other
#      than 200 (...)`, which fails the run)
#   navigation to the first row: p90 N ms over M loads
#   paged: every load sent a first-page read with a limit of at most 200 that answered 200
#     (or `paged: N of 20 loads sent no first-page read with a limit of at most 200 that answered
#      200`)
#   whole result: the assignee filter shows the issue on the last page   (or `does not show`)
#   whole result: the key sort shows the highest key first               (or `does not show`)
#   while the whole read is held: the filter and the sort show no partial result, then the whole result
#            (or `while the whole read is held: a filter or a sort shows a partial result (...)`,
#            or `... does not show the whole result once the whole read is in (...)`, or `... not
#            measured; held no whole read and an earlier check failed`)
#   the in-flight fault list: p90 N ms over M reads, at most 75 ms       (or `, over 75 ms`)
#   the parked fault list: p90 N ms over M reads, at most 75 ms          (or `, over 75 ms`)
#   listAll: the table actions send only the whole read timed here
#            (or `... send other reads than the whole read timed here (...)`; not printed under
#            READS_WHOLE=1)
# It also prints its chosen form first (`reads: ...`), how many loads drew their first rows from a
# read that is no page of at most 200 rows (`the first rows: N of 20 loads drew them ...`), the
# held requests of the third context's two loads (`held requests: the key sort N; the assignee
# filter M`), the listAll timing (`listAll timing (information): p90 N ms over 20 runs, R times
# main's single read p90 of B ms; server p90 S ms against V ms; first page p90 F ms; node X`, or
# under READS_WHOLE=1 `... over 20 runs of main's single read alone; server p90 S ms; node X`) and,
# in the paged form, a `listAll split, ...` line that splits the listAll's, the single read's and
# the first page's spans into server time and client and connection overhead; no grep of the check
# reads them.
#
# Exit codes: 0 every line holds; 1 a line misses, a load showed no row, or a measured read or a
# read of a load answered other than 200; 2 the run cannot measure (a tool or an input missing, a
# step that failed, the server not answering, an access log line not found, a paged load that held
# no whole read).
#
# From packages/dispatch, `bun test e2e/__tests__/priority-page-lab.test.ts` runs the form's
# choice against stand-ins of every tool the steps after it start.

set -uo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_TEST_DATABASE_URL=postgres://user@127.0.0.1:5432/postgres [READS_WHOLE=1] \
         bash e2e/acceptance/priority-page-lab.sh      (from packages/dispatch)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_TEST_DATABASE_URL
require_commands bun bunx go psql curl jq sort od
loopback_database_url "$DISPATCH_TEST_DATABASE_URL" ||
  cannot_measure "DISPATCH_TEST_DATABASE_URL names no loopback Postgres server, which the harness's dev sign-in needs"
[[ -f package.json && -d e2e && -d ../envoy ]] || cannot_measure "run this from packages/dispatch"

readonly priority=priority-01 loads=20 reads=20 bound_ms=75 most_rows=200
readonly agent_prefix=priority-page-lab assignee=priority-page-lab-assignee
readonly token=e2e-token
readonly admin_url="$DISPATCH_TEST_DATABASE_URL"

work_dir
database="priority_page_lab_$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
readonly database
made_database=0
harness=''
cleanup() {
  local code=$?
  if [[ -n "$harness" ]]; then
    kill "$harness" 2>/dev/null
    wait "$harness" 2>/dev/null
  fi
  if ((made_database)); then
    env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$admin_url" -qc \
      "drop database if exists $database with (force)" >/dev/null 2>&1 || true
  fi
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# The form in which the checkout's web app reads the in-flight fault list (step four),
# taken before anything is seeded or built, so that a run that cannot measure ends at once.
case "${READS_WHOLE:-}" in
  '') reads_whole=0 ;;
  1) reads_whole=1 ;;
  *) cannot_measure "READS_WHOLE is $READS_WHOLE: only 1 sets it" ;;
esac
readonly reads_whole
readonly page_module="$PWD/web/src/api/issue-pages.ts"
if ((reads_whole)); then
  read_issue_page_rows "$page_module" whole
  printf 'reads: the in-flight fault list and listAll whole (READS_WHOLE=1)\n'
else
  read_issue_page_rows "$page_module"
  printf 'reads: the in-flight fault list draws a first page of %d rows (ISSUE_PAGE_ROWS) beside its whole read; listAll is the whole read\n' "$page_rows"
fi
readonly page_rows

# The corpus's database: the admin URL with its database replaced, its options kept.
query=''
[[ "$admin_url" != *\?* ]] || query="?${admin_url#*\?}"
prefix="${admin_url%%\?*}"
readonly corpus_url="${prefix%/*}/$database$query"
env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$admin_url" -v ON_ERROR_STOP=1 -qc \
  "create database $database" >"$work/psql" 2>&1 ||
  cannot_measure "create database $database: $(head -c 600 "$work/psql")"
made_database=1

# First, the seed.
(cd ../envoy && DISPATCH_LIST_CORPUS_URL="$corpus_url" go test ./internal/dispatch/api \
  -run '^TestWriteTheListCorpusForABrowser$' -count=1 -v -timeout 40m) >"$work/seed.log" 2>&1
seeded=$?
grep -q '^--- PASS: TestWriteTheListCorpusForABrowser ' "$work/seed.log" && ((seeded == 0)) ||
  cannot_measure "the seed did not write the corpus (go test exited $seeded): $(tail -c 1500 "$work/seed.log")"
corpus_line="$(grep -o 'corpus: [0-9]* issues.*' "$work/seed.log" | head -1)"
printf 'seed: %s\n' "${corpus_line:0:200}"

# Second, the server, over the built web app.
{ bun run build:contracts && bun run build:web; } >"$work/build.log" 2>&1 ||
  cannot_measure "the web app did not build: $(tail -c 1500 "$work/build.log")"
DATABASE_URL="$corpus_url" bun e2e/harness-up.ts >"$work/exports" 2>"$work/server.log" &
harness=$!
# The harness holds each listener to a bound of its own (e2e/harness-listeners.ts), as
# with-harness.sh says, so this waits only while it is alive.
until grep -q '^export DISPATCH_E2E_REUSE_SERVERS=1$' "$work/exports"; do
  kill -0 "$harness" 2>/dev/null ||
    cannot_measure "the harness stopped before it was up: $(tail -c 1500 "$work/server.log")"
  sleep 1
done
# shellcheck disable=SC1091 # the stack's own exports, written by e2e/harness-up.ts above
. "$work/exports"
readonly base="http://127.0.0.1:$DISPATCH_E2E_PORT"
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

# get OUT PATH AGENT: one GET of PATH with the bearer as AGENT, its body in OUT. Sets `code`.
get() {
  code="$(curl -sS --compressed --max-time 60 -o "$1" -w '%{http_code}' -H "@$work/auth" \
    -A "$3" "$base$2" 2>"$work/curl")" || code=000
}

quoted="$(q "$priority")"
# The last open issue in the server's order takes the assignee: a closed one takes none (409
# ISSUE_CLOSED), and the page opens on the open issues.
get "$work/total.json" "/api/v1/issues?advances=$quoted&open=true&limit=1&offset=0" "$agent_prefix/setup"
[[ "$code" == 200 ]] || cannot_measure "the server did not answer the listing of $priority: HTTP $code"
total="$(jq -r '.total' "$work/total.json")"
[[ "$total" =~ ^[1-9][0-9]*$ ]] || cannot_measure "the listing of $priority counts $total issues"
get "$work/last.json" "/api/v1/issues?advances=$quoted&open=true&limit=1&offset=$((total - 1))" "$agent_prefix/setup"
assigned="$(jq -r '.issues[0].key // empty' "$work/last.json")"
[[ -n "$assigned" ]] || cannot_measure "no last issue of $priority in the server's order: HTTP $code"
signed="$(curl -sS -o /dev/null -w '%{http_code}' "$base/auth/_dev/signin?login=$assignee" 2>&1)"
[[ "$signed" == 302 ]] || cannot_measure "the dev sign-in of $assignee answered $signed"
written="$(curl -sS -o "$work/patch.json" -w '%{http_code}' -X PATCH -H "@$work/auth" \
  -H 'Content-Type: application/json' -A "$agent_prefix/setup" \
  --data-binary "$(jq -cn --arg a "$assignee" '{assignee: $a, actor: {kind: "session", id: "priority-page-lab"}}')" \
  "$base/api/v1/issues/$assigned" 2>&1)"
[[ "$written" == 200 ]] ||
  cannot_measure "giving $assigned the assignee $assignee answered $written: $(head -c 300 "$work/patch.json")"
printf '%s: %s open issues; %s, the last in the server'"'"'s order, is assigned to %s\n' \
  "$priority" "$total" "$assigned" "$assignee"

# Third, the browser.
PRIORITY_PAGE_LAB_OUT="$work/browser.json" PRIORITY_PAGE_LAB_PRIORITY="$priority" \
  PRIORITY_PAGE_LAB_LOADS="$loads" PRIORITY_PAGE_LAB_ASSIGNEE="$assignee" \
  PRIORITY_PAGE_LAB_ASSIGNED="$assigned" \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium-alone \
  e2e/priority-page-lab.e2e.ts --workers=1 --reporter=line >"$work/playwright.log" 2>&1
browsed=$?
[[ -s "$work/browser.json" ]] && ((browsed == 0)) ||
  cannot_measure "the browser run did not finish (Playwright exited $browsed): $(tail -c 2000 "$work/playwright.log")"

# Fourth, the callers outside the first rows, 20 runs. The in-flight fault list is read as the web
# app reads it: in the paged form its first page and one whole read sent together. The access log
# supplies each request's server time. listAll is timed after them, where the app calls it.
in_flight="/api/v1/issues?advances=none&status=in_progress&status=testing&status=needs_review&status=retro&open=true"
parked="/api/v1/issues?advances=any&own=true&status=backlog&status=icebox&moved=true&open=true"
declare -A failed_reads=()
# read_as FORM PATH N: one read of a listing in the checkout's form. The whole read goes under the
# user agent `<prefix>/FORM/N`, the first page under `<prefix>/FORM/N/first`.
read_as() {
  local form="$1" path="$2" directory="$work/$1-$3" response
  local -a pids=()
  mkdir -p "$directory"
  if ((!reads_whole)); then
    (
      get "$directory/first" "$path&limit=$page_rows&offset=0" "$agent_prefix/$form/$3/first"
      printf '%s\n' "$code" >"$directory/first-status"
    ) &
    pids+=("$!")
  fi
  (
    get "$directory/whole" "$path" "$agent_prefix/$form/$3"
    printf '%s\n' "$code" >"$directory/whole-status"
  ) &
  pids+=("$!")
  wait "${pids[@]}"
  read -r response <"$directory/whole-status"
  [[ "$response" == 200 ]] || failed_reads[$form]+="$response "
  if ((!reads_whole)); then
    read -r response <"$directory/first-status"
    [[ "$response" == 200 ]] || failed_reads[$form]+="$response "
  fi
}
for ((i = 1; i <= reads; i++)); do
  read_as in-flight "$in_flight" "$i"
  get "$work/body" "$parked" "$agent_prefix/parked/$i"
  [[ "$code" == 200 ]] || failed_reads[parked]+="$code "
done
# listAll, timed where the app calls it: the checkout's own client and listAll (`listall_spans`).
if ((reads_whole)); then
  listall_spans "$PWD/web/src/api" whole "$reads" "$priority"
else
  listall_spans "$PWD/web/src/api" paged "$reads" "$priority"
fi
while read -r form response; do
  failed_reads[$form]+="$response "
done <"$work/listall-failed"
sleep 2

# The access log's request lines of an issue list read: `<user agent> <status> <elapsed_ms>`, in
# the order the server wrote them.
readonly agent_field=' user_agent=([^ ]+) '
: >"$work/reads"
while IFS= read -r line; do
  line=" $line "
  [[ "$line" == *' msg="dispatch: request" '* && "$line" == *' method=GET '* &&
    "$line" == *' route=/api/v1/issues '* && "$line" =~ $agent_field ]] || continue
  agent="${BASH_REMATCH[1]}"
  [[ "$agent" == "$agent_prefix/"* ]] || continue
  request_fields "$line" 'an access log line'
  printf '%s %s %s\n' "$agent" "$status" "$elapsed" >>"$work/reads"
done <"$work/server.log"

failed=0
# verdict NAME FILE COUNT NOUN: the p90 of FILE's numbers against the bound, as NAME's line.
verdict() {
  local value
  value="$(p90 "$2")"
  if ((value <= bound_ms)); then
    printf '%s: p90 %d ms over %d %s, at most %d ms\n' "$1" "$value" "$3" "$4" "$bound_ms"
  else
    printf '%s: p90 %d ms over %d %s, over %d ms\n' "$1" "$value" "$3" "$4" "$bound_ms"
    failed=1
  fi
}

# The first rows: every read of the priority's work a load sends reaches the server, the first page
# and the whole read beside it, each under a user agent of its own (`<prefix>/<n>/<place>`, its
# place in the order the load sent it), and the read its first rows came from is the one the spec
# names: the first of them to answer among those whose rows hold the first rows. A load's time is
# the longest of the reads it names. Each load must send a first-page read that answered 200
# (`load_reads`), whichever read its first rows came from: where the whole read answers first, a
# person sees the whole list at once. Any read of a load that answered other than 200 fails the
# run, as a measured read does.
: >"$work/first" && : >"$work/navigation"
firstless=0 rowless=0 unlimited_loads=0
refused_reads=()
for ((n = 1; n <= loads; n++)); do
  jq -e --argjson n "$n" '.loads[$n - 1]' "$work/browser.json" >"$work/load.json" ||
    cannot_measure "the browser run recorded no load $n"
  load_reads "$n"
  ((load_first)) || firstless=$((firstless + 1))
  for refused in "${load_refused[@]}"; do refused_reads+=("load $n $refused"); done
  mapfile -t behind < <(jq -r '.behind[]' "$work/load.json")
  ((${#behind[@]} > 0)) || cannot_measure "load $n names no read its first rows came from"
  longest=-1 load_unpaged=0
  for index in "${behind[@]}"; do
    read -r _ elapsed <<<"${load_lines[index]}"
    ((elapsed > longest)) && longest=$elapsed
    url="${load_sent[index]}"
    limit=''
    [[ "$url" =~ [?\&]limit=([0-9]+)(\&|$) ]] && limit="${BASH_REMATCH[1]}"
    [[ -n "$limit" ]] && ((10#$limit >= 1 && 10#$limit <= most_rows)) || load_unpaged=1
  done
  printf '%d\n' "$longest" >>"$work/first"
  unlimited_loads=$((unlimited_loads + load_unpaged))
  shown="$(jq -r '.firstRowMs // empty' "$work/load.json")"
  if [[ -n "$shown" ]]; then printf '%d\n' "$shown" >>"$work/navigation"; else rowless=$((rowless + 1)); fi
done
if ((${#refused_reads[@]})); then
  printf 'the first rows: reads answered other than 200 (%s)\n' \
    "$(printf '%s; ' "${refused_reads[@]}" | head -c 600)"
  failed=1
fi
verdict 'the first rows' "$work/first" "$loads" loads
navigation_line "$work/navigation"
if ((rowless)); then
  printf 'the first rows: %d of %d loads showed no row\n' "$rowless" "$loads"
  failed=1
fi
# Information no grep reads: how many loads drew their first rows from a read that is no page of
# at most most_rows rows (the whole read, where it answered first, or a page over that).
printf 'the first rows: %d of %d loads drew them from a read that is no page of at most %d rows\n' \
  "$unlimited_loads" "$loads" "$most_rows"
paged_line "$firstless" "$loads"
((firstless == 0)) || failed=1

# The whole result, from the one more context.
if [[ "$(jq -r '.whole.assigneeShown' "$work/browser.json")" == true ]]; then
  printf 'whole result: the assignee filter shows the issue on the last page\n'
else
  printf 'whole result: the assignee filter does not show the issue on the last page\n'
  failed=1
fi
highest="$(jq -r '.whole.highest // empty' "$work/browser.json")"
first_key="$(jq -r '.whole.first // empty' "$work/browser.json")"
[[ -n "$highest" ]] || cannot_measure "the browser run read no highest key of $priority"
if [[ "$first_key" == "$highest" ]]; then
  printf 'whole result: the key sort shows the highest key first\n'
else
  printf 'whole result: the key sort does not show the highest key first (%s, not %s)\n' \
    "${first_key:-no row}" "$highest"
  failed=1
fi

# The shared verdict also requires real intercepted requests in paged mode. A prior functional
# failure keeps exit 1, so a bad first-page limit is not replaced by a secondary harness error.
held_whole_read_line "$work/browser.json" "$reads_whole" "$highest" "$assigned" "$failed"

# The reads outside the page's first rows. A listing read in pages counts both its requests.
for form in in-flight parked listall; do
  awk -v p="$agent_prefix/$form/" 'index($1, p) == 1 { print $3 }' "$work/reads" >"$work/elapsed-$form"
  [[ -s "$work/elapsed-$form" ]] || cannot_measure "the access log holds no read of $agent_prefix/$form"
done
declare -A name=([in-flight]='the in-flight fault list' [parked]='the parked fault list' [listall]=listAll [listall-single]='listAll single read')
for form in in-flight parked; do
  verdict "${name[$form]}" "$work/elapsed-$form" "$(wc -l <"$work/elapsed-$form")" reads
done
# listAll: the verdict is `listall_check`, whether the table actions send exactly main's single
# request (the checkout's own listAll, as `listall_spans` ran it). Its timing, as `listall_spans`
# took it where the app calls it, is information and no verdict (`listall_line`): against main's
# single read of the same listing in the same run, with the server's times, the first page and the
# node (NODE_NAME) beside it.
if ((!reads_whole)); then
  listall_check "/api/v1/issues?advances=$quoted"
  ((listall_same)) || failed=1
fi
span="$(p90 "$work/listall-span")"
node="${NODE_NAME:-unnamed}"
if ((reads_whole)); then
  listall_line "$span" '' '' "$(p90 "$work/elapsed-listall")" '' "$node"
else
  # Split each listAll span into the server's time for that request (its access log line's
  # elapsed_ms) and the rest, the client and connection overhead: the checkout's listAll sent
  # beside the first page, main's single read sent alone, and the first page.
  single_p90="$(p90 "$work/listall-single-span")"
  awk -v whole="$agent_prefix/listall/" -v single="$agent_prefix/listall-single/" '
    FILENAME == ARGV[1] { whole_span[FNR] = $1; next }
    FILENAME == ARGV[2] { single_span[FNR] = $1; next }
    FILENAME == ARGV[3] { first_span[FNR] = $1; next }
    index($1, single) == 1 { single_server[substr($1, length(single) + 1) + 0] = $3 + 0; next }
    index($1, whole) == 1 {
      rest = substr($1, length(whole) + 1)
      if (rest ~ /\/first$/) first_server[rest + 0] = $3 + 0
      else whole_server[rest + 0] = $3 + 0
    }
    END {
      for (run in whole_span) {
        print "whole-server", whole_server[run] + 0
        print "whole-overhead", whole_span[run] - whole_server[run]
      }
      for (run in single_span) {
        print "single-server", single_server[run] + 0
        print "single-overhead", single_span[run] - single_server[run]
      }
      for (run in first_span) {
        print "first-server", first_server[run] + 0
        print "first-overhead", first_span[run] - first_server[run]
      }
    }' "$work/listall-span" "$work/listall-single-span" "$work/listall-first-span" "$work/reads" \
    >"$work/listall-split"
  for part in whole-server whole-overhead single-server single-overhead first-server first-overhead; do
    awk -v part="$part" '$1 == part { print $2 }' "$work/listall-split" >"$work/split-$part"
  done
  listall_line "$span" "$single_p90" "$(p90 "$work/listall-first-span")" \
    "$(p90 "$work/split-whole-server")" "$(p90 "$work/split-single-server")" "$node"
  printf 'listAll split, p90 over %d runs: whole read span %d ms, server %d ms, overhead %d ms; single read span %d ms, server %d ms, overhead %d ms; first page span %d ms, server %d ms, overhead %d ms\n' \
    "$reads" "$span" "$(p90 "$work/split-whole-server")" "$(p90 "$work/split-whole-overhead")" \
    "$single_p90" "$(p90 "$work/split-single-server")" "$(p90 "$work/split-single-overhead")" \
    "$(p90 "$work/listall-first-span")" "$(p90 "$work/split-first-server")" \
    "$(p90 "$work/split-first-overhead")"
fi
for form in in-flight parked listall listall-single; do
  if [[ -n "${failed_reads[$form]:-}" ]]; then
    printf '%s: reads answered %s\n' "${name[$form]}" "${failed_reads[$form]% }"
    failed=1
  fi
done

exit "$failed"
