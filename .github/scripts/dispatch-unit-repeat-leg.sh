#!/usr/bin/env bash
# Run one repeat leg and record what stopped it before its summary runs.
# Usage: dispatch-unit-repeat-leg.sh <deadline-seconds> <kill-after-seconds> <out-dir> <command...>
# A command that loads .github/scripts/dispatch-unit-repeat-progress.ts also lets the script stop
# the leg early, once a test file's ended runs project its last run past the deadline.
set -euo pipefail

deadline=$1 kill_after=$2 out=$3
shift 3
mkdir -p "$out"
record="$out/deadline.txt"
stderr="$out/bun.stderr"
progress="$out/progress.tsv"
overruns="$out/overruns.tsv"
: > "$record"
: > "$stderr"
: > "$progress"

projection_seconds=${REPEAT_LEG_PROJECTION_SECONDS:-5}
if [[ ! "$projection_seconds" =~ ^[0-9]+(\.[0-9]+)?$ || "$projection_seconds" =~ ^0+(\.0+)?$ ]]; then
  echo "REPEAT_LEG_PROJECTION_SECONDS is a number of seconds above 0, not '$projection_seconds'" >&2
  exit 2
fi
# A file's runs are projected to the command's own --rerun-each, one where it names none.
reruns=1
previous=
for word in "$@"; do
  case $word in
    --rerun-each=*) reruns=${word#*=} ;;
    *) if [[ "$previous" == --rerun-each ]]; then reruns=$word; fi ;;
  esac
  previous=$word
done

# GNU timeout prefixes its line with the name it runs under: on the Ubuntu 24.04 runner it writes
# `/usr/bin/timeout:`, as it was called (run 47384859122), and coreutils 9.7 writes `timeout:`.
sent_signal() { grep -aqE "^(/usr/bin/)?timeout: sending signal $1 to command" "$stderr"; }

timeout_pid=
stopped=
stop_signal=
signals=0
deadline_preceded_stop=no
# $1 is the signal passed to timeout; $2 is the record line of what stopped the leg, the first only.
# shellcheck disable=SC2329 # Invoked by the signal traps below.
stop() {
  if [[ -z "$stopped" ]]; then
    stopped=$2
    stop_signal=$1
    if sent_signal TERM; then deadline_preceded_stop=yes; fi
    printf '%s\n' "$2" >> "$record"
  fi
  signals=$((signals + 1))
  if [[ -n "$timeout_pid" ]]; then kill -s "$1" "$timeout_pid" 2>/dev/null || true; fi
}
trap 'stop TERM cancelled=TERM' TERM
trap 'stop INT cancelled=INT' INT
trap 'stop TERM projected=yes' USR1

# Each test file whose runs cannot all end by the deadline, from the progress preload's lines: the
# end of its latest ended run, then each run still to come as fast as its fastest. One line a
# file: the file, its runs ended, the reruns, its fastest run, its projected end and the deadline,
# each time in ms from the leg's start.
overrun_files() {
  awk -F '\t' -v reruns="$reruns" -v start="$started_ms" -v deadline="$deadline" '
    NF != 3 { next }
    $1 == "run" { began[$2] = $3 }
    $1 == "done" && ($2 in began) {
      took = $3 - began[$2]
      if (!($2 in fastest) || took < fastest[$2]) fastest[$2] = took
      ended[$2]++
      last[$2] = $3
      delete began[$2]
    }
    END {
      for (file in ended) {
        end = last[file] - start + (reruns - ended[file]) * fastest[file]
        if (ended[file] < reruns && end > deadline * 1000)
          printf "%s\t%d\t%d\t%d\t%d\t%d\n", file, ended[file], reruns, fastest[file], end, deadline * 1000
      }
    }' "$progress"
}

# Reads the progress file every REPEAT_LEG_PROJECTION_SECONDS while the leg runs, and stops the leg
# through the USR1 trap above at the first read that finds a file whose runs cannot end in time.
watch_projection() {
  nap=
  trap 'kill "$nap" 2>/dev/null; exit 0' TERM
  while :; do
    sleep "$projection_seconds" &
    nap=$!
    wait "$nap"
    found=$(overrun_files)
    if [[ -n "$found" ]]; then
      printf '%s\n' "$found" > "$overruns"
      kill -USR1 "$leg_pid"
      return 0
    fi
  done
}

leg_pid=$$
export REPEAT_LEG_PROGRESS="$progress"
started_ms=${EPOCHREALTIME//[!0-9]/}
started_ms=${started_ms:0:-3}
# Write stderr directly so the trap can see a TERM line that timeout already wrote.
# Follow the file for the step log; an inherited pipe must not delay the survivor sweep.
LC_ALL=C /usr/bin/timeout --verbose --signal=TERM --kill-after="$kill_after" "$deadline" "$@" 2>> "$stderr" &
timeout_pid=$!
if [[ -n "$stopped" ]]; then kill -s "$stop_signal" "$timeout_pid" 2>/dev/null || true; fi
tail --pid="$timeout_pid" --sleep-interval=.1 -n +1 -f -- "$stderr" >&2 &
log_pid=$!
watch_projection &
watch_pid=$!

while :; do
  before=$signals
  status=0
  wait "$timeout_pid" || status=$?
  # A trapped signal interrupts wait before timeout has necessarily exited.
  [[ "$signals" != "$before" ]] || break
done
# A projection read after timeout has ended stops nothing.
trap '' USR1
kill -TERM "$watch_pid" 2>/dev/null || true
wait "$watch_pid" 2>/dev/null || true

killed=no
expired=no
if sent_signal KILL; then killed=yes; fi
if sent_signal TERM && { [[ -z "$stopped" ]] || [[ "$deadline_preceded_stop" == yes ]]; }; then expired=yes; fi
printf 'status=%s\nkilled=%s\ndeadline=%s\n' "$status" "$killed" "$expired" >> "$record"

proc_root=${REPEAT_LEG_PROC_ROOT:-/proc}
survivor_seconds=${REPEAT_LEG_SURVIVOR_SECONDS:-10}
survivors=()
read_survivors() {
  local file stat state group pid
  survivors=()
  for file in "$proc_root"/[0-9]*/stat; do
    stat=
    # The process name can contain spaces, parentheses and newlines. Strip it through its last ') '.
    IFS= read -r -d '' stat 2>/dev/null < "$file" || [[ -n "$stat" ]] || continue
    read -r state _ group _ <<< "${stat##*) }"
    if [[ "$group" == "$timeout_pid" && "$state" != Z ]]; then
      pid=${file%/stat}
      survivors+=("${pid##*/}")
    fi
  done
}

# timeout waits for its command, not the process group. End any live descendants it left behind.
read_survivors
if ((${#survivors[@]})); then
  printf 'survivors=yes\n' >> "$record"
  kill -KILL -- "-$timeout_pid" 2>/dev/null || true
  SECONDS=0
  while :; do
    read_survivors
    ((${#survivors[@]} && SECONDS < survivor_seconds)) || break
    sleep .1
  done
  if ((${#survivors[@]})); then
    printf 'survivors_alive=%s\n' "${survivors[*]}" >> "$record"
    printf 'Repeat leg still has live processes: %s\n' "${survivors[*]}" >&2
    if ((status == 0)); then status=1; fi
  fi
fi
wait "$log_pid" || true
exit "$status"
