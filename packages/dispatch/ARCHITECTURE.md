# Dispatch web app architecture

The React app in which a person works Dispatch: the Inbox, issues, documents and agents.
Its requests go to the Dispatch server, which serves its build (`packages/envoy/ARCHITECTURE.md`, "The Dispatch server"); every record it shows is the server's.
`AGENTS.md` says how to work in it, and `README.md` has the commands.

## Parts

- Each page or surface is a feature of its own, and every record it shows is the server's; a page may show a pending change before the server answers, and takes it back on a refusal.
  What every page shares, the requests, the query cache, the live socket that says what changed and the controls, sits outside the features, so a page adds no transport or control of its own (Modules).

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

- The address in Agents, Architecture, Artifacts, Inbox, Priorities, Project and Search: `lib/page-address.ts`, so every parameter follows one rule.

- Controls: a page draws search, sort and filter controls, tables, panels, chips, radio or check menus and radio groups with the shared components of `components/`.

- Timestamp order: `compareTimestamps` (`lib/timestamps.ts`), since the server's fractions vary in width, which text sorts wrongly, and `Date.parse` drops microseconds.

- Nearness of a long list's cards to the reader's screen: `lib/near-cards.ts`, one rule for the Conversation's cards, a long Inbox thread's earlier replies and the agent live view's turns, so a card far from the screen holds its work the same way in each; a list drawn in a scroller of its own measures nearness against that scroller, in its own heights; the live view also lets a turn's work go once the reader leaves it far behind, so a transcript read through whole keeps only the turns near the reader drawn in full.

- The reader's own scroll: `features/doc/readers-scroll.ts`, one answer to whether the reader has moved on for the document's, the Inbox answer's and the agent live view's keepers of the reader's place, so none fights a scroll that may still be moving the page, which WebKit's animated wheel scroll ends at the first write; the issue list's anchor (`features/shell/ViewportAnchor.tsx`) is outside it.

- Keys: `useKeymap` (`features/shell/keymap.ts`), one stack of scopes, so an open dialog's keys win.

- Agents: `features/refs/AgentName.tsx`, or `useAgentText` for a string, so every surface shows the same title, state and link.

- Focus: a control that cannot act is held (`components/held-press.ts`), not disabled, which would drop the reader's focus; a press that removes a control hands focus on through `components/focus-place.ts`.
  The press follows its write (`pressFollowsWrite` in `features/writes/write-store.ts`): it stays live while the write is out, however late, then through the read that draws an ending that leaves open whether the write was made, up to a bound counted from the write's end, and it moves the focus only from where it put it; a refusal that is Dispatch's verdict, or a control held with nothing to do, keeps no press live.
  A reader who moves the focus out of the press's places leaves the press: it moves the focus no more, even once the focus comes back, since a focus moved back by a key or a script grants it nothing (`leftPress` in `components/focus-place.ts`).
  A site whose own hand-off places the focus registers as an owner of a press's loss of a control inside it (`useFocusLossOwner`); once a press's control has left the page, and before that module walks the page for the loss, it asks the owners around the lost control from the nearest outward, and the first that takes the loss answers it, so the walk of a press that its write keeps live does not override the site's own hand-off; a control that its landing only disables goes straight to the walk.
  An editor or composer that the reader closes gives the focus back to the control that opened it while that control is drawn, else to a control or region that stays (`hooks/useFocusHandOff.ts`; the issue page's composer through its own give-back in `features/issue-page/IssueComposer.tsx`); a close they did not make moves nothing.

## What not to do

- Do not import the editor stack (`prosemirror-*`, `yjs`, `y-prosemirror`, `y-protocols`, `@milkdown/*`, `@hocuspocus/*`) outside `features/doc/editor.ts`; this package declares none of it.
  It comes through `@legion/proof-editor` and its entries (`@legion/proof-editor/testing` in tests), so editor code, and each fix of an editor gap, stays in `packages/proof-editor`.

- Do not write a class into editor DOM, which ProseMirror reads as an edit; use `ProofEditorHandle` decorations.

## Build and deploy

`bun run build:web` writes `web/dist`.
The Envoy image (`packages/envoy/docker/Dockerfile`) builds and ships it; it has no release of its own.
In Bazel, the route budget reads the production bundle and its Vite manifest; the image packages the same files without the manifest.
The browser tests use a separate bundle that includes their test hooks.
Their Chromium network-change preload and dashboard PostgreSQL disk-stall preload are declared shared-library inputs built with the pinned C toolchain, not compiled during each test's setup.
Each dashboard action copies its disk-stall library into its own preload directory, keeping its marker and container mount private.
The same-build dashboard actions, the two-web-build actions, both Define-recovery actions and layout actions take a stopped PostgreSQL cluster built from their declared server, this tree's web assets, PostgreSQL distribution and migration settings.
Each worker extracts the declared archive directly into its fresh private data directory; no running database or scenario state is shared.
The two-web-build actions run this tree's server binary in both processes, with this tree's web build on A and the previous release's on B.
The cluster's migration prepublishes A's assets, and A's boot-time publish renews `last_started_at` and writes no asset bytes.
B publishes its distinct assets at its own boot, so these rows test serving and retention, not first publication.
First publication on a cold database is the Go regression `TestDashboardRestartOnTheSameBuildWritesNoAssetBytes` (`packages/envoy/cmd/dispatch/multiprocess_test.go`).
Non-layout configuration that does not match the declared fixture keeps cold preparation; layout actions keep their fixed-locale archive independently of the caller's locale.
Only dashboard actions prepare the private disk-stall library, before either archive restoration or cold initialization.
In a rolling release a tab can meet the other build's server, which the suite's two-process mode checks (`e2e/README.md`).

The notification worker does not handle page or asset requests, so installing it leaves the rolling-release notice and failed-download recovery in the page.
Its script has no build-specific imports or data, so the same worker runs through a rolling release.

## Where to start

- `web/src/route-data.ts`: every page.

- `web/src/api/client.ts` and `web/src/features/writes/`: how the app reads and writes.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this package:

- `.dispatch/architecture/dispatch-web.md`: the web app.

- `.dispatch/architecture/dispatch-agent-conversations.md`: the live view of an agent, `web/src/features/agent-view/`.

- `.dispatch/architecture/dispatch-broadcast.md`: one person's message to several sessions, sent from the Agents page, `web/src/features/agents/`.
