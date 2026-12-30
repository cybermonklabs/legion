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
cat > "$work/timeout" <<'SH'
#!/usr/bin/env bash
set -eu
[[ $1 == -k && $2 == 1s && $3 == 8s ]]
touch "$TEST_TMPDIR/interrupted"
exit 124
SH
chmod +x "$work/timeout"
CLICKHOUSE_HTTP_PORT=8004 launch
check 'a bounded read that times out does not prevent the restore' "$(is "$(test -f "$work/interrupted" && test -f "$work/clickhouse-8004/.restored" && echo yes)" yes)"
summary 'ClickHouse starts with its program in memory and keeps its readiness checks'
