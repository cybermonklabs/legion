# A Go test that opens a NATS client

The daemon's `packages/daemon/internal/testnats` pools servers per test binary.
`URL` and `JetStream` hold each server for one test.
A test that wants a client of its own takes it from `testnats.Connect(t, url)`, which names it after the test and closes it when the test ends.
A test that dials the shared server itself leaves a connection nobody named.

The fixture reads the server's client connections when a test takes it and again when that test ends, so a connection that was not there at the start and is still there at the end fails the test that left it, naming each one by the id the server gave it and the name its client carries (`packages/daemon/internal/testnats/leakcheck.go`).
A client the fixture opened it also closes, so the next test still gets the server empty;
one it never opened — a child process's, or a raw `nats.Connect` — it records, and the next test of this binary to take the server fails at once naming the test that left it, because nothing in this process can close another client's connection.

`InProcessURL` and `InProcessJetStream` take a server of a second pool, of servers embedded in the test process, with the same reset and leak check.
A test holds one pooled server of either pool: a second take, by the test or one of its subtests, fails at once.
`StartNkeyAuthorizedInProcess` and `StartNkeyAuthorizedUsersInProcess` start a test-owned embedded server, with each NKey user's permissions.
`testnats.Main` stops the embedded servers when the binary ends.

The daemon's own production clients are named too: `natsauth.Connect` takes the name as a parameter rather than an option, so no call site can leave one empty, and an operator reading `/connz` on the Envoy NATS sees which process holds each connection.

A JetStream `no_wait` pull asks the consumer's current pending count; it is not a read of the stream's store.
nats-server stores a published message and sends its publish acknowledgement before its signal goroutine raises the matching consumer's pending count.
A test that publishes messages and must then pull them makes a waiting pull for its batch and waits with the test's own deadline (`testwait.Context(t)`), not a `no_wait` pull or a fixed read timeout:
a loaded machine may delay the signal after the acknowledgement without losing the stored messages.
A test whose claim is the `404 No Messages` answer of an empty consumer still uses `no_wait`.

For requests about a stream or consumer just deleted on a cluster, follow [A request after a delete on a cluster](a-request-after-a-delete-on-a-cluster.md).

## Envoy bus clients and their connections

A connection on which a test opens a registry, a bus handle or a watcher's `Rewatch` belongs to a bus client.
`bustest.HeldClient` supplies that client, as it does for kvwatch's tests' `bucket`.
The deadlines the bus arms itself for a bucket call (`bus.RequestTimeout`) run on the clock of the client that owns the connection.
They run on the wall clock for a connection no client owns, such as a raw `testnats.Connect` connection.
The fixture holds the client's clock until the shared give-up (`bustest.MovedAtTheGiveUp`).
The client's requests and start wait until that give-up (`bustest.Answered`).
A request whose context names no deadline on a bucket's jetstream handle, such as a write's acknowledgement or a read of a key, waits until that give-up too, not nats.go's own five seconds on the wall clock (`bus.WithJetStreamDefaultTimeout`, which `bustest.Held` sets and no deployed client sets).
A handle opened with a wait of its own (`bus.OpenKeyValueWaiting`) waits that wait instead: the known-session store's handle waits the store's serve wait, `knownBucketServeWait`'s 10 s on nats.go's wall clock unless the test sets `session.WithKnownSessionServeWait`, as the session package's `openKnownOn` does.
So a test on a held client needs no deadline of its own on such a call, except through such a handle whose wait it left alone; under `go test -timeout 0` the call keeps nats.go's five seconds, or the handle's own wait.
A call whose own code bounds a context with no deadline on the wall clock, such as `kvchunk.PurgeMarkers`' `bus.RequestTimeout`, still takes the test's deadline (`testwait.Context(t)`).

When the test command has a deadline (a nonzero `go test -timeout`), a watch's consumer create is held to that request wait on the client's clock.
The wait ends the create alone, not the watcher it built (`bus.KeyValue.WatchKeys`).
In this bounded mode, no create a test needs answered ends at nats.go's own five seconds on the wall clock.
Under `go test -timeout 0`, `GiveUpAt` has no bound, so `bustest.Answered` supplies no `WithRequestWait`.
`bustest.HeldClient` adds none, and `bus.KeyValue.watchWithin` then holds the create to the handle's own wait (`bus.OpenKeyValueWaiting`, the known-session store's serve wait), or calls create unchanged on a handle with none.
In this unbounded mode, such a handle's consumer create retains nats.go's five-second machine-clock fallback.

A client whose server the test stops and starts, or a cluster's client, keeps the wall clock.
Its bucket reads wait until the give-up too (`bustest.AnsweredOnTheWallClock`).
A test that ends what runs on the connection closes the client (`bustest.Close`).
The client dials another connection in place of one closed under it.
A connection closed before its first use, or one that only nats.go's own calls use, needs no owner.

The bubble owns every bus and nats.go timer on a `natsgo.NoReconnect` connection created and used only inside `testwait.Bubble` through an in-memory `natsgo.InProcessServer` pipe.
That connection needs no bus client, but one that can dial a socket or leave the bubble still does.
