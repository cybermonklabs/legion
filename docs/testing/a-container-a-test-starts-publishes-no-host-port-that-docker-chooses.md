# A container a test starts publishes no host port that Docker chooses

A test never lets Docker choose a host port for a container it starts:
no `-p` or `--publish` that names no host port (`-p 127.0.0.1::5432`), no `-P`, no `docker port` to read one back, and no testcontainers-go request on a bridge network that keeps the bindings testcontainers-go makes.
Docker chooses such a port with an allocator of its own: the port after its last choice in the kernel's local port range (`/proc/sys/net/ipv4/ip_local_port_range`), which it binds without asking the kernel whether another program holds it.
Every `connect()` and every bind to port 0 on the machine takes its port from the same range, so on a busy machine other programs hold ports Docker has not counted.
Docker tries the next port when its bind fails, ten times in all, and then fails the container's start with `failed to bind host port … address already in use`:
the test fails for a cause outside the code under test.
A fixed host port (`-p 127.0.0.1:55432:5432`, a workflow's `services:` ports) is not Docker's choice, and this rule does not reach it.

Outside Bazel, a PostgreSQL container still gets such a port where a variable names no server.
`internal/testpg.URL` of `packages/envoy` starts one while `DISPATCH_TEST_DATABASE_URL` is unset, and the daemon's skip message (`testdb.SkipMessage`) gives commands that start one.
Run those tests with `bazel test`, or set the variable.

testcontainers-go v0.41.0 publishes more than a request names.
A request that names no exposed port takes every port the image declares, and its default pre-create hook turns every exposed port into a binding whose host port Docker fills, unless the container runs in another container's network namespace.
So an empty `ExposedPorts` publishes nothing only on the host network.
Testcontainers' reaper, Ryuk, publishes a port Docker chooses too, so it stays off (`TESTCONTAINERS_RYUK_DISABLED=true`):
the Bazel wrapper of a requires-docker test sets it, a target that loads no image but starts a testcontainers-go container sets it in its own `env` (`//packages/envoy/internal/cipher/natscallout:natscallout_natslive_test`), and the CI jobs that run testcontainers outside such a wrapper set it.
A test that starts a testcontainers-go container in its own process calls `testbridge.RequireReaperOff` before its first testcontainers-go call, which fails the test by name while the variable is not `true`, so a developer who runs the test outside Bazel sets it too.

A server gets its address in one of three ways, by what it is:

- A server the test does not test as an image is the Bazel-fetched build, which the target starts as one of its services ([Optional servers for a target](running-tests-with-bazel.md#optional-servers-for-a-target)).
  On Linux, a bound, non-listening socket holds each kernel-chosen port across local addresses while a server that sets `SO_REUSEADDR` binds beside it.
  Where a target gives no such server, a test that needs it fails by name, or skips by name outside CI, as `tests3.Start` does; the test's message names the route, `bazel test <the test's target>`.

- A server that binds port 0 and logs its port runs on the host's network, where Docker publishes nothing and the kernel chooses the port at the server's own bind.
  The start tells the server to bind port 0 on a loopback address (nats-server's `-a <loopback> -p -1`) and reads the address from the line the server logs once it listens (`Listening for client connections on <addr>:<port>`).
  On the host network testcontainers-go's `MappedPort` answers the container's own port, so `PortEndpoint`, `ConnectionString` and `wait.ForListeningPort` name that port and not the port the server took:
  the start waits on the log (`wait.ForLog`) and reads the address from it.
  It then dials that address and fails by name where it cannot, as on a Docker whose network is not the test's (a rootless Docker, Docker Desktop, a remote `DOCKER_HOST`).

- A container with fixed ports of its own runs on a Docker network, in a network namespace of its own where no other program holds those ports, and publishes nothing.
  `testbridge.NoPublish()` (`packages/envoy/internal/testbridge`) is the request option that makes it so:
  it keeps the request's host configuration, and in a `PreCreates` hook, which runs after testcontainers-go's default hook has filled its `PortBindings`, clears them and turns off `PublishAllPorts`.
  The test dials the container on the server's own port at its address on its network, which `testbridge.Address` reads from `docker inspect` at each call, so a restarted container's new address is read again.
  It sends its HTTP requests there through `testbridge.Client`, which uses no proxy: Go sends a request for any address but a loopback one to the proxy that `HTTP_PROXY` names, and no proxy reaches a Docker network.
  A container whose test reads no port takes the option too, since testcontainers-go publishes the image's ports all the same.
  A wait that reads a published port (`wait.ForListeningPort`, `wait.ForHTTP(…).WithPort`) becomes a log wait or the test's own dial of that address.
  The host reaches a Docker network only where the Docker daemon shares the host's network:
  CI's test Docker, the job's own Docker, or a rootful Docker on the same Linux machine.

No target starts the event store's container helper (`internal/eventstoreimage`): that store's tests run its servers from the binaries Bazel declares.

`//packages/envoy/internal/dockercanary:dockercanary_test` holds a test Docker to the bridge form: its declared image's container shows no published host port and answers at its address on the default bridge ([Tests that start containers](running-tests-with-bazel.md#tests-that-start-containers)).
