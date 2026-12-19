# Dispatch web app architecture

The React app in which a person works Dispatch: the Inbox, issues, documents and agents.
Its requests go to the Dispatch server, which serves its build (`packages/envoy/ARCHITECTURE.md`, "The Dispatch server"); every record it shows is the server's.
`AGENTS.md` says how to work in it, and `README.md` has the commands.

## Parts

- Each page or surface is a feature of its own, and every record it shows is the server's; a page may show a pending change before the server answers, and takes it back on a refusal.
  What every page shares, the requests, the query cache, the live socket that says what changed and the controls, sits outside the features, so a page adds no transport or control of its own (Modules).
  `web/src/lib/` holds machinery every page shares and imports nothing from `features/`: Biome's `noRestrictedImports` refuses such an import in any module there but a test (`biome.json`), so a feature hands `lib/` what it needs, or the shared part moves into `lib/`.

- `e2e/` is the Playwright suite, over a real Dispatch server and the fakes `e2e/README.md` lists, apart from the stubbed layer (`e2e/stub/`), which runs in a browser against recorded answers with no server.

- API types come from `@legion/contracts`, generated from the server's Go route table (`web/src/api/hand-written-shapes.md` lists the rest).
  The editor is `@legion/proof-editor`, whose live edits reach the server's document room over Hocuspocus.

- The edits a browser saved of a document and cannot send are kept until the person discards them: no page deletes such a row.
  A row is kept when its document is gone (the by-id text read answers `404 ARTIFACT_TEXT_NOT_FOUND`, or `404 ARTIFACT_NOT_FOUND` from a server of a build before that code) or deleted (`410 ARTIFACT_DELETED`), when it was stamped below the document's count of deletes, and when it parks on a writable restore.
  `features/kept-edits/` shows them, by artifact id, at `/unsent-edits`, which the Inbox's line, a document's connection dot and a document address's not-found branch open.
  Each row records the signed-in login and shows only to it; a row with no login, as an older build's tab writes, shows to whoever is signed in.
  The Inbox's line reads the store through `@legion/proof-editor/pending-store`, which loads no Yjs.

## Modules

Each concern goes through one module (paths under `web/src/`):

- Requests: `api/client.ts`, which holds deadlines, idempotency keys, headers and the refusal body.

- Content writes: the store in `features/writes/`, which retries a write under one key and keeps it across a reload, so no write is lost or made twice.

- Refreshes: `api/event-refresh.ts` alone maps an event to the reads it can change, `eventRefreshTargets` for an event this build reads and `unknownEventTargets` for one it cannot; query keys are literal arrays reused for the same data, so a key prefix reaches every read of it.

- The address, in the features that `components/one-definition.test.ts` names in `ADDRESS_FEATURES`: `lib/page-address.ts`, so every parameter follows one rule.

- Controls: a page draws search, sort and filter controls, tables, panels, chips, radio or check menus and radio groups with the shared components of `components/`.
  `components/one-definition.test.ts` refuses a page's own, since it would compile, pass its tests and look right.

- Timestamp order: `compareTimestamps` (`lib/timestamps.ts`), since the server's fractions vary in width, which text sorts wrongly, and `Date.parse` drops microseconds.

- Keys: `useKeymap` (`features/shell/keymap.ts`), one stack of scopes, so an open dialog's keys win.

- Agents: `features/refs/AgentName.tsx`, or `useAgentText` for a string, so every surface shows the same title, state and link.

- Focus: a control that cannot act is held (`components/held-press.ts`), not disabled, which would drop the reader's focus; a press that removes a control hands focus on through `components/focus-place.ts`.
  A control held while its write is out keeps the press's hand-off live, and one held with nothing to do keeps none.
  A focus move of the page's own that can scroll the Inbox's reading column lands through `landWhole`, which writes that scroll through the column's record (`lib/readers-offset.ts`), so the open's timing never reads it as the reader's.

- Inbox open timing: each owner tags the text it builds when it builds it, with the identifiers `lib/inbox-open-paint.tsx` gives, and the timing modules only read the page, so the page draws the same whether or not an open is timed.
  `lib/inbox-open-paint.test.tsx` names those modules (`TIMING_FRAME`) and spies at run time on every page write made while one of them is on the stack; no scan of their source refuses a write, and what `lib/` imports is held by Biome's `noRestrictedImports` (Parts).
  Chromium times an element's first paint only, so an element it painted out of view that the page's own layout then moves into view gets no later entry.
  The end rule (`inboxOpenEnd`, `lib/inbox-open-end.ts`) credits such an element with the frame that moved it, from the watch's own records (`lib/inbox-open-watch.ts`): the element's first entering-view intersection record after that paint, and the watch's frame callback before that record, which the watch takes in every frame while it observes such an element.
  Chromium paints a frame between those two times and presents every entry painted in it at one `renderTime`, so the credit is the `renderTime` of an entry of the open painted between them; an entry painted before the callback or after the record is another frame's and never credits, and a reader's scroll or resize between the out-of-view paint and the record leaves no credit.
  The observer reads the element's box, which can reach into the view while its words lie outside it, so a record counts as entering only where, as it arrives, the element's words read in view, its box stands where the record found it, and no mutation, scroll or resize came since the record; else it errs toward a missing observation.
  The open ends at the latest of its valid entries and its credits, so a credit only puts the end at a frame that showed the element, never before a valid entry; a move in a frame that painted no entry of the open stays a missing observation (`moved_unpainted`) with its lower bound.

## What not to do

- Do not import the editor stack (`prosemirror-*`, `yjs`, `y-prosemirror`, `y-protocols`, `@milkdown/*`, `@hocuspocus/*`) outside `features/doc/editor.ts`; this package declares none of it.
  It comes through `@legion/proof-editor` and its entries (`@legion/proof-editor/testing` in tests), so editor code, and each fix of an editor gap, stays in `packages/proof-editor`.

- Do not write a class into editor DOM, which ProseMirror reads as an edit; use `ProofEditorHandle` decorations.

## Build and deploy

`bun run build:web` writes `web/dist`.
The Envoy image (`packages/envoy/docker/Dockerfile`) builds and ships it; it has no release of its own.
In a rolling release a tab can meet the other build's server, which the suite's two-process mode checks (`e2e/README.md`).

## Where to start

- `web/src/route-data.ts`: every page.

- `web/src/api/client.ts` and `web/src/features/writes/`: how the app reads and writes.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this package:

- `.dispatch/architecture/dispatch-web.md`: the web app.

- `.dispatch/architecture/dispatch-agent-conversations.md`: the live view of an agent, `web/src/features/agent-view/`.

- `.dispatch/architecture/dispatch-broadcast.md`: one person's message to several sessions, sent from the Agents page, `web/src/features/agents/`.
