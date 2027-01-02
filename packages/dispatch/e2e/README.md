# The Dispatch browser suite

In this file, "this package" is `packages/dispatch`, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.

## Checking planted faults

From `packages/dispatch`, run `bun e2e/tools/planted-fault.ts --patch <file> --expect <json>`.
The command applies the patch without fuzz in a scratch worktree and runs the Bazel targets named
in `--expect`. It fails if an expected row passes or fails with a different assertion.

## End-to-end tests

`bun run e2e` builds `@legion/contracts` and the SPA and drives Playwright
against the real Go Dispatch
server and Postgres. Playwright starts the harness itself: `e2e/global-setup.ts`,
its `globalSetup`, starts one stack per worker (`e2e/harness-pool.ts`:
the fakes, then `e2e/run-server.sh`, then the
plain-HTTP proxy) unless `PLAYWRIGHT_BASE_URL` selects a deployed server, and
`e2e/global-teardown.ts` stops them.

`bun run e2e` and the other local e2e scripts run `build:contracts` first.
Before running Playwright directly, run `bun run build:contracts` once.

`DISPATCH_E2E_DECISIONS=fake` starts one listener more, `e2e/fake-decider.ts`, the stand-in for the command bar's decision model. It answers the System One decisions over TLS with a certificate it makes at its start, and `e2e/run-server.sh` points the server's `DISPATCH_DECISION_MODEL_*` settings at it and trusts that certificate through `SSL_CERT_FILE`. A row scripts its answers with `setDecisions` from `e2e/fake-decider-helpers.ts`: the yes-or-no questions it answers yes, and the option of each choice question, by question id, or by a question kind and `*` (`priority:*`) for every question of that kind. The server makes changes only with both models, so `e2e/going-plan-card.e2e.ts`, `e2e/going-plan-turns.e2e.ts`, `e2e/going-plan-kept.e2e.ts` `e2e/going-plan-follow.e2e.ts` and `e2e/going-plan-stop.e2e.ts` need this switch and `DISPATCH_E2E_MODELS=fake`, and are skipped without them:

```bash
cd packages/dispatch
DISPATCH_E2E_MODELS=fake DISPATCH_E2E_DECISIONS=fake bun run e2e -- --project=chromium --project=iphone going-plan-card going-plan-turns going-plan-kept going-plan-follow going-plan-stop
```

In CI, `e2e/going-bar-ci.sh` runs each command-bar target except `e2e_going_agent`, whose `e2e/going-card-ci.sh` also runs rows with no model. It takes the Playwright projects as `--project=<name>` and the spec files, sets both switches, and runs all the target's spec files in one Playwright run, so each target starts one server. `//packages/dispatch:e2e_going_approve` runs the plan card's first turn, its kept plans, and the wait and the unticks of the next paragraph; `//packages/dispatch:e2e_going_turns` runs its later turns, the follow-up under a long result and the follow-up on a reopened result; and `//packages/dispatch:e2e_going_stop` runs the stop while the changes land and the Stop before the server names the run.

`DISPATCH_E2E_DECISIONS=real` gives the server the decision model named by `DISPATCH_DECISION_MODEL`, `DISPATCH_DECISION_MODEL_ENDPOINT` and `DISPATCH_DECISION_MODEL_TOKEN_FILE`, which `e2e/run-server.sh` otherwise drops with every other inherited `DISPATCH_*` setting. The rows of `e2e/bar-latency.e2e.ts` that time a run in the panel and a plan's first row (checks c34 and c35) need it with `DISPATCH_E2E_MODELS=real`, because a run decides what to read and what to change with that model:

```bash
cd packages/dispatch
DISPATCH_E2E_MODELS=real DISPATCH_E2E_DECISIONS=real \
  DISPATCH_COMMAND_BAR_MODEL_KIND=anthropic DISPATCH_COMMAND_BAR_MODEL_ENDPOINT=<endpoint> \
  DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT=<deployment> DISPATCH_COMMAND_BAR_MODEL_KEY_FILE=<file> \
  DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE=<production quota> \
  DISPATCH_DECISION_MODEL=jev-latest DISPATCH_DECISION_MODEL_ENDPOINT=<endpoint> \
  DISPATCH_DECISION_MODEL_TOKEN_FILE=<file> \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 \
  e2e/bar-latency.e2e.ts -g "event stream|first step|first row"
```

