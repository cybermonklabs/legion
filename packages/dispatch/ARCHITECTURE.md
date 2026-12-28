# Dispatch web app architecture

The React app in which a person works Dispatch: the Inbox, issues, documents and agents.
Its requests go to the Dispatch server, which serves its build (`packages/envoy/ARCHITECTURE.md`, "The Dispatch server"); every record it shows is the server's.
`AGENTS.md` says how to work in it, and `README.md` has the commands.

## Parts

- Each page or surface is a feature of its own, and every record it shows is the server's; a page may show a pending change before the server answers, and takes it back on a refusal.
  What every page shares, the requests, the query cache, the live socket that says what changed and the controls, sits outside the features, so a page adds no transport or control of its own (Modules).

- `e2e/` is the Playwright suite, over a real Dispatch server and the fakes `e2e/README.md` lists, apart from the stubbed layer (`e2e/stub/`), which runs in a browser against recorded answers with no server.

- API types come from `@legion/contracts`, generated from the server's Go route table (`web/src/api/hand-written-shapes.md` lists the rest).
  Browser runtime helpers and Going constants come from schema-free contracts subpaths rather than the schema barrels.
  The browser does not load Zod or configure its schema compiler.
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

- Nearness of a long list's cards to the reader's screen: `lib/near-cards.ts`, one rule for the Conversation's cards, a long Inbox thread's earlier replies and the agent live view's turns, so a card far from the screen holds its work the same way in each; a list drawn in a scroller of its own measures nearness against that scroller, in its own heights; the live view keeps every loaded turn in the page, so the browser's find reaches every word: a turn not yet near the reader draws a held form of its words as plain text in the frame its full form draws (`features/agent-view/turn-frames.tsx`), and one that comes near is drawn in full for good, while its reasoning lets its formatting go once the reader leaves it far behind (`features/agent-view/full-turns.tsx`).

- The reader's own scroll: `features/doc/readers-scroll.ts`, one answer to whether the reader has moved on for the document's, the Inbox answer's and the agent live view's keepers of the reader's place, so none fights a scroll that may still be moving the page, which WebKit's animated wheel scroll ends at the first write; the issue list's anchor (`features/shell/ViewportAnchor.tsx`) is outside it.

- Keys: `useKeymap` (`features/shell/keymap.ts`), one stack of scopes, so an open dialog's keys win.

- Agents: `features/refs/AgentName.tsx`, or `useAgentText` for a string, so every surface shows the same title, state and link.

- An agent's live view: `features/agent-view/parts/` holds assistant-ui's elements, each copied with its source address, commit and licence so the view keeps the standard library's behaviour, beside Dispatch's own modules that hand them a call's fields by its kind.
  A part reads only the structured fields a publisher sends (`@legion/contracts`, `agent-stream-tools.ts`) and never parses a call's raw arguments, which show only behind its raw toggle, so a call from an older publisher, which sends none of those fields, draws the generic box.
  The one exception is an older Oh My Pi plugin's `ask` call, which sends no kind: while it waits, its question is read from its arguments (`native-question.ts`).
  A waiting tool request carries its own input and identity on that call. The browser submits a decision to Dispatch, never a replacement input or a decider. Only the session's outcome replaces the controls, also after a reload or on an earlier page.
  A decision does not sign the person out. It leaves Stop and Send available for the next turn.
  The view decides no state of work: a call reads the status its frames send, except a call of an older publisher, which sends none, so its result's error flag gives it failed or completed, and with no result it reads pending, or incomplete once its turn ended (`callStatus` in `conversation.ts`).
  Besides that, it counts only which of the children a call's result lists the `subagents` frame does not hold, adds those the result itself left out, and draws them as more subagents under the call (`callChildren`): the count compares two frames the session sent and says nothing of whether a child runs.
  A run of calls folds into one line and is open while any of its members is opened, and every way that reaches a member opens it: a press, a row in the pins, a link, the view's scroll back to a turn the run carries on, and the browser's find, which reaches a folded member hidden until found (`thread-runs.ts`, `parts/tool-group.tsx`).
  A subagent call joins a run only once it started a child, and the run's line counts the children its calls started.
  A view that sleeps forgets the runs a person opened, as a reload does, and draws them folded again, apart from the run its scroll back reaches.
  A message Dispatch stores, a reply the session sent through it or a message to the session, draws its stored body through one data part under its sender line, so a row keeps its body when a read names its author; a held Send and the mark of a message a Stop withdrew exist only in Dispatch.
  Where the session's row of a stored message lists as many pictures as the stored body embeds, the row draws the session's copy of them and the body's words alone, as the live row does (`stored-message-rows.ts`).
  A copy that lists fewer cannot say which pictures it holds, since a delivery can show a session fewer pictures than the body embeds and its images name no address, so the row then draws every picture the stored body embeds.
  A copy that names its pictures only by `[image]` lines, as an older plugin writes it, is drawn as it came, those lines included, so its row reads as the viewer's own Send row and an older web draw it, before and after a reload.
  The view draws a picture only of a type that Dispatch draws for its own pictures (`isPictureType`), and any other, an SVG among them, as its type and size, since a session's record names its own picture types and the view draws the bytes from an object URL of Dispatch's origin.
  A person's Send waits below later rows for the frame that takes it, unless no frame can: the session's replay does not say it streams the card of a Dispatch message (`dispatchCards`), as an older plugin's does not, and Dispatch's record shows that no direct turn can take it, by Dispatch's own clock as the stored read's `Date` gives it (`directTurnEnd` in `stored-message-rows.ts`); it then stands where its stored copy does, as a watching page and a reload draw it.
  The page moves such a Send only on a read of the stored message that it made once the attempt's accept window had ended, so an accept the session made after the read before keeps the Send waiting for its take.
  The page projects Dispatch's clock on its own monotonic clock (`api/dispatch-clock.ts`), so a step of the system clock moves no Send.

