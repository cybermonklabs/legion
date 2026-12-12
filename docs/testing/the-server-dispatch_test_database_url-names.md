# The server `DISPATCH_TEST_DATABASE_URL` names

Envoy's Postgres-backed Go tests run against the server `DISPATCH_TEST_DATABASE_URL` names, and the secrets broker's against the one `BROKER_TEST_DATABASE_URL` names; each test makes its own databases there ([A database a Go test creates](a-database-a-go-test-creates.md#a-database-a-go-test-creates)).
CI gives both the `services:` Postgres of its jobs: the pgvector-textsearch row of `.github/ci-images.yaml`, started with the settings `.github/scripts/postgres-service-settings.sh --command` prints and a 1 GiB `/dev/shm`.

On a development box, run the tests through `packages/envoy/scripts/test-postgres.sh`:

```sh
cd packages/envoy
scripts/test-postgres.sh -- go test ./internal/dispatch/api -run '^TestName$' -count=1
```

The launcher takes the image, service environment, options and both URLs from the API race workflow and the settings from CI's list.
It refuses unsupported service fields, options and environment names instead of silently ignoring changes.
It sets CPU and memory limits on the local server, checks the settings with CI's read-back, and passes the command's exit status through unless cleanup fails.
The CI password is a public throwaway value passed on Docker's command line.
The limit is 4 CPUs, matching the API race runner, and 7 GiB of memory.
`docker stats --no-stream` sampled a complete API package run at 2.76 GiB over 824 samples and a 20-minute timed-out run at 3.23 GiB over 412 samples.
The 7 GiB limit is 2.17 times the higher sampled peak; the completed run had test failures and one skip, not a passing suite.

Each run publishes a private loopback port and labels its container with `legion.test-postgres.pid=<launcher-pid>-<random>`.
That label is the ownership key: cleanup removes every container that carries it, so two runs that shared one complete label would each remove the other's container; the 128-bit random part keeps labels distinct.
An independent reaper waits for startup to finish and removes containers bearing that exact label with their anonymous volumes when the launcher exits, including on SIGKILL.
The launcher then looks the label up again and sends the removal of what is left again on each pass, for up to ten seconds; each of its Docker calls has ten seconds to answer.
The reaper's Docker clients and the launcher's run in separate sessions, so an interrupt to the launcher's process group does not cancel a lookup or removal in flight.
A signal sent only to the launcher can wait for its foreground command to return; terminating the launcher does not terminate that command.
If the reaper dies, the launcher reports failure, waits for any in-flight Docker start to finish, and removes the labelled container itself.
If the container is still there after those ten seconds, or a lookup fails or does not answer, the launcher says which, prints the command to inspect the label, and exits nonzero.
Cleanup ignores HUP and TERM and waits for Docker, also for a reaper whose daemon does not answer.
The first interrupt during cleanup says so; a second one stops waiting, prints `docker ps -a --filter label=<this run's label>` and exits 130, while a live reaper and the Docker calls already sent go on.
To investigate leftovers, list `docker ps -a --filter label=legion.test-postgres.pid`, inspect the full label and check that its launcher PID is gone in the launcher's own PID namespace before removing the exact container with `docker rm -f -v <container-id>`.
That PID is not reliable from a different PID namespace.
Do not remove a live run or a container merely because its name matches a substring.
Do not use `pkill -f test-postgres`: it can kill both the launcher and its reaper and leave the container behind.

A server started another way is not the same test.
Two tests of `internal/dispatch/api` that pass on CI's server fail on one whose settings differ in one place each:

- `TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent` bounds the blocks each arm of a search reads at a cut.
  Its ask arm reads 3799 blocks with CI's `max_connections=1030`, and 3802, over its bound of 3800, with `max_connections=400` and nothing else changed.

- `TestASearchReadsTheSegmentAPostingBlockNearItsEndIsSpilledTo` gets HTTP 500 from a server without `pg_textsearch.compress_segments=off` (`postgres-service-settings.sh` says why).

The durable local database of `packages/envoy/scripts/dev-postgres.sh` is such a server: a fixed port, CPU and memory limits, Docker's 64 MiB `/dev/shm`, durable settings, an extra preload of `pg_stat_statements`, and other work's databases beside the test's.
A run of `test-postgres.sh` can still differ from CI in the host's CPU architecture where it is not arm64, on which CI's API job runs.

One group of `internal/dispatch/api`'s tests runs on another server in CI: the priorities read's bound tests (the `api_pg_stat_test` target of `packages/envoy/internal/dispatch/api/BUILD.bazel`) need `pg_stat_statements` preloaded, which the services' one command line does not do, so the envoy-go workflow's race-impossible job starts a second Postgres for them and names it in `DISPATCH_PG_STAT_DATABASE_URL`.
On the server of `test-postgres.sh`, `TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan` stops, saying so; the server of `dev-postgres.sh` preloads the module.
