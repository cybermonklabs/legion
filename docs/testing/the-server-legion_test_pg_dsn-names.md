# The server `LEGION_TEST_PG_DSN` names

The daemon's Go tests run against the server `LEGION_TEST_PG_DSN` names.
In CI, a test target that names `services = ["postgres"]` starts its own server, `//bazel/postgres:server` (PostgreSQL 18 with `pg_textsearch` preloaded, `bazel/postgres/pg_server.sh`), which gives it `LEGION_TEST_PG_DSN`.
The load tool's Postgres tests (`//packages/envoy/loadtest:loadtest_postgres_test`) name `services = ["postgres_commit_ts"]` instead:
the same server with `track_commit_timestamp=on` (`//bazel/postgres:server_commit_ts`), which the editors' durable probe reads each marker's store commit through.
That target sets `LOADTEST_PG_TESTS=required`, so a test of it fails rather than skips when the server is missing or keeps no commit times;
the package's own `loadtest_test` skips those tests, saying why.
A target that still reads the job's server is tagged `external`, and its server is the test legs' `services:` Postgres in `.github/workflows/ci.yaml`:
the pgvector-textsearch row of `.github/ci-images.yaml` (PostgreSQL 18.6 with pgvector and `pg_textsearch` 1.5.1 preloaded).
18 is Cloud SQL's major too.
On a development box, start that image with the three lines the daemon's skip message prints (`testdb.SkipMessage`, `packages/daemon/internal/testpg/testdb/testdb.go`):
a daemon test skips with it where `LEGION_TEST_PG_DSN` is unset, which `go test -v` shows, and its `docker run` line names the image by digest.
Under Bazel (`TEST_SRCDIR` is set) or on GitHub Actions (`GITHUB_ACTIONS=true`), `testdb.ServerDSN` fails the test if `LEGION_TEST_PG_DSN` is unset.
The broker contract tests also fail if `BROKER_TEST_DATABASE_URL` is unset in either environment.
Otherwise a missing server could make the test pass without running, and Bazel could cache that result.

In a Legion pod with a test database, `LEGION_TEST_PG_DSN` names the pod's own PostgreSQL 18 with `pgvector` 0.8.7 and `pg_textsearch` 1.5.1
([A test database in the pod](../kubernetes/a-test-database-in-the-pod.md#a-test-database-in-the-pod)).
The launcher preloads `pg_textsearch` and installs both extensions in `template1`, so new test databases already have them.

A server of another major is not the same test: it can plan a statement another way.
`internal/record`'s `TestSessionOfTreeReadsTheClaimsAndTheirSessionsByTheirIndexes` passes on 18.6 and fails on 16.16 and 17.11, whose planner has no B-tree skip scan and reads `claim_sessions` whole at the test's size.
Of the daemon's four other tests that read a plan, three pass on all three servers, and `internal/store`'s `TestTheUnfinishedReadReachesEachIssuesNewestReleaseByAnIndexFrom20261205224500`, which reads each scan's shared blocks from `explain (analyze, buffers)`, has run on 18.6 in CI and 18.7 in a Legion pod, and on no other major.

The session client's owned-server proofs start the pinned PostgreSQL 16.16 and PostgreSQL 18.7 of `//bazel/postgres` as child processes of the test ([Running tests with Bazel](running-tests-with-bazel.md)).
The complete `TestTheClientHoldsUnderEveryLeftSetting` matrix runs on both servers, directly and behind PgBouncer 1.25.2.
The cross-major reopen and real-psql tests use both servers, directly.
The opening-order test uses 18.7 alone, directly, and the pooled-timer test uses it alone, behind PgBouncer.
Only the matrix's pooled runs and the pooled-timer test start a PgBouncer in front of their server (`startLeftPool`).
None reads its server through `LEGION_TEST_PG_DSN`.
Each fixture owns its superuser, a private same-uid socket directory and a JSON log in that directory with `logging_collector=on`, `log_min_duration_statement=0` and `log_min_error_statement=error`.
No test enables logging on the shared server that `LEGION_TEST_PG_DSN` names or reads a CI service's stderr as JSON log output.
The task progress bounds rows of `internal/dispatch/docs` time the moment a bound ended a session by the line the ending backend writes to the server's log, since a reader of `pg_stat_activity` that stalls reads that end late.
`docs_test`'s env names that log in `DISPATCH_TEST_POSTGRES_LOG`, by its `postgres` service's port: `postgres-<port>.log` under `$TEST_UNDECLARED_OUTPUTS_DIR`, where `pg_server.sh` writes the server's stderr with the default prefix `%m [%p] ` in UTC.
Where the variable is unset, as on a development box, the rows read each end from their sampler alone.

The retained `pg16-opening-status.txt` and `pg18-opening-status.txt` files in `internal/ompsessions/testdata` record real startup `ParameterStatus("server_version")` values that agreed with `SHOW server_version` on PostgreSQL 16.16 and 18.6.
Their `# Producer:` headers name `captureOpeningFixtures`, whose source, commands and raw captures are retained in the immutable historical proof packets, not in the current repository.
The live matrix requires the server log's recognized opening count, recorded per backend, to equal the client's sent count exactly; other windows' statements cannot cover a missing opening.
