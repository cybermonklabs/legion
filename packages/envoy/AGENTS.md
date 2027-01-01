# Envoy

The Go module `github.com/sjawhar/envoy`:
Legion's event transport (webhooks in, NATS JetStream routing, delivery to agent sessions), the Dispatch server and the secrets broker.
`ARCHITECTURE.md` holds the module's design: its parts, among them the Dispatch server and `infra/`, their boundaries, the invariants and decisions with their reasons, how it is built and deployed, and links to its component notes.
Read `cmd/dispatch/AGENTS.md` before you change the Dispatch server, and `infra/AGENTS.md` before you change `infra/`.
A package's doc comment, where it has one, holds rules of that package.

## Local checks

Run each command from `packages/envoy`, unless it names another directory.

- A changed Go package: `go test -tags testhooks -count=1 -run '^TestName$' ./<package>/` for each test the change touches, and `gofmt -l` of each changed Go file.
  Run it again without `-tags testhooks` when the change touches a `//go:build !testhooks` file, the `testhooks` file it stands in for, or a test whose checks differ by build: the tagged run leaves the production side out and still prints `ok`.

- The tests of `packages/envoy/internal/dispatch/api` are in 17 packages, one for each subject, at `packages/envoy/internal/dispatch/api/tests/<subject>`:
  `access`, `asks`, `checks`, `conversations`, `delivery`, `documents`, `github`, `going`, `graph`, `inbox`, `issues`, `legion`, `plain`, `rest`, `roundtrips`, `routes` and `search`.
  `go test` panics a package that runs longer than ten minutes (`panic: test timed out after 10m0s`), which reads as a failure of the change under test.
  The deadline is each package's own, and the time that its test binary waits for slots of the test connection budget counts against it.
  A pattern that takes several of them (`./...`, `./internal/dispatch/...`) runs them beside each other on one database service, so each takes longer than it does alone.
  Every command that runs one of these packages whole, by name or in a pattern, passes `-timeout 20m`:

  ```sh
  cd packages/envoy
  go test -tags testhooks -timeout 20m ./internal/dispatch/api/...
  ```

  Every test file of these packages has the `testhooks` build tag.
  Without `-tags testhooks`, `go test` fails such a package that it is given by name (`build constraints exclude all Go files`), and in a pattern it passes over the package and prints nothing about it.
  On a small machine, run one whole Postgres-backed package of the module at a time (`-p 1` with a pattern):
  together they share one database service and the machine's CPU, and there the API's tests and those of `docs` each overran the default.

- To run a named Dispatch API test on the build service, send one Bazel label to the launcher:

  ```sh
  "$LEGION_REMOTE_TEST" --ref "$sha" --owner "$owner" --project "$project" \
    --bazel //packages/envoy/internal/dispatch/api/tests/issues:issues_test \
    --test-arg '-test.run=^TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader$'
  ```

  Set `sha` to the full pushed commit ID, `owner` to the responsible team or login, and `project` to the lowercase Dispatch project key.
  Name the package that holds the test's file.
  On `<subject>_test`, the name filter selects tests from the whole package, not just the first shard.
  The target still applies its configured exclusions and starts its own PostgreSQL.
  It can leave out a test that has a file of its name in the package's `no_database_tests/` or `test_membership/<group>/`:
  send the label of that group's target instead, which `packages/envoy/internal/dispatch/api/tests/parts.bzl` names.
  Most tests of the capability check in `rest` run in three such groups, because together with the package's other tests they fill `rest_test`'s limit.
  A new test in one of the files below needs its empty file in that file's group, or it runs in `rest_test`:
  `capability_matrix_posts` for `capability_matrix_{asks,comments,documents,messages}_test.go`, `capability_matrix_issues` for every other `capability_matrix_*_test.go`, and `capability_checks` for every other `capability_*_test.go` and `unreadable_states_test.go`.

- An added, moved, deleted or edited Go file: `bazel run //:gazelle` from the repository root, then commit the `BUILD.bazel` files it writes.

