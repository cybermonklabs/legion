#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
watch="$script_dir/disk_watch.py"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

if [ "$$" -ne 1 ]; then
  namespace=(setpriv --pdeathsig KILL unshare --user --map-root-user --mount --pid --fork --kill-child --mount-proc)
  if namespace_out=$("${namespace[@]}" true 2>&1); then
    "${namespace[@]}" "$BASH" "${BASH_SOURCE[0]}" "$@" &
    namespace_pid=$!
    trap 'kill -KILL "$namespace_pid" 2>/dev/null || true; wait "$namespace_pid" 2>/dev/null || true; exit 143' TERM
    trap 'kill -KILL "$namespace_pid" 2>/dev/null || true; wait "$namespace_pid" 2>/dev/null || true; exit 130' INT
    trap 'kill -KILL "$namespace_pid" 2>/dev/null || true; wait "$namespace_pid" 2>/dev/null || true; exit 129' HUP
    namespace_status=0
    wait "$namespace_pid" || namespace_status=$?
    exit "$namespace_status"
  elif [ "${GITHUB_ACTIONS:-}" = true ]; then
    check "the kernel granted this script a PID namespace, which the job's step before this one allows: ${namespace_out%%$'\n'*}" false
    summary "disk_watch.py"
  else
    echo "  NOTE: no PID namespace for this script (${namespace_out%%$'\n'*}), so a sampler it starts can outlive a SIGKILL of it"
  fi
fi

work=$(mktemp -d)
pid=""
cleanup() {
  if [ -n "$pid" ]; then
    kill -CONT "$pid" 2>/dev/null || true
    kill "$pid" 2>/dev/null || true
  fi
  rm -rf "$work"
}
trap cleanup EXIT

mkdir "$work/bin"
if ! python=$(python3 -I -c 'import sys; print(sys.executable)'); then
  echo "could not resolve the python3 interpreter" >&2
  exit 1
