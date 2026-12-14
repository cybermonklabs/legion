# Dispatch

Dispatch is the React single-page application for the native Dispatch workspace. A
workspace issue holds its status, primary specification, open asks, comments and
suggestions, artifacts, and durable event history. The Go server in
`packages/envoy/cmd/dispatch` serves the production build from `web/dist`.

## Application shape

`AuthGate` requests `GET /auth/whoami` and sends unauthenticated visitors to the
Google sign-in flow. All application requests are same-origin. React Router serves
the Inbox at `/`, an issue workspace at `/issues/:key/*`, and the
settings page at `/settings`; TanStack Query and the live socket's events
feed keep the issue, Inbox, documents, and sidebar current.

The issue outline keeps held content when a source refresh fails.
A source read that fails before its first answer shows its own Retry.

The Inbox keeps a row under the reader's focus or pointer when another read removes it from the list.
This includes a priority change that puts the row outside the current filter.
The row stays in its previous group until the reader moves away.
A hand-on is made with Hand this question to, in the card's More actions menu.
A successful Assign to me or hand-on removes the row only if it leaves the reader's list.
A change the reader makes to the list's own filters, section, agent or view removes the row at once only if the new list excludes it, as typing in the search box does.
These rules do not depend on whether another row shares the group.
While a reading view hides the list, a pointer left over the old list row does not keep that row or view open.

The desktop shell has a sidebar, issue content, and review margin. Issue content has Spec,
Conversation, Children, Artifacts, and Activity tabs; the Conversation lists one card per
conversation and the Activity tab holds the issue's whole event history. The Spec document
renders and edits through `@legion/proof-editor`, with Yjs presence and margin-linked marks. The
margin holds Comments and Pinned. Each issue-owned anchored comment thread is one card with flat
replies, inline reply and author-edit controls, mark-aligned cross-hover, and resolved history
behind `Resolved (N)`. Project-document thread replies are handled by the margin-by-owner
surface. Below the `xl` breakpoint, navigation is a drawer and the margin is a bottom sheet;
opening a thread uses a full-height view with a bottom-pinned composer. Below the `xl` breakpoint
(1280 px at a 16 px default font), controls have a default minimum target of 44 px if any pointer
is coarse. A touch screen is a coarse pointer. With only a mouse, each control keeps the size set
by its own classes.

Anchored comment and decision cards keep their wanted positions beside the document, moving down only to leave an 8 px gap below the preceding card.
Each region stacks its cards in the order its caller passes them; the stack does not sort them into document order.
After a change reaches the page, the cards must not overlap after two completed rendering frames, and their Keep, Change and reply/open controls must remain topmost at their centres.

While a decision card stays mounted, Dashboard's Waiting list keeps the nodes of its heading and text when the decisions read answers that decision unchanged, even when the names read changes.
A table's sideways scroll, a selection and a link's focus in that text survive such a redraw while the card's nodes stay in place in the page, with no removal and reinsertion; the page does not promise to keep them through a redraw that moves those nodes.
A decision whose text changed is drawn with its new text.

A live document's editor is a multiline textbox named `Document editor` from its first visible batch.
Its accessible name does not wait for the remaining document blocks to finish building.

An agent conversation's empty message box keeps a one-row height at every width.
Its ordinary hint starts with the delivery mode, including while a phone's keyboard hides the footer.
A pending session switch keeps its waiting hint instead.
The session name and optional shell/command hints may be truncated with an ellipsis; the complete hint remains the input's accessible name and title.
A nonempty draft still grows to fit multiple lines.
With a phone keyboard open, the field takes a full-width row and its existing actions wrap below it.
This uses an additional controls row instead of cutting off the delivery mode.

An upload replaces whatever document the owner already holds under the name being uploaded, so it names the token of the version it replaces.
It reads that document's token when the person chooses the file to upload (`GET /api/v1/issues/{key}/artifacts/{slug}/text`, which resolves a slug or a filename) and sends it as the upload's `precondition`, so a write landing between that choice and the upload is refused `409 PRECONDITION_FAILED` instead of writing over the text it left.
That is the whole window the dashboard guards: a change made before the file was chosen is replaced without a refusal, since the upload names the token the document held at the choice.
Every attempt of one press sends that one token, because the idempotency key covers the whole request body.
A first upload of a name replaces no version and names no token, and neither does a document whose tree is outside the Proof schema: it renders no markdown and so has no token, and an upload is how it is repaired.
Any other failure of that read ends the upload and says so, rather than uploading with no token: the page does not know what it would be replacing.

## Document editing

Move a paragraph, heading or list item with Cmd+Shift+Up/Down on macOS.
Use Alt+Shift+Up/Down on other systems.
Ctrl+Shift+Up/Down still selects text.
A text selection moves every block or item it touches, with each item's descendants.
A heading moves with its whole section, whether folded or unfolded.
You can also drag the left-gutter handle to the destination line.
Each move is one undo step.
Mod+Z undoes your own document edits without undoing another reader's changes.
Mod+Shift+Z redoes them.
Undo and Redo also work while the document's remaining blocks load.
Moving the caret adds no Undo step and preserves Redo, including when the editor updates list numbering.
In an issue-page row editor, a move or a drop that would change anything outside the row's block does nothing, and Undo stays inside that block.
Undo and Redo there follow that editor's own history alone, and do nothing once it has nothing left to undo or redo.
So an Undo of a move in a row editor can lose words another reader typed in the moved item after the move.

Formatting shortcuts such as Mod+B use the text selected by Shift+Home or Shift+Arrow, even when pressed immediately after the selection key.

One 24 px-wide control sits inside the page column's left margin without moving or narrowing text.
Click its arrow to fold or unfold a block.
Drag the same control to move it.
Blocks that cannot fold show a Move block handle instead.
A mouse or trackpad shows the control for the block under it, also on a device with a touch screen.
Touch input shows the control only for the caret's block.
On a device with a coarse pointer the control is 44 px tall.
Its center aligns with the block's first rendered line, even when the text wraps.
An empty text block shows no control.
Read-only documents allow local folding, but the control cannot be dragged.

A move cuts and pastes the moved unit in the shared document.
Passed blocks retain their identity and peer edits.
Later peer edits in the moved unit survive Undo and Redo.
An edit made inside the moved unit before that peer receives the move can be lost.
The mover's earlier Undo steps inside that unit need not reach past the move.

Use the gutter arrow or Mod+Alt+F to fold or unfold a heading or list item.
`Mod` means Cmd on macOS and Ctrl elsewhere.
A heading folds its section up to, but not including, the next heading of equal or higher level.
Your own move keeps your folds, and a folded heading you move stays folded over the same section.
A fold hides only the blocks its section held when you folded it, so a block you add, move or drop there later stays visible.
While a long document is still loading, the blocks that arrive inside a folded section are hidden with it, and the fold stays closed.
Another reader's change that takes away a folded heading, or adds or takes away a block anywhere inside a folded section or list item, opens that fold whole.
Their move, deletion or Enter there opens it, even inside a nested list, but their typing inside a hidden block keeps it closed.
A drop lands where its line shows, never among a fold's hidden blocks.
Moving a block up past a fold's hidden blocks puts it before the visible block above them.
A heading moved up instead crosses the preceding section of its own level.
Moving a block down past a fold's hidden blocks puts it after the next visible block and its section.
With no visible block below them, the block stays where it is.
A list item folds the blocks after its first paragraph.
Folds affect only your view, not the shared document or undo history.
Browser Find can reveal folded text.
Margin placements for blocks and marks inside a fold use the position of their outermost hidden block.
Define's answer to a selection that starts or ends inside a fold stands beside the fold, not beside the folded text.
Selecting a margin card whose text a fold hides opens that fold.
Folding it again keeps it folded: the scroll corrections that follow as late content draws do not reopen it.
The block-placement pass reads each hidden block's box once, without laying out its hidden descendants.
A selection that starts outside a fold can end inside it without opening it.
Keyboard scrolling places a hidden selection end at its fold.
Formatting Markdown inside a fold does not move the page.
Place-keeping resumes when the fold opens.

Open the insert menu on an empty editor line with one of these controls:

- The `+` beside the line.

- `/` typed at the start of the line.

- Ctrl+/ (Cmd+/ on a Mac).

In a table, Ctrl+/ opens the table menu instead.

The insert menu offers these items where the line permits them:

- Table

- Image

- Bullet list

- Numbered list

- Task list

- Heading 1, Heading 2 and Heading 3

- Quote

- Code block

- Divider

- Link

Select an item with the pointer.
Or type the start of its name to filter the list.
Press Enter to select the filtered item.
A letter typed into a menu opened with `+` or Ctrl+/ starts that query after `/`.
Escape closes the menu.
A `/` typed as text stays text.

Each of these blocks replaces the empty line as typing its Markdown marker there would:

- Bullet list: `- `

- Numbered list: `1. `

- Task list: `- [ ] `

- Heading 1, Heading 2 and Heading 3: `# ` through `### `

- Quote: `> `

- Code block: three backticks and a space

- Divider: `---`

The stored Markdown is the same as typed content.
Other readers see the block.
Undo restores the document in one step.
The caret is in the new block's text.

Link opens the address box on the empty line.
Press Enter to write a link whose text is the address.
Press Escape to close the box.

Select editable text and press Mod+K to enter a link address.
The address box shows the existing link's address.
Apply writes the link, and Escape or Cancel returns to the selected text without a change.
With no editable selection, Mod+K still opens Dispatch search.

A peer's edit keeps the address box open unless it removes or rewrites the selected text or the menu's empty line.
This applies to Mod+K and the insert menu's Link action.
The typed address stays in the open box.
The link's place moves with the document text.

Pasting a URL over selected text links those words instead of replacing them.

Type `[ ] ` at the start of an existing list item to make a task.
The same conversion happens when plain Enter follows `[ ]` there.
Press Mod+Enter in a task's text to toggle its checkbox.
Read-only and comment-only access permit local folds but no content changes through these actions.

The editor marks each person's typed words with their authorship (`proofAuthored`).
The document's Yjs state stores those marks.
The editor draws them as `<span data-proof="authored" data-by="human:<login>">`.
The server's Markdown writes no such span.

