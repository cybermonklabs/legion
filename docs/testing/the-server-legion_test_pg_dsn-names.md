# The server `LEGION_TEST_PG_DSN` names

The daemon's Go tests run against the server `LEGION_TEST_PG_DSN` names.
CI's daemon-go jobs give them the pgvector-textsearch row of `.github/ci-images.yaml` (PostgreSQL 18.6 with pgvector and `pg_textsearch` 1.5.1 preloaded), the `services:` Postgres of `.github/workflows/ci-job-daemon-go.yaml`, and 18 is Cloud SQL's major too.
On a development box, start that image with the three lines the daemon's skip message prints (`testdb.SkipMessage`, `packages/daemon/internal/testpg/testdb/testdb.go`):
a daemon test skips with it where `LEGION_TEST_PG_DSN` is unset, which `go test -v` shows, and its `docker run` line names the image by digest.

In a Legion pod with a test database, `LEGION_TEST_PG_DSN` names the pod's own PostgreSQL 18 with `pgvector` and `pg_textsearch` 1.5.1
([A test database in the pod](../kubernetes.md#a-test-database-in-the-pod)).
The launcher preloads `pg_textsearch` and installs both extensions in `template1`, so new test databases already have them.

A server of another major is not the same test: it can plan a statement another way.
`internal/record`'s `TestSessionOfTreeReadsTheClaimsAndTheirSessionsByTheirIndexes` passes on 18.6 and fails on 16.16 and 17.11, whose planner has no B-tree skip scan and reads `claim_sessions` whole at the test's size.
Of the daemon's four other tests that read a plan, three pass on all three servers, and `internal/store`'s `TestTheUnfinishedReadReachesEachIssuesNewestReleaseByAnIndexFrom20261205224500`, which reads each scan's shared blocks from `explain (analyze, buffers)`, has run on 18.6 in CI and 18.7 in a Legion pod, and on no other major.

The session client's owned-server proofs start both the PostgreSQL 16.16 row and the mirrored PostgreSQL 18.6 pgvector row of `.github/ci-images.yaml`, directly and behind PgBouncer 1.25.2.
The complete `TestTheClientHoldsUnderEveryLeftSetting` matrix runs on both.
The opening-order, pooled-timer, cross-major reopen and real-psql tests use these fixtures too; none reads its server through `LEGION_TEST_PG_DSN`.
Each fixture owns its superuser, a private same-uid socket directory and a mounted JSON log with `logging_collector=on`, `log_min_duration_statement=0` and `log_min_error_statement=error`.
No test enables logging on the shared server that `LEGION_TEST_PG_DSN` names or reads a CI service's stderr as JSON log output.

The statement-log fixtures are real captures, never hand-written expected SQL.
Regenerate them from real PostgreSQL 16.16 and 18.6 containers by running the four `psql` sessions documented in each fixture's header and checking startup `ParameterStatus("server_version")` against `SHOW server_version`.
Write `pg16-openings-log.jsonl`, `pg18-openings-log.jsonl`, `pg16-opening-status.txt` and `pg18-opening-status.txt` into `internal/ompsessions/testdata`.
The log headers record their producer commands, log settings and `open.go` hash; the status captures record the matching startup and `SHOW server_version` values.
The log test refuses a missing or stale capture.
The live matrix also requires the server log's recognized opening count, recorded per backend, to equal the client's sent count exactly; other windows' statements cannot cover a missing opening.
The original `pg16-statement-log.jsonl` is immutable historical raw output, including its producer header and old symbol names: its BEGIN-first main record is the order assertion's negative control.
