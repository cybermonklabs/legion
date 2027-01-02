#!/usr/bin/env bash
# Runs scripts/test-clickhouse.sh with a stand-in clickhouse: a small HTTP server that answers /ping
# and the CREATE, and writes its pid and session. It checks the exit status, the cleanup, a CLICKHOUSE
# name on PATH, the signals a terminal and a supervisor send, a SIGKILL while the script starts its
# keeper, COMMAND's status when it exits while a signal ends the script's wait, and a server that
# ignores SIGTERM.
set -euo pipefail

# shellcheck source=bazel/sh/test-lib.sh
. bazel/sh/test-lib.sh

work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/test-clickhouse.XXXXXX")
groups=()
finish() {
  local group file pid _
  for group in "${groups[@]}"; do kill -KILL -- "-$group" 2>/dev/null || true; done
  # A stand-in server runs in its keeper's session, so no kill to a script's group reaches it.
  for file in "$work"/*/server; do
    [[ -r $file ]] || continue
    read -r pid _ <"$file" || continue
    # The server may be gone; the braces keep the failed redirect's message out of the output.
    if [[ $({ tr '\0' ' ' <"/proc/$pid/cmdline"; } 2>/dev/null) == *fake-clickhouse* ]]; then
      kill -KILL "$pid" 2>/dev/null || true
    fi
  done
  rm -rf -- "$work"
}
trap finish EXIT
tree=$work/tree
mkdir -p "$tree/packages/activity/scripts" "$tree/bazel/clickhouse" "$work/bin" "$work/tmp"
cp -- packages/activity/scripts/test-clickhouse.sh "$tree/packages/activity/scripts/"
: >"$tree/bazel/clickhouse/config.xml"
: >"$tree/bazel/clickhouse/users.xml"
script=$tree/packages/activity/scripts/test-clickhouse.sh

cat >"$work/bin/fake-clickhouse" <<'PY'
#!/usr/bin/env python3
import http.server, os, signal, sys
out = os.environ["FAKE_OUT"]
# The server's pid, session, process group and directory, the one the script made for this run.
with open(os.path.join(out, "server"), "w") as f:
    f.write(f"{os.getpid()} {os.getsid(0)} {os.getpgid(0)} {os.getcwd()}\n")
# A server that fails at its start writes its error log in its directory, where the script's config
# points it, and exits before it answers.
if os.environ.get("FAKE_EXIT_BEFORE_READY"):
    with open("server.err", "w") as f:
        f.write("".join(f"error line {i:02d}\n" for i in range(1, 26)))
    sys.exit(5)
def stop(signum, frame):
    with open(os.path.join(out, "server-signal"), "a") as f:
        f.write(signal.Signals(signum).name + "\n")
    if signum == signal.SIGTERM and os.environ.get("FAKE_IGNORE_TERM"):
        return
    sys.exit(0)
for s in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
    signal.signal(s, stop)
class Answer(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args): pass
    def do_GET(self):
        self.send_response(200); self.end_headers(); self.wfile.write(b"Ok.\n")
    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length", 0)))
        self.send_response(200); self.end_headers()
http.server.HTTPServer(("127.0.0.1", int(os.environ["CLICKHOUSE_HTTP_PORT"])), Answer).serve_forever()
PY
chmod +x "$work/bin/fake-clickhouse"

# A COMMAND that, on SIGTERM, asks the server for /ping, writes the answer and exits 3. The request
# ends when the server answers or its connection closes.
cat >"$work/bin/trap3" <<'SH'
#!/usr/bin/env bash
ping() {
  python3 -c 'import sys, urllib.request; print(urllib.request.urlopen(sys.argv[1]).read().decode().strip())' \
    "${ACTIVITY_TEST_CLICKHOUSE_URL}ping" 2>/dev/null || echo refused
}
trap 'ping >"$FAKE_OUT/at-term"; exit 3' TERM
: >"$FAKE_OUT/started"
while :; do sleep 0.05; done
SH
chmod +x "$work/bin/trap3"

# Where the test machine has no curl, a stand-in answers the two requests the script makes, with the
# --max-time the script gives.
if ! type -P curl >/dev/null; then
  cat >"$work/bin/curl" <<'PY'
#!/usr/bin/env python3
import sys, urllib.request
args = sys.argv[1:]
url = next(a for a in args if a.startswith("http"))
data = args[args.index("--data-binary") + 1].encode() if "--data-binary" in args else None
limit = float(args[args.index("--max-time") + 1]) if "--max-time" in args else None
try:
    body = urllib.request.urlopen(url, data=data, timeout=limit).read()
except Exception as error:
    print(error, file=sys.stderr)
    sys.exit(7)
if "-o" not in args:
    sys.stdout.write(body.decode())
PY
  chmod +x "$work/bin/curl"
fi

export PATH=$work/bin:$PATH TMPDIR=$work/tmp

# Starts a program as a terminal does: in a session of its own, with SIGINT and SIGQUIT at their
# defaults (a background job of this script would start with both ignored, and bash cannot trap a
# signal that was ignored when it started).
session='import os, signal, sys
signal.signal(signal.SIGINT, signal.SIG_DFL)
signal.signal(signal.SIGQUIT, signal.SIG_DFL)
os.setsid()
os.execvp(sys.argv[1], sys.argv[1:])'
# Each wait below ends on what it waits for: the exit of the process it waits on, or a file the run
# writes. None ends at a clock time or after a count of turns, which on a loaded machine would fail a
# sound script; a run that hangs is stopped by the test's own time limit.
ended() { # PID: the process has exited (a zombie that no one has reaped yet has exited too)
  local stat
  { read -r stat <"/proc/$1/stat"; } 2>/dev/null || return 0
  stat=${stat##*) }
  [[ ${stat%% *} == Z ]]
}
reap() { # PID: waits for the script PID to end; sets status
  status=0
  wait "$1" || status=$?
}
run() { # NAME [ENV...] -- COMMAND...: runs the script in a session of its own; sets status and FAKE_OUT
  local name=$1
  shift
  FAKE_OUT=$work/$name
  mkdir -p -- "$FAKE_OUT"
  local envs=()
  while [[ $1 != -- ]]; do envs+=("$1"); shift; done
  shift
  env FAKE_OUT="$FAKE_OUT" "${envs[@]}" python3 -c "$session" "$script" "$@" \
    >"$FAKE_OUT/stdout" 2>"$FAKE_OUT/stderr" &
  groups+=("$!")
  reap "$!"
}
start() { # NAME SIGNAL TARGET [ENV...]: starts the script with trap3, waits for it, and signals the
  # script (TARGET pid) or its whole group as a terminal does (TARGET group)
  local name=$1 signal=$2 target=$3
  shift 3
  FAKE_OUT=$work/$name
  mkdir -p -- "$FAKE_OUT"
  # env and python3 each run the next program in their own process, so $! is the script's pid and
  # its group's.
  env FAKE_OUT="$FAKE_OUT" CLICKHOUSE="$work/bin/fake-clickhouse" "$@" python3 -c "$session" "$script" trap3 \
    >"$FAKE_OUT/stdout" 2>"$FAKE_OUT/stderr" &
  local pid=$!
  groups+=("$pid")
  until [[ -e $FAKE_OUT/started ]]; do
    if ended "$pid"; then
      echo "the script ended before trap3 started:" >&2
      cat -- "$FAKE_OUT/stderr" >&2
      exit 1
    fi
    sleep 0.05
  done
  if [[ $target == group ]]; then kill "-$signal" -- "-$pid"; else kill "-$signal" "$pid"; fi
  reap "$pid"
}
# A check reads a file that a broken script may not have written; it then sees empty fields and
# fails by name, in place of stopping the test.
fields() { # FILE NAME...: reads the first line of FILE into the NAMEd variables, or empties them
  local file=$1
  shift
  local name
  for name in "$@"; do printf -v "$name" ''; done
  if [[ -r $file ]]; then read -r "$@" <"$file" || true; fi
}
gone() { # the stand-in server of the run has exited and its directory is gone
  local pid sid pgid where
  fields "$FAKE_OUT/server" pid sid pgid where
  [[ -n $pid && -n $where ]] || { echo false; return; }
  if ended "$pid" && [[ ! -e $where ]]; then echo true; else echo false; fi
}
settled() { # waits for the stand-in server of the run and its keeper to exit; then as gone
  local pid keeper rest
  fields "$FAKE_OUT/server" pid keeper rest
  [[ -n $pid && -n $keeper ]] || { echo false; return; }
  until ended "$pid" && ended "$keeper"; do sleep 0.05; done
  gone
}

url='' store='' where='' pid='' sid='' pgid='' rest='' keeper='' # fields sets these
# shellcheck disable=SC2016 # COMMAND's shell expands these, not this one.
run status CLICKHOUSE="$work/bin/fake-clickhouse" -- bash -c 'echo "$ACTIVITY_TEST_CLICKHOUSE_URL $ACTIVITY_TEST_STORE_URL $PWD" >"$FAKE_OUT/env"; exit 7'
check "COMMAND's exit status is the script's" "$(is "$status" 7)"
fields "$FAKE_OUT/env" url store where
check "COMMAND gets the server's URL for both variables" \
  "$( [[ $url == http://127.0.0.1:*/ && $store == "$url" ]] && echo true || echo false)"