Typing a Markdown marker on an empty line turns the line into that block.
Examples are `## `, three backticks and a space, and `> `.
Block conversion adds no author mark.
The text around it keeps its authorship.
Text typed into the new block carries the typist's mark.

## Code in Markdown

Documents, comments, asks, messages, agent turns and compact previews share one syntax highlighter.
Fenced blocks support Lean 4, C, C++, Rust, Go, Python, TypeScript, JavaScript, JSON, YAML, TOML, Bash, diff, SQL, Markdown and Coq.
Common aliases include `lean`, `py`, `ts`, `js`, `sh` and `yml`.
Unmarked blocks and unknown languages stay plain code.
Mermaid keeps its diagram renderer.
Inline code keeps its formatting in every paragraph.

Dispatch's `web/src/features/refs/code-highlighting.ts` owns the worker queue, successful token cache and read-only DOM colouring.
Its language table accepts known languages before creating a worker.
The worker uses Shiki and loads its engine, two palettes and each grammar on demand.
The first draw does not wait for the worker.
Highlighting waits through slow engine, palette and grammar chunk loads rather than expiring.
Matching language and text share one job and successful result across surfaces.
One job runs at a time, and cancelled readers and replaced editor blocks release their queued requests.
An abandoned running job finishes, but queued snapshots with no readers are removed.
Failures are not cached, so later passes can retry a failed request or create a replacement worker.
Each editor block redraws independently when its tokens arrive.
Blocks use one dark token palette in both themes, without changing their backgrounds.
Compact previews keep their inline-code surface and use a light or dark token palette to match it.
The editor takes the host's optional `highlightCode` callback and applies token ranges as ProseMirror decorations.
Without that callback it adds no colours, and highlighting writes no document text or collaboration updates.
Existing editor colours stay mapped through edits until fresh tokens arrive.
When colours arrive after a key moved the caret and before the editor read that move, the editor reads the move first, so the next character goes where the key put the caret.
Read-only highlighting keeps search marks and retains unchanged coloured blocks during streaming.
A read-only block keeps the keyboard focus it holds, its sideways scroll and the reader's selection when its colours arrive.
Read-only code tokens inside search hits inherit the search mark's foreground colour.
Document search ranges follow DOM text changes, including later tokenization, without changing the shared document.

## Development

Run commands from this package:

```bash
bun run dev
bun run build:web
bun run typecheck
bun run lint
bun run test
bun run test:web web/src/path/to/file.test.tsx
```

`bun run build:web` produces `web/dist` for the Dispatch server. `bun run dev`
runs the Vite development server for interface work. `bun run test:web <file>` runs one unit
test file; a bare `bun test <file>` loads no DOM, since the DOM comes from the preloads
`test:web` names (`web/src/__tests__/register-dom.ts`).

`bun run typecheck` cleans the outputs of the package's four TypeScript programs with
`tsc -b --clean`, then builds them with `tsc -b` over `tsconfig.json`: the app
(`web/tsconfig.app.json`), its unit tests (`web/tsconfig.test.json`), the scripts and build
checks (`web/tsconfig.scripts.json`) and the browser tests (`e2e/tsconfig.json`). Each writes
declarations only, under the ignored `.tsbuild/`, and an import of another program's source file
that no reference allows fails. The clean comes first so that every run checks every file:
`tsc -b`'s up-to-date test reads no file a program reaches through a workspace package or
`paths`, so a build over the outputs of an earlier run would pass a change there unchecked.

The browser suite's guides are `e2e/README.md` (the end-to-end suite, its projects and its Playwright configuration), `e2e/acceptance/README.md` (the acceptance drivers), `e2e/stub/README.md` (the stubbed layer), and the sections "A Dispatch browser row" and "What a spec costs the browser lane" of `docs/testing.md` at the repository root.

A person runs these tools by hand:

- `bun run lint` runs Biome over `web/src` and `e2e` (`bunx biome check web/src e2e`).
- To time search on a deployment, run `bun scripts/search-speed.ts --base <origin>` from this package.
  Set `DISPATCH_SEARCH_QUERIES` to a local JSON file with 20 queries per class: `keys`, `rare`, `common`, `prefix`, and `multiword`.
  Set `DISPATCH_EXPECTED_COMMIT` to the build to measure and use `DISPATCH_TOKEN_FILE` or the session's Dispatch token.
  The command checks `/healthz` before it sends queries and reports separate keyword and whole-search timings.

## Data layer census

`bun run census:data` counts breaches of the web app's data layer with the TypeScript compiler API over the production files reached from `web/src/main.tsx` and the non-test files of `e2e/` (`fetch-to-dispatch` reads every `.ts` and `.tsx` file of `packages/dispatch`, tests and e2e specs included, outside `node_modules`, dot-directories, the build output `web/dist`, and Playwright's `e2e/test-results`, `e2e/__recordings__` and `e2e/__screenshots__`).
`isTestOrFixturePath` in `web/scripts/data-census/program.ts` defines test and fixture paths.
The runner names it excludes include:

- `e2e/playwright.config.ts` and the project patterns in `e2e/configurations.ts`: `.e2e.ts` anywhere in the path.

- The Playwright fixture configs in `e2e/__tests__/fixtures/`: `.fixture.ts` and `.e2e.ts` names.

- Playwright's defaults: `.spec` and `.test` names.

- `bun test` defaults: `.test`, `_test`, `.spec` and `_spec` names.

It also excludes test-support directories, fixture names and `.d.ts` declarations, as the function's comment specifies.

Where `tsconfig.json` is a solution of programs, as it is here, the census reads `web/src/main.tsx` under the program that lists it (`web/tsconfig.app.json`) and takes the non-test files of `e2e/` from the browser tests' program (`e2e/tsconfig.json`).
It reads both under one checker, so it is UNKNOWN where the two programs check under different options, or where either program is missing; options that only say whether and where `tsc -b` writes, such as `composite` and `outDir`, do not count.

```bash
bun run census:data --group wire
bun run census:data --group reads
```

- **Groups (`--group wire|reads`, required):** `wire` counts 12 breach kinds (`assertion-of-any-or-unknown`, `hand-written-wire-type`, `api-path-literal`, `e2e-api-route-literal`, `fetch-to-dispatch`, `client-route-method`, `api-types-export`, `tab-storage-shape-import`, `zod-import`, `ajv-import`, `api-types-file`, `hand-written-shapes-file`) plus the `fetch-url-not-read` inventory.
  `reads` counts 6 breach kinds (`query-key-literal`, `api-singleton-import`, `event-refresh-rule`, `api-imports-feature`, `event-head-read`, `shared-worker`) plus the `timer-read` inventory (not a breach).

- **Output:** the count of files read (`files read: …`); one line that says what a breach is (`breach: a place where the web app reads server data in a way that INFRA-7103 removes`); each hit of a breach kind, with its kind, file, line and symbol; one `count <kind> <n>: …` line for each kind of the group, which gives after the count the kind's sentence that says what it counts; and each inventory, `inventory <kind> (<n>): …` with its sentence, followed by its entries.
  `--json` prints the report as one JSON object: the file counts (`filesRead`, `productionFilesCount`, `allPackageFilesCount`), `group`, `breach`, `exitCode`, each kind's entries in `hits`, the `fetch-url-not-read` entries in `fetchUrlNotRead` (with no sentence), and each kind's role, sentence and count in `kinds`.

- **Exit codes:** `0` when no breach kind is above `0` (an inventory never counts); `1` when any breach kind is above `0`; `2` when the arguments are invalid, which prints `error: …` and the usage.
  It exits `2` with `UNKNOWN` and its reasons when the census could not complete: 0 files were read; `web/src/main.tsx` is missing or cannot be read; a directory of the package cannot be listed, or a link in it cannot be followed, other than one that is gone; a file `fetch-to-dispatch` lists cannot be read; an OpenAPI document's committed entries (`packages/contracts/schemas/dispatch-openapi/` or `dispatch-openapi-v2/`, read by `web/scripts/openapi-entries.ts`) cannot be read, hold a file that does not parse as JSON or is no path or component entry, or hold a path that is not a JSON object; an import failed to resolve; a project file it reads (`tsconfig.json`, or a file that one references or extends) cannot be read or parsed; or another step of the census throws, whose error message is then the reason.

- **The counts of a pull request:** no file keeps the counts, and no test compares them with any.

## Measuring a tab's work

`bun run measure:tab-work` measures what five tabs of one reader cost the real server, for each event type of `DISPATCH_EVENT_TYPES`, and prints one `tab-work` line for each page.
The tabs are A's issue page, the Inbox with its reading pane on one of A's asks, the board of project P, the agents page with one agent's view, and A's spec opened to read.
Each window holds one event of its class, made by the product write that makes it or by the test hook that publishes an event of a given type, and a closing event on project M, which no tab shows.
A window opens only once the measure's own subscription has received every event at or below the `event_head` that `GET /auth/whoami` answers just before it, and the tabs have flushed the work of each such event that reached that subscription after the clock last flushed, so that no earlier write's late event counts as the window's.
A window that waits for this past 600 s is UNKNOWN, naming the first event the subscription did not receive or that the head could not be read.
Every event above the head read just before the open was committed after that read, so it is in the window wherever the subscription received it, and a second event among them makes the window UNKNOWN.
The reads an event changed are judged by the server's answers before and after the window, as the tab's viewer.
A read the server answers 503 `EVENT_HEAD_UNAVAILABLE` is asked again within the read's 600 s; an answer of 500 or more that stands at the end stops the run, so the window is UNKNOWN, never changed.

```bash
cd packages/dispatch
run="$(mktemp -d "$TMPDIR/tab-work.XXXXXX")"
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  bun run measure:tab-work -- --shape ci --check requests,hidden,polls,lists,live,sign-in --out "$run/ci"
```

- `--shape ci|production|production-10x|empty` is the data shape of `e2e/shapes.ts`; `ci` when absent.

- `--pages`, `--classes` and `--check` take comma-separated lists of pages, event types and bound groups (`requests`, `hidden`, `polls`, `lists`, `live`, `sign-in`, `sockets`); each is all of them when absent.

