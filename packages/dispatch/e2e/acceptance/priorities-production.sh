#!/usr/bin/env bash
# Measures in production the time the server takes to answer the priorities read in each of its two
# forms (the check c-both-forms-production): the p90 of the access log's `elapsed_ms` over three
# hours of production's own reads of GET /api/v1/priorities, read back from the deployment's
# container logs. It sends no read of the priorities itself.
#
# Inputs: DISPATCH_URL (the deployed Dispatch), MERGE_SHA (the merge commit the fleet must carry)
# and LOGGING_PROJECT (the project that holds the deployment's container logs), all three
# required; and an earlier look's values, both printed on the line that ends that look:
# FLEET_SINCE, from which the three hours run, and FLEET_COMMIT, the commit they count for.
# WINDOW_START, which only the check's negative control sets, is the start of the three hours: the
# look then skips the test of the fleet's commit and the wait for it.
#
# A look: /healthz's `fleet_commit`, the commit every live server process serves, must carry
# MERGE_SHA by GitHub's compare (`identical` or `ahead`); the three hours from FLEET_SINCE must have
# passed; then `gcloud logging read` gives the access log lines of route /api/v1/priorities in those
# hours, and the look keeps those of `method=GET` and `status=200`. A line carries no query string,
# so its `bytes`, the bytes sent after compression, tell the two forms apart: a line below 2,048
# bytes is the summary (`?summary=true`, two counts and no row), and one at or above it is the full
# read. Each form's p90 is the value at rank ceil(0.9 n) of its lines' `elapsed_ms` in ascending
# order.
#
# FLEET_SINCE is the start of a look's three hours, which this look reads. The server writes the
# line `msg="dispatch: every live server process serves one build; announced it"` once, when
# every live server process serves one build
# (packages/envoy/internal/dispatch/startup/started.go), and the look reads the newest such line
# of the deployment's container logs over the 7 days before now (`fleet_since` of lib.sh). Where
# that line's `commit` field names the fleet's commit, a look's three hours start at the moment
# the fleet began to serve it: FLEET_SINCE is the time of that log entry, a fraction of a second
# counted as a whole one. Where it names another commit, or the log holds no such line,
# FLEET_SINCE is the earlier look's value where FLEET_COMMIT is the fleet's commit, and now
# otherwise. A look that found fewer than 200 reads of a form named the end of the three hours
# it read, where the next three start, so an earlier look's value for the fleet's commit that is
# past the announcement stands.
#
# Output: for each form, `the full read: p90 N ms over M reads, at most 200 ms` or `..., over 200
# ms` and `the full read: smallest S bytes, largest L bytes`, the same two for `the summary`, and
# `<form>: M reads, fewer than 200` for a form the three hours hold fewer than 200 reads of. A look
# that waits for the fleet's three hours ends on `production's fleet serves <commit>, and its three
# hours start at <FLEET_SINCE>: read again at or after <FLEET_SINCE + 3 h> with
# FLEET_SINCE=<FLEET_SINCE> FLEET_COMMIT=<commit>`, and one that waits for a form's 200 reads on
# `read again at or after <time> with FLEET_SINCE=<time> FLEET_COMMIT=<commit>`
# (`WINDOW_START=<time>` under WINDOW_START), each naming what the next look takes. A look that
# waits for the fleet ends on a line of its own that says which: the fleet serves no one commit,
# it does not carry MERGE_SHA, GitHub did not answer, or GitHub's compare says neither way. That
# line names no value: the next look takes the inputs this one took.
#
# Exit codes: 0 both forms at most 200 ms over at least 200 reads each; 1 a form over 200 ms; 2 the
# look cannot measure (an input unset or malformed, no answer from /healthz, a log read that
# failed, an announcement of the fleet's commit whose entry holds no time as Logging writes one, a
# line of the route without its fields); 3 a look that waits (a fleet that does not carry the
# merge or serves no one commit, a compare GitHub does not answer, three hours still to come, or a
# form with fewer than 200 reads). Exit 1 comes before exit 3.

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=<deployed Dispatch> MERGE_SHA=<merge commit> \
         LOGGING_PROJECT=<project of the container logs> [FLEET_SINCE=<time> FLEET_COMMIT=<commit>] \
         priorities-production.sh
       (FLEET_SINCE and FLEET_COMMIT as an earlier look printed them, the time
       YYYY-MM-DDTHH:MM:SSZ; WINDOW_START=<time> in their place is for the check's negative
       control alone)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL MERGE_SHA LOGGING_PROJECT
