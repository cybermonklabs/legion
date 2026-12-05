#!/usr/bin/env bash
# Measures in production the read the priority page draws its first rows from (the check
# c-paged-page-production, dispatch://INFRA-5609 R5): the p90 of the access log's `elapsed_ms` of
# that read over 200 loads of the page of the live priority with the most issues, each in a fresh
# browser context, read back from the deployment's container logs; whether each such read names a
# `limit` of at most 200; and the p90 from navigation to the first row.
#
# Inputs, as priority-list-production.sh takes them: DISPATCH_URL (the deployed Dispatch),
# DISPATCH_TOKEN or DISPATCH_TOKEN_FILE (an agent bearer, read here and never printed), MERGE_SHA
# and LOGGING_PROJECT; from an earlier look FLEET_SINCE and FLEET_COMMIT, and PROBE_ID, PROBE_AT,
# PROBE_STOPPED and PROBE_PAGED, all four or none, with which the look loads nothing and reads back
# that probe's lines. BEFORE_DEPLOY=1, which only the check's negative control sets, turns each
# test of a commit around and skips the three-hour wait. It runs where Playwright's Chromium is
# installed.
#
# A look: the fleet steps of lib.sh (`fleet_serves_merge`): /healthz's `fleet_commit` carries
# MERGE_SHA and the fleet has served it for three hours; then the priority with the most issues
# by GET /api/v1/priorities; then e2e/priority-page-production.e2e.ts loads its page 200 times, one
# at a time, each in a fresh context that sends the bearer as an `Authorization` header and
# `User-Agent: priority-page-production/<probe id>`. The spec lets no later page leave the browser,
# so each load sends one issue list read, the one its first rows come from, and every line of the
# probe's user agent on GET /api/v1/issues is such a read. The probe stops once 21 loads took more
# than 1,000 ms for that read by the browser's own clock. Then the probe's lines from `gcloud
# logging read`, from PROBE_AT to two hours after it, read again every 30 s for at most 10 minutes.
#
# Output: `priority <id>: <n> issues`; `navigation to the first row: p90 N ms over M loads`;
# `paged: every read behind the first rows carries a limit of at most 200` or `paged: a read behind
# the first rows carries no limit`; `PROBE_ID=<id> PROBE_AT=<time> PROBE_STOPPED=<none or loads:n>
# PROBE_PAGED=<yes or no>`; and from the log `the first rows: p90 N ms over M loads, at most 200 ms`
# (only with every line) or `…, over 200 ms`, or `the first rows: stopped after M loads, K of them
# over 200 ms on the server`. The access log keeps no request's query, so a look that replays a
# probe cannot read whether its reads were paged: the probe carries the verdict its browser saw in
# PROBE_PAGED, and the replay prints the same `paged:` line from it. A look that waits ends on the
# line that names what the next look takes, as priority-list-production.sh's.
#
# Exit codes: 0 the first rows' read at most 200 ms and paged; 1 over 200 ms, a read with no limit
# of at most 200, or a line whose status is not 200; 2 the look cannot measure (an input unset or
# malformed, PROBE_PAGED other than yes or no or apart from the probe's other three values, the
# page not signed in with the bearer, a browser run that fails, a load whose reads are not one, a
# `gcloud logging read` that fails, no line of the probe after 10 minutes, a probe id of another
# build); 3 a look that waits. Exit 1 comes before exit 3.

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=<deployed Dispatch> DISPATCH_TOKEN=<agent bearer> MERGE_SHA=<merge commit> \
         LOGGING_PROJECT=<project of the container logs> [FLEET_SINCE=<time> FLEET_COMMIT=<commit>] \
         [PROBE_ID=<id> PROBE_AT=<time> PROBE_STOPPED=<value> PROBE_PAGED=<yes or no>] \
         [BEFORE_DEPLOY=1] \
         priority-page-production.sh      (from packages/dispatch)
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN; each time as
       this script prints one, YYYY-MM-DDTHH:MM:SSZ)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL MERGE_SHA LOGGING_PROJECT
read_bearer
require_commands bunx curl gcloud gh jq od sleep sort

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

readonly forms=(loads)
readonly reads_per_form=200 stop_after=21 slow_read_ms=1000 bound_ms=200 most_rows=200
readonly max_time_s=60 fleet_wait_s=10800 log_window_s=7200 log_pause_s=30 log_pauses=20
readonly agent_prefix=priority-page-production

work_dir
trap 'rm -rf "$work"' EXIT
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

if ((before_deploy)); then wanted=no; else wanted=yes; fi
readonly wanted

