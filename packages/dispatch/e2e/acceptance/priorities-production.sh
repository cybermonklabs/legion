#!/usr/bin/env bash
# Measures in production the time the server takes to answer the priorities read in each of its two
# forms (the check c-both-forms-production): the p90 of the access log's `elapsed_ms`, for the full
# read over three hours of people's own reads of GET /api/v1/priorities, and for the summary over a
# probe of 200 reads of GET /api/v1/priorities?summary=true that this script sends itself, each
# read back from the deployment's container logs.
#
# Inputs: DISPATCH_URL (the deployed Dispatch), DISPATCH_TOKEN or DISPATCH_TOKEN_FILE (an agent
# bearer, read here and never printed), MERGE_SHA (the merge commit the fleet must carry) and
# LOGGING_PROJECT (the project that holds the deployment's container logs), all four required. An
# earlier look's values, each printed on the line that ends that look: FLEET_SINCE, from which the
# three hours run, and FLEET_COMMIT, the commit they count for; and PROBE_ID, PROBE_AT and
# PROBE_STOPPED, all three or none, with which the look sends no probe and reads back that probe's
# lines. WINDOW_START, which only the check's negative control sets, is the start of the three
# hours: the look then skips the test of the fleet's commit and the wait for it, and sends no probe,
# since a probe reads the build production serves now and not the build of that window.
#
# A look: /healthz's `fleet_commit`, the commit every live server process serves, must carry
# MERGE_SHA by GitHub's compare (`identical` or `ahead`), and with PROBE_ID the commit inside the
# probe id must too; the three hours from FLEET_SINCE must have passed. Then the full read: `gcloud
# logging read` gives the access log lines of route /api/v1/priorities in those hours, and the look
# keeps those of `method=GET` and `status=200` whose `user_agent` does not start with
# `priorities-production/`, a probe's. A line carries no query string, so its `bytes`, the bytes
# sent after compression, tell the two forms apart: one at or above 2,048 bytes is the full read,
# and one below it a summary (`?summary=true`, two counts and no row) that a person sent, which the
# look counts and no verdict reads. Then the summary, from a probe (lib.sh): 200 reads of it, one at
# a time, each with the User-Agent `priorities-production/<probe id>/summary`, until 21 of them
# took over 1,000 ms by curl's `time_total`; then the probe's lines from `gcloud logging read`,
# read again every 30 s for at most 10 minutes. Each form's p90 is the value at rank ceil(0.9 n) of
# its lines' `elapsed_ms` in ascending order, the summary's over every line of the probe whatever
# its status.
#
# FLEET_SINCE is the start of a look's three hours, which this look reads, and after which it sends
# its probe. The server writes the line
# `msg="dispatch: every live server process serves one build; announced it"` once, when every live
# server process serves one build (packages/envoy/internal/dispatch/startup/started.go), and the
# look reads the newest such line of the deployment's container logs over the 7 days before now
# (`fleet_since` of lib.sh). Where that line's `commit` field names the fleet's commit, a look's
# three hours start at the moment the fleet began to serve it: FLEET_SINCE is the time of that log
# entry, a fraction of a second counted as a whole one. Where it names another commit, or the log
# holds no such line, FLEET_SINCE is the earlier look's value where FLEET_COMMIT is the fleet's
# commit, and now otherwise. A look that found fewer than 200 reads of the full read named the end
# of the three hours it read, where the next three start, so an earlier look's value for the
# fleet's commit that is past the announcement stands.
#
# Output: `the log from <start> to <end> holds N lines of route /api/v1/priorities, K of them GET
# answered 200, P of those sent by a probe` and `the three hours hold S summaries that people sent,
# below 2048 bytes: no verdict reads them`; `the full read: p90 N ms over M reads, at most 200 ms`
# or `..., over 200 ms` with `the full read: smallest S bytes, largest L bytes`, and `the full
# read: M reads, fewer than 200` where the three hours hold fewer; then `the summary by curl's
# clock: p90 N ms over M reads` and `PROBE_ID=<id> PROBE_AT=<time> PROBE_STOPPED=<none or
# summary:reads>`, or `the summary: not read under WINDOW_START`; then, from the probe's lines,
# `the summary: p90 N ms over M reads, at most 200 ms` (only with all 200 lines) or `..., over 200
# ms`, or `the summary: stopped after M reads, K of them over 200 ms on the server`, and `the
# summary: K of its lines answered a status other than 200 (<statuses>)` where some did. A look
# that waits for the fleet's three hours ends on `production's fleet serves <commit>, and its three
# hours start at <FLEET_SINCE>: read again at or after <FLEET_SINCE + 3 h> with
# FLEET_SINCE=<FLEET_SINCE> FLEET_COMMIT=<commit>`, and one that waits for the full read's 200
# reads or for the probe's lines on `read again at or after <time> with ...`, naming what the next
# look takes: `FLEET_SINCE=<time> FLEET_COMMIT=<commit>` for the next three hours
# (`WINDOW_START=<time>` under WINDOW_START), then the probe's three values where the next look
# reads its lines back, or `no PROBE_ID` where it sends a new probe. A look that waits for the fleet
# ends on a line of its own that says which: the fleet serves no one commit, it does not carry
# MERGE_SHA, GitHub did not answer, or GitHub's compare says neither way. That line names no value:
# the next look takes the inputs this one took.
#
# Exit codes: 0 both forms at most 200 ms, the full read over at least 200 reads and the summary
# over all 200 lines of the probe; 1 a form over 200 ms, a line of the probe whose status is not
# 200, or a stopped probe whose lines hold 21 or more over 200 ms; 2 the look cannot measure (an
# input unset or malformed, no answer from /healthz, a first answer of the probe that is not 200 or
# does not hold the summary's two counts, a log read that failed, an announcement of the fleet's
# commit whose entry holds no time as Logging writes one, a line of the route without its fields,
# no line of the probe after 10 minutes, a probe id of another build, or under WINDOW_START a full
# read that neither fails nor waits, since the summary is not read); 3 a look that waits (a fleet
# that does not carry the merge or serves no one commit, a compare GitHub does not answer, three
# hours still to come, a full read with fewer than 200 reads, lines of the probe the log lacks, or a
# stopped probe whose lines hold fewer than 21 over 200 ms). Exit 1 comes before exit 3.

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
# The full read's bound is the probe's, lib.sh's `bound_ms`, which probe_numbers sets.
readonly summary_below=2048 reads_wanted=200 window_s=10800 max_time_s=60
# The probe's one form, the summary, as lib.sh's steps of a probe read it, with lib.sh's numbers.
readonly forms=(summary)
declare -rA title=([summary]='the summary')
declare -rA probe_path=([summary]="$route?summary=true")
readonly agent_prefix=priorities-production probe_route="$route"

