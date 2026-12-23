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

Expanded earlier replies in the Inbox show their text before they need to read reference previews.
As replies come into view, their reference reads share requests; resolving a link does not replace unchanged tables.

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

In the agent live view, a scrolled-back reader's line stays in place while rows above it arrive or change.
Such rows include the ones a session writes above a waiting Send.
The view turns off the browser's scroll anchoring and moves the scroll itself.
It moves the scroll no later than the microtask after a row or text update, before any later task or paint.
It answers a size change with no DOM change, such as a picture that loads, in the `ResizeObserver` callback.
It never undoes a scroll of the reader's own.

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
The session name may be truncated with an ellipsis; the complete hint remains the input's accessible name and title.
The ordinary hint names only the delivery mode and recipient; the box carries no writing instructions and has no help control.
The keyboard shortcuts that `?` opens list the box's keys under **Writing**; the [Keyboard](../../docs/site/src/content/docs/dispatch/keyboard.md) and [Agents](../../docs/site/src/content/docs/dispatch/agents.md) help pages explain them.
A nonempty draft still grows to fit multiple lines.
A redraw of the box while a keystroke is still being stored, such as a width change, keeps the reader's text and caret where they put them, also inside an open composition.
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
Only the block's `code` element is replaced by a coloured copy.
The `pre`, which scrolls and holds the block's Tab stop, stays the same element, so a key's scroll that is still animating when the colours arrive goes on.
Read-only code tokens inside search hits inherit the search mark's foreground colour.
Document search ranges follow DOM text changes, including later tokenization, without changing the shared document.

## GitHub line snippets

A link to lines of a file on GitHub (`https://github.com/OWNER/REPO/blob/REF/PATH#La-Lb`, or one line `#La`) that is all its paragraph holds, alone or under bold, italic or strikethrough, draws those lines under a header, as GitHub draws such a link.
The header names the repository, the path, the lines and the commit, and it is the link, which still opens GitHub.
The lines are a code block of the file's language, coloured by the highlighter above.
A link inside a sentence stays a link, and so does every link in a compact preview, which draws one run of inline text and no paragraph.
A comment, an ask, a message, an agent turn and every other block body draw the snippet in place of the paragraph; the document editor, a past version's included, draws it under the paragraph, which stays the editable link, and hides it while the paragraph is hidden, as a folded outline hides it.
A paragraph at any depth draws one, in a quote or a list item, loose or tight, a task item's and one before a nested list among them; in a tight item, whose paragraph a body draws unwrapped into the item, the snippet takes the place of the link and its emphasis, and the item, its box and its list stay as they were.

The lines come from `GET /api/v1/repositories/{owner}/{repo}/snippet` (`web/src/features/refs/github-snippets.ts`).
The server checks the project filter and GitHub authority before it returns source.
Private source also needs a verified browser principal, a linked GitHub account and a current reader proof.
The route resolves branches, including names that contain `/`, and returns the resolved commit.
Unavailable source stays a plain link without a page error.

The client reads the repository id and remaining authority from the response headers.
It measures that interval from request start, not response arrival.
A late answer or missing or invalid metadata draws no source and supplies no reusable authority.
The cache partitions source by the signed-in person, `principal_key`, GitHub user id and connection generation.
The person is part of the key because the projects a person sees decide which repositories answer.
A failed account read partitions as unlinked, so public source still draws.
Commit answers expire with their authority.
Branch answers and null answers also expire after one minute.
Null answers can then recover from a temporary failure or a changed permission.

A reader or connection change withdraws retained and in-flight source.
Repository invalidation events withdraw matching source.
An event with no repository ids, or an incomplete event replay, withdraws all source.
Rendered bodies restore their original links.
Proof widgets clear their owned contents without changing document nodes or editable DOM.
Withdrawal does not send another snippet request.
A later mount or paint can request source again.
Tabs share account-change hints through `BroadcastChannel` and confirm the account state through Dispatch.

### GitHub account in Settings

Settings shows the linked login and Connect GitHub, Reconnect GitHub or Disconnect GitHub as the account state requires.
Connect and Reconnect submit an ordinary form to `/auth/github/start` at the page's current origin.
A browser without `principal_key` receives the verified sign-in link, `/auth/start?next=%2Fsettings`.
Disconnect uses the keyed `DELETE /api/v2/me/github-account` path.
It ends only that principal's connection, proofs and link flows in progress, and the server revokes that connection's access token alone at GitHub.
It does not replace Dispatch sign-in.
GitHub sends the browser back to the one registered callback, which relays the code in the address's fragment to `/auth/github/complete` at the origin where Connect was pressed.
That relay page removes the fragment from the address and posts the code to the same origin, which proves the flow cookie, the PKCE verifier and the same verified person before it exchanges the code; a completed link returns the browser to Settings.
The server refreshes an expired token pair on demand, one replica at a time, and a refresh GitHub refuses or whose answer is lost shows Reconnect GitHub.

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

From the repository root, `bazel test //packages/dispatch:bun_test` runs the web unit tests
in two targets. Run `//packages/dispatch:bun_test_web_inbox` for `Inbox.test.tsx` alone or
`//packages/dispatch:bun_test_web_main` for the rest. Run the sign-out test separately with
`//packages/dispatch:bun_test_web_sign_out`.

