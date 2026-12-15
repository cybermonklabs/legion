# Dispatch web app architecture

The React app for Dispatch (`web/`) and its Playwright suite (`e2e/`).
The Dispatch server serves the app's build, `web/dist` (`packages/envoy/ARCHITECTURE.md`, "The Dispatch server").
`AGENTS.md` says how to work in it.

## Dependencies

- API types come from `@legion/contracts`; `web/src/api/hand-written-shapes.md` lists the hand-written ones.

- The document editor is `@legion/proof-editor`.
  Never write a class into editor DOM (ProseMirror reads it as an edit); use `ProofEditorHandle` decorations.
  Fix editor gaps in `packages/proof-editor`.
  The editor stack is `prosemirror-*`, `yjs`, `y-prosemirror`, `y-protocols`, `@milkdown/*` and `@hocuspocus/*`.
  It comes only through `@legion/proof-editor` and its entries; tests use `@legion/proof-editor/testing`.
  This package declares none of that stack.

- A document's live edits go through the Dispatch server's collaborative room, over the Hocuspocus provider.

- The edits a browser saved of a document and cannot send are kept until the person discards them: no page deletes such a row.
  A row is kept when its document is gone (the by-id text read answers `404 ARTIFACT_TEXT_NOT_FOUND`, or `404 ARTIFACT_NOT_FOUND` from a server of a build before that code) or deleted (`410 ARTIFACT_DELETED`), when it was stamped below the document's count of deletes, and when it parks on a writable restore.
  `features/kept-edits/` shows them, by artifact id, at `/unsent-edits`, which the Inbox's line, a document's connection dot and a document address's not-found branch open.
  Each row records the signed-in login and shows only to it; a row with no login, as an older build's tab writes, shows to whoever is signed in.
  The Inbox's line reads the store through `@legion/proof-editor/pending-store`, which loads no Yjs.

## Modules (paths under `web/src/`)

- Requests go through `api/client.ts`; every content write, through the store in `features/writes/`.

- Query keys are literal arrays, reused for the same data; only `eventRefreshTargets` (`api/event-refresh.ts`) maps events to refreshes.

- `lib/page-address.ts`: the module that reads and writes a page's narrowing in the address, for the eight features in `ADDRESS_FEATURES`, `architecture` among them.

- `components/focus-place.ts`: a component's own hand-off of a control a press takes out of it (`useFocusPlace`), armed by the reader's press at the component's root (`armOnPress`); `components/row-marker.ts` says what it treats as a row.

- `components/held-press.ts`: the hold on a control that cannot be pressed now: one whose press started a write or a read that is still out, a step with no page to go to (`components/StepButton.tsx`, `components/Pager.tsx`), or a control with nothing to do, such as Rename with no new name (`features/delivery/SessionGroupsEditor.tsx`) and Move with no epic staged (`features/project/issues-table-page.tsx`).
  A hold through a write's answer (`useHeldThroughAnswer`) keeps the armed hand-off of the press that started the write live (`holdHandOff`); a control held with nothing to do, before its press or once what answers its press has ended, keeps no press live (`components/focus-place.ts`).

- A page draws its search, sort and filter controls, its chips, its menus of radio or check items and its radio groups with the shared components of `components/`, never its own; `components/one-definition.test.ts` refuses a page's own, but not a `<select>`.

- Server timestamps are ordered only by `compareTimestamps` (`lib/timestamps.ts`), never as text or by `Date.parse`.

- Keys go only through `useKeymap` (`features/shell/keymap.ts`).

- An agent is shown only through `features/refs/AgentName.tsx`, or through `useAgentText(stableSource)` for a string.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this package:

- `.dispatch/architecture/dispatch-web.md`: the web app.

- `.dispatch/architecture/dispatch-agent-conversations.md`: the live view of an agent, `web/src/features/agent-view/`.

- `.dispatch/architecture/dispatch-broadcast.md`: one person's message to several sessions, sent from the Agents page, `web/src/features/agents/`.