check "COMMAND runs in packages/activity" "$(is "$where" "$tree/packages/activity")"
check "the server stops and its data goes" "$(gone)"
script_pid=${groups[-1]}
fields "$FAKE_OUT/server" pid sid pgid rest
check "the server has a pid" "$( [[ -n $pid ]] && echo true || echo false)"
check "the server runs in a session and process group apart from the script's" \
  "$( [[ -n $sid && $pgid == "$sid" && $sid != "$script_pid" ]] && echo true || echo false)"
check "and its keeper, not the server, leads them" "$( [[ -n $sid && $sid != "$pid" ]] && echo true || echo false)"

run path CLICKHOUSE="$work/bin/fake-clickhouse" -- true
check "a path in CLICKHOUSE runs" "$(is "$status" 0)"
run name CLICKHOUSE=fake-clickhouse -- true
check "a name in CLICKHOUSE is looked up on PATH" "$(is "$status" 0)"
run unknown CLICKHOUSE=no-such-clickhouse -- true
check "a name that is not on PATH exits 2" "$(is "$status" 2)"
check "and says so" "$(contains "$(cat -- "$FAKE_OUT/stderr")" "no no-such-clickhouse on PATH")"

# A PATH with what the script runs before its check for setpriv, and no setpriv.
mkdir -p "$work/nosetpriv"
for tool in bash env python3 dirname; do ln -s -- "$(type -P "$tool")" "$work/nosetpriv/$tool"; done
run nosetpriv PATH="$work/nosetpriv" CLICKHOUSE="$work/bin/fake-clickhouse" -- true
check "a PATH without setpriv exits 2" "$(is "$status" 2)"
check "and says so, and leaves no directory" "$(
  [[ $(cat -- "$FAKE_OUT/stderr") == *"no setpriv on PATH"* &&
    -z $(find "$work/tmp" -maxdepth 1 -name 'activity-clickhouse.*') ]] && echo true || echo false)"