- Focus: a control that cannot act is held (`components/held-press.ts`), not disabled, which would drop the reader's focus; a press that removes a control hands focus on through `components/focus-place.ts`.
  The press follows its write (`pressFollowsWrite` in `features/writes/write-store.ts`): it stays live while the write is out, however late, then until the reads that its callbacks start have an answer, and it moves the focus only from where it put it; where the ending leaves open whether the write was made, it stays until `ACTION_BOUND_MS` after that end, or until those reads have an answer where that is later; a refusal that is Dispatch's verdict, or a control held with nothing to do, keeps no press live.
  A keyed write ends with its callbacks, and its press lasts until Dispatch has answered the reads that they start: each read that its `onSuccess`, `onSettled` or `reread` starts before its first `await`, and its `onError` where the write may have been made (`notingReads` in `api/query-client.ts`).
  What counts is the answer to the write's own read, also where it is queued behind an earlier one that a hidden tab or a lost network has paused, or the next answer where it got none: so the control can be pressed again while a late read can still take it away, and the focus is handed on when it does.
  A send of the composer, a change to the kept edits and an answered pick of an issue's field do not go through `useKeyedWrite`, and keep their press the same way through `pressThroughReads`; so does a `useReadBound` hold (`api/read-bound.ts`).
  A press also ends when the reader goes to another path, by a "Go to" shortcut (`goTo` in `app.tsx`) or by Back or Forward; a "Go to" the page already shown leaves the reader there, and the Inbox's own Back changes only the query, so both keep the press that their hand-off needs.
  A reader who moves the focus out of the press's places leaves the press: it moves the focus no more, even once the focus comes back, since a focus moved back by a key or a script grants it nothing (`leftPress` in `components/focus-place.ts`).
  An action that a held control accepts after the reader left its press starts a press of its own (`armAcceptedPress` and `armAcceptedHandOff` in `components/focus-place.ts`), and one while the reader stays joins the live press; a focus that only comes back starts none.
  A native label press belongs to its associated held control, except when the reader presses an independently interactive descendant of the label.
  A site whose own hand-off places the focus registers as an owner of a press's loss of a control inside it (`useFocusLossOwner`); once a press's control has left the page, and before that module walks the page for the loss, it asks the owners around the lost control from the nearest outward, and the first that takes the loss answers it, so the walk of a press that its write keeps live does not override the site's own hand-off; a control that its landing only disables goes straight to the walk.
  Before the agent workspace's generic pane fallback (`features/agent-view/workspace-focus.ts`) answers a lost control, `resolveHeldControlLoss` (`components/focus-place.ts`) resolves that exact loss through the active press's saved place and site owners; explicit workspace structural and resize hand-offs retain priority, and a pending claim defers to the site's request-settlement handler instead of starting a workspace fallback.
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