`bun run typecheck` cleans the outputs of the package's four TypeScript programs with
`tsc -b --clean`, then builds them with `tsc -b` over `tsconfig.json`: the app
(`web/tsconfig.app.json`), its unit tests (`web/tsconfig.test.json`), the scripts and build
checks (`web/tsconfig.scripts.json`) and the browser tests (`e2e/tsconfig.json`). Each writes
declarations only, under the ignored `.tsbuild/`, and an import of another program's source file
that no reference allows fails. The clean comes first so that every run checks every file:
`tsc -b`'s up-to-date test reads no file a program reaches through a workspace package or
`paths`, so a build over the outputs of an earlier run would pass a change there unchecked.

CI checks the same four programs as four Bazel targets that run at once, one for each program
(`//packages/dispatch:typecheck_app`, `:typecheck_scripts`, `:typecheck_test` and
`:typecheck_e2e`, each `bun x --bun tsc -p <program> --noEmit` on the pinned Bun). A program that
references others reads their declarations, which `bun run typecheck:declarations` writes under
`.tsbuild/` without checking them (`tsc -b --noCheck` over `web/tsconfig.test.json`, which
references the app and the scripts). To check one program by hand, run
`bun run typecheck:declarations`, then `bun x --bun tsc -p e2e/tsconfig.json --noEmit` (or the
program you changed).

The browser suite's guides are `e2e/README.md` (the end-to-end suite, its projects and its Playwright configuration), `e2e/acceptance/README.md` (the acceptance drivers), `e2e/stub/README.md` (the stubbed layer), `e2e/preview/README.md` (a preview with copied production issues, on the tailnet), and the repository's `docs/testing/a-dispatch-browser-row.md` and `docs/testing/what-a-spec-costs-the-browser-lane.md`.

A person runs these tools by hand:

- `bun run lint` runs Biome over `web/src` and `e2e` (`bunx biome check web/src e2e`).
- To time search on a deployment, run `bun scripts/search-speed.ts --base <origin>` from this package.
  Set `DISPATCH_SEARCH_QUERIES` to a local JSON file with 20 queries per class: `keys`, `rare`, `common`, `prefix`, and `multiword`.
  Set `DISPATCH_EXPECTED_COMMIT` to the build to measure and use `DISPATCH_TOKEN_FILE` or the session's Dispatch token.
  The command checks `/healthz` before it sends queries and reports separate keyword and whole-search timings.

## Test census

`bun run census:tests`, from this package, runs each rule of the test census
(`e2e/tools/census/census.ts`, one module for each rule under `e2e/tools/census/rules/`) over the
working tree. Each rule prints what it read and the items it found. A read that found no file
prints UNKNOWN and fails, rather than a clean count: a rule's population with no file, a rule's
own reading with no line, and the same two over the base's tree where a first baseline is held to
it. Each rule prints its listing and items before the census reads the base, so a run that
cannot reach the base (no network, or a commit origin does not hold) still shows every spec's
choice, then fails naming `--base <rev>` and `CENSUS_BASE`.

The one rule today is `spec-choices`: it prints every browser spec file with the `@stack` choice
its opening JSDoc declares, and, for a real-stack choice, the server behaviour that choice names
(`e2e/stub/stack-declaration.ts` is the one reader of that tag, and `e2e/stub/README.md` says what
a declaration holds). A spec file with no declaration, a `@stack real` or `@stack stub` with no
text, two tags, a choice that is neither, or a choice the file's name refuses, is an item, and the
command names the file and what to write. So is a code file whose name holds `.e2e.` and does
not end `.e2e.ts`: `e2e/playwright.config.ts` runs only that ending (`testMatch: /\.e2e\.ts$/`),
so such a file would be a spec nobody runs.

A rule's baseline is `e2e/census-baselines/<rule id>.txt`, one line for each item it still allows,
as the item's file and its content separated by one tab. An empty file allows no item, and a blank
line or a second tab is refused by its line number. `spec-choices` starts empty, and a baseline
only shrinks: the command fails on an item the tree's baseline does not hold, and on a line that
baseline, or the head's where `--head` or a `pull_request` run names a commit, holds more often
than the same file at the base. The base is `--base <rev>`, `CENSUS_BASE`, or the merge base of
the head with `main`. Where the base holds no baseline of a rule, each line is held to the rule's
items over the base's tree instead, so a line for an item the base already held lands, and a line
for an item this change added, or a line that allows nothing, does not.

`bun run census:tests --update` drops the lines the tree no longer holds and adds none. It makes
no comparison with a base, so it needs no network, and it fails naming each item the pruned
baseline does not hold; the run without `--update` is what holds a baseline to its base. It writes
nothing for a rule that read no file. Never add a line by hand.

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
starts or reuses the `dispatch-pg` container, or refuses one whose image, shared memory size or
server settings are incompatible ([Local Postgres](../../docs/site/src/content/docs/dispatch/server/local-postgres.md)).
The command then creates database `dispatch_local` in it once.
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

## Acceptance run against an image built from this tree

