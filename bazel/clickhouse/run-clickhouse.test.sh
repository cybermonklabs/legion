#!/usr/bin/env bash
set -euo pipefail

. bazel/sh/test-lib.sh

work=$(mktemp -d "${TEST_TMPDIR:?}/read.XXXXXX")
export RUNFILES_DIR=$work TEST_TMPDIR=$work PATH="$work:$PATH"
export CLICKHOUSE=clickhouse CLICKHOUSE_HTTP_PORT=8000 LEGION_REPLICA=''
export CLICKHOUSE_CONFIG=config CLICKHOUSE_BASE_USERS=config CLICKHOUSE_FIXTURE_CONFIG=config CLICKHOUSE_FIXTURE_USERS=config
export CLICKHOUSE_STATE=backup CLICKHOUSE_STATE_TOOL=restore
touch "$work/config"
mkdir "$work/backup" "$work/reads"
cat > "$work/program" <<'SH'
#!/usr/bin/env bash
set -eu
[[ $* == 'server --config-file=config.xml' ]]
find "$TEST_TMPDIR/reads" -type f -printf '%f\n' | sort -n > "$TEST_TMPDIR/at-start"
exit "${SERVER_EXIT:-0}"
SH
truncate -s $((31 * 1024 * 1024 + 1)) "$work/program"
ln -s program "$work/clickhouse"
cat > "$work/dd" <<'SH'
#!/usr/bin/env bash
set -eu
[[ $1 == "if=$TEST_TMPDIR/clickhouse" && $2 == of=/dev/null && $3 == bs=1M && $5 == count=2 && $6 == status=none ]]
touch "$TEST_TMPDIR/reads/${4#skip=}"
case ${READER_TEST:-} in
  fail) [[ $4 != skip=0 ]] || exit 5 ;;
  stall)
    trap '' TERM
    : >"$TEST_TMPDIR/started-$CLICKHOUSE_HTTP_PORT/${4#skip=}"
    exec sleep 15
    ;;
esac
SH
cat > "$work/restore" <<'SH'
#!/usr/bin/env bash
exit "${RESTORE_EXIT:-0}"
SH
chmod +x "$work/program" "$work/dd" "$work/restore"

launch() { bash bazel/clickhouse/run-clickhouse.sh; }
launch
check 'the launcher reads all 16 ranges of the symlink target before starting the server' "$(is "$(cat "$work/at-start")" "$(seq 0 2 30)")"
check 'the first start still restores the store' "$(is "$(test -f "$work/clickhouse-8000/.restored" && echo yes)" yes)"
find "$work/reads" -type f -delete
launch
check 'restart does not read again' "$(is "$(cat "$work/at-start")" '')"
CLICKHOUSE_HTTP_PORT=8001 CLICKHOUSE_STATE='' launch
check 'the launcher leaves empty servers alone' "$(is "$(cat "$work/at-start")" '')"
status=0
CLICKHOUSE_HTTP_PORT=8002 RESTORE_EXIT=23 launch || status=$?
check 'a failed restore still fails the launch' "$(is "$status" 1)"
check 'a failed restore does not mark the server ready' "$(is "$(test ! -f "$work/clickhouse-8002/.restored" && echo yes)" yes)"
status=0
CLICKHOUSE_HTTP_PORT=8003 SERVER_EXIT=29 launch || status=$?
check 'the launcher returns the server exit code' "$(is "$status" 29)"
warning='ClickHouse: could not finish reading the server program before startup'
READER_TEST=fail CLICKHOUSE_HTTP_PORT=8004 launch 2>"$work/warning"
check 'one failed reader warns but does not prevent restore' "$(is "$(grep -Fxq "$warning" "$work/warning" && test -f "$work/clickhouse-8004/.restored" && echo yes)" yes)"
cat > "$work/stat" <<'SH'
#!/usr/bin/env bash
exit 5
SH
chmod +x "$work/stat"
status=0
CLICKHOUSE_HTTP_PORT=8005 SERVER_EXIT=29 launch 2>/dev/full || status=$?
check 'a failed warning write preserves the server exit and the restore' "$(is "$(test "$status" = 29 && test -f "$work/clickhouse-8005/.restored" && echo yes)" yes)"
rm "$work/stat"
mkdir "$work/started-8006" "$work/started-8007" "$work/started-8008"
READER_TEST=stall CLICKHOUSE_HTTP_PORT=8007 SERVER_EXIT=29 bash bazel/clickhouse/run-clickhouse.sh 2> >(true) &
broken_pipe=$!
(
  flock -x 9
  timeout() { LC_ALL=C exec timeout --verbose "$@"; }
  export -f timeout
  READER_TEST=stall CLICKHOUSE_HTTP_PORT=8008 exec bash bazel/clickhouse/run-clickhouse.sh
) 9>"$work/stop-lock" 2>"$work/stopped" &
stopped=$!
for ((attempt = 0; attempt < 100; attempt++)); do
  [[ $(find "$work/started-8008" -type f | wc -l) == 16 ]] && break
  sleep 0.05
done
check 'the launcher has 16 active readers when it is stopped' "$(is "$(find "$work/started-8008" -type f | wc -l)" 16)"
kill -TERM "$stopped"
status=0
wait "$stopped" || status=$?
check 'stopping the launcher skips restore and returns 143' "$(is "$(test "$status" = 143 && test ! -f "$work/clickhouse-8008/.restored" && echo yes)" yes)"
check 'stopping the launcher also stops the readers' "$(is "$(flock -n "$work/stop-lock" true && echo yes)" yes)"
check 'stopping the launcher reaps the readers before the fallback kills the whole group' "$(
  is "$(grep -Fq 'sending signal TERM ' "$work/stopped" && ! grep -Fq 'sending signal KILL ' "$work/stopped" && echo yes)" yes
)"
status=0
wait "$broken_pipe" || status=$?
check 'a timeout with a closed stderr pipe still restores and returns the server exit' "$(is "$(test "$status" = 29 && test -f "$work/clickhouse-8007/.restored" && echo yes)" yes)"
(
  flock -x 9
  READER_TEST=stall CLICKHOUSE_HTTP_PORT=8006 launch
) 9>"$work/lock" 2>"$work/timeout-warning"
check 'all readers entered the real timeout' "$(is "$(find "$work/started-8006" -type f | wc -l)" 16)"
check 'a timeout warns and still restores the store' "$(is "$(grep -Fxq "$warning" "$work/timeout-warning" && test -f "$work/clickhouse-8006/.restored" && echo yes)" yes)"
check 'readers that ignore TERM release the inherited lock' "$(is "$(flock -n "$work/lock" true && echo yes)" yes)"
summary 'ClickHouse starts with its program in memory and keeps its readiness checks'
