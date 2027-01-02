#!/usr/bin/env bash
set -euo pipefail

# shellcheck source=bazel/sh/test-lib.sh
. bazel/sh/test-lib.sh

launcher=$PWD/bazel/postgres/pg_server_in_memory.sh
work=$(mktemp -d "${TEST_TMPDIR:?}/in-memory.XXXXXX")
in_memory=$(mktemp -d /dev/shm/pg-server-in-memory-test.XXXXXX)
servers=$in_memory/legion-test-servers-$UID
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
echo "server on $PORT with $*" >>"$TEST_UNDECLARED_OUTPUTS_DIR/postgres-$PORT.log"
echo data >"$TEST_TMPDIR/pg-$PORT"
[[ -z ${GROW_MIB:-} ]] || head -c "${GROW_MIB}M" /dev/zero >"$TEST_TMPDIR/pg-$PORT.grown"
echo "$$ $TEST_TMPDIR" >"$WHERE.new"
mv -- "$WHERE.new" "$WHERE"
exec sleep 600
SH
mkdir "$work/bin"
cat >"$work/bin/du" <<'SH'
#!/usr/bin/env bash
PATH=${PATH#*:} du "$@"
[[ -z ${DELETED_MEANWHILE:-} ]] || rm -f -- "$DELETED_MEANWHILE"
SH
cat >"$work/bin/stat" <<'SH'
#!/usr/bin/env bash
case "${*: -1} $*" in
  "$ON_DISK "*) echo ext2/ext3 ;;
  *%a*)
    if [[ ${FAIL_FREE_STAT:-} == first || ( ${FAIL_FREE_STAT:-} == second && -e $WHERE.free-stat ) ]]; then
      echo 'stat: injected free-space failure' >&2
      exit 1
    fi
    [[ ${FAIL_FREE_STAT:-} != second ]] || touch -- "$WHERE.free-stat"
    echo "$((TOTAL_MIB - $(PATH=${PATH#*:} du -sm -- "${*: -1}" | cut -f 1))) * 1048576"
    ;;
  *) PATH=${PATH#*:} exec stat "$@" ;;
esac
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
chmod +x "$work/server" "$work/bin/du" "$work/bin/stat" "$work/bin/setpriv"

port=0
start() {
  local name=$1 mib=$2 own=${3:-$work/$1/tmp}
  port=$((port + 1))
  mkdir -p -- "$work/$name/tmp" "$work/$name/outputs"
  env PATH="$work/bin:$PATH" ON_DISK="$work/$name/tmp" WHERE="$work/$name/where" TEST_SIZE="${size:-small}" \
    TOTAL_MIB="${total:-1000}" PORT=$port PG_SHM="$in_memory" PG_SHM_MIB="$mib" PG_SHM_MEDIUM_MIB="${medium:-}" \
    PG_SERVER=server RUNFILES_DIR="$work" \
    TEST_TMPDIR="$own" TEST_UNDECLARED_OUTPUTS_DIR="$work/$name/outputs" \
    "$launcher" -c max_connections=9 2>"$work/$name/stderr" &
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
within() { [[ $1 == "$servers/$2."* ]] && echo true || echo false; }
hold() {
  mkdir -- "$servers/$1"
  flock --no-fork "$servers/$1" sleep 600 &
  held=$!
  launchers+=("$held")
  while flock -n "$servers/$1" true; do sleep 0.05; done
}

start action-directory ""
check "a server without a reservation keeps its files in the test's directory even with memory available" \
  "$(is "$directory" "$work/action-directory/tmp")"

start no-room 1001
check "without room for it, the server keeps its files in the test's directory" \
  "$(is "$directory" "$work/no-room/tmp")"
check "and one line says why" "$(is "$(grep -c "using the test's directory: " "$work/no-room/stderr")" 1)"

for reading in first second; do
  name=$reading-free-stat-fails
  FAIL_FREE_STAT=$reading start "$name" 1
  check "if the $reading free-space read fails, the server keeps its files in the test's directory" \
    "$(is "$directory" "$work/$name/tmp")"
  check "and logs the failed free-space read" \
    "$(is "$(grep -c "using the test's directory: cannot read free space" "$work/$name/stderr")" 1)"
  check "and releases the reservation gate" "$(flock -n "$servers" true && echo true || echo false)"
done

start own-memory 1 "$in_memory"
check "a test directory in memory keeps the server's files" "$(is "$directory" "$in_memory")"

size=medium start larger-test 1
check "a larger test's server keeps its files in the test's directory" "$(is "$directory" "$work/larger-test/tmp")"
check "and says that its server names no medium_shm_mib" "$(is "$(grep -c 'names no medium_shm_mib' "$work/larger-test/stderr")" 1)"
size=medium medium=30 start medium-test 1
check "a medium test's server that names medium_shm_mib keeps its files in memory, in a directory that names that reservation" "$(within "$directory" 30)"
kill -TERM "$launched"
wait "$launched" || true
size=medium medium=2000 start medium-no-room 1
check "without room for its medium reservation, it keeps them in the test's directory" "$(is "$directory" "$work/medium-no-room/tmp")"
size=large medium=30 start large-test 1
check "a large test's server keeps its files in the test's directory" "$(is "$directory" "$work/large-test/tmp")"

GROW_MIB=20 start past-its-room 12
past=$launched
total=40 start beside-past-its-room 25
check "what a server wrote past its reservation is no room for the next" "$(is "$directory" "$work/beside-past-its-room/tmp")"

GROW_MIB=3 start running 100
running=$directory/pg-$port
check "with room, the server's files are in memory, in a directory that names what it reserves" "$(within "$directory" 100)"

start beside 950
check "a server that runs keeps what it reserved, used or not" "$(is "$directory" "$work/beside/tmp")"

head -c 5M /dev/zero >"$in_memory/of-another-program"
total=222 start beside-other-files 100
check "beside another program's files, a second server has no room" "$(is "$directory" "$work/beside-other-files/tmp")"
DELETED_MEANWHILE=$in_memory/of-another-program total=222 start beside-deleted-files 100
check "nor where they are deleted while the launcher reads the sizes" "$(is "$directory" "$work/beside-deleted-files/tmp")"
total=222 start without-other-files 100
check "without them it has, and what the first server wrote counts once" "$(within "$directory" 100)"

hold unnumbered
hold 4032.x
total=4354 start beside-other-kind 100
check "beside a server of another kind, one server has room" "$(within "$directory" 100)"
total=4354 start too-many 100
check "and the next has none" "$(is "$directory" "$work/too-many/tmp")"
kill "$held"
wait "$held" || true
start after-other-kind 100
check "what the other server reserved is free once it ended" "$(within "$directory" 100)"
check "and its files are gone" "$(absent "$servers/4032.x")"
check "a held directory that names no number stays" "$([[ -e $servers/unnumbered ]] && echo true || echo false)"

start stopped 1
kill -TERM "$launched"
wait "$launched" || true
check "a stopped server's files are gone" "$(absent "$directory")"
check "and its log is in the test's outputs" "$(is "$(cat -- "$work/stopped/outputs/postgres-$port.log")" "PostgreSQL: using memory: $directory"$'\n'"server on $port with -c max_wal_size=128MB -c max_connections=9")"

start killed-server 1
kill -KILL "$server"
wait "$launched" || true
check "a killed server's files are gone" "$(absent "$directory")"

GROW_MIB=4 start runaway 2
timeout 10 tail -f --pid="$launched" /dev/null || true
check "a server whose files pass twice what it reserved is stopped" "$(kill -0 "$launched" 2>/dev/null && echo false || echo true)"
check "and one line names what it took, what it reserved and what to change" \
  "$(is "$(grep -c 'stopped: its files take 5 MiB of .*, over twice the 2 MiB .*shm_mib in' "$work/runaway/stderr")" 1)"
check "and its files are gone" "$(absent "$directory")"
check "a server that only takes more than it reserved runs on" "$(kill -0 "$past" 2>/dev/null && echo true || echo false)"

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
