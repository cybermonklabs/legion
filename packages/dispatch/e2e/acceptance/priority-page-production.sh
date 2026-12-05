#!/usr/bin/env bash
# Measures in production the time the server takes to answer the read the priority page draws its
# first rows from (the check c-paged-page-production, dispatch://INFRA-5609 R5): the p90 of the
# access log's `elapsed_ms` over 200 reads of the page's own first-rows request on the live
# priority with the most open issues, which this script sends itself through the API, as
# priority-list-production.sh sends its forms, read back from the deployment's container logs.
#
# No browser runs here. Production's page signs in a person alone (`/auth/whoami` answers an agent
# bearer 401 NO_IDENTITY, dispatch://INFRA-5609/comment/af62353f-80bf-4a35-a8e5-7dea4d93f669), and
# the owner chose to measure the page's request in production
# (dispatch://INFRA-1098/ask/32e99efd-41e2-4ca9-8fc4-a8aba438546b): the page itself - its first
# rows in a browser, its paging, and its filters and sort over the whole result - is c-paged-page's,
# in the lab (priority-page-lab.sh). This script changes no sign-in and uses no person's session.
#
# The request is the one the page at this checkout sends first for its table's rows (`useIssuePages`
# in PriorityPage.tsx, `advancesIssuePage` in web/src/api/queries.ts):
# `GET /api/v1/issues?advances=<id>&open=true&limit=<ISSUE_PAGE_ROWS>&offset=0`, its parameters in
# the page's order, ISSUE_PAGE_ROWS read from this checkout's web/src/api/issue-pages.ts, with the
# `Dispatch-Trees: 1` header the web app sends on every request (DispatchApiClient#answered). The
# page's session stands where this script's bearer does, and its build header is only logged.
# BEFORE_DEPLOY=1 sends in its place the request `main`'s page sends first, the unpaged
# `GET /api/v1/issues?advances=<id>&open=true`.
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
# or a first answer that holds no issue; 2 the look cannot measure (an input unset or malformed, no
# ISSUE_PAGE_ROWS in web/src/api/issue-pages.ts, a first answer that is not 200, a `gcloud logging
# read` that fails, an announcement of the fleet's commit whose entry holds no time as Logging
# writes one, no line of the probe after 10 minutes, a probe id of another build); 3 a look that
# waits. Exit 1 comes before exit 3.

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
readonly reads_per_form=200 stop_after=21 slow_read_us=1000000 bound_ms=200
readonly max_time_s=60 fleet_wait_s=10800 log_window_s=7200 log_pause_s=30 log_pauses=20
readonly agent_prefix=priority-page-production
# The module that holds how many rows each page of the web app's paged issue reads asks for.
page_module="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)/web/src/api/issue-pages.ts"
readonly page_module

work_dir
trap 'rm -rf "$work"' EXIT
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

# A look holds that the commit it measures carries MERGE_SHA, and BEFORE_DEPLOY=1 that it does not.
if ((before_deploy)); then wanted=no; else wanted=yes; fi
readonly wanted

probe_inputs
if ((replay)); then
  # A look that reads back an earlier probe: it sends nothing.
  probe_replays