The `dispatch.acceptance.compose.yml` Compose file builds the `dispatchd-test` stage of
`packages/envoy/docker/Dockerfile` from this tree and runs it for Playwright with its own Postgres
volume and database. It builds the server with `-tags testhooks` and the web app with
`DISPATCH_TEST_HOOKS=1`, so browser rows can read the page's query activity. The release image sets
neither. It signs `alice` and `bob` in through the dev sign-in route, as the local harness does. It
also uses an acceptance-only agent token, disabled NATS, and a private loopback fake Envoy with no
token. `FAKE_ENVOY_PORT` and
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
docker rmi "legion-dispatchd-test:${acceptance_image_tag}"
```

`e2e/reset.ts` empties its database before each scenario. Always set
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
A route marked `fillsWidth` is read at 2560 and 3840 px too, and each of its readings also fails
on a column that stops short of its room (`capped-column`): the page's own region narrower than
the room beside navigation and open panels, or a block inside it narrower than the box that lays
it out. A reading of such a route that compared no column fails too.
At 360, 900 and 1280 px `e2e/layout-check.ts` loads the page fresh, and so at every wider width
unless the route is marked `reuseWide`: it resizes such a page from 1280 px instead, where the
reading there was 1280 px wide. After a resize it waits for the page to draw the new width and what
its size observers and resize listeners draw for it in the next frame (`resizeDrawn`). Either way
it then waits for `waitForRouteSettled` and for the pinned faces. Then it runs `measureLayout`
(`e2e/layout-measure.ts`) in the page: a page that
scrolls sideways, a box that does for anything but a code block, one picture wider than the box, a
data table, a board's lanes or an issue map's own box, something cut off at a side with no
ellipsis (a code block's text, a picture and a fixed
layer's own text among them), a closed `data-layout-group` showing more entries than its cap, a
group that declares a cap other than a whole number from 1 to 10 or marks more than one "+N"
control, and a group the route must mark (`requiredGroups`) of which no shown entry is marked.
Each direct child of a `data-layout-group` element is one entry, except the one "+N" control,
which is marked `data-layout-more`; so each child must be one chip, since a child that draws
several chips still counts as one and its group can show more chips than its cap and pass. The
rows are
`e2e/layout-rule.stub.e2e.ts`, in the stubbed layer in every merge group: their HTTP answers are
recorded as every stubbed row's are, and the document and live sockets beside the HAR
(`e2e/layout-sockets.ts`); `bun run e2e:stub:record -- layout-rule.stub` records them again after
a change to the stress layer. Before the next width, the row moves the pointer to the viewport
origin so a resize does not open a link preview at the previous click's position.
The rows draw the app's font stacks in faces committed under `e2e/fonts/` (each directory holds
its licence), the faces CI resolves for them: the root's
`Inter` in DejaVu Sans, Tailwind's `--font-mono` and `--font-sans` (opened with them for the rows)
in Liberation Mono and Liberation Sans, and the editor's `SF Mono` and the diagrams'
`JetBrains Mono` in DejaVu Sans Mono. Each document a row loads makes those faces as `FontFace`s
from the files' bytes, so it requests no font file, and the row routes none: a routed page has
Chromium send every request through Playwright and keep none in its cache. A reading fails if a
face is missing from its document or its bytes did not load, or if the sheet that opens the stacks
with them never reached the page. The rows run
in `en-US` and UTC, so a run on any machine measures the text CI measures.
`e2e/layout-measure.stub.e2e.ts` draws each defect and each allowed
case, and holds the instrument to reporting the one and not the other;
`e2e/layout-measure-column.stub.e2e.ts` does the same for `capped-column`.
The Delivery setup form and the machine login page's lookup error and looked-up login, states the
layout recordings do not draw, are held to the column rule, and to no column running past the
room, in their own real-stack rows (`e2e/delivery.e2e.ts`, `e2e/machine-login.e2e.ts`) through
`expectColumnFills`.
`e2e/__tests__/resize-drawn.test.ts` holds `resizeDrawn` to returning only after a stand-in page's
size observer has seen the new width and the frame it queued has drawn.
Every row of `e2e/layout-rule.stub.e2e.ts` holds where a state is read: `checkLayout` counts the
documents the page's main frame commits before each width's plain reading and before each state's
act, and again after the act of a state that loads none, and the row ends at the first count its
place does not make. A width's plain reading follows a fresh load, one document or more (the app
may reload its own document, and a load retried after a network change commits Chromium's error
page first), and none at a width a `reuseWide` route reads by resizing; a route's first state
follows none, and so does a state that continues the state just before it in its route's list
(`after` in `e2e/layout-routes.ts`), read on the page that state's reading left; every other state
follows a fresh load.
`e2e/issue-header-layout.stub.e2e.ts` holds today's issue header below its title to a height at
360 and 1280 px, and each issue tab whole inside its list and the viewport.
`e2e/inbox-approval-layout.stub.e2e.ts` reads every frame of an approval the Inbox opens, at 360
and 1440 px, from its loading skeleton to its document's text, and fails on a frame whose content
is shorter than one before it: a reader's place in it never moves (point 6). It then resizes the
window and the reading column, fails where either step changed no height of the box, and fails on
any `error` event the window takes, as a `ResizeObserver` that resizes what it watches can raise.
A row fails on every breach a reading finds, each named by the locator the row prints (for a page
that scrolls sideways, that of the deepest element past the viewport), on a group the route must
mark and the page does not, on a page whose own region drew fewer than 100 elements (or the
route's own `minElements`), and on a reading or a state's act after another count of document
loads than its place makes. Nothing lets a breach through: a page that breaks the rule is fixed in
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
The other timing marks are `dispatch.send`, `dispatch.display`, `dispatch.display-missing` and `dispatch.model-aid`.
`dispatch.model-aid` is one action for each press of Rewrite or Define: `shown` with the milliseconds from the press to the render of its words and of the whole answer, `failed` when its failure rendered, or `abandoned` when the person left it first; `e2e/acceptance/model-aid-timing.sh` reads it.
The browser and the report share timing types in `web/src/lib/timing-contract.ts`.
This module imports no browser or live socket implementation.

`dispatch.first-load` records each first load of a tab of today's issue page and of the project Board (`web/src/lib/first-load.ts`), whether RUM tracks or not: the page writes it as a `performance` mark and sends it to RUM where RUM tracks.
Today's page starts each tab's record, and the Board its own; the new outline page draws no tab panel and sends none.
A load starts at the navigation for the page's first load, at the trusted press or history move that moved the view for a later one, and else at the moment the address changed; the page keeps its presses whether or not RUM is configured.
Its reads end as R1 ends them, once none has been in flight for 1,500 ms, or at 15 s: `total_bytes` and `reads` are taken there, and `project_list_reads` counts its reads of a whole project's issue list.
`total_bytes` sums the decoded body of every answer the client, the deployment check and the page's elements (an image artifact's `<img>`) received, and every `/ws/live` frame, a repeated path each time; `refetch_bytes` is the part that answered a path already answered, and is never subtracted.
Its first screen is the later of the header's Element Timing paint (`issue-page-content`) and the first paint inside the active tab panel of an element marked `issue-panel-content`, `issue-panel-empty`, `issue-page-content` or `issue-page-row`; on the Board, the first paint of a column's first card, an empty column or a rail (`board-card`, `board-empty`); on a page that draws an error in place of the issue, that error (`issue-page-error`).
The record waits for it until 15 s; a load with no first screen by then records `first_screen_missing`.
Where the browser has no Element Timing, or the page was hidden during the load, no first screen can be read: the record ends with its reads and says `first_screen_readable: false`.
A load the reader leaves, by another view or by leaving the page, is sent as `ended: "left"`. The page's largest contentful paint is recorded apart as `lcp_ms`.
`e2e/acceptance/page-reads-rum.sh` reads these records from RUM and judges them per view and per named issue, each aggregate grouped by one field every record it reads carries; a view with no record, or with fewer than `MIN_VIEWS`, is `UNKNOWN` and exits 3.
`e2e/acceptance/page-reads-replay.sh` sends each view's listed reads to a running Dispatch, production included, with GET only and only under `/api/` or `/auth/`, and prints the bytes of each; INFRA-5939's lab rows write the lists.

The report puts frame estimates in **Draw estimate** rows, separate from native paints.
The browser still sends `render_source: frame_bound` for an estimate.
For named presses, **Draw estimate width** reports `render_bound_ms`, the time between the two animation callbacks.
That interval does not bound the paint time or measure the estimate's error.
The error is unknown without a native paint time for the same draw.

An Inbox open's frame estimate also carries `missed_paint`, the page's record of why no native paint ended the open, in two cases.
Where the page measured `element_timing: "supported"`, its native wait ran and ended at the estimate, as it does where the wait's decision step failed, where the open stopped being current during the wait (another row pressed, the tab hidden, a navigation), where the page gave its read up, and where the page stopped its watch with the result drawn.
Where the result was drawing again when the open stopped being current, the record names the hold still holding, and its lower bound is the moment the watch ended the open, under that hold, as for any hold still holding at the mark: leaving while the result draws never bounds the open below staying.
An open that ended because it was no longer current carries `left`, the reader having left it: `holding: true` where a hold still held then, so its lower bound is the moment it was left, and `holding: false` where the result was complete but for its native paint.
An open the page ended while it was still current, its read given up among them, carries no `left`; the page makes no judgement of the 200 ms target there.
An estimate the page would take at the 15 s bound or after it ends the open over its bound instead.
Where support is `unknown`, no native wait ran, and the record still names the open's lower bound.
It names the commit that armed the result watch (`commit_ms`), the completion check the watch's last pass stopped at (`incomplete`: `pending_markdown`, `picture_loading`, `body_without_target`, `no_body`, `later_shown`, `names_pending`, `target_unpainted` or `nothing_in_view`, a pass that got past every hold with no element demanded in view) and that pass's time (`checked_ms`), and the visible timed targets the pass found (`targets`), with the identifiers of those that had no accepted paint (`unpainted`).
`moved_unpainted` names those of them that Chromium painted out of view and the page's own layout then moved into view in a frame that painted no entry of the open, so no paint of that frame can time it.
A picture that has not finished loading and whose box lies in view stops the pass at `picture_loading`, as pending Markdown does, whatever its size: Chromium makes no entry for an image until it has loaded, and a picture nothing sizes lays out 0 × 0 until then, so no frame estimate is taken while one loads; a loading picture whose box lies outside the view holds nothing.
Markdown still formatting holds the same way, at `pending_markdown`, where its box is placed in view: a body, or a part of one such as an option's label, that waits for its engine stands empty at no size until it is drawn, and no frame estimate is taken meanwhile.
`names_pending` is a result with a session's byline in view whose session the agent registry has not yet settled (`data-inbox-open-naming`): its bodies' paints are kept, none of them completes the open until that session settles, and no frame estimate is taken while the byline holds (an estimate taken before it began to hold stands).
A byline out of view, or in a folded reply, holds nothing.
Where settling changes what a byline in view draws, its name or its state mark, the byline draws its name as a new element, whose paint the open's end counts; no body is drawn again.
An answer always turns the state mark from the dashed unknown to a known state, so a session the registry answers for always repaints its byline in view; a failed read leaves both as drawn until a later read answers.
`entries` lists each element entry the page's observer received from the press: its identifier after the open's own prefix (`id`), its `renderTime` from the press (`render_ms`), the first check of the result watch it failed or `accepted` (`check`), and `before_watch` where it arrived before the watch armed. `checks` counts every entry by its check.
`changes` lists the open's timed targets the watch saw put in or taken out of the page, or gain or lose their identifier, and `layout_changes` counts the page changes the watch counted.
`lower_bound` names the time from the press to the release of the last hold that kept the result from being complete (`ms`), that hold (`hold`, one of the completion checks above; a pass that stops at a missing body while a stand-in or an unsettled byline is in view holds at that stand-in's `later_shown` or that byline's `names_pending`), and whether it kept that part of the view from being shown (`kept_view: true`) or only delayed the mark (`kept_view: false`).
`reader_scroll` names the time (`at_ms`) of the reader's latest scroll of a scroller around an element in view that Chromium had painted out of view, made after that paint and before completion: a scroll that follows their wheel, touch, scroll key or scrollbar, or any scroll of the reading column the page did not write, such as find-in-page, a link to a block, an assistive tool or another script.
The page's own scrolls of the column, the browser's clamp of a column whose content got shorter and its scroll anchoring are the page's, never the reader's.
The page tells anchoring apart by what the column shows: anchoring moves the column by as far as what it showed moved down its content, so that stands where it stood in the view.
`ambiguous_scroll` names, in place of `reader_scroll`, the latest such scroll of the column that the page did not write and could not tell from anchoring (`at_ms`), and the limit it hit (`limit`): `mixed_frame`, where what the column showed moved down its content by another distance than the column scrolled; `text_anchor`, where the deepest box it showed that is still in the page changed height with its top still, so the browser may have anchored to text inside it or to a box put in it in place of one that left; `first_scroll`, where the page held nothing the column showed before the scroll and no reader's input came before it.
`reader_resize` names the time of the reader's latest resize of the window (`at_ms`) made after Chromium painted an element in view out of view and before completion.
Chromium makes no later entry for such an element, so an act after that paint is why the open has no measured time, and an act before it cannot have brought the element into view.
Where no act of a kind came after that paint, its field names the latest one before it instead, marked `before_paint: true`: that act explains nothing, and a field without `before_paint` names an act after the paint.
Times are ms from the press. Each list keeps at most 20 items, and its `_more` field counts the rest.
A native mark, a bound mark and an estimate whose support is `unsupported` carry none.
`web/src/lib/timing-contract.ts` (`InboxOpenMissedPaint`) names each check.

Chromium makes no new entry for an element it painted out of view that the page's own layout then moves into view, so the end rule credits such an element with the frame that moved it: the presentation of an entry of the open painted in that frame, placed by the element's first entering-view record after that paint and the animation frame that held it, and never for a move a reader's scroll or resize could have made.
A native mark whose end took such a credit carries `moved_into_view`: for each credited element, its identifier (`id`), when it entered the view (`entered_ms`), and the entry painted in that frame whose presentation the open took (`paint_id`, `render_ms`), at most 20 items, with `moved_into_view_more` counting the rest (`InboxOpenMovedIntoView`).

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
   `request_route` and `request_ms`. A decision question, whose facts come in its row, times its
   block's readiness read (`GET /api/v2/artifacts/{id}/blocks/{block_id}/readiness`): its mark
   names that read where its early form is drawn from the answer, and at the bound names it as
   case 3 names a read, with `request_pending: true` while it is still out.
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
   reads include one already out before the press and a refetch of a cached list. A read of the
   thread that a document's view sent in the page's read of several records
   (`GET /api/v1/reference-reads`), with no answer yet, never serves the open: the press takes it
   back and sends the open's own read, timed. A measured open whose own read's first attempt
   answered with no timing ID also names no request field. It never names another read's timing ID.
5. An open that has not sent its mark stops without one when its query finally fails. This
   applies to a cached-list refetch, whether the thread's root is missing or the result already
   has its data. An open whose page is hidden or left before its result draws and before its
   bound sends no mark. An open whose watch already took its frame estimate ends at that estimate
   instead, with its `missed_paint`.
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
Current reports use `Timing report format: 6.` and include `Server GET /api/v1/comments/{id}`
for Inbox opens. The checker still accepts formats 3–5 without that row. The Inbox open's R1
production record uses `Timing report format: 7.`, which also times
`Server GET /api/v1/issues/{key}/messages/{id}` and
`Server GET /api/v2/artifacts/{id}/blocks/{block_id}/readiness`.

Display uses the live frame's `publishedAt` stamp from the session and `relayedAt` stamp from Dispatch.
Both are epoch milliseconds. Subtract `publishedAt` from `relayedAt`.
Add half the socket's `round_trip_ms` and the time from arrival to draw.
Without a round trip, the sample holds its original arrival and draw times until that socket's first measurement.
A drawn sample gives `missing_rtt` if the socket ends, the page is hidden or left, or its live view is released before then.
Replay, unsubscribe and the pending-sample bound also release held samples.
A later heartbeat gives no second mark.
For a frame estimate, the report labels the last interval **Arrival to draw estimate**.
The skew between the session and Dispatch clocks is unknown. Missing publish stamps give no time.

These histograms at `/metrics` measure request and delivery time.
`envoy_dispatch_delivery_accept_seconds` measures from delivery creation to committed acceptance.
`envoy_dispatch_agent_frame_relay_seconds` measures from live frame publication to relay over the socket.
Neither of these two has labels.
`envoy_dispatch_http_request_duration_seconds` measures the server's time for each request it writes a request line for: to the end of a reply's last write, or to the first byte of a websocket upgrade, an event stream or an attachment.
The probes, `/metrics` and the web app's pages and files write no request line, so they are not timed.
It is labelled `method`, `route` and status class `code`, in 26 buckets from 0.005 to 60 seconds that include 0.3, 0.5, 1, 2 and 2.5 seconds.

If a p90 exceeds its target, inspect the ranked sample named in the refusal. Supply `--causes`
with a JSON file of reviewed causes. Each entry has `row`, `sample`, `cause` and `evidence`.
Copy `row` and `sample` from the refusal. Give the specific cause the evidence supports and an
HTTPS link that a reader can open. Include no credentials, raw message text or raw query
arguments. A total database time or an unexplained remainder does not prove a CPU cause.

### Judge repaired Inbox opens

`--inbox-repair FILE` opts into the Inbox-open production measure.
Without it, the reader keeps the existing deployment-asset selection, join rules and day anchor.
This mode reads RUM and request logs alone.
Omit `--dispatch-url` and `--tq`; the reader refuses them and ignores an inherited `DISPATCH_URL`.
It starts no browser, reads no private bodies, sends nothing to RUM intake and writes nothing to production.
Its Datadog POST is the read-only events-search API.
Keep source-query and verdict evidence in the full Markdown record.

```bash
bun packages/dispatch/scripts/expert-path/expert-path-timing.ts \
  --rum --inbox-repair ./inbox-repair.json --merge "$REPAIR_SHA" \
  --deployments ./deployments.json --to "$LAST_COMPLETED_UTC_MIDNIGHT" \
  --rum-site "$DISPATCH_RUM_SITE" --rum-application "$DISPATCH_RUM_APPLICATION_ID" \
  --rum-environment "$DISPATCH_RUM_ENV" \
  --login "$EXPERT_LOGIN" --issue-a "$ISSUE_A" --issue-b "$ISSUE_B" \
  --log-file ./dispatch-requests.jsonl