- `--check` chooses the groups that decide the exit; every group that ran is printed.

- `--out <dir>` is the run directory; without it the runner makes one under `$TMPDIR` and prints its path.

- `--web <dir>` serves an already built `web/dist`, the base's for instance, and skips `build:web`.

The runner builds the contracts and the web app, seeds a Postgres of its own under `$TMPDIR` (`DISPATCH_E2E_PG_BIN` names its binaries) with `dispatch-seed --counts`, starts one stack on it and runs `e2e/tab-work.e2e.ts` in Chromium.
`bun run shapes:counts -- --shape <name> [--out <file>]` prints the resolved counts of a shape of `e2e/shapes.ts` as JSON, or writes them to `<file>`, the file `dispatch-seed --counts` reads.
The runner exits 0 when every checked bound holds, 1 when one breaks, naming each breach, and 2 when a checked page, class or group counted nothing (UNKNOWN), or on a usage error.
Usage errors include a `DISPATCH_E2E_PROCESSES` other than `1` and a set `PLAYWRIGHT_BASE_URL`.
An UNKNOWN exits 1, not 2, only when its one cause is a renderer crash of its own page or a busy settle that the same run names as a breach.
Uncounted list answers are UNKNOWN even beside counted answers for the same read, with a crash as their cause only when that crash prevented counting, and the busy settle that stopped the run as their cause only when that stop cut off every uncounted answer of the read.
The run captures original list response bodies through a dedicated page CDP Network session, with the per-response and per-page buffer bounds of `e2e/tab-work/list-responses.ts`; these bounds do not allocate the buffers up front.
It never repeats a request to count its answer.
Buffer overflow, a failed body read or a body that holds no list leaves that original answer UNKNOWN; a later answer, crash or busy settle cannot explain an earlier uncounted answer.
A tab whose renderer crashes, which the run sees by Playwright's `page.on("crash")` alone, is a breach that names the page, the class or step and Chromium's own words when matched: the run reads that tab no more, measures every other tab through every step and class, and prints each class and group the crashed tab could not then measure as UNKNOWN with that crash as its cause.
The run keeps the newest known crash-reason line: V8 or out-of-memory failures, fatal errors, failed checks, or a deliberate `chrome://crash` reason.
It excludes OOM-score permission warnings.
When none matches, the breach and diagnostic say no known crash-reason line matched the captured Chromium log.
An unmatched log does not establish that Chromium wrote no reason.
A tab that, with no crash, receives no frame of a window's marker or no heartbeat in the time the run waits for one went silent: the run reads that tab no more but leaves it open.
Each measured-phase call through `e2e/api.ts`'s `request()` that carries no signal of its own has a deadline of 600 seconds for all shapes, including its shared authentication wait and complete response body.
Calls with their own signal keep the caller's existing bound.
Helpers can do work outside that deadline, such as `handAskOn`'s recipient sign-in before `request()`.
A tab whose renderer stops answering, with no crash, holds every call of the run's that waits on it, and each call of the page clock waits on every tab, so each such call after the load is bounded by the load's 600 s.
Where the bound passes, each tab that answers no probe of its own in 120 s stopped answering: the run names it, where it stopped and the call, closes it and goes on.
A tab that went silent or stopped answering breaks no bound: its unmeasured classes and groups are UNKNOWN with that loss, not a crash, as their cause.
Where every open tab answers but the call does not, the run records one stop with the operation, step or class and error.
For a settle (`context.clock.runFor`), the run first reads each open tab's main-thread `TaskDuration` through its enabled CDP Performance session.
At the 600 s bound, each tab's probe reads its page clock and `TaskDuration` within the same 120 s window.
A tab whose page clock is short of the settle's target time is stalled.
The settle is busy only when at least one tab is stalled, every open tab answers its page-clock probe, and each stalled tab's task time is at least half the wall time waited.
Exactly half counts, and task time is the probe's `TaskDuration` minus the start's, never the probe value alone.
A missing, rejected or unanswered task-time read, or an answer with no `TaskDuration`, cannot establish a busy stalled tab.
The busy-settle breach names each stalled page, the class or step, the operation, the wall-time bound, the wall time waited, each stalled tab's task time beside its read-to-read wall time, and every probe answer.
The run stops and each class and group it could not measure, including its own run UNKNOWN, has that busy settle as its one cause.
A settle that is not busy stays UNKNOWN and prints the bound, every probe answer, and each stalled tab's page clock against the target and task time or why it has none.
Once a probe of a settle's call has closed a tab that did not answer it, no later bound of that call is a busy settle: the settle stops as an UNKNOWN.
Every settle, one that ends in time included, records how its wait ended and the wall time it waited, from the start and on the clock the 600 s bound measures, in the `raw/` log of each tab the run still reads and, for a class window's settle and flush steps, in that class's `settles` on each page's line.
A failure from the pages' load through the hidden step and final capture settles also stops the run, naming the page where established.
A failure or an expired bound while closing the captures, tabs' context or observer also records a stop.
The run prints the full error, measures nothing more, waits at most 600 s for the sizes of the requests that ended before the stop, attempts each close once on a bounded wait and writes its captured observations and UNKNOWNs for all unmeasured work, including never-run windows and sign-in where checked.
A stop attributes no page where none is established and keeps earlier tab losses separate.
Every UNKNOWN without a named crash or busy settle as its one cause exits 2.
A class window refused before it opens, and each class window after it, is UNKNOWN for `requests` on each page with that refusal as its cause, whether or not a later step stops the run.
A request's bytes are the response body size Playwright reports for it (`request.sizes()`), a failed request's included, kept where that size answers after a stop; a request whose size could not be read, or whose end the log never holds, counts in its read's `unknownSizes` rather than as 0 bytes.
Each such read of a span its page measured to its end is also the run's own UNKNOWN, naming the page, the class or step and the read, so the run exits 2 while its request counts, the bytes that were read and its breaches stand.
A report file that cannot be written still fails the row.
A failed owner-issue lookup, one the server answers with a status of 500 or more, or one that has no answer, its body included, in the load's 600 s on any path, leaves the affected completed hook window UNKNOWN instead of treating its read as another owner's.
An answer below 500 that names no issue, a 403 or 404 among them, is another owner's read.
A failed sign-in operation leaves `sign-in` UNKNOWN with the operation and error, without discarding completed tab observations.
Each open and close of the sign-in step's contexts, and each of its other lifecycle calls and navigations, waits on the load's 600 s, one call at a time: the step's first failure is the one named, and a close that fails after it is printed apart.
The `empty` shape holds no row, so its run is UNKNOWN and exits 2.
The sign-in step runs its signed-out clock's 5 minutes in steps of 5 s and stops early once every settled signed-out tab has sent more than 1,000 `/auth/whoami` requests (the cap) or after 180 s of real time, and then reads each tab's count as a breach of at least that count that names where the clock stopped and why, or as UNKNOWN where the tab sent none.
Its sign-out act accepts the one `window.confirm` the page asks while the act runs, which the page asks when another tab does not answer in 300 ms of real time what the sign-out would discard there (`OTHER_TABS_ANSWER_MS`); the `sign-in` group lists each confirm it accepted apart, as no breach, and the act dismisses any other dialog, so the step fails on it.
The run directory holds `counts.json` and `subjects.json` (the shape and its rows), `tab-work.jsonl` (one line per page), `verdict.json` (every breach and UNKNOWN, which the runner's exit reads) and `raw/` (each tab's requests and frames and each settle's wall time, and the measure's own subscription).
A run in a directory an earlier run wrote removes its `tab-work.jsonl`, `verdict.json` and `raw/` first.
A SIGTERM or a SIGINT, and a SIGHUP the runner was not started ignoring (`e2e/signal-ignores.ts`), stops the stack, the runner's Postgres and the Playwright run before the runner ends.
A step of the runner's cleanup that fails is printed, and the runner keeps the exit its verdict gave.
`e2e/tab-work/line.ts` says what each field of a line holds.

Each `verdict.json` (version 2) holds a `run` object naming the checkout's `commit`, whether it was `dirty` (`"unknown"` where `git` is absent), and `web` (`"head build"` or the `--web` path).
The runner reads them before it writes into its run directory, so a run directory inside the checkout does not make the checkout `dirty`.
The git subprocesses that read `commit` and `dirty` ignore every inherited `GIT_*` variable, so they read this package's checkout.
`bun run measure:tab-work:compare -- <run>/verdict.json [--against <other>/verdict.json]` prints a run's header, per-page totals, per-group counts, UNKNOWNs and grouped breaches, or its breach-by-breach difference against another run, while printing each breach's real reason and read: for the comparison it pairs a busy settle by its call, its step or class window and its stalled pages, and a renderer crash by its page and its step or class window, leaving out the readings and Chromium's words that differ between runs, and it normalizes UUIDs and `after=<digits>` in every other breach's read.

A run at `production` or `production-10x` goes as a Job of the cluster's builds namespace, never in an issue pod, with the same command and counts: such a run beside other work in a pod's shared memory can end every process of the pod.
A run in an issue pod is for `ci` and `empty` alone.

### Seeding a named shape

`dispatch-seed --counts <file>` seeds one named shape in place of the default data set.
`bun run shapes:counts -- --shape <ci|production|production-10x|empty> --out <file>` writes its resolved counts from `e2e/shapes.ts`.
The seed decodes the file strictly and refuses a field it does not name.
`--counts` takes no `--scale` and no `--profile`, and it refuses a database that already holds a row, as the default data set does.
From the repository root:

```sh
cd packages/envoy
go run ./cmd/dispatch-seed --database-url <url> --counts <file> [--subjects <file>] [--no-migrate]
```

