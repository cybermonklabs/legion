# e2e/stub

In this file, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.

## The stubbed layer

`bun run e2e:stub` runs the stubbed layer: the rows of the `*.stub.e2e.ts` files, in a real browser with no Go server, Postgres or fake in the run.
Each file declares its `test` with `stubbed<Scene>()` (`e2e/stub/stub-test.ts`), which answers its rows from the typed builders of `e2e/stub/answers/`:
each row's list in `e2e/stub/answers/rows/` names the inventory entries it is served, `bun run e2e:stub:inventory` prints every entry with its route, status and builder, and `bun run e2e:stub:values` (CI's `//packages/dispatch:e2e_stub_values` target) checks each entry against the real server.
Nothing records: no row replays a recording, and no command writes one.

The HTTP fixture uses a native URL prefilter, so unrelated page and asset URLs do not enter Playwright's route handler.
The prefilter and `isApiRequest` are built from the one list of API paths in `e2e/stub/answers/match.ts`.

A builder's return type is the generated contract's type for its route and status
(`e2e/stub/answers/contract.ts`), with a default for each field and an override for each field a row sets,
so `bun run typecheck` refuses a field the contract does not hold or a value of the wrong type.
An inventory entry (`e2e/stub/answers/inventory/`) names the state its answer needs (`e2e/stub/answers/states/`),
the request the web client sends for it, the builder's answer and the fields compared with the
server's.

Some cards read a document's text and blocks together without the `Dispatch-Asks` header.
For an answered ask, an entry for that read builds the kept markdown and byte ranges with the state's answer time.
It reuses the normalized text's generated tree because the `DisplayLatest` reader drops server-owned attributes (`packages/envoy/internal/dispatch/pmdoc/display.go`, `displayModeSteps`).

A state makes its data through the server's API, through the server's test hooks such as the
fault points of `e2e/stub/answers/faults.ts`, or through the harness's seed helpers for data the API
refuses.
`bun run e2e:stub:values` runs `e2e/stub/answers/values.ts`, which starts a real harness stack, so it runs in CI or in a builds Job, never in an issue pod.
Its cookie-authenticated `/ws/live` checks send `web_build=dev`, the development-client identity the server accepts, while retaining the entry's principal and frame comparisons.
State `proof-build-poll` (`e2e/stub/answers/states/proof.ts`) reads the `index.html` of the web dist the server is handed: `DISPATCH_E2E_WEB_DIST`, which the `e2e_stub_values` target sets to the dist Bazel built, else `web/dist`, so a run anywhere else, a builds Job among them, fails on that missing file unless `bun run build:web` in `packages/dispatch` built `web/dist` first.
`bun run e2e:stub:inventory` reads no server and runs anywhere.

The table of writes (`e2e/stub/answers/writes.ts`) names the reads that each write a stubbed row can send
changes, and each line cites the Go handler that makes the change.
Within one row, the fixture's read-back guard (`e2e/stub/answers/readback.ts`) fails a GET of a read that
a write the fixture answered with a 2xx status changed, matched by route template and path
parameters and never by query: the stubbed answer to that read holds the state before the write,
so the row would pass while proving nothing.
The value test's table proof holds that each read a line names changes after its write on the
real server.
Its row check makes each stubbed row's state in a fresh setup, sends the row's 2xx write, and
fails a GET entry of that row whose answer changed and that the guard does not match.

The value test's row check and table proof compare reads before and after a write.
An HTTP inventory entry can declare `varies`, the JSON pointers of fields answered anew for
each request with no stored state, such as a search's `/took_ms`.
Neither check counts changes under those pointers, even when two earlier reads agree.
Other fields still count, including `minted` fields such as a stored `updated_at`.
Row-check failures list the fields that changed.

Document entries supply markdown and the ordered ids from the matching `/blocks` answer.
The fixture builds their Yjs state from those.
The value test applies every server `Update` and `SyncStep2` to one document before comparing it:
a server can send the full document in an `Update` followed by an empty `SyncStep2`.

A stubbed row asserts what the browser does with a fixed answer.
Four kinds of claim stay on the real stack: what the server decides, a read of the row's own write, a frame the server sends, and a clock.

`bun e2e/tools/row-map.ts` generates the row map and prints it.
Git does not keep the map.
`--write` writes it to `e2e/row-map.md`, which git ignores, so no commit keeps the file.
`e2e/__tests__/row-map.test.ts` generates the map on each run and fails on each refusal of the
tool. CI generates the map in each run of //packages/dispatch:bun_test_harness_cached, the target
that runs that test in ci.yaml's test-arm64 legs.

Each spec file declares in its own header whether its rows run stubbed or on the real stack:
a JSDoc tag that is the last part of the `/**` comment starting at the file's first byte.
`@stack real` is followed by the server behaviour its rows need, and `@stack stub` by why a builder can answer them.
The text runs to the end of the comment, so doc text may stand before the tag:

```ts
/** @stack real a claim is taken, refused and released by the server, and the page reads back
 *  what it decided */
```

The name still routes the file: a `*.stub.e2e.ts` file runs in `stub` and `stub-phone`, or in `stub-layout` for `layout-rule.stub.e2e.ts`, whose layout rows run one at a time (`e2e/README.md`, "The Playwright configuration").
It declares `@stack stub`; every other spec file, each `*.multiprocess.e2e.ts` file among them, declares `@stack real`.
`e2e/stub/stack-declaration.ts` is the one reader of the tag.
The row map's generation reads every spec file's declaration before it lists a row, and refuses a file with no declaration, a declaration with no text, two declarations, or a choice its name does not agree with, naming each file and its fault.
`bun e2e/stub/stack-declaration.ts` prints each spec file with its choice and its text as JSON.

A part's `page-words-<letter>.ts` holds the tables that the part adds, each a named export that it lists in `unasked` or `answers`.
Under `add`, it holds the part's new keys for a table that `page-words.ts` declares.
The open parts are J, L, M, N, S, T, U, W, X, Y and Z.
Dashboard keeps its words the same way in `page-words-dashboard.ts`, which also takes in the ask body's list (`web/src/features/ask-body/ask-body-words.ts`) and the decision card's (`web/src/features/decision-card/decision-card-words.ts`).
Threads keeps its words the same way in `page-words-threads.ts`.

TypeScript reads the keys of a table where the table is declared.
The tables `PRESET_NAMES`, `CHECK_WHEN_WORDS`, `RESULT_STANDS_WORDS`, `DELIVERY_STATE_WORDS` and `AUTHOR_KIND_WORDS` take keys only in `page-words.ts`, because a closed type fixes their keys.
The type of a part's `add` gives each of them the type `never`, so the type check refuses words for one of them in a part's file whose `add` has a literal type, with or without `satisfies PartWords`.
A case of `page-words.test.ts` refuses such a key, and a key for a table that `page-words.ts` does not declare, in any part's file whatever the type of its `add`, and names the file and the table (`page-words-parts.ts`, `PartWords.add`).

The four tables of `page-structure.ts`, and code in `page-words.ts`, stay shared.
A key that two files give fails `page-words.test.ts`, which names the key and both files.

The stubbed layer reads two variables of its own, and a run needs neither of them.
`DISPATCH_E2E_STUB_PORT` moves the static file server off 4319, which is what a second checkout on one machine needs, since the server refuses to reuse one already listening rather than serve another checkout's build.
`DISPATCH_E2E_STUB_ONLY=1` is how the config carries "this run is the stubbed layer alone" to the rest of the run;
set by hand it tells `globalSetup` to start no stack at all, for the whole run and real-stack projects included, which then find no server to address.
