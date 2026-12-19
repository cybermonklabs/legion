#!/usr/bin/env bash
# Measures in production the time the server takes to answer the read the priority page draws its
# first rows from (the check c-paged-page-production): the p90 of the access log's `elapsed_ms`
# over 200 reads of the page's own first-rows request on the live priority with the most open
# issues, which this script sends itself through the API, as priority-list-production.sh sends its
# forms, read back from the deployment's container logs.
#
# No browser runs here. Production's page signs in a person alone: /auth/whoami answers an agent
# bearer 401 NO_IDENTITY. This script measures the page's request without changing sign-in or
# using a person's session. The browser's first rows, paging, filters and sort over the whole
# result are checked in the lab by priority-page-lab.sh.
#
# The request is the one the page at this checkout sends first for its table's rows, its first page
# (`useListingRead` in PriorityPage.tsx, `advancesIssuePage` in
# packages/dispatch/web/src/api/queries.ts):
# `GET /api/v1/issues?advances=<id>&open=true&limit=<rows>&offset=0`, its parameters in the page's
# order, with the `Dispatch-Trees: 1` header the web app sends on every request
# (DispatchApiClient#answered). This script reads that request from the fixture beside it,
# priority-page-request.json: its rows per page (`rows`), its path and query with `{priority}` and
# `{rows}` where the priority's id and the rows go (`path`), and the headers sent with it
# (`headers`, `Name: value` each). This directory imports nothing of the web package; the web
# package's own test, packages/dispatch/web/src/api/issue-pages.test.ts, holds the fixture equal to
# `ISSUE_PAGE_ROWS` and to the request `advancesIssuePage` sends. The page's session stands where
# this script's bearer does, and its build header is only logged. BEFORE_DEPLOY=1 sends in place
# of the fixture's path the one `main`'s page sends first, the unpaged
# `GET /api/v1/issues?advances=<id>&open=true`, with the fixture's headers.
#
# Inputs, as priority-list-production.sh takes them: DISPATCH_URL (the deployed Dispatch),
# DISPATCH_TOKEN or DISPATCH_TOKEN_FILE (an agent bearer, read here and never printed), MERGE_SHA
# and LOGGING_PROJECT; from an earlier look FLEET_SINCE and FLEET_COMMIT, and PROBE_ID, PROBE_AT
# and PROBE_STOPPED, all three or none, with which the look sends nothing and reads back that
# probe's lines. BEFORE_DEPLOY=1, which only the check's negative control sets, turns each test of
# a commit around, skips the three-hour wait, and probes `main`'s first-rows request.
#
# A look: the fleet steps of lib.sh (`fleet_serves_merge`): /healthz's `fleet_commit` carries
# MERGE_SHA and the fleet has served it for three hours; then the priority with the most open
# issues by GET /api/v1/priorities (`largest_priority`); then 200 reads of the request, one at a
# time, each with `User-Agent: priority-page-production/<probe id>`, until 21 took over 1,000 ms by
# curl's `time_total`; then the probe's lines from `gcloud logging read`, from PROBE_AT to two hours
# after it, read again every 30 s for at most 10 minutes; and their p90, the value at rank
# ceil(0.9 n).
#
# Output: `priority <id>: <n> open issues`; `the first rows' request: GET <path>`; `the first rows
# by curl's clock: p90 N ms over M reads`; `PROBE_ID=<id> PROBE_AT=<time> PROBE_STOPPED=<none or
# reads:n>`; and from the log `the first rows: p90 N ms over M reads, at most 200 ms` (only with all
# 200 lines) or `..., over 200 ms`, or `the first rows: stopped after M reads, K of them over 200 ms
# on the server`. A look that waits ends on the line that names what the next look takes, as
# priority-list-production.sh's.
#
# Exit codes: 0 the first rows' read at most 200 ms; 1 over 200 ms, a line whose status is not 200,
# or a first answer that holds no issue; 2 the look cannot measure (an input unset or malformed, a
# fixture that holds no first-page request, a first answer that is not 200, a `gcloud logging read`
# that fails, an announcement of the fleet's commit whose entry holds no time as Logging writes one,
# no line of the probe after 10 minutes, a probe id of another build); 3 a look that waits. Exit 1
# comes before exit 3.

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
# The probe's numbers, `reads_per_form`, `stop_after`, `slow_read_us`, `bound_ms`, `log_window_s`,
# `log_pause_s` and `log_pauses`, are lib.sh's, which `probe_numbers` sets.
readonly max_time_s=60 fleet_wait_s=10800
readonly agent_prefix=priority-page-production
# The fixture of the page's first-page request, beside this script.
page_request="$(dirname "${BASH_SOURCE[0]}")/priority-page-request.json"
readonly page_request

