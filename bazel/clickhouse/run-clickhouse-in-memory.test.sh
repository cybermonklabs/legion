#!/usr/bin/env bash
set -euo pipefail

# shellcheck source=bazel/sh/test-lib.sh
. bazel/sh/test-lib.sh

launcher=$PWD/bazel/clickhouse/run-clickhouse-in-memory.sh
work=$(mktemp -d "${TEST_TMPDIR:?}/in-memory.XXXXXX")
shm=$(mktemp -d /dev/shm/run-clickhouse-in-memory-test.XXXXXX)
mkdir "$shm/own-memory"
launchers=()
outlived=()
finish() {
  local pid
  for pid in "${launchers[@]}"; do
    kill -TERM "$pid" 2>/dev/null && wait "$pid" || true
  done
  kill -KILL "${outlived[@]}" 2>/dev/null || true
  rm -rf -- "$work" "$shm"
}
trap finish EXIT

cat >"$work/launcher" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
(
  for fd in /proc/self/fd/*; do
    fd=${fd##*/}
    ((fd <= 2)) || eval "exec $fd>&-"
  done
  exec sleep 600
) &
trap 'kill -KILL "$!"; exit 143' TERM
echo data >"${CLICKHOUSE_RUNTIME_DIR:-$TEST_TMPDIR}/data"
echo "$$ $! ${CLICKHOUSE_RUNTIME_DIR:-$TEST_TMPDIR}" >"$WHERE.new"
mv -- "$WHERE.new" "$WHERE"
wait "$!"
SH
mkdir "$work/bin"
cat >"$work/bin/stat" <<'SH'
#!/usr/bin/env bash
if [[ ${*: -1} == "$ON_DISK" ]]; then
  echo ext2/ext3
elif [[ $* == *%a* ]]; then
  echo "25600 ${FREE_BLOCKS:-25600} 4096"
else
  PATH=${PATH#*:} exec stat "$@"
fi
SH
chmod +x "$work/launcher" "$work/bin/stat"

start() {
  local name=$1 mib=$2 own=${3:-$work/$1/tmp}
  mkdir -p -- "$work/$name/tmp"
  env PATH="$work/bin:$PATH" ON_DISK="$work/$name/tmp" WHERE="$work/$name/where" CLICKHOUSE_SHM="$shm" \
    CLICKHOUSE_SHM_MIB="$mib" CLICKHOUSE_LAUNCHER=launcher RUNFILES_DIR="$work" TEST_TMPDIR="$own" \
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
  read -r inner server directory <"$work/$name/where"
}
absent() { [[ ! -e $1 ]] && echo true || echo false; }
present() { [[ -e $1/data ]] && echo true || echo false; }

start no-room 101
check "without room for it, the server keeps its files in the test's directory" "$(is "$directory" "$work/no-room/tmp")"
check "and one line says why" "$(is "$(grep -c 'using disk: ' "$work/no-room/stderr")" 1)"

FREE_BLOCKS=0 start full 1
check "memory that others have filled is no room" "$(is "$directory" "$work/full/tmp")"

start own-memory 1 "$shm/own-memory"
check "a test directory in memory keeps the server's files" "$(is "$directory" "$shm/own-memory")"

start running 1
running=$directory
check "with room, the server's files are in /dev/shm" "$([[ $running == "$shm"/* ]] && echo true || echo false)"

start most 60
most=$directory most_launcher=$launched
check "beside it, a server that needs most of the rest gets it" "$([[ $most == "$shm"/* ]] && echo true || echo false)"
start too-much 60
check "the room of the servers that run is taken, used or not" "$(is "$directory" "$work/too-much/tmp")"

kill -TERM "$most_launcher"
wait "$most_launcher" || true
check "a stopped server's files are gone" "$(absent "$most")"

start killed-server 1
kill -KILL "$server"
wait "$launched" || true
check "a killed server's files are gone" "$(absent "$directory")"

start killed-launcher 1
left=$directory outlived=("$inner" "$server")
kill -KILL "$launched"
wait "$launched" || true
start beside-it 1
check "a server that outlives this launcher keeps its files" "$(present "$left")"
kill -KILL "${outlived[@]}"
until ! kill -0 "${outlived[@]}" 2>/dev/null; do sleep 0.05; done
start after-it 1
check "once it has ended, the next server removes them" "$(absent "$left")"

check "a server that runs keeps its files" "$(present "$running")"

summary "run-clickhouse-in-memory.sh falls back to disk, and removes only what no server uses"
