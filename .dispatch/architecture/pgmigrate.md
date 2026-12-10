---
title: Postgres migration runner
parent: envoy
paths: [packages/envoy/internal/pgmigrate]
---

`Locking.Exec` applies a transactional migration on the caller's transaction.
`Locking.ExecNonTransactional` runs one marked, idempotent concurrent index build or drop on an idle connection.
Both report attempts through the optional process observer in `packages/envoy/migrationtime`.
Each reached report point emits the attempt's database, version, name, interval and result before the caller records its version or commits.
The transactional runner's database is that of the connection it took from the transaction for the migration's statements, and none where it returned before taking it.
The non-transactional report includes the session-settings restore.
A retried lock timeout can therefore produce one report per attempt.
Production leaves the observer unset, so neither runner reads a reporting clock, defers a report or copies connection configuration for reporting.
The report calls no `tx.Conn()` with or without an observer, so the transactional runner reaches its transaction's connection only where it does with none.
