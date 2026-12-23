#!/usr/bin/env bash
# No browser runs here. The page accepts a sign-in or a personal bearer with the person scope.
# This script measures the page's request through the API with the supplied bearer.
# order, with the `Dispatch-Trees: 1` and `Dispatch-Web-Capabilities: document-delete` headers the
# web app sends on every request (DispatchApiClient#answered). This script reads that request from
# the fixture beside it, priority-page-request.json: its rows per page (`rows`), its path and query
# with `{priority}` and `{rows}` where the priority's id and the rows go (`path`), and the headers
# sent with it (`headers`, `Name: value` each). This directory imports nothing of the web package;
# the web package's own test, packages/dispatch/web/src/api/issue-pages.test.ts, holds the fixture
# equal to `ISSUE_PAGE_ROWS` and to the request `advancesIssuePage` sends. The page's session stands
# where this script's bearer does, and its build header is only logged. BEFORE_DEPLOY=1 sends in
# place of the fixture's path the one `main`'s page sends first, the unpaged

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=<deployed Dispatch> DISPATCH_TOKEN=<agent bearer> MERGE_SHA=<merge commit> \
         LOGGING_PROJECT=<project of the container logs> [FLEET_SINCE=<time> FLEET_COMMIT=<commit>] \
         [PROBE_ID=<id> PROBE_AT=<time> PROBE_STOPPED=<value>] [BEFORE_DEPLOY=1] \
         priority-page-production.sh      (from packages/dispatch)
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN; each time as
       this script prints one, YYYY-MM-DDTHH:MM:SSZ)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL MERGE_SHA LOGGING_PROJECT
read_bearer
require_commands curl gcloud gh jq od sleep sort

# shellcheck disable=SC2031 # the DISPATCH_URL `cli` exports is its own; this one is the caller's
readonly base="${DISPATCH_URL%/}"
readonly merge="$MERGE_SHA"
[[ "$merge" =~ ^[0-9a-f]{40}$ ]] || cannot_measure "MERGE_SHA is $merge, not a commit's 40 hex digits"
case "${BEFORE_DEPLOY:-}" in
  '') before_deploy=0 ;;
  1) before_deploy=1 ;;
  *) cannot_measure "BEFORE_DEPLOY is $BEFORE_DEPLOY: only 1 sets it" ;;
esac
readonly before_deploy

readonly forms=(reads)
readonly max_time_s=60 fleet_wait_s=10800
readonly agent_prefix=priority-page-production
page_request="$(dirname "${BASH_SOURCE[0]}")/priority-page-request.json"
readonly page_request

read_page_request() {
  local header
  jq -e '(.rows | type == "number" and . >= 1 and . == floor)
    and (.path | type == "string" and startswith("/api/v1/issues?") and contains("{priority}"))
    and (.headers | type == "array" and all(type == "string" and test("^[A-Za-z0-9-]+: .")))' \
    "$page_request" >/dev/null 2>&1 ||
    cannot_measure "$page_request holds no first-page request: a count of rows (rows), a path of /api/v1/issues that names {priority} (path) and the headers sent with it (headers)"
  page_rows="$(jq -r '.rows' "$page_request")"
  page_form="$(jq -r '.path' "$page_request")"
  page_headers=()
  while IFS= read -r header; do page_headers+=(-H "$header"); done < <(jq -r '.headers[]' "$page_request")
}

work_dir
trap 'rm -rf "$work"' EXIT
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

if ((before_deploy)); then wanted=no; else wanted=yes; fi
readonly wanted

probe_numbers
probe_inputs
if ((replay)); then
  probe_replays
