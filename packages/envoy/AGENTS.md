# Envoy

The Go module `github.com/sjawhar/envoy`:
Legion's event transport (webhooks in, NATS JetStream routing, delivery to agent sessions), the Dispatch server and the secrets broker.
`ARCHITECTURE.md` holds the module's design: its parts, among them the Dispatch server and `infra/`, their boundaries, the invariants and decisions with their reasons, how it is built and deployed, and links to its component notes.
Read `cmd/dispatch/AGENTS.md` before you change the Dispatch server, and `infra/AGENTS.md` before you change `infra/`.
Each package's doc comment holds the rules of that package.

## Local checks

Run each command from `packages/envoy`, unless it names another directory.

- A changed Go package: `go test -tags testhooks -count=1 -run '^TestName$' ./<package>/` for each test the change touches, and `gofmt -l` of each changed Go file.
  Run it again without `-tags testhooks` when the change touches a `//go:build !testhooks` file, the `testhooks` file it stands in for, or a test whose checks differ by build: the tagged run leaves the production side out and still prints `ok`.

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

- A transaction that appends events for more than one owner calls `events.Broker.LockOwners` on all of them before its first `Append`, or two writers can deadlock (`internal/dispatch/events/broker.go`).

- No check asks these questions about a change to the Dispatch server, and a wrong answer gives no caller an error.
  Ask each one of a change that adds what it names:

  - An insert into `events`: does it go through `events.Broker.QueueAppendWithLogins` (`internal/dispatch/events/broker.go`)?
    Otherwise an open page can miss a comment.

  - A migration, a database function or a statement that takes a number from `events_id_seq`: is it an insert into `events` that leaves the number to the column's default (`internal/dispatch/events/horizon.go`)?
    Otherwise an open page can miss an update.

  - A write of the CI record (the tables of `internal/dispatch/cievents`): does it keep the order of the deliveries, as `ApplyBatch` does (`internal/dispatch/cievents/apply.go`)?
    Otherwise an older result can replace a newer one.

  - A new decision for whom a question waits: does it use `AskedOfPersonExpression` (`internal/dispatch/inbox/inboxsql/asks.go`)?
    Otherwise the question can be missing from the right person's Inbox.

  - A saved approval: does it go through `queueReview` (`internal/dispatch/docs/approval_review.go`)?
    Otherwise it can rank below older ones.

  - A document's block index marked as current: does `BlockIndexing.queueStand` (`internal/dispatch/refs/block_stand.go`) mark it?
    Otherwise an old index can replace a newer one.

  - A new comment, document block or block reference, or a change of what the graph says about one: does the same transaction write its node and its links?
    Compare `queueCommentRow` and `queueCommentCreated` (`internal/dispatch/api/comment_create.go`), and `storeArtifact` (`internal/dispatch/api/artifacts.go`).
    Otherwise links show wrong data.

  - A change of an issue's status or parent, or a new issue under a parent: does it ask the parent's rule first, as `writeIssueAttempt` does (`internal/dispatch/api/issue_patch.go`)?
    Otherwise a child can break that rule.

  - A write that can take a label off an issue: does it ask `checkLegionLabelRemoval` first (`internal/dispatch/api/issue_status_rights.go`)?
    Otherwise it can take the issue out of Legion.

  - A write of `search_items`: does its transaction take `lockSearchItemsQuery` before it reads the item, and does it run outside a person's or an agent's write?
    Otherwise an older read can replace a newer row, or that write waits for the worker.
    Database triggers already queue the item for the worker, so such a write does nothing more.

  - A move of a document to another project: does it queue the search rows of the document's comments and asks, and does a test make the move and then search as a reader of each project?
    Otherwise search can miss them or show them in the wrong project.
    The document's own row queues itself.

  - A statement that runs as the server itself or as the tables' owner, and whose answer reaches a reader: what does it let that reader learn?
    The database refuses that role no row, so a read of the graph takes the reader, as `Node` does (`internal/dispatch/refs/graph.go`).
    Otherwise a person sees what they may not.

  - Code behind the caller gate that needs the request's caller: does it take the caller that the gate admitted, from `admittedCallerOf` (`internal/dispatch/api/route_callers.go`)?
    Otherwise it can act for a caller that the gate did not check.

  - A route that stores the text of a comment or a message: does it refuse an ask block in the text, as a new comment does with `blockBoundError(itemblocks.Check(...))` (`internal/dispatch/api/comment_create.go`)?
    Otherwise it shows a question that nobody can answer.

  - A read of the newest review of one document: does it order by `docs.ReviewOrder` (`internal/dispatch/docs/approval_review.go`)?
    Otherwise an older review can count as the newest.

  - A message address built from a session's id: is the id checked first, as `addDirectSession` does (`internal/dispatch/outbox/publisher.go`)?
    Otherwise the message can go to an address that is not that session's.

  - A message that Dispatch sends and that wants no reply: does it leave `expects_reply` out, as `envelope` does (`internal/dispatch/outbox/publisher.go`), and not set it to false?
    Otherwise an old listener drops the message.

  - An edit or a deletion of a comment, a message or an ask: does it take the lock of the item's owner first and read what it changes after that, as `lockedComment` does (`internal/dispatch/api/comment_actions.go`)?
    Otherwise one of two edits made at once is lost.
    A direct message has no owner and needs no lock.

  - A route that writes: is it a row of the API's route table (`internal/dispatch/api/routes_table.go`), whose writes run behind `keyedWrites` (`internal/dispatch/api/request_keys.go`)?
    Otherwise a repeat of the request runs it twice, which only a route such as the sign-out (`internal/dispatch/routes`) takes without harm.

  - A write of a `POST` or a `PATCH`: does it commit in a transaction of the shared pool, as `begin` opens (`internal/dispatch/api/server.go`), and not as a statement on the pool itself?
    Otherwise a repeat of the request can make it twice.
    A write that comes after the request's own and does no harm twice needs none, such as `persistSuggestions` (`internal/dispatch/api/suggestions.go`).

  - Text that is cut and that Dispatch draws with its links: does each reference in it stay whole, as in `refs.FirstLine` and `refs.BlockExcerpt` (`internal/dispatch/refs/heads.go`)?
    Otherwise a part of an issue key can link to another issue.

  - A link of the graph that ends: does the change add a tuple with `Asserted` false, as the removal of a document does (`internal/dispatch/api/artifact_removal.go`), and delete no row of `graph_nodes` or `graph_tuples`?
    Otherwise the history is lost.

- A Dispatch route whose answer holds a credential goes in `answerHoldsSecret` (`internal/dispatch/api/request_keys.go`), or the keyed-write layer persists the credential in its cached answer.