require_commands curl date gcloud gh jq sort

# shellcheck disable=SC2031 # the DISPATCH_URL `cli` exports is its own; this one is the caller's
readonly base="${DISPATCH_URL%/}"
readonly merge="$MERGE_SHA"
[[ "$merge" =~ ^[0-9a-f]{40}$ ]] || cannot_measure "MERGE_SHA is $merge, not a commit's 40 hex digits"
[[ -z "${FLEET_SINCE:-}" || -z "${WINDOW_START:-}" ]] ||
  cannot_measure "FLEET_SINCE and WINDOW_START both name the start of the three hours: set one"

readonly route=/api/v1/priorities
readonly forms=(full summary)
declare -rA title=([full]='the full read' [summary]='the summary')
readonly summary_below=2048 bound_ms=200 reads_wanted=200 window_s=10800 max_time_s=60

work_dir
trap 'rm -rf "$work"' EXIT

# now: the host's clock, in seconds since the epoch.
now() {
  local seconds
  seconds="$(date -u +%s)"
  [[ "$seconds" =~ ^[0-9]+$ ]] || cannot_measure "date -u +%s answered $seconds, not a count of seconds"
  printf '%s' "$seconds"
}

if [[ -n "${WINDOW_START:-}" ]]; then
  # The negative control: the three hours it names, whatever commit the fleet serves.
  epoch WINDOW_START
  start_s="$epoch_s"
  since_name=WINDOW_START
  printf "WINDOW_START=%s: this look reads the three hours from that time and skips the test of the fleet's commit\n" \
    "$WINDOW_START"
  now_s="$(now)"
  if ((now_s < start_s + window_s)); then
    printf 'the three hours from %s end at %s, which is still to come: read again at or after that time with WINDOW_START=%s\n' \
      "$WINDOW_START" "$(stamp $((start_s + window_s)))" "$WINDOW_START"
    exit 3
  fi
else
  # A FLEET_SINCE this script does not print ends the look before it reads anything.
  [[ -z "${FLEET_SINCE:-}" ]] || epoch FLEET_SINCE

  # First: the commit every live server process serves, and whether it carries the merge.
  code="$(curl --compressed --max-time "$max_time_s" -sS -o "$work/healthz" -w '%{http_code}' \
    "$base/healthz" 2>"$work/curl" </dev/null)" || code=000
  fleet_commit "$code"
  readonly fleet
  carries "$fleet"
  if [[ "$carried" == no ]]; then
    printf "production's fleet serves %s, which does not carry %s (GitHub's compare: %s)\n" \
      "$fleet" "$merge" "$compared"
    exit 3
  fi

  # Second: the three hours from FLEET_SINCE.
  now_s="$(now)"
  fleet_since "$now_s"
  # A look that found fewer than 200 reads of a form named the end of the three hours it read,
  # where the next three start: that value stands where it is past the announcement.
  if ((earlier_s > since_s)); then since_s="$earlier_s" since="$FLEET_SINCE"; fi
  fleet_waits "$now_s" "$window_s"
  start_s="$since_s"
  since_name=FLEET_SINCE
  printf "production's fleet serves %s, which carries %s (GitHub's compare: %s): this look reads the three hours from %s\n" \
    "$fleet" "$merge" "$compared" "$since"
fi
readonly start_s since_name
readonly end_s=$((start_s + window_s))
start="$(stamp "$start_s")"
end="$(stamp "$end_s")"
readonly start end

# Third: the access log lines of the route in those three hours.
access_log "textPayload:\"route=$route \"" "timestamp>=\"$start\"" "timestamp<\"$end\""