Each of the two timings has a control row before it, which holds the run's event stream and expects the bar to fail. Both hold the stream's events in the page (`stageStreamEvents` of `e2e/model-aid-latency-lib.ts`). The plan's control holds the frames before the plan three seconds and the plan ten, and expects the first row after ten, so a row timed at an earlier frame fails it. The run's control holds its first step nine seconds, its first word twelve and its whole answer fifteen, and expects each time between its own hold and the next, so a step timed at the first word, or a word timed at the whole answer, fails it.

The card's rows (check c33) run with `DISPATCH_E2E_MODELS=real` as well. Their control row holds the card's first word six seconds and its end nine, in the page, and expects the first word between the two, with the stand-in models, and the bar asks nothing without a decision model, so that row runs with both stand-ins:

```bash
cd packages/dispatch
DISPATCH_E2E_MODELS=fake DISPATCH_E2E_DECISIONS=fake \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 \
  e2e/bar-latency.e2e.ts -g "six seconds|key press"
```

The key press row needs no model. Its time ends in the animation frame that draws the letter, just before the browser paints that frame, so it leaves out the paint itself. Its control row blocks that frame for 300 ms before the time is taken and expects the 200 ms bar to fail, so a time taken before the frame fails the control; both rows run in any model mode. The run rows stamp in the same way: a MutationObserver's callback, after layout and before the paint.

`e2e/going-plan-wait.e2e.ts`, `e2e/going-plan-choices.e2e.ts`, `e2e/going-plan-carry.e2e.ts` and `e2e/going-plan-reopen.e2e.ts` hold the later turns a reader of the card asked for: the wait before Approve beginning again for a corrected plan, a correction that proposes another value for an unticked change, an untick through a second correction and through a stop and its Continue, and a follow-up typed on an earlier result the person reopened. The first three run in `e2e_going_approve`, and the last in `e2e_going_turns`.

`e2e/going-bar-phone.e2e.ts` is what a finger can reach: the default and the outline issue page open the bar from the navigation drawer, because neither the compact header nor those pages draw a Search of their own; a tap 13 px beside a tick, the hit height around a tick's label against the height the box is drawn, and the Close a narrow page draws. Its target is `e2e_going_bar_phone`, and it runs on chromium as well, where the Close must be absent.

`e2e/going-stop-id.e2e.ts` is Stop pressed on a correction the server has not named yet: with the browser's network held at a second of latency, the run has no id when the press lands, so the card must stay, Continue must be offered, and the plan the correction was changing must still be there when it is taken up again. Its target is `e2e_going_stop`, and it runs on a phone as well, where the same press is a tap. Its second row presses Continue the moment the stopped card offers it, before the stop has answered, and reads that the plan still holds the turn the correction was changing and that nothing says the conversation was dropped.

`e2e/going-page-parts.e2e.ts` needs the same two switches. It is the page's side of the bar: a
waiting plan drawn where its items stand (the issue list, the board, both issue pages, the
Children tab and a document page), the page's own plan bar with its Approve and its Undo, and the
chip that says how the run stands. Its rows that the planner cannot plan, a new child and a
document's words, stand in for the server's answer to the run read with `page.route`, so the
client's path is the real one. The rows navigate by pressing links, because the kept run is held
in the page's memory: a reload loses it, and with it the chip and what the page drew.

```bash
cd packages/dispatch
DISPATCH_E2E_MODELS=fake DISPATCH_E2E_DECISIONS=fake bun run e2e -- --project=chromium --project=iphone going-page-parts
```

