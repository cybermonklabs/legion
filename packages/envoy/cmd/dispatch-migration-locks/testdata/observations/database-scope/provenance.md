# Database-scoped observations

These six states were captured from PostgreSQL with the database-scoped observer.
The original observations in the parent directory keep their original identities and provenance.
`TestTheHoldBracket` exercises the original set; `TestDatabaseScopedCapturesKeepTransactionSemantics` exercises this set.
Both use `decodeObservation` and `reduceTimeline`, with each set's own backend, relation and transaction identities.

- Captured: `2026-12-26T03:51:13.799139375Z`.

- Source: the working-tree repair on `4accb9b921cfab0f20b44fc8e3c1325f985d7f15`; `harness_observe_test.go` SHA-256 `ce508ef241015ccc11edbcd52fbf96dd1c060fcc28d68cac79fdc0387566a1b7`.

- Server: `PostgreSQL 18.7 (Debian 18.7-1.pgdg13+5) on x86_64-pc-linux-gnu, compiled by gcc (Debian 14.2.0-19) 14.2.0, 64-bit`, `TimeZone` `Etc/UTC`, on an isolated test-owned cluster.
The capture made its own database with `create database ... strategy file_copy` and set `jit = off`.

- Tables: `create table captured(id bigint,kind text)` (OID 27022) and `create table captured_other(id bigint)` (OID 27027).

- Method: a temporary `TestCaptureDatabaseScopedObservations` rendered `observerSQL(observerScope{Excluded: <holder and persistent observer pids>}, nil, 0)` directly from the repaired source into `observer.sql`.
The helper's SHA-256 was `71785af116045b9fad75d52a0c31352d6c25fec9868248dca241359b5c2a1374`.
Each file is unmodified output of `psql <test-database-url> -X -At -v ON_ERROR_STOP=1 -c <rendered-sql>`.
Its timestamp, PID, OID and transaction fields are the server's recorded values.
`capture.json` records the runner, holder and observer PIDs and describes each state.

- Run: `go test -count=1 -v -timeout=60s -run '^TestCaptureDatabaseScopedObservations$' ./cmd/dispatch-migration-locks/` passed in 1.480 s in the issue pod.
Each phase waited for its actual `pg_locks` state or command completion, not a fixed elapsed delay.
The helper was removed after the capture.

The holder first held ROW EXCLUSIVE on `captured` while the runner waited for ACCESS EXCLUSIVE under a 10 s lock timeout.
After the holder committed, the runner acquired the lock and then committed.
The next transaction held SHARE on `captured_other` while waiting for ACCESS EXCLUSIVE on `captured` under a 300 ms timeout; the aborted capture followed the lock-timeout error, before rollback.
The last operation built `captured_kind` concurrently on `captured(kind)` while the holder's ROW EXCLUSIVE transaction remained open.
The capture required the runner's granted SHARE UPDATE EXCLUSIVE and its ungranted virtualxid request before recording that state.

The original set is prior-observer decoder/reducer evidence from source `3f8a65a21f8403a4f9aa73afca7bccc8adb62dd1`.
Its files and source identities remain unchanged:

| Original file in the parent directory | SHA-256 |
| --- | --- |
| `waiting.txt` | `efbabd5ab6743e02926917383c5739891e9c36c7f952d6adc75ee4d558e920bb` |
| `granted.txt` | `41b7afe48565805cb7da46a128ed1000726aaf3a8a7eee4cf45b9ba09824aff0` |
| `released.txt` | `2e67c4c465fca68d013a03bac78ae727436ecf6f693fc6decd056b46791e1580` |
| `aborting.txt` | `52c929a3b74458ac287d7a87bf4cc40c63f3cb7c1164d0989bc9861750d9fa2d` |
| `aborted.txt` | `dc8e2fb2e75535431d42f6e1ddd18736169dfd1eb0eb1969f6b8fa09836482bb` |
| `concurrent_index.txt` | `50179b37f8a241fb1e3438ea3e1cc9fc5a291de38cc0c314156047c41c3fd9e8` |
| `observer-dml_capture_runner.sql` | `0db9bf56102f7c593d8d63abc4445a2fc224c0b856662dc3192b0c30e9794e52` |
| `observer-dml_capture_aborted.sql` | `9422d603ef96d94b55d3a9a431bd7c13e66960f7be5a341bc252c77fe00d98f4` |
| `observer-dml_capture_index.sql` | `649224f9921d861c2ed25767e5734cd75c68a393f1a9d01c54c71f68cdd1a1f9` |

The database-scoped observer includes client backends without the former advisory-key filter.
These captures use one runner and exclude the persistent holder and observer; the short-lived `psql` observation connection excludes itself.
No additional backend row is inferred to be the runner.
Lock arrays include the runner's granted virtualxid row and, for the concurrent build, the ungranted holder-virtualxid request; the test selects by recorded PID and transaction before asserting locks.
This capture proves decoder/reducer compatibility, not the migration check's timing bounds or resistance to advisory-key changes.

| File | SHA-256 |
| --- | --- |
| `aborted.txt` | `d404ffc2174830357c855e3fd05e7c0e3a8f2866fc113cebe281b78215f24b0c` |
| `aborting.txt` | `0954e67465b4b42a2a7ed4bf33e702e2cc90569746d5f320c2fbd8ac9e7f191b` |
| `capture.json` | `314f5376bf8ddb7368ea2fd6541c766789b17c9591a7ac170d1bda978688e2cf` |
| `concurrent_index.txt` | `540f26c7829af6ada27f420f414959b40a3b17acfc854f764d5e55a403492778` |
| `granted.txt` | `d9beb0e55542377f61413ae98fd7c0a7b46db976b6eaee60bf7ed265974a12f6` |
| `observer.sql` | `4a130972dd08389c1a94787f5f11d91adc7edf16f2e00da25b646115013a63d2` |
| `released.txt` | `e8ba6a2a12113ba52fb0f75e35d6404e6dafdb2cbbbaa67e709b592a8b278a52` |
| `waiting.txt` | `7169665be3e316e585391fa0d8cd9b2c99ae4451e5ae29b0dca0df920996980b` |
