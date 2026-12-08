# A Go test that opens a NATS client

The daemon's NATS tests share one server per test binary, and `packages/daemon/internal/testnats` hands it to one test at a time (`URL`, `JetStream`).
A test that wants a client of its own takes it from `testnats.Connect(t, url)`, which names it after the test and closes it when the test ends.
A test that dials the shared server itself leaves a connection nobody named.

The daemon's fixture reads the server's client connections when a test takes it and again when that test ends, so a connection that was not there at the start and is still there at the end fails the test that left it, naming each one by the id the server gave it and the name its client carries (`packages/daemon/internal/testnats/leakcheck.go`).
A client the fixture opened it also closes, so the next test still gets the server empty;
one it never opened — a child process's, or a raw `nats.Connect` — it records, and the next test to take the server fails at once naming the test that left it, because nothing in this process can close another client's connection.

The daemon's own production clients are named too: `natsauth.Connect` takes the name as a parameter rather than an option, so no call site can leave one empty, and an operator reading `/connz` on the Envoy NATS sees which process holds each connection.

In Envoy (`packages/envoy`), `internal/testnats.StartInProcess(t, config, serverArgs, anonymous)` uses the existing rig's startup and cleanup without its TCP relay, client listener or monitoring listener.
An Envoy native phase creates the server, its accounts and NKEY user, connection and code under test inside `testwait.Bubble`, with no real listener or network socket.
Pass `nats.InProcessServer(server)` to `testnats.ConnectSeed`; its connection uses `net.Pipe`, and `server.URL()` is only the client's placeholder URL.
`net.Pipe` buffers no write, so a connect whose credential the server refuses ends on the pipe's error, not on the server's refusal; `StartInProcess`'s readiness wait gives its own client a socket's send buffer (`sendBuffered` in `internal/testnats/nats.go`) so that it reads the server's refusal of a client with no credential.
Register each cleanup as its resource is created: the bubble's cleanups stop the store, close the connection, then shut the server down and remove its directory, all before the bubble returns.

In Envoy's session tests, `runNativePhase` runs the TCP phase in the parent, then starts a child copy of the same test binary for the native phase and logs the child's complete stdout and stderr.
The named test reads its marker in that helper and runs only its native phase in the bubble, so the child starts no shared server outside the bubble and no further child.
The native phase runs only in that child because nats.go's process-global timer pool would otherwise carry bubble timers to the package's other tests, where resetting or stopping one ends the binary.

Envoy's TCP phases remain the proof of connection and refusal behaviour, including grant changes through the rig's relay.
`Reload`, `Freeze`, `FreezeReplies` and `Terminate` need that relay, and each fails its test by name on an in-process server.
`StoredOn` needs a client listener, and `AwaitConsumerStored`, `AwaitNoSubscription`, `Subscriptions` and `ConnAccount` find a connection's server only at a relay's address, so none of them works on an in-process server either.
An in-process server's `MonitorURL` answers `""`.

In both Go modules, a JetStream `no_wait` pull asks the consumer's current pending count; it is not a read of the stream's store.
nats-server stores a published message and sends its publish acknowledgement before its signal goroutine raises the matching consumer's pending count.
A test that publishes messages and must then pull them makes a waiting pull for its batch and waits with the test's own deadline (`testwait.Context(t)`), not a `no_wait` pull or a fixed read timeout:
a loaded machine may delay the signal after the acknowledgement without losing the stored messages.
A test whose claim is the `404 No Messages` answer of an empty consumer still uses `no_wait`.