# shellcheck disable=SC2016 # COMMAND's shell expands this, not this one.
run early FAKE_EXIT_BEFORE_READY=1 CLICKHOUSE="$work/bin/fake-clickhouse" -- bash -c ': >"$FAKE_OUT/ran"'
err=$(cat -- "$FAKE_OUT/stderr")
check "a server that exits before it answers fails the script with 1" "$(is "$status" 1)"
check "and the script gives the server's exit status" "$(contains "$err" "exited with status 5 before it answered")"
check "and the last lines of the server's error log" \
  "$( [[ $err == *"error line 25"* && $err != *"error line 05"* ]] && echo true || echo false)"
check "and the script does not wait for its deadline" "$( [[ $err != *"did not answer"* ]] && echo true || echo false)"
check "and COMMAND does not run" "$( [[ ! -e $FAKE_OUT/ran ]] && echo true || echo false)"
check "and the server's data goes" "$(gone)"

start term TERM pid
check "SIGTERM to the script gives COMMAND's status" "$(is "$status" 3)"
check "COMMAND gets SIGTERM while the server still answers" "$(is "$(cat -- "$FAKE_OUT/at-term")" Ok.)"
check "the server stops after SIGTERM" "$(gone)"

start terminal INT group
check "a terminal's Ctrl-C gives COMMAND's status" "$(is "$status" 3)"
check "COMMAND gets SIGTERM while the server still answers after a terminal's Ctrl-C" \
  "$(is "$(cat -- "$FAKE_OUT/at-term")" Ok.)"
check "the terminal's SIGINT does not reach the server" "$(is "$(cat -- "$FAKE_OUT/server-signal" 2>/dev/null || true)" SIGTERM)"
check "the server stops after a terminal's Ctrl-C" "$(gone)"

# The script's trap, after it sends SIGTERM, waits until COMMAND has exited and bash has reaped it,
# so the script's loop looks only after that.
cat >"$work/slow-kill" <<'SH'
kill() {
  command kill "$@"
  local sent=$?
  if [[ $1 == -TERM ]]; then
    while command kill -0 "$2" 2>/dev/null; do :; done
  fi
  return "$sent"
}
SH
start race TERM pid BASH_ENV="$work/slow-kill"
check "COMMAND's status holds when it exits before the script's loop looks" "$(is "$status" 3)"

# What `timeout -k` or a supervisor's escalation sends: the script cannot stop the server or remove
# its directory, so its keeper does both.
start killed KILL group
check "a SIGKILL to the script's group gives 137" "$(is "$status" 137)"
check "the server stops after a SIGKILL to the script's group, and its data goes" "$(settled)"

