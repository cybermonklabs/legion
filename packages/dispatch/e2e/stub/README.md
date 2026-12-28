# e2e/stub

In this file, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.

## The stubbed layer

`bun run e2e:stub` runs the stubbed layer: the rows of the `*.stub.e2e.ts` files, in a real
browser against the answers `bun run e2e:stub:record` recorded under `e2e/__recordings__/`, with
no Go server, Postgres or fake in the run. Each such file declares its `test` with
`stubbed(seed)` (`e2e/stub/stub-test.ts`). Its projects launch Chromium, WebKit and Firefox, so
both commands need all three engines installed: `bun run e2e:install`.

The recording contract check derives stored-text display-tree requirements from every active API schema.
Recorded event payloads use the same field inventory, including fields declared only in v2.

A stubbed row asserts what the browser does with a fixed answer. Four kinds of claim stay on the
real stack: what the server decides, a read of the row's own write, a frame the server sends, and
a clock. A stubbed row skips only inside its own body: a `describe`-level skip whose condition
reads a worker fixture is seen by neither the row map nor the replay (`e2e/tools/row-map.ts`).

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

Normal stub runs need no environment variables. Playwright starts the static server on a port
assigned by the operating system and passes that port to its workers. The server exits when
Playwright closes its input pipe.

`DISPATCH_E2E_STUB_RECORD=1` makes the stubbed rows use the real harness and write what they
fetch (`bun run e2e:stub:record`). `DISPATCH_E2E_STUB_RECORDINGS` points a run at a recordings
directory other than the committed one. `DISPATCH_E2E_STUB_ONLY=1` tells `globalSetup` not to
start a real stack; do not set it for a run that includes real-stack projects.

The nightly job re-records `stub` and `stub-phone`. Replace only those project
directories with the matching directories from its `dispatch-browser-recordings-<attempt>`
artifact. Do not copy over them: a copy keeps recordings that no row writes. Keep the Firefox and
WebKit directories in place; use `bun run e2e:stub:record` to refresh their recordings.

`e2e/stub/recordings-contract.test.ts` wants a display tree for each stored text of a recorded
answer. Two reads may leave out the `Dispatch-Trees: 1` header, and their answers then hold no
tree: an issue's `coverage`, and its `results` with `results=standing&comparisons=none`. A page that
reads one of the two without the header must draw none of its texts. The test does not check that.
