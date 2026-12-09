# The server `LEGION_TEST_PG_DSN` names

The daemon's Go tests use the server `LEGION_TEST_PG_DSN` names.
Under Bazel, a PostgreSQL member owns `//bazel/postgres:server` through its target's `services`.
Its exact label, service and measured bar in `bazel/go/services-kept.txt` can instead keep it on a job server.
The image-subject test `//packages/envoy/internal/testpg:testpg_test` instead uses the actual CI image under `bazel/go/services-r10-exceptions.txt` and takes no job service URL.
The target-owned server comes from the checksum-pinned PostgreSQL 18.7 archive with pgvector and `pg_textsearch` 1.5.1 in `bazel/postgres`, not a job image.
A waiting Go target reads its job's server until the pilot's bar permits its move.
A target that owns another service but retains Postgres declares, for example, `services = ["seaweedfs"]` and `job_services = ["postgres"]`.
Its logical `service_test` label, never its manual `_inner` or `_run`, stays in `bazel/go/services-kept.txt`.
The macro removes sandbox-exit tags and omits `block-network` only for this mixed declaration.
It validates retained service names and environment collisions without replacing the job's Postgres URL.
An owner with no `job_services` keeps `block-network`.
Job services remain only for annotated real clients.
Non-Go test clients inherit exactly the URL variables they read on their own Bazel targets.
`bazel/services-inventory.sh` checks the ownership and retained-client rules against the real graph in lint, not just fixture queries.

Retained CI job servers use the pgvector-textsearch row of `.github/ci-images.yaml`.
That image has PostgreSQL 18.6 with pgvector and `pg_textsearch` 1.5.1 preloaded.
PostgreSQL 18 is Cloud SQL's major too.
Outside Bazel, a development server can use that image.
Start it with the three lines the daemon's skip message prints (`testdb.SkipMessage`, `packages/daemon/internal/testpg/testdb/testdb.go`).
A plain-Go daemon test skips with that message where `LEGION_TEST_PG_DSN` is unset, which `go test -v` shows.
Its `docker run` line pins the image by digest.
Envoy's outside-Bazel `testpg.URL` container fallback is still supported when no server URL is supplied.

In a Legion pod with a test database, `LEGION_TEST_PG_DSN` names the pod's own PostgreSQL 18 with `pgvector` and `pg_textsearch` 1.5.1
([A test database in the pod](../kubernetes.md#a-test-database-in-the-pod)).
The launcher preloads `pg_textsearch` and installs both extensions in `template1`, so new test databases already have them.

A server of another major is not the same test: it can plan a statement another way.
`internal/record`'s `TestSessionOfTreeReadsTheClaimsAndTheirSessionsByTheirIndexes` passes on 18.6 and fails on 16.16 and 17.11, whose planner has no B-tree skip scan and reads `claim_sessions` whole at the test's size.
Of the daemon's four other tests that read a plan, three pass on all three servers, and `internal/store`'s `TestTheUnfinishedReadReachesEachIssuesNewestReleaseByAnIndexFrom20261205224500`, which reads each scan's shared blocks from `explain (analyze, buffers)`, has run on 18.6 in CI and 18.7 in a Legion pod, and on no other major.
`internal/ompsessions`' `TestTheClientHoldsUnderEveryLeftSetting` starts PostgreSQL 16.16 for itself, from the pinned archive in its runfiles (`//bazel/postgres:postgres16`);
no test reads it through `LEGION_TEST_PG_DSN`.

Startup and template timing rows in `services-start.jsonl` optionally name `server` as `host:port`, or `<socket-directory>:<port>`.
This identity includes no credential or database name and joins templates to the server they used.
Real-work timing tests preserve a nonempty inherited `TEST_UNDECLARED_OUTPUTS_DIR` and inspect only their newly appended rows.
