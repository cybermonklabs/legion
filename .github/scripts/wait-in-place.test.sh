#!/usr/bin/env bash
# Browser-mode cases retained from the wait-in-place harness, using its real HTTP stand-in and
# deterministic clock. No replacement classifier or tool-fallback workflow participates.
# Run named groups separately for a bounded local check:
#   wait-in-place.test.sh selftest|artifacts|failures|timing|cleanup|all
# With no argument, every group runs. CI runs this harness in test / test's native pool.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
wait_script=$script_dir/wait-in-place.sh
stand_in=$script_dir/wait-in-place-stand-in.py
fixtures=$script_dir/testdata/wait-in-place
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

for tool in gh curl jq python3 setsid pkill timeout date sleep; do
  if ! command -v "$tool" > /dev/null; then
    echo "wait-in-place.test.sh needs $tool on PATH" >&2
    exit 1
  fi
done
real_gh=$(command -v gh)
real_curl=$(command -v curl)
real_timeout=$(command -v timeout)
real_date=$(command -v date)
real_bash=$(command -v bash)
real_sleep=$(command -v sleep)
base_path=$PATH

# Second 0 of the fake clock: the wait's entry in every case, 2026-12-05T10:00:00Z, which the
# fixtures moved onto the fake clock count from (testdata/wait-in-place/README.md).
ENTRY=1796464800

# The jobs and artifacts the rows read, from the fixtures.
RUN_BROWSER=47131170834
ID_BIN=144345983672
ID_DASH=144345983966
ID_SHARD=144351028927
ART_BIN=15739200974
ART_DASH=15738791194

# ---------------------------------------------------------------------------------------------
# The work directory, the clock's commands, the launcher and the HTTP stand-in.

work=$(mktemp -d)
stand_in_pids=()
cleanup() {
  local pid
  for pid in "${stand_in_pids[@]}"; do
    kill "$pid" 2> /dev/null || true
  done
  rm -rf "$work"
}
trap cleanup EXIT

make_commands() {
  mkdir -p "$work/bin" "$work/bin-fake" "$work/bin-real" "$work/cases" "$work/home" "$work/gh-config"
  ln -sf "$real_bash" "$work/bin/Runner.Worker"

  # date: the clock's time for a read of the time; any other use (-d, -r, -f, -s) is the real
  # date's. The now file is `<fake epoch> <real epoch> <rate>` (wait-in-place-stand-in.py).
  {
    printf '#!/usr/bin/env bash\nreal_date=%q\n' "$real_date"
    cat << 'SH'
for arg; do
  case $arg in -d* | --date* | -r* | --reference* | -f* | --file* | -s* | --set*) exec "$real_date" "$@" ;; esac
done
read -r base rbase rate < "$WAIT_TEST_CLOCK/now"
now=$base
if [ "$rate" = 1 ]; then
  now=$(awk -v b="$base" -v r="$rbase" -v n="$("$real_date" +%s.%N)" 'BEGIN { printf "%.6f", b + n - r }')
fi
if [ "$#" -eq 1 ] && [ "$1" = +%s ]; then
  printf '%s\n' "${now%%.*}"
  exit 0
fi
exec "$real_date" -d "@$now" "$@"
SH
  } > "$work/bin-fake/date"

  # sleep: one timer of the clock's, the arguments summed as GNU sleep sums them.
  cat > "$work/bin-fake/sleep" << 'SH'
#!/usr/bin/env bash
exec 3<> "/dev/tcp/127.0.0.1/$(< "$WAIT_TEST_CLOCK/clock-port")" || exit 125
printf 'SLEEP %s\n' "$*" >&3
IFS= read -r reply <&3 || exit 125
case $reply in OK*) ;; *) echo "sleep: ${reply#ERR }" >&2; exit 1 ;; esac
IFS= read -r _ <&3 || exit 125
SH

  # timeout: GNU's options; the duration counted on the clock (see the header, rule 3).
  {
    printf '#!/usr/bin/env bash\nreal_timeout=%q\n' "$real_timeout"
    cat << 'SH'
self=$0

# inner <foreground> <kill-after> <signal> <preserve> <verbose> <duration> <command>...: runs the
# command, as a child in this process's group, until it ends or the clock fires the cap.
inner() {
  local fg=$1 kill_after=$2 sig=$3 preserve=$4 verbose=$5 duration=$6
  shift 6
  exec 3<> "/dev/tcp/127.0.0.1/$(< "$WAIT_TEST_CLOCK/clock-port")" || exit 125
  printf 'CAP %s\n' "$duration" >&3
  local reply
  IFS= read -r reply <&3 || exit 125
  case $reply in OK*) ;; *) echo "timeout: invalid time interval '$duration'" >&2; exit 125 ;; esac
  local in child status handled=0 timed_out=0 killed=0 watcher
  exec {in}<&0
  "$@" <&"$in" 3>&- {in}<&- &
  child=$!
  exec {in}<&-
  fired=0
  trap 'fired=$((fired + 1))' USR1
  if [ "$fg" = 1 ]; then
    trap 'kill -TERM "$child" 2> /dev/null' TERM
    trap 'kill -INT "$child" 2> /dev/null' INT
    trap 'kill -HUP "$child" 2> /dev/null' HUP
  fi
  watch() {
    (
      while IFS= read -r line <&3; do
        case $line in FIRED*) kill -USR1 "$$" 2> /dev/null || exit 0 ;; esac
      done
    ) &
    watcher=$!
  }
  # The clock holds its time from a FIRED until this connection acknowledges it, so each fired
  # timer ends in the KILLAFTER registration, in DONE or in this process's exit. The watcher is
  # reaped first, so the reply to DONE reaches this shell and not a dying watcher.
  stop_watch() {
    kill -KILL "$watcher" 2> /dev/null
    # wait reaps the watcher, or gives its status where bash already reaped it; a pid test could
    # meet another process that took the number.
    wait "$watcher" 2> /dev/null || :
  }
  acknowledge() {
    printf 'DONE\n' >&3
    # The reply must be read: an unread byte in this socket holds the clock (the stand-in's
    # in-flight hold). A signal this shell traps (TERM under --foreground) cuts read short with a
    # status above 128, so read again; EOF ends it.
    local read_status
    while :; do
      read_status=0
      IFS= read -r _ <&3 || read_status=$?
      [ "$read_status" -gt 128 ] || break
    done
  }
  watch
  while :; do
    status=0
    wait "$child" || status=$?
    if [ "$fired" -gt "$handled" ]; then
      handled=$((handled + 1))
      stop_watch
      if [ "$handled" = 1 ]; then
        timed_out=1
        [ -z "$verbose" ] || echo "timeout: sending signal $sig to command '$1'" >&2
        if [ "$fg" = 1 ]; then
          kill -s "$sig" "$child" 2> /dev/null
        else
          trap '' "$sig"
          kill -s "$sig" "$child" 2> /dev/null
          kill -s "$sig" 0 2> /dev/null
        fi
        if [ -n "$kill_after" ]; then
          printf 'KILLAFTER %s\n' "$kill_after" >&3
          watch
        else
          acknowledge
        fi
      else
        [ -z "$verbose" ] || echo "timeout: sending signal KILL to command '$1'" >&2
        if [ "$fg" = 1 ]; then
          kill -KILL "$child" 2> /dev/null
          killed=1
          acknowledge
        else
          kill -KILL 0
        fi
      fi
      continue
    fi
    if [ "$status" -ne 127 ] && kill -0 "$child" 2> /dev/null; then
      continue
    fi
    break
  done
  kill -KILL "$watcher" 2> /dev/null
  # GNU's timeout under --foreground exits 137 once its kill-after killed the command (coreutils
  # 9.7, measured), and 124 for a command its first signal ended.
  if [ "$killed" = 1 ]; then
    exit 137
  fi
  if [ "$timed_out" = 1 ] && [ -z "$preserve" ]; then
    exit 124
  fi
  exit "$status"
}