The shape holds two people, `alice` (the reader) and `bob`; project `SHAPE` with `project_issues` issues whose default assignee is `bob`, among them the subject issue A (`SHAPE-1`) and `SHAPE-2`; and project `MARK` with one issue, which no measured page shows.
A's spec is `subject_issue.spec_bytes` bytes of markdown with `subject_issue.block_asks` question blocks.
It is written through the document service as an issue's create writes it (`docs.New`, `Join`, `SeedText`, `QueueVersion`, `IndexDocumentReferences`), so it carries its document state and reads back whole, which the documents of the default data set do not (`packages/envoy/cmd/dispatch/README.md`).
The service then settles it at once, so the question blocks are asks, and the block index tick (`ReconcileBlockIndex`) drains what that leaves owed.
A holds `subject_issue.comments` comments by `alice` and `bob` in turn, `subject_issue.candidates` of them with a `#` candidate in the rule of `commentBody` in `e2e/question-map-load.e2e.ts`, one comment that holds a GitHub issue URL alone, which the page draws as a card, and a link to one pull request.
The next comment without a candidate cites `SHAPE-3`, or `SHAPE-2` where `SHAPE` has two issues, so the issue page reads that issue's summary as it loads.
Where `SHAPE` has a third issue no comment of A cites `SHAPE-2`, so the measure's own comment that cites it adds a reference the page did not hold.
A holds `subject_issue.asks` open asks, which wait on `bob`.
`other_open_asks` more open asks are on other issues of `SHAPE`, and the first `reader_waiting_asks` of those, at most `other_open_asks`, are handed to `alice`, so the Inbox read answers `inbox_open_asks` rows.
No other issue of the shape holds a document.
Every row goes through the writers and the server's own indexers of the default data set, every event is already published, and the owed work is settled as the default data set's is.
The rows the document service writes carry the database's clock and the ids it mints for A's block asks, which two seeds of one counts file do not share.
Every other row is the same in both.
The roster is no table of Dispatch: its `roster_agents` session ids go in the subjects file, for the measure to write into the fake Envoy listener.
`--subjects <file>` writes that file as JSON: the reader's and the other person's logins (`reader`, `other_person`), the keys of the two projects (`project`, `marker_project`), the issue keys (`subject_issue`, `second_issue`, `marker_issue`), the spec's slug, artifact id and block ids (`spec_slug`, `spec_artifact_id`, `block_ids`), the id of A's first open ask (`subject_ask_id`), A's pull request and the URL of its card comment (`pull_request_url`, `github_card_url`), and the roster's session ids (`roster_sessions`, UUIDs).
At the `empty` shape the command migrates the database and writes no row, and the subjects file holds `"empty": true` with every other field empty.

### Publishing an event for a measurement

With `DISPATCH_TEST_HOOKS=1`, `POST /api/v1/events/_test/publish` takes `{type, issue?, project?, payload, actor?}` and appends one event through the server's own event write.
It accepts any type of `DISPATCH_EVENT_TYPES` and answers `{id, seq, type}`, so a browser test can make an event of a type that no single write of the harness makes.
The event log and the live feed carry it as they carry any event of that type.
The hook accepts a cookie, trusted header or bearer, and `actor` names the session a bearer that proves none writes as, as on every write.
It takes exactly one owner, an `issue` or a `project` of a kind the type's writers append it on, or neither for `priority.updated`, `references.published` and `user_agent_state.updated`, which the server writes with no owner.
A `message.*` event takes an issue or neither, never a project; with neither, its payload must address a session.
The server embeds `packages/contracts/schemas/dispatch-event-payloads.schema.json` and reads `payload` with its type's contract.
It refuses a type outside the list, or one the hook holds no owner rule for, with `400 EVENT_TYPE_INPUT`, an owner the type does not take with `400 EVENT_OWNER_INPUT`, a payload the contract does not read with `400 EVENT_PAYLOAD_INPUT`, which names the first place that fails, and an issue or a project that does not exist with `404 ISSUE_NOT_FOUND` or `404 PROJECT_NOT_FOUND`.
An ask event's `id` is a uuid, and every ask event but `ask.opened` names an ask that an event of the log already opens.
Each read of an ask event reads the ask's first event, so the hook refuses any other with `400 EVENT_PAYLOAD_INPUT`, naming the id, while an `ask.opened` may open an ask that no row holds.
It changes no row but the event, the owner's event bookkeeping that the event's insert writes (an issue's `last_seq`, `last_event_at`, `last_event_at_seq` and `updated_at`, and a project's `last_seq` alone) and the display trees the server stores for the event's texts.
It writes on the process the call reached alone and notifies no other process, since every process carries an event of the shared log to its own sockets.
The browser suite's two-process proxy sends it to one process (`e2e/round-robin-proxy.ts`).
The hook also answers at `POST /api/v2/_test/events/publish`.
Its `/api/v1` path answers `410 API_V1_ENDED`, as every path under `/api/v1` does, once the instant `DISPATCH_API_V1_END` names has passed.
Neither path is mounted without `DISPATCH_TEST_HOOKS=1`.
Leave the flag unset in every real deployment.

## Local instance

`bun run dispatch:local`, from the repository root or from this package, brings up a seeded
Dispatch signed in as a person, to prove a change to a surface only a human acts on (the Inbox and
its snooze, the Agents page and its direct messages, a broadcast) with no production step. It is
the end-to-end harness, left running: it builds the SPA, starts the harness through
`e2e/harness-start.ts` as a Playwright run's stack pool does (the fake Envoy, the fake GitHub, the fake secrets
broker, `e2e/run-server.sh` and the plain-HTTP proxy) on ports the OS chooses, empties the
database, seeds `e2e/workspace.ts`, checks over
HTTP that a cookie from the dev sign-in route reads `/auth/whoami`, the Inbox, the broadcasts and
the agents, and prints:

- the URL that opens the dashboard signed in as `alice` (and one for `bob`),
- the seeded broadcast's page,
- the agent bearer (`e2e-token`) a local Oh My Pi session reaches this instance with,
- the database, the fake Envoy's session list and its reseed endpoint,
- the command that runs a spec against it, with the ports it serves on.

Open exactly the printed `127.0.0.1` origin: `localhost` is another `Host`, and the server refuses
it (`421 HOST_MISMATCH`). Ctrl-C stops every process it started, and so does a failure at any
step; the database's container stays.

Its inputs are the harness's own. `DATABASE_URL`, when set, is used as given: it must be a single
`postgres://` URL whose host (its `host` query parameter when it has one, as for libpq) is
`127.0.0.1`, `localhost`, `[::1]` or a Unix socket directory, and it is emptied and reseeded on
every start. Unset, the command runs `packages/envoy/scripts/dev-postgres.sh`, which creates,
starts or reuses the `dispatch-pg` container, or refuses one whose image or server settings are
not its own (`packages/envoy/cmd/dispatch/README.md`, "Local Postgres"); the command then creates
database `dispatch_local` in it once.
That script runs the container from its pinned image, pgvector on PostgreSQL 18 with `pg_textsearch` 1.5.1 preloaded.
PostgreSQL 18 is the version Dispatch's tests and dev databases run.
Dispatch's migrations need `vector`, `btree_gin` (a contrib extension that PostgreSQL includes) and `pg_textsearch`.
A migration creates each of the three extensions.
A server must load `pg_textsearch` in `shared_preload_libraries`, or its migration fails and the boot says so.
On Cloud SQL, the database flag `cloudsql.enable_pg_textsearch` loads it, which restarts the instance.
The script refuses a `dispatch-pg` on any other image or major and prints the commands that dump its databases and restore them into a new container on the pinned image, quoted so they paste as they read.
The harness ports (`DISPATCH_E2E_PORT`, `FAKE_ENVOY_PORT`, `PLAIN_HTTP_PORT`, `FAKE_GITHUB_PORT`, `FAKE_BROKER_PORT`) are unset unless you need a fixed one:
unset, the OS chooses each, so two instances never collide.
Set, the port is used as given, and an occupied one fails with `address already in use`.
psql runs without `PGHOSTADDR` (`e2e/psql.ts`), and a Ctrl-C ends a psql in flight too.

`DISPATCH_E2E_SPEC_ROOTS` names the roots of The Spec for the server, which `e2e/run-server.sh`
passes on as `DISPATCH_SPEC_ROOTS`.
Unset, the root is `STE-1`, which the seeded workspace does not hold.
Empty, the server names no root.
To try the refusal of an approval request here, set it to the key of an issue that you make.
Then give a child of that issue a spec.

A spec runs against the instance with the printed command, which sets
`DISPATCH_E2E_REUSE_SERVERS=1`, the five ports and the same `DATABASE_URL`; each spec empties the
database and the
fake Envoy, so restart the command to reseed it. `bun run build:web` while it runs refreshes the
SPA, which the server reads from `web/dist` on each request. `docker rm -f -v dispatch-pg` removes
the container, its anonymous data volume and every database in it.

## Acceptance run against the deployed image

The `dispatch.acceptance.compose.yml` Compose file builds a Dispatch image from this tree and runs
it for Playwright with its own Postgres volume and database. It signs `alice` and `bob` in through
the dev sign-in route, as the local harness does. It also uses an acceptance-only agent token,
disabled NATS, and a private loopback fake Envoy with no token. `FAKE_ENVOY_PORT` and
`ENVOY_IMAGE_TAG` are its only required inputs: the acceptance service derives its `ENVOY_URL`
from `FAKE_ENVOY_PORT`, so it is the one harness port this recipe sets, and `e2e:deployed` starts
the fake listener on it. Before any row runs,
`e2e:deployed` puts a session in that fake and requires the server's `GET /api/v1/agents` to list
it, so a server reading another Envoy listener refuses the run instead of answering it from the
wrong sessions (`e2e/global-setup.ts`). With `PLAYWRIGHT_BASE_URL` set that hook starts only the
fake Envoy and the plain-HTTP proxy, the latter on a
port the OS chooses. The fake Envoy makes subscriber, Agents-page, and fixture-hook rows exercise
the deployed server instead of a real session. Fake GitHub rows still skip because the acceptance
service does not configure that listener. Its Postgres is PostgreSQL 18 on the volume
`dispatch-acceptance-pg18`; a volume `dispatch-acceptance-pg` left from before holds PostgreSQL 16
data no longer used, and `docker volume rm <project>_dispatch-acceptance-pg` removes it.

