# The server `DISPATCH_TEST_DATABASE_URL` names

Envoy's Postgres-backed Go tests run against the server `DISPATCH_TEST_DATABASE_URL` names, and the secrets broker's against the one `BROKER_TEST_DATABASE_URL` names; each test makes its own databases there ([A database a Go test creates](a-database-a-go-test-creates.md#a-database-a-go-test-creates)).
CI gives both the `services:` Postgres of its jobs: the pgvector-textsearch row of `.github/ci-images.yaml`, started with the settings `.github/scripts/postgres-service-settings.sh --command` prints, a 1 GiB `/dev/shm`, and no CPU or memory limit.

On a development box, run the tests through `packages/envoy/scripts/test-postgres.sh`:

```sh
cd packages/envoy
scripts/test-postgres.sh -- go test ./internal/dispatch/api -run '^TestName$' -count=1
```

It starts that server as `.github/workflows/ci-job-envoy-go-race-api.yaml` declares it for `internal/dispatch/api`'s tests: the image, the service's options and both URLs from that file, and the settings from CI's list.
It checks each setting with CI's own read-back, runs the command with both variables set, and removes the container and its volume when the command ends, fails or is interrupted.
`packages/envoy/scripts/README.md` ("test-postgres.sh") says how.

A server started another way is not the same test.
Two tests of `internal/dispatch/api` that pass on CI's server fail on one whose settings differ in one place each:

- `TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent` bounds the blocks each arm of a search reads at a cut.
  Its ask arm reads 3799 blocks with CI's `max_connections=1030`, and 3802, over its bound of 3800, with `max_connections=400` and nothing else changed.
- `TestASearchReadsTheSegmentAPostingBlockNearItsEndIsSpilledTo` gets HTTP 500 from a server without `pg_textsearch.compress_segments=off` (`postgres-service-settings.sh` says why).

The durable local database of `packages/envoy/scripts/dev-postgres.sh` is such a server: a fixed port, CPU and memory limits, Docker's 64 MiB `/dev/shm`, durable settings, an extra preload of `pg_stat_statements`, and other work's databases beside the test's.
A run of `test-postgres.sh` still differs from CI in what no launch sets: the host's cores, and its CPU architecture where it is not arm64, on which CI's API job runs.

One group of `internal/dispatch/api`'s tests runs on another server in CI: the priorities read's bound tests (the `api_pg_stat_test` target of `packages/envoy/internal/dispatch/api/BUILD.bazel`) need `pg_stat_statements` preloaded, which the services' one command line does not do, so the envoy-go workflow's race-impossible job starts a second Postgres for them and names it in `DISPATCH_PG_STAT_DATABASE_URL`.
On the server of `test-postgres.sh`, `TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan` stops, saying so; the server of `dev-postgres.sh` preloads the module.
