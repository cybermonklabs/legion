# The server `LEGION_TEST_PG_DSN` names

The daemon's Go tests run against the server `LEGION_TEST_PG_DSN` names.
In CI, a test target that names `services = ["postgres"]` starts its own server, `//bazel/postgres:server` (PostgreSQL 18 with `pg_textsearch` preloaded, `bazel/postgres/pg_server.sh`), which gives it `LEGION_TEST_PG_DSN`.
A target that still reads the job's server is tagged `external`, and its server is the test legs' `services:` Postgres in `.github/workflows/ci.yaml`: the pgvector-textsearch row of `.github/ci-images.yaml` (PostgreSQL 18.6 with pgvector and `pg_textsearch` 1.5.1 preloaded).
18 is Cloud SQL's major too.
On a development box, run the test under Bazel: `bazel test <the test's target>`, whose postgres service (`services = ["postgres"]` in its `BUILD.bazel`) starts one and sets the variable, as the daemon's skip message says (`testdb.SkipMessage`, `packages/daemon/internal/testpg/testdb/testdb.go`).
A daemon test skips with that message where `LEGION_TEST_PG_DSN` is unset, which `go test -v` shows; in a Legion pod, its `legion-testpg` line starts the pod's own server and names it in the variable.
No test starts a Postgres container that publishes a port Docker chooses ([A container a test starts publishes no host port that Docker chooses](a-container-a-test-starts-publishes-no-host-port-that-docker-chooses.md#a-container-a-test-starts-publishes-no-host-port-that-docker-chooses)).
The rows of `daemon_nats_grant_servers_test` and the session-database rows of `tmux_test`, whose targets start their server (`services = ["postgres"]`), call `testdb.RequireUnderBazel` first: where Bazel runs them without the variable, it fails them instead of letting them skip, since there a missing `LEGION_TEST_PG_DSN` means the target lost its server, and a skip would report the target passed with the test not run.
On GitHub Actions (`GITHUB_ACTIONS=true`) a daemon test that would skip with the skip message fails with it instead (`testdb.ServerDSN`):
every CI target that runs it starts its server, so a skip there would be a pass that tested nothing, and the remote cache would keep it.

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

The retained `pg16-opening-status.txt` and `pg18-opening-status.txt` files in `internal/ompsessions/testdata` record real startup `ParameterStatus("server_version")` values that agreed with `SHOW server_version` on PostgreSQL 16.16 and 18.6.
Their `# Producer:` headers name `captureOpeningFixtures`, whose source, commands and raw captures are retained in the immutable historical proof packets, not in the current repository.
The live matrix requires the server log's recognized opening count, recorded per backend, to equal the client's sent count exactly; other windows' statements cannot cover a missing opening.
