# A Go test that opens a NATS client

The daemon's NATS tests share one server per test binary, and `packages/daemon/internal/testnats` hands it to one test at a time (`URL`, `JetStream`).
A test that wants a client of its own takes it from `testnats.Connect(t, url)`, which names it after the test and closes it when the test ends.
A test that dials the shared server itself leaves a connection nobody named.

A daemon live proof whose script starts its own nats-server (`LEGION_E2E_NATS_URL`, `internal/daemon`'s `*_live_test.go` behind `e2e`) skips where the variable is unset and fails there under `GITHUB_ACTIONS=true`, naming the variable and the script (`testdb.SkipOutsideCI`).
A Bun case that needs JetStream on the server `LEGION_TEST_NATS_URL` names gates on `hostGate` the same way (`packages/pi-legion/extensions/controller-start-omp.test.ts`).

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
