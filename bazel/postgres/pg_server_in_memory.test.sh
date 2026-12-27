#!/usr/bin/env bash
set -euo pipefail

# shellcheck source=bazel/sh/test-lib.sh
. bazel/sh/test-lib.sh

launcher=$PWD/bazel/postgres/pg_server_in_memory.sh
work=$(mktemp -d "${TEST_TMPDIR:?}/in-memory.XXXXXX")
in_memory=$(mktemp -d /dev/shm/pg-server-in-memory-test.XXXXXX)
launchers=()
finish() {
  local pid
  for pid in "${launchers[@]}"; do
    kill -TERM "$pid" 2>/dev/null && wait "$pid" || true
  done
  rm -rf -- "$work" "$in_memory"
}
trap finish EXIT

cat >"$work/server" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
echo "server on $PORT" >>"$TEST_UNDECLARED_OUTPUTS_DIR/postgres-$PORT.log"
echo data >"$TEST_TMPDIR/pg-$PORT"
[[ -z ${GROW_MIB:-} ]] || head -c "${GROW_MIB}M" /dev/zero >"$TEST_TMPDIR/pg-$PORT.grown"
echo "$$ $TEST_TMPDIR" >"$WHERE.new"
mv -- "$WHERE.new" "$WHERE"
exec sleep 600
SH
mkdir "$work/bin"
cat >"$work/bin/stat" <<'SH'
#!/usr/bin/env bash
if [[ ${*: -1} == "$ON_DISK" ]]; then
  echo ext2/ext3
else
  PATH=${PATH#*:} exec stat "$@"
fi
SH
cat >"$work/bin/setpriv" <<'SH'
#!/usr/bin/env bash
if [[ -n ${OUTLIVE_LAUNCHER:-} ]]; then
  echo "$$ $TEST_TMPDIR" >"$WHERE.new"
  mv -- "$WHERE.new" "$WHERE"
  while kill -0 "$PPID" 2>/dev/null; do sleep 0.05; done
fi
PATH=${PATH#*:} exec setpriv "$@"
SH
chmod +x "$work/server" "$work/bin/stat" "$work/bin/setpriv"

port=0
start() {
  local name=$1 mib=$2 own=${3:-$work/$1/tmp}
  port=$((port + 1))
  mkdir -p -- "$work/$name/tmp" "$work/$name/outputs"
  env PATH="$work/bin:$PATH" ON_DISK="$work/$name/tmp" WHERE="$work/$name/where" TEST_SIZE="${size:-small}" \
    PORT=$port PG_SHM_MIB="$mib" PG_SERVER=server RUNFILES_DIR="$work" \
    TEST_TMPDIR="$own" TEST_UNDECLARED_OUTPUTS_DIR="$work/$name/outputs" \
    "$launcher" 2>"$work/$name/stderr" &
  launched=$!
  launchers+=("$launched")
  until [[ -e $work/$name/where ]]; do
    if ! kill -0 "$launched" 2>/dev/null; then
      cat -- "$work/$name/stderr" >&2
      exit 1
    fi
    sleep 0.05
  done
  read -r server directory <"$work/$name/where"
}
absent() { [[ ! -e $1 ]] && echo true || echo false; }

start no-room 1000000000
check "without room for it, the server keeps its files in the test's directory" \
  "$(is "$directory" "$work/no-room/tmp")"
check "and one line says why" "$(is "$(grep -c "using the test's directory: " "$work/no-room/stderr")" 1)"

start own-memory 1 "$in_memory"
check "a test directory in memory keeps the server's files" "$(is "$directory" "$in_memory")"

size=medium start larger-test 1
check "a larger test's server keeps its files in the test's directory" "$(is "$directory" "$work/larger-test/tmp")"

start running 1
running=$directory/pg-$port
check "with room, the server's files are in /dev/shm" "$([[ $running == /dev/shm/* ]] && echo true || echo false)"

start over-half $(($(stat -f -c '%b * %S' /dev/shm) / 2097152 + 1))
check "a server that runs keeps its room, used or not" "$(is "$directory" "$work/over-half/tmp")"

start stopped 1
kill -TERM "$launched"
wait "$launched" || true
check "a stopped server's files are gone" "$(absent "$directory")"
check "and its log is in the test's outputs" "$(is "$(cat -- "$work/stopped/outputs/postgres-$port.log")" "PostgreSQL: using memory: $directory"$'\n'"server on $port")"

start killed-server 1
kill -KILL "$server"
wait "$launched" || true
check "a killed server's files are gone" "$(absent "$directory")"

GROW_MIB=3 start outgrown 2
timeout 10 tail -f --pid="$launched" /dev/null || true
check "a server that outgrows its room is stopped" "$(kill -0 "$launched" 2>/dev/null && echo false || echo true)"
check "and one line names the room and what to change" \
  "$(is "$(grep -c 'stopped: its files take 4 MiB of .*, over the 2 MiB of room .*_SHM_MIB' "$work/outgrown/stderr")" 1)"
check "and its files are gone" "$(absent "$directory")"

OUTLIVE_LAUNCHER=yes start killed-early 1
kill -KILL "$launched"
wait "$launched" || true
if flock -w 10 "$directory" true; then
  ended=true
else
  ended=false
  kill -KILL "$server"
fi
check "a server whose launcher died before it could set the death signal ends too" "$ended"

start killed-launcher 1
left=$directory
kill -KILL "$launched"
wait "$launched" || true
check "a killed launcher's server ends" "$(flock -w 10 "$left" true && echo true || echo false)"
start next 1
check "and the next server removes its files" "$(absent "$left")"

check "a server that runs keeps its files" "$([[ -e $running ]] && echo true || echo false)"

summary "pg_server_in_memory.sh falls back to disk and leaves nothing in memory"