`//packages/dispatch:e2e_going_page_parts` runs them so in CI. `e2e/going-history.e2e.ts` needs the same switches: the command bar's History of a conversation and a waiting plan opened and approved from the Inbox. `//packages/dispatch:e2e_going_history` runs it in CI.

`e2e/going-first-line.e2e.ts` needs both switches as well: it types four sets of words, reads what `POST /api/v2/going-lines` answers for each, and expects the row on top to follow that answer. Its last row makes the stand-in decision model answer 5 s late (`lateMs` in `setDecisions`) and reads its calls with `deciderRequests`. `//packages/dispatch:e2e_going_first_line` runs it in CI.

`e2e/going-agent-place.e2e.ts` needs both switches: the card's Open in panel, the panel beside the page, and the context of a follow-up asked after a link in the answer opened its item. `//packages/dispatch:e2e_going_agent_place` runs it in CI. The panel rows of `e2e/going-agent-answer.e2e.ts` run in `//packages/dispatch:e2e_going_agent`.

`e2e/going-plan-split.e2e.ts` needs both switches: a split request's plan drawn on the parent's issue list, on the parent's Children tab, and in the plan card from the Inbox, where an untick takes along the row that needs it and Enter runs exactly the ticked rows. `//packages/dispatch:e2e_going_plan_split` runs it in CI.

`e2e/going-agent-documents.e2e.ts` needs both switches: on an issue whose claim a session of the stand-in Envoy holds, a suggestion planned in the bar leaves the spec as it was until Accept makes its new version, a direct edit of two places is one row that one approval makes with every block kept, and a suggestion with a message to the architect, revised in the panel, is approved one row at a time. `//packages/dispatch:e2e_going_agent_documents` runs it in CI.

`e2e/going-agent-legion.e2e.ts` needs both switches: a hand-off to Legion with a label and a status is those two rows and no other, and one approval makes both, with the person as the actor of each in the issue's event log. `//packages/dispatch:e2e_going_agent_legion` runs it in CI.

`e2e/going-agent-background.e2e.ts` needs both switches: Stop beside the panel's box and Esc in its empty box end a run at the server, so the stand-in chat model gets no call later than 1 s after either, and a run closed in the panel or the bar goes on, with the page's chip that says how it stands. `//packages/dispatch:e2e_going_agent_background` runs it in CI, as a target of its own because `//packages/dispatch:e2e_going_agent` would pass its 60 s limit with these rows.

`e2e/going-agent-fast-tier.e2e.ts` needs both switches: on an issue whose claim a live session of the fake Envoy holds, the bar's fast tier offers no line that sends the words to that session, and the fake Envoy gets no message. `//packages/dispatch:e2e_going_agent_fast_tier` runs it in CI, as a target of its own because `//packages/dispatch:e2e_going_agent` would pass its 60 s limit with this row.

`e2e/going-new-issue.e2e.ts` needs `DISPATCH_E2E_MODELS=fake`: the stand-in writes the title and the spec of the issue that File as a new issue files, on a wide page and on a phone. `e2e/going-plan-edits.e2e.ts` needs both switches: a person edits the priority a plan row proposes before Approve, with a click on a wide page and a tap on a phone, and the approval carries that value and lands it. Their targets are `e2e_going_new_issue` and `e2e_going_plan_edits`.

`CODEX_BROWSER_HOST_FRAMES`, the absolute path of the evidence a run of `packages/claude-envoy/tests/codex-conversation-kinds.test.ts` wrote with `CODEX_KIND_FRAME_EVIDENCE` (`packages/claude-envoy/README.md`, "Codex conversation frames"), runs the row of `e2e/agent-codex-kinds.e2e.ts` on that host's own frames instead of the committed ones.

Rows that share a seed and write to the database can use `test.use({ seededByBlock: true })` and call `blockState(seed)` before using the seed.
The fixture copies the seeded tables and sequence values into a snapshot schema in the worker's database.
Before each later row, it quiesces live document work, restores those tables in place, and clears server caches that depend on the restored data.
The restore turns ordinary triggers off, so at its end it sends the notices they would have sent for the tables of its snapshot (`restoreNotices` in `e2e/harness-postgres.ts`).
Each row uses its own browser context and replays any fake service state declared by the seed.
`foot-sweep.e2e.ts` uses block states, and `block-state.e2e.ts` checks the restore lifecycle and, against the migrated schema's catalog, the class of each table the reset keeps and the restore's notices.

