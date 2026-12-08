---
title: Postgres migration runner
parent: envoy
paths: [packages/envoy/internal/pgmigrate]
---

`Locking.Exec` applies a transactional migration on the caller's transaction.
`Locking.ExecNonTransactional` runs one marked, idempotent concurrent index build or drop on an idle connection.
Both report attempts through the optional process observer in `packages/envoy/migrationtime`.
Each reached report point emits the attempt's database, version, name, interval and result before the caller records its version or commits.
The non-transactional report includes the session-settings restore.
A retried lock timeout can therefore produce one report per attempt.
Production leaves the observer unset, so neither runner reads a reporting clock or copies connection configuration for reporting.
The transactional runner also installs no reporting defer and makes no reporting `tx.Conn()` call without an observer.