if [ "${1:-}" = --wait-in-place-inner ]; then
  shift
  inner "$@"
fi
fg='' kill_after='' sig=TERM preserve='' verbose=''
while [ "$#" -gt 0 ]; do
  case $1 in
    -f | --foreground) fg=1 ;;
    -p | --preserve-status) preserve=1 ;;
    -v | --verbose) verbose=1 ;;
    -k | --kill-after) kill_after=$2; shift ;;
    -k*) kill_after=${1#-k} ;;
    --kill-after=*) kill_after=${1#*=} ;;
    -s | --signal) sig=$2; shift ;;
    -s*) sig=${1#-s} ;;
    --signal=*) sig=${1#*=} ;;
    --) shift; break ;;
    -*) echo "timeout: unrecognized option '$1'" >&2; exit 125 ;;
    *) break ;;
  esac
  shift
done
if [ "$#" -lt 2 ]; then
  echo "timeout: missing operand" >&2
  exit 125
fi
duration=$1
shift
sig=${sig#SIG}
if [ -n "$fg" ]; then
  exec "$self" --wait-in-place-inner 1 "$kill_after" "$sig" "$preserve" "$verbose" "$duration" "$@"
fi
# The real timeout, with a duration that never expires, makes the process group and passes on a
# signal sent to it as GNU's does; the cap is the inner one's, on the fake clock.
exec "$real_timeout" ${kill_after:+--kill-after="$kill_after"} 0 \
  "$self" --wait-in-place-inner 0 "$kill_after" "$sig" "$preserve" "$verbose" "$duration" "$@"
SH
  } > "$work/bin-fake/timeout"

  # bin-real, used by the held-request self-test and cleanup case: the clock's date and sleep,
  # the real timeout, and wrappers that log each curl/gh pid and arguments before exec.
  cp "$work/bin-fake/date" "$work/bin-fake/sleep" "$work/bin-real/"
  {
    # Expand these in the generated wrapper, not while writing it.
    # shellcheck disable=SC2016
    printf '#!/usr/bin/env bash\nprintf "%%s curl %%s\\n" "$$" "$*" >> "$WAIT_TEST_PIDS"\n'
    printf 'exec %q "$@"\n' "$real_curl"
  } > "$work/bin-real/curl"
  # shellcheck disable=SC2016
  printf '#!/usr/bin/env bash\nprintf "%%s gh %%s\\n" "$$" "$*" >> "$WAIT_TEST_PIDS"\nexec %q "$@"\n' \
    "$real_gh" > "$work/bin-real/gh"

  # The step parent snapshots request states/descriptors in-process as soon as wait returns.
  cat > "$work/launcher" << 'SH'
#!/usr/bin/env bash
exec python3 "$WAIT_TEST_STAND_IN" --launch "$@"
SH


  chmod +x "$work/bin-fake/"* "$work/bin-real/"* "$work/launcher"
}

# ---------------------------------------------------------------------------------------------
# new_case sets up the scenario; run_case drives the real wait and captures its return.


new_case() { # new_case <name>
  c_name=$1
  case_dir=$(mktemp -d "$work/cases/case.XXXXXX")
  mkdir -p "$case_dir/tmp" "$case_dir/runner-temp"
  : > "$case_dir/scenario"
  : > "$case_dir/requests"
  c_event=pull_request c_ref=refs/pull/1/merge c_minutes=35 c_job_minutes=75
  c_args=() c_caller=dispatch-browser c_consumer=''
  c_wait=$wait_script c_env=() c_bin=$work/bin-fake c_path_prefix=''
  c_run=1 c_cwd=$repo_root
  c_real_limit=900
  scen "entry $ENTRY" "repo cybermonklabs/legion"
}

scen() { printf '%s\n' "$@" >> "$case_dir/scenario"; }

pr() { c_event=pull_request c_ref=refs/pull/1/merge; }
mg() { c_event=merge_group c_ref=refs/heads/gh-readonly-queue/main/pr-1; }

start_stand_in() {
  python3 "$stand_in" "$case_dir" 2> "$case_dir/stand-in.err" &
  stand_in_pid=$!
  stand_in_pids+=("$stand_in_pid")
  local _
  for _ in $(seq 200); do
    if [ -s "$case_dir/http-port" ] && [ -s "$case_dir/clock-port" ]; then
      return 0
    fi
    kill -0 "$stand_in_pid" 2> /dev/null || break
    sleep 0.05
  done
  echo "the stand-in GitHub of '$c_name' wrote no port:" >&2
  cat "$case_dir/stand-in.err" >&2
  return 1
}

run_case() {
  st=none xt=none
  if ! start_stand_in; then
    expect "the stand-in GitHub started" false
    return 0
  fi
  local port
  port=$(< "$case_dir/http-port")
  local -a env=(
    HOME="$work/home" LANG=C.UTF-8 PATH="${c_path_prefix:+$c_path_prefix:}$c_bin:$base_path"
    TMPDIR="$case_dir/tmp" RUNNER_TEMP="$case_dir/runner-temp" GITHUB_ACTIONS=true
    GITHUB_REPOSITORY=cybermonklabs/legion GITHUB_RUN_ID="$c_run" GITHUB_RUN_ATTEMPT=1
    GITHUB_SERVER_URL=http://github.localhost GITHUB_API_URL=http://api.github.localhost
    GITHUB_EVENT_NAME="$c_event" GITHUB_REF="$c_ref" GITHUB_OUTPUT="$case_dir/output"
    GITHUB_STEP_SUMMARY="$case_dir/step-summary" GITHUB_ENV="$case_dir/github-env"
    GITHUB_PATH="$case_dir/github-path" GITHUB_STATE="$case_dir/github-state"
    GH_TOKEN=test-token GH_HOST=github.localhost GH_CONFIG_DIR="$work/gh-config"
    GH_NO_UPDATE_NOTIFIER=1 GH_PROMPT_DISABLED=1 GH_TELEMETRY=false DO_NOT_TRACK=1 NO_COLOR=1
    HTTP_PROXY="http://127.0.0.1:$port" http_proxy="http://127.0.0.1:$port" NO_PROXY= no_proxy=
    STEP_TIMEOUT_MINUTES="$c_minutes" JOB_TIMEOUT_MINUTES="$c_job_minutes" WAIT_CHECK_RUN_ID="$c_consumer"
    WAIT_TEST_CLOCK="$case_dir" WAIT_TEST_CASE="$case_dir"
    WAIT_TEST_STAND_IN="$stand_in" PYTHONDONTWRITEBYTECODE=1
  )
  env+=("${c_env[@]}")
  : > "$case_dir/output"
  local started=$SECONDS
  (cd "$c_cwd" && "$real_timeout" -k 5 "$c_real_limit" env -i "${env[@]}" setsid --wait "$work/bin/Runner.Worker" \
    -c '"$@"; exit $?' worker "$work/launcher" "$case_dir" "$c_wait" "${c_args[@]}") || true
  c_real_seconds=$((SECONDS - started))
  if [ -s "$case_dir/sid" ]; then
    pkill -KILL -s "$(< "$case_dir/sid")" 2> /dev/null || true
  fi
  kill "$stand_in_pid" 2> /dev/null || true
  wait "$stand_in_pid" 2> /dev/null || true
  unset 'stand_in_pids[-1]'
  [ ! -s "$case_dir/status" ] || st=$(< "$case_dir/status")
  [ ! -s "$case_dir/exit-at" ] || xt=$(rel "$(< "$case_dir/exit-at")")
  cat "$case_dir/stdout" "$case_dir/stderr" > "$case_dir/all" 2> /dev/null || true
  errors=$(grep '^::error' "$case_dir/all" || true)
  jq -s 'group_by(.seq) | map(reduce .[] as $e ({}; if $e.event == "start" then . + ($e | del(.event))
           elif $e.event == "end" then . + {status: $e.status, end: $e.t, etag: $e.etag}
           elif $e.event == "closed" then . + {closed: $e.t} else . end)) | sort_by(.seq)' \
    "$case_dir/requests" > "$case_dir/reqs.json" 2> /dev/null || rm -f "$case_dir/reqs.json"
  if [ "$st" = none ]; then
    echo "  ($c_name: the launcher recorded no exit status; stand-in: $(tail -n 3 "$case_dir/stand-in.err" 2> /dev/null))"
  fi
}

