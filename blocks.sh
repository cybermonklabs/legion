#!/usr/bin/env bash
# blocks.sh <file> <label> <database>...: adds, for each database, the blocks that came from outside the shared buffers and those found in them. A connection tells its counts at latest 10 s after its last statement.
f=$1 label=$2; shift 2; sleep ${STATS_WAIT:-11}
psql "$DISPATCH_TEST_DATABASE_URL" -XAtq -F $'\t' -v l="$label" -v d="$(IFS=,; echo "$*")" >> $f <<< "select :'l', datname, blks_read, blks_hit from pg_stat_database where datname = any (string_to_array(:'d', ',')) order by datname;"
