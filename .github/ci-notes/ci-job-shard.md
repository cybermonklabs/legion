# Notes for the shard job

Derivations of `.github/workflows/ci.yaml#shard`.
A value's own arithmetic stays beside the value.

[Source context for “The shard, browser and lint jobs run the plan's entries” copied from ci.md](ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries)
[Source context for “The services every shard job starts” copied from ci.md](ci.md#the-services-every-shard-job-starts)
[Source context for “The router: every check a pull request or the merge queue runs” copied from ci.md](ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs)

## The shard, browser and lint jobs run the plan's entries

The shared `.github/actions/setup-bazel` action alone enables unprivileged user namespaces for every shard entry before its configuration groups run.
The shard caller leaves `restore-cache` and `restore-disk-cache` at their `true` defaults, so the action runs its namespace step.
The machine watch needs its own user, mount and PID namespaces and a private tmpfs mount.
The launcher's role-namespace tests need these namespaces too.

The tests still fail rather than skip when their namespace prerequisites are refused under `GITHUB_ACTIONS=true`.

## The services every shard job starts

Every shard job starts the Postgres service on port 5432, on `.github/scripts/postgres-service-settings.sh --command`'s command line and read back by its step, a second Postgres on port 5433 that preloads `pg_stat_statements` (#why-every-shard-job-starts-a-second-postgres), and the NATS service on port 4222, the copy of nats:2.15.1, on the command line `--jetstream`.
The image's default configuration does not enable JetStream.
The service passes `--jetstream` to the image's nats-server entrypoint, so `command:` holds flags, not an executable name.
A shard holds labels of every configuration of its architecture, so it starts every service a test of any of them reaches.
The job's `env:` sets each Postgres address to a fixed string: LEGION_TEST_PG_DSN, DISPATCH_TEST_DATABASE_URL, BROKER_TEST_DATABASE_URL, LEGION_E2E_PG_DSN and DATABASE_URL name the 5432 service.

The job's `env:` sets no NATS address, so a test of any other configuration sees neither LEGION_TEST_NATS_URL nor LEGION_TEST_NATS_MONITOR_URL, although `.bazelrc`'s ci configuration forwards both names.
The daemon's Go tests need this: `packages/daemon/internal/testnats` fails a test that sees one of the two without the other, and with neither set each test binary starts NATS servers of its own.
The daemon-go and envoy-go jobs that the shard replaced set neither name, so their tests ran on servers of their own too.
Setting LEGION_TEST_NATS_MONITOR_URL as well is no fix.
With both names set, every daemon test binary uses the one service and empties it for each test.
`packages/daemon/internal/testnats` allows that for one test binary at a time (`go test -p 1`), and a shard runs many daemon test targets at once.

Until INFRA-8065's `bazel/go/services-kept.txt` lands, a shard starts these services as the jobs it replaced did; the pull request that lands second of the two makes each shard start the services its labels' lines name (dispatch://INFRA-8065/comment/8717c57c-62a0-4487-b199-e79922c61adc).

## The router: every check a pull request or the merge queue runs

Job: `shard`
Jobs started: at most 11
Runner: the entry's
What it does: the plan's shard entries, six x86-64 and five arm64 (.github/ci-notes/ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries)

## Why every shard job starts a second Postgres

The priorities read's four tests over its corpus of production's counts run on a Postgres that
preloads `pg_stat_statements` (`//packages/envoy/internal/dispatch/api:api_pg_stat_test`): the
bound's test reads each statement's database time from it, and INFRA-5791's checks run the four
on such a server. A server loads that module only at its start, and the job's Postgres service
starts on the one command line `.github/scripts/postgres-service-settings.sh --command` prints,
which `check-workflow-files.sh`'s rule 7 holds every Postgres service to and which preloads
nothing. So each shard job's step "Start a Postgres that preloads pg_stat_statements"
(`.github/workflows/ci.yaml`) starts one more Postgres, from the service's own image, which the
runner already holds, on port 5433, with the settings those checks name, and holds it to
preloading the module before Bazel runs; `api_pg_stat_test`'s configuration names it in
DISPATCH_PG_STAT_DATABASE_URL. A shard starts it whichever labels the plan gave it, since any
arm64 entry can hold that target. Its 3 minutes bound the seconds a server takes to start.
