# SQL row-cut source qualification

`RepairSQLKillFixtures` read the exact Oh My Pi pin `v18.18.6-sami.20261226-233647`, commit `c0944ab14dedb91f1c461e8908b7dee79cd21a3f`.
Its session tree is `9ac0f6ac`, identical to local older `171551`; only three `packages/ai` files differ.
Source reading is not a runtime pass.

`indexed-session-storage.ts:2443-2464` first tries one appendBatch, catches SessionAppendBatchRolledBackError, then awaits the same lines one by one in order.
`sql-session-storage.ts:7626-7633` wraps a rolled-back batch in that error.
A trigger's P0001 is not retried (`3210-3215`, `5685-5695`); rollback keeps the connection and rethrows (`5584-5591`).
Each fallback append commits its own transaction (`6925-6948`, `5532-5533`).
Thus the driver's refused combined batch can reach a real committed row with its completion still blocked, without changing product code or forging rows.

`endConnections` filters `datname=current_database()` in the run's isolated `host_records_<pid>_<random>_sessions` database.
Dispatch uses a different database; the stack closes hosts between schedules and drops both databases afterward.
The query skips psql reads and reaches the store's `omp-session-store` connections.

A batch over 1 MiB could span parts in the same statement and block before the row commits.
That cannot qualify: the watcher requires a saved row and no completion; record-kill evidence requires savedAtKill=1.
No revised schedule has run yet.

Helper source SHA-256 values at qualification:
- freeze: `de239ea1b5049326057d05df1d400951deb2e44ce8fc401a9ce9c18cf255f2ce`
- watch: `deffd5b4125fca2aaafa27eba6ade3ab4f41d5359d64cb489c291e41ceeed788`