```

The repair manifest fixes the repair commit and the first instant it served throughout.
`since` is read from the serving metadata linked by `proof`, not from a later unrelated deployment.
The window starts at the next UTC midnight, or at `since` when it is midnight.
The deployment file must cover that fixed window without a gap.
The reader checks the serving builds' repair ancestry separately from client provenance.
The window grows one completed day at a time until both cohorts hold 20 judged events, at most seven days.
An unrelated roll cannot reset this anchor.
Only a deployed repair of this press, linked to a cause in the preceding failed or unknown record, can start a new window.
Keep all preceding windows and their original verdicts in `previous` and retain their original records.

```json
{
  "commit": "<40-digit repair commit>",
  "since": "2026-01-01T15:00:00Z",
  "proof": "https://release.example.test/repair-serving-metadata",
  "cause": {
    "record": "https://records.example.test/preceding-failed-or-unknown-record",
    "cause": "The selected content had no native paint observation",
    "evidence": "https://profiles.example.test/repair-cause"
  },
  "assets": [
    {
      "browser": "/assets/index-Example.js",
      "commit": "<40-digit client build commit>",
      "buildRecord": "./independent-build-record.json",
      "buildRecordSha256": "<64-digit SHA-256 of that record's bytes>",
      "buildEvidence": "https://ci.example.test/immutable-build-artifact"
    }
  ],
  "previous": [],
  "bounds": [],
  "external": []
}
```

An independent build artifact has this shape:
`{"commit":"<40-digit client build commit>","assets":[{"path":"/assets/index-Example.js","sha256":"<64-digit asset SHA-256>"}]}`.
Read that artifact from the build system's immutable output, not from an assertion written for this measurement.
`buildRecord` is relative to the repair manifest.
The reader compares the build record's byte digest and build commit with the manifest, requires exactly one matching asset path and a 64-digit lowercase hexadecimal asset `sha256`, then checks the build commit's ancestry against the repair.
It does not read or hash the asset's bytes.
The independent artifact and its evidence link establish the asset-to-build association; Git establishes ancestry, not that association.
Neither a `--release-proof` URL nor the current entry chunk proves client provenance.
Missing, inconsistent or unknown provenance stays unknown evidence.

The RUM query includes every Inbox-open asset in the fixed window.
Every proven repaired asset is pooled from its original readings, including a tab loaded before an unrelated server roll and an asset absent from the current deployment entries.
Known pre-repair opens have diagnostic counts only.
Each qualifying client asset has its own cohort counts, median, p90 and maximum, with no figure below 20 judged events.
Other steps keep the selected deployment assets and their existing rules.

Native element paints and actual bound runs supply judged times.
A native end whose page credited an element its layout moved into view (`moved_into_view`) is a native time like any other; each cohort's `credited ends` line gives how many of its native ends took such a credit, so a credited end is never hidden among direct ones, and a mark whose credit record is out of its shape has unusable timing, never a direct end.
Bounds rank above native durations, never as a measured 15,000 ms paint.
Frame-bound opens have unknown result times.
A mark sent after the 15 s bound by a watch that waited for the native paint keeps an end that came before the bound: its `duration_ms` below 15,000 ms counts as it would in a mark sent before the bound.
Only `element_timing: "unsupported"` establishes an unsupported-browser estimate.
For frame-bound opens, supported, absent, invalid and unknown support records classify a missing observation instead.
The report counts these classes separately using the mark's page-measured support and RUM's available browser/version fields.
Those browser/version fields describe Dispatch's forwarding client, not the person's browser.
They cannot identify the person's platform or establish browser shares, even when present.
Support is measured on the page independently of entry success; absent or invalid support remains unknown and does not invalidate an otherwise valid native time.
An estimate or browser measurement limitation is never an external latency cause.
`request_start_ms` and `estimate_ms` have separate diagnostic rows and decide nothing.
A missing observation keeps its mark's `missed_paint` in the record's event evidence and gives one `Inbox missing observation` line, and a record out of its shape is left out.
So is a record whose `lower_bound` breaks the page's rule: its `kept_view` is not the one its hold has (`KEPT_VIEW` in `web/src/lib/timing-contract.ts`), or its `ms` lies before the press or after the mark's `press_to_mark_ms`.
Only its lower bound and its `left` decide anything, whatever the page measured of its support, `unknown` included: a missing observation whose `lower_bound` has `kept_view: true` and `ms` over 200 counts above the 200 ms target in the p90 verdict alone, never as a measured time, and stays out of the judged count.
A valid `unsupported` estimate carries no `missed_paint` and stays unknown time.
A lower bound of 200 ms or less, or one whose hold only delayed the mark, leaves the open's time unknown.
The exception is an open whose reader left it while a hold still held (`left.holding: true`), with a lower bound of 200 ms or less: they waited no longer than the target for a result not yet complete, which is evidence neither way, so it is no open of the population.
It counts in no p90 and in no total, judged, eligible or other count; each cohort's `opens left before the target` line gives how many there are, and its own line says so.
One left while a hold still held past 200 ms is judged by its lower bound like any other, and one left with `holding: false`, a completed open, keeps its unknown time.
A `missed_paint` with no `left`, from a page before the field, is judged as it was before.
An open of uncertain provenance whose lower bound passes 200 ms counts above the target in the miss-favouring p90 alone, and a known pre-repair open's bound decides nothing; its line says which.
An open that carries `reader_scroll`, `reader_resize` or `ambiguous_scroll` stays counted with unknown time and is never dropped for that act, so a verdict such opens could change is unknown.
Each cohort's `lower bounds and view changes` line gives the number of missing observations counted by their lower bound and the shares of the cohort's eligible opens that carry `reader_scroll`, `reader_resize` and `ambiguous_scroll` without `before_paint`, an act made before the out-of-view paint being no cause; the verdict line's `bound` counts only runs over the 15 s bound.
`--check-record` refuses an event whose `support` contradicts its observation: an `unsupported` observation needs `unsupported` support, and a missing observation cannot have it.
It also refuses a `missed_paint` that is not whole or stands on another observation than a missing one, and a `moved_into_view` that is not whole or stands on another than a native end.
It reads a format 7 record without the `lower bounds and view changes` lines, without the `credited ends` lines where none of its ends is credited, and without the `opens left before the target` lines where none of its opens is left out.
An element-sourced mark supplies no draw-estimate width.

A valid repaired whole-press timing survives a missing, ambiguous or mismatched server join.
Only a successful exact join supplies a handler sample.
Unusable own timing remains unknown-time evidence, never a favourable exclusion.
The report assesses uncertain eligibility, provenance and result time together, counting an event once.
It compares nearest-rank p90 under pass-favouring and miss-favouring assignments.
Required unknown times are placed fastest or slowest.
Uncertain-membership events join or leave those assignments according to which side of 200 ms favours that outcome.
These assignments bound the pass/fail answer, not necessarily the numerical p90 extrema.
Different answers leave the verdict unknown.
Fewer than 20 judged events or no native draw leaves it pending.
The report never averages row percentiles.

`bounds` entries name an exact RUM `event`, a `classification` of `late-content`, `missing-observation` or `unknown`, and an HTTPS `evidence` link.
Exact proof that content was visible before the bound adds `visibleBeforeBound: true` and `visibleAtMs`, the evidenced elapsed time below 15,000 ms.
That observation failure has unknown time instead of a bound ranking.
A timeout, unsupported browser or unevidenced assertion never supplies that exception.
An unexplained current bound, or an owner-list comment read that a mark's `request_route` names, joined to its log line or not, leaves the speed condition pending.

Each `previous` entry retains `repair`, UTC `from` and `to`, `verdict` (`miss`, `unknown` or `pending`), and its HTTPS `record` link.
Each `external` entry names one `cohort` (`configured` or `all`), `kind: "external-latency"`, `cause`, `owner`, an HTTPS latency `evidence` link, `whyUnchangeable`, and HTTPS `unchangeableEvidence`.
Only that cohort's decided numeric miss can use this alternative.
The report still says the cohort missed 200 ms.
Unknown timing, measurement limitations and changeable work do not qualify.
An evidence link is a source to review, not automated proof that the described cause is external.

The reader prints these exact standalone prefixes:
`Inbox open configured verdict:`, `Inbox open all verdict:`, `Inbox open configured lower bounds and view changes:`, `Inbox open all lower bounds and view changes:`, `Inbox open configured credited ends:`, `Inbox open all credited ends:` and `Inbox open speed condition:`.
The speed line is exactly `Inbox open speed condition: pass.`, `Inbox open speed condition: miss.`, `Inbox open speed condition: unknown.` or `Inbox open speed condition: pending.`.
The reader exits 0 after generating a valid report even for a miss or an unknown result; invalid input or a failed read exits 2.
An acceptance wrapper must distinguish report generation from a speed pass: pass maps to 0, miss to 1, unknown or pending to 3, and reader failure to 2.
Format 6 retains event-level verdict evidence so `--check-record` recomputes joint uncertainty and refuses a contradictory verdict, lower-bound count, or reader-scroll, reader-resize or ambiguous-scroll share, a dropped judged press or an invented server split.
Formats 3, 4 and 5 retain their original five Inbox server parts, so published records keep their own contracts.

### Page weight

`bun run measure:page-weight` measures what each page of a `--manifest` build makes a browser download: its JavaScript, by file and by module, and the JSON of its first load.
It reads production through `dispatch proxy`, which carries reads alone, and sends no write.

```sh
bun run build:web -- --manifest --outDir dist-base   # and dist-head, from the other commit
DISPATCH_TOKEN_BROKER=1 dispatch proxy --socket "$(mktemp -d)/s" -- \
  bun run measure:page-weight browse dist-base --login <your login> --issue <key> --project <key> \
    --out "$(mktemp -d)"