```bash
cd packages/envoy/deploy/compose
acceptance_envoy_port=19061
acceptance_dispatch_port=18767
acceptance_pg_port=55660
acceptance_image_tag=dispatch-acceptance-local
acceptance_compose_project=dispatch-acceptance
compose=(env FAKE_ENVOY_PORT="$acceptance_envoy_port" DISPATCH_ACCEPTANCE_PORT="$acceptance_dispatch_port" DISPATCH_ACCEPTANCE_PG_PORT="$acceptance_pg_port" ENVOY_IMAGE_TAG="$acceptance_image_tag" docker compose -p "$acceptance_compose_project" -f dispatch.acceptance.compose.yml)
"${compose[@]}" build dispatch-acceptance
"${compose[@]}" up -d dispatch-acceptance
cd ../../../dispatch
FAKE_ENVOY_PORT="$acceptance_envoy_port" \
PLAYWRIGHT_BASE_URL="http://127.0.0.1:${acceptance_dispatch_port}" \
PLAYWRIGHT_DATABASE_URL="postgres://postgres:dispatch@127.0.0.1:${acceptance_pg_port}/dispatch_acceptance?sslmode=disable" \
E2E_AGENT_TOKEN=acceptance-token \
bun run e2e:deployed
cd ../envoy/deploy/compose
"${compose[@]}" down -v
docker rmi "ghcr.io/cybermonklabs/legion/envoy:${acceptance_image_tag}"
```

`e2e/seed.ts` empties its database before each scenario. Always set
`PLAYWRIGHT_DATABASE_URL` to an isolated test database when using a deployed URL.

## Accessibility and visual review

`e2e/review-routes.ts` is the list of routes two layers read: the axe scan of
`e2e/accessibility.e2e.ts` and the visual review
of `e2e/visual.e2e.ts`, whose baselines are committed as
`e2e/__screenshots__/<project>/<route>-<scheme>.png`. An axe finding is fixed in `web/src`.
A baseline comes only from the pinned container, through
`e2e/visual-run.sh --update-snapshots`; the script's header says how to take one from CI on a
machine with no container.

