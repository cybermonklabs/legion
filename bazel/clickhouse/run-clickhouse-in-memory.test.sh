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
chmod +x "$work/launcher"
cat >"$work/stand-ins" <<'SH'
stat() {
  local free
  if [[ ${*: -1} == "$ON_DISK" ]]; then
    echo ext2/ext3
  elif [[ $* == *%a* ]]; then
    read -r free <"$FREE_BLOCKS" || return 1
    [[ ! -e $FREE_BLOCKS.slow ]] || sleep 0.5
    echo "$free * 4096"
  else
    command stat "$@"
  fi
}
mktemp() {
  if [[ -e $FREE_BLOCKS.hold ]]; then
    : >"$FREE_BLOCKS.held"
    sleep 0.5
  fi
  command mktemp "$@"
}
du() {
  command du "$@"
  [[ ! -e $FREE_BLOCKS.after-du ]] || mv -- "$FREE_BLOCKS.after-du" "$FREE_BLOCKS"
  [[ ! -e $FREE_BLOCKS.stop-in-du ]] || kill -TERM $$
}
rm() {
  [[ ${*: -1} != *.stuck ]] || return 1
  command rm "$@"
  [[ ! -e $FREE_BLOCKS.after-rm ]] || mv -- "$FREE_BLOCKS.after-rm" "$FREE_BLOCKS"
}
if [[ -n ${STOP_AT_START:-} && $0 == */run-clickhouse-in-memory.sh ]]; then
  trap '[[ -z ${!:-} ]] || { trap - DEBUG; until [[ -e $WHERE ]]; do sleep 0.05; done; kill -TERM $$; }' DEBUG
fi
SH

