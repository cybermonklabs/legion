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

- `components/focus-place.ts`: a component's own hand-off of a control a press takes out of it (`useFocusPlace`), armed by the reader's press at the component's root (`armOnPress`); `components/row-marker.ts` says what it treats as a row.

- `components/held-press.ts`: the hold on a control that cannot be pressed now: one whose press started a write or a read that is still out, a step with no page to go to (`components/StepButton.tsx`, `components/Pager.tsx`), or a control with nothing to do, such as Rename with no new name (`features/delivery/SessionGroupsEditor.tsx`) and Move with no epic staged (`features/project/issues-table-page.tsx`).
  A hold through a write's answer (`useHeldThroughAnswer`) keeps the armed hand-off of the press that started the write live (`holdHandOff`); a control held with nothing to do, before its press or once what answers its press has ended, keeps no press live (`components/focus-place.ts`).

- A page draws its search, sort and filter controls, its chips, its menus of radio or check items and its radio groups with the shared components of `components/`, never its own; `components/one-definition.test.ts` refuses a page's own, but not a `<select>`.

- Server timestamps are ordered only by `compareTimestamps` (`lib/timestamps.ts`), never as text or by `Date.parse`.

- Keys go only through `useKeymap` (`features/shell/keymap.ts`), except a writing box's list keys, Tab, Shift+Tab and the newline key, which go through `features/conversation/textarea-list-keys.ts`.

- Textarea list editing stays in `features/conversation/`.
  `textarea-list-source.ts` owns both parsed readings and their source boundaries, the container walks, quote counts and thematic-break rule the keys read them with; field components do not parse prefixes themselves.
  `textarea-list-newline.ts` derives an intent and a plain edit before `textarea-list-newline-intent.ts` judges its forms, so a candidate's interpretation cannot choose what the key meant.
  Every handled newline plan passes that one check, while Tab and Shift+Tab pass the read-back in `textarea-list-readback.ts`, whose block identity and moved-block holders the check reads too.
  The newline key lifts an empty item with Shift+Tab's own plan (`itemLiftPlan` in `textarea-list-move.ts`).

- An agent is shown only through `features/refs/AgentName.tsx`, or through `useAgentText(stableSource)` for a string.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this package:

- `.dispatch/architecture/dispatch-web.md`: the web app.

- `.dispatch/architecture/dispatch-agent-conversations.md`: the live view of an agent, `web/src/features/agent-view/`.

- `.dispatch/architecture/dispatch-broadcast.md`: one person's message to several sessions, sent from the Agents page, `web/src/features/agents/`.