- A changed contract source in `packages/contracts`: `bun run gen:go` in `packages/contracts`, then commit the `*generated.go` files it writes.

- A changed note in `.dispatch/architecture`, or a component whose layout or dependencies changed: `go run ./cmd/architecture-check ../../.dispatch/architecture`.

- A changed `AGENTS.md` or `ARCHITECTURE.md`: `bun scripts/semantic-line-breaks.ts <file>` from the repository root.

## Traps

- Never edit a generated Go file (`*generated.go`): change its source in `packages/contracts` and regenerate it there.

- `infra/` is a Go module of its own in the root `go.work`, so `./...` here does not build, vet or test it.
  Check a change to a package that `infra/` imports in `infra/` too ([infrastructure dependencies](infra/ARCHITECTURE.md#layers-and-dependencies)).

- Without `DISPATCH_TEST_DATABASE_URL` for Dispatch or `BROKER_TEST_DATABASE_URL` for the broker, most Postgres-backed tests skip, and `go test` still prints `ok`.
  `scripts/database-skips.sh` fails a run on any skip.

- Open a copied bucket in tests with `bus.EnsureKeyValue` on a connection from `internal/bus/bustest`.
  See [Envoy's copied-bucket rules](ARCHITECTURE.md#invariants) and the [bucket command guide](infra/docs/buckets.md) for creation and recovery.

- A program that stores messages in the log sends a new form of message name or text on a stack only once fan-out runs there with a release that reads that form.
  Fan-out writes a gap instead of the copy for a message it cannot read, and never tries that message again.

- See [The Dispatch server](ARCHITECTURE.md#the-dispatch-server) for listener reads, event locks and credential-bearing responses.

- No check asks these questions about a change to the Dispatch server, and a wrong answer gives no caller an error.
  Ask each one of a change that adds what it names:

  - An insert into `events`: does it go through `events.Broker.QueueAppendWithLogins` (`internal/dispatch/events/broker.go`)?
    Otherwise an open page can miss a comment.

  - A migration, a database function or a statement that takes a number from `events_id_seq` by itself: can an open page pass that number before the event is there, and so miss an update?
    Compare `QueueAppendWithLogins` (`internal/dispatch/events/broker.go`), whose insert leaves the number to the column's default.

  - A migration that gives `events` a child table or a partition, or changes `INCREMENT` or `CYCLE` of `events_id_seq`: do the events still stand in one table with numbers that only rise?
    Otherwise a reader can miss events (`internal/dispatch/events/horizon.go`, "Safe horizon").

  - A write of the CI record (the tables of `internal/dispatch/cievents`): does it keep the order of the deliveries, as `ApplyBatch` does (`internal/dispatch/cievents/apply.go`)?
    Otherwise an older result can replace a newer one.

  - A new decision for whom a question waits: does it read `askrows.Person`, or `askrows.AskedOfPersonExpression` where the statement joins the issue and the project itself (`internal/dispatch/asks/rows`)?
    Otherwise the question can be missing from the right person's Inbox.

  - A saved approval: does it go through `queueReview` (`internal/dispatch/docs/approval_review.go`)?
    Otherwise it can rank below older ones.

  - A document's block index marked as current: does `BlockIndexing.queueStand` (`internal/dispatch/refs/block_stand.go`) mark it?
    Otherwise an old index can replace a newer one.

  - A new statement that reads a document block's text: does it read the view `document_block_history`, and not its table `document_block_texts`?
    Otherwise it takes a block for removed once a later release stores the block's text as a range of its version (`ARCHITECTURE.md`, "Invariants").

  - A new comment, document block or block reference, or a change of what the graph says about one: does the same transaction write its node and its links?
    Compare `QueueCommentRow` and `QueueCommentCreated` (`internal/dispatch/api/core/conversationkit/comment_create.go`), and `storeArtifact` (`internal/dispatch/api/documents/artifacts.go`).
    Otherwise links show wrong data.

  - A change of an issue's status or parent, or a new issue under a parent: does it ask the parent's rule first (`ParentStatusConflictOf`, or `createParentConflict` for a new issue, both in `internal/dispatch/api/issues/issuekit/parent_status_rule.go`), as `writeIssueAttempt` does (`internal/dispatch/api/issues/issuekit/issue_patch.go`)?
    Otherwise a child can break that rule.

  - A write that changes a column which a read at a past time takes from the row (`internal/dispatch/asof`): does it append the event that dates the change, or does the same change teach the view to date it?
    For a column of `issues` that `IssueUnchangedAfter` allows (`internal/dispatch/asof/shadows_issues.go`), does it raise `updated_at` too?
    Otherwise past answers change.

  - A write that can take a label off an issue: does it ask `checkLegionLabelRemoval` first (`internal/dispatch/api/issues/issuekit/issue_status_rights.go`)?
    Otherwise it can take the issue out of Legion.

  - A write of `search_items`: does its transaction take `lockSearchItemsQuery` (`internal/dispatch/store/search_items.go`) before it reads the item, and does it run outside a person's or an agent's write?
    Otherwise an older read can replace a newer row, or that write waits for the worker.
    Database triggers already queue the item for the worker, so a write beside the worker's does nothing more.

  - A move of a document or an issue to another project: does a test make the move, and then search as a reader of each project for its comments, asks and messages?
    Otherwise search can miss them or show them in the wrong project.

  - A statement whose answer reaches a reader: can that reader learn something that they may not see?
    No rule of the database checks this.
    Compare `Node` (`internal/dispatch/refs/graph.go`), which takes the reader.

  - Code behind the caller gate that acts for the request's caller: can it act for somebody whom the gate did not admit?
    Compare `AdmittedCallerOf` (`internal/dispatch/api/core/route_callers.go`).

  - A route that stores the text of a comment or a message: can the text hold an ask block, which shows a question that nobody can answer?
    Compare `BlockBoundError(itemblocks.Check(...))` (`internal/dispatch/api/core/conversationkit/comment_create.go`).

  - A read that takes one review for the newest: can an older one come out?
    Compare `docs.ReviewOrder` (`internal/dispatch/docs/approval_review.go`).

  - An address that Dispatch sends a message to, built from a session's id: can the id make it another address, for example with a dot in it, so that the message does not reach that session?
    Compare `addDirectSession` (`internal/dispatch/outbox/publisher.go`), which checks the id.

  - A message that Dispatch sends and that wants no reply: does it leave `expects_reply` out, as `envelope` does (`internal/dispatch/outbox/publisher.go`), and not set it to false?
    Otherwise an old listener drops the message.

  - A change or a deletion of a comment, a message or an ask: can one of two changes made at once be lost?
    Compare `lockedComment` (`internal/dispatch/api/conversations/comment_actions.go`), which takes the lock of the item's owner and then reads what it changes.

  - A route that writes and stands outside the API's route table (`internal/dispatch/api/routes_table.go`): can a repeat of its request do harm?
    Compare `keyedWrites` (`internal/dispatch/api/usecases/request_keys.go`).

  - A write that a route makes: can a repeat of the request make it twice and do harm?
    Compare `MarkRequestKeyCommitted` (`internal/dispatch/api/core/requestkit/request_keys.go`), which marks the request's `Idempotency-Key` in the transaction that makes the write.
    A statement on the pool itself marks no key.

  - Text that is cut and that Dispatch draws with its links: can the cut leave a part of a reference, such as an issue key, which then links to something else?
    Compare `refs.FirstLine` and `refs.BlockExcerpt` (`internal/dispatch/refs/heads.go`).

  - A link or a node of the graph that ends: does every row of `graph_nodes` and `graph_tuples` stay, so that a past time still reads as it was?
    Compare the removal of a document (`internal/dispatch/api/documents/artifact_removal.go`).