# ---------------------------------------------------------------------------------------------
# What a case reads.

is_le() { awk -v a="$1" -v b="$2" 'BEGIN { exit !(a != "none" && a + 0 <= b + 0.0005) }'; }
is_eq() { awk -v a="$1" -v b="$2" 'BEGIN { d = a - b; if (d < 0) d = -d; exit !(a != "none" && d < 0.0005) }'; }
tf() { if "$@" > /dev/null; then echo true; else echo false; fi; }

# rq <jq filter>: the filter over the case's requests, one record each, by its start's order
# (`error` when the filter fails, which no expected value is).
rq() { jq -c "$1" "$case_dir/reqs.json" 2> /dev/null || echo error; }
# job_reads <job id>: the requests for that job's record.
job_reads() { rq "[.[] | select(.route == \"job\" and .job == $1)]"; }
# outv <key>: what the wait last wrote for <key> to GITHUB_OUTPUT (key=value or key<<delimiter).
outv() {
  awk -v want="$1" '
    inh { if ($0 == delim) { inh = 0; if (k == want) { found = 1; val = acc } } else { acc = (n++ ? acc "\n" : "") $0 } next }
    { p = index($0, "<<"); e = index($0, "=")
      if (p > 0 && (e == 0 || p < e)) { k = substr($0, 1, p - 1); delim = substr($0, p + 2); inh = 1; acc = ""; n = 0; next }
      if (e > 0) { k = substr($0, 1, e - 1); if (k == want) { found = 1; val = substr($0, e + 1) } } }
    END { if (found) { print val; exit 0 } exit 1 }' "$case_dir/output"
}
has_out() { outv "$1" > /dev/null; }
sleeps() { # sleeps: how many sleeps the case's processes asked the clock for
  if [ -s "$case_dir/clock-log" ]; then
    jq -s '[.[] | select(.event == "set" and (.what | startswith("sleep")))] | length' "$case_dir/clock-log"
  else
    echo 0
  fi
}
survivors() { grep -c . "$case_dir/survivors" 2> /dev/null || true; }

expect() { check "$c_name: $1" "$2"; }
expect_status() { expect "exits $1 (got $st)" "$(is "$st" "$1")"; }
expect_exit_by() { expect "returns by fake second +$1 (returned at +$xt)" "$(tf is_le "$xt" "$1")"; }
expect_exit_at() { expect "returns at fake second +$1 (returned at +$xt)" "$(tf is_eq "$xt" "$1")"; }
expect_output() { expect "writes $1=$2 (wrote '$(outv "$1" || echo '<none>')')" "$(is "$(outv "$1" || echo '<none>')" "$2")"; }
expect_no_output() { expect "writes no $1" "$(tf not has_out "$1")"; }
not() { ! "$@"; }
expect_no_errors() { expect "prints no ::error:: line (printed: ${errors:-none})" "$(is "$errors" '')"; }
expect_no_survivors() { expect "leaves no process of its session alive when it returns ($(tr '\n' ';' < "$case_dir/survivors"))" "$(is "$(survivors)" 0)"; }

# expect_failure <producer job name> [<regex the same ::error:: line matches>]: failed naming the
# producer, with no marker and no upstream.
expect_failure() {
  local named
  named=$(grep -F -- "$1" <<< "$errors" | grep -E -- "${2:-.}" || true)
  expect_status 1
  expect "an ::error:: line names $1${2:+ and matches /$2/} (printed: ${errors:-none})" "$(tf test -n "$named")"
  expect "writes no upstream" "$(tf not has_out upstream)"
  expect "prints no marker" "$(tf not grep -q 'cancelled from outside' <<< "$errors")"
}
expect_reads() { # expect_reads <job id> <jq filter over its reads> <expected> <what>
  local got
  got=$(job_reads "$1" | jq -c "$2" 2> /dev/null || echo error)
  expect "$4 (got $got)" "$(is "$got" "$3")"
}
# The conditional reads of a job each carry the ETag gh_read_conditional keeps for it: the one its
# last 200 before it carried, or the one a 304 after that 200 carried (gh-read.sh keeps a 304's
# ETag, GitHub's strong form of the same hash).
# These are jq variables, not shell variables.
# shellcheck disable=SC2016
inm_chain='. as $r | [range(1; length) as $i | ($r[:$i] | map(select(.status == 200 or .status == 304)) | last | .etag) as $want | $r[$i].inm == $want and $want != null] | all'

# ---------------------------------------------------------------------------------------------
# The runs the rows build on.

# Each of the six consumers needs both builds, including the native ask-card job.
browser_run() {
  local consumer=$1 caller=${2:-dispatch-browser}
  c_caller=$caller c_run=$RUN_BROWSER c_consumer=$ID_SHARD
  scen "run $RUN_BROWSER"
  scen "filler jobs-47131170834-browser.json exclude='^(dispatch-browser / (binaries|dashboard|shard \\(1\\)|multiprocess)|$caller)\$'"
  c_minutes=35 c_job_minutes=110
  scen "job consumer $ID_SHARD '$caller / $consumer' fixture=jobs-47131170834-browser.json@$ID_SHARD"
  c_args=(--caller "$caller" --producer binaries --artifact "$caller-binaries" --producer dashboard --artifact "$caller-dashboard")
  scen "set consumer -100000 status=in_progress conclusion=null started_at=-30 completed_at=null"
  scen "job binaries $ID_BIN '$caller / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN"
  scen "set binaries -100000 status=in_progress conclusion=null started_at=-40 completed_at=null"
  scen "job dashboard $ID_DASH '$caller / dashboard' fixture=jobs-47131170834-browser.json@$ID_DASH"
  scen "set dashboard -100000 status=in_progress conclusion=null started_at=-40 completed_at=null"
}
# ends <key> <T> <conclusion>: the job completes with that conclusion at T (`>T`: seen only by a
# request that starts after T).
ends() { scen "set $1 $2 status=completed conclusion=$3 completed_at=${2#>}"; }
# ready <key>: the producer succeeded at -50, its artifact created at -52.
ready() {
  local art=$ART_BIN
  [ "$1" = binaries ] || art=$ART_DASH
  scen "set $1 -100000 status=completed conclusion=success started_at=-110 completed_at=-50"
  scen "artifact $art $c_caller-$1 -52 fixture=artifacts-47131170834-browser.json"
}

# row <id> <function>: a row of the script group. Without wait-in-place.sh it fails, naming it.
row() {
  echo "row $1"
  if [ ! -f "$wait_script" ]; then
    check "$1: .github/scripts/wait-in-place.sh is missing, so no case of this row runs" false
    return 0
  fi
  "$2"
}

# ---------------------------------------------------------------------------------------------
# The self-test: the clock and the stand-in GitHub, with no wait. Each case runs a small script in
# the wait's place, in the case's session, with the case's PATH.

