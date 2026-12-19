#!/usr/bin/env bash
# Measures in production how long the server takes to answer the writes people make (INFRA-6722's
# write path, judged by R2's write limit): for each route ROUTES names, the access log's lines of
# one window, read from the deployment's container logs, and their time on the server.
#
# Inputs: ROUTES, `;`-separated `METHOD route-template` pairs, each route as the access log's
# `route` field writes it (`POST /api/v1/issues;PATCH /api/v1/issues/{key}`); CALLER, `all` or
# `user` (a signed-in person, the line's `caller_kind=user`); one window, either FROM and TO, or
# MERGE_SHA and HOURS; LOGGING_PROJECT, the project that holds the deployment's container logs;
# MIN_N, the fewest lines a verdict reads (default 200); LOGGING_NAMESPACE, the Kubernetes
# namespace of the deployment (default `dispatch`; lib.sh's container_log reads it). LOG_FILE,
# for writes-production.test.sh only, is read in place of `gcloud logging read`: the log entries
# of the window, of any route, each a line `<timestamp>\t<insertId>\t<text>` as
# `gcloud logging read --format='value(timestamp,insertId,textPayload)'` writes it.
#
# The window: FROM and TO, each UTC to the second (YYYY-MM-DDTHH:MM:SSZ), read as
# FROM <= timestamp < TO. Or MERGE_SHA and HOURS: /healthz's `fleet_commit` at DISPATCH_URL must
# carry MERGE_SHA by GitHub's compare (`identical` or `ahead`), and the window is the HOURS from
# the moment production began to serve a build that carries it, counted across every later build
# that carries it too. The server writes `msg="dispatch: every live server process serves one
# build; announced it"` with the build's `commit` when every live server process serves one build
# (packages/envoy/internal/dispatch/startup/started.go). The look reads every such line since
# MERGE_SHA was committed, newest first, and the window starts at the oldest of the unbroken run
# of them, back from the newest, whose commits carry MERGE_SHA: a deploy of a later build that
# carries it does not start the window again, and a build that does not (a rollback) ends the run.
# A fraction of a second of the line's time counts as a whole one. Where the log holds no such
# line, FLEET_SINCE starts the window where its FLEET_COMMIT carries MERGE_SHA, as the line a look
# that waits ends on names them; else the window starts now.
#
# Cloud Logging's paged read can return one entry twice (four reads of one week of creates on
# 2026-12-18 each wrote 1,885 lines of 1,884 entries, a different entry twice each time), so the
# look counts each entry, by its timestamp and insertId, once.
#
# A line counts for a route where its head, the first ` msg="dispatch: request" method=M route=R
# path=` of it, names that method and route exactly, and, for CALLER=user, the `caller_kind`
# right after its path is `user`. Its timings are the last run of ` status=S elapsed_ms=E bytes=B
# db_ms=D db_calls=C db_wait_ms=W` in it once every quoted value is blanked: a client writes text
# that can hold such a run only in a quoted value (its user agent, before the handler's run; its
# Dispatch-Web-Build header, written as `web_build` after it), since the log quotes every value
# that holds a space, an `=` or a quote. A percentile is the value at rank ceil(q n) of the n
# values in ascending order. Every line counts, whatever its status.
#
# Output, one line per route:
#   <M> <route> caller=<c> from=<t> to=<t> n=<n> ok=<pct> p50=<ms> p95=<ms> p99=<ms>
#     db_calls_p50=<n> db_calls_p95=<n> db_share=<x.xx> verdict=<PASS|OVER|UNKNOWN>
# `ok` is the share of lines answered 2xx, in percent; `db_share` the mean over lines with a
# non-zero elapsed_ms of db_ms / elapsed_ms, at most 1. PASS is p95 <= 500 and p99 <= 2,000;
# OVER is either over. Fewer than MIN_N lines is UNKNOWN, written
# `verdict=UNKNOWN: <n> lines, fewer than <MIN_N>`, with `-` for each value no line gives: an
# empty set is never PASS. A window still to end, and a fleet that does not carry MERGE_SHA, end
# on a line that says when to read again and exit 3: `production's fleet has carried <merge> since
# <from> (<what started it>): read again at or after <to> with FLEET_SINCE=<from>
# FLEET_COMMIT=<commit>`, or `production's fleet serves <commit>, which does not carry <merge>`.
#
# Exit codes: 0 every route PASS; 1 a route OVER; 2 the look cannot measure (a route UNKNOWN, an
# input unset or malformed, a `gcloud logging read` that fails, a line of a route without its
# timings, no answer from /healthz); 3 a look that waits. Exit 1 comes before exit 2.

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: ROUTES='<METHOD> <route>[;<METHOD> <route>...]' CALLER=<all|user> \
         LOGGING_PROJECT=<project of the container logs> [MIN_N=<lines>] [LOGGING_NAMESPACE=<namespace>] \
         FROM=<time> TO=<time> writes-production.sh
       ... MERGE_SHA=<merge commit> HOURS=<hours> DISPATCH_URL=<deployed Dispatch> \
         [FLEET_SINCE=<time> FLEET_COMMIT=<commit>] writes-production.sh
       (each time UTC to the second, YYYY-MM-DDTHH:MM:SSZ)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env ROUTES CALLER