fi
if [[ "$python" != /* || ! -x "$python" ]]; then
  echo "python3 did not report an absolute executable path: $python" >&2
  exit 1
fi
ln -s "$python" "$work/bin/python3"

run_watch() {
  set +e
  out=$(env -i PATH="$work/bin" HOME="$work" TMPDIR="$work" "$watch" "$@" 2>&1)
  status=$?
  set -e
}

field() {
  python3 -c '
import json, sys
print(json.load(open(sys.argv[1])).get(sys.argv[2], ""))
' "$1" "$2"
}

alive() { kill -0 "$1" 2>/dev/null && echo true || echo false; }

state_of() {
  local stat=""
  read -r stat <"/proc/$1/stat" 2>/dev/null || true
  stat=${stat##*) }
  echo "${stat%% *}"
}

line_of() { grep -n -m1 -- "$2" <<<"$1" | cut -d: -f1 || true; }

stamps() {
  python3 -c '
import calendar, sys, time
for line in open(sys.argv[1]):
    said = line.split()
    if len(said) > 1:
        print(calendar.timegm(time.strptime(said[1], "%Y-%m-%dT%H:%M:%SZ")))
' "$1"
}

when_shape='[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]Z'
tick_shape="^machine: $when_shape free \([0-9][0-9]*\|unknown\) kB, available memory \([0-9][0-9]*\|unknown\) kB, load \([0-9][0-9]*\.[0-9][0-9]*\|unknown\)$"

watched="$work/watched"
mkdir "$watched"
state="$work/state.json"

echo "case: the bare PATH's python3 is an interpreter"
bare_status=0
bare=$(env -i PATH="$work/bin" HOME="$work" TMPDIR="$work" python3 -c 'print("ran")' 2>&1) || bare_status=$?
check "exits 0 under the bare PATH and HOME" "$(is "$bare_status" 0)"
check "runs under the bare PATH and HOME" "$(is "$bare" ran)"
if [ "$bare_status" -ne 0 ] || [ "$bare" != ran ]; then
  printf '%s\n' "$bare" >&2
  summary "disk_watch.py"
fi

echo "case: start writes the state file, with no go and no docker on PATH"
run_watch start --path "$watched" --state "$state"
check "exits 0" "$(is "$status" 0)"
check "names the file system it watches" "$(contains "$out" "^disk: $watched on .*total [0-9][0-9]* kB, free [0-9][0-9]* kB$")"
check "names the missing go rather than failing" "$(contains "$out" '^disk: no go on PATH, so `go env GOCACHE` names no directory$')"
check "names the missing docker rather than failing" "$(contains "$out" '^disk: no docker on PATH, so `docker info')"
check "says what it is watching and from how much" "$(contains "$out" "^disk: watching $watched, free [0-9][0-9]* kB, sampler pid [0-9][0-9]*$")"
check "leaves a state file" "$([ -f "$state" ] && echo true || echo false)"
before=$(field "$state" before_kb)
check "the state carries the before number" "$(contains "$before" '^[0-9][0-9]*$')"
pid=$(field "$state" sampler_pid)
check "the state carries a sampler pid" "$(contains "$pid" '^[0-9][0-9]*$')"
check "the state carries the watched path" "$(is "$(field "$state" path)" "$watched")"

echo "case: the series begins in the second start ran in, not a second later"
after_start=$(date -u +%Y-%m-%dT%H:%M:%SZ)
series_file="$state.series"
for _ in $(seq 30); do
  [ -s "$series_file" ] && break
  sleep 0.1
done
check "the sampler wrote a tick without waiting a second" \
  "$([ -s "$series_file" ] && echo true || echo false)"
first_tick=$(head -1 "$series_file")
check "that tick is a reading of the machine" "$(contains "$first_tick" "$tick_shape")"
check "it was read no later than the second start returned in" \
  "$([ "$(cut -d' ' -f2 <<<"$first_tick")" \< "$after_start" ] ||
    [ "$(cut -d' ' -f2 <<<"$first_tick")" = "$after_start" ] && echo true || echo false)"
check "start seeded all three worst readings itself, each with its time" \
  "$([ -n "$(field "$state" least_kb_at)" ] && [ -n "$(field "$state" least_memory_kb_at)" ] &&
     [ -n "$(field "$state" greatest_load_at)" ] && echo true || echo false)"

echo "case: the detached sampler outlives the process that started it"
check "the sampler is alive after start returned" "$(alive "$pid")"

echo "case: the least value falls when the watched file system fills"
private="$work/private"
private_state="$work/private.json"
private_ready="$work/private.status"
private_log="$work/private.log"
mkdir "$private"
ended() {
  local stat=""
  read -r stat 2>/dev/null <"/proc/$1/stat" || return 0
  stat=${stat##*) }
  [ "${stat%% *}" = Z ]
}
if private_out=$(unshare --user --map-root-user --mount --pid --fork --mount-proc sh -c 'mount -t tmpfs -o size=1m tmpfs "$1"' sh "$private" 2>&1); then
  exec {private_hold}> >(exec unshare --user --map-root-user --mount --pid --fork --mount-proc sh -c '
    exec >"$7" 2>&1 3<&0
    cat <&3 >/dev/null &
    reader=$!
    gone() { st=""; read -r st 2>/dev/null <"/proc/$1/stat" || return 0; st=${st##*) }; [ "${st%% *}" = Z ]; }
    mount -t tmpfs -o size=128m tmpfs "$1" || { echo 90 >"$6"; exit; }
    env -i PATH="$2" HOME="$3" TMPDIR="$3" "$4" start --path "$1" --state "$5" || { echo 91 >"$6"; exit; }
    sp=$(sed -n "s/.*\"sampler_pid\": *\([0-9][0-9]*\).*/\1/p" "$5")
    until [ -s "$5.series" ]; do
      if [ -z "$sp" ] || gone "$sp"; then echo "the sampler (pid ${sp:-unknown}) left before its first sample"; echo 93 >"$6"; exit; fi
      if gone "$reader"; then echo "the pipe closed before the sampler'"'"'s first sample"; echo 94 >"$6"; exit; fi
      sleep 0.05
    done
    dd if=/dev/zero of="$1/filler" bs=1M count=64 status=none || { echo 92 >"$6"; exit; }
    echo 0 >"$6"
    wait "$reader"
  ' sh "$private" "$work/bin" "$work" "$watch" "$private_state" "$private_ready" "$private_log")
  private_ns=$!
  private_guard=""
  deadline=$((SECONDS + 300))
  while [ "$SECONDS" -lt "$deadline" ]; do
    [ -s "$private_ready" ] && break
    ended "$private_ns" && break
    sleep 0.2
  done
  [ -s "$private_ready" ] || ended "$private_ns" || private_guard=", none within the 300 s hang guard"
  private_status=$(tr -d '\n' 2>/dev/null <"$private_ready" || true)
  check "start watched a tmpfs only this case writes, and the case wrote 64 MiB on it" \
    "$(is "$private_status" 0)"
  if [ "$private_status" = 0 ]; then
    private_before=$(field "$private_state" before_kb)
    private_lines=$(grep -c '' "$private_state.series" || true)
    fell=0
    deadline=$((SECONDS + 300))
    while [ "$SECONDS" -lt "$deadline" ]; do
      grown=$(($(grep -c '' "$private_state.series" || true) - private_lines))
      fell=$((private_before - $(field "$private_state" least_kb)))
      if [ "$fell" -ge 65536 ] || [ "$grown" -ge 3 ]; then break; fi
      sleep 0.2
    done
    check "least_kb fell by at least the 64 MiB written, 65536 kB below before_kb" \
      "$([ "$fell" -ge 65536 ] && echo true || echo false)"
    check "before_kb is unchanged" "$(is "$(field "$private_state" before_kb)" "$private_before")"
    check "the sampler runs in the namespaces, seen by its command line" \
      "$([ -n "$(pgrep -f -- "disk_watch.py sample --path $private " || true)" ] && echo true || echo false)"
  else
    printf '    setup status %s%s (90: mount, 91: start, 92: dd, 93: the sampler left before its first sample, 94: the pipe closed before it, none: the namespace ended without a status); its output:\n' \
      "${private_status:-none}" "$private_guard" >&2
    sed 's/^/    /' "$private_log" >&2 || true
  fi
  exec {private_hold}>&-
  deadline=$((SECONDS + 300))
  while [ "$SECONDS" -lt "$deadline" ]; do
    ended "$private_ns" && break
    sleep 0.2
  done
  check "closing the pipe ended the namespaces, and the sampler in them" \
    "$(ended "$private_ns" && is "$(pgrep -f -- "disk_watch.py sample --path $private " || true)" "" || echo false)"
elif [ "${GITHUB_ACTIONS:-}" = true ]; then
  check "the kernel granted an unprivileged tmpfs mount, which the job's step before this one allows: ${private_out%%$'\n'*}" false
else
  echo "  SKIP: the falling-least case (no file system only it writes: the kernel refused an unprivileged tmpfs mount: ${private_out%%$'\n'*})"
fi

echo "case: the sampler writes the machine to a series file beside the state"
series="$state.series"
check "the sampler left a series file" "$([ -f "$series" ] && echo true || echo false)"
cp "$series" "$work/series.snapshot"
ticks=$(grep -c '' "$work/series.snapshot" || true)
shaped=$(grep -c -- "$tick_shape" "$work/series.snapshot" || true)
check "it has ticks in it" "$([ "$ticks" -ge 1 ] && echo true || echo false)"
check "every line of it is a tick of the machine" "$(is "$shaped" "$ticks")"

echo "case: the state carries the least memory and the greatest load, each with its time"
check "the least free disk has the time it was read beside it" \
  "$(contains "$(field "$state" least_kb_at)" "^$when_shape$")"
check "the state carries a least available memory in kB" \
  "$(contains "$(field "$state" least_memory_kb)" '^[0-9][0-9]*$')"
check "that memory has the time it was read beside it" \
  "$(contains "$(field "$state" least_memory_kb_at)" "^$when_shape$")"
check "the state carries a greatest one-minute load" \
  "$(contains "$(field "$state" greatest_load)" '^[0-9][0-9]*\.[0-9][0-9]*$')"
check "that load has the time it was read beside it" \
  "$(contains "$(field "$state" greatest_load_at)" "^$when_shape$")"

echo "case: report stops the sampler"
run_watch report --state "$state"
check "exits 0" "$(is "$status" 0)"
check "prints the four numbers" "$(contains "$out" '^disk: before [0-9][0-9]* kB, least [0-9][0-9]* kB, used [0-9][0-9]* kB, margin \(ok\|short\)$')"
check "the sampler is gone" "$(is "$(alive "$pid")" false)"
pid=""

echo "case: report prints the series, then the three worst readings, then the disk line"
run_watch report --state "$state"
check "exits 0" "$(is "$status" 0)"
check "prints the ticks of the series" "$(contains "$out" "$tick_shape")"
check "names the least free disk and when it was read" \
  "$(contains "$out" "^machine: least free disk [0-9][0-9]* kB at $when_shape$")"
check "names the least available memory and when it was read" \
  "$(contains "$out" "^machine: least available memory [0-9][0-9]* kB at $when_shape$")"
check "names the greatest one-minute load and when it was read" \
  "$(contains "$out" "^machine: greatest one-minute load [0-9][0-9]*\.[0-9][0-9]* at $when_shape$")"
first_tick=$(line_of "$out" "$tick_shape")
worst_disk=$(line_of "$out" '^machine: least free disk ')
worst_memory=$(line_of "$out" '^machine: least available memory ')
worst_load=$(line_of "$out" '^machine: greatest one-minute load ')
disk_line=$(line_of "$out" '^disk: before ')
check "the series comes before the worst readings" \
  "$([ "$first_tick" -lt "$worst_disk" ] && echo true || echo false)"
check "the three worst readings come in that order" \
  "$([ "$worst_disk" -lt "$worst_memory" ] && [ "$worst_memory" -lt "$worst_load" ] && echo true || echo false)"
check "the disk line comes after all of them" \
  "$([ "$worst_load" -lt "$disk_line" ] && echo true || echo false)"
check "the disk line is the one it has always printed" \
  "$(contains "$out" '^disk: before [0-9][0-9]* kB, least [0-9][0-9]* kB, used [0-9][0-9]* kB, margin \(ok\|short\)$')"

echo "case: the seconds a stopped sampler did not run in stay missing from the series"
stall_state="$work/stall.json"
run_watch start --path "$watched" --state "$stall_state"
check "start left a sampler to stop" "$(is "$status" 0)"
pid=$(field "$stall_state" sampler_pid)
sleep 3
for _ in $(seq 120); do
  [ "$(tail -n 1 "$stall_state.series" | cut -d' ' -f2)" = "$(date -u +%Y-%m-%dT%H:%M:%SZ)" ] && break
  sleep 0.025
done
kill -STOP "$pid"
for _ in $(seq 50); do
  [ "$(state_of "$pid")" = T ] && break
  sleep 0.1
done
check "the kernel has the sampler off the CPU" "$(is "$(state_of "$pid")" T)"
stopped_in=$(date -u +%s)
last_before_stall=$(stamps "$stall_state.series" | tail -1)
if [ "$last_before_stall" != "$stopped_in" ]; then
  echo "  UNKNOWN: the stop was seen in second $stopped_in, which the sampler had not written (its" \
    "last line names $last_before_stall), so this run cannot catch a pending second carried out of the stall"
fi
sleep 4
resumed_at=$(date -u +%s)
kill -CONT "$pid"
sleep 3
run_watch report --state "$stall_state"
check "report stopped it and exited 0" "$(is "$status" 0)"
pid=""
seconds=$(stamps "$stall_state.series")
ticks=$(grep -c '^[0-9]' <<<"$seconds")
after=$(awk -v resumed="$resumed_at" '$1 >= resumed' <<<"$seconds" | grep -c '^[0-9]' || true)
out_of_order=$(awk 'NR > 1 && $1 <= last { n += 1 } { last = $1 } END { print n + 0 }' <<<"$seconds")
inside_stall=$(awk -v from="$((stopped_in + 1))" -v to="$((resumed_at - 1))" \
  '$1 >= from && $1 <= to { n += 1 } END { print n + 0 }' <<<"$seconds")
check "the sampler ticked either side of the stop" \
  "$([ "$ticks" -ge 4 ] && [ "$after" -ge 1 ] && echo true || echo false)"
check "the stamps follow the real clock: no second is written twice or out of order" \
  "$(is "$out_of_order" 0)"
check "the stall left whole seconds that no line may name" \
  "$([ "$((resumed_at - 1))" -ge "$((stopped_in + 1))" ] && echo true || echo false)"
check "no line names a second the sampler was off the CPU for the whole of" \
  "$(is "$inside_stall" 0)"
if [ "$inside_stall" != 0 ]; then
  echo "    the seconds from $((stopped_in + 1)) to $((resumed_at - 1)) are the window; the series:" >&2
  sed 's/^/    /' "$stall_state.series" >&2
fi

echo "case: report prints the four numbers and exits 0 for a margin that is ok"
ok_state="$work/ok.json"
printf '{"path": "%s", "before_kb": 1000, "least_kb": 600, "sampler_pid": null}\n' "$watched" > "$ok_state"
run_watch report --state "$ok_state"
check "exits 0" "$(is "$status" 0)"
check "prints before, least, used and an ok margin" \
  "$(contains "$out" '^disk: before 1000 kB, least 600 kB, used 400 kB, margin ok$')"

echo "case: report exits 0 for a short margin too"
short_state="$work/short.json"
printf '{"path": "%s", "before_kb": 1000, "least_kb": 300, "sampler_pid": null}\n' "$watched" > "$short_state"
run_watch report --state "$short_state"
check "exits 0" "$(is "$status" 0)"
check "prints the shortfall as a short margin" \
  "$(contains "$out" '^disk: before 1000 kB, least 300 kB, used 700 kB, margin short$')"

echo "case: report names the readings no tick ever made and exits 0"
bare_state="$work/bare.json"
printf '{"path": "%s", "before_kb": 1000, "least_kb": 600, "least_kb_at": "2026-01-01T00:00:00Z", "sampler_pid": null}\n' \
  "$watched" > "$bare_state"
run_watch report --state "$bare_state"
check "exits 0" "$(is "$status" 0)"
check "names the disk reading the state does carry" \
  "$(contains "$out" '^machine: least free disk 600 kB at 2026-01-01T00:00:00Z$')"
check "says no available memory was read" \
  "$(contains "$out" '^machine: no available memory was read$')"
check "says no one-minute load was read" \
  "$(contains "$out" '^machine: no one-minute load was read$')"
check "prints the disk line all the same" \
  "$(contains "$out" '^disk: before 1000 kB, least 600 kB, used 400 kB, margin ok$')"

echo "case: report with no series file beside the state says so and exits 0"
no_series_state="$work/no-series.json"
printf '{"path": "%s", "before_kb": 1000, "least_kb": 300, "sampler_pid": null}\n' "$watched" > "$no_series_state"
run_watch report --state "$no_series_state"
check "exits 0" "$(is "$status" 0)"
check "says there were no ticks to print" \
  "$(contains "$out" "^machine: no series file to read at $no_series_state.series, no ticks were written$")"
check "prints the disk line all the same" \
  "$(contains "$out" '^disk: before 1000 kB, least 300 kB, used 700 kB, margin short$')"

echo "case: report on a missing state file exits 0 and says so"
run_watch report --state "$work/never-written.json"
check "exits 0" "$(is "$status" 0)"
check "says there was no state file to read" \
  "$(contains "$out" "^disk: no state file to read at $work/never-written.json, nothing measured$")"

summary "disk_watch.py"