else
  read_page_request
  readonly page_rows page_form page_headers

  fleet_serves_merge "$fleet_wait_s"
  readonly fleet

  largest_priority
  readonly priority open_issues

  probe_starts
  quoted="$(q "$priority")"
  if ((before_deploy)); then
    path="/api/v1/issues?advances=$quoted&open=true"
  else
    path="${page_form//\{priority\}/"$quoted"}"
    path="${path//\{rows\}/"$page_rows"}"
  fi
  readonly path
  printf "the first rows' request: GET %s\n" "$path"
  stopped=none slow=0 client_reads=0
  : >"$work/client"
  for ((i = 1; i <= reads_per_form; i++)); do
    fetch "$work/body" "$base$path" -H "@$work/auth" "${page_headers[@]}" -A "$agent_prefix/$probe_id"
    client_reads=$i
    if ((i == 1)); then
      [[ "$code" == 200 ]] ||
        cannot_measure "the first rows: the first answer of GET $path is HTTP $code, not 200: $(head -c 300 "$work/body" 2>/dev/null)"
      issues="$(jq 'if type == "array" then length else (.issues | length) end' "$work/body" 2>/dev/null)" ||
        issues=0
      if [[ ! "$issues" =~ ^[0-9]+$ ]] || ((issues == 0)); then
        printf 'the first rows: the first answer of GET %s holds no issue, so its time shows nothing\n' "$path"
        exit 1
      fi
    fi
    printf '%d\n' $((elapsed_us / 1000)) >>"$work/client"
    ((elapsed_us <= slow_read_us)) || slow=$((slow + 1))
    if ((slow >= stop_after)); then
      stopped="reads:$i"
      break
    fi
  done
  printf "the first rows by curl's clock: p90 %s ms over %d reads\n" "$(p90 "$work/client")" "$client_reads"
  printf 'PROBE_ID=%s PROBE_AT=%s PROBE_STOPPED=%s\n' "$probe_id" "$probe_at" "$stopped"
fi
readonly probe_id probe_at probe_at_s stopped
if [[ "$stopped" == none ]]; then reads_sent=$reads_per_form; else reads_sent=$((10#${stopped#*:})); fi
readonly reads_sent

printf -v log_until 'timestamp<="%s"' "$(stamp $((probe_at_s + log_window_s)))"
readonly log_terms=("textPayload:\"user_agent=$agent_prefix/$probe_id\"" "timestamp>=\"$probe_at\"" "$log_until")
read_log() {
  local line status elapsed
  local -a lines
  access_log "${log_terms[@]}"
  reads_held=0 reads_over=0 reads_failed_status=0 reads_statuses=''
  : >"$work/elapsed"
  mapfile -t lines <"$work/log"
  for line in "${lines[@]}"; do
    line=" $line "
    [[ "$line" == *' msg="dispatch: request" '* && "$line" == *' method=GET '* &&
      "$line" == *' route=/api/v1/issues '* && "$line" == *" user_agent=$agent_prefix/$probe_id "* ]] ||
      continue
    request_fields "$line" "a line of probe $probe_id"
    printf '%d\n' "$elapsed" >>"$work/elapsed"
    reads_held=$((reads_held + 1))
    ((elapsed <= bound_ms)) || reads_over=$((reads_over + 1))
    if ((status != 200)); then
      reads_failed_status=$((reads_failed_status + 1))
      reads_statuses="${reads_statuses:+$reads_statuses }$status"
    fi
  done
}
complete() { ((reads_held >= reads_sent)); }
probe_log_wait complete read_log
((reads_held > 0)) ||
  cannot_measure "no line of probe $probe_id reached the log in $((log_pause_s * log_pauses / 60)) minutes: its User-Agent header did not reach it"
printf 'the log holds %d lines of probe %s, of the %d reads it sent\n' "$reads_held" "$probe_id" "$reads_sent"

failed=0 missing=0 restart=0
over_bound() {
  printf 'the first rows: p90 %d ms over %d reads, over %d ms\n' "$(p90 "$work/elapsed")" "$reads_held" "$bound_ms"
  failed=1
}
if [[ "$stopped" != none ]]; then
  if ((reads_over >= stop_after)); then
    over_bound
  elif ((reads_held < reads_sent)); then
    missing=1
  else
    printf 'the first rows: stopped after %d reads, %d of them over %d ms on the server\n' \
      "$reads_sent" "$reads_over" "$bound_ms"
    restart=1
  fi
elif ((reads_held >= reads_sent)); then
  value="$(p90 "$work/elapsed")"
  if ((value > bound_ms)); then
    over_bound
  else
    printf 'the first rows: p90 %d ms over %d reads, at most %d ms\n' "$value" "$reads_held" "$bound_ms"
  fi
elif ((reads_over >= stop_after)); then
  over_bound
else
  missing=1
fi
if ((missing)); then
  printf 'the first rows: %d of the %d reads sent are in the log\n' "$reads_held" "$reads_sent"
fi
if ((reads_failed_status > 0)); then
  printf 'the first rows: %d of the lines answered a status other than 200 (%s)\n' "$reads_failed_status" "$reads_statuses"
  failed=1
fi

((failed == 0)) || exit 1
probe_waits 'two hours'
if ((again_s)); then
  printf 'read again at or after %s with %s\n' "$(stamp "$again_s")" "$again_with"
  exit 3
fi
