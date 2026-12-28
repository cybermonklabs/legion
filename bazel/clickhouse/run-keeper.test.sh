#!/usr/bin/env bash
set -euo pipefail

# shellcheck source=bazel/sh/test-lib.sh
. bazel/sh/test-lib.sh

work=$(mktemp -d "${TEST_TMPDIR:?}/keeper.XXXXXX")
shm=$(mktemp -d /dev/shm/run-keeper-test.XXXXXX)
running=()
finish() {
  kill -KILL "${running[@]}" 2>/dev/null || true
  wait
  rm -rf -- "$work" "$shm"
}
trap finish EXIT
cp bazel/clickhouse/run-clickhouse.sh bazel/clickhouse/run-clickhouse-in-memory.sh bazel/clickhouse/run-keeper.sh "$work"
: >"$work/config.xml"

cat >"$work/clickhouse" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
for fd in /proc/self/fd/*; do
  fd=${fd##*/}
  ((fd <= 2)) || eval "exec $fd>&-"
done
files=$CLICKHOUSE_KEEPER_LOG
[[ $1 == keeper ]] || files=${CLICKHOUSE_DATA%/}
mkdir -p "$files"
echo started >>"$files/starts"
echo "$$ $files" >"$WHERE.new"
mv -- "$WHERE.new" "$WHERE"
exec sleep 600
SH
chmod +x "$work/clickhouse"
cat >"$work/stand-ins" <<'SH'
stat() {
  if [[ ${*: -1} == "$TEST_TMPDIR" ]]; then
    echo ext2/ext3
  elif [[ $* == *%a* ]]; then
    echo "25600 * 4096"
  else
    command stat "$@"
  fi
}
SH

launch() {
  local test=$1 name=$2
  shift 2
  mkdir -p -- "$work/$test"
  rm -f -- "$work/$test/$name.where"
  env BASH_ENV="$work/stand-ins" RUNFILES_DIR="$work" TEST_TMPDIR="$work/$test" WHERE="$work/$test/$name.where" \
    CLICKHOUSE=clickhouse CLICKHOUSE_KEEPER_PORT=9001 KEEPER_CONFIG=config.xml CLICKHOUSE_CONFIG=config.xml CLICKHOUSE_BASE_USERS=config.xml \
    CLICKHOUSE_FIXTURE_CONFIG=config.xml CLICKHOUSE_FIXTURE_USERS=config.xml CLICKHOUSE_FIXTURE_REPLICA=config.xml "$@" 2>>"$work/$test/stderr" &
  launched=$!
  running+=("$launched")
  until [[ -e $work/$test/$name.where ]]; do
    if ! kill -0 "$launched" 2>/dev/null; then
      cat -- "$work/$test/stderr" >&2
      exit 1
    fi
    sleep 0.05
  done
  read -r server files <"$work/$test/$name.where"
  running+=("$server")
}
keeper() {
  launch "$1" keeper CLICKHOUSE_SHM="$shm" CLICKHOUSE_SHM_MIB="$2" CLICKHOUSE_LAUNCHER=run-keeper.sh "$work/run-clickhouse-in-memory.sh"
  keeper=$launched keeper_server=$server room=${files%/*}
}
replica() { launch "$1" "$2" CLICKHOUSE_HTTP_PORT="$3" LEGION_REPLICA="$2" "$work/run-clickhouse.sh"; }
starts() { wc -l <"$1/starts"; }
absent() { [[ ! -e $1 ]] && echo true || echo false; }

keeper room 48
check "with room, the Keeper's files are in /dev/shm" "$([[ $room == "$shm"/*/48.* ]] && echo true || echo false)"
replica room clickhouse-1 8001
one=$files
check "a replica's files are in the Keeper's directory" "$(is "$one" "$room/clickhouse-1/data")"
replica room clickhouse-2 8002
two=$files two_server=$server
check "and the other replica's beside them" "$(is "$two" "$room/clickhouse-2/data")"
check "a replica's launcher becomes the server, which a test's signal has to reach" "$(is "$launched" "$two_server")"

for signal in TERM KILL; do
  kill "-$signal" "$two_server"
  wait "$launched" || true
  before=$(starts "$two")
  replica room clickhouse-2 8002
  two_server=$server
  check "a replica that got SIG$signal finds its files when it starts again" "$(is "$files $(starts "$files")" "$two $((before + 1))")"
done
check "and the other replica keeps its own" "$(is "$(starts "$one")" 1)"

kill -TERM "$keeper"
status=0
wait "$keeper" || status=$?
check "a Keeper that is stopped ends as stopped" "$(is "$status" 143)"
check "with its server" "$(kill -0 "$keeper_server" 2>/dev/null && echo false || echo true)"
check "and with every file of the three" "$(absent "$room")"

keeper killed 48
left=$room
replica killed clickhouse-1 8001
launcher=$(ps -o ppid= -p "$keeper_server" | tr -d ' ')
kill -KILL "$keeper" "$launcher" "$keeper_server" "$server"
wait "$keeper" "$launched" || true
until ! kill -0 "$launcher" "$keeper_server" 2>/dev/null; do sleep 0.05; done
check "a Keeper whose launchers are killed leaves its directory with the replicas' files" "$(is "$(starts "$left/clickhouse-1/data")" 1)"
keeper next 48
check "the next one removes it" "$(absent "$left")"

keeper no-room 101
check "without room, the Keeper's files are in the test's directory" "$([[ $room == "$work"/no-room/* ]] && echo true || echo false)"
replica no-room clickhouse-1 8001
check "and so are the replica's" "$(is "$files" "$room/clickhouse-1/data")"

summary "the two replicas and their Keeper share one directory, which outlives a replica and ends with the Keeper"