# A SIGKILL while the script starts its keeper. The test holds the keeper at one of two points, kills
# the script's group there, and then lets the keeper go on: before setpriv sets the keeper's pdeath
# signal (a setpriv first on PATH holds the keeper's start), and after it, before the keeper traps
# that signal (a BASH_ENV file holds the keeper's bash). The hold writes the keeper's pid and its
# directory, and waits for the test's go file.
mkdir -p "$work/hold"
cat >"$work/hold/setpriv" <<'SH'
#!/usr/bin/env bash
# The first setpriv of a run starts the keeper; a later one starts the server and does not wait.
if mkdir -- "$FAKE_OUT/held" 2>/dev/null; then
  echo "$$ $PWD" >"$FAKE_OUT/keeper"
  until [[ -e $FAKE_OUT/go ]]; do sleep 0.05; done
fi
exec "$REAL_SETPRIV" "$@"
SH
chmod +x "$work/hold/setpriv"
cat >"$work/hold-keeper" <<'SH'
if [[ $0 == keeper ]] && mkdir -- "$FAKE_OUT/held" 2>/dev/null; then
  echo "$$ $PWD" >"$FAKE_OUT/keeper"
  until [[ -e $FAKE_OUT/go ]]; do sleep 0.05; done
fi
SH
held() { # NAME [ENV...]: as above; sets status, and keeper and where from the hold's file
  local name=$1
  shift
  FAKE_OUT=$work/$name
  mkdir -p -- "$FAKE_OUT"
  env FAKE_OUT="$FAKE_OUT" CLICKHOUSE="$work/bin/fake-clickhouse" "$@" python3 -c "$session" "$script" true \
    >"$FAKE_OUT/stdout" 2>"$FAKE_OUT/stderr" &
  local pid=$!
  groups+=("$pid")
  until [[ -s $FAKE_OUT/keeper ]] || ended "$pid"; do sleep 0.05; done
  kill -KILL -- "-$pid" 2>/dev/null || true
  reap "$pid"
  : >"$FAKE_OUT/go"
  fields "$FAKE_OUT/keeper" keeper where
  # The keeper ends, or it starts a server, which writes its file.
  until [[ -z $keeper ]] || ended "$keeper" || [[ -e $FAKE_OUT/server ]]; do sleep 0.05; done
}
kept() { # the held keeper has ended, started no server, and removed its directory
  if [[ -n $keeper && -n $where ]] && ended "$keeper" && [[ ! -e $FAKE_OUT/server && ! -e $where ]]; then
    echo true
  else
    echo false
  fi
}
held held-setpriv PATH="$work/hold:$PATH" REAL_SETPRIV="$(type -P setpriv)"
check "a SIGKILL to the script before setpriv sets the keeper's signal gives 137" "$(is "$status" 137)"
check "and the keeper starts no server and removes the directory" "$(kept)"
held held-trap BASH_ENV="$work/hold-keeper"
check "a SIGKILL to the script before the keeper traps its signal gives 137" "$(is "$status" 137)"
check "and the keeper starts no server and removes the directory" "$(kept)"

# A server that ignores SIGTERM: the script waits for it to stop. The test sends the script SIGNAL
# once the server has got its SIGTERM, or the script has ended.
ignored() { # NAME SIGNAL TARGET: as start, with the stand-in that ignores SIGTERM and COMMAND true
  local name=$1 signal=$2 target=$3
  FAKE_OUT=$work/$name
  mkdir -p -- "$FAKE_OUT"
  env FAKE_OUT="$FAKE_OUT" FAKE_IGNORE_TERM=1 CLICKHOUSE="$work/bin/fake-clickhouse" python3 -c "$session" "$script" \
    true >"$FAKE_OUT/stdout" 2>"$FAKE_OUT/stderr" &
  local pid=$!
  groups+=("$pid")
  until [[ -s $FAKE_OUT/server-signal ]] || ended "$pid"; do sleep 0.05; done
  if [[ $target == group ]]; then kill "-$signal" -- "-$pid" 2>/dev/null || true; else kill "-$signal" "$pid" 2>/dev/null || true; fi
  reap "$pid"
}
for signal in TERM INT HUP; do
  ignored "ignored-$signal" "$signal" pid
  check "SIG$signal while the script stops a server that ignores SIGTERM ends it with COMMAND's status" \
    "$(is "$status" 0)"
  check "and that server is gone, with its data" "$(gone)"
done
for target in pid group; do
  ignored "ignored-kill-$target" KILL "$target"
  check "a SIGKILL to the script ($target) while it stops a server that ignores SIGTERM gives 137" \
    "$(is "$status" 137)"
  check "and the keeper kills that server and removes its data" "$(settled)"
done

summary "scripts/test-clickhouse.sh"
