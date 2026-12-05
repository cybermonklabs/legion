#!/usr/bin/env bash
# The check c-paged-page (dispatch://INFRA-5609, R5): the priority page draws its first rows from
# paged reads of at most 200 rows, those reads answer within 75 ms at p90 on R1's corpus of
# production's counts, a filter and a sort apply over the whole result, and the unpaged reads that
# stay - the priorities page's two fault lists and the issues table's `listAll` - keep the same
# bound. 75 ms in the lab stands for production's 200 ms, at the factor of 2 to 2.7 production
# ran these statements slower (dispatch://INFRA-1098/comment/eb288955-4b02-4691-be67-cb19a439b50e).
#
# Run from packages/dispatch, where Postgres, Go, Bun and Playwright's Chromium are installed: a
# build Job, as the issue's other lab checks run. DISPATCH_TEST_DATABASE_URL names a loopback
# Postgres server on which this run makes a database of its own and drops it at its end.
#
# Its steps, in order:
#   1. The seed: TestWriteTheListCorpusForABrowser (packages/envoy/internal/dispatch/api) writes
#      the corpus and fills priority_members into that database, and leaves it there.
#   2. The server: e2e/harness-up.ts, whose Dispatch server is e2e/run-server.sh over that
#      database with the web app this step builds; the server's access log goes to a file of the
#      run. The last open issue of priority-01 in the server's order (status, then rank) is given
#      an assignee no other issue has: a closed issue takes none (409 ISSUE_CLOSED).
#   3. The browser: e2e/priority-page-lab.e2e.ts opens /priorities/priority-01 in 20 fresh
#      contexts, one at a time, each with `User-Agent: priority-page-lab/<n>`, and records the
#      reads its first rows come from and the time from navigation to the first row. This script
#      reads each read's elapsed_ms from the access log, by the user agent and the order of the
#      load's issue list reads. One more context waits until the table says every issue is in,
#      filters by that assignee, then opens the page with every status, waits again and sorts by
#      Key, descending.
#   4. The callers that were unpaged before R5 (dispatch://INFRA-1098/comment/26341ff1, point 5):
#      each read 20 times as the checkout's web app sends it, its elapsed_ms read from the access
#      log. The in-flight fault list and the table's listAll are read a page of ISSUE_PAGE_ROWS at
#      a time where the checkout's web app reads them so (web/src/api/issue-pages.ts), every page
#      read counted in the line's p90, and whole where the checkout has no such module, as at the
#      merge base; the parked fault list is read whole.
#
# It prints the check's lines, each exactly as the check's `run` greps it:
#   the first rows: p90 N ms over 20 loads, at most 75 ms          (or `, over 75 ms`)
#   navigation to the first row: p90 N ms over M loads
#   paged: every read behind the first rows carries a limit of at most 200
#                                    (or `paged: a read behind the first rows carries no limit`)
#   whole result: the assignee filter shows the issue on the last page   (or `does not show`)
#   whole result: the key sort shows the highest key first               (or `does not show`)
#   the in-flight fault list: p90 N ms over 20 reads, at most 75 ms      (or `, over 75 ms`)
#   the parked fault list: p90 N ms over 20 reads, at most 75 ms         (or `, over 75 ms`)
#   listAll: p90 N ms over 20 reads, at most 75 ms                       (or `, over 75 ms`)
#
# Exit codes: 0 every line holds; 1 a line misses, a load showed no row, or a measured read
# answered other than 200; 2 the run cannot measure (a tool or an input missing, a step that
# failed, the server not answering, an access log line not found).

set -uo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_TEST_DATABASE_URL=postgres://user@127.0.0.1:5432/postgres \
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

# Fourth, the callers that read these listings outside the page's first rows, each as the
# checkout's web app sends it: the in-flight fault list and listAll a page of ISSUE_PAGE_ROWS at a
# time where web/src/api/issue-pages.ts holds it (readsInPages, everyAdvancesIssue), and whole
# where it does not; the parked fault list whole.
in_flight="/api/v1/issues?advances=none&status=in_progress&status=testing&status=needs_review&status=retro&open=true"
parked="/api/v1/issues?advances=any&own=true&status=backlog&status=icebox&moved=true&open=true"
page_rows="$(bun -e 'import("./web/src/api/issue-pages.ts").then((m) => console.log(m.ISSUE_PAGE_ROWS ?? ""), () => console.log(""))' 2>/dev/null)"
[[ -z "$page_rows" || "$page_rows" =~ ^[1-9][0-9]*$ ]] || cannot_measure "ISSUE_PAGE_ROWS reads $page_rows"
declare -A failed_reads=()
# read_as FORM PATH N: PATH as the checkout's web app reads it, with the User-Agent of FORM's read N:
# whole, or where the app pages it (`page_rows`), every page of it in turn.
read_as() {
  local form="$1" path="$2" offset=0
  if [[ -z "$page_rows" ]]; then
    get "$work/body" "$path" "$agent_prefix/$form/$3"
    [[ "$code" == 200 ]] || failed_reads[$form]+="$code "
    return 0
  fi
  while :; do
    get "$work/body" "$path&limit=$page_rows&offset=$offset" "$agent_prefix/$form/$3"
    if [[ "$code" != 200 ]]; then
      failed_reads[$form]+="$code "
      return 0
    fi
    offset=$((offset + $(jq '.issues | length' "$work/body")))
    ((offset < $(jq '.total' "$work/body"))) || return 0
  done
}
for ((i = 1; i <= reads; i++)); do
  read_as in-flight "$in_flight" "$i"
  get "$work/body" "$parked" "$agent_prefix/parked/$i"
  [[ "$code" == 200 ]] || failed_reads[parked]+="$code "
  read_as listall "/api/v1/issues?advances=$quoted" "$i"
