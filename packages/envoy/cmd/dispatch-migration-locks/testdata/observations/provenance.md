# Captured observations

Each `*.txt` file is one line that the job's observer statement answered on a real PostgreSQL server, printed by `psql -X -At`: `statement_timestamp()`, the runner backends, their locks, the waiting probes and `clock_timestamp()`, separated by `|`.
`TestTheHoldBracket` decodes them with the decoder the observer uses (`decodeObservation`) and reduces them with `reduceTimeline`.
The times in them are the server's own.
The synthetic rows of `TestTheHoldBracket` are built in the test and are marked synthetic there; no time in this directory is synthetic.

- Captured: 2026-12-07T19:54:26Z.
- Server: `PostgreSQL 18.7 (Debian 18.7-1.pgdg13+5) on x86_64-pc-linux-gnu, compiled by gcc (Debian 14.2.0-19) 14.2.0, 64-bit`, `TimeZone` `Etc/UTC`, in a database of the capture's own made with `create database dml_capture_mlc1 template template0 strategy file_copy` and `alter database dml_capture_mlc1 set jit = off`.
- Tables: `create table captured (id bigint, kind text)` (OID 16968) and `create table captured_other (id bigint)` (OID 16973).
- Observer SQL: `observer-<application>.sql` is `observerSQL("<application>", nil)` of `observe.go` as it stood at the capture, rendered from that template. Each observation ran it as `psql <test-url> -X -At -c "$(cat observer-<application>.sql)"`. A change of the observer statement captures these files again.
- A runner stand-in is a `psql` session under `PGAPPNAME=<application>` that took `select pg_advisory_lock(8150001)`, the key the observer finds the runner's backend by.

| File | sha256 | What it saw |
| --- | --- | --- |
| `waiting.txt` | `eaf5e1340993a03b6fbb244b533f3722bbdccf01b3f3f09e635a722a6207c3b6` | `dml_capture_runner` waiting for ACCESS EXCLUSIVE on `captured` behind a ROW EXCLUSIVE holder, with its `waitstart` |
| `granted.txt` | `107e04ce67c6cf9f653a7642b5c98695e870ccc018ad969314531056183de784` | the same transaction holding it, granted |
| `released.txt` | `3500585d497091e9f0bab7e818771167dafe3c8215766ce8dae4dfeee73f34a6` | the same backend after its commit, holding the key in no transaction |
| `aborting.txt` | `77e72706cdd7aefc70b8e8b9e063e8d112466fb159866a292fad2e120d5d253f` | `dml_capture_aborted` holding SHARE on `captured_other` while it waits for ACCESS EXCLUSIVE on `captured` under a 300 ms `lock_timeout` |
| `aborted.txt` | `a4100dece1b4e42b7ada55aafc7022499833cfc3716e303b96ed9593cdf608d5` | the same backend after the timeout, `idle in transaction (aborted)`: PostgreSQL released its locks and virtual transaction at the error, before the `rollback` |
| `concurrent_index.txt` | `c70a22330f543727f1aa69221663aa3c2af9e8aff1accc6ee047010748775a87` | `dml_capture_index` building an index concurrently, holding SHARE UPDATE EXCLUSIVE on `captured` and waiting for a ROW EXCLUSIVE holder's virtualxid |
| `observer-dml_capture_runner.sql` | `2dca88f7a55866de96b67a74a1d21b9d3e8037aef11e3daf8dd7d274cd625974` | |
| `observer-dml_capture_aborted.sql` | `3fa3aa26a655e158e458799d4db29fcda67e9c239c787824c6d4de6841c2193f` | |
| `observer-dml_capture_index.sql` | `45aa035c9394a613da2e6ca31c0ae3c0bb641795bcad54836d53210053aeabe7` | |

The capture ran this script, `capture.sh` (sha256 `a6f49d8f52a0b07348b491b210b3e2eb6d06fdb0554270265d3d69518019a83b`), from this directory's package as `bash capture.sh testdata/observations`, with `<test-url>` the server's URL for the capture's database; the script was then removed.

```bash
#!/usr/bin/env bash
# Captures real observations of the job's observer SQL into the fixture directory given as $1.
set -euo pipefail
out=$1
D='<test-url>'
observe() { psql "$D" -X -At -c "$(cat "$out/observer-$1.sql")"; }

# Phase A: waiting, granted, released. A holder keeps ROW EXCLUSIVE on captured for 1.5 s; the
# runner stand-in holds the job's advisory key 8150001 under application name dml_capture_runner,
# requests ACCESS EXCLUSIVE (waits), is granted when the holder commits, holds it 1 s, commits, and
# then stays connected with the key and no transaction.
psql "$D" -X -q -c "begin; lock table captured in row exclusive mode; select pg_sleep(1.5); commit;" >/dev/null &
holder=$!
sleep 0.3
PGAPPNAME=dml_capture_runner psql "$D" -X -q -f - >/dev/null <<'SQL' &
select pg_advisory_lock(8150001);
begin;
set local lock_timeout = '3s';
lock table captured in access exclusive mode;
select pg_sleep(1);
commit;
\! sleep 2
SQL
runner=$!
sleep 0.4
observe dml_capture_runner >"$out/waiting.txt"
sleep 1.3
observe dml_capture_runner >"$out/granted.txt"
sleep 1.2
observe dml_capture_runner >"$out/released.txt"
wait "$holder" "$runner"

# Phase B: aborted. The stand-in takes SHARE on captured_other, then requests ACCESS EXCLUSIVE on
# captured under a 300 ms lock_timeout behind a ROW EXCLUSIVE holder: one observation while it
# waits, one after it timed out, while it stays in its aborted transaction for 1.5 s before it
# rolls back.
psql "$D" -X -q -c "begin; lock table captured in row exclusive mode; select pg_sleep(1.5); commit;" >/dev/null &
holder=$!
sleep 0.3
PGAPPNAME=dml_capture_aborted psql "$D" -X -q -f - >/dev/null 2>&1 <<'SQL' &
select pg_advisory_lock(8150001);
begin;
lock table captured_other in share mode;
set local lock_timeout = '300ms';
lock table captured in access exclusive mode;
\! sleep 1.5
rollback;
SQL
aborted=$!
sleep 0.15
observe dml_capture_aborted >"$out/aborting.txt"
sleep 0.75
observe dml_capture_aborted >"$out/aborted.txt"
wait "$holder" "$aborted"

# Phase C: a concurrent index build holding the key waits for the virtualxid of a ROW EXCLUSIVE
# holder's transaction.
psql "$D" -X -q -c "begin; lock table captured in row exclusive mode; select pg_sleep(1.5); commit;" >/dev/null &
holder=$!
sleep 0.3
PGAPPNAME=dml_capture_index psql "$D" -X -q -f - >/dev/null <<'SQL' &
select pg_advisory_lock(8150001);
create index concurrently if not exists captured_kind on captured (kind);
SQL
index=$!
sleep 0.5
observe dml_capture_index >"$out/concurrent_index.txt"
wait "$holder" "$index"
psql "$D" -X -q -c "drop index if exists captured_kind" >/dev/null
```