selftest_script() { # selftest_script <body>: writes the script the case runs in the wait's place
  printf '#!/usr/bin/env bash\nset -u\n%s\n' "$1" > "$case_dir/driver"
  chmod +x "$case_dir/driver"
  c_wait=$case_dir/driver
}
api() { printf 'repos/cybermonklabs/legion/actions/jobs/%s' "$1"; }
selftest_jobs() {
  scen "run $RUN_BROWSER"
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN"
  scen "job dashboard $ID_DASH 'dispatch-browser / dashboard' fixture=jobs-47131170834-browser.json@$ID_DASH"
}
line() { sed -n "${2}p" "$case_dir/$1"; }
rel() { awk -v t="$1" -v e="$ENTRY" 'BEGIN { printf "%.3f", t - e }'; }
# socket_queues_reported: whether this kernel's /proc/net/tcp shows the bytes a loopback socket has
# not read yet, which the clock's in-flight hold reads (Linux does; gVisor shows every queue 0).
socket_queues_reported() {
  python3 - << 'PY'
import socket
import sys
import time

listener = socket.socket()
listener.bind(("127.0.0.1", 0))
listener.listen(1)
port = "%04X" % listener.getsockname()[1]
client = socket.create_connection(("127.0.0.1", listener.getsockname()[1]))
server, _ = listener.accept()
server.sendall(b"unread\n")
deadline = time.time() + 0.5
while time.time() < deadline:
    try:
        with open("/proc/net/tcp") as handle:
            lines = handle.read().splitlines()[1:]
    except OSError:
        sys.exit(1)
    for line in lines:
        fields = line.split()
        if fields[2].endswith(":" + port) and int(fields[4].split(":")[1], 16) > 0:
            sys.exit(0)
    time.sleep(0.01)
sys.exit(1)
PY
}

