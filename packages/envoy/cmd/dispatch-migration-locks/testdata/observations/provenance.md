# Captured observations

Each `*.txt` file is one line that the job's observer statement answered on a real PostgreSQL server, printed by `psql -X -At`: `statement_timestamp()`, the runner backends, their locks, the waiting probes and `clock_timestamp()`, separated by `|`.
`TestTheHoldBracket` decodes them with the decoder the observer uses (`decodeObservation`) and reduces them with `reduceTimeline`.
The times in them are the server's own.
The synthetic rows of `TestTheHoldBracket` are built in the test and are marked synthetic there; no time in this directory is synthetic.

- Captured: 2026-12-11T20:04:17Z.

- Capture run: `builds/legion-rt-wtg7z`, run `20261211T200225Z-3f8a65a21f84-66d1`, source ref `3f8a65a21f8403a4f9aa73afca7bccc8adb62dd1`.

- Server: `PostgreSQL 18.6 (Debian 18.6-1.pgdg12+2) on x86_64-pc-linux-gnu, compiled by gcc (Debian 12.2.0-14+deb12u1) 12.2.0, 64-bit`, `TimeZone` `Etc/UTC`, in a database of the capture's own made with `create database dml_capture_mlc1 template template0 strategy file_copy` and `alter database dml_capture_mlc1 set jit = off`.

- Tables: `create table captured (id bigint, kind text)` (OID 16389) and `create table captured_other (id bigint)` (OID 16394).

- Observer SQL: `observer-<application>.sql` is `observerSQL("<application>", nil, 0)` of `observe.go` at `3f8a65a21f8403a4f9aa73afca7bccc8adb62dd1` (materialized single `pg_locks` scan with `l.virtualxid`), rendered from that template.
  Each observation ran it as `psql <test-url> -X -At -c "$(cat observer-<application>.sql)"`.
  A change of the observer statement captures these files again.

- A runner stand-in is a `psql` session under `PGAPPNAME=<application>` that took `select pg_advisory_lock(8150001)`, the key the observer finds the runner's backend by.

| File | sha256 | What it saw |
| --- | --- | --- |
| `waiting.txt` | `efbabd5ab6743e02926917383c5739891e9c36c7f952d6adc75ee4d558e920bb` | `dml_capture_runner` waiting for ACCESS EXCLUSIVE on `captured` behind a ROW EXCLUSIVE holder, with its `waitstart` |
| `granted.txt` | `41b7afe48565805cb7da46a128ed1000726aaf3a8a7eee4cf45b9ba09824aff0` | the same transaction holding it, granted |
| `released.txt` | `2e67c4c465fca68d013a03bac78ae727436ecf6f693fc6decd056b46791e1580` | the same backend after its commit, holding the key in no transaction |
| `aborting.txt` | `52c929a3b74458ac287d7a87bf4cc40c63f3cb7c1164d0989bc9861750d9fa2d` | `dml_capture_aborted` holding SHARE on `captured_other` while it waits for ACCESS EXCLUSIVE on `captured` under a 300 ms `lock_timeout` |
| `aborted.txt` | `dc8e2fb2e75535431d42f6e1ddd18736169dfd1eb0eb1969f6b8fa09836482bb` | the same backend after the timeout, `idle in transaction (aborted)`: PostgreSQL released its locks and virtual transaction at the error, before the `rollback` |
| `concurrent_index.txt` | `50179b37f8a241fb1e3438ea3e1cc9fc5a291de38cc0c314156047c41c3fd9e8` | `dml_capture_index` building an index concurrently, holding SHARE UPDATE EXCLUSIVE on `captured` and waiting for a ROW EXCLUSIVE holder's virtualxid |
| `observer-dml_capture_runner.sql` | `0db9bf56102f7c593d8d63abc4445a2fc224c0b856662dc3192b0c30e9794e52` | |
| `observer-dml_capture_aborted.sql` | `9422d603ef96d94b55d3a9a431bd7c13e66960f7be5a341bc252c77fe00d98f4` | |
| `observer-dml_capture_index.sql` | `649224f9921d861c2ed25767e5734cd75c68a393f1a9d01c54c71f68cdd1a1f9` | |

The capture ran this script, `capture.sh` (sha256 `68dc9532dad9bd294a7b4934b14f47a0bc7ce8e8df538f0ce9392434e9bf6c49`), as `bash capture.sh <out> <test-url>`, with `<test-url>` the server's URL for the capture's database; the script was then removed.

```bash
#!/usr/bin/env bash
set -euo pipefail
out=$1
D=$2
observe() { psql "$D" -X -At -c "$(cat "$out/observer-$1.sql")"; }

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

psql "$D" -X -q -c "begin; lock table captured in row exclusive mode; select pg_sleep(1.5); commit;" >/dev/null &
holder=$!
sleep 0.3
PGAPPNAME=dml_capture_aborted psql "$D" -X -q -f - >/dev/null 2>&1 <<'SQL' &
select pg_advisory_lock(8150001);
begin;
set local lock_timeout = '300ms';
lock table captured_other in share mode;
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