Run the local harness with its isolated database available:

```bash
cd packages/dispatch
DATABASE_URL='postgres://127.0.0.1:55432/dispatch_<issue>?user=postgres&password=dispatch&sslmode=disable' \
  bun run e2e
```

One spec is `bun run e2e -- e2e/claim.e2e.ts --project=chromium`, which builds the contracts and
the SPA first, or the Playwright command itself, as in
`bunx playwright test --config e2e/playwright.config.ts --project=chromium e2e/broadcast.e2e.ts`,
which builds nothing. Playwright stops the harness
when the run ends, a Ctrl-C included, and exits with its own status.

The ask card's rewrite states are laid against each other in
`e2e/ask-card-state-pictures.e2e.ts`, which runs in the `chromium` project on the real stack and
which `//packages/dispatch:e2e_full_shard_1001` owns. It seeds one ask and walks it through four
states at 1440 px, 1280 px, 1024 px and 390 px: a rewrite the stand-in model holds, the rewrite
it then lands, a rewrite the server refuses because it renames an option, and the reader's
answer held in the browser. In each state it takes a picture of the card and a picture of the
head band, attaches both to the run, and reads them against each other: the head keeps the size
of its picture and its place in the card, the card keeps the size of its picture, and the
question, the words of the question and the first option keep their whole box. Every picture
comes from the same browser in the same run, so the spec needs no approved file and no font
setup.

For a spec you add or change, run the Bazel target that owns it at the proposed head.

The file viewer's real sign-out rows require loopback Dispatch and a harness-owned database.
If file storage is configured, it must also belong to the harness.
An external `DATABASE_URL` or `PLAYWRIGHT_BASE_URL` skips both rows.

`bazel test //packages/dispatch:e2e_full_suite` runs the numbered real and stub groups.
Their assignments are in `browser-groups.bzl`, except the real group of `e2e/block-state.e2e.ts`, which `BUILD.bazel` adds in `_REAL_BROWSER_GROUPS`.
Standalone targets such as `//packages/dispatch:e2e_chromium_bus` are declared separately in `BUILD.bazel`.
A spec of these groups that no group lists runs in the group that its name's hash, modulo the number of groups of its stack in `browser-groups.bzl`, picks: adding or deleting a real or stub group there moves nearly every such spec of that stack to another group.

