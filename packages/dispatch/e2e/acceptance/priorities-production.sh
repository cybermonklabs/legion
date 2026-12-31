#!/usr/bin/env bash

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=<deployed Dispatch> DISPATCH_TOKEN=<agent bearer> MERGE_SHA=<merge commit> \
         LOGGING_PROJECT=<project of the container logs and metrics> [FLEET_SINCE=<time> FLEET_COMMIT=<commit>] \
         [PROBE_ID=<id> PROBE_AT=<time> PROBE_STOPPED=<value>] priorities-production.sh
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN; each value as an
       earlier look printed it, each time YYYY-MM-DDTHH:MM:SSZ; WINDOW_START=<time> in place of
       FLEET_SINCE and FLEET_COMMIT is for the check's negative control alone)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL MERGE_SHA LOGGING_PROJECT
read_bearer
require_commands curl date gcloud gh jq od sleep sort

# shellcheck disable=SC2031 # the DISPATCH_URL `cli` exports is its own; this one is the caller's
readonly base="${DISPATCH_URL%/}"
readonly merge="$MERGE_SHA"
[[ "$merge" =~ ^[0-9a-f]{40}$ ]] || cannot_measure "MERGE_SHA is $merge, not a commit's 40 hex digits"
[[ -z "${FLEET_SINCE:-}" || -z "${WINDOW_START:-}" ]] ||
  cannot_measure "FLEET_SINCE and WINDOW_START both name the start of the three hours: set one"

readonly route=/api/v2/priorities full='the full read'
readonly summary_below=2048 reads_wanted=200 window_s=10800 max_time_s=60
readonly forms=(summary)
declare -rA title=([summary]='the summary')
declare -rA probe_path=([summary]="$route?limit=0")
readonly agent_prefix=priorities-production probe_route="$route"

work_dir
trap 'rm -rf "$work"' EXIT
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

probe_first_answer() {
  jq -e '(.work_under_no_priority.count | type) == "number" and (.priority_work_parked.count | type) == "number"' \
    "$work/body" >/dev/null 2>&1 ||
    cannot_measure "${title[$1]}: the first answer of GET ${probe_path[$1]} holds no work_under_no_priority.count and priority_work_parked.count as numbers: $(head -c 300 "$work/body" 2>/dev/null)"
}

probe_numbers
probe_inputs
[[ -z "${WINDOW_START:-}" ]] || ((replay == 0)) ||
  cannot_measure "WINDOW_START sends no probe and reads none back: set it without PROBE_ID, PROBE_AT and PROBE_STOPPED"

if [[ -n "${WINDOW_START:-}" ]]; then
  epoch WINDOW_START
  start_s="$epoch_s"
  printf "WINDOW_START=%s: this look reads the three hours from that time and skips the test of the fleet's commit\n" \
    "$WINDOW_START"
  now_s="$(now)"
  if ((now_s < start_s + window_s)); then
    printf 'the three hours from %s end at %s, which is still to come: read again at or after that time with WINDOW_START=%s\n' \
      "$WINDOW_START" "$(stamp $((start_s + window_s)))" "$WINDOW_START"
    exit 3
  fi
else
  [[ -z "${FLEET_SINCE:-}" ]] || epoch FLEET_SINCE

  fetch "$work/healthz" "$base/healthz"
  fleet_commit "$code"
  readonly fleet
  carries "$fleet"
  if [[ "$carried" == no ]]; then
    printf "production's fleet serves %s, which does not carry %s (GitHub's compare: %s)\n" \
      "$fleet" "$merge" "$compared"
    exit 3
  fi
  if ((replay)); then
    [[ "$probe_commit" == "$fleet" ]] || carries "$probe_commit"
    [[ "$carried" == yes ]] ||
      cannot_measure "probe $probe_id read $probe_commit, which does not carry $merge (GitHub's compare: $compared): it read another build"
  fi

  now_s="$(now)"
  fleet_since "$now_s"
  if ((earlier_s > since_s)); then since_s="$earlier_s" since="$FLEET_SINCE"; fi
  fleet_waits "$now_s" "$window_s"
  start_s="$since_s"
  printf "production's fleet serves %s, which carries %s (GitHub's compare: %s): this look reads the three hours from %s\n" \
    "$fleet" "$merge" "$compared" "$since"
fi
readonly start_s
readonly end_s=$((start_s + window_s))
start="$(stamp "$start_s")"
end="$(stamp "$end_s")"
readonly start end

access_log "(textPayload:\"route=$route \" OR jsonPayload.route=\"$route\")" \
  "timestamp>=\"$start\"" "timestamp<\"$end\""

