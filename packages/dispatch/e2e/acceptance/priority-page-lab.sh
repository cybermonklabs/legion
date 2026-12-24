#!/usr/bin/env bash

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

query=''
[[ "$admin_url" != *\?* ]] || query="?${admin_url#*\?}"
prefix="${admin_url%%\?*}"
readonly corpus_url="${prefix%/*}/$database$query"
env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$admin_url" -v ON_ERROR_STOP=1 -qc \
  "create database $database" >"$work/psql" 2>&1 ||
  cannot_measure "create database $database: $(head -c 600 "$work/psql")"
made_database=1

(cd ../envoy && DISPATCH_LIST_CORPUS_URL="$corpus_url" go test -tags testhooks ./internal/dispatch/api \
  -run '^TestWriteTheListCorpusForABrowser$' -count=1 -v -timeout 40m) >"$work/seed.log" 2>&1
seeded=$?
grep -q '^--- PASS: TestWriteTheListCorpusForABrowser ' "$work/seed.log" && ((seeded == 0)) ||
  cannot_measure "the seed did not write the corpus (go test exited $seeded): $(tail -c 1500 "$work/seed.log")"
corpus_line="$(grep -o 'corpus: [0-9]* issues.*' "$work/seed.log" | head -1)"
printf 'seed: %s\n' "${corpus_line:0:200}"

{ bun run build:contracts && bun run build:web; } >"$work/build.log" 2>&1 ||
  cannot_measure "the web app did not build: $(tail -c 1500 "$work/build.log")"
DATABASE_URL="$corpus_url" bun e2e/harness-up.ts >"$work/exports" 2>"$work/server.log" &
harness=$!
until grep -q '^export DISPATCH_E2E_REUSE_SERVERS=1$' "$work/exports"; do
  kill -0 "$harness" 2>/dev/null ||
    cannot_measure "the harness stopped before it was up: $(tail -c 1500 "$work/server.log")"
  sleep 1
done
# shellcheck disable=SC1091 # the stack's own exports, written by e2e/harness-up.ts above
. "$work/exports"
readonly base="http://127.0.0.1:$DISPATCH_E2E_PORT"
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

get() {
  code="$(curl -sS --compressed --max-time 60 -o "$1" -w '%{http_code}' -H "@$work/auth" \
    -A "$3" "$base$2" 2>"$work/curl")" || code=000
}

quoted="$(q "$priority")"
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

PRIORITY_PAGE_LAB_OUT="$work/browser.json" PRIORITY_PAGE_LAB_PRIORITY="$priority" \
  PRIORITY_PAGE_LAB_LOADS="$loads" PRIORITY_PAGE_LAB_ASSIGNEE="$assignee" \
  PRIORITY_PAGE_LAB_ASSIGNED="$assigned" \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium-alone \
  e2e/priority-page-lab.e2e.ts --workers=1 --reporter=line >"$work/playwright.log" 2>&1
browsed=$?
[[ -s "$work/browser.json" ]] && ((browsed == 0)) ||
  cannot_measure "the browser run did not finish (Playwright exited $browsed): $(tail -c 2000 "$work/playwright.log")"

in_flight="/api/v1/issues?advances=none&status=in_progress&status=testing&status=needs_review&status=retro&open=true"
parked="/api/v1/issues?advances=any&own=true&status=backlog&status=icebox&moved=true&open=true"
declare -A failed_reads=()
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
if ((reads_whole)); then
  listall_spans "$PWD/web/src/api" whole "$reads" "$priority"
else
  listall_spans "$PWD/web/src/api" paged "$reads" "$priority"
fi
while read -r form response; do
  failed_reads[$form]+="$response "
done <"$work/listall-failed"
sleep 2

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
printf 'the first rows: %d of %d loads drew them from a read that is no page of at most %d rows\n' \
  "$unlimited_loads" "$loads" "$most_rows"
paged_line "$firstless" "$loads"
((firstless == 0)) || failed=1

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

held_whole_read_line "$work/browser.json" "$reads_whole" "$highest" "$assigned" "$failed"

for form in in-flight parked listall; do
  awk -v p="$agent_prefix/$form/" 'index($1, p) == 1 { print $3 }' "$work/reads" >"$work/elapsed-$form"
  [[ -s "$work/elapsed-$form" ]] || cannot_measure "the access log holds no read of $agent_prefix/$form"
done
declare -A name=([in-flight]='the in-flight fault list' [parked]='the parked fault list' [listall]=listAll [listall-single]='listAll single read')
for form in in-flight parked; do
  verdict "${name[$form]}" "$work/elapsed-$form" "$(wc -l <"$work/elapsed-$form")" reads
done
if ((!reads_whole)); then
  listall_check "/api/v1/issues?advances=$quoted"
  ((listall_same)) || failed=1
fi
span="$(p90 "$work/listall-span")"
node="${NODE_NAME:-unnamed}"
if ((reads_whole)); then
  listall_line "$span" '' '' "$(p90 "$work/elapsed-listall")" '' "$node"
else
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
