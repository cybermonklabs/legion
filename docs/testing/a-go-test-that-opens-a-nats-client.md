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
`StartNkeyAuthorizedInProcess` and `StartNkeyAuthorizedUsersInProcess` start a test-owned embedded server, with each NKey user's permissions, and `StartAnnouncing` one whose clients read another version as its own, for a test whose subject is only the version a server reports.
`testnats.Main` shuts down the in-process servers and ends the image helper, which stops the servers tests left, when the binary ends; the service's servers stop when svcinit stops them, after the tests.

`URL`'s pool is the servers `LEGION_TEST_NATS_URLS` and `LEGION_TEST_NATS_MONITOR_URLS` name, comma-separated in the same order: nats-server 2.15.4 with JetStream, which the target's service starts before the tests and stops after (`bazel/go/services.bzl`).
A target whose tests take the pool one at a time names `nats_jetstream`, one server; one whose tests hold servers at once names `nats_jetstream_pool`, eight, and each test still holds one server alone.
A `go test` outside Bazel names one running server in `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL` instead; with no variable set, `URL` fails the test, naming the services.
A test whose subject is a published release itself takes `StartRelease(t, release, users...)`: 2.15.4 (`testnats.Release`, the clustered hub's) or 2.10.29.
That release's nats-server runs as a process of one helper per test binary, `//packages/envoy/internal/testnats/cmd/natsimage`, which the target holds in its `data` and names in `LEGION_TEST_NATS_IMAGE_HELPER`; it owns each server's start, its wait, its ports, its log and its stop.
The helper runs the nats-server binary that `TESTNATS_SERVER_<release>` (dots as underscores) names by absolute path, with JetStream, its debug and protocol trace, a monitoring endpoint and the test's configuration, on loopback ports the server chooses, and reads both listener URLs from the server's ports file.
Where that variable is unset or empty, the helper refuses the start, naming the variable, and starts nothing.
`daemon_nats_grant_servers_test` names the `nats_servers` tool, which sets `TESTNATS_SERVER_2_10_29` and `TESTNATS_SERVER_2_15_4` to the nats-server binaries Bazel declares (`bazel/tools/defs.bzl`), so the target needs no Docker.
A `go test` outside Bazel builds the helper (`go -C packages/envoy build -o <path> ./internal/testnats/cmd/natsimage`), names that absolute path in `LEGION_TEST_NATS_IMAGE_HELPER`, and sets `TESTNATS_SERVER_<release>` to that release's nats-server.
The build Job of `scripts/e2e/daemon-go-job.sh`, which has no Docker, runs the daemon's grant tests on a helper of its own that serves the same protocol with the nats-server it builds, and names it in `LEGION_TEST_NATS_IMAGE_HELPER` relative to `RUNFILES_DIR` (`scripts/e2e/docs/daemon-go-job.md`).

The Envoy callout expiry test (`//packages/envoy/internal/cipher/natscallout:natscallout_natslive_test`) extracts `nats-server` from the digest-pinned nats-hub image (`@ci_nats_hub`), which runs the nats-server fork's release.
It runs the executable on loopback without Docker, requires it to announce the commit of the nats-server that `packages/envoy/go.mod` replaces, and checks that the server admits the capped credential and keeps the connection open.
The same target's notification-source refusal test starts that server through the same helper, `testnats.StartHubImageServerWithCallout`.

A test that needs a NATS server with no JetStream, such as a Bun suite that reads `LEGION_TEST_NATS_URL`, names the `nats` service (`services = ["nats"]`): nats-server 2.15.4.
The `nats` service gives the test `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`; `nats_jetstream` and `nats_jetstream_pool` give `LEGION_TEST_NATS_URLS` and `LEGION_TEST_NATS_MONITOR_URLS`.

The daemon's own production clients are named too: `natsauth.Connect` takes the name as a parameter rather than an option, so no call site can leave one empty, and an operator reading `/connz` on the Envoy NATS sees which process holds each connection.

A JetStream `no_wait` pull asks the consumer's current pending count; it is not a read of the stream's store.
nats-server stores a published message and sends its publish acknowledgement before its signal goroutine raises the matching consumer's pending count.
A test that publishes messages and must then pull them makes a waiting pull for its batch and waits until `testnats.Context(t)` ends, not a `no_wait` pull or a fixed read timeout:
a loaded machine may delay the signal after the acknowledgement without losing the stored messages.
`testnats.Context(t)` ends before the test's deadline by `testwait.Margin()` or by half of the time left, whichever is less, and it reports a deadline also under `go test -timeout 0`.
A test that reads a consumer's pending count (`NumPending`) after a publish waits until the count reaches the number it wants, then checks it exactly.
A consumer created after the publish is counted from the store and needs no wait.
A test whose claim is the `404 No Messages` answer of an empty consumer still uses `no_wait`.

For requests about a stream or consumer just deleted on a cluster, follow [A request after a delete on a cluster](a-request-after-a-delete-on-a-cluster.md).

For a snapshot restore on a cluster, `testnats.RestoreStream` takes one open connection per member, all in the restore request's account.
The helper refuses a connection that advertises a cluster when no member connections were supplied.
Open those connections before calling the helper: the restore member's upload subscription is ready before its reply, but the other members may not have learned that subscription yet.
The helper tries the first message through each member only on `no responders`, then sends every later message through the first member that answered.
A server error in a chunk reply ends the helper at that chunk, before it sends another chunk or the end of the data.
It does not wait for route news or start another restore; nats-server ends a restore after five seconds without a message.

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

A client writes "envoy nats disconnected" and "envoy nats connection closed" after `Close` returns, to its own logger (`bus.WithLogger`) or, with none, to the process's default logger as it stands when the lines land.
So in a package whose tests swap the default logger to read every record (`logtest.SetDefault`), each client a test opens takes a logger of the test's own.
`bustest.Client`, `bustest.HeldClient`, `bustest.ProvisionURL` and `bustest.ProvisionStream` give their clients one; a client the test opens through package `bus` (`bus.Connect`, `bus.Dial` and each other constructor that takes `bus.WithLogger`), or that a command it runs in-process opens, takes `bustest.Logger(t)`.
Dispatch's tests reach the same names through `envoybustest`: `envoybustest.Logger(t)` and `envoybustest.WithLogger`.

A server the test freezes (`testnats.Server.Freeze`, `FreezeReplies`) keeps each client connected only until the client's keepalive finds it stale.
nats.go pings every 2 minutes by default and drops the connection once a third ping would go out with 2 unanswered, 4 to 6 minutes after the freeze; a client with `bus.WithSilentCutDetection` drops it 2 to 3 seconds after.
A publish or request made while the client reconnects sends nothing: it waits for the connection, or the client refuses it (`bus.ErrReconnecting`).
So a test makes the send it waits for soon after its freeze, in the same test body, not in a parallel subtest that go test may start minutes later, and a wait for that send fails at once when the client has left the connection (`bus.Client.Connected`), as `cmd/listener`'s `sentOnFrozenConnection` does.

The bubble owns every bus and nats.go timer on a `natsgo.NoReconnect` connection created and used only inside `testwait.Bubble` through an in-memory `natsgo.InProcessServer` pipe (`testnats.PipeServer`), except those that nats.go pools.
A connection that the bubble owns so needs no bus client, but one that can dial a socket or leave the bubble still does.
`Request`, `NextMsg`, `FlushTimeout` and `Flush`, which calls it, take their timer from one pool that the whole process shares.
Such a call in a bubble can leave its timer there, and a test outside the bubble that then takes it ends the test binary: "reset of synctest timer from outside bubble".
In a bubble, use their forms that take a context (`RequestWithContext`, `NextMsgWithContext`, `FlushWithContext`), which take no timer from the pool.