A third layer holds every page to the layout rule of `web/src/AGENTS.md` ("Layout"), and
`bun run e2e:layout` runs all of it. It reads the routes of `e2e/layout-routes.ts` - every
reviewed route, the excluded ones whose reason argues only against a shot or a scan, two pages a
reader's choice in this browser draws another way (the new issue page, the project's board), and
the project page and its Architecture tab, which a project with an architecture source draws -
over the review corpus and a stress layer that writes
production's lengths (`e2e/layout-seed.ts`), at 360, 900, 1280, 1440 and 1920 px, and again in
each state a route names (the Peek drawer open, rows or agents selected, the issues table searched
for the stress issue, whose row the plain load's window does not draw, Dashboard's tiles opened,
the Inbox's first item opened and left, and the stress layer's approval of a spec and its
Verification document opened by its own row, whatever item the Inbox lists first). A state is
read once what it opened is drawn.
At each width `e2e/layout-check.ts` loads the page fresh, waits for `waitForRouteSettled`, and runs
`measureLayout` (`e2e/layout-measure.ts`) in the page: a page that scrolls sideways, a box that
does for anything but a code block, one picture wider than the box, a data table, a board's
lanes or an issue map's own box, something cut off at a side with no ellipsis (a code block's
text, a picture and a fixed layer's own text among them), a closed `data-layout-group` showing
more entries than its cap, a
group that declares a cap other than a whole number from 1 to 10 or marks more than one "+N"
control, and a group the route must mark (`requiredGroups`) of which no shown entry is marked.
Each direct child of a `data-layout-group` element is one entry, except the one "+N" control,
which is marked `data-layout-more`; so each child must be one chip, since a child that draws
several chips still counts as one and its group can show more chips than its cap and pass. The
rows are
`e2e/layout-rule.stub.e2e.ts`, in the stubbed layer on every pull request: their HTTP answers are
recorded as every stubbed row's are, and the document and live sockets beside the HAR
(`e2e/layout-sockets.ts`); `bun run e2e:stub:record -- layout-rule.stub` records them again after
a change to the stress layer. Before the next width, the row moves the pointer to the viewport
origin so a resize does not open a link preview at the previous click's position.
The rows draw the app's font stacks in faces committed under `e2e/fonts/` (each directory holds
its licence), the faces CI resolves for them: the root's
`Inter` in DejaVu Sans, Tailwind's `--font-mono` and `--font-sans` (opened with them for the rows)
in Liberation Mono and Liberation Sans, and the editor's `SF Mono` and the diagrams'
`JetBrains Mono` in DejaVu Sans Mono. A reading fails if a face its page draws does not load, if
the sheet that declares them never reached the page, or if the root's `Inter` text is not drawn
in DejaVu Sans; it loads no face its page does not draw. The rows run
in `en-US` and UTC, so a run on any machine measures the text CI measures.
`e2e/layout-measure.stub.e2e.ts` draws each defect and each allowed
case, and holds the instrument to reporting the one and not the other.
`e2e/issue-header-layout.stub.e2e.ts` holds today's issue header below its title to a height at
360 and 1280 px, and each issue tab whole inside its list and the viewport.
`e2e/inbox-approval-layout.stub.e2e.ts` reads every frame of an approval the Inbox opens, at 360
and 1440 px, from its loading skeleton to its document's text, and fails on a frame whose content
is shorter than one before it: a reader's place in it never moves (point 6). It then resizes the
window and the reading column, fails where either step changed no height of the box, and fails on
any `error` event the window takes, as a `ResizeObserver` that resizes what it watches can raise.
A row fails on every breach a reading finds, each named by the locator the row prints (for a page
that scrolls sideways, that of the deepest element past the viewport), on a group the route must
mark and the page does not, and on a page whose own region drew fewer than 100 elements (or the
route's own `minElements`). Nothing lets a breach through: a page that breaks the rule is fixed in
the change that finds it. `e2e/__tests__/layout-routes.test.ts` holds the routes to every reviewed
page.

Point 5 of the layout rule in `web/src/AGENTS.md` sends a header's other properties into Details,
removes one the page already shows at every width outside a closed disclosure, and leaves a
property that seems to serve no reader in place until that page's owner decides otherwise and the
decision is recorded. A list row, a card, a table cell, a settings row and a status bar keep the
marks they show, because a reader chooses an item by them.

## Phone check

Browser emulation covers responsive layout. A phone acceptance check runs against
a tailnet-reachable Dispatch server: configure `DISPATCH_LISTEN_HOST` with the
host's Tailscale IPv4 address (`tailscale ip -4`), use that tailnet address and
`DISPATCH_PORT`, open the Inbox from the phone, and answer an open ask. Set
`DISPATCH_INSECURE_COOKIE=1` only for HTTP; HTTPS keeps the normal secure cookie
setting.

## Expert-path timing report

`scripts/expert-path/expert-path-timing.ts` reads real use. It starts no browser, sends no message,
and writes nothing to Dispatch. It prints Markdown only after the report passes validation.
Use UTC times. The end of each window is exclusive.

From the repository root, run the historical report in a pod with Cloud Logging and transcript
metadata read access. Set `DISPATCH_TOKEN_FILE` to the pod's Dispatch agent bearer file.
Set `DISPATCH_HTTPS_ORIGIN` to the deployment's HTTPS origin.
The reader refuses a pod's plain-HTTP service address.
Set `LOGGING_PROJECT`, `LOGGING_LOCATION`, `LOGGING_BUCKET` and `LOGGING_VIEW` to its request log view.
Cloud Logging's own bucket and view names, such as `_Default`, are accepted.
These values also have corresponding CLI flags.
Use `--logging-namespace` if the namespace is not `dispatch`.

```bash
bun packages/dispatch/scripts/expert-path/expert-path-timing.ts \
  --login "$EXPERT_LOGIN" --issue-a "$ISSUE_A" --issue-b "$ISSUE_B" \
  --from "$JOURNAL_FROM" --logs-from "$REQUEST_LOG_FROM" --to "$WINDOW_END" \
  --dispatch-url "$DISPATCH_HTTPS_ORIGIN" --tq >"$RECORD"
```

`--logs-from` can start every request group earlier than the event and transcript window.
Use the oldest timestamp the request view retains, up to 90 days.
The first Cloud query keeps the first-screen filter: Inbox, replies, the two issue reads and
session messages. The second reads the other Inbox thread routes, the three named writes and
the delivery requests. Only the first query reads `GET` session messages. Its results can
describe both first-screen and Inbox endpoint time.

Each group uses its own cursor and reads up to 20,000 rows per page.
The order uses Cloud Logging's envelope timestamp, newest first. On a capped page, the reader
keeps only rows newer than the oldest millisecond. The next query rereads that millisecond.
It uses the next millisecond as the exclusive upper bound. The report prints each exact query.
A capped query lists the inclusive cutoff and counts only rows kept for projection.
The reader refuses the report if the upper bound cannot move earlier or a group needs more than 128 reads.

For the post-roll delivery report, the reader joins a unique successful Send and a committed first-attempt accept by message ID and target session.
The Send must match one of the selected browser assets.
The accept's logged `message_id` marks a commit. A successful response without that field does not prove a new accept.
The reader uses the Send's `envoy_envelope_id` to look up listener records at project scope, outside the request log view.
It reads only accepted `listener send` entries from `envoy-listener` in the selected namespace (`dispatch` by default).
The query requires `source=dispatch`, `outcome=accepted` and `status=200`.
Each query uses up to 50 exact event IDs and returns up to 100 rows.
It starts at the request log start and can extend up to 60 seconds past the request log end, but not past the current time.
The reader refuses the report if a batch reaches the row cap or the run needs more than 128 batches.
The query projects the timestamps, insert ID, event ID, target session, and fields that identify the accepted listener record.
The query never projects `payload_summary` or other message content.
The reader requires one accepted listener record with the exact event ID and target session. It never joins by time alone.
The report retains the exact queries and links the ranked listener record.

The fleet announcement identifies a server commit, not an individual request.
A request without the browser asset field remains unattributed.

The event journal returns pages of 1,000 events, newest ID first, with no timestamp filter.
Each `before` cursor uses the smallest ID on the previous page.
A short page means the scan reached the end of the retained journal.
Otherwise, the reader stops after two consecutive full pages. All timestamps on those pages
must precede the requested start by more than ten minutes.
If a page fails or the IDs do not move strictly backward, the reader refuses the report.
The report lists the page count, ID range, and oldest and latest timestamps found. ID order is not timestamp order.

After either stop, journal delivery rows use the requested start and select Sends by creation time.
An accept can fall after the selected end.
The latest scanned timestamp, not `--to`, sets the observation limit for censoring.
An eligible Send without a first-attempt user-turn accept within 60 seconds counts as censored
only if the scan found a timestamp more than 60 seconds after the Send.
Normal user-turn elapsed time is a session-and-time estimate, not verified delivery of a specific message.
The report uses the session's first user row after acceptance if no other accept lies between them.
Ambiguous, stale and unknown matches give no time.
For observed hosts, the reader checks the latest load timestamp in `tq`. A host that stopped
loading later can still time an earlier row it loaded.
Historical mode does not use Datadog.
With a Dispatch origin and historical answer requests in the request-log window, the reader
queries `GET /api/v1/issues/<KEY>/asks?state=all` for each of the two selected issues.
It keeps only `id` and `issue_key` from those lists and matches the ask UUID in the logged answer
path. The report lists both queries. The current ask lists identify an issue, not the view or
press that sent the request. A request with no match, including one for a deleted ask, counts as
unassigned and does not contribute to either issue's timings.

For a file-only read, use the same options for the login, issue keys and dates. Do not give
`--dispatch-url`, `--tq` or `--rum`:

```bash
bun packages/dispatch/scripts/expert-path/expert-path-timing.ts \
  --login person@example.test --issue-a EXAMPLE-12 --issue-b EXAMPLE-34 \
  --from 2026-01-02T00:00:00Z --to 2026-01-03T00:00:00Z --log-file ./dispatch-requests.log
```

For a historical `--log-file` read, use a regular file and leave it unchanged until the report
finishes. The reader scans it twice in file order: first for delivery joins and to check whether
ask lists are needed, then to collect the evidence needed to rank requests. It refuses the report
if the file changes across those reads. Go `slog` and JSON objects on separate lines stream during
each scan. A Cloud Logging JSON array loads in full for each scan for compatibility.
Include Dispatch request records and, for the listener interval, the accepted Envoy listener records in the same file.
The reader uses the same metadata and exact joins without a Cloud Logging read.
It uses only supported request routes, successful statuses and the recorded caller kind.
Historical timings describe the server endpoints, not a first screen or a press result.
The Inbox rows cover ask, issue comment, issue message, artifact comment and agent message reads.
Other views use those routes too. Issue comment writes are timed separately by the issue
in the request path. A file-only read has no ask lists, so it counts answer requests as
unassigned and gives no issue-attributed answer timings.
An old live Send without a message ID can time its endpoint but cannot time delivery.
Leave the stored historical records unchanged.

The merge can happen before the RUM seed.
To enable browser Real User Monitoring (RUM), set `DISPATCH_RUM_APPLICATION_ID`, `DISPATCH_RUM_CLIENT_TOKEN`,
`DISPATCH_RUM_SITE` and `DISPATCH_RUM_ENV` in the Dispatch deployment from its RUM seed.
Use the browser client token, not a Datadog API key.
Dispatch serves these settings in the dashboard shell at runtime.
The browser sends its batches to the same-origin `/api/v2/rum/forward` route.
Once a signed-in browser's request passes Dispatch's checks and Dispatch reads the full body within the size limit, a browser disconnect does not cancel forwarding.
Dispatch forwards the body unchanged without validating its contents.
The intake request still has a five-second timeout.
A monitoring batch the browser accepts on page exit can still be lost depending on how you leave, and the production loss rate is unmeasured.
The dashboard uses Datadog Browser RUM Slim: it records views, actions and vitals, but ships neither session replay nor profiling code.
Dispatch starts without browser RUM if the set is incomplete or the site is unsupported.
It logs one startup warning with the affected setting names, not their values.
If all four settings and the test override are empty, Dispatch disables RUM without a warning.
If the page has no RUM configuration, correct the settings and restart the Dispatch pods before measuring.

A post-roll read covers one or more deployments of production's Dispatch, which a deployment file gives.
Each deployment names its server build, its exact browser asset and when it served.
`since` is the start of its first serving process and `until` the last process's deregistration (`dispatch: deregistered this server process`), both read from production's metadata.
The process drains requests before deregistering, so its `dispatch: shutting down` time is not the end of its span.
The time `dispatch deploys` recorded is not that span; give it as `recordedAt` where it is known, and the record prints it beside the span, or says it is unknown.
Deployments may overlap during a rollout, but every moment of the selected window must fall inside one of them.
The reader refuses a gap, naming the time it leaves uncovered.
An earlier build whose serving span ends at the window's start can still name pods that finish draining requests inside the window.
It checks with `git merge-base --is-ancestor` that each server build contains `--merge`, so the runner needs every commit locally, and it names a build that does not.
Set `DISPATCH_RUM_SITE`, `DISPATCH_RUM_APPLICATION_ID` and `DISPATCH_RUM_ENV` to the deployment settings.

This deployment file reads UTC day 2026-12-12, during which a rollout replaced one build with another.
Production recorded the deploy of `6cece6d2` at 01:58:02Z, but the processes of both builds served from 02:00:59Z until the last `abc7d87c` process deregistered at 02:06:36.092Z.
Replace each placeholder with the pod names, proof links and evidence links of the deployment you read:

```json
{
  "deployments": [
    {
      "server": "abc7d87cc9895afeb52951022a883f3075caaa26",
      "browser": "/assets/index-Z-Xiwe_1.js",
      "since": "2026-12-11T11:32:40.565Z",
      "until": "2026-12-12T02:06:36.092Z",
      "recordedAt": "2026-12-11T11:31:30Z",
      "proof": "https://dispatch.internal.example/<release and serving proof of abc7d87c>",
      "rumEvidence": "https://dispatch.internal.example/<RUM settings evidence for abc7d87c>"
    },
    {
      "server": "6cece6d2631cdcae657df24b08c873a9acc6e08d",
      "browser": "/assets/index-DokxzH2V.js",
      "since": "2026-12-12T02:00:59.058Z",
      "recordedAt": "2026-12-12T01:58:02Z",
      "proof": "https://dispatch.internal.example/<release and serving proof of 6cece6d2>",
      "rumEvidence": "https://dispatch.internal.example/<RUM settings evidence for 6cece6d2>"
    }
  ],
  "podBuilds": {
    "dispatch-<replicaset>-<pod>": "abc7d87cc9895afeb52951022a883f3075caaa26",
    "dispatch-<other replicaset>-<pod>": "6cece6d2631cdcae657df24b08c873a9acc6e08d"
  }
}
```

A deployment that still serves gives no `until`, and only the latest-starting deployment may omit it.
`podBuilds` maps each serving Dispatch pod's name, `resource.labels.pod_name` in Cloud Logging, to the commit its NATS identity line names (`msg="envoy nats connected"` with `name="dispatch legion@<commit>"`).
Each deployment must give `rumEvidence`, an HTTPS link to the evidence of whether its serving intervals had RUM's settings, from the merge's first serving process through the first day read; it names each setting's presence and never its value.
The file may also give `listenerImages`, a list of objects with `image`, `commit` and `proof`.
Each `image` is a registry reference pinned by `@sha256:<64 hex digits>`, such as `ghcr.io/example/envoy@sha256:<digest>`, `commit` is its 40-digit commit, and `proof` an HTTPS link.
The record names these listener images as provenance only: listener lines contribute times, never a listener build's attribution.
Without listener image provenance, the record states that it cannot answer the production-day check.
Run after the last day of the window ends:

```bash
agent-secrets --ttl 900s --reason "Read Dispatch RUM timings for $TRACKING_ISSUE" \
  DATADOG_DISPATCH_RUM_READ -- bun packages/dispatch/scripts/expert-path/expert-path-timing.ts \
  --login "$EXPERT_LOGIN" --issue-a "$ISSUE_A" --issue-b "$ISSUE_B" \
  --rum --merge "$MERGE_SHA" --deployments "$DEPLOYMENTS_FILE" --to 2026-12-13T00:00:00Z \
  --dispatch-url "$DISPATCH_HTTPS_ORIGIN" --tq >"$RECORD"
```

One deployment can still be given with `--browser-build`, `--server-build`, `--fleet-since`, `--release-proof` and, when another build replaced it, `--fleet-until`.
These flags give no pod map, no RUM-settings evidence and no per-build split.
The record says it cannot answer the production-day check.

The window starts at the first completed UTC day the deployments cover.
Each step's window grows one completed UTC day at a time, up to seven, until the step's whole step holds 20 events of each cohort.
Every row of that step, in both cohorts and for each build, reads the step's window.
A row with fewer than 20 events gives its count only.

Each row counts for the build that wrote it, never by time alone.
A RUM event counts for the deployment of its browser asset.
A request line counts for the Dispatch build of the pod that wrote it, as `podBuilds` gives it.
A line from a given build's pod counts for it even outside its serving span: spans prove coverage only, and pod identity proves attribution.
A request line naming no pod, such as a plain slog line, and a RUM event whose asset two deployments name count in the whole row and as unattributed.
A request inside the window from a pod that `podBuilds` does not name refuses the record, naming the pod and the time and asking for its build from production's metadata.
A request from a pod mapped to a build the file does not give also refuses the record inside the window, naming the pod, the build and the time.
Outside the window, in the extra seconds the reader reads to join a press or an accept, such a request supplies no server or delivery sample.
A named press can still use such a request to validate its RUM timings when its timing ID matches an actually read line set aside solely because its pod is absent from `podBuilds` outside the selected window in the join margin.
The line must still pass the unique-ID, route, method, login, browser asset, issue and timing checks.
That run contributes no server timing, including no unattributed server timing; its browser timings still count for its asset.
A missing or mismatched line, or an ID duplicated across admitted and set-aside lines, still excludes the press.
All five delivery-log parts and the Send estimate's whole and server parts count for the Dispatch pod that served the Send, even when the accept runs on another given build or an old browser asset sent it.
The accept's build is still checked independently.
The "Database creation to attempt 1 accept" and "Accept to transcript user turn" parts count as unattributed because their journal and transcript rows name no pod.
The browser-only press-to-request part counts for its browser asset.
The display step also counts for its browser asset: its RUM mark names no Dispatch pod.
Listener lines contribute times alone: they are never refused or attributed by their listener build.

With two or more deployments, each row is followed by one row for each server build (`Server <commit>, asset <asset>`) and one `Unattributed server build` row.
They split that row's events in its window, so their counts add up to its count.
A build's row gives figures only from 20 events of its cohort in that build.
Per-build rows need no reviewed cause of their own.
Only a whole row whose p90 is over its target needs a cause; a build-only over-target row shows its figures without one.

Every count is of real use.
In a post-roll record, a RUM event counts only from the selected RUM application, environment and assets, and names the login it signed in with; a historical record reads no RUM and states the request and delivery rules alone.
A request line counts only with `caller_kind=user`, or `session` for an accept.
A delivery counts only from a Send that a person made as themself (actor kind `user`, acting for no one) to one session directly, and from that session's first-attempt accept as its user turn.
No field marks a probe account or a synthetic session, so the figures depend on there being none, as a person decided.
The record names no login other than the configured one.

`dispatch.first-screen` measures the Inbox, issue page and agent live view.
On the Inbox it times the first visible paint of the list or the open row's owner line.
The credential requests heading supplies the target only when requests are the sole settled content, including beside a refused-thread line.
It supplies no target beside rows, held rows, a loading skeleton, an empty state or an open pane.
A load that settles on failure lines alone ends its watch without a measured mark or an over-bound mark.
The 15-second bound still applies while a load is pending.
Below 1280 px, the reading view replaces the list, so its owner line supplies the target.
The four named press marks are `dispatch.inbox.open`, `dispatch.issue.answer`,
`dispatch.issue.comment` and `dispatch.agent-live.send`.
The live-view Send mark also times Send again from its original click.
An ignored second press emits no timing mark.
The other timing marks are `dispatch.send`, `dispatch.display` and `dispatch.display-missing`.
The browser and the report share timing types in `web/src/lib/timing-contract.ts`.
This module imports no browser or live socket implementation.

The report puts frame estimates in **Draw estimate** rows, separate from native paints.
The browser still sends `render_source: frame_bound` for an estimate.
For named presses, **Draw estimate width** reports `render_bound_ms`, the time between the two animation callbacks.
That interval does not bound the paint time or measure the estimate's error.
The error is unknown without a native paint time for the same draw.

Only custom RUM actions contribute timing rows. The Inbox includes `/credentials/*`, but not
the separate `/credentials/machine` page. The named presses are opening an Inbox row,
answering an ask and posting a comment on Issue A, answering an ask and posting a comment on
Issue B, and sending a message in the live view. Neither issue's rows include the other issue.
An Inbox open that draws its result counts even when the cache or a read already out before the press serves it.
Such a mark has no request fields: it never names the timing ID of a read it did not make, and it
adds no browser request or server timing.
For a press whose mark names a timing ID, the report requires one RUM mark and one successful request
log line with the same timing ID. The browser opts in with `Dispatch-Timing: 1` and uses the UUID
Dispatch sends back in `Dispatch-Timing-Id`. An older server, or Dispatch's replay of a keyed write
(`Idempotency-Replayed`), can answer with no timing ID.
The route, method, login and exact browser asset must agree. When the response arrives on
another page, the mark names the fixed route pattern at the press, not the page at emission.
The issue press mark names a selected issue. The comment's request must name that same issue.
The report excludes missing, duplicate and mismatched evidence and counts the exclusions.
The ranked sample links the RUM action and, for a joined request, its log line when links are available.

A named press is one run from the original press, through every automatic retry of its request,
to its result. The 15 s bound counts from the original press, and a retry does not restart it.
The mark's request fields depend on how the run ends:

1. An Inbox open whose read answers on its first attempt names that request's `request_id`,
   `request_route` and `request_ms`.
2. An Inbox open whose read fails and whose retry answers and draws the result names the
   answering attempt's `request_id`, `request_route` and `request_ms`, and `request_attempts`, the
   number of attempts the read took. Its whole step runs from the original press; its browser
   request and any server part are those of the attempt that answered.
3. An Inbox open whose result still waits at the bound for its thread's own read, while that read
   is out, sends its mark at the bound with `request_pending: true` and that read's
   `request_route`. Its own read is the ask, the comment list, the message list or the session's
   messages the open reads. That read can be one that was already out before the press, or the
   refetch of a list the cache held without the thread's root. Only a read the result still needs
   can be pending: a refetch made after the result had its data is not that read, even while it is
   still out at the bound. A document read the result also waits on is never named.
4. A measured Inbox open served by the cache or an untimed read names no request field. Untimed
   reads include one already out before the press and a refetch of a cached list. A measured open
   whose own read's first attempt answered with no timing ID also names no request field. It
   never names another read's timing ID.
5. An open that has not sent its mark stops without one when its query finally fails. This
   applies to a cached-list refetch, whether the thread's root is missing or the result already
   has its data. An open whose page is hidden or left before its result draws and before its
   bound sends no mark.
6. A named write (an answer, a comment or a live-view Send) whose attempt fails and whose keyed
   retry succeeds and draws is one press. Its mark names the answering attempt's request fields
   and `request_attempts`.
7. A named write answered by Dispatch's replay with no timing ID names `request_route`, the
   answering attempt's `request_ms`, `request_attempts` and `request_replayed: true`, and no
   `request_id`. The report counts the run in the step's whole-step or draw-estimate row and its
   `request_ms` in the **Browser request** row. It adds no server sample: the replay names no
   timing ID, so no log line can be joined to it. A replay whose answer carries a timing ID names
   it beside `request_replayed: true` and joins its log line like any other request.
8. A named write that finally fails, or whose page is hidden or left before its result draws,
   sends no mark. One whose request has not answered at the bound, with an attempt out or the next
   one not yet sent, sends its mark at the bound with `request_pending: true` and its route.

A measured mark names `request_attempts`, a positive whole number, from the second attempt on and
on every replay. A measured mark without it was answered on its first attempt, so earlier records
read as before. A mark at the bound names no attempt count, even for a replay.
A retry answered with neither a timing ID nor a replay names only `request_route` and
`request_attempts`. The report cannot join it, so it excludes it like any other unjoined request
claim. The report also excludes a malformed attempt count, a count on a mark at the bound, a
pending replay, a measured replay without its count, a replay without `request_ms` or with a
malformed timing ID, and a request claim on another press's route. It never reads such a mark as
one with no request.

The whole-step time ends at the first visible draw, even if a live update draws it before the
HTTP response arrives. A later response can confirm a draw measured before leaving the page.
For a live-view Send, that draw is the person's own row once it names its stored message and is
no longer held: a read that names the message while the write is still out does not end the step.
Browser request time is the answering attempt's own: from that attempt's start until the browser
finishes reading the response body.
The server row measures the handler. Its elapsed time must fit the browser request duration.
The reader uses the press-to-emission span to reconstruct the press time. Both browser intervals
must fit within that span. With up to five seconds of clock skew, the handler must start between
the press and draw and finish before the mark. The log read includes up to 20 seconds before
the start of the mark window to allow for that span and skew.
Named press marks without a valid press-to-emission span do not contribute timing.
Event Timing rows describe the browser interaction when those parts are available.
These intervals can overlap. Do not add them.

A first screen or named press that reaches the 15 s bound (`PRESS_LIMIT_MS`),
counted from the step's own start, with the page still shown, sends one mark
with the step's own action name and `over_bound_ms: 15000`.
That mark carries no `duration_ms`, `render_source` or `render_bound_ms`.
A named press's bound mark keeps `press_to_mark_ms`, `issue_key`
and the Event Timing fields of a measured one.
It carries no `press_view`: both senders send a bound mark only while the press's own view is shown.
Its request fields are those of a measured press, without `request_attempts`, when the request
answered before the bound; `request_route` with `request_pending: true` when it had not;
and none for an Inbox open that can name no request of its own and whose result waits on no
thread read still out (a document read is never named).
Only a thread read the open's result still needs can be pending: a read it waits on, such as one
already out before the press, can answer before the bound while the result has not yet drawn,
and a background refetch made after the result had its data is not that read, even while it is
still out at the bound.
A mark that names the bound beside a draw field, or names another bound, gives no timing.

The report counts each run over the bound as one event of its step, in the step's whole-step row.
It counts toward the minimum of 20 events and toward the day widening,
and it ranks above every measured run.
A p90 or maximum that falls on such a run reads `over 15 s`.
A median reads `over 15 s` when its middle run is over the bound,
and for an even count when both middle runs are.
When only the upper middle run of an even count is over the bound, the median is unknown but at
least the mean of the measured lower middle run and 15 s.
It reads `over 15 s` when that mean is at least 15 s: the lower middle run is at least 15 s,
or so close below it that the mean rounds to 15 s.
Otherwise it reads `at least <n> ms`, where n is that mean,
and the row's source counts the runs over the bound, as it does for a maximum over the bound.
So no figure reads lower than what people waited.
A p90 over the bound is above every target, so it needs a reviewed cause,
with that run's RUM action, and its request log line when it joined one, as the ranked sample.
A press over the bound whose request answered joins its request log line by the rules above,
with the 15 s standing in for the draw.
It adds its browser request sample and, only for an admitted request line, its server sample; a failed join excludes it.
A press over the bound answered by a replay with no timing ID needs no log line: it adds the
answering attempt's `request_ms` as its browser request sample, and no server sample.
A press whose request had not answered adds a browser request sample over the bound,
which names the request as taking the 15 s, and no server sample.
A requestless Inbox open over the bound adds no request sample.
A press over the bound still adds its Event Timing samples, which time the press itself.
In a RUM read, each whole-step row of a first screen or named press,
and each named press's **Browser request** row, ends its source with the number of runs over the bound.
A named press's whole-step source says its runs end at the visible result or at the 15 s bound,
and its **Browser request** source says a request still out at the bound reads as press to the bound.
A **Draw estimate** row holds no run over the bound, so its source names the visible result alone.
The named press coverage note counts runs over the bound beside the observed, estimated and
excluded marks; each mark is in exactly one of these four counts.
For each step and cohort, the note also counts three kinds of run among the marks not excluded:
runs that name a retry (`request_attempts` above 1), runs answered by a replay, and runs with no
server part. A run with no server part is a requestless Inbox open, a request still out at the
bound, a replay with no timing ID, or a press validated only by an otherwise valid request line set aside for an unmapped pod in the join margin.
One run can be in more than one of these three counts.

The distinct `dispatch.send` action times the press to the Send request, not the saved turn
becoming visible. It keeps the live route of the press even when the browser has moved.
The report counts marks with multiple HTTP attempts separately. It does not use them to time delivery,
because the answer does not say which attempt wrote the message. This is a delivery rule, not the
named press rule above: the same Send's `dispatch.agent-live.send` mark still counts a retry or a
replay under rules 6 and 7.
Send-to-turn totals use the same session-and-time estimate as the historical user-turn row.

The request log parts do not need a transcript match. They reconstruct each request's entry from its completion stamp and elapsed milliseconds.
A keyed replay returns the original message and contributes no delivery timing: nothing runs
again, and the delivery belongs to the original Send. This rule covers the delivery parts only.
The replayed press's own named mark still counts its whole step and browser request in the named
press rows, as rule 7 says. A replay with no timing ID adds no server sample; one that names
a valid timing ID joins its log line by the rules above, as any request does.

- Send request entry to accept request entry: the difference between the two reconstructed entries.

- Send request entry to stream store: uses the accept's `envoy_stored_at` stamp.

- Stream store to estimated plugin receipt: subtract `plugin_receipt_to_accept_ms` from accept request entry, then subtract the store time.
  This estimate can include accept transport and unknown clock skew. It does not isolate relay or network time.

- Plugin receipt to client accept: `plugin_receipt_to_accept_ms`, measured on the plugin's monotonic clock.

- Stream store to listener Send completion: uses the listener log's timestamp after the stream acknowledges storage.
  The listener can log completion after plugin receipt. Do not add this interval to the other parts.

The report counts missing and malformed accept timings, inconsistent order, and missing, unmatched or ambiguous listener evidence separately.
An unavailable part gives no reading. These parts do not change the journal or transcript series or the whole-step rule.
Current reports require all five delivery parts and every named press's server parts for
both cohorts, even when the count is zero.
Current reports use `Timing report format: 5.` in the same Markdown table.

Display uses the live frame's `publishedAt` stamp from the session and `relayedAt` stamp from Dispatch.
Both are epoch milliseconds. Subtract `publishedAt` from `relayedAt`.
Add half the socket's `round_trip_ms` and the time from arrival to draw.
Without a round trip, the sample holds its original arrival and draw times until that socket's first measurement.
A drawn sample gives `missing_rtt` if the socket ends, the page is hidden or left, or its live view is released before then.
Replay, unsubscribe and the pending-sample bound also release held samples.
A later heartbeat gives no second mark.
For a frame estimate, the report labels the last interval **Arrival to draw estimate**.
The skew between the session and Dispatch clocks is unknown. Missing publish stamps give no time.

Dispatch exposes two histograms at `/metrics`.
`envoy_dispatch_delivery_accept_seconds` measures from delivery creation to committed acceptance.
`envoy_dispatch_agent_frame_relay_seconds` measures from live frame publication to relay over the socket.
Neither histogram has labels.

If a p90 exceeds its target, inspect the ranked sample named in the refusal. Supply `--causes`
with a JSON file of reviewed causes. Each entry has `row`, `sample`, `cause` and `evidence`.
Copy `row` and `sample` from the refusal. Give the specific cause the evidence supports and an
HTTPS link that a reader can open. Include no credentials, raw message text or raw query
arguments. A total database time or an unexplained remainder does not prove a CPU cause.

### Check browser timings before rollout

Set all four RUM settings with a supported site.
Set `DISPATCH_TEST_RUM_INTAKE_ORIGIN` to a loopback HTTP capture origin.
Start `scripts/e2e/envoy-session-delivery.sh --serve`.
Use `X-Dispatch-User: live-delivery` to sign in to the loopback fixture.
Use a fresh Chromium navigation for the Inbox, an issue page, and the agent live view.
Use the browser context's init script to observe buffered Element Timing entries before the app starts.
For each page, compare the first-screen action's `duration_ms` with the main content's `renderTime` from that navigation.
Require `render_source: element`. `frame_bound` identifies a frame estimate, not a native paint.

Create separate asks for the signed-in user, then answer one in the issue's Conversation tab.
Require one `dispatch.issue.answer` for the returned completion record.
Match the action's `request_id` to the response's `Dispatch-Timing-Id` and the access log line.

Hold the outgoing answer POST before it reaches Dispatch.
Click **Answer** for an unanchored issue-level ask in **Needs you** in `[data-testid=desktop-margin-shell]` on the spec tab.
Check that the row leaves before you forward the request.
Check the `Issue answer` RUM action and confirm that no `dispatch.issue.answer` appears.
Click **Answer** for an anchored margin ask and for an ask in the margin on the Conversation tab.
Check for the same action and no named mark in both cases.
The request log records `POST /api/v1/asks/{id}/answer` for both surfaces.

### Save and validate a report

Dispatch requires the exact Markdown that its document store renders. `dispatch artifact --dry-run`
checks the spelling. On a difference it shows a bounded excerpt, not the full replacement.

To save the full result, use the read-only round trip on a local Dispatch of the same version.
Do not use `dispatch api --method POST` against production for this step.
Start `scripts/e2e/envoy-session-delivery.sh --serve` and set `LOCAL_DISPATCH_PORT` to the port
in its printed Dispatch URL. The fixture trusts `X-Dispatch-User: live-delivery` on loopback.
Set `RENDERED_RECORD` to a different local file from `RECORD`.
The `jq -j` option extracts the full `markdown` string without appending a newline.

```bash
(
  set -o pipefail
  jq -n --rawfile markdown "$RECORD" '{markdown: $markdown, new_document: true}' |
    curl --noproxy '*' --fail --silent --show-error \
      -H 'X-Dispatch-User: live-delivery' -H 'Content-Type: application/json' --data-binary @- \
      "http://127.0.0.1:${LOCAL_DISPATCH_PORT}/api/v1/markdown/round-trip" |
    jq -ej '.markdown | strings' >"$RENDERED_RECORD"
)
```

Run the fixtures and the same record validator that the reader uses:

```bash
bun test packages/dispatch/e2e/__tests__/expert-path-timing-
bun packages/dispatch/scripts/expert-path/expert-path-timing.ts --check-record "$RENDERED_RECORD"
dispatch doc-read --issue "$RECORD_ISSUE" --artifact "$RECORD_SLUG" |
  bun packages/dispatch/scripts/expert-path/expert-path-timing.ts --check-record -
```

`--check-record` validates timing report format 5 for both historical and post-roll reports, and each format a published record holds.
Format 4 records hold no per-build rows.
Format 3 has one answer row and one comment row for both issues, `Issue answer ask` and `Issue post comment`.
A record with no format line is the first record: it has no press server parts and no delivery split, and times `Inbox Filter`, `Issue A Details`, `Issue B Details` and `Agent live Help`.
Each record must hold every row its own format requires.
In format 5, when the prelude lists two or more `- Server build <commit>, browser asset <asset>` deployments, every row must have per-build rows labelled exactly by those builds and assets plus the unattributed share, in that row's window, with counts and runs over the bound that add up to that row's; a record with its per-build rows removed fails.
The checker matches these shares by step, part and cohort, not by physical row order.
The per-build rows need no reviewed cause: a cause is owed only where their whole row's p90 is over its target.
It reads an `over 15 s` figure, an `at least <n> ms` median and the count of runs over the bound,
and a row without that count counts none, so a record written before the bound marks still validates.
It refuses a figure whose kind disagrees with that count, with the runs over the bound ranked on top:
the median reads `over 15 s` when its lower middle run is over the bound;
when only its upper middle run is, it reads `over 15 s` or `at least <n> ms`,
with n from 7500 to below 15000, since the count does not give the measured lower middle run's time;
if neither middle run is over the bound, the median is a number;
the p90 and the maximum read `over 15 s` exactly when the run at their rank is over the bound.
It also refuses a count that is not a whole number at the end of the source,
and a count on a row that cannot hold runs over the bound.
With a local file or stdin, it checks the table without reading any timing source or
requiring a token. The `dispatch doc-read` example authenticates only to fetch the record.

To reproduce two source links, use the Logging query and event ID from the report. The first
command uses the exact Logging filter from the ranked request's link and projects only IDs.
For the second command, set `EVENT_ID` to the decimal ID from the event link.

```bash
gcloud logging read "$RANKED_REQUEST_FILTER" --project="$LOGGING_PROJECT" \
  --location="$LOGGING_LOCATION" --bucket="$LOGGING_BUCKET" --view="$LOGGING_VIEW" \
  --limit=20 --format='value(insertId)'
(
  set -o pipefail
  printf 'Authorization: Bearer %s\n' "$(cat "$DISPATCH_TOKEN_FILE")" |
    curl --fail --silent --show-error -H @- \
      "$DISPATCH_URL/api/v2/events?sort=id&limit=1&after=$((EVENT_ID - 1))" |
    jq -e --argjson id "$EVENT_ID" \
      '.items[] | select(.id == $id) | {id, type, created_at}'
)
```

Publish only after the reader, round trip and validator succeed. Use a new artifact name
for each reading and leave the first record unchanged. Give the dry run and the upload
the same file you validated:

```bash
dispatch artifact --issue "$RECORD_ISSUE" --name "$NEW_REPORT_NAME" --content-file "$RENDERED_RECORD" --dry-run &&
  dispatch artifact --issue "$RECORD_ISSUE" --name "$NEW_REPORT_NAME" --content-file "$RENDERED_RECORD"
```