else
  # The page's rows per page, read before anything is sent: a checkout that cannot say what its
  # page asks for cannot measure that request. BEFORE_DEPLOY=1 sends `main`'s, which names none.
  page_rows=''
  if ((!before_deploy)); then
    require_commands bun
    page_rows="$(bun -e 'import(process.argv.at(-1)).then((m) => console.log(m.ISSUE_PAGE_ROWS ?? ""), () => console.log(""))' \
      "$page_module" 2>/dev/null)" || page_rows=''
    [[ "$page_rows" =~ ^[1-9][0-9]*$ ]] ||
      cannot_measure "$page_module holds no ISSUE_PAGE_ROWS, so this checkout does not say what its page asks for: it read ${page_rows:-nothing}"
  fi
  readonly page_rows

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
    path="/api/v1/issues?advances=$quoted&open=true&limit=$page_rows&offset=0"
  fi
  readonly path
  printf "the first rows' request: GET %s\n" "$path"
  stopped=none slow=0 client_reads=0
  : >"$work/client"
  for ((i = 1; i <= reads_per_form; i++)); do
    fetch "$work/body" "$base$path" -H "@$work/auth" -H 'Dispatch-Trees: 1' -A "$agent_prefix/$probe_id"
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
if [[ "$stopped" == none ]]; then sent=$reads_per_form; else sent=$((10#${stopped#*:})); fi
readonly sent

# Fourth: the probe's lines in the container logs, GET /api/v1/issues under its user agent, from
# PROBE_AT to two hours after it. read_log sets `held`, `over` (over the bound), `failed_status`
# and `statuses`, and writes each elapsed_ms to $work/elapsed.
printf -v log_until 'timestamp<="%s"' "$(stamp $((probe_at_s + log_window_s)))"
readonly log_terms=("textPayload:\"user_agent=$agent_prefix/$probe_id\"" "timestamp>=\"$probe_at\"" "$log_until")
read_log() {
  local line status elapsed
  local -a lines
  access_log "${log_terms[@]}"
  held=0 over=0 failed_status=0 statuses=''
  : >"$work/elapsed"
  mapfile -t lines <"$work/log"
  for line in "${lines[@]}"; do
    line=" $line "
    [[ "$line" == *' msg="dispatch: request" '* && "$line" == *' method=GET '* &&
      "$line" == *' route=/api/v1/issues '* && "$line" == *" user_agent=$agent_prefix/$probe_id "* ]] ||
      continue
    request_fields "$line" "a line of probe $probe_id"
    printf '%d\n' "$elapsed" >>"$work/elapsed"
    held=$((held + 1))
    ((elapsed <= bound_ms)) || over=$((over + 1))
    if ((status != 200)); then
      failed_status=$((failed_status + 1))
      statuses="${statuses:+$statuses }$status"
    fi
  done
}
# complete: whether the log holds a line of each read the probe sent.
complete() { ((held >= sent)); }
probe_log_wait
((held > 0)) ||
  cannot_measure "no line of probe $probe_id reached the log in $((log_pause_s * log_pauses / 60)) minutes: its User-Agent header did not reach it"
printf 'the log holds %d lines of probe %s, of the %d reads it sent\n' "$held" "$probe_id" "$sent"

# Fifth: the p90 by the server's clock.
failed=0 missing=0 restart=0
over_bound() {
  printf 'the first rows: p90 %d ms over %d reads, over %d ms\n' "$(p90 "$work/elapsed")" "$held" "$bound_ms"
  failed=1
}
if [[ "$stopped" != none ]]; then
  # 21 lines over 200 ms put the p90 of any 200 reads over 200 ms; fewer say the network was slow
  # and the server was not, and a new probe is owed.
  if ((over >= stop_after)); then
    over_bound
  elif ((held < sent)); then
    missing=1
  else
    printf 'the first rows: stopped after %d reads, %d of them over %d ms on the server\n' \
      "$sent" "$over" "$bound_ms"
    restart=1
  fi
elif ((held >= sent)); then
  value="$(p90 "$work/elapsed")"
  if ((value > bound_ms)); then
    over_bound
  else
    printf 'the first rows: p90 %d ms over %d reads, at most %d ms\n' "$value" "$held" "$bound_ms"
  fi
elif ((over >= stop_after)); then
  # The lines still missing cannot bring the p90 of 200 reads back to 200 ms.
  over_bound
else
  missing=1
fi
if ((missing)); then
  printf 'the first rows: %d of the %d reads sent are in the log\n' "$held" "$sent"
fi
if ((failed_status > 0)); then
  printf 'the first rows: %d of the lines answered a status other than 200 (%s)\n' "$failed_status" "$statuses"
  failed=1
fi

((failed == 0)) || exit 1
probe_ends "$missing" "$restart"