bun run measure:page-weight compare <base run's --out> <head run's --out> --expect expectations.json
```

`browse` loads each target of `web/scripts/page-weight-targets.json` in a new Chromium context, at 1440 × 900 unless `--width` and `--height` say otherwise.
A target's path names its data by placeholder (`{issue}`, `{project}`, `{login}`, `{session}`, `{broadcast}`, `{machine}`, `{priority}`, `{document}`), filled from the option of that name; a target whose placeholder has no value is skipped and prints `UNKNOWN <id>: no --<name>`.
It writes `readings.json`, `js.tsv` and `json.tsv` to `--out`, a new directory under `$TMPDIR` for each run (a new one when `--out` is not given), since the readings hold production's read paths and a run that failed must leave no earlier run's readings for `compare` to judge.
It exits 2 on a missing `--login`, an `--out` elsewhere or one that already holds files, and an option it does not take.
Its server on 127.0.0.1 answers only the browser it started: a request for another host gets 403, and so does an `/api/` read without the run's key, which each browser context holds as a cookie; neither is sent to Dispatch.
A load records the headings of the error boundary its page shows and the errors the page throws.
`static <outDir>` prints the build's entry, each route's own files and the rest, and `chains <outDir> <module>` the import chain from the entry to each module whose path holds that text (build with `--config web/scripts/page-weight.vite.config.ts`); a text no module of the build holds exits 2.

`compare` prints one line for each target, `page-weight target=<id> js=<base>-><head> (<change>) json=<base>-><head> (<change>) verdict=<PASS|FAIL|UNKNOWN>`, and under it the files and reads only one run has, and each file one run fetched more times than the other, as a reload does: such a target is `UNKNOWN` until both sides are browsed again, each time to a new `--out`, to a pair that fetched each file alike.
`--expect` names a JSON array of one or more expectations, each an object with `targets` and one or more checks, every one of which must hold: `js_delta` and `json_delta` (`{"min":n,"max":n}`, at least one bound), `absent_files` (a regular expression over each fetched file's name with its hash), `absent_modules`, `absent_reads` (over each read's path with its query) and `read_bytes_max` (`{"path":"<regex>","max":n}`).
It exits 0 when every expectation holds and 1 when one fails, naming it.
It exits 2 when it cannot judge: an expectation names a target that is missing from a run, fetched no JavaScript, received no 2xx `/api/` answer, failed to load, showed the error boundary or threw, or was refused a read on a path the base run read with a 2xx answer (the query left out, since a change may add one); a target reloaded in one run; the file holds an unknown key, a check of the wrong shape, an expectation with no check or no expectation; an option it does not take; or any error it did not expect, such as a run directory with no `readings.json`.

`e2e/acceptance/page-weight-rum.sh` reads production RUM for the pages on which people's browsers fetched a named JavaScript file:

```sh
DISPATCH_RUM_APPLICATION_ID=<the deployment's setting> FILES='^(Margin|ThreadCard)-' VIEWS='/settings,/agents' \
  FROM=1d e2e/acceptance/page-weight-rum.sh --expect-none
