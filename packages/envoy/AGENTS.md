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

- A transaction that appends events for more than one owner calls `events.Broker.LockOwners` on all of them before its first `Append`, or two writers can deadlock (`internal/dispatch/events/broker.go`).

- No check sees these faults in the Dispatch server, and no caller gets an error, so a reviewer looks for each of them:

  - An insert into `events` outside `events.Broker.QueueAppendWithLogins` (`internal/dispatch/events/broker.go`): an open page can miss a comment.

  - A write of the CI record (`ci_check_runs`, `ci_check_suites`, `ci_commit_statuses`, `ci_workflow_*`, `ci_lane_*` and `ci_event_*`) from a new place: results can be applied in the wrong order.
    Its writers are `internal/dispatch/cievents`, the CI intake (`ci_event_intake.go` and `ci_event_intake_gaps.go` in `internal/dispatch/delivery`) and the purge command (`cmd/dispatch/ci_purge.go`).

  - A second copy of `AskedOfPersonExpression` (`internal/dispatch/inbox/inboxsql/asks.go`), the rule for whom a question waits:
    the question can be missing from the right person's Inbox.

  - A write of `artifact_reviews` outside `internal/dispatch/docs/approval_review.go`, where `queueReview` saves each approval with its place in the order: an approval can rank below older ones.

  - A document's block index marked as current outside `BlockIndexing.queueStand` (`internal/dispatch/refs/block_stand.go`):
    an old index can replace a newer one.

  - A write of a `comments`, `document_blocks` or `block_refs` row in a transaction that leaves the row's graph record behind: links can show wrong data.
    A new comment's record is written by `graphstore.QueueAuthored`, beside `queueCommentRow` (`internal/dispatch/api/comment_create.go`) and in `answerCommentDelivery` (`internal/dispatch/api/comment_delivery.go`), and a document's by `BlockIndexing.Queue` (`internal/dispatch/refs/blocks.go`).
    An update of only what the graph does not state, such as an anchor's quote or a block's excerpt, needs no graph write.

  - An issue's status or parent written by SQL without the parent's rule being asked first: a child can break it.
    A change asks `parentStatusConflictOf`, as `writeIssueAttempt` does (`internal/dispatch/api/issue_patch.go`), and a new issue asks `createParentConflict` (`internal/dispatch/api/issue_create.go`).

  - A change of an issue's labels that skips `checkLegionLabelRemoval` (`internal/dispatch/api/issue_status_rights.go`): it can take the issue out of Legion.

  - A write of `search_items` that does not take `lockSearchItemsQuery` first in its transaction: an older read can replace a newer row, and search answers wrongly.
    A request must not write `search_items` itself, because it then waits for the worker's batch, which can take seconds: a person's or an agent's write puts one row in `search_items_queue` instead.
    The one exception is `drainSearchItemsBeforeSearch` (`internal/dispatch/api/search_bm25.go`), which runs only where no worker does.

- A Dispatch route whose answer holds a credential goes in `answerHoldsSecret` (`internal/dispatch/api/request_keys.go`), or the keyed-write layer persists the credential in its cached answer.