done
sleep 2

# The access log's request lines of an issue list read: `<user agent> <status> <elapsed_ms>`, in
# the order the server wrote them.
readonly agent_field=' user_agent=([^ ]+) ' status_field=' status=([0-9]+) ' elapsed_field=' elapsed_ms=([0-9]+) '
: >"$work/reads"
while IFS= read -r line; do
  line=" $line "
  [[ "$line" == *' msg="dispatch: request" '* && "$line" == *' method=GET '* &&
    "$line" == *' route=/api/v1/issues '* && "$line" =~ $agent_field ]] || continue
  agent="${BASH_REMATCH[1]}"
  [[ "$agent" == "$agent_prefix/"* ]] || continue
  [[ "$line" =~ $status_field ]] || cannot_measure "an access log line holds no status:$line"
  status="${BASH_REMATCH[1]}"
  [[ "$line" =~ $elapsed_field ]] || cannot_measure "an access log line holds no elapsed_ms:$line"
  printf '%s %s %s\n' "$agent" "$status" "${BASH_REMATCH[1]}" >>"$work/reads"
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

# The first rows: for each load, the access log's lines of its own user agent are its issue list
# reads in the order it sent them (the spec lets no later page leave the browser), and the reads
# its first rows came from are those the spec names. A load's time is the longest of them.
: >"$work/first" && : >"$work/navigation"
unpaged=0 rowless=0
for ((n = 1; n <= loads; n++)); do
  jq -e --argjson n "$n" '.loads[$n - 1]' "$work/browser.json" >"$work/load.json" ||
    cannot_measure "the browser run recorded no load $n"
  mapfile -t lines < <(awk -v a="$agent_prefix/$n" '$1 == a { print $2 " " $3 }' "$work/reads")
  mapfile -t sent < <(jq -r '.sent[]' "$work/load.json")
  ((${#lines[@]} == ${#sent[@]})) ||
    cannot_measure "load $n sent ${#sent[@]} issue list reads, and the access log holds ${#lines[@]} of $agent_prefix/$n"
  mapfile -t behind < <(jq -r '.behind[]' "$work/load.json")
  ((${#behind[@]} > 0)) || cannot_measure "load $n names no read its first rows came from"
  longest=-1
  for index in "${behind[@]}"; do
    read -r status elapsed <<<"${lines[index]}"
    ((elapsed > longest)) && longest=$elapsed
    url="${sent[index]}"
    limit=''
    [[ "$url" =~ [?\&]limit=([0-9]+)(\&|$) ]] && limit="${BASH_REMATCH[1]}"
    [[ -n "$limit" ]] && ((10#$limit >= 1 && 10#$limit <= most_rows)) || unpaged=1
  done
  printf '%d\n' "$longest" >>"$work/first"
  shown="$(jq -r '.firstRowMs // empty' "$work/load.json")"
  if [[ -n "$shown" ]]; then printf '%d\n' "$shown" >>"$work/navigation"; else rowless=$((rowless + 1)); fi
done
verdict 'the first rows' "$work/first" "$loads" loads
if [[ -s "$work/navigation" ]]; then
  printf 'navigation to the first row: p90 %d ms over %d loads\n' "$(p90 "$work/navigation")" \
    "$(wc -l <"$work/navigation")"
fi
if ((rowless)); then
  printf 'the first rows: %d of %d loads showed no row\n' "$rowless" "$loads"
  failed=1
fi
if ((unpaged)); then
  printf 'paged: a read behind the first rows carries no limit\n'
  failed=1
else
  printf 'paged: every read behind the first rows carries a limit of at most %d\n' "$most_rows"
fi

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

# The unpaged callers that stay.
for form in in-flight parked listall; do
  awk -v p="$agent_prefix/$form/" 'index($1, p) == 1 { print $3 }' "$work/reads" >"$work/elapsed-$form"
  [[ -s "$work/elapsed-$form" ]] || cannot_measure "the access log holds no read of $agent_prefix/$form"
done
declare -A name=([in-flight]='the in-flight fault list' [parked]='the parked fault list' [listall]=listAll)
for form in in-flight parked listall; do
  verdict "${name[$form]}" "$work/elapsed-$form" "$reads" reads
  if [[ -n "${failed_reads[$form]:-}" ]]; then
    printf '%s: reads answered %s\n' "${name[$form]}" "${failed_reads[$form]% }"
    failed=1
  fi
done

exit "$failed"
