# Containers a test starts

Every container a test or a proof script starts carries a CPU limit and a memory limit sized to its work, and is removed when the test stops, except kind's node containers (`scripts/e2e/docs/overview.md` says why) and the Pulumi containers of `packages/envoy/infra/host/live_test.go`, whose released `Listener` component has no CPU or memory inputs.
Tests and the live proofs run on shared dev boxes as well as on CI runners, and an unlimited server can take every core and all the memory of a host that other work shares.

- In Go, set `Resources.NanoCPUs` and `Resources.Memory` in the container's host configuration through `testcontainers.WithHostConfigModifier` on a `Run` (`packages/envoy/startgate/startgate_live_test.go` is one).
  `WithHostConfigModifier` replaces any modifier an earlier option set, so a test that needs a host configuration of its own sets the limits in that same modifier.
  `testbridge.NoPublish()` wraps that modifier, so it goes after the option that sets it: its hook fails the start where a later option replaced the modifier.

- A test binary that starts itself again as a helper process links no testcontainers-go.
  That library's package init reads every process on the machine, which cost 7.6 to 11.5 s and 600 to 910 MB of allocation at each start of `internal/daemon`'s test binary on a box that ran 13,000 to 20,000 processes, and the binary pays it at each of its starts.
  Such a test drives its container through the docker CLI, with `--cpus` and `--memory` on `docker create`.
  `TestThisTestBinaryLinksNoTestcontainers` in the daemon's `internal/daemon` calls `internal/testbinary`'s `LinksNoTestcontainers`, which fails when the library is linked again;
  `.github/scripts/testcontainers_links.py` holds every command and every self-starting test binary of both modules to the same rule in CI and names the import chain.
  A developer container on the host's Docker socket reads that socket as its own machine, whose 127.0.0.1 is the container's and whose network namespace is not the Docker daemon's.
  No container a test starts publishes a host port that Docker chooses ([A container a test starts publishes no host port that Docker chooses](a-container-a-test-starts-publishes-no-host-port-that-docker-chooses.md#a-container-a-test-starts-publishes-no-host-port-that-docker-chooses)), so a test dials a container at its address on a Docker network, or a server on the Docker daemon's own network (`--network host`), as the NATS servers of `packages/envoy-client/test/nats-server.ts` and of `packages/envoy/internal/testnats`'s image starts run.
  Either needs a Docker that shares the test's network namespace, such as a rootful Docker on the same Linux machine, as CI and the dev boxes have; in a developer container on the host's socket such a NATS start fails and names that namespace.
  The daemon's NATS fixture (`packages/daemon/internal/testnats`) takes its pool from the target's `nats_jetstream` service, a `rules_itest` service that runs the nats-server release Bazel declares and needs no Docker; only a test of a published release itself starts a container, through the Testcontainers NATS module in one helper process per test binary, `packages/envoy/internal/testnats/cmd/natsimage`, which links the library so the self-starting test binary does not, and which runs the release's own binary as a process instead where it is given one, on a machine with no Docker ([A Go test that opens a NATS client](a-go-test-that-opens-a-nats-client.md)).
  The event store's fixture (`packages/envoy/internal/dispatch/telemetry/telemetrytest`) does the same for the self-starting test binaries of `cmd/dispatch` and `cmd/listener`: one helper process per test binary, `packages/envoy/internal/eventstoreimage`, which the target holds in its `data` and names in `TELEMETRY_STORE_IMAGE_HELPER`, runs the store's ClickHouse, NATS server and reader and removes them when the test binary ends.
  A store of two replicas (`telemetrytest.Options.Replicas`) runs two ClickHouse servers capped at 1 GiB each and one Keeper at half a CPU and 256 MiB, so its targets reserve 3,000 MB; the helper stops, kills (SIGKILL, through testcontainers' Docker client) and starts again one server of it, the one rig that drives Docker by hand.
  Both helper commands serve one lifecycle, `packages/envoy/internal/containerhelper`.
  The Postgres Dispatch boots on beside the store is the target's own server (`services = ["postgres"]`, `telemetrytest.DispatchDatabaseURL`), which starts no container.

- In a script, `docker run` takes `--cpus` and `--memory` before the image.
  A Postgres whose data directory is a `tmpfs` mount counts that data against its memory limit.
  `scripts/e2e/docs/overview.md` lists each proof's container limits.

- Give a PostgreSQL container that uses `dynamic_shared_memory_type=posix` (the default) at least 1 GiB at `/dev/shm`, as CI's PostgreSQL services have.
  Use `--shm-size 1g` with `docker run`, `hostConfig.ShmSize = 1 << 30` in Go, `shm_size: 1g` in Compose, or a memory-backed `emptyDir` with `sizeLimit: 1Gi` mounted at `/dev/shm` in Kubernetes.
  Docker's 64 MiB default can fill during a test run, failing a statement with “could not resize shared memory segment … No space left on device” and sometimes forcing the server to restart.
  Docker sets this size at container creation, so a script that reuses the container must refuse one with less.
  Servers using `dynamic_shared_memory_type=mmap`, such as `legion-testpg`, `//bazel/postgres:server` and `corpus-copy.sh`, use files in their data directory instead of `/dev/shm`.

- Remove a container with its anonymous volumes: `docker rm -f -v`, since the Postgres images
  declare a `VOLUME` that a plain `docker rm -f` leaves on the host.
