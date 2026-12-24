# INFRA-7284 pass after round three: shared context for test workers

Pull request cybermonklabs/legion#10581 (Dispatch issue INFRA-7284): the paged "Referenced by" list.
Two routes, `GET /api/v{1,2}/reference-rows` (a page of an issue's list, `refs.ReferencedByRows`) and `GET /api/v{1,2}/reference-row-count` (`refs.ReferencedByCount`), answer the rows of the whole read (`GET /api/v1/references`, `refs.Edges`) held to the reader's access rule (`refs.ReferencedByQuery.Viewer`).
The head is `1723134c`. You work in your own git worktree at that commit (named in your task); the implementer changes the product code in another worktree at the same time and merges your test files after.

## What the implementer is changing (product code, not yours)

Ruling (dispatch://INFRA-7284/comment/6b50565f-44b2-47b4-ab4d-b14cdf2f74e0): one access rule, in one place, holds every node the page and the count answer or name, own reservation included.

1. A block of a document is held to its document's own reservation (`graph_nodes.visibility = 'author'` on the document's node, keyed by the document's ref_key), as well as to the document's project and the block's own visibility. Such a block is no row of the page or the count for a reader other than the document's author.
2. Every node a page answers names nothing the reader may not read: a node's `parent` of any kind (an issue, a comment, an ask, a message, an item's block such as `comment/<uuid>#b1`, a document, a session) and its `issue_key` are cleared (parent and parent_version to null, issue_key to null) where the reader may not read that parent or issue, by its project or conversation or by its own reservation. The row itself stays. Its `ref` address stays as it is (ruled: an address of a readable node is outside the rule), so a readable comment on a reserved issue keeps its `dispatch://ACME-4/comment/<id>` ref.
   This hold moves into `refs.ReferencedByRows` (the page node and every edge node), so a refs-level test sees it through `ReferencedByRows`; `api.withholdUnreadIssues` is deleted.
3. A reader whose `Viewer.All` is true (no HTTP caller sets it; `refs` tests can) is still held to every reservation: a node reserved for its author, a block of a reserved document, a block of a reserved item. Only the project and conversation rules are skipped for it.
4. The page and the count read the reader's viewer (`access.Resolve`) inside the same repeatable-read, read-only transaction as their rows (main's #12215, `snapshotViewerOf` in api/graph_reader.go). The server gets a test hook: field `referenceReadHooks *referenceReadHooks` on `server`, set from a new `testServerOptions.referenceReadHooks` field, where `type referenceReadHooks struct{ afterViewer func() }` runs right after each route has read the request's viewer and before it reads any row. The implementer adds the type, the server field and the option wiring in api/server_test.go; you write only the test that uses it.

## Rules for your work

- A comment says why, and only where the code cannot show it. The repository's base AGENTS.md now says: "Do not add comments except documentation comments on exported names and tool directives." Add no comments in Go test code beyond a test function's doc comment where the test's intent needs one sentence; add none in TypeScript.
- Extend the existing tests and fixtures; add a new test function only where no existing one covers the behaviour. Each new row must fail at `1723134c` where the behaviour is new (show that run), and must be built so a plausible regression of the rule fails it.
- The pod's memory is shared: one build or test command at a time, each through `flock /legion/scratch/tmp/i7284/build.lock`, with `GOFLAGS=-p=2`. Run only the tests you touch, by name, e.g. `cd packages/envoy && DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN GOFLAGS=-p=2 flock /legion/scratch/tmp/i7284/build.lock go test -p 1 ./internal/dispatch/refs/ -run '^(TestName)$' -count=1`. Never run a whole package or `bazel test //...`. `gofmt -l` your files, and `go vet` the package once at the end.
- Do not commit to your branch; leave your edits uncommitted in your worktree. Do not touch product (non-test) files.
- The pod can be replaced at short notice, and an earlier pod took a worker's unpushed edits with it. After each test you finish, snapshot your edits to origin without moving your branch: `cd <worktree> && git add -A packages && s=$(git stash create) && timeout 300 git push -q origin "$s:refs/heads/legion/INFRA-7284-<your worktree name>-wip" -f` (worktree name wt-refs or wt-api). If the push is slow, let it finish.
- Read these first: /legion/workspaces/cybermonklabs/legion/infra-7284/AGENTS.md, packages/envoy/AGENTS.md if present, docs/testing.md in your worktree.
- Report: each test you added or changed (file, function, row), what it asserts, the command and its last lines at `1723134c` (failing first where new), and anything you could not do.