launch() {
  local name=$1 mib=$2 own=${3:-$work/$1/tmp}
  mkdir -p -- "$work/$name/tmp"
  env BASH_ENV="$work/stand-ins" FREE_BLOCKS="$work/free-blocks" ON_DISK="$work/$name/tmp" WHERE="$work/$name/where" CLICKHOUSE_SHM="$shm" \
    CLICKHOUSE_SHM_MIB="$mib" CLICKHOUSE_LAUNCHER=launcher RUNFILES_DIR="$work" TEST_TMPDIR="$own" \
    "$launcher" 2>"$work/$name/stderr" &
  launched=$!
  launchers+=("$launched")
}
await() {
  local name=$1
  until [[ -e $work/$name/where ]]; do
    if ! kill -0 "$launched" 2>/dev/null; then
      cat -- "$work/$name/stderr" >&2
      exit 1
    fi
    sleep 0.05
  done
  read -r inner server directory <"$work/$name/where"
}
start() {
  launch "$@"
  await "$1"
}
stop() {
  kill -TERM "$@"
  wait "$@" || true
}
absent() { [[ ! -e $1 ]] && echo true || echo false; }
present() { [[ -e $1/data ]] && echo true || echo false; }
in_memory() { [[ $directory == "$shm"/* ]] && echo true || echo false; }
on_disk() { is "$directory" "$work/$1/tmp"; }

echo 25600 >"$work/free-blocks"
start no-room 101
check "without room for it, the server keeps its files in the test's directory" "$(on_disk no-room)"
check "and one line says why" "$(is "$(grep -c 'using disk: ' "$work/no-room/stderr")" 1)"

echo 0 >"$work/free-blocks"
start full 1
echo 25600 >"$work/free-blocks"
check "memory that others have filled is no room" "$(on_disk full)"

start own-memory 1 "$shm/own-memory"
check "a test directory in memory keeps the server's files" "$(is "$directory" "$shm/own-memory")"

start running 1
running=$directory
check "with room, the server's files are in /dev/shm" "$(in_memory)"

start most 60
most=$directory most_launcher=$launched
check "beside it, a server that needs most of the rest gets it" "$(in_memory)"
start too-much 60
check "the room of the servers that run is taken, used or not" "$(on_disk too-much)"

stop "$most_launcher"
check "a stopped server's files are gone" "$(absent "$most")"

touch "$work/free-blocks.slow"
launch together-1 60
launch together-2 60
await together-1
together=$(in_memory)
await together-2
rm "$work/free-blocks.slow"
check "of two servers that start together and do not both fit, one gets the room" "$([[ $together != "$(in_memory)" ]] && echo true || echo false)"
stop "${launchers[@]: -2}"

start filled 1
echo 0 >"$work/free-blocks"
stop "$launched"
echo 25600 >"$work/free-blocks"
check "a server that ends with the memory full says so" "$(contains "$(cat "$work/filled/stderr")" "ClickHouse: $shm has only 0 MiB free at this server's end")"
check "and one that ends with room left does not" "$(is "$(grep -c 'has only' "$work/most/stderr")" 0)"

touch "$work/free-blocks.hold"
launch stopped-early 1
until [[ -e $work/free-blocks.held ]]; do sleep 0.05; done
kill -TERM "$launched"
status=0
wait "$launched" || status=$?
rm "$work/free-blocks.hold"
check "a launcher that is stopped before its server starts ends as stopped" "$(is "$status" 143)"

STOP_AT_START=yes launch stopped-at-start 1
status=0
wait "$launched" || status=$?
read -r inner server directory <"$work/stopped-at-start/where"
check "a launcher that is stopped as its server starts ends as stopped" "$(is "$status" 143)"
check "and stops the server" "$(kill -0 "$inner" 2>/dev/null && echo false || echo true)"
outlived=("$inner" "$server")

strays=("$shm/legion-test-servers-$UID/stray" "$shm/legion-test-servers-$UID/a[\$(touch ran)].x")
mkdir -- "${strays[@]}"
exec {first}<"${strays[0]}" {second}<"${strays[1]}"
flock "$first"
flock "$second"
start beside-stray 1
check "a name that no launcher gave takes no room and runs nothing" "$([[ $directory == "$shm"/* && ! -e ran ]] && echo true || echo false)"
stop "$launched"
exec {first}<&- {second}<&-

foreign="$shm/legion-test-servers-$UID/60.other"
mkdir -- "$foreign"
exec {other}<"$foreign"
flock "$other"
start beside-foreign 60
check "a running server of another kind keeps its room" "$(on_disk beside-foreign)"
check "and its folder" "$([[ -d $foreign ]] && echo true || echo false)"
stop "$launched"
exec {other}<&-

beside() {
  local name=$1 room=$2 written=$3 free=$4 own=$5 shm=$shm/$1 folder
  folder="$shm/legion-test-servers-$UID/$room.other"
  mkdir -p -m 0700 -- "${folder%/*}"
  mkdir -- "$folder"
  exec {other}<"$folder"
  flock "$other"
  head -c "$((written * 1048576))" /dev/zero >"$folder/data"
  echo $((free * 256)) >"$work/free-blocks"
  start "$name" "$own"
  stop "$launched"
  echo 25600 >"$work/free-blocks"
  exec {other}<&-
}
beside half-filled 6 3 50 47
check "what a server wrote of its room is not counted twice" "$(in_memory)"
beside half-filled-no-more 6 3 50 48
check "and the rest of its room is counted" "$(on_disk half-filled-no-more)"
beside outgrown 1 3 50 51
check "a server that outgrew its room gives nothing back" "$(on_disk outgrown)"

echo $(((45 + 3) * 256)) >"$work/free-blocks.after-du"
beside deleted-between 6 3 45 45
check "what a server deletes between two readings is not counted twice" "$(on_disk deleted-between)"

mkdir "$shm/legion-test-servers-$UID/60.stuck"
start beside-stuck 60
check "a folder that cannot be removed takes its room, and ends no launcher" "$(on_disk beside-stuck)"
rmdir "$shm/legion-test-servers-$UID/60.stuck"

start unread 1
rm "$work/free-blocks"
stop "$launched"
check "a stopped server's files are gone, also where the free space cannot be read" "$(absent "$directory")"
start unreadable 1
check "and no room is taken then" "$(on_disk unreadable)"
echo 25600 >"$work/free-blocks"

start killed-server 1
touch "$work/free-blocks.stop-in-du"
kill -KILL "$server"
wait "$launched" || true
rm "$work/free-blocks.stop-in-du"
check "a killed server's files are gone, also where the launcher is stopped meanwhile" "$(absent "$directory")"

start killed-launcher 1
left=$directory left_running=("$inner" "$server")
outlived+=("${left_running[@]}")
kill -KILL "$launched"
wait "$launched" || true
start beside-it 1
check "a server that outlives this launcher keeps its files" "$(present "$left")"
kill -KILL "${left_running[@]}"
until ! kill -0 "${left_running[@]}" 2>/dev/null; do sleep 0.05; done
mv -- "$work/free-blocks" "$work/free-blocks.after-rm"
echo 0 >"$work/free-blocks"
start after-it 1
check "once it has ended, the next server removes them" "$(absent "$left")"
check "and can take the memory that they held" "$(in_memory)"

mv -- "$shm/legion-test-servers-$UID" "$shm/elsewhere"
ln -s elsewhere "$shm/legion-test-servers-$UID"
start behind-link 1
check "a directory that is a link is not used" "$(on_disk behind-link)"
rm -- "$shm/legion-test-servers-$UID"
mv -- "$shm/elsewhere" "$shm/legion-test-servers-$UID"

check "a server that runs keeps its files" "$(present "$running")"

summary "run-clickhouse-in-memory.sh falls back to disk, and removes only what no server uses"