work_dir
trap 'rm -rf "$work"' EXIT
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

# probe_first_answer FORM: the probe's first answer of the summary, which send_probe has found 200,
# holds its two counts as numbers (displaymodel.Priorities), else the look cannot measure: an answer that
# is not the summary times nothing the check measures.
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
  # The negative control: the three hours it names, whatever commit the fleet serves.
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
  # A FLEET_SINCE this script does not print ends the look before it reads anything.
  [[ -z "${FLEET_SINCE:-}" ]] || epoch FLEET_SINCE

  # First: the commit every live server process serves, and whether it carries the merge; with
  # PROBE_ID, whether the commit that probe read carries it too.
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

  # Second: the three hours from FLEET_SINCE.
  now_s="$(now)"
  fleet_since "$now_s"
  # A look that found fewer than 200 reads of the full read named the end of the three hours it
  # read, where the next three start: that value stands where it is past the announcement.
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

# Third: the full read, from people's reads: the access log lines of the route in those three
# hours.
access_log "textPayload:\"route=$route \"" "timestamp>=\"$start\"" "timestamp<\"$end\""

# The lines of GET answered 200 that no probe sent, each form told by its bytes. The fields before
# `path` are the first a line holds, and `user_agent`, `status`, `elapsed_ms` and `bytes` come in a
# row after the fields a caller names, with no field between them (`(*recorder).write` in
# packages/envoy/internal/dispatch/accesslog/accesslog.go). Fields after `bytes` hold text the
# caller sent - a page's `web_build`, `web_browser`, `web_tab` and `web_read` - so a run of the
# four can stand inside a caller's value there, and the last run on the line is not always the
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
route_lines=0 kept=0 probes=0 summaries=0 reads=0 smallest='' largest=''
: >"$work/elapsed-full"
while IFS= read -r line || [[ -n "$line" ]]; do
  line=" $line "
  [[ "$line" =~ $head_fields && "${BASH_REMATCH[2]}" == "$route" ]] || continue
  method="${BASH_REMATCH[1]}"
  route_lines=$((route_lines + 1))
  # `user_agent`'s value is read field by field from the line's start (group 4 of through_agent,
  # quotes kept), and the run of the three from the rest of the line right after it.
  agent='' rest=''
  if [[ "$line" =~ $through_agent ]]; then
    agent="${BASH_REMATCH[4]}" rest="${line:${#BASH_REMATCH[0]}}"
  fi
  if ! [[ -n "$rest" && "$rest" =~ $tail_fields ]]; then
    at=unknown
    [[ ! "$line" =~ ^\ time=([^ ]+)\  ]] || at="${BASH_REMATCH[1]}"
    cannot_measure "the line of $route at $at holds no user_agent, status, elapsed_ms and bytes"
  fi
  status=$((10#${BASH_REMATCH[1]}))
  elapsed=$((10#${BASH_REMATCH[2]}))
  bytes=$((10#${BASH_REMATCH[3]}))
  if [[ "$method" != GET ]] || ((status != 200)); then continue; fi
  kept=$((kept + 1))
  # A probe's own line, this look's or an earlier one's, is no read a person sent.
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

# The full read's p90 by the server's clock.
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

# Fourth: the summary, from a probe, which a look under WINDOW_START does not send: a probe reads
# the build production serves now, not the build of that window.
if [[ -n "${WINDOW_START:-}" ]]; then
  printf '%s: not read under WINDOW_START\n' "${title[summary]}"
  ((failed == 0)) || exit 1
  if ((short)); then
    # The next three hours start where these end.
    printf 'read again at or after %s with WINDOW_START=%s\n' "$(stamp $((end_s + window_s)))" "$end"
    exit 3
  fi
  cannot_measure "WINDOW_START sends no probe: this look measured the full read alone, and not the summary"
fi
# The three hours from FLEET_SINCE have run, so the pools hold connections of every age up to the
# hour after which pgxpool closes one (the store sets no lifetime of its own, store.Open), and not
# only the deploy's new ones. Each read takes the plan its connection holds then.
if ((replay)); then
  printf 'PROBE_ID given: this look sends nothing and reads back the lines of probe %s\n' "$probe_id"
else
  send_probe
fi
readonly probe_id probe_at probe_at_s stopped
probe_sent
readonly stopped_form

# Fifth: the probe's lines in the container logs, from PROBE_AT to `log_window_s` after it.
probe_lines

# Sixth: the summary's p90 by the server's clock, over every line of the probe whatever its status.
probe_verdicts

((failed == 0)) || exit 1
probe_waits
if ((short)); then
  # The next three hours start where these end. The next look reads this probe's lines back where
  # the log holds them all or may still take them in, and sends a new probe where one is owed.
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