# paged_line: the `paged:` verdict, yes or no in `paged`, which the probe's browser run reads off
# each load's requests and a look that replays the probe takes from PROBE_PAGED.
paged_line() {
  if [[ "$paged" == yes ]]; then
    printf 'paged: every read behind the first rows carries a limit of at most %d\n' "$most_rows"
  else
    printf 'paged: a read behind the first rows carries no limit\n'
  fi
}

case "${PROBE_PAGED:-}" in
  '' | yes | no) ;;
  *) cannot_measure "PROBE_PAGED is $PROBE_PAGED, not yes or no, as the line that ends a look prints it" ;;
esac
probe_inputs
if ((replay)); then
  [[ -n "${PROBE_PAGED:-}" ]] ||
    cannot_measure "PROBE_ID, PROBE_AT, PROBE_STOPPED and PROBE_PAGED come together, as the line that ends a look prints them"
  probe_replays
  paged="$PROBE_PAGED"
  paged_line
else
  [[ -z "${PROBE_PAGED:-}" ]] ||
    cannot_measure "PROBE_PAGED comes with PROBE_ID, PROBE_AT and PROBE_STOPPED, as the line that ends a look prints them"
  fleet_serves_merge "$fleet_wait_s"
  readonly fleet

  fetch "$work/priorities" "$base/api/v1/priorities" -H "@$work/auth"
  [[ "$code" == 200 ]] ||
    cannot_measure "GET /api/v1/priorities answered HTTP $code: $(head -c 300 "$work/priorities" 2>/dev/null)"
  largest="$(jq -r '[.priorities[]? | {id, issues: ([.work.by_status[]?] | add // 0)}]
    | sort_by(-.issues) | .[0] // empty | "\(.id) \(.issues)"' "$work/priorities" 2>/dev/null)" ||
    largest=''
  read -r priority issues <<<"$largest" || true
  [[ -n "${priority:-}" && "${issues:-0}" =~ ^[1-9][0-9]*$ ]] ||
    cannot_measure "no live priority has an issue: $(head -c 300 "$work/priorities")"
  readonly priority issues
  printf 'priority %s: %s issues\n' "$priority" "$issues"

  probe_id="$fleet/$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
  [[ "$probe_id" =~ ^[0-9a-f]{40}/[0-9a-f]{16}$ ]] || cannot_measure "no probe id could be made: $probe_id"
  probe_at_s=$(($(now) - 60))
  probe_at="$(stamp "$probe_at_s")"
  printf '%s' "$token" >"$work/token"
  PRIORITY_PAGE_PRODUCTION_OUT="$work/browser.json" PRIORITY_PAGE_PRODUCTION_URL="$base" \
    PRIORITY_PAGE_PRODUCTION_PRIORITY="$priority" PRIORITY_PAGE_PRODUCTION_TOKEN_FILE="$work/token" \
    PRIORITY_PAGE_PRODUCTION_AGENT="$agent_prefix/$probe_id" \
    PRIORITY_PAGE_PRODUCTION_LOADS="$reads_per_form" PRIORITY_PAGE_PRODUCTION_STOP_AFTER="$stop_after" \
    PRIORITY_PAGE_PRODUCTION_SLOW_MS="$slow_read_ms" DISPATCH_E2E_REUSE_SERVERS=1 \
    bunx playwright test --config e2e/playwright.config.ts --project=chromium-alone \
    e2e/priority-page-production.e2e.ts --workers=1 --reporter=line >"$work/playwright.log" 2>&1 ||
    cannot_measure "the browser run did not finish: $(tail -c 1500 "$work/playwright.log")"
  [[ -s "$work/browser.json" ]] || cannot_measure "the browser run recorded nothing"
  [[ "$(jq -r '.signedIn' "$work/browser.json")" == true ]] ||
    cannot_measure "the page is not signed in with the bearer"
  loads="$(jq '.loads | length' "$work/browser.json")"
  ((loads > 0)) || cannot_measure "the browser run recorded no load"
  # Each load sent one issue list read, the one its first rows came from, so the log's lines of the
  # probe's user agent are those reads alone, as a look that replays the probe reads them.
  jq -e '.loads | all(.sent == 1 and .behind == 1)' "$work/browser.json" >/dev/null ||
    cannot_measure "a load sent an issue list read its first rows do not come from, so the log cannot tell them apart: $(jq -c '[.loads[] | select(.sent != 1 or .behind != 1)][0]' "$work/browser.json")"
  jq -r '.loads[].firstRowMs // empty' "$work/browser.json" >"$work/navigation"
  if [[ -s "$work/navigation" ]]; then
    printf 'navigation to the first row: p90 %d ms over %d loads\n' "$(p90 "$work/navigation")" \
      "$(wc -l <"$work/navigation")"
  fi
  if jq -e --argjson most "$most_rows" '.loads | all(.limits | all(. != null and . >= 1 and . <= $most))' \
    "$work/browser.json" >/dev/null; then
    paged=yes
  else
    paged=no
  fi
  paged_line
  stopped="$(jq -r 'if .stopped == null then "none" else "loads:\(.stopped)" end' "$work/browser.json")"
  printf 'PROBE_ID=%s PROBE_AT=%s PROBE_STOPPED=%s PROBE_PAGED=%s\n' "$probe_id" "$probe_at" "$stopped" "$paged"
