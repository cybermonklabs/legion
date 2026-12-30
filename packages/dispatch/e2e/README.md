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

Each of the two timings has a control row before it, which holds the run's event stream and expects the bar to fail. Both hold the stream's events in the page (`stageStreamEvents` of `e2e/model-aid-latency-lib.ts`). The plan's control holds the frames before the plan three seconds and the plan ten, and expects the first row after ten, so a row timed at an earlier frame fails it. The run's control holds its first step nine seconds, its first word twelve and its whole answer fifteen, and expects each time between its own hold and the next, so a step timed at the first word, or a word timed at the whole answer, fails it. The row of twenty runs also expects each run's first step and first word no later than its whole answer.

The card's rows (check c33) run with `DISPATCH_E2E_MODELS=real` as well. Their control row holds the card's first word six seconds and its end nine, in the page, and expects the first word between the two, with the stand-in models, and the bar asks nothing without a decision model, so that row runs with both stand-ins:

```bash
cd packages/dispatch
DISPATCH_E2E_MODELS=fake DISPATCH_E2E_DECISIONS=fake \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 \
  e2e/bar-latency.e2e.ts -g "six seconds|key press"
```

The key press row needs no model. Its time ends in the animation frame that draws the letter, just before the browser paints that frame, so it leaves out the paint itself. Its control row blocks that frame for 300 ms before the time is taken and expects the 200 ms bar to fail, so a time taken before the frame fails the control; both rows run in any model mode. The run rows stamp in the same way: a MutationObserver's callback, after layout and before the paint.

`//packages/dispatch:e2e_going_plan_card` runs the plan card's first turn so in CI, `//packages/dispatch:e2e_going_plan_turns` runs its later turns, `//packages/dispatch:e2e_going_plan_kept` its kept plans, `//packages/dispatch:e2e_going_plan_follow` the follow-up under a long result, and `//packages/dispatch:e2e_going_plan_stop` the stop while the changes land.

`e2e/going-plan-wait.e2e.ts`, `e2e/going-plan-choices.e2e.ts`, `e2e/going-plan-carry.e2e.ts` and `e2e/going-plan-reopen.e2e.ts` hold the later turns a reader of the card asked for: the wait before Approve beginning again for a corrected plan, a correction that proposes another value for an unticked change, an untick through a second correction and through a stop and its Continue, and a follow-up typed on an earlier result the person reopened. Their targets are `e2e_going_plan_wait`, `e2e_going_plan_choices`, `e2e_going_plan_carry` and `e2e_going_plan_reopen`.

`e2e/going-bar-phone.e2e.ts` is what a finger can reach: one tap on the Search of the compact header and of the issue page's own header, a tap 13 px beside a tick, the hit height around a tick's label against the height the box is drawn, and the Close a narrow page draws. Its target is `e2e_going_bar_phone`, and it runs on chromium as well, where the Close must be absent. Its last row reads the outline issue page, `/issues/<KEY>?issue_page=new`, under a six-letter project key: the top of Details and the top of Search are the same, the identity row they sit in is one line, and no point inside Details answers as the Search button. On the page before that row was kept to one line, Details sat 28 px lower.

`e2e/going-stop-id.e2e.ts` is Stop pressed on a correction the server has not named yet: with the browser's network held at a second of latency, the run has no id when the press lands, so the card must stay, Continue must be offered, and the plan the correction was changing must still be there when it is taken up again. Its target is `e2e_going_stop_id`, and it runs on a phone as well, where the same press is a tap. Its second row presses Continue the moment the stopped card offers it, before the stop has answered, and reads that the plan still holds the turn the correction was changing and that nothing says the conversation was dropped.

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

`//packages/dispatch:e2e_going_agent` runs them so in CI.

`e2e/going-first-line.e2e.ts` needs both switches as well: it types four sets of words, reads what `POST /api/v2/going-lines` answers for each, and expects the row on top to follow that answer. `//packages/dispatch:e2e_going_first_line` runs it in CI.

`CODEX_BROWSER_HOST_FRAMES`, the absolute path of the evidence a run of `packages/claude-envoy/tests/codex-conversation-kinds.test.ts` wrote with `CODEX_KIND_FRAME_EVIDENCE` (`packages/claude-envoy/README.md`, "Codex conversation frames"), runs the row of `e2e/agent-codex-kinds.e2e.ts` on that host's own frames instead of the committed ones.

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

For a spec you add or change, run the Bazel target that owns it at the proposed head.

`bazel test //packages/dispatch:e2e_full_suite` runs the numbered real and stub groups.
Their assignments are in `browser-groups.bzl`; standalone targets such as
`//packages/dispatch:e2e_chromium_bus` are declared separately in `BUILD.bazel`.

Two-process mode runs two Dispatch servers against the one database, behind a round-robin proxy, the way a rolling release serves a browser from two builds at once:

```bash
cd packages/dispatch
DATABASE_URL='postgres://127.0.0.1:55432/dispatch_<issue>?user=postgres&password=dispatch&sslmode=disable' \
  bun run e2e:multiprocess
```

### Supplied server builds

Set `DISPATCH_E2E_SERVER_BIN` to a prebuilt server, or `DISPATCH_E2E_BINARY_B` to the second server in two-process mode.
The previous-release floor remains `legion-envoy-v56.2.3`.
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
`DOC_LINKS_OUT` is an absolute output directory; `DOC_LINKS_BASE` names the base ledger in head mode.

## Projects

`e2e/playwright.config.ts` declares the projects.
In a one-process run, `chromium` leaves out the plain-HTTP, multiprocess, wall-clock, bus, nesting-layout, visual, and stubbed specs. The `stub` and `stub-phone` projects use recorded responses.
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
