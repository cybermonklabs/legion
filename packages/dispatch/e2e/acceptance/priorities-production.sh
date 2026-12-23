#!/usr/bin/env bash

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=<deployed Dispatch> DISPATCH_TOKEN=<agent bearer> MERGE_SHA=<merge commit> \
         LOGGING_PROJECT=<project of the container logs> [FLEET_SINCE=<time> FLEET_COMMIT=<commit>] \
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

readonly route=/api/v1/priorities full='the full read'
readonly summary_below=2048 reads_wanted=200 window_s=10800 max_time_s=60
readonly forms=(summary)
declare -rA title=([summary]='the summary')
declare -rA probe_path=([summary]="$route?summary=true")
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

access_log "textPayload:\"route=$route \"" "timestamp>=\"$start\"" "timestamp<\"$end\""

readonly head_fields=' msg="dispatch: request" method=([^ ]*) route=([^ ]*) path='
readonly tail_fields='^.* user_agent=("([^"\\]|\\.)*"|[^ "=]*) status=([0-9]+) elapsed_ms=([0-9]+) bytes=([0-9]+) '
route_lines=0 kept=0 probes=0 summaries=0 reads=0 smallest='' largest=''
: >"$work/elapsed-full"
while IFS= read -r line || [[ -n "$line" ]]; do
  line=" $line "
  [[ "$line" =~ $head_fields && "${BASH_REMATCH[2]}" == "$route" ]] || continue
  method="${BASH_REMATCH[1]}"
  route_lines=$((route_lines + 1))
  if [[ ! "$line" =~ $tail_fields ]]; then
    at=unknown
    [[ ! "$line" =~ ^\ time=([^ ]+)\  ]] || at="${BASH_REMATCH[1]}"
    cannot_measure "the line of $route at $at holds no user_agent, status, elapsed_ms and bytes"
  fi
  agent="${BASH_REMATCH[1]}"
  status=$((10#${BASH_REMATCH[3]}))
  elapsed=$((10#${BASH_REMATCH[4]}))
  bytes=$((10#${BASH_REMATCH[5]}))
  if [[ "$method" != GET ]] || ((status != 200)); then continue; fi
  kept=$((kept + 1))
  if [[ "$agent" == "$agent_prefix/"* || "$agent" == "\"$agent_prefix/"* ]]; then
    probes=$((probes + 1))
    continue
  fi
  if ((bytes < summary_below)); then
    summaries=$((summaries + 1))
    continue
  fi
  printf '%d\n' "$elapsed" >>"$work/elapsed-full"
  reads=$((reads + 1))
  [[ -n "$smallest" ]] && ((smallest <= bytes)) || smallest=$bytes
  [[ -n "$largest" ]] && ((largest >= bytes)) || largest=$bytes
done <"$work/log"
printf 'the log from %s to %s holds %d lines of route %s, %d of them GET answered 200, %d of those sent by a probe\n' \
  "$start" "$end" "$route_lines" "$route" "$kept" "$probes"
printf 'the three hours hold %d summaries that people sent, below %d bytes: no verdict reads them\n' \
  "$summaries" "$summary_below"

failed=0 short=0
if ((reads > 0)); then
  value="$(p90 "$work/elapsed-full")"
  if ((value > bound_ms)); then
    verdict=over
    failed=1
  else
    verdict='at most'
  fi
  printf '%s: p90 %d ms over %d reads, %s %d ms\n' "$full" "$value" "$reads" "$verdict" "$bound_ms"
  printf '%s: smallest %d bytes, largest %d bytes\n' "$full" "$smallest" "$largest"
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
