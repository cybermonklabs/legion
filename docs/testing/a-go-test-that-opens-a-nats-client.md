# A Go test that opens a NATS client

The daemon's NATS tests take their servers from a pool per test binary, each server running inside the test process (`packages/envoy/testnatsinprocess`, the nats-server the module links), on a random port of a loopback address of its own and with its store under the test's `TEST_TMPDIR` when Bazel sets one, and `packages/daemon/internal/testnats` hands each server to one test at a time (`URL`, `JetStream`).
No daemon test reads a NATS server a CI job or a pod started.
A test that wants a client of its own takes it from `testnats.Connect(t, url)`, which names it after the test and closes it when the test ends.
A test that dials the shared server itself leaves a connection nobody named.

When `TEST_UNDECLARED_OUTPUTS_DIR` is set, embedded servers append real startup measurements to `services-start.jsonl`.
Each server has a process-unique `server` identity on `nats-start`, launch `nats-ready`, `nats-jetstream` and `nats-accounts`.
Constructor admission probes use the existing `nats-ready` part with `stage: "admission"`.
Cluster constructors append one `nats-ready` row with `stage: "cluster"` and `members`, without a single `server`.
Later `Cluster.AwaitReady` calls, restarts and pool reuse append no startup rows.
The identity and stage fields are optional so deployed readers can still read the existing parts.
Real-work timing tests keep a nonempty inherited outputs directory and inspect only their newly appended rows.
When the directory is unset, observation helpers read no clocks and allocate no measurement state.

A test whose wall-clock bound must not include JetStream's disk writes takes Envoy's `internal/testnats.StartOnMemoryFilesystem`.
It uses nonempty `TEST_TMPDIR`, or `/dev/shm` only when that variable is unset or empty, and checks that root with `statfs` before creating anything.
A root that is not tmpfs or ramfs fails the test, naming the root and its filesystem type; a root the check cannot read or a platform whose filesystem type the helper cannot check fails too.
It never falls back from a configured root or uses a disk store.
Its test log records the selected root, the filesystem type from that check and the running server's actual `StoreDir`.
For plain `go test`, leave `TEST_TMPDIR` unset or give the run a memory-backed directory of its own.
No helper changes the process environment while parallel tests run.
The bus and listener timing targets use the private tmpfs mount described in [`running-tests-with-bazel.md`](running-tests-with-bazel.md#every-bazel-test-runs-under-linux-sandbox-and-the-host-go-reads-a-full-module-cache).

A test that needs a nats-server release other than the one the module links runs it in the process too, never in a container.
When the test reads only the version a server reports (a refusal of an old server, a version gate), it takes a relay that writes that version into every `INFO` the server sends (`testnats.StartAnnouncing(t, "2.10.29")`;
Envoy's `testnats.Announcing` option), and the server behind it is the linked v2.15.1, which is the control.
When the test's subject is that release's own code, a harness target of `packages/envoy/scripts` builds its package against the release, from the pinned modules in its runfiles, and runs the selected tests (`forced-order.sh -run`, `packages/envoy/scripts/README.md`);
each binary prints the version its server reports (`ConnectedServerVersion`).
Such a target runs under `block-network`, so the modules and checksums it reads are the lists `packages/envoy/scripts/forced-order-inputs.sh` writes, with the network, from its line of `selections.txt`;
`bazel/services-inventory.sh` fails a target with no line, and the `forced_order_offline_<version>_test` targets fail a list that misses a file.
Only a test whose subject is the NATS image itself starts a container, and each such test is a line of `bazel/go/services-r10-exceptions.txt`, which names the approved test-isolation spec version by its content hash.

The fixture reads the server's client connections when a test takes it and again when that test ends, so a connection that was not there at the start and is still there at the end fails the test that left it, naming each one by the id the server gave it and the name its client carries (`packages/daemon/internal/testnats/leakcheck.go`).
A client the fixture opened it also closes, so the next test still gets the server empty;
one it never opened — a child process's, or a raw `nats.Connect` — it records, and the next test to take the server fails at once naming the test that left it, because nothing in this process can close another client's connection.

The daemon's own production clients are named too: `natsauth.Connect` takes the name as a
parameter rather than an option, so no call site can leave one empty, and an operator reading
`/connz` on the Envoy NATS sees which process holds each connection.

A JetStream `no_wait` pull asks the consumer's current pending count; it is not a read of the stream's store.
nats-server stores a published message and sends its publish acknowledgement before its signal goroutine raises the matching consumer's pending count.
A test that publishes messages and must then pull them makes a waiting pull for its batch and waits with the test's own deadline (`testwait.Context(t)`), not a `no_wait` pull or a fixed read timeout:
a loaded machine may delay the signal after the acknowledgement without losing the stored messages.
A test whose claim is the `404 No Messages` answer of an empty consumer still uses `no_wait`.
