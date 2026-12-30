# Containers a test starts

Every container a test or a proof script starts carries a CPU limit and a memory limit sized to its work, and is removed when the test stops, except kind's node containers (`scripts/e2e/docs/overview.md` says why).
Tests and the live proofs run on shared dev boxes as well as on CI runners, and an unlimited server can take every core and all the memory of a host that other work shares.

- In Go, set `Resources.NanoCPUs` and `Resources.Memory` in the container's host configuration: through `testcontainers.WithHostConfigModifier` for a `Run` (`packages/envoy/internal/smoke/listener_test.go` is one), or as the request's `HostConfigModifier` for a `GenericContainer`.
  `WithHostConfigModifier` replaces any modifier an earlier option set, so a test that needs a host configuration of its own sets the limits in that same modifier.
  `testbridge.NoPublish()` wraps that modifier, so it goes after the option that sets it, or is applied to a `GenericContainer`'s request once the request holds it: its hook fails the start where a later option replaced the modifier.

- A test binary that starts itself again as a helper process links no testcontainers-go.
  That library's package init reads every process on the machine, which cost 7.6 to 11.5 s and 600 to 910 MB of allocation at each start of `internal/daemon`'s test binary on a box that ran 13,000 to 20,000 processes, and the binary pays it at each of its starts.
  Such a test drives its container through the docker CLI, with `--cpus` and `--memory` on `docker create`.
  A developer container on the host's Docker socket reads that socket as its own machine, whose 127.0.0.1 is the container's and whose network namespace is not the Docker daemon's.
  A container a test starts publishes no host port that Docker chooses ([the rule](a-container-a-test-starts-publishes-no-host-port-that-docker-chooses.md#a-container-a-test-starts-publishes-no-host-port-that-docker-chooses)), so a test dials a container at its address on a Docker network, or a server on the Docker daemon's own network (`--network host`), as the NATS server of `packages/envoy-client/test/nats-server.ts` runs.
  Either needs a Docker that shares the test's network namespace, such as a rootful Docker on the same Linux machine, as CI and the dev boxes have;
  in a developer container on the host's socket such a NATS start fails and names that namespace.
  The daemon's NATS fixture (`packages/daemon/internal/testnats`) takes its pool from the target's `nats_jetstream` service, a `rules_itest` service that runs the nats-server release Bazel declares and needs no Docker;
  a test of a published release itself runs that release's nats-server as a process of one helper per test binary, `packages/envoy/internal/testnats/cmd/natsimage`, which starts no container and refuses, by name, a release whose `TESTNATS_SERVER_<release>` names no binary ([A Go test that opens a NATS client](a-go-test-that-opens-a-nats-client.md)).
  The event-store Bazel targets start ClickHouse, JetStream and PostgreSQL where needed from declared binaries in the test's sandbox.
  The test starts Redpanda Connect from a declared binary after migrating the store.
  Dispatch's `event_store_containers_test` suite runs the boot, the delivery and the two repository checks with separate services.
  Each starts from the current ClickHouse state built by Bazel, and the boot test first removes the newest migration's record, so that the boot applies that migration again.
  Two-replica tests give the reader both IPv4 loopback endpoints.
  Two-replica tests use the service controller to stop or kill either ClickHouse process and start it again on the same data.
  ClickHouse Keeper stays up during those faults.
  Only the first test of a target gets the store that Bazel prepared; each later one drops it and runs every migration again, unless it sets `KeepSchema`, which keeps the schema and empties every table that holds rows.
  Bazel prepares no store for the two replicas: there a test that sets `KeepSchema` keeps the schema only when an earlier test of the same binary reset both replicas and its first migration then applied every migration, with each replica's ledger holding exactly those versions and each replica's uptime showing no start again during it, and otherwise drops the store and migrates both replicas itself.
  A kept pair is emptied on each replica of every row but the migration ledger, and the two-replica cases of `no_loss_test.go` then check on each replica that it lists 43 tables of `events` besides the ledger, `events.bus` among them, the same names as the other replica, and that no row is left in them but, in a refreshed table, one row per snapshot shaped as that snapshot's empty header: a row that is not deleted (`_row_exists`), with `snapshot_rows` 1 and every column but `snapshot_at`, `snapshot_id` and `snapshot_rows` empty, zero or NULL.
  The one-record cases run in two targets, because together they take most of one target's limit on a slow machine: `TestOneRecord` alone in `telemetry_containers_one_record_test`, and `TestOneRecordPart2` to `TestOneRecordPart4` in `telemetry_containers_github_rate_contract_test`.
  `TestOneRecord` may take 300 seconds and each of the other three tests 60, the default for one test, so do not join those three.
  They are in that target for its limit, not its subject: its own two tests need about 10 of the 300 seconds, and a new target may have only 60 for the store's start and its tests together.
  The standalone rig (`packages/envoy/scripts/telemetry-rig.sh`) runs both, and the other targets that take recorded events.

- In a script, `docker run` takes `--cpus` and `--memory` before the image.
  A Postgres whose data directory is a `tmpfs` mount counts that data against its memory limit.
  `scripts/e2e/docs/overview.md` lists each proof's container limits.

- Give a PostgreSQL container that uses `dynamic_shared_memory_type=posix` (the default) at least 1 GiB at `/dev/shm`.
  Use `--shm-size 1g` with `docker run`, `hostConfig.ShmSize = 1 << 30` in Go, `shm_size: 1g` in Compose, or a memory-backed `emptyDir` with `sizeLimit: 1Gi` mounted at `/dev/shm` in Kubernetes.
  Docker's 64 MiB default can fill during a test run, failing a statement with “could not resize shared memory segment … No space left on device” and sometimes forcing the server to restart.
  Docker sets this size at container creation, so a script that reuses the container must refuse one with less.
  Servers using `dynamic_shared_memory_type=mmap`, such as `legion-testpg` and `//bazel/postgres:server`, use files in their data directory instead of POSIX shared memory.

- Remove a container with its anonymous volumes: `docker rm -f -v`, since the Postgres images
  declare a `VOLUME` that a plain `docker rm -f` leaves on the host.
