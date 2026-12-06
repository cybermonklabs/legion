# e2e/stub

In this file, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.

## The stubbed layer

`bun run e2e:stub` runs the stubbed layer: the rows of the `*.stub.e2e.ts` files, in a real
browser with no Go server, Postgres or fake in the run. A file that declares its `test` with
`stubbed<Scene>()` (`e2e/stub/stub-test.ts`) answers its rows from the typed builders of
`e2e/stub/answers/`: each row's list in `answers/rows/` names the inventory entries it is
served, `bun run e2e:stub:inventory` prints every entry with its route, status and builder, and
`bun run e2e:stub:values` (CI's `stub-values` job) checks each entry against the real server. A
file that still declares its `test` with `stubbed(seed)` replays the answers
`bun run e2e:stub:record` recorded under `e2e/__recordings__/`.

The value test's row check and table proof compare reads before and after a write.
An HTTP inventory entry can declare `varies`, the JSON pointers of fields answered anew for
each request with no stored state, such as a search's `/took_ms`.
Neither check counts changes under those pointers, even when two earlier reads agree.
Other fields still count, including `minted` fields such as a stored `updated_at`.
Row-check failures list the fields that changed.

Document entries supply markdown and the ordered ids from the matching `/blocks` answer.
The fixture builds their Yjs state instead of replaying socket recordings. The value test
applies every server `Update` and `SyncStep2` to one document before comparing it: a server can
send the full document in an `Update` followed by an empty `SyncStep2`.

A stubbed row asserts what the browser does with a fixed answer. Four kinds of claim stay on the
real stack: what the server decides, a read of the row's own write, a frame the server sends, and
a clock. A stubbed row skips only inside its own body: a `describe`-level skip whose condition
reads a worker fixture is seen by neither the row map nor the replay (`e2e/tools/row-map.ts`).

`bun e2e/tools/row-map.ts` generates the row map and prints it. Git does not keep the map.
`--write` writes it to `e2e/row-map.md`, which git ignores, so no commit keeps the file.
`e2e/__tests__/row-map.test.ts` generates the map on each run and fails on each refusal of the
tool. CI generates the map in each run of `dispatch-ui-harness`, the job of
`.github/workflows/ci-job-dispatch-ui.yaml` that runs that test.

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
projects and declares `@stack stub`, and every other spec file, each `*.multiprocess.e2e.ts` file
among them, declares `@stack real`. `e2e/stub/stack-declaration.ts` is the one reader of the tag.
The row map's generation reads every spec file's declaration before it lists a row, and refuses a
file with no declaration, a declaration with no text, two declarations, or a choice its name does
not agree with, naming each file and its fault.
`bun e2e/stub/stack-declaration.ts` prints each spec file with its choice and its text as JSON.

A part's `page-words-<letter>.ts` holds the
tables that the part adds, each a named export that it lists in `unasked` or `answers`. Under
`add`, it holds the part's new keys for a table that `page-words.ts` declares. The open parts are
J, L, M, N, S, T, U, W, X, Y and Z. Dashboard keeps its words the same way in
`page-words-dashboard.ts`, which also takes in the ask body's list
(`web/src/features/ask-body/ask-body-words.ts`) and the decision card's
(`web/src/features/decision-card/decision-card-words.ts`).
Threads keeps its words the same way in `page-words-threads.ts`.

TypeScript reads the keys of a table where the table is declared. The tables
`PRESET_NAMES`, `CHECK_WHEN_WORDS`, `RESULT_STANDS_WORDS`, `DELIVERY_STATE_WORDS` and
`AUTHOR_KIND_WORDS` take keys only in `page-words.ts`, because a closed type fixes their keys. The
type of a part's `add` gives each of them the type `never`, so the type check refuses words for
one of them in a part's file whose `add` has a literal type, with or without `satisfies PartWords`.
A case of `page-words.test.ts` refuses such a key, and a key for a table that `page-words.ts` does
not declare, in any part's file whatever the type of its `add`, and names the file and the table
(`page-words-parts.ts`, `PartWords.add`).

The four
tables of `page-structure.ts`, and code in `page-words.ts`, stay shared. A key that two files give
fails `page-words.test.ts`, which names the key and both files.

The stubbed layer reads three variables of its own, and a run that is not recording needs none
of them. `DISPATCH_E2E_STUB_RECORD=1` makes the stubbed rows meet the real harness and write
what they fetched (`bun run e2e:stub:record`). `DISPATCH_E2E_STUB_PORT` moves the static file
server off 4319, which is what a second checkout on one machine needs, since the server refuses
to reuse one already listening rather than serve another checkout's build. And
`DISPATCH_E2E_STUB_RECORDINGS` points a run at a set of recordings other than the committed
one, which the nightly's re-record job uses so that it can see a committed recording no row
writes any more. A fourth, `DISPATCH_E2E_STUB_ONLY=1`, is how the config carries "this run is
the stubbed layer alone" to the rest of the run; set by hand it tells `globalSetup` to start no
stack at all, for the whole run and real-stack projects included, which then find no server to
address.

Apply the nightly job's re-recorded set by replacing `e2e/__recordings__` with its artifact
(`dispatch-browser-recordings-<attempt>`), never by copying it over the directory: a copy keeps
every recording no row writes any more.
