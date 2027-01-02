# e2e/stub

In this file, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.

## The stubbed layer

`bun run e2e:stub` runs the `*.stub.e2e.ts` rows in real browsers without a Go server or Postgres.
Rows use typed, scenario-local answers through `fixtured()` (`e2e/stub/fixtures/fixtured.ts`) or replay
the HTTP archives that `bun run e2e:stub:record` captures under `e2e/__recordings__/` through
`stubbed(seed)` (`e2e/stub/stub-test.ts`).
The typed answers are the shared fake in `e2e/fake/`: its worlds, endpoints and live frames.
`fixtured()` answers a row's requests from it, and `bun run ui` serves the same fake to a page
in the Vite dev server (`e2e/fake/server.ts`), so a row and a page drawn by hand see the same
answers.
The projects use Chromium, WebKit and Firefox.
Install them with `bun run e2e:install`.

The recording contract check derives stored-text display-tree requirements from every active API schema.
Recorded event payloads use the same field inventory, including fields declared only in v2.

A stubbed row asserts what the browser does with a fixed answer. Four kinds of claim stay on the
real stack: what the server decides, a read of the row's own write, a frame the server sends, and
a clock. A stubbed row skips only inside its own body: a `describe`-level skip whose condition
reads a worker fixture is seen by neither the row map nor the replay (`e2e/tools/row-map.ts`).

The replay answers a bounded set of URLs, `REPLAYED_ROUTES` (`e2e/stub/recording.ts`): every
`/api/v1`, `/api/v2`, `/api/github` and `/auth/whoami` request. Within that set `capturable()`
keeps every request but the writes that carry a secret, in the body or in the answer, because a
recording is committed to a public repository. A row that sends such a write stays on the real
stack. A request the replay takes and the recording does not answer is aborted, and the row fails
at teardown in every stub project, naming each such request in `requestKey`'s form
(`e2e/stub/known-misses.ts`): the method, the path, the query with
its names sorted and each repeated name in the order the page sent it, and, for a write, `body:`
and the SHA-256 of the body, so no body text is written down. The ids in that form are the
ones the committed recording holds, so they stand until the row is recorded again; an entry for a
row that mints an id each run may write `{uuid}` in that one place, which stands for one id there
and matches nothing else.
A request outside that set reaches the static file server instead, which
answers any path under `/api` or `/auth` with a 404 that names itself
(`e2e/stub/static-server.ts`), so it is never counted as an unanswered request and never fails a
row here.

Replay changes the origin of a recorded request URL to the stub server's origin.
It keeps the request body as recorded, including literal text that contains the recorded origin.
Replay matches every request but a GET by method, URL and body bytes.

An issue's page left open for a second marks the issue as read. A row that checks only how such a
page looks can end its seed with `markIssuesRead` (`e2e/stub/read-issues.ts`), after the last
write that adds an event: the server then holds the mark already, and the page sends none. A row
about unread state, or about a page marking an issue as read, seeds no such mark.
A recording answers only what one run sent, so a request the page sends only at
some speeds has no recorded answer. After a row's last step, a recording run keeps recording until
the page has had no read in flight for one and a half seconds, and fails when a read still has no
answer fifteen seconds after the row's end (`capturedReads`, `e2e/stub/recording.ts`). A replay is
faster than the run that recorded it, so it can send before
its last step a read that the recording run sent just after it, or that was still in flight. The
replay answers two kinds of such reads from the
`/api/v1/reference-reads` answers the recording holds. When the page asks for reads in batches other
than the recorded ones, it builds the batch from the recorded members, if they hold one answer for
each read. When the page sends alone a read that the recording holds only in batches, it answers
with the member's body, if every batch that names the read answers it with status 200 and the same
body.
A row that leaves a view before the view's reads go out, such as a key that moves to the next card
or a Back right after a page opens, can call `settleReads(page)` (`e2e/stub/stub-test.ts`) before
it leaves: while it records, the run waits there as it waits after the row's last step, so the
recording holds the reads of that view; a replay and a row on the real stack go on at once. Such a
wait comes before a known miss.
A file names its known unanswered requests, reads and writes
alike, in `test.use({ abortsUnanswered: knownMisses(...) })`, each by row, project and that whole
form, so an entry exempts the one request it names: another id, another value, another parameter,
another body, another route, another row or another project still fails the row. `knownMisses`
wraps the entries in an
object because Playwright reads an array given to `use` as a value and its fixture options.

