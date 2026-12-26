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

- In Dispatch, call the listener before a transaction opens, never inside one: `resolveThenLock` (`internal/dispatch/api/envoy_resolve.go`) runs the call with nothing held, then the write's transaction.

- Lock all event owners before the first append in a transaction that appends for more than one existing owner, or two writers can deadlock.
  Where both issue and project owners are involved, lock the issues first, then the projects, as the Inbox read mark does.
  Call `events.Broker.LockOwners` for `model.Event` values or `store.LockOwners` for `store.Owner` values.
  The SQL function [`owner_lock`](internal/dispatch/store/migrations/20261222175100_baseline.up.sql) takes each group in hashed lock-key order.
  A priority or parent edit holds the deployment dependency lock across the controller's Priority 0 decision and the issue write.

- A Dispatch route whose answer holds a credential goes in `answerHoldsSecret` (`internal/dispatch/api/request_keys.go`), or the keyed-write layer persists the credential in its cached answer.

- Above one replica, Dispatch and the broker can migrate at boot while the previous release still serves the same database.
  Their `Store.Migrate` implementations are in `internal/dispatch/store/store.go` and `internal/cipher/store/store.go`.
  A migration that drops, renames or narrows waits a release (`internal/dispatch/store/README.md`, "Rolling releases").