# read_page_request: the page's first-page request from `page_request`: page_rows, its rows per
# page; page_form, its path and query with `{priority}` and `{rows}` where the priority's id and
# page_rows go; and page_headers, the headers sent with it, `-H` and `Name: value` each. A fixture
# that holds no such request cannot measure (exit 2).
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

# A look holds that the commit it measures carries MERGE_SHA, and BEFORE_DEPLOY=1 that it does not.
if ((before_deploy)); then wanted=no; else wanted=yes; fi
readonly wanted

probe_numbers
probe_inputs
if ((replay)); then
  # A look that reads back an earlier probe: it sends nothing.
  probe_replays
else
  # The page's first-page request, read before anything is sent: a fixture that cannot say what
  # the page asks for cannot measure that request. BEFORE_DEPLOY=1 sends `main`'s path, which
  # names no rows, with the fixture's headers.
  read_page_request
  readonly page_rows page_form page_headers

  # First and second: the commit every live server process serves carries the merge, and the fleet
  # has served it for three hours, which BEFORE_DEPLOY=1 skips (`fleet_serves_merge`).
  fleet_serves_merge "$fleet_wait_s"
  readonly fleet

  # Third: the priority with the most open issues (`largest_priority`), and the probe's reads of
  # the page's first-rows request on it.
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
# `reads_sent`: the reads the probe sent of its one form. This look's counts take names of their
# own: lib.sh's probe of forms keeps its counts per form as `sent`, `held`, `over`,
# `failed_status` and `statuses`.
if [[ "$stopped" == none ]]; then reads_sent=$reads_per_form; else reads_sent=$((10#${stopped#*:})); fi
readonly reads_sent

# Fourth: the probe's lines in the container logs, GET /api/v1/issues under its user agent, from
# PROBE_AT to two hours after it, in either form a build writes them (lib.sh's `access_log`).
# read_log sets `reads_held`, `reads_over` (over the bound), `reads_failed_status` and
# `reads_statuses`, and writes each elapsed_ms to $work/elapsed.
printf -v log_until 'timestamp<="%s"' "$(stamp $((probe_at_s + log_window_s)))"
readonly log_terms=(
  "(textPayload:\"user_agent=$agent_prefix/$probe_id\" OR jsonPayload.user_agent=\"$agent_prefix/$probe_id\")"
  "timestamp>=\"$probe_at\"" "$log_until")
read_log() {
  local entry_at entry_method entry_route entry_path entry_agent entry_status entry_elapsed entry_bytes
  local status elapsed
  access_log "${log_terms[@]}"
  reads_held=0 reads_over=0 reads_failed_status=0 reads_statuses=''
  : >"$work/elapsed"
  # shellcheck disable=SC2034 # the read names each value of a record, read or not
  while IFS=$'\x1f' read -r entry_at entry_method entry_route entry_path entry_agent entry_status \
    entry_elapsed entry_bytes; do
    [[ "$entry_method" == GET && "$entry_route" == /api/v1/issues && "$entry_agent" == "$agent_prefix/$probe_id" ]] ||
      continue
    request_numbers "$entry_status" "$entry_elapsed" "the line of probe $probe_id at $entry_at"
    printf '%d\n' "$elapsed" >>"$work/elapsed"
    reads_held=$((reads_held + 1))
    ((elapsed <= bound_ms)) || reads_over=$((reads_over + 1))
    if ((status != 200)); then
      reads_failed_status=$((reads_failed_status + 1))
      reads_statuses="${reads_statuses:+$reads_statuses }$status"
    fi
  done <"$work/requests"
}
# complete: whether the log holds a line of each read the probe sent.
complete() { ((reads_held >= reads_sent)); }
probe_log_wait complete read_log
((reads_held > 0)) ||
  cannot_measure "no line of probe $probe_id reached the log in $((log_pause_s * log_pauses / 60)) minutes: its User-Agent header did not reach it"
printf 'the log holds %d lines of probe %s, of the %d reads it sent\n' "$reads_held" "$probe_id" "$reads_sent"

# Fifth: the p90 by the server's clock.
failed=0 missing=0 restart=0
over_bound() {
  printf 'the first rows: p90 %d ms over %d reads, over %d ms\n' "$(p90 "$work/elapsed")" "$reads_held" "$bound_ms"
  failed=1
}
if [[ "$stopped" != none ]]; then
  # 21 lines over 200 ms put the p90 of any 200 reads over 200 ms; fewer say the network was slow
  # and the server was not, and a new probe is owed.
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
  # The lines still missing cannot bring the p90 of 200 reads back to 200 ms.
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
