#!/usr/bin/env bash
# Show which forms of the deployment's read command for Dispatch's database read several
# statements in one snapshot.
# Each probe runs psql as that command does (--single-transaction, -c 'SET TRANSACTION READ ONLY'
# unless the probe names another form, then the statements from stdin), while a second session
# commits one row into the table between the reader's statements.
#
# Usage: snapshot-probe.sh <server dsn>
# Makes a scratch database on that server and drops it at exit. Needs psql.
set -euo pipefail
server=$1
db=l3830_snapshot_probe_$$
base=${server%%\?*}
query=${server#*\?}
[ "$query" = "$server" ] && query=
dsn="${base%/*}/$db${query:+?$query}"
psql "$server" -X -q -c "create database $db"
trap 'psql "$server" -X -q -c "drop database if exists $db"' EXIT

reset() { psql "$dsn" -X -q -c 'drop table if exists t; create table t (id int); insert into t values (1);'; }
writer() { (sleep 1 && psql "$dsn" -X -q -At -c "insert into t values (2)" -c "select 'writer committed before ' || clock_timestamp()") & }

# probe <name> <psql -c statement> <connection options> <statements>
probe() {
  local name=$1 set=$2 opts=$3 statements=$4
  reset
  writer
  echo "== $name"
  PGOPTIONS=$opts psql "$dsn" -X -q -At -v ON_ERROR_STOP=1 --single-transaction -c "$set" -f - <<<"$statements" 2>&1 || echo "psql exit $?"
  wait
}

two_statements="select 'isolation ' || current_setting('transaction_isolation');
select 'first statement sees ' || count(*) || ' rows at ' || clock_timestamp() from t;
select pg_sleep(2);
select 'second statement sees ' || count(*) || ' rows at ' || clock_timestamp() from t;"

probe 'documented command: two statements' 'SET TRANSACTION READ ONLY' '' "$two_statements"

probe 'documented command: one statement that reads t after the commit' 'SET TRANSACTION READ ONLY' '' \
"select 'one statement sees ' || (select count(*) || ' rows at ' || clock_timestamp() from t) || ' after sleeping from ' || s.at
   from (select statement_timestamp() as at from pg_sleep(2)) as s;"

probe 'documented command: a cursor declared before the commit, fetched after it' 'SET TRANSACTION READ ONLY' '' \
"declare c no scroll cursor for select 'cursor sees ' || count(*) || ' rows at ' || clock_timestamp() from t;
select pg_sleep(2);
fetch all from c;"

probe "-c 'SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY': two statements" \
  'SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY' '' "$two_statements"

probe "startup option default_transaction_isolation=repeatable read: two statements" \
  'SET TRANSACTION READ ONLY' "-c default_transaction_isolation=repeatable\\ read" "$two_statements"

probe "repeatable read stays read-only: an insert is refused" \
  'SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY' '' "insert into t values (3);"

probe "statement_timeout 1500 ms is per statement: two statements of 1 s each pass" \
  'SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY' '-c statement_timeout=1500' \
"select pg_sleep(1);
select 'transaction ran ' || (clock_timestamp() - transaction_timestamp()) || ', past the 1.5 s timeout; its last statement sees ' || count(*) || ' rows' from t, pg_sleep(1);"

probe "statement_timeout 1500 ms: one statement of 2 s is cancelled" \
  'SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY' '-c statement_timeout=1500' "select pg_sleep(2);"