fi
readonly probe_id probe_at probe_at_s stopped paged
if [[ "$stopped" == none ]]; then sent=$reads_per_form; else sent=$((10#${stopped#*:})); fi
readonly sent

# The probe's lines in the container logs: GET /api/v1/issues under its user agent. Sets `held`,
# `over` (over the bound), `failed_status` and `statuses`, and writes each elapsed_ms to
# $work/elapsed.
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
    [[ "$line" =~ \ status=([0-9]+)\  ]] || cannot_measure "a line of probe $probe_id holds no status:$line"
    status=$((10#${BASH_REMATCH[1]}))
    [[ "$line" =~ \ elapsed_ms=([0-9]+)\  ]] || cannot_measure "a line of probe $probe_id holds no elapsed_ms:$line"
    elapsed=$((10#${BASH_REMATCH[1]}))
    printf '%d\n' "$elapsed" >>"$work/elapsed"
    held=$((held + 1))
    ((elapsed <= bound_ms)) || over=$((over + 1))
    if ((status != 200)); then
      failed_status=$((failed_status + 1))
      statuses="${statuses:+$statuses }$status"
    fi
  done
}
read_log
pauses=0
until ((held >= sent || pauses >= log_pauses)); do
  sleep "$log_pause_s"
  pauses=$((pauses + 1))
  read_log
done
((held > 0)) ||
  cannot_measure "no line of probe $probe_id reached the log in $((log_pause_s * log_pauses / 60)) minutes: its User-Agent header did not reach it"
printf 'the log holds %d lines of probe %s, of the %d loads it sent\n' "$held" "$probe_id" "$sent"

failed=0 missing=0 restart=0
over_bound() {
  printf 'the first rows: p90 %d ms over %d loads, over %d ms\n' "$(p90 "$work/elapsed")" "$held" "$bound_ms"
  failed=1
}
if [[ "$stopped" != none ]]; then
  # 21 lines over 200 ms put the p90 of any 200 loads over 200 ms; fewer say the network was slow
  # and the server was not, and a new probe is owed.
  if ((over >= stop_after)); then
    over_bound
  elif ((held < sent)); then
    missing=1
  else
    printf 'the first rows: stopped after %d loads, %d of them over %d ms on the server\n' \
      "$sent" "$over" "$bound_ms"
    restart=1
  fi
elif ((held >= sent)); then
  value="$(p90 "$work/elapsed")"
  if ((value > bound_ms)); then
    over_bound
  else
    printf 'the first rows: p90 %d ms over %d loads, at most %d ms\n' "$value" "$held" "$bound_ms"
  fi
elif ((over >= stop_after)); then
  # The lines still missing cannot bring the p90 of 200 loads back to 200 ms.
  over_bound
else
  missing=1
fi
if ((missing)); then
  printf 'the first rows: %d of the %d loads sent are in the log\n' "$held" "$sent"
fi
if ((failed_status > 0)); then
  printf 'the first rows: %d of the lines answered a status other than 200 (%s)\n' "$failed_status" "$statuses"
  failed=1
fi
[[ "$paged" != no ]] || failed=1

((failed == 0)) || exit 1
if ((missing)); then
  now_s="$(now)"
  if ((now_s < probe_at_s + log_window_s)); then
    printf 'read again at or after %s with PROBE_ID=%s PROBE_AT=%s PROBE_STOPPED=%s PROBE_PAGED=%s\n' \
      "$(stamp $((now_s + 600)))" "$probe_id" "$probe_at" "$stopped" "$paged"
  else
    printf 'the lines of probe %s the log lacks are lost: two hours have passed since PROBE_AT\n' "$probe_id"
    printf 'read again at or after %s with no PROBE_ID\n' "$(stamp $((now_s + 3600)))"
  fi
  exit 3
fi
if ((restart)); then
  printf 'read again at or after %s with no PROBE_ID\n' "$(stamp $(($(now) + 3600)))"
  exit 3
fi