route_lines=0 kept=0 unchanged=0 probes=0 summaries=0 changed=0 slow=0 smallest='' largest=''
: >"$work/elapsed-full"
access_fields time method route user_agent status elapsed_ms bytes
while IFS=$'\x1f' read -r at method line_route agent status elapsed bytes; do
  [[ "$line_route" == "$route" ]] || continue
  route_lines=$((route_lines + 1))
  [[ "$status" =~ ^[0-9]+$ && "$elapsed" =~ ^[0-9]+$ && "$bytes" =~ ^[0-9]+$ ]] ||
    cannot_measure "the line of $route at ${at:-unknown} holds no status, elapsed_ms and bytes"
  status=$((10#$status))
  elapsed=$((10#$elapsed))
  bytes=$((10#$bytes))
  [[ "$method" == GET ]] || continue
  if ((status == 304)); then
    unchanged=$((unchanged + 1))
    continue
  fi
  ((status == 200)) || continue
  kept=$((kept + 1))
  if [[ "$agent" == "$agent_prefix/"* ]]; then
    probes=$((probes + 1))
    continue
  fi
  if ((bytes < summary_below)); then
    summaries=$((summaries + 1))
    continue
  fi
  printf '%d\n' "$elapsed" >>"$work/elapsed-full"
  changed=$((changed + 1))
  ((elapsed <= bound_ms)) || slow=$((slow + 1))
  [[ -n "$smallest" ]] && ((smallest <= bytes)) || smallest=$bytes
  [[ -n "$largest" ]] && ((largest >= bytes)) || largest=$bytes
done <"$work/fields"
printf 'the log from %s to %s holds %d lines of route %s, %d of them GET answered 200, %d of those sent by a probe\n' \
  "$start" "$end" "$route_lines" "$route" "$kept" "$probes"
unchanged_full=0 unchanged_slow=0 unchanged_summaries=0
((unchanged == 0)) || unchanged_forms "$start_s" "$end_s"
readonly reads=$((changed + unchanged_full))
slow=$((slow + unchanged_slow))
unplaced=$((unchanged - unchanged_full - unchanged_summaries))
((unplaced > 0)) || unplaced=0
printf 'the three hours hold %d GET answered 304: the metric counts %d full reads, %d of them over %d ms, and %d summaries, which no verdict reads; it lacks %d\n' \
  "$unchanged" "$unchanged_full" "$unchanged_slow" "$bound_ms" "$unchanged_summaries" "$unplaced"
printf 'the three hours hold %d summaries that people sent, below %d bytes: no verdict reads them\n' \
  "$summaries" "$summary_below"

failed=0 short=0
if ((changed > 0)); then
  printf '%s answered 200: p90 %d ms over %d reads, smallest %d bytes, largest %d bytes\n' \
    "$full" "$(p90 "$work/elapsed-full")" "$changed" "$smallest" "$largest"
fi
if ((reads > 0)); then
  if p90_over "$reads" "$slow"; then
    verdict=over
    p90_over $((reads + unplaced)) "$slow" || verdict=''
  else
    verdict='at most'
    ! p90_over $((reads + unplaced)) $((slow + unplaced)) || verdict=''
  fi
  if [[ -z "$verdict" ]]; then
    printf '%s: %d of %d reads over %d ms, and the %d reads that the metric lacks can decide its p90\n' \
      "$full" "$slow" "$reads" "$bound_ms" "$unplaced"
    short=1
  else
    printf '%s: %d of %d reads over %d ms, p90 %s %d ms\n' \
      "$full" "$slow" "$reads" "$bound_ms" "$verdict" "$bound_ms"
    [[ "$verdict" != over ]] || failed=1
  fi
fi
if ((reads < reads_wanted)); then
  printf '%s: %d reads, fewer than %d\n' "$full" "$reads" "$reads_wanted"
  short=1
fi

if [[ -n "${WINDOW_START:-}" ]]; then
  printf '%s: not read under WINDOW_START\n' "${title[summary]}"
  ((failed == 0)) || exit 1
  if ((short)); then
    printf 'read again at or after %s with WINDOW_START=%s\n' "$(stamp $((end_s + window_s)))" "$end"
    exit 3
  fi
  cannot_measure "WINDOW_START sends no probe: this look measured the full read alone, and not the summary"
fi
if ((replay)); then
  printf 'PROBE_ID given: this look sends nothing and reads back the lines of probe %s\n' "$probe_id"
else
  send_probe
fi
readonly probe_id probe_at probe_at_s stopped
probe_sent
readonly stopped_form

probe_lines

probe_verdicts

((failed == 0)) || exit 1
probe_waits
if ((short)); then
  ((again_s >= end_s + window_s)) || again_s=$((end_s + window_s))
  case "$again_with" in
    '') again_with="PROBE_ID=$probe_id PROBE_AT=$probe_at PROBE_STOPPED=$stopped" ;;
    'no PROBE_ID') again_with='and no PROBE_ID' ;;
  esac
  again_with="FLEET_SINCE=$end FLEET_COMMIT=$fleet $again_with"
fi
if ((again_s)); then
  printf 'read again at or after %s with %s\n' "$(stamp "$again_s")" "$again_with"
  exit 3
fi