`bazel build //packages/dispatch:e2e_population` writes `e2e_population.json`, the index that `e2e/tools/lane-cost.ts` and `e2e/tools/selection-replay.ts` read with `--population`: each target that runs a browser spec, with its label, identity tags, stack (`real` when its data holds the Dispatch server's binaries, else `stub`), Playwright projects, `models` (`fake` when its runner starts the command bar's stand-in models, else null) and spec files, and each spec file with the targets that run it or the reason none does.
`e2e/population.bzl` builds it from the rules the BUILD file has made, so it cannot drift from them, and `//packages/dispatch:e2e_all` is the test suite of every target that runs a spec.
`//packages/dispatch:spec_targets_test` fails on a spec file that no target runs and that names no reason in `e2e_population`'s `on_demand`, on a target that runs no spec, and on a spec file that calls `needsStandIns()` and runs in no target whose `models` is `fake`. The full lane runs such a spec without the stand-in models, where its rows skip, so without that last check a spec dropped from the command bar's targets would still count as run.
A target that lists spec files and runs none, such as `e2e_cross_build_roster`, goes in `e2e_population`'s `discovery`: the index names it apart, with no project, and it covers no spec file.
The full browser lane checks Rewrite with instructions: `ask-card-rewrite-instructions.e2e.ts` (Shift+R, the menu item, the refusal past 2,000 characters, Rewritten, Rewrite failed and its reopened box, and the reading pane's edit record) and `ask-card-menu.e2e.ts` (Escape closes the menu).

Two-process mode runs two Dispatch servers against the one database, behind a round-robin proxy, the way a rolling release serves a browser from two builds at once.
Each stack in this mode also runs a NATS server of its own (`e2e/harness-bus.ts`), on which the two servers tell each other of a document's changes, and `run-server.sh` refuses two servers without one:

```bash
cd packages/dispatch
DATABASE_URL='postgres://127.0.0.1:55432/dispatch_<issue>?user=postgres&password=dispatch&sslmode=disable' \
  bun run e2e:multiprocess
```

`stopProcess` (`e2e/process-control.ts`) stops one of the two servers the way a rolling release does: the proxy sends it no new request, it answers each request it was already sent, and only then does it get SIGTERM.
A server that has SIGTERM answers a new request `503 NOT_READY`, which is why a deployment holds the signal back too (`preStopSeconds`).
`killProcess` sends SIGKILL at once.

Dispatch answers a send when it has saved the message, and its relay sends the message to the session after that.
A row that expects a sent message polls `getSentMessages` (`e2e/agents.ts`) with `expect.poll`.
A row that saves a message and expects that none is sent first waits until the delivery is settled, because an empty list also passes before the relay has tried.

### Supplied server builds

Set `DISPATCH_E2E_SERVER_BIN` to a prebuilt server, or `DISPATCH_E2E_BINARY_B` to the second server in two-process mode.
The previous-release floor is `legion-envoy-v102.3.0`.
`build-dispatch-build.sh` holds that floor for a build from a tag; Bazel's release builds come from `--archive` and need only `FLOOR_COMMIT` of `packages/envoy/scripts/dispatch-build-pins.txt` to be older.
The five earlier-page cross-build targets, `e2e_cross_build_previous_` with `count_zero`, `deleted_on_return`, `earlier_input`, `returning_tab` or `stale_reconnect`, run `EARLIER_PAGE_COMMIT` (`legion-envoy-v44.1.0`, a page from before the document-delete capability) as B, also where a run sets another previous release.
That release cannot start on this tree's migrated schema, so these cases never start B a second time.
Its database lacks versions that this tree requires, so the last release that holds them (`//packages/envoy/scripts:dispatch_covered_migrations`) runs `migrate` beside B before A does (`DISPATCH_E2E_COVERED_MIGRATIONS_BUILD`).
Each of them, and `e2e_cross_build_previous_safe_delete`, fails when a selected case is skipped (`DISPATCH_E2E_REQUIRE_ALL_CASES`).
`returning_tab` and `deleted_on_return` each run one case as the last one on their stack: the case ends by resetting A and leaving B stopped (`restoreAfterTerminalCase`), the stack then refuses every process control, and `cross-build-driver.ts` fails the target unless exactly one case ran once (`DISPATCH_E2E_TERMINAL_CASE`).
Only `cross-build-driver.ts` starts a stack that allows this reset; a stack from the ordinary launcher refuses it, also when `DISPATCH_E2E_TERMINAL_CASE=1` is set by hand.
Playwright tells `cross-build-driver.ts` its exit code in its `exit` event, and the driver ends a process that has not closed 2 s later and keeps that code: `process.exit` of Node 24 can wait forever for V8's worker threads ([nodejs/node#64274](https://github.com/nodejs/node/issues/64274)).
A stack that does not stop cleanly fails its run: each stop still runs, and each failure is reported.
When the stop of a Postgres that `pg_ctl` started fails, its data directory stays on disk, because the reaper's `pg_ctl -D <pgdata> -m immediate -w stop` reads it to stop that server after the run ends; the rest of what the stop's clear removes still goes.
The reaper's plan on disk never removes more than the stop's clear removes in the mode the run ends in, also when the run is killed before its clear or a write of the plan fails.
With `DISPATCH_E2E_KEEP_LOGS=1`, or more than one stack, the run directory's entry removes only each stack's `pgdata` and `nats-store` from its start, so it removes no log.
Only one stack without `DISPATCH_E2E_KEEP_LOGS=1` gets the whole run directory: its clear removes that too, also after a failed run, because a failed run keeps its logs only when a stack has a per-worker log directory, which only a run of more than one stack gives it (`clearRunDir` and `startPool` in `harness-pool.ts`).
After a clear that leaves paths, such as the data of a Postgres whose stop failed, the entry removes only those paths, after the reaper stops the server; a write of the plan that fails keeps the entry before it, and its failure is thrown after the stop's and the removals' failures.
`run-server.sh` passes only the `DISPATCH_TEST_*` settings the server lists, retaining `DISPATCH_TEST_HOOKS=1` while a supported build needs that runtime switch, whether or not it has the Go tag `testhooks`.
The IAP test executable is not probed because asking it for settings would run its tests.
Only the known exit-2 unknown-`settings` response permits the legacy fallback; other probe failures stop the launch with their diagnostic.
The launcher passes the extracted test-setting names to its final filter, not the full settings document, which can exceed the kernel's limit on one argument.
The launcher supplies RUM and generated model settings as complete groups and preserves a complete caller-owned Rewrite model group when it omits unsupported generated settings.

For a build that lists no test-hook settings, select `DISPATCH_E2E_NO_TEST_HOOKS=1` and an explicit safe embedder mode: `DISPATCH_E2E_EMBEDDER=1` with dev sign-in, or `DISPATCH_E2E_EMBEDDER=fake` with its local stand-in.
OIDC and IAP do not gain dev sign-in from the embedder setting.
Managed listeners refuse a hooks-reset expectation for a build that lists no hooks; a standalone shell launch has no managed expectation unless its caller supplies one.
The hookless reset stops the server before SQL and restarts it on its held port with its signing key, rather than ignoring a missing quiesce hook.
Stopping first prevents a document room from writing into emptied tables; keeping the signing key preserves cookies cached across resets.
`acceptance/release-smoke.sh` already selects this mode and the local development embedder.
The one-server control refuses a `binary` override before stopping the running server; ordinary restart retains its original executable, and two-server replacement remains available.

### The c-doc-links driver

From `packages/dispatch`:

```bash
mkdir -p "$TMPDIR/doc-links/base" &&
  DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DOC_LINKS_MODE=base \
  DOC_LINKS_OUT="$TMPDIR/doc-links/base" \
  bun run e2e -- --project=chromium --workers=1 --retries=0 \
  --output="$TMPDIR/doc-links/base/playwright" e2e/doc-links.e2e.ts \
  2>"$TMPDIR/doc-links/base/run.stderr"
mkdir -p "$TMPDIR/doc-links/head" &&
  DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DOC_LINKS_MODE=head \
  DOC_LINKS_OUT="$TMPDIR/doc-links/head" DOC_LINKS_BASE="$TMPDIR/doc-links/base/doc-links-base.json" \
  bun run e2e -- --project=chromium --workers=1 --retries=0 \
  --output="$TMPDIR/doc-links/head/playwright" e2e/doc-links.e2e.ts \
  2>"$TMPDIR/doc-links/head/run.stderr"
```

The base checkout needs copies of `doc-links.e2e.ts`, `doc-links-network.ts`, `doc-links-seed.ts`, `doc-links-page.ts` and `doc-links-focus.ts` under `e2e/` before it runs.
`DOC_LINKS_OUT` names an absolute output directory.
`DOC_LINKS_BASE` names the base ledger in head mode, written by the same driver version (`c-doc-links/4`).
For a historical head, run [`dispatch-doc-links.sh`](../../../scripts/e2e/docs/dispatch-doc-links.md) in a checkout with complete Git history so the driver can identify legacy destinations.
No test target runs the driver: `e2e/browser-step-specs.bzl` keeps it out of the browser groups, and `e2e_population` in `BUILD.bazel` names it on demand.
`chromium` lists the driver's row only where `DOC_LINKS_MODE` is set, so a run of the whole suite leaves it out, and a run that names `e2e/doc-links.e2e.ts` without the mode finds no test and fails.
With `DOC_LINKS_MODE` set to anything but `base` or `head`, without an absolute `DOC_LINKS_OUT`, or in head mode without `DOC_LINKS_BASE`, its row fails.

### The main-bundle rows

`e2e/referenced-by-as-main.main-bundle.ts` draws each list of what references a node on this tree's dashboard and on the dashboard built at the merge base, on one seed against one server, and compares the two.
No CI lane builds the merge base's dashboard, so no lane runs these rows and no listing of `e2e/playwright.config.ts` holds them; `e2e/main-bundle.config.ts` lists them.
On a branch that removes a route that the merge base's dashboard still reads, that dashboard gets `410 API_V1_ENDED` or `410 API_ROUTE_ENDED` and the rows cannot pass; they pass again once the removal is on `main`.
Build the dashboard at the merge base in a worktree of its own (`bun install && bun run build:web` in its `packages/dispatch`), then run this from `packages/dispatch`:

```bash
DISPATCH_E2E_MAIN_WEB_DIST=<that web/dist> bun run e2e -- --config=e2e/main-bundle.config.ts e2e/referenced-by-as-main.main-bundle.ts --project=chromium --project=iphone
```

`bun run e2e` passes `--config e2e/playwright.config.ts` before these arguments, and Playwright reads the last `--config` a command names.

## Projects

`e2e/playwright.config.ts` declares the projects.
In a one-process run, `chromium` leaves out the plain-HTTP, multiprocess, wall-clock, bus, nesting-layout, visual, and stubbed specs, and the c-doc-links driver unless `DOC_LINKS_MODE` is set. The `stub` and `stub-phone` projects use scenario fixtures or recorded responses.
Within the specs it selects, `chromium` leaves out the `@phone-only` rows.

`iphone` runs, from those same specs, only the tests tagged `@phone` (written at the end of the
test's or its `test.describe`'s title). A phone width is one under 768 px. A test takes the tag
only where the phone can change what it asserts: its layout, touch (`e2e/touch.ts`), a surface
only a phone has, a row only a phone runs, or a request count `iphone` got wrong; not where it
only reaches the same control by another route. `iphone` does not replace the check on a real
phone (packages/dispatch/README.md, "Phone check"). `iphone`, `webkit` and `firefox` pick rows by title tag, so a test
that loses its tag drops out of them with no failure: read a project's rows with
`bunx playwright test --config e2e/playwright.config.ts --project=<name> --list`. The iPhone
project uses Chromium with iPhone 13 viewport, touch, and user-agent emulation.

`bun run e2e:install` installs all three browsers.

## The Playwright configuration

Each paragraph below holds the record of one setting of `e2e/playwright.config.ts`, named by the setting.

`stub-phone`:
`stub-phone` selects `@phone` and `@phone-only`; `stub` excludes `@phone-only`. Both exclude `@engine-only`.

`stub-webkit`, `stub-webkit-iphone` and `stub-firefox`:
The stubbed layer in the engines that are not Chromium, each the twin of a real-stack project
and selecting its rows by that project's own `grep`: `stub-webkit` is Desktop Safari with
`webkit`'s `@webkit`, `stub-firefox` Desktop Firefox with `firefox`'s `@firefox`, and
`stub-webkit-iphone` WebKit on an iPhone 13 with `webkit-iphone`'s titles, `webkitPhoneRows`,
the one list both projects read.
A row only the twins run carries `@engine-only`, which the Chromium stub projects exclude.
The Bazel group runs `//packages/dispatch:e2e_stub_webkit`, `:e2e_stub_webkit_iphone` and `:e2e_stub_firefox` separately from the Chromium shards.
Each of these three targets runs only the spec files that `_STUB_ENGINE_SPECS` in `packages/dispatch/BUILD.bazel` names for it, so a tagged row in another file runs in no lane.
