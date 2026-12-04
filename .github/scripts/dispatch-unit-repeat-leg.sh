#!/usr/bin/env bash
# Run one repeat leg and record what stopped it before its summary runs.
set -euo pipefail

deadline=$1 kill_after=$2 out=$3
shift 3
mkdir -p "$out"
record="$out/deadline.txt"
stderr="$out/bun.stderr"
: > "$record"
: > "$stderr"

# GNU timeout prefixes its line with the name it runs under: on the Ubuntu 24.04 runner it writes
# `/usr/bin/timeout:`, as it was called (run 47384859122), and coreutils 9.7 writes `timeout:`.
sent_signal() { grep -aqE "^(/usr/bin/)?timeout: sending signal $1 to command" "$stderr"; }

timeout_pid=
cancelled=
signals=0
deadline_preceded_cancel=no
# shellcheck disable=SC2329 # Invoked by the signal traps below.
cancel() {
  if [[ -z "$cancelled" ]]; then
    cancelled=$1
    if sent_signal TERM; then deadline_preceded_cancel=yes; fi
    printf 'cancelled=%s\n' "$cancelled" >> "$record"
  fi
  signals=$((signals + 1))
  if [[ -n "$timeout_pid" ]]; then kill -s "$1" "$timeout_pid" 2>/dev/null || true; fi
}
trap 'cancel TERM' TERM
trap 'cancel INT' INT

# Write stderr directly so the trap can see a TERM line that timeout already wrote.
# Follow the file for the step log; an inherited pipe must not delay the survivor sweep.
LC_ALL=C /usr/bin/timeout --verbose --signal=TERM --kill-after="$kill_after" "$deadline" "$@" 2>> "$stderr" &
timeout_pid=$!
if [[ -n "$cancelled" ]]; then kill -s "$cancelled" "$timeout_pid" 2>/dev/null || true; fi
tail --pid="$timeout_pid" --sleep-interval=.1 -n +1 -f -- "$stderr" >&2 &
log_pid=$!

while :; do
  before=$signals
  status=0
  wait "$timeout_pid" || status=$?
  # A trapped signal interrupts wait before timeout has necessarily exited.
  [[ "$signals" != "$before" ]] || break
done

killed=no
expired=no
if sent_signal KILL; then killed=yes; fi
if sent_signal TERM && { [[ -z "$cancelled" ]] || [[ "$deadline_preceded_cancel" == yes ]]; }; then expired=yes; fi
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