```

It prints one line for each view path group: its views, and the matching resource events with their summed and p90 `@resource.size`.
It exits 0 when the read holds; 1 under `--expect-none` when a matching event exists; 2 with `UNKNOWN` when it cannot measure: an input unset, a read that failed or came back cut short (it warns, or holds as many groups as the read's limit, 10,000, since RUM drops the rarest groups first), no view in any group, or, under `--expect-none`, a group with fewer than `MIN_VIEWS` views (20 unless set).
`e2e/__tests__/page-weight-rum.test.ts` runs it over the saved answers of `e2e/acceptance/page-weight-rum.fixture/`.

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

`--check-record` validates timing report format 6 for current reports, format 7 for the Inbox open's R1 production record, and each older format a published record holds, from the first record, which has no format line.
In a format 7 record's Inbox open evidence it reads the shapes this build's reader writes, and refuses any other.
Format 4 records hold no per-build rows.
Format 3 has one answer row and one comment row for both issues, `Issue answer ask` and `Issue post comment`.
A record with no format line is the first record: it has no press server parts and no delivery split, and times `Inbox Filter`, `Issue A Details`, `Issue B Details` and `Agent live Help`.
Each record must hold every row its own format requires.
In formats 5 to 7, when the prelude lists two or more `- Server build <commit>, browser asset <asset>` deployments, every row must have per-build rows labelled exactly by those builds and assets plus the unattributed share, in that row's window, with counts and runs over the bound that add up to that row's; a record with its per-build rows removed fails.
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
