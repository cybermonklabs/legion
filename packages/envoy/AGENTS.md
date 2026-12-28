# Envoy

The Go module `github.com/sjawhar/envoy`:
Legion's event transport (webhooks in, NATS JetStream routing, delivery to agent sessions), the Dispatch server and the secrets broker.
`ARCHITECTURE.md` holds the module's design: its parts, among them the Dispatch server and `infra/`, their boundaries, the invariants and decisions with their reasons, how it is built and deployed, and links to its component notes.
Read `cmd/dispatch/AGENTS.md` before you change the Dispatch server, and `infra/AGENTS.md` before you change `infra/`.
Each package's doc comment holds the rules of that package.

## Local checks

Run each command from `packages/envoy`, unless it names another directory.

- A changed Go package: `go test -count=1 -run '^TestName$' ./<package>/` for each test the change touches, and `gofmt -l` of each changed Go file.

- An added, moved, deleted or edited Go file: `bazel run //:gazelle` from the repository root, then commit the `BUILD.bazel` files it writes.

- A changed contract source in `packages/contracts`: `bun run gen:go` in `packages/contracts`, then commit the `*generated.go` files it writes.

- A changed note in `.dispatch/architecture`, or a component whose layout or dependencies changed: `go run ./cmd/architecture-check ../../.dispatch/architecture`.

- A changed `AGENTS.md` or `ARCHITECTURE.md`: `bun scripts/semantic-line-breaks.ts <file>` from the repository root.

## Traps

- Never edit a generated Go file (`*generated.go`): change its source in `packages/contracts` and regenerate it there.

- `infra/` is a Go module of its own in the root `go.work`, so `./...` here does not build, vet or test it.
  Check a change to a package that `infra/` imports in `infra/` too (`ARCHITECTURE.md`, "The infrastructure module").

- Without `DISPATCH_TEST_DATABASE_URL` for Dispatch or `BROKER_TEST_DATABASE_URL` for the broker, most Postgres-backed tests skip, and `go test` still prints `ok`.
  `scripts/database-skips.sh` fails a run on any skip.

- No listener creates a bucket it copies (`bus.CopiedBuckets`): a bucket deleted under a running writer and created again loses every write its stream acknowledged, so a listener that finds one missing answers each write that needs it 503 and names it on `/healthz`, and creates nothing.
  The package comment of `infra/buckets` says how `envoy-infra buckets` makes and recreates a copied bucket.
  The known-session bucket is the one a listener serves without; code opens a copied bucket with `bus.EnsureKeyValue` and creates it only on a test fixture's connection (`internal/bus/bustest`).

- No tool finds these in a change to Dispatch's writes, so look for them in review:

  - an advisory lock taken outside its row in the registry (`internal/dispatch/store/advisorystore`);

  - a call to another service while a write transaction is open: `resolveThenLock` (`internal/dispatch/api/envoy_resolve.go`) makes the call first;

  - a write over a separate pool or a raw connection that `keyedwrite` leaves out: from a write route that takes no key, or in a batch, a `CopyFrom` or a transaction that starts through an interface, `pgx.BeginFunc` included;

  - work outside its transaction that a new attempt does again, where the pull request does not say why doing it twice is safe.

- A Dispatch transaction that can wait for longer than about 10 seconds for something outside Postgres, such as the load of a document or the write of a command run's approved row on another connection, ends that wait by a limit of its own (`store.Within`) and gives the limit to `store.AllowIdle` or `store.AllowIdleDuring` (`internal/dispatch/store/idle_transaction.go`): Postgres ends a session that sits idle in a transaction for longer than 15 seconds.

- A transaction that appends events for more than one owner calls `events.Broker.LockOwners` on all of them before its first `Append`, or two writers can deadlock (`internal/dispatch/events/broker.go`).

- A Dispatch route whose answer holds a credential goes in `answerHoldsSecret` (`internal/dispatch/api/request_keys.go`), or the keyed-write layer persists the credential in its cached answer.