# Fourth: the lines of GET answered 200, each form told by its bytes. The fields before `path` are
# the first a line holds, and `status`, `elapsed_ms` and `bytes` come right after `user_agent`, with
# no field between them (`(*recorder).write` in
# packages/envoy/internal/dispatch/accesslog/accesslog.go). Fields after `bytes` hold text the
# caller sent - a page's `web_build`, `web_browser`, `web_tab` and `web_read` - so a run of the
# three can stand inside a caller's value there, and the last run on the line is not always the
# handler's. So the line is read field by field from its start, each value as slog's text handler
# writes it: in double quotes with Go's escapes, a backslash before each quote and backslash, where
# it is empty or holds a space, a quote, `=` or a character that does not print, and bare
# otherwise. A value cannot then pass for fields of its own, and the run read is the one right
# after `user_agent`'s value: the handler's. Every field before `user_agent` is read by that rule
# rather than by its name, so a field the server adds there is read as any other.
readonly head_fields=' msg="dispatch: request" method=([^ ]*) route=([^ ]*) path='
readonly slog_value='("([^"\\]|\\.)*"|[^ "]+)'
readonly through_agent="^( [a-z_]+=$slog_value)* user_agent=$slog_value"
readonly tail_fields='^ status=([0-9]+) elapsed_ms=([0-9]+) bytes=([0-9]+) '
declare -A reads=() smallest=() largest=()
for form in "${forms[@]}"; do
  reads[$form]=0 smallest[$form]='' largest[$form]=''
  : >"$work/elapsed-$form"
done
lines=0
kept=0
while IFS= read -r line || [[ -n "$line" ]]; do
  line=" $line "
  [[ "$line" =~ $head_fields && "${BASH_REMATCH[2]}" == "$route" ]] || continue
  method="${BASH_REMATCH[1]}"
  lines=$((lines + 1))
  # The run is read from the rest of the line once `user_agent`'s value has been read.
  if ! [[ "$line" =~ $through_agent && "${line:${#BASH_REMATCH[0]}}" =~ $tail_fields ]]; then
    at=unknown
    [[ ! "$line" =~ ^\ time=([^ ]+)\  ]] || at="${BASH_REMATCH[1]}"
    cannot_measure "the line of $route at $at holds no status, elapsed_ms and bytes"
  fi
  status=$((10#${BASH_REMATCH[1]}))
  elapsed=$((10#${BASH_REMATCH[2]}))
  bytes=$((10#${BASH_REMATCH[3]}))
  if [[ "$method" != GET ]] || ((status != 200)); then continue; fi
  kept=$((kept + 1))
  if ((bytes < summary_below)); then form=summary; else form=full; fi
  printf '%d\n' "$elapsed" >>"$work/elapsed-$form"
  reads[$form]=$((reads[$form] + 1))
  [[ -n "${smallest[$form]}" ]] && ((smallest[$form] <= bytes)) || smallest[$form]=$bytes
  [[ -n "${largest[$form]}" ]] && ((largest[$form] >= bytes)) || largest[$form]=$bytes
done <"$work/log"
printf 'the log from %s to %s holds %d lines of route %s, %d of them GET answered 200\n' \
  "$start" "$end" "$lines" "$route" "$kept"

# Fifth: each form's p90 by the server's clock.
failed=0 short=0
for form in "${forms[@]}"; do
  name="${title[$form]}"
  if ((reads[$form] > 0)); then
    value="$(p90 "$work/elapsed-$form")"
    if ((value > bound_ms)); then
      verdict=over
      failed=1
    else
      verdict='at most'
    fi
    printf '%s: p90 %d ms over %d reads, %s %d ms\n' "$name" "$value" "${reads[$form]}" "$verdict" "$bound_ms"
    printf '%s: smallest %d bytes, largest %d bytes\n' "$name" "${smallest[$form]}" "${largest[$form]}"
  fi
  if ((reads[$form] < reads_wanted)); then
    printf '%s: %d reads, fewer than %d\n' "$name" "${reads[$form]}" "$reads_wanted"
    short=1
  fi
done

((failed == 0)) || exit 1
if ((short)); then
  # The next three hours start where these end, which the next look takes for the fleet's commit.
  if [[ "$since_name" == FLEET_SINCE ]]; then
    printf 'read again at or after %s with FLEET_SINCE=%s FLEET_COMMIT=%s\n' \
      "$(stamp $((end_s + window_s)))" "$end" "$fleet"
  else
    printf 'read again at or after %s with %s=%s\n' "$(stamp $((end_s + window_s)))" "$since_name" "$end"
  fi
  exit 3
fi