The replay finds a recorded answer as Playwright's `routeFromHAR` does (`e2e/stub/har-lookup.ts`),
but a `POST` with a body never takes the answer to one without a body, or the other way round.
In Chromium it answers through a DevTools `Fetch` session that takes only the replayed URLs
(`replayByFetch` in `e2e/stub/replay.ts`), because a Playwright route on a page turns off the
browser's HTTP and code caches, and then each load of the page fetches and compiles the whole SPA
again. In WebKit and Firefox it answers through one `page.route` (`replayByRoute`). A Chromium page
moves to `page.route` before the first route a row adds with `page.route` or `context.route`, so
the row's own route still runs before the replay; that page then loads without the caches.

A typed fixture gives each row its own scenario data and composes the endpoints it needs.
Each endpoint names the method, path and supported query parameters and answers from the scenario.
Use the generated API result type for the response. The fixture runner serves the stub server's
origin, aborts requests outside the model and reports them when the row ends.

`bun e2e/tools/row-map.ts` generates the row map and prints it. Git does not keep the map.
`--write` writes it to `e2e/row-map.md`, which git ignores, so no commit keeps the file.

Each spec file declares in its own header whether its rows run stubbed or on the real stack: a
JSDoc tag that is the last part of the `/**` comment starting at the file's first byte.
`@stack real` is followed by the server behaviour its rows need, and `@stack stub` by why a
recording or a builder can answer them. The text runs to the end of the comment, so doc text may
stand before the tag:

```ts
/** @stack real a claim is taken, refused and released by the server, and the page reads back
 *  what it decided */
```

The name still routes the file: a `*.stub.e2e.ts` file runs in the `stub` and `stub-phone`
projects, and in their twins in WebKit and Firefox (`stub-webkit`, `stub-webkit-iphone`,
`stub-firefox`) for the rows those select. Each declares `@stack stub`; every other spec file
declares `@stack real`.
`e2e/stub/stack-declaration.ts` is the one reader of the tag.
The row map's generation reads every spec file's declaration before it lists a row, and refuses a
file with no declaration, a declaration with no text, two declarations, or a choice its name does
not agree with, naming each file and its fault.
`bun e2e/stub/stack-declaration.ts` prints each spec file with its choice and its text as JSON.

Normal stub runs need no environment variables. Playwright starts the static server on a port
assigned by the operating system and passes that port to its workers. The server exits when
Playwright closes its input pipe.

`DISPATCH_E2E_STUB_RECORD=1` makes rows using `stubbed(seed)` capture their answers from the real harness.
`DISPATCH_E2E_STUB_RECORDINGS` selects the output directory for a capture or the input directory for replay.
`DISPATCH_E2E_STUB_ONLY=1` tells `globalSetup` to skip the real-stack setup for a stub-only replay.

No workflow in this repository records the rows again.
Run `bun run e2e:stub:record` with a fresh output directory to regenerate the remaining archives.
To refresh one project's recordings, delete its directory under `e2e/__recordings__/`, run
`bun run build:contracts` and `bun run build:web:test`, then run
`DISPATCH_E2E_STUB_RECORD=1 bunx playwright test --config e2e/playwright.config.ts --project=<project>`
and commit the directory that run writes.
Replace the generated project directories as a unit so files for removed rows do not survive the refresh.

`e2e/stub/recordings-contract.test.ts` wants a display tree for each stored text of a recorded
answer. Two reads may leave out the `Dispatch-Trees: 1` header, and their answers then hold no
tree: an issue's `coverage`, and its `results` with exactly `results=standing&comparisons=none`. A
page that reads one of the two without the header must draw none of its texts. The test does not
check that.
