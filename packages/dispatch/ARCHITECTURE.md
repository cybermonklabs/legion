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

## Modules (paths under `web/src/`)

- Requests go through `api/client.ts`; every content write, through the store in `features/writes/`.

- Query keys are literal arrays, reused for the same data; only `eventRefreshTargets` (`api/event-refresh.ts`) maps events to refreshes.

- `lib/page-address.ts`: the module that reads and writes a page's narrowing in the address, for the eight features in `ADDRESS_FEATURES`, `architecture` among them.

- `@legion/design/components/focus-place` and `@legion/design/components/held-press` (`packages/design/src/components/focus-place.ts`, `packages/design/src/components/held-press.ts`): the focus hand-off of a press and the hold on a control that cannot be pressed now; `packages/design/AGENTS.md` says how they work.
  Dispatch's controls held with nothing to do include Rename with no new name (`features/delivery/SessionGroupsEditor.tsx`) and Move with no epic staged (`features/project/issues-table-page.tsx`).

- A page draws its controls, forms, card headers, item rows, overlays and tooltips through `@legion/design` (`packages/design/src/components/`), never its own; `components/one-definition.test.ts` checks copy-pasted controls and `bun run census:ui` (enforced in `bun run lint` and CI's `lint` job) refuses hand-written controls (including native `<button>`, `<input>`, `<select>` and `<textarea>`), covered raw or off-scale values, free-element props and unmigrated headers across Dispatch and `packages/proof-editor/src`.

- Server timestamps are ordered only by `compareTimestamps` (`lib/timestamps.ts`), never as text or by `Date.parse`.

- Keys go only through `useKeymap` (`@legion/design/shell/keymap`).

- An agent is shown only through `features/refs/AgentName.tsx`, or through `useAgentText()` for a string.
  A host that keeps its own control around the name uses `AgentControl` with ordinary children and `AgentControlName` inside its control.
  `AgentControl` keeps a session's state mark before the control, then its attribution and separate live link after it.
  Its naming context holds identity, resolved text and marks, never elements or renderers.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this package:

- `.dispatch/architecture/dispatch-web.md`: the web app.

- `.dispatch/architecture/dispatch-agent-conversations.md`: the live view of an agent, `web/src/features/agent-view/`.

- `.dispatch/architecture/dispatch-broadcast.md`: one person's message to several sessions, sent from the Agents page, `web/src/features/agents/`.
