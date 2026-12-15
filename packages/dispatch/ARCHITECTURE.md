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
  A writing box's list keys (Tab, Shift+Tab and the newline key) go through `features/conversation/textarea-list-keys.ts` instead.

- Textarea list editing: `features/conversation/`.
  `textarea-list-source.ts` owns both parsed readings and their source boundaries, the container walks, quote counts and thematic-break rule the keys read them with; field components do not parse prefixes themselves.
  `textarea-list-newline.ts` derives an intent and a plain edit before `textarea-list-newline-intent.ts` judges its forms, so a candidate's interpretation cannot choose what the key meant.
  Every handled newline plan passes that one check, while Tab and Shift+Tab pass the read-back in `textarea-list-readback.ts`, whose block identity and moved-block holders the check reads too.
  The newline key lifts an empty item with Shift+Tab's own plan (`itemLiftPlan` in `textarea-list-move.ts`).

- Agents: `features/refs/AgentName.tsx`, or `useAgentText` for a string, so every surface shows the same title, state and link.

- Focus: a control that cannot act is held (`components/held-press.ts`), not disabled, which would drop the reader's focus; a press that removes a control hands focus on through `components/focus-place.ts`.
  A control held while its write is out keeps the press's hand-off live, and one held with nothing to do keeps none.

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
