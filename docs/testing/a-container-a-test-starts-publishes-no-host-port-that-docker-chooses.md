# A container a test starts publishes no host port that Docker chooses

A test, a live proof or a test's skip message never lets Docker choose a host port for a container:
no `-p` or `--publish` that names no host port (`-p 127.0.0.1::5432`), no `-P`, no `docker port` to read one back, and no testcontainers-go request on a bridge network that keeps the bindings testcontainers-go makes.
Docker chooses such a port with an allocator of its own: the port after its last choice in the kernel's local port range (`/proc/sys/net/ipv4/ip_local_port_range`), which it binds without asking the kernel whether another program holds it.
Every `connect()` and every bind to port 0 on the machine takes its port from the same range, so on a busy machine other programs hold ports Docker has not counted.
Docker tries the next port when its bind fails, ten times in all, and then fails the container's start with `failed to bind host port … address already in use`:
the test fails for a cause outside the code under test.
A fixed host port (`-p 127.0.0.1:55432:5432`, a workflow's `services:` ports) is not Docker's choice, and this rule does not reach it.

testcontainers-go v0.41.0 publishes more than a request names.
A request that names no exposed port takes every port the image declares, and its default pre-create hook turns every exposed port into a binding whose host port Docker fills, unless the container runs in another container's network namespace.
So an empty `ExposedPorts` publishes nothing only on the host network.
Testcontainers' reaper, Ryuk, publishes a port Docker chooses too, so it stays off (`TESTCONTAINERS_RYUK_DISABLED=true`):
the Bazel wrapper of a requires-docker test sets it, the CI jobs that run testcontainers outside such a wrapper set it, and so does a developer who runs those tests outside Bazel.

A server gets its address in one of three ways, by what it is:

- A server the test does not test as an image is the Bazel-fetched build, which the target starts:
  Postgres through `services = ["postgres"]` (`//bazel/postgres:server`, `bazel/postgres/pg_server.sh`), and SeaweedFS through `services = ["seaweedfs"]` (`tests3.Start`).
  Each port is bound on loopback first and held, and the server binds beside it, so the kernel chose the port ([Running tests with Bazel](running-tests-with-bazel.md#running-tests-with-bazel)).
  Where no such server is given, nothing starts a container in its place:
  Envoy's `testpg.URL` and `tests3.Start` fail by name under Bazel and on GitHub Actions and skip by name elsewhere, the daemon's tests skip with `testdb.SkipMessage` and fail with it on GitHub Actions, and a live proof refuses by name.
  Each message names the route: `bazel test <the test's target>`, whose service starts the server and sets the variable, and in a Legion pod `legion-testpg` for Postgres.
  `stage1-skeleton.sh` names `bazel test //scripts:stage1_skeleton_test` and `LEGION_E2E_PG_DSN`, and `claude-backend-tmux.sh` runs a cluster of `legion-testpg`'s.

- A server that binds port 0 and logs its port runs on the host's network, where Docker publishes nothing and the kernel chooses the port at the server's own bind.
  NATS runs with `-a <loopback> -p -1`, and `-m -1` where the test reads its monitor, and the test reads `Listening for client connections on <addr>:<port>` and `Starting http monitor on <addr>:<port>` from its log:
  `packages/envoy/internal/testnats`'s `StartImageConfig` and `StartImageReady` (`ImageMonitor` reads the monitor's line), and `packages/envoy/internal/testnats/cmd/natsimage` for each release the daemon's tests start.
  On the host network testcontainers-go's `MappedPort` answers the container's own port, so `PortEndpoint`, `ConnectionString` and `wait.ForListeningPort` name 4222 and not the port the server took:
  the start waits on the log (`wait.ForLog("Server is ready")`) and reads the address from it.
  It then dials that address and fails by name where it cannot, as on a Docker whose network is not the test's (a rootless Docker, Docker Desktop, a remote `DOCKER_HOST`).
  A live proof that needs NATS runs the nats-server it builds with `-p -1` and reads the port from its log the same way (`claude-backend-tmux.sh`, with `lib/rig.sh`'s `report_port`).

- A container with fixed ports of its own runs on a Docker network, in a network namespace of its own where no other program holds those ports, and publishes nothing.
  `testbridge.NoPublish()` (`packages/envoy/internal/testbridge`) is the request option that makes it so:
  it keeps the request's host configuration and clears its `PortBindings` in a `PreCreates` hook, which runs after testcontainers-go's default hook has filled them.
  The test dials the container on the server's own port at its address on its network, which `testbridge.Address` reads from `docker inspect` at each call, so a restarted container's new address is read again:
  the event store's NATS (4222), ClickHouse (8123 and 9000) and reader (4195), the smoke test's NATS and listener (9020), and the canary's `httpd` (80).
  A container whose test reads no port takes the option too:
  the image checks of `smoke/envoyinfra_test.go` and `smoke/rdsbundle_test.go`, `startgate_live_test.go`, and `testnats.StartImageIsolated`, the NATS of the hub task's health check (`nats_monitor_healthcheck_live_test.go`), which its test reaches through `Exec` alone.
  A wait that reads a published port (`wait.ForListeningPort`, `wait.ForHTTP(…).WithPort`) becomes a log wait or the test's own dial of that address.
  A script does the same with the docker CLI:
  no `-p`, and the container's address from `docker inspect -f '{{.NetworkSettings.Networks.bridge.IPAddress}}'` (`scripts/e2e/daemon-dispatch-skew.sh`), or `docker exec` alone (`packages/envoy/scripts/dev-postgres.runtime.test.sh`).
  The host reaches a Docker network only where the Docker daemon shares the host's network:
  CI's test Docker, the job's own Docker, or a rootful Docker on the same Linux machine.
  A script whose `DOCKER_HOST` is not a local socket, or whose dial of that address fails, fails by name.

`//packages/envoy/internal/dockercanary:dockercanary_test` holds CI's test Docker to the bridge form: its declared image's container shows no published host port and answers at its address on the default bridge ([Tests that start containers](running-tests-with-bazel.md#tests-that-start-containers)).
