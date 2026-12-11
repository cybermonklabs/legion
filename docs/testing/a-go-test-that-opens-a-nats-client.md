# A Go test that opens a NATS client

The daemon's NATS tests share one server per test binary, and `packages/daemon/internal/testnats` hands it to one test at a time (`URL`, `JetStream`).
A test that wants a client of its own takes it from `testnats.Connect(t, url)`, which names it after the test and closes it when the test ends.
A test that dials the shared server itself leaves a connection nobody named.

The fixture reads the server's client connections when a test takes it and again when that test ends, so a connection that was not there at the start and is still there at the end fails the test that left it, naming each one by the id the server gave it and the name its client carries (`packages/daemon/internal/testnats/leakcheck.go`).
A client the fixture opened it also closes, so the next test still gets the server empty;
one it never opened — a child process's, or a raw `nats.Connect` — it records, and the next test to take the server fails at once naming the test that left it, because nothing in this process can close another client's connection.

The daemon's own production clients are named too: `natsauth.Connect` takes the name as a parameter rather than an option, so no call site can leave one empty, and an operator reading `/connz` on the Envoy NATS sees which process holds each connection.

A JetStream `no_wait` pull asks the consumer's current pending count; it is not a read of the stream's store.
nats-server stores a published message and sends its publish acknowledgement before its signal goroutine raises the matching consumer's pending count.
A test that publishes messages and must then pull them makes a waiting pull for its batch and waits with the test's own deadline (`testwait.Context(t)`), not a `no_wait` pull or a fixed read timeout:
a loaded machine may delay the signal after the acknowledgement without losing the stored messages.
A test whose claim is the `404 No Messages` answer of an empty consumer still uses `no_wait`.

## Envoy bus clients and their connections

A connection on which a test opens a registry, a bus handle or a watcher's `Rewatch` belongs to a bus client.
`bustest.HeldClient` supplies that client, as it does for kvwatch's tests' `bucket`.
The deadlines the bus arms itself for a bucket call (`bus.RequestTimeout`) run on the clock of the client that owns the connection.
They run on the wall clock for a connection no client owns, such as a raw `testnats.Connect` connection.
The fixture holds the client's clock until the shared give-up (`bustest.MovedAtTheGiveUp`).
The client's requests and start wait until that give-up (`bustest.Answered`).

When the test command has a deadline (a nonzero `go test -timeout`), a watch's consumer create is held to that request wait on the client's clock.
The wait ends the create alone, not the watcher it built (`bus.KeyValue.WatchKeys`).
In this bounded mode, no create a test needs answered ends at nats.go's own five seconds on the wall clock.
Under `go test -timeout 0`, `GiveUpAt` has no bound, so `bustest.Answered` supplies no `WithRequestWait`.
`bustest.HeldClient` adds none, and `bus.KeyValue.watchWithin` calls create unchanged when the request wait is nonpositive.
In this unbounded mode, consumer create retains nats.go's five-second machine-clock fallback.

A client whose server the test stops and starts, or a cluster's client, keeps the wall clock.
Its bucket reads wait until the give-up too (`bustest.AnsweredOnTheWallClock`).
A test that ends what runs on the connection closes the client (`bustest.Close`).
The client dials another connection in place of one closed under it.
A connection closed before its first use, or one that only nats.go's own calls use, needs no owner.

The bubble owns every bus and nats.go timer on a `natsgo.NoReconnect` connection created and used only inside `testwait.Bubble` through an in-memory `natsgo.InProcessServer` pipe.
That connection needs no bus client, but one that can dial a socket or leave the bubble still does.

## A request after a delete on a cluster

On a cluster, the leader of a stream's or a consumer's own group answers its delete once that member has applied the removal, and the JetStream meta leader can apply it later (nats-server v2.15.1 `processClusterDeleteStream`, `processClusterDeleteConsumer`).
Until the meta leader applies it, no member may answer a read of that stream or consumer: the meta leader still holds the assignment and its copy still counts the deleted leader as the group's, and the members that applied the removal hold no assignment to answer for (`jsStreamInfoRequest`, `jsConsumerInfoRequest`).
nats.go's `AddConsumer` reads the consumer before it creates it, so a delete and a create of the same consumer meet this at once.
A test can wait for every running member to apply the removal (`testnats.Cluster.AwaitMetaApplied`) before it sends the next request.
Alternatively, it can send its own request through `testnats.AwaitReply`.
Each send has a bounded wait.
`AwaitReply` sends again after no answer or the cluster's no-leader error (10008).
Use the application wait before a request that the test cannot send again.
This includes a request that the code under test sends.
`TestForcedOrderTheRemakeSendsAgainTheConsumerReadNoMemberAnswers` (`packages/envoy/internal/topology/remake_forced_order_test.go`) forces that order on a three-member hub.