selftest() {
  echo "self-test: the fake clock and the stand-in GitHub"

  new_case "self-test: a fake sleep"
  selftest_script 'date +%s.%N; sleep 10; date +%s.%N; sleep 0.25; date +%s.%N'
  run_case
  expect "the script ran (status $st)" "$(is "$st" 0)"
  expect "sleep 10 moves the clock exactly 10 s ($(line stdout 1) to $(line stdout 2))" \
    "$(tf is_eq "$(rel "$(line stdout 2)")" 10)"
  expect "sleep 0.25 moves it 0.25 s ($(line stdout 3))" "$(tf is_eq "$(rel "$(line stdout 3)")" 10.25)"
  expect "and no real second passes for them (took $c_real_seconds s)" "$(tf test "$c_real_seconds" -le 5)"

  # A command name need not be UTF-8. Both scans read processes outside the case's session.
  # Keep the launch separate from the sleep: a dead clock would hide the launcher's own scan.
  new_case "self-test: the launcher reads a non-UTF-8 name outside its session"
  local named_pid named_sid ready=$case_dir/name-ready _
  python3 - "$ready" << 'PY' &
import ctypes
import os
import sys
import time

name = b"\xffbad\xfe"
assert ctypes.CDLL(None).prctl(15, ctypes.c_char_p(name), 0, 0, 0) == 0
with open(f"/proc/{os.getpid()}/stat", "rb") as handle:
    assert b"(" + name + b")" in handle.read()
with open(sys.argv[1], "w") as handle:
    handle.write(str(os.getsid(0)))
time.sleep(600)
PY
  named_pid=$!
  stand_in_pids+=("$named_pid") # The exit trap must also kill this child if the harness stops early.
  for _ in $(seq 200); do
    [ ! -s "$ready" ] || break
    kill -0 "$named_pid" 2> /dev/null || break
    "$real_sleep" 0.05
  done
  expect "the child has a non-UTF-8 name in proc stat" "$(tf test -s "$ready")"
  named_sid=$(cat "$ready" 2> /dev/null || echo none)
  selftest_script 'exit 7'
  run_case
  expect "the child is outside the case's session" "$(tf test "$named_sid" != "$(< "$case_dir/sid")")"
  expect_status 7

  new_case "self-test: the clock reads a non-UTF-8 name outside its session"
  # A dead clock stalls both the sleep and the launcher's STOP reply. Bound that in real time.
  c_real_limit=30
  selftest_script 'sleep 5; date +%s.%N'
  run_case
  expect_status 0
  expect "sleep 5 returns at fake second +5 (at $(line stdout 1))" "$(tf is_eq "$(rel "$(line stdout 1)")" 5)"
  expect "the clock prints no traceback" "$(tf test ! -s "$case_dir/stand-in.err")"
  expect "the named child stayed alive through both scans" "$(tf kill -0 "$named_pid")"
  kill "$named_pid" 2> /dev/null || true
  wait "$named_pid" 2> /dev/null || true
  unset 'stand_in_pids[-1]'

  new_case "self-test: a charged answer"
  selftest_jobs
  scen "rule job job=binaries cost=3"
  selftest_script "gh api $(api "$ID_BIN") --jq .id; date +%s.%N"
  run_case
  expect "gh gets the job's record (printed $(line stdout 1))" "$(is "$(line stdout 1)" "$ID_BIN")"
  expect "after its 3 s cost (at $(rel "$(line stdout 2)"))" "$(tf is_eq "$(rel "$(line stdout 2)")" 3)"
  local logged
  expect_reads "$ID_BIN" 'map([.t, .end, .status])' '[[0,3,200]]' "the stand-in logged its start at 0 and its answer at 3"

  new_case "self-test: two overlapping calls"
  selftest_jobs
  scen "rule job job=binaries cost=4" "rule job job=dashboard cost=6"
  selftest_script "gh api $(api "$ID_BIN") --jq .id > \"\$WAIT_TEST_CASE/a\" & gh api $(api "$ID_DASH") --jq .id > \"\$WAIT_TEST_CASE/b\" & wait; date +%s.%N"
  run_case
  expect "both answer ($(cat "$case_dir/a" "$case_dir/b" | tr '\n' ' '))" \
    "$(is "$(cat "$case_dir/a" "$case_dir/b" | tr '\n' ' ')" "$ID_BIN $ID_DASH ")"
  expect "their costs overlap: both are done at 6, not 10 (at $(rel "$(line stdout 1)"))" \
    "$(tf is_eq "$(rel "$(line stdout 1)")" 6)"
  logged=$(rq 'sort_by(.job) | map([.job, .t, .end])')
  expect "each was answered at its own cost (logged $logged)" "$(is "$logged" "[[$ID_BIN,0,4],[$ID_DASH,0,6]]")"

  new_case "self-test: a cap ends a slow answer at the cap's fake time"
  selftest_jobs
  scen "rule job job=binaries cost=11"
  selftest_script "timeout --kill-after=1 5 gh api $(api "$ID_BIN"); echo \"status \$?\"; date +%s.%N"
  run_case
  expect "timeout exits 124 ($(line stdout 1))" "$(is "$(line stdout 1)" "status 124")"
  expect "at the cap's 5 s, not the answer's 11 (at $(rel "$(line stdout 2)"))" "$(tf is_eq "$(rel "$(line stdout 2)")" 5)"
  expect_reads "$ID_BIN" 'map([.t, .closed, .status])' '[[0,5,null]]' "the stand-in saw the request closed at 5, unanswered"
  expect "and the call's process group is gone" "$(is "$(survivors)" 0)"

  new_case "self-test: a command that ignores the signal is killed after the kill-after"
  selftest_script "timeout --kill-after=2 5 bash -c 'trap \"\" TERM; sleep 60'; echo \"status \$?\"; date +%s.%N"
  run_case
  expect "timeout's caller sees 137 ($(line stdout 1))" "$(is "$(line stdout 1)" "status 137")"
  expect "at the cap plus the kill-after, 7 s (at $(rel "$(line stdout 2)"))" "$(tf is_eq "$(rel "$(line stdout 2)")" 7)"

  # The acknowledgement holds below make a fired timer stop the clock until its owner acts on it.
  # Each driver acknowledges late on purpose, after a real sleep in which every process of the case
  # sleeps, so a clock that jumped on quiescence alone would pass the timer's consequence to the
  # later timer that is pending beside it (CI job 145814129712 lost a kill-after to a sleep so).
  new_case "self-test: a fired cap holds the clock until its owner registers the kill-after, however late"
  selftest_script "
exec 3<> \"/dev/tcp/127.0.0.1/\$(< \"\$WAIT_TEST_CLOCK/clock-port\")\"
sleep 60 &
later=\$!
printf 'CAP 5\n' >&3
IFS= read -r _ <&3
IFS= read -r fired <&3
echo \"\$fired\"
$real_sleep 0.5
printf 'KILLAFTER 2\n' >&3
IFS= read -r _ <&3
IFS= read -r _ <&3
date +%s.%N
kill -0 \"\$later\" && echo later-pending
kill \"\$later\"
wait \"\$later\" 2> /dev/null
exit 0"
  run_case
  expect "the cap fired ($(line stdout 1))" "$(contains "$(line stdout 1)" '^FIRED ')"
  expect "the kill-after registered half a real second late still fires at 5 + 2 = 7 (at $(rel "$(line stdout 2)"))" \
    "$(tf is_eq "$(rel "$(line stdout 2)")" 7)"
  expect "and the sleep 60 beside it has not fired" "$(is "$(line stdout 3)" later-pending)"

  local verb
  for verb in SLEEP ANSWER; do
    new_case "self-test: a fired $verb holds the clock until its connection closes, however late"
    selftest_script "
exec 3<> \"/dev/tcp/127.0.0.1/\$(< \"\$WAIT_TEST_CLOCK/clock-port\")\"
sleep 10 &
later=\$!
printf '$verb 3\n' >&3
IFS= read -r _ <&3
IFS= read -r _ <&3
$real_sleep 0.5
date +%s.%N
kill -0 \"\$later\" && echo later-pending
exec 3>&-
wait \"\$later\"
date +%s.%N"
    run_case
    expect "the clock stays at the fired timer's 3 s while it is not acknowledged (at $(rel "$(line stdout 1)"))" \
      "$(tf is_eq "$(rel "$(line stdout 1)")" 3)"
    expect "and the sleep 10 beside it has not fired" "$(is "$(line stdout 2)" later-pending)"
    expect "the close lets the clock go on to 10 (at $(rel "$(line stdout 3)"))" "$(tf is_eq "$(rel "$(line stdout 3)")" 10)"
  done

  new_case "self-test: a cap with no kill-after says DONE, and the command's own sleep then ends it"
  selftest_script "timeout 5 bash -c 'trap \"\" TERM; sleep 8'; echo \"status \$?\"; date +%s.%N"
  run_case
  expect "timeout exits 124 ($(line stdout 1))" "$(is "$(line stdout 1)" "status 124")"
  expect "when the sleep that ignored the signal ends, 8 s (at $(rel "$(line stdout 2)"))" "$(tf is_eq "$(rel "$(line stdout 2)")" 8)"

  new_case "self-test: --foreground kills the command after the kill-after and says DONE"
  selftest_script "timeout --foreground --kill-after=2 5 bash -c 'trap \"\" TERM; exec sleep 60'; echo \"status \$?\"; date +%s.%N"
  run_case
  expect "timeout exits 137, as GNU's does under --foreground ($(line stdout 1))" "$(is "$(line stdout 1)" "status 137")"
  expect "at the cap plus the kill-after, 7 s (at $(rel "$(line stdout 2)"))" "$(tf is_eq "$(rel "$(line stdout 2)")" 7)"

  # The in-flight hold reads the kernel's socket queues; gVisor reports none (and delivers loopback
  # bytes at once), so the row runs where the kernel reports them and fails a runner that does not.
  if socket_queues_reported; then
    echo "  kernel probe: /proc/net/tcp reports loopback socket queues"
    new_case "self-test: a reply that waits unread in its socket holds the clock"
    selftest_script "
exec 3<> \"/dev/tcp/127.0.0.1/\$(< \"\$WAIT_TEST_CLOCK/clock-port\")\"
printf 'SLEEP 30\n' >&3
sleep 5 &
later=\$!
until grep -qF '\"what\":\"sleep 5\"' \"\$WAIT_TEST_CASE/clock-log\" 2> /dev/null; do $real_sleep 0.01; done
$real_sleep 0.5
IFS= read -r _ <&3
date +%s.%N
exec 3>&-
wait \"\$later\"
date +%s.%N"
    run_case
    expect "the clock stays at 0 while the reply to SLEEP 30 waits unread (at $(rel "$(line stdout 1)"))" \
      "$(tf is_eq "$(rel "$(line stdout 1)")" 0)"
    expect "and goes on to the sleep 5 once it is read (at $(rel "$(line stdout 2)"))" "$(tf is_eq "$(rel "$(line stdout 2)")" 5)"
  elif [ -n "${GITHUB_ACTIONS:-}" ]; then
    echo "  kernel probe: /proc/net/tcp reports no loopback socket queues"
    check "self-test: the runner's kernel reports loopback socket queues, which the clock reads for bytes in flight" false
  else
    echo "  kernel probe: /proc/net/tcp reports no loopback socket queues; the unread-reply self-test does not run here"
  fi

  new_case "self-test: a 304 replays nothing and names the ETag GitHub named"
  selftest_jobs
  selftest_script "
curl -sS -D \"\$WAIT_TEST_CASE/h1\" -o \"\$WAIT_TEST_CASE/b1\" \"\$GITHUB_API_URL/$(api "$ID_BIN")\"
etag=\$(tr -d '\\r' < \"\$WAIT_TEST_CASE/h1\" | awk -F ': ' 'tolower(\$1) == \"etag\" { print \$2 }')
curl -sS -D \"\$WAIT_TEST_CASE/h2\" -o \"\$WAIT_TEST_CASE/b2\" -H \"If-None-Match: \$etag\" \"\$GITHUB_API_URL/$(api "$ID_BIN")\"
curl -sS -D \"\$WAIT_TEST_CASE/h3\" -o \"\$WAIT_TEST_CASE/b3\" -H 'If-None-Match: W/\"stale\"' \"\$GITHUB_API_URL/$(api "$ID_BIN")\"
gh api -i -H \"If-None-Match: \$etag\" $(api "$ID_BIN") > \"\$WAIT_TEST_CASE/gh304\" 2>&1; echo \"gh \$?\""
  run_case
  local captured weak strong
  captured=$(grep -E '^(HTTP|Etag)' "$fixtures/headers-144345983672-200-and-304.txt" | sed -E 's/"[0-9a-f]{64}"/"<hash>"/' | tr '\n' '|' || true)
  weak=$(tr -d '\r' < "$case_dir/h1" | grep -iE '^(HTTP|etag)' | sed -E 's/^HTTP\/1\.[01]/HTTP\/2.0/; s/^etag/Etag/I; s/"[0-9a-f]{64}"/"<hash>"/' | tr '\n' '|' || true)
  strong=$(tr -d '\r' < "$case_dir/h2" | grep -iE '^(HTTP|etag)' | sed -E 's/^HTTP\/1\.[01]/HTTP\/2.0/; s/^etag/Etag/I; s/"[0-9a-f]{64}"/"<hash>"/' | tr '\n' '|' || true)
  expect "a 200 with a weak ETag, then a 304 with the strong ETag of the same hash, as GitHub answered (headers-144345983672-200-and-304.txt: $captured)" \
    "$(is "$weak$strong" "$captured")"
  expect "the 200 holds the record and the 304 no body" \
    "$(is "$(jq -r .id "$case_dir/b1")|$(cat "$case_dir/b2" 2> /dev/null | wc -c)" "$ID_BIN|0")"
  expect "the ETag of the 304 is the 200's hash" \
    "$(is "$(tr -d '\r' < "$case_dir/h2" | awk -F ': ' 'tolower($1) == "etag" { print $2 }')" \
      "$(tr -d '\r' < "$case_dir/h1" | awk -F ': ' 'tolower($1) == "etag" { print substr($2, 3) }')")"
  expect "a stale ETag gets the 200 again" "$(is "$(head -n 1 "$case_dir/h3" | tr -d '\r')" "HTTP/1.0 200 OK")"
  expect "gh reads the 304 as GitHub's: 'gh: HTTP 304' and status 1" \
    "$(is "$(grep -c '^gh: HTTP 304$' "$case_dir/gh304")|$(line stdout 1)" "1|gh 1")"

  new_case "self-test: a held connection runs the clock in real time until it closes"
  selftest_jobs
  scen "rule job job=binaries cost=hold"
  selftest_script "$real_timeout 2 $real_curl -sS \"\$GITHUB_API_URL/$(api "$ID_BIN")\"; echo \"status \$?\"; date +%s.%N"
  run_case
  expect "the real timeout ends the held request ($(line stdout 1))" "$(is "$(line stdout 1)" "status 124")"
  expect "about 2 real seconds on, on the clock too (at $(rel "$(line stdout 2)"))" \
    "$(tf awk -v t="$(rel "$(line stdout 2)")" 'BEGIN { exit !(t >= 1.9 && t <= 4) }')"
  expect "and the stand-in saw it closed, with no answer" "$(is "$(rq 'map(.status != null)')" '[false]')"

  new_case "self-test: a leaked held request is captured before cleanup"
  selftest_jobs
  scen "rule job job=binaries cost=hold"
  c_bin=$work/bin-real c_env+=(WAIT_TEST_PIDS="$case_dir/pids")
  : > "$case_dir/pids"
  selftest_script "
curl -sS \"\$GITHUB_API_URL/$(api "$ID_BIN")\" &
while ! grep -q '\"event\":\"start\"' \"\$WAIT_TEST_CASE/requests\"; do sleep 0.01; done
exit 0"
  run_case
  expect "the immediate snapshot catches a running curl that holds a socket ($(cat "$case_dir/request-snapshot.json"))" \
    "$(tf jq -e 'any(.command | startswith("curl")) and any(.state != null and .state != "Z" and (.sockets | length > 0))' \
      "$case_dir/request-snapshot.json")"

  new_case "self-test: explicit REST responses record request bodies"
  printf '{"workflow_run_id":12345}\n' > "$case_dir/response.json"
  scen "response POST /repos/cybermonklabs/legion/actions/workflows/ci.yaml/dispatches $case_dir/response.json"
  selftest_script 'gh api --method POST "repos/cybermonklabs/legion/actions/workflows/ci.yaml/dispatches" -f ref=main -f "inputs[job]=ci-images"'
  run_case
  expect_status 0
  expect "the real gh sends the dispatch inputs and reads the run id" \
    "$(is "$(rq '[.[] | select(.method == "POST") | .request_body.inputs.job]')|$(jq -r .workflow_run_id "$case_dir/stdout")" '["ci-images"]|12345')"
}


# S1: both producers run at entry; ETag priming and conditional polls.
case_S1() {
  new_case "S1 (shard, pull_request: binaries succeeds at +20, dashboard at +40)"
  browser_run shard
  ends binaries 20 success
  ends dashboard 40 success
  scen "artifact 15739000001 dispatch-browser-binaries -300"
  scen "artifact $ART_BIN dispatch-browser-binaries 18 fixture=artifacts-47131170834-browser.json"
  scen "artifact $ART_DASH dispatch-browser-dashboard 38 fixture=artifacts-47131170834-browser.json"
  run_case
  expect_status 0
  expect_exit_by 100
  expect_output binaries_artifact_id "$ART_BIN"
  expect_output dashboard_artifact_id "$ART_DASH"
  expect_no_output upstream
  expect_no_errors
  local id
  for id in "$ID_BIN" "$ID_DASH"; do
    expect_reads "$id" '.[0] | [.t, .inm, .status, (.etag // "" | startswith("W/\""))]' '[0,null,200,true]' \
      "primes job $id's ETag at entry: one 200 with a weak ETag, no If-None-Match"
    expect_reads "$id" "$inm_chain" true "every later read of job $id sends the ETag kept from its last 200, or from a 304 after it"
  done
  expect_reads "$ID_BIN" '.[1:] | map([.t, .status])' '[[10,304],[20,200]]' \
    "polls binaries at +10 (304) and +20 (200, success), then never again"
  expect_reads "$ID_DASH" '.[1:] | map([.t, .status])' '[[10,304],[20,304],[30,304],[40,200]]' \
    "polls dashboard every 10 s from +10 until its 200 at +40"
  expect "reads no /rate_limit" "$(is "$(rq '[.[] | select(.route == "rate_limit")] | length')" 0)"
  expect "sends an Authorization header with every request" "$(is "$(rq 'length > 0 and all(.auth)')" true)"
}
row_S1() { case_S1; }


# S3: attempt 2 enters after attempt 1's producers ended, which the list carries.
case_S3() {
  new_case "S3 (shard, attempt 2: carried producers ended 120 s before entry)"
  browser_run shard
  local key id
  for key in binaries dashboard; do
    id=$ID_BIN
    [ "$key" = binaries ] || id=$ID_DASH
    scen "job $key $((id + 7000000)) 'dispatch-browser / $key' fixture=jobs-42468236584-attempt6-carried.json@128737742824 end=-120"
    scen "set $key -100000 created_at=-30 run_attempt=2 status=completed conclusion=success"
  done
  scen "artifact $ART_BIN dispatch-browser-binaries -130 fixture=artifacts-47131170834-browser.json"
  scen "artifact $ART_DASH dispatch-browser-dashboard -125 fixture=artifacts-47131170834-browser.json"
  scen "set consumer -100000 run_attempt=2 created_at=-30"
  run_case
  expect_status 0
  expect_exit_by 60
  expect_output binaries_artifact_id "$ART_BIN"
  expect_output dashboard_artifact_id "$ART_DASH"
  expect "polls no producer" "$(is "$(rq '[.[] | select(.route == "job")] | length')" 0)"
  expect "sleeps no second ($(sleeps) sleeps)" "$(is "$(sleeps)" 0)"
}
row_S3() { case_S3; }

# S4 (1): attempt 3, its artifact a lower id than attempt 2's (run 45306887784). Its times moved
# so that 02:14:50Z is entry.
s4_run() {
  browser_run shard dispatch-browser-pr
  scen "set binaries -100000 run_attempt=3 status=completed conclusion=success started_at=-203 completed_at=-8"
  scen "set dashboard -100000 run_attempt=3 status=completed conclusion=success started_at=-200 completed_at=-6"
}
case_S4() {
  new_case "S4 (1) (shard, attempt 3: its artifact holds a lower id than attempt 2's)"
  s4_run
  local id at
  for id in 14883160012:-677 14882677836:-11 14880784069:-1612; do
    at=${id#*:}
    scen "artifact ${id%:*} dispatch-browser-pr-binaries $at fixture=artifacts-45306887784-lower-id-newer.json"
  done
  for id in 14882786456:-674 14882642873:-10 14881607650:-1610; do
    at=${id#*:}
    scen "artifact ${id%:*} dispatch-browser-pr-dashboard $at fixture=artifacts-45306887784-lower-id-newer.json"
  done
  run_case
  expect_status 0
  expect_output binaries_artifact_id 14882677836
  expect_output dashboard_artifact_id 14882642873
}
row_S4() {
  case_S4
  new_case "S4 (1), companion (attempt 3's artifact the highest id of its name)"
  s4_run
  scen "artifact 14882600000 dispatch-browser-pr-binaries -677"
  scen "artifact 14882677836 dispatch-browser-pr-binaries -11 fixture=artifacts-45306887784-lower-id-newer.json"
  scen "artifact 14882600001 dispatch-browser-pr-dashboard -674"
  scen "artifact 14882642873 dispatch-browser-pr-dashboard -10 fixture=artifacts-45306887784-lower-id-newer.json"
  run_case
  expect_status 0
  expect_output binaries_artifact_id 14882677836
  new_case "S4 (1), companion (an expired artifact of the name holds a higher id)"
  s4_run
  scen "artifact 14890000000 dispatch-browser-pr-binaries -900 expired=true"
  scen "artifact 14882677836 dispatch-browser-pr-binaries -11 fixture=artifacts-45306887784-lower-id-newer.json"
  scen "artifact 14882642873 dispatch-browser-pr-dashboard -10 fixture=artifacts-45306887784-lower-id-newer.json"
  run_case
  expect_status 0
  expect_output binaries_artifact_id 14882677836
}

row_S5() {
  new_case "S5 (shard: binaries carried from attempt 1, dashboard run again in attempt 2)"
  browser_run shard
  scen "set binaries -100000 run_attempt=2 created_at=-60 status=completed conclusion=success started_at=-600 completed_at=-500"
  scen "set dashboard -100000 run_attempt=2 created_at=-60 started_at=-50"
  ends dashboard 20 success
  scen "artifact $ART_BIN dispatch-browser-binaries -510 fixture=artifacts-47131170834-browser.json"
  scen "artifact 15738791100 dispatch-browser-dashboard -520"
  scen "artifact $ART_DASH dispatch-browser-dashboard 18 fixture=artifacts-47131170834-browser.json"
  run_case
  expect_status 0
  expect_exit_by 80
  expect_output binaries_artifact_id "$ART_BIN"
  expect_output dashboard_artifact_id "$ART_DASH"
}

row_S6() {
  new_case "S6 (shard of dispatch-browser-pr, beside dispatch-references and approval / dispatch-browser)"
  browser_run shard dispatch-browser-pr
  ready binaries
  ends dashboard 20 success
  scen "artifact $ART_DASH dispatch-browser-pr-dashboard 18 fixture=artifacts-47131170834-browser.json"
  scen "job rbin 144345990001 'dispatch-references / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN"
  scen "set rbin -100000 status=completed conclusion=failure started_at=-100 completed_at=-50"
  scen "job rdash 144345990002 'dispatch-references / dashboard' fixture=jobs-47131170834-browser.json@$ID_DASH"
  scen "set rdash -100000 status=in_progress conclusion=null started_at=-40 completed_at=null"
  ends rdash 5 cancelled
  scen "job abin 144345990003 'approval / dispatch-browser / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN"
  scen "set abin -100000 status=completed conclusion=failure started_at=-100 completed_at=-45"
  scen "job adash 144345990004 'approval / dispatch-browser / dashboard' fixture=jobs-47131170834-browser.json@$ID_DASH"
  scen "set adash -100000 status=in_progress conclusion=null started_at=-40 completed_at=null"
  scen "artifact 15800000001 dispatch-references-binaries -30" "artifact 15800000002 dispatch-references-dashboard 2"
  scen "artifact 15800000003 dispatch-browser-binaries -20" "artifact 15800000004 dispatch-browser-dashboard 10"
  run_case
  expect_status 0
  expect_output binaries_artifact_id "$ART_BIN"
  expect_output dashboard_artifact_id "$ART_DASH"
  expect_no_errors
  expect "reads no job of another caller" \
    "$(is "$(rq '[.[] | select(.route == "job" and (.job | tostring | startswith("14434599")))] | length')" 0)"

  new_case "S6 (the consumer is nested under approval / dispatch-browser)"
  browser_run shard
  ready binaries
  ready dashboard
  scen "set consumer -100000 name='approval / dispatch-browser / shard (1)'"
  scen "set binaries -100000 name='approval / dispatch-browser / binaries'"
  scen "set dashboard -100000 name='approval / dispatch-browser / dashboard'"
  scen "job sibling $((ID_BIN + 900000)) 'dispatch-browser / binaries'"
  scen "set sibling -100000 status=completed conclusion=failure completed_at=-20"
  run_case
  expect_status 0
  expect_output binaries_artifact_id "$ART_BIN"
  expect_output dashboard_artifact_id "$ART_DASH"
  expect_no_errors
}

row_S7() {
  new_case "S7 (a) (shard: binaries succeeds at +20; its artifact listed from +30, a stale one before)"
  browser_run shard
  ready dashboard
  ends binaries 20 success
  scen "artifact 15739000001 dispatch-browser-binaries -100"
  scen "artifact $ART_BIN dispatch-browser-binaries 19 visible=30 fixture=artifacts-47131170834-browser.json"
  run_case
  expect_status 0
  expect_exit_at 30
  expect_output binaries_artifact_id "$ART_BIN"

  new_case "S7 (b) (shard: binaries succeeds at +20; every artifact list answers after 12 s)"
  browser_run shard
  ready dashboard
  ends binaries 20 success
  scen "artifact $ART_BIN dispatch-browser-binaries 18 fixture=artifacts-47131170834-browser.json"
  scen "rule artifacts cost=12"
  run_case
  expect_status 0
  expect_exit_at 32
  expect_output binaries_artifact_id "$ART_BIN"
  expect "ends the lookup still in flight (the one started at +30 closed unanswered)" \
    "$(is "$(rq '[.[] | select(.route == "artifacts" and .t == 30) | [.status, .closed]]')" '[[null,32]]')"
  expect_no_survivors

  new_case "S7 (c) (shard: binaries succeeds at +10, its artifact listed from +70; dashboard at +90, its from +91)"
  browser_run shard
  ends binaries 10 success
  ends dashboard 90 success
  scen "artifact $ART_BIN dispatch-browser-binaries 8 visible=70 fixture=artifacts-47131170834-browser.json"
  scen "artifact $ART_DASH dispatch-browser-dashboard 88 visible=91 fixture=artifacts-47131170834-browser.json"
  run_case
  expect_status 0
  expect_exit_by 100
  expect_output binaries_artifact_id "$ART_BIN"
  expect_output dashboard_artifact_id "$ART_DASH"

  new_case "S7 (d) (shard: binaries, the last producer, succeeds at +20; its artifact listed from +71)"
  browser_run shard
  ready dashboard
  ends binaries 20 success
  scen "artifact $ART_BIN dispatch-browser-binaries 18 visible=71 fixture=artifacts-47131170834-browser.json"
  run_case
  expect_status 0
  expect_exit_at 75
  expect_output binaries_artifact_id "$ART_BIN"
  expect "makes its final lookup at +75" \
    "$(is "$(rq '[.[] | select(.route == "artifacts" and .t == 75)] | length')" 1)"
}

row_S8() {
  new_case "S8 (a) (shard: binaries succeeds at +20; no artifact of it but a stale and an expired one)"
  browser_run shard
  ready dashboard
  ends binaries 20 success
  scen "artifact 15739000001 dispatch-browser-binaries -100"
  scen "artifact 15739000002 dispatch-browser-binaries 18 expired=true"
  run_case
  expect_failure "dispatch-browser / binaries" 'artifact'
  expect_exit_by 80
  expect_no_output binaries_artifact_id

  new_case "S8 (b) (shard: binaries succeeds at +20; two of its artifacts created after its start)"
  browser_run shard
  ready dashboard
  ends binaries 20 success
  scen "artifact 15739000003 dispatch-browser-binaries 15" "artifact 15739000004 dispatch-browser-binaries 18"
  run_case
  expect_failure "dispatch-browser / binaries" '15739000003.*15739000004|15739000004.*15739000003'
  expect_exit_by 80
  expect_no_output binaries_artifact_id

  new_case "S8 (c) (the first lookup hangs before the last producer ends)"
  browser_run shard
  ends binaries 10 success
  ends dashboard 20 success
  scen "artifact $ART_DASH dispatch-browser-dashboard 18"
  scen "rule artifacts name=dispatch-browser-binaries from=10 until=11 cost=never"
  run_case
  expect_failure "dispatch-browser / binaries" 'no artifact dispatch-browser-binaries.*listed by \+78 s'
  expect_exit_at 78
  expect "the lookup begun before dashboard ended was not answered" \
    "$(is "$(rq '[.[] | select(.route == "artifacts" and .name == "dispatch-browser-binaries" and .t == 10) | .status]')" '[null]')"
  expect_no_output binaries_artifact_id
  expect_no_survivors
}

# A failure or cancellation is a native failure on every event, never replacement state.
failure_cases() {
  local event conclusion when
  for event in pr mg; do
    for conclusion in failure cancelled timed_out action_required neutral stale unknown_terminal; do
      for when in -120 20; do
        new_case "$event: binaries $conclusion at $when"
        "$event"
        browser_run shard
        ready dashboard
        ends binaries "$when" "$conclusion"
        run_case
        expect_failure "dispatch-browser / binaries" "$conclusion"
        expect_exit_by "$((when > 0 ? when + 30 : 30))"
        expect "reads only the jobs list, job records and artifact lists" \
          "$(is "$(rq '[.[] | select(.route != "list" and .route != "job" and .route != "artifacts")] | length')" 0)"
      done
    done
  done
  local captured
  for captured in job-144773559520-cancelled-outside.json job-144727509829-own-limit.json \
    job-143030674554-lost-runner.json job-140956701409-lost-comm.json; do
    new_case "captured producer failure: $captured"
    mg
    browser_run shard
    ready dashboard
    scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=$captured end=20"
    scen "set binaries -100000 status=in_progress conclusion=null completed_at=null"
    case $captured in
      *lost-*) ends binaries 20 failure ;;
      *) ends binaries 20 cancelled ;;
    esac
    run_case
    expect_failure "dispatch-browser / binaries"
    expect_exit_by 50
  done
  local consumer
  for consumer in shard alone multiprocess embedder ask-card visual; do
    new_case "$consumer: a needed producer was skipped"
    browser_run "$consumer"
    ready dashboard
    ends binaries -40 skipped
    run_case
    expect_failure "dispatch-browser / binaries" 'skipped'
    expect_exit_by 30
    expect_no_output binaries_artifact_id
  done
  local tool
  for tool in gh yq; do
    new_case "--tools \"gh yq\": broken $tool fails before any API call"
    browser_run shard
    ready dashboard
    ready binaries
    c_args+=(--tools "gh yq")
    mkdir -p "$case_dir/tools"
    printf '#!/bin/sh\necho "bash: /usr/local/bin/%s: Is a directory" >&2\nexit 126\n' "$tool" > "$case_dir/tools/$tool"
    chmod +x "$case_dir/tools/$tool"
    c_path_prefix=$case_dir/tools
    run_case
    expect_status 1
    expect "an ::error:: line names $tool" "$(tf grep -qw -- "$tool" <<< "$errors")"
    expect "makes no API request" "$(is "$(rq 'length')" 0)"
  done
  new_case "--tools \"gh yq\": both tools present succeeds"
  browser_run shard
  ready dashboard
  ready binaries
  c_args+=(--tools "gh yq")
  run_case
  expect_status 0
  expect "prints gh and yq versions" \
    "$(is "$(tf grep -q '^gh version' "$case_dir/all")$(tf grep -q 'yq .*version' "$case_dir/all")" truetrue)"

  new_case "the artifact ids cannot be written to GITHUB_OUTPUT"
  browser_run shard
  ready dashboard
  ready binaries
  c_env+=(GITHUB_OUTPUT=/dev/full)
  run_case
  expect_status 1
  expect "an ::error:: names the output file" "$(contains "$errors" 'could not write artifact ids to /dev/full')"
  expect "does not report readiness" "$(tf not grep -q 'every producer is ready' "$case_dir/all")"
}

timing_cases() {
  local conclusion delay
  for conclusion in failure cancelled; do
    for delay in 0 5; do
      new_case "worst poll boundary: $conclusion just after +10, next poll costs $delay"
      mg
      browser_run shard
      ready dashboard
      scen "set binaries >10 status=completed conclusion=$conclusion completed_at=10"
      scen "rule job job=binaries from=20 until=21 cost=$delay"
      run_case
      expect_failure "dispatch-browser / binaries" "$conclusion"
      expect_exit_by 40
      expect_no_survivors
    done
  done
  new_case "a refused poll cannot wait for rate-limit reset"
  browser_run shard
  ready dashboard
  ends binaries 5 failure
  scen "rule job job=binaries from=1 status=403 ratelimit"
  run_case
  expect_failure "dispatch-browser / binaries" '403|rate'
  expect_exit_by 35
  expect "makes no rate_limit request" "$(is "$(rq '[.[] | select(.route == "rate_limit")] | length')" 0)"

  new_case "a first discovery that answers late leaves only its original 29-second deadline"
  browser_run shard
  ready dashboard
  ends binaries 1 failure
  scen "rule list call=1 cost=28" "rule job job=binaries call=1 cost=4"
  run_case
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 30
  expect_reads "$ID_BIN" 'map([.t, .closed])' '[[28,29]]' "kills the priming read at +29"
  expect_no_survivors

  new_case "a previously unlisted producer fails between discoveries"
  browser_run shard
  ready dashboard
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN listed=2"
  ends binaries 2 cancelled
  scen "rule list until=1 cost=11" "rule list cost=13"
  run_case
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 32
  expect_no_survivors

  new_case "the wait limit ends a producer that never completes"
  browser_run shard
  ready dashboard
  c_minutes=2
  run_case
  expect_failure "dispatch-browser / binaries" 'wait limit'
  expect_exit_by 117
  expect_reads "$ID_BIN" 'map(.t) | max' 110 "last poll starts at the wait limit"
}

artifact_boundaries() {
  local at
  for at in -40 -41; do
    new_case "artifact created_at $at against producer started_at -40"
    browser_run shard
    ready dashboard
    ends binaries 20 success
    scen "artifact $ART_BIN dispatch-browser-binaries $at"
    run_case
    if [ "$at" = -40 ]; then
      expect_status 0
      expect_output binaries_artifact_id "$ART_BIN"
    else
      expect_failure "dispatch-browser / binaries" 'artifact'
      expect_no_output binaries_artifact_id
    fi
    expect_exit_by 80
  done
  local consumer
  for consumer in multiprocess embedder ask-card visual; do
    new_case "$consumer: waits for both builds, not only dashboard"
    browser_run "$consumer"
    ready dashboard
    ends binaries 40 success
    scen "artifact $ART_BIN dispatch-browser-binaries 38"
    run_case
    expect_status 0
    expect_exit_at 40
    expect_output binaries_artifact_id "$ART_BIN"
    expect_output dashboard_artifact_id "$ART_DASH"
  done
}

cleanup_cases() {
  new_case "a held-open poll leaves no request alive on failure"
  browser_run shard
  ready dashboard
  c_minutes=2
  scen "rule job job=binaries from=110 cost=hold"
  c_bin=$work/bin-real
  c_env+=(WAIT_TEST_PIDS="$case_dir/pids")
  : > "$case_dir/pids"
  run_case
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 117
  expect "every logged request is gone or zombie and holds no socket" \
    "$(tf jq -e 'length > 0 and all((.state == null or .state == "Z") and (.sockets | length == 0))' "$case_dir/request-snapshot.json")"
  expect_no_survivors
}

make_commands
group=${1:-all}
case $group in
  selftest) selftest ;;
  artifacts)
    for id in S1 S3 S4 S5 S6 S7 S8; do row "$id" "row_$id"; done
    artifact_boundaries
    ;;
  failures) failure_cases ;;
  timing) timing_cases ;;
  cleanup) cleanup_cases ;;
  all)
    result=0
    for part in selftest artifacts failures timing cleanup; do "$0" "$part" || result=1; done
    exit "$result"
    ;;
  *) echo "usage: wait-in-place.test.sh [selftest|artifacts|failures|timing|cleanup|all]" >&2; exit 2 ;;
esac
summary "wait-in-place.sh, group $group"