require_commands awk jq sort
[[ -n "${LOG_FILE:-}" ]] || {
  require_env LOGGING_PROJECT
  require_commands gcloud
}

case "$CALLER" in
  all | user) readonly kind="$CALLER" ;;
  *) cannot_measure "CALLER is $CALLER, not all or user" ;;
esac
readonly min_n="${MIN_N:-200}"
[[ "$min_n" =~ ^[1-9][0-9]*$ ]] || cannot_measure "MIN_N is $min_n, not a whole number above 0"
if [[ -n "${LOG_FILE:-}" ]]; then
  [[ -r "$LOG_FILE" ]] || cannot_measure "LOG_FILE $LOG_FILE is not a readable file"
fi

# The routes, each a method of capital letters and a route template that starts with / and holds
# no space or quote, as the access log writes both bare.
declare -a methods=() templates=()
IFS=';' read -r -a pairs <<<"$ROUTES"
for pair in "${pairs[@]}"; do
  [[ "$pair" =~ ^\ *([A-Z]+)\ (/[^\ \"\\]*)\ *$ ]] ||
    cannot_measure "ROUTES holds '$pair', not a method of capital letters, one space and a route that starts with /"
  methods+=("${BASH_REMATCH[1]}")
  templates+=("${BASH_REMATCH[2]}")
done
((${#methods[@]})) || cannot_measure "ROUTES names no route"

work_dir
trap 'rm -rf "$work"' EXIT

# carried COMMIT: sets `carried`, yes where COMMIT carries MERGE_SHA and no where it does not, by
# GitHub's compare (lib.sh's carries), asking GitHub once for each commit.
declare -A carrying=()
carried() {
  if [[ -z "${carrying[$1]:-}" ]]; then
    carries "$1"
    carrying[$1]="$carried"
  fi
  carried="${carrying[$1]}"
}

# carried_since NOW: sets `since_s`, the start of the window of MERGE_SHA in seconds since the
# epoch, and `since_by`, what started it, as the header says: the oldest announcement of the
# unbroken run of builds that carry MERGE_SHA, read back to the time MERGE_SHA was committed; else
# FLEET_SINCE where FLEET_COMMIT carries it; else NOW.
# shellcheck disable=SC2034 # `epoch` reads `whole` through its name
carried_since() {
  local merged time text commit whole fraction
  local msg='msg="dispatch: every live server process serves one build; announced it"'
  local entry_time='^([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(\.[0-9]+)?Z$'
  since_s=0 since_by=''
  if ! merged="$(gh api "repos/cybermonklabs/legion/commits/$merge" --jq .commit.committer.date \
    2>"$work/gh" </dev/null)"; then
    printf 'GitHub did not answer when %s was committed: %s\n' "$merge" "$(head -c 300 "$work/gh" | tr '\n' ' ')"
    exit 3
  fi
  [[ "$merged" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] ||
    cannot_measure "GitHub answered $merged as the time $merge was committed, not a time"
  container_log --order=desc --format='value(timestamp,textPayload)' "textPayload:\"${msg//\"/\\\"}\"" \
    "timestamp>=\"$merged\""
  mv "$work/log" "$work/announcements"
  while IFS=$'\t' read -r time text; do
    text=" $text "
    [[ "$text" == *" $msg "* && "$text" =~ \ commit=([0-9a-f]{40})\  ]] ||
      cannot_measure "an announcement of production's build names no commit: $time$text"
    commit="${BASH_REMATCH[1]}"
    carried "$commit"
    [[ "$carried" == yes ]] || break
    [[ "$time" =~ $entry_time ]] ||
      cannot_measure "the announcement of $commit holds the time $time, not one as Logging writes it (YYYY-MM-DDTHH:MM:SS[.fraction]Z)"
    whole="${BASH_REMATCH[1]}Z" fraction="${BASH_REMATCH[2]}"
    epoch whole
    since_s="$epoch_s" since_by="the announcement of $commit" since_commit="$commit"
    [[ "$fraction" != *[1-9]* ]] || since_s=$((since_s + 1))
  done <"$work/announcements"
  ((since_s == 0)) || return 0
  if [[ -n "${FLEET_SINCE:-}${FLEET_COMMIT:-}" ]]; then
    [[ -n "${FLEET_SINCE:-}" && "${FLEET_COMMIT:-}" =~ ^[0-9a-f]{40}$ ]] ||
      cannot_measure "FLEET_SINCE and FLEET_COMMIT come together, a time and a commit's 40 hex digits"
    carried "$FLEET_COMMIT"
    if [[ "$carried" == yes ]]; then
      epoch FLEET_SINCE
      since_s="$epoch_s" since_by="FLEET_SINCE of $FLEET_COMMIT" since_commit="$FLEET_COMMIT"
      return 0
    fi
  fi
  since_s="$1" since_commit="$fleet"
  since_by="now: the log holds no announcement since $merged of a build that carries it"
}

# The window, FROM <= timestamp < TO.
if [[ -n "${FROM:-}${TO:-}" ]]; then
  [[ -z "${MERGE_SHA:-}${HOURS:-}" ]] || cannot_measure "give one window: FROM and TO, or MERGE_SHA and HOURS"
  [[ -n "${FROM:-}" && -n "${TO:-}" ]] || cannot_measure "FROM and TO come together"
  epoch FROM
  from_s="$epoch_s"
  epoch TO
  to_s="$epoch_s"
  from="$FROM" to="$TO"
elif [[ -n "${MERGE_SHA:-}${HOURS:-}" ]]; then
  [[ -n "${MERGE_SHA:-}" && -n "${HOURS:-}" ]] || cannot_measure "MERGE_SHA and HOURS come together"
  require_env DISPATCH_URL
  require_commands curl gh
  readonly merge="$MERGE_SHA"
  [[ "$merge" =~ ^[0-9a-f]{40}$ ]] || cannot_measure "MERGE_SHA is $merge, not a commit's 40 hex digits"
  [[ "$HOURS" =~ ^[1-9][0-9]*$ ]] || cannot_measure "HOURS is $HOURS, not a whole number above 0"
  # shellcheck disable=SC2031 # the DISPATCH_URL `cli` exports is its own; this one is the caller's
  readonly base="${DISPATCH_URL%/}" max_time_s=60
  fetch "$work/healthz" "$base/healthz"
  fleet_commit "$code"
  readonly fleet
  carried "$fleet"
  if [[ "$carried" == no ]]; then
    printf "production's fleet serves %s, which does not carry %s (GitHub's compare: %s)\n" \
      "$fleet" "$merge" "$compared"
    exit 3
  fi
  carried_since "$(now)"
  from_s="$since_s" to_s=$((since_s + HOURS * 3600))
  from="$(stamp "$from_s")" to="$(stamp "$to_s")"
else
  usage
  cannot_measure "give one window: FROM and TO, or MERGE_SHA and HOURS"
fi
((from_s < to_s)) || cannot_measure "the window from $from to $to is empty"
readonly from to from_s to_s

# A window that has not ended holds only some of its lines: the look waits for it.
if [[ -z "${LOG_FILE:-}" ]] && (($(now) < to_s)); then
  if [[ -n "${MERGE_SHA:-}" ]]; then
    printf "production's fleet has carried %s since %s (%s): read again at or after %s with FLEET_SINCE=%s FLEET_COMMIT=%s\n" \
      "$merge" "$from" "$since_by" "$to" "$from" "$since_commit"
  else
    printf 'the window from %s to %s has not ended: read again at or after %s\n' "$from" "$to" "$to"
  fi
  exit 3
fi

# route_lines M R: the timings of each entry of route R by method M in $work/log, each entry a
# line `<timestamp>\t<insertId>\t<text>` and counted once, into $work/timings as
# `status elapsed_ms db_ms db_calls`, one line each. A line that is not an entry, or an entry of
# the route without its run of timings, ends the look, which cannot measure.
# shellcheck disable=SC2016 # the awk program names awk variables, not shell ones
route_lines() {
  awk -v method="$1" -v route="$2" -v caller="$kind" -v bad="$work/bad" '
    BEGIN {
      head = " msg=\"dispatch: request\" method="
      want = method " route=" route " path="
      run = " status=[0-9]+ elapsed_ms=[0-9]+ bytes=[0-9]+ db_ms=[0-9]+ db_calls=[0-9]+ db_wait_ms=[0-9]+"
    }
    {
      first = index($0, "\t")
      second = first ? index(substr($0, first + 1), "\t") : 0
      if (second == 0) {
        print "not an entry (timestamp, insertId and text, tab-separated): " $0 > bad
        exit 1
      }
      entry = substr($0, 1, first + second - 1)
      text = substr($0, first + second + 1)
      if (entry in seen) next
      seen[entry] = 1
      at = index(text, head)
      if (at == 0) next
      rest = substr(text, at + length(head))
      if (substr(rest, 1, length(want)) != want) next
      if (caller != "all") {
        rest = substr(rest, length(want) + 1)
        sub(/^[^ ]*/, "", rest)
        if (substr(rest, 1, length(" caller_kind=" caller " ")) != " caller_kind=" caller " ") next
      }
      last = ""
      line = text
      # Every quoted value blanked: a run a client wrote inside one is not the handler run.
      gsub(/"([^"\\]|\\.)*"/, "\"\"", line)
      while (match(line, run)) {
        last = substr(line, RSTART, RLENGTH)
        line = substr(line, RSTART + RLENGTH)
      }
      if (last == "") {
        print "a line of " method " " route " holds no run of its timings: " text > bad
        exit 1
      }
      split(last, field, /[ =]/)
      # field: "" status S elapsed_ms E bytes B db_ms D db_calls C db_wait_ms W
      print field[3], field[5], field[9], field[11]
    }
  ' "$work/log" >"$work/timings" || {
    [[ -s "$work/bad" ]] || cannot_measure "awk failed reading the log entries of $1 $2"
    cannot_measure "$(head -c 600 "$work/bad")"
  }
}

# rank_of N Q: ceil(Q/100 N), the rank of the Qth percentile among N values.
rank_of() { printf '%s' $((($2 * $1 + 99) / 100)); }

# column_at COLUMN RANK: the value at RANK of $work/timings' COLUMN in ascending order. The last
# awk reads all sort writes: one that stopped at RANK would end sort on SIGPIPE once sort's output
# passes the pipe's buffer, and pipefail would end the look with 141.
column_at() {
  awk -v c="$1" '{ print $c }' "$work/timings" | sort -n | awk -v r="$2" 'NR == r { v = $0 } END { print v }'
}

any_over=0 any_unknown=0
for i in "${!methods[@]}"; do
  method="${methods[$i]}" route="${templates[$i]}"
  if [[ -n "${LOG_FILE:-}" ]]; then
    cp "$LOG_FILE" "$work/log"
  else
    # access_log's read, with each entry's timestamp and insertId before its text.
    terms=("textPayload:\"msg=\\\"dispatch: request\\\"\"" "textPayload:\"method=$method route=$route \""
      "timestamp>=\"$from\"" "timestamp<\"$to\"")
    [[ "$kind" == all ]] || terms+=("textPayload:\"caller_kind=$kind \"")
    container_log --format='value(timestamp,insertId,textPayload)' "${terms[@]}"
  fi
  route_lines "$method" "$route"
  n="$(awk 'END { print NR }' "$work/timings")"
  prefix="$method $route caller=$kind from=$from to=$to n=$n"
  if ((n == 0)); then
    printf '%s ok=- p50=- p95=- p99=- db_calls_p50=- db_calls_p95=- db_share=- verdict=UNKNOWN: 0 lines, fewer than %s\n' \
      "$prefix" "$min_n"
    any_unknown=1
    continue
  fi
  read -r ok share < <(awk '
    { if ($1 >= 200 && $1 < 300) ok++; if ($2 > 0) { s = $3 / $2; share += (s > 1 ? 1 : s); timed++ } }
    END { printf "%.1f %s\n", 100 * ok / NR, timed ? sprintf("%.2f", share / timed) : "-" }
  ' "$work/timings")
  p50="$(column_at 2 "$(rank_of "$n" 50)")"
  p95="$(column_at 2 "$(rank_of "$n" 95)")"
  p99="$(column_at 2 "$(rank_of "$n" 99)")"
  calls50="$(column_at 4 "$(rank_of "$n" 50)")"
  calls95="$(column_at 4 "$(rank_of "$n" 95)")"
  if ((n < min_n)); then
    verdict="UNKNOWN: $n lines, fewer than $min_n"
    any_unknown=1
  elif ((p95 <= 500 && p99 <= 2000)); then
    verdict=PASS
  else
    verdict=OVER
    any_over=1
  fi
  printf '%s ok=%s p50=%s p95=%s p99=%s db_calls_p50=%s db_calls_p95=%s db_share=%s verdict=%s\n' \
    "$prefix" "$ok" "$p50" "$p95" "$p99" "$calls50" "$calls95" "$share" "$verdict"
done

((any_over == 0)) || exit 1
((any_unknown == 0)) || exit 2
exit 0
