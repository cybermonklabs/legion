# Containers a test starts

Every container a test or a proof script starts carries a CPU limit and a memory limit sized to its work, and is removed when the test stops, except kind's node containers (`scripts/e2e/docs/overview.md` says why) and the Pulumi containers of `packages/envoy/infra/host/live_test.go`, whose released `Listener` component has no CPU or memory inputs.
Tests and the live proofs run on shared dev boxes as well as on CI runners, and an unlimited server can take every core and all the memory of a host that other work shares.

- In Go, set `Resources.NanoCPUs` and `Resources.Memory` in the container's host configuration:
  through `testcontainers.WithHostConfigModifier` for a `Run`, or as the request's
  `HostConfigModifier` for a `GenericContainer` (`packages/envoy/internal/testpg/testpg.go` is one).
  `WithHostConfigModifier` replaces any modifier an earlier option set, so a test that needs a host
  configuration of its own sets the limits in that same modifier.

- A test binary that starts itself again as a helper process links no testcontainers-go.
  That library's package init reads every process on the machine, which cost 7.6 to 11.5 s and 600 to 910 MB of allocation at each start of `internal/daemon`'s test binary on a box that ran 13,000 to 20,000 processes, and the binary pays it at each of its starts.
  Such a test drives its container through the docker CLI, with `--cpus` and `--memory` on `docker create`.
  A developer container on the host's Docker socket reads that socket as its own machine, whose 127.0.0.1 is the container's:
  for the envoy module's testcontainers tests, set `TESTCONTAINERS_HOST_OVERRIDE` to the host as the container reaches it (the bridge gateway, `host.docker.internal`), where testcontainers-go dials their ports.
  No override serves the NATS server of `packages/envoy-client/test/nats-server.ts`:
  it runs on the Docker daemon's network (`--network host`), so a test that starts it needs a Docker that shares the test's network namespace, such as a rootful Docker on the same Linux machine, as CI and the dev boxes have, and in a developer container on the host's socket its start fails and names that namespace.
  The daemon's NATS fixture (`packages/daemon/internal/testnats`) takes its pool from the target's `nats_jetstream` service, a `rules_itest` service that runs the nats-server release Bazel declares and needs no Docker;
  only a test of a published release itself starts a container, through the Testcontainers NATS module in one helper process per test binary, `packages/envoy/internal/testnats/cmd/natsimage`, which links the library so the self-starting test binary does not, and which runs the release's own binary as a process instead where it is given one, on a machine with no Docker ([A Go test that opens a NATS client](a-go-test-that-opens-a-nats-client.md)).
  The event-store Bazel targets start ClickHouse, JetStream and PostgreSQL where needed from declared binaries in the test's sandbox.
  Their ClickHouse configuration (`bazel/clickhouse/config.xml`) writes the query log with a 64 KiB compression block (`max_compress_block_size`), since a wide part of that log takes a compression buffer for each substream it writes, beside the memory the store's own queries take.
  The test starts Redpanda Connect from a declared binary after migrating the store.
  The reader's startup owns cleanup before it waits for readiness, including when that wait gives up.
  Dispatch's `event_store_containers_test` suite runs boot and the two repository checks with separate services.
  The boot starts from an older ClickHouse state built by Bazel and applies the pending migrations; the repository checks start from the current state.
  Two-replica tests give the reader both IPv4 loopback endpoints.
  Two-replica tests use the service controller to stop or kill either ClickHouse process and start it again on the same data.
  ClickHouse Keeper stays up during those faults.
  The standalone Docker rig (`packages/envoy/scripts/telemetry-rig.sh`) still uses the event-store image helper.
  It shares its lifecycle code (`packages/envoy/internal/containerhelper`) with the NATS image helper.

- In a script, `docker run` takes `--cpus` and `--memory` before the image.
  A Postgres whose data directory is a `tmpfs` mount counts that data against its memory limit.
  `scripts/e2e/docs/overview.md` lists each proof's container limits.

- Give a PostgreSQL container that uses `dynamic_shared_memory_type=posix` (the default) at least 1 GiB at `/dev/shm`.
  Use `--shm-size 1g` with `docker run`, `hostConfig.ShmSize = 1 << 30` in Go, `shm_size: 1g` in Compose, or a memory-backed `emptyDir` with `sizeLimit: 1Gi` mounted at `/dev/shm` in Kubernetes.
  Docker's 64 MiB default can fill during a test run, failing a statement with “could not resize shared memory segment … No space left on device” and sometimes forcing the server to restart.
  Docker sets this size at container creation, so a script that reuses the container must refuse one with less.
  Servers using `dynamic_shared_memory_type=mmap`, such as `legion-testpg`, `//bazel/postgres:server` and `corpus-copy.sh`, use files in their data directory instead of `/dev/shm`.

- Remove a container with its anonymous volumes: `docker rm -f -v`, since the Postgres images
  declare a `VOLUME` that a plain `docker rm -f` leaves on the host.
