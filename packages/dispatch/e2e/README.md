# The Dispatch browser suite

In this file, "this package" is `packages/dispatch`, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.

## Checking planted faults

Run `bazel test --config=ci //packages/dispatch:e2e_planted_faults_apply` from
the repository root. Every patch under `e2e/planted-faults/` gets its own test
and cache result. The test applies the patch without fuzz, type-checks the app
with `tsc -p`, and reverses the patch. It starts from the compiler's incremental
record of the already-checked clean app, not another fault's tree.

To check one patch, use its path under `e2e/planted-faults/` with the extension
removed and `/` replaced by `_`. For example, `task_form/text-paste-pastes-nothing.patch`
has the target `//packages/dispatch:e2e_planted_fault_task_form_text-paste-pastes-nothing`.
This check does not run the browser row that the patch is meant to fail.

## End-to-end tests

`bun run e2e` builds `@legion/contracts` and the SPA and drives Playwright
against the real Go Dispatch
server and Postgres. Playwright starts the harness itself: `e2e/global-setup.ts`,
its `globalSetup`, starts one stack per worker (`e2e/harness-pool.ts`:
the fakes, then `e2e/run-server.sh`, then the
plain-HTTP proxy) unless `PLAYWRIGHT_BASE_URL` selects a deployed server, and
`e2e/global-teardown.ts` stops them. It keeps the stacks' logs unless the run
showed that it passed. A run of one stack writes none, since that stack's
servers write to the run's own stderr.
The hook also makes one directory for the run under the temporary directory,
once its preflight has passed, or as it returns for servers you started. Bun
keeps the compiled modules of each `dispatch` command a row starts there, in
place of each row's own HOME, and the directory and its variable go when the
run ends (`e2e/cli-transpiler-cache.ts`). A run of the stubbed layer alone
makes none.

Playwright runs under Node, which reads `@legion/contracts` from that package's
built `dist/`, and a fresh checkout has no `dist/`: `bun install` makes none.
The hook does not build it and cannot. Playwright loads
`e2e/playwright.config.ts` before it runs any hook, and that config imports the
package, so a run that has not built it is already dead when the hook is
reached. The Bazel full shards take `//packages/contracts:dist` as a declared
input and load it through their private workspace's `node_modules`.
`bun run e2e` and the other local e2e scripts run `build:contracts` first.
Before running Playwright directly, run `bun run build:contracts` once.
The hook refuses the run before it starts a
harness or a Postgres when Playwright has not downloaded a browser the run
needs, naming `bun run e2e:install` and how large that download is.
`e2e/run-server.sh` builds the server
with the caller's `go` into `packages/envoy/dispatch-e2e` and execs it, so a
SIGTERM to the pid it hands its caller stops the server. It pins every server
setting: cookie identity, the production mode, with `alice` and `bob` signed in through the
server's dev sign-in route (`DISPATCH_DEV_SIGNIN=1`, fenced to a loopback
origin, listener and database, with a signing key the server generates for its
process, or one key per run in two-process mode, below),
`DISPATCH_NATS_DISABLED=1`, the fake GitHub origin, a throwaway App
key, a loopback listen host and the suite's dashboard origin. Address the
harness as `127.0.0.1:<port>`, never `localhost`: under that flag the router
refuses any other `Host`. The server process has no caller Home or XDG
directory and receives no inherited `DISPATCH_*`, `ENVOY_*` or `NATS_*`
variable, so neither a shell setting nor `~/.config/legion/envoy.json` /
`~/.local/share/dispatch` can redirect it. There are two ways in from outside.
One is the broker switch below: a URL in `DISPATCH_E2E_AGENT_SECRETS_URL`, with the token
of a ServiceAccount that broker lists in
`DISPATCH_E2E_AGENT_SECRETS_ACCOUNT_TOKEN_FILE`, points the server's credential
requests at a broker the caller runs, as the secrets broker's docs rig
(`docs/site/media/broker/rig.sh`) does with the token its local issuer
(`packages/envoy/cmd/dev-oidc-issuer`) keeps. The other is
`DISPATCH_E2E_NATS_URLS`: a NATS address there reaches the server as its
`NATS_URLS` in place of `DISPATCH_NATS_DISABLED=1`, which turns the events
publisher on for a driver that proves what a delivery writes. It is the rig's
own variable because a shell's `NATS_URLS` is the Envoy listener's, and a server
that took it would publish test notifications where real sessions receive them.
Before starting Dispatch with a caller-supplied bus, provision its notification stream and private-projects bucket, or start test `natsd` with `-envoy-stream -private-projects` and wait for `natsd: provisioned ENVOY_NOTIFICATIONS`.
`e2e/run-server.sh` serves this tree's web dist: `DISPATCH_E2E_WEB_DIST`, an absolute path or one from `packages/envoy`, which each Bazel browser target sets to its `//packages/dispatch:web_dist`, or `web/dist`, which `bun run e2e` builds, where that variable is unset or empty.
Each of those builds is the test build, `bun run build:web:test` (`DISPATCH_TEST_HOOKS=1`, `web/vite.config.ts`), as is the acceptance image `e2e:deployed` runs against (`dispatch.acceptance.compose.yml`): its page reads out its query activity, which `expectQueriesSettled` and `expectNothingLater` (`e2e/traffic.ts`) wait on, and `e2e/load-settled.e2e.ts` fails on a build that reads none out. Build a dist by hand for a run with the same script.
Every spec and the stubbed layer's file server read the same dist through `webDistOf("a")` in `e2e/harness-processes.ts`, and a `DISPATCH_E2E_SERVER_WEB_DIST` the harness hands one server takes its place for that server alone.

`DATABASE_URL` is a one-stack run's input unless it names a Postgres of its own
(stacks, below), and must name an isolated
loopback database: `e2e/reset.ts` empties it before every row by default (the paragraph of the
reset, below, names the one file that empties it once for its rows) and never selects a shared
default, and the dev sign-in flag refuses a non-loopback host. psql runs without
`PGHOSTADDR` (`e2e/psql.ts`), which would otherwise send it somewhere the server
never checked. The harness ports `DISPATCH_E2E_PORT`, `FAKE_ENVOY_PORT`,
`FAKE_GITHUB_PORT`, `FAKE_MODEL_PORT`, `PLAIN_HTTP_PORT` and `FAKE_BROKER_PORT` are its other
inputs, resolved for the whole suite by `e2e/harness-ports.ts`. Unset, each
server serves on a port the OS chooses and holds until it serves: the Dispatch
server on a socket `scripts/e2e/lib/held-port.py` hands it, each Bun listener by
binding port 0. Each reports its port on its listening line, and
`e2e/global-setup.ts` writes them into the `DISPATCH_E2E_STACKS` manifest every
worker inherits, which is the only stack variable that hook writes, so
no run shares a port with another and
none empties the database behind a server it did not start. Set, a port is
used as given, and an occupied one fails with `address already in use`.
`DISPATCH_E2E_REUSE_SERVERS=1` says the ports name a harness you started
yourself, and the hook then starts nothing. `e2e/harness-ports.ts` states that
rule in full — the accepted values and what a bad or duplicated port does. The
harness starts `e2e/fake-envoy.ts` and that listener is the only Envoy the
server ever talks to; tests seed its
live sessions with `setLiveSessions` from `e2e/agents.ts`, stop one of them with
`setSessionStopped` (the listener still knows it, so a send to it is stored and
Dispatch records the attempt `queued`), and say what a send answers it was with
`setSessionSendState`. It starts
`e2e/fake-broker.ts` as the secrets broker, so the
credential-request feature is on, and tests seed its pending requests with
`setPendingCredentialRequests` from `e2e/fake-broker-helpers.ts`; an empty
`DISPATCH_E2E_AGENT_SECRETS_URL` runs the suite with no broker instead, as a
deployment that configures none (`e2e/run-server.sh` and `e2e/harness-broker.ts` have the
switch).
It starts `e2e/fake-model.ts`, the stand-in model, which the server's model groups call through `DISPATCH_TEST_MODEL_URL`, and tests script its answers and read the requests it got with `setModelRules` and `modelRequests` from `e2e/fake-model-helpers.ts`.
The server sets one group, Rewrite and Define's (deployment `stand-in-rewrite-define`), so a person's Rewrite and Define answer; a caller that sets its own `DISPATCH_REWRITE_DEFINE_MODEL_KIND` gives the server its own `DISPATCH_REWRITE_DEFINE_MODEL_*` group in place of the stand-in's, which works for an `anthropic` group: an `azure` group also needs the keyless Azure sign-in, which `e2e/run-server.sh` removes, so the server refuses it.
It also starts `e2e/plain-http-proxy.ts` for the plain-HTTP project.
Beside the fake broker, a one-process run that can reach `e2e/broker-approval.e2e.ts` also
starts the real secrets broker and its dev OIDC issuer (`e2e/run-broker.sh`), which builds
them unless `DISPATCH_E2E_BROKER_BIN_DIR` names the directory of their prebuilt binaries. A
Playwright run whose file filters all miss that spec, or whose every `--project` is a wall-clock,
view-switch timing, bus, stub or nesting-layout project, starts neither, so a run of `e2e/rich-list-tab.e2e.ts`
alone builds no broker. The runner decides once, from its own command line, and hands the answer
to its workers and listeners as `DISPATCH_E2E_REAL_BROKER` (`e2e/harness-real-broker.ts`). A start
with no `playwright test` command line, such as `e2e/harness-up.ts` or `bun run dispatch:local`,
starts both unless `DISPATCH_E2E_REAL_BROKER` is `0`. `e2e/visual-run.sh` starts its harness with
it at `0`, since the `visual` and `visual-phone` projects it runs select `e2e/visual.e2e.ts` alone.

`DISPATCH_E2E_EMBEDDER=fake` starts one listener more, `e2e/fake-embedder.ts`, and points the
server's meaning search at it: the server calls it as it calls Bedrock, and it counts the calls
it was asked for, so a row reads back how many embeddings a stretch of typing cost. The rows of
`e2e/search-tiers.e2e.ts` need it and are skipped without it, since a suite whose assertions
count search hits counts the keyword answers Dispatch gives a deployment with no embedder:

```bash
cd packages/dispatch
DISPATCH_E2E_EMBEDDER=fake bun run e2e -- --project=chromium --project=iphone search-tiers
```

The package script `bun run e2e:embedder` builds `@legion/contracts` and the SPA, and then runs `bun run e2e:embedder:run`.
`e2e:embedder:run` sets `DISPATCH_E2E_EMBEDDER=fake` and runs the `search-tiers` rows in the `chromium` project.

`CODEX_BROWSER_HOST_FRAMES`, the absolute path of the evidence a run of `packages/claude-envoy/tests/codex-conversation-kinds.test.ts` wrote with `CODEX_KIND_FRAME_EVIDENCE` (`packages/claude-envoy/README.md`, "Codex conversation frames"), runs the row of `e2e/agent-codex-kinds.e2e.ts` on that host's own frames instead of the committed ones.
The row publishes the evidence's `live` frames one at a time, then answers the reloaded view's replay with its `replay.frames`, each as the host sent it.
It still expects the rows of the committed `conversation-kinds.frames.json`, the file whose SHA-256 the evidence must carry.
Each expected row gets its own soft verdict live and after the reload, an absent row included, with no wait of its own, and the row attaches each phase's verdicts as `codex host frames, live` and `codex host frames, after a reload`.
The run is a proof only when the page's own live socket carried exactly the evidence's frames and then its replay, less Dispatch's `relayedAt` stamp, with no end or refusal of the view, and the page then drew one row of each message it took and no other, with no body waiting for its parse and no uncaught error.
A run short of that, or evidence that does not read, fails with an error that starts `invalid proof`, which is no result of the control.
A merge base's own web runs the row from the head's copy of that spec and of `conversation-kinds.frames.json`:

```bash
cd packages/dispatch
CODEX_BROWSER_HOST_FRAMES="$TMPDIR/merge-base-codex-frames.json" \
  bun run e2e -- e2e/agent-codex-kinds.e2e.ts --project=chromium --workers 1
```

`DISPATCH_E2E_GITHUB_READ_THROUGH_URL=http://127.0.0.1:<port>/graphql` sends the GraphQL read of a GitHub line link's snippet from `e2e/fake-github.ts` to that loopback endpoint, in place of the fixture's `source_files`, and answers the endpoint's status and body.
It is how a run reads real GitHub through the App with the dev sign-in still on: the endpoint, which its runner starts, holds the App's credential, and the read names its repository in its `owner` and `name` variables, so the endpoint can refuse any repository but the one it allows.
The fake forwards no credential, still answers the installation lookup, the token mint and every other route from its fixture, and counts each forwarded read in `GET /__fixture/requests` as it counts its own.
Any other value stops the fake as it starts.

The reset before each row (`resetDatabase`, `e2e/reset.ts`) accounts for every table of the
schema in one of five groups: the tables its list names and every table whose foreign key
reaches one of those, directly or through another such table; the partitioned tables it empties
under ROW EXCLUSIVE, with every partition (`rowLocked`: `meaning_vectors`, whose partitions the
server attaches and indexes concurrently at run time); the store's tables it deletes a
scenario's rows from; the rows it writes back; and the tables it keeps, each with its reason
beside its name (`kept`). A migration that adds a table puts it in one of them: the row of
`e2e/reset.e2e.ts` reads the schema the server migrated and fails naming each table in none, an
empty table included, and counts a partition of a table the reset empties as covered.
The required root, `rowLocked` and kept lists also cover older server builds.
A missing listed table is skipped only when one checked-out migration creates it and `public.schema_migrations` does not record that version.
A later recorded version does not prove that an earlier one ran, since migrations can merge out of order.
An existing listed table is always included, even when its creating version is not recorded.
A missing table whose version is recorded, or whose creator is not unique, still fails with its name.

Search reads `search_items`, which the server's search items worker fills from the live tables on a one-second tick, so a write becomes searchable within about one tick of its commit, not at once.
A row that searches for what it has just written waits for each such item first with `searchable` (`e2e/search.ts`), which polls the keyword search for the item for at most 5 s.
The reset runs before every row by default, as the automatic fixture `freshDatabase`
(`e2e/test.ts`). Three kinds of group run it once instead, each group overriding
`freshDatabase` with no reset and resetting the database once in its `beforeAll`, before its
first row. `e2e/conversation-large.e2e.ts`'s three rows read one issue whose seed takes about a
minute: they are one serial group whose `beforeAll` then seeds. A `describe` block whose rows only
read one seed calls `seedOncePerBlock` (`e2e/block-seed.ts`), which does the same in `default`
mode, so a failed row skips none after it. Each of its rows guards its page (`guardBlockSeed`, on
the shared-corpus guard of `e2e/corpus-guard.ts` that the visual rows use too): a write the page
sends over HTTP, a document socket or the live socket is stopped before it reaches the seed, and
fails the row. `e2e/accessibility.e2e.ts` deals its reading rows into four such blocks, one for
each worker of its target. Each row of these two kinds opens a browser context of its own.
`e2e/task-form.e2e.ts`'s rows are four groups, as its section below says.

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
A run writes its traces and failure shots under `e2e/test-results` (`outputDir` in
`e2e/playwright.config.ts`) and empties that directory when it starts, so a second run in the same
checkout deletes the first one's: give each of two runs that share a checkout its own
`--output <dir>`.

`e2e/task-form.e2e.ts` reads the task-form corpus and near set through the stored-version test
hook, the API's version and block reads, current and past task counts, real quote edits, bodies,
the live editor's plain-text paste and `setMarkdown`, and read-only drawing.
The tree assertions, browser reads, stored reads and evidence helpers live under `e2e/task-form/`.
Its rows run in four groups, one for each Playwright worker: a group's rows run in order in one worker, on one database its `beforeAll` empties once, and read the browser in two pages, each in a signed-in context of its own, which the group's first row that reads a page opens from its own `browser`, so that row's time holds the load.
Each row's fixture is an issue of its own: the row loads it into the priority page's Description with `setMarkdown` from the priority's own text, and opens its version and its paste issue in the issue page by in-app navigation.
The DisplayVersion record's `display_version.tree` is read from the version editor's DOM, including each task's child blocks in order.
Run it against one head-built server and web app in Chromium, after the contracts and web builds:

```bash
cd packages/dispatch
bunx playwright test --config e2e/playwright.config.ts --project=chromium e2e/task-form.e2e.ts
```

Each row attaches `c-task-form` JSON: the fixture's name and bytes, each read's full answer, the
body answers, each published write's refusal or accepted answer and stored tree, and any failed
assertions.
Independent reads continue after an assertion fails; the row then fails with every collected
error, so a parser control records the count and body answers too.
`DISPATCH_TASK_FORM_JOB` and `DISPATCH_TASK_FORM_COMMIT` name the Job and tested commit in those
records (`GITHUB_SHA` supplies the commit where it is set).
`DISPATCH_TASK_FORM_CONTROL` labels a control build's records; unset, it is `head`.
The `task-form control:near:` controls require the form assertion to reject their actual live
readings.
Each row runs four of them, each in a step named for its fixture, in the group's Description page,
from the priority's own text; four to a row because one control once spanned the slow-row band
across runners.
The paste's complete tree is compared with the live-policy tree after only the changes recorded
for that fixture in `task-form-paste.json`; only minted block ids are ignored.
The result names each recorded change and its paste stage, and independent assertions retain
the task states, blocks, words, marks and list starts.
Types whose `creatable_since` exceeds the installed schema version are seeded as stored
Markdown only: the version and its read-only drawing are checked, and live-tree reads are
recorded as unavailable rather than reading the empty live document as the fixture.
Their editor and published-write refusals are asserted against the type's exact refusal text.
Comment, reply and message bodies that hold an ask block must answer `DECISION_BLOCK_IN_BODY`;
the ask-question control keeps its accepted reading.
The ask-block form and `task-before-ask-reconciliation-control` record the hook's exact version 2
and the independent reconciliation's version 3, including both trees and the registry's open
state.
The before-edit snapshot is taken only after that observed reconciliation, so the edit's own
version is counted separately from the background version.
The complete result also includes the writer-comparison report, the progress-upgrade and overlap
records, and the separate browser-parser and Go-parser control Jobs; the attachments alone do
not claim those checks ran.

For a spec you add or change, the [browser test legs](../../../.github/ci-notes/ci-job-targets.md#graph-selection-and-partitioning)
of CI that run its Bazel target must pass at the head to prove the change.

Each spec group target takes its inputs from a build action, `:e2e_<group>_closure`
(`e2e/import-closure.bzl`): the group's specs, their import closure, and what the closure's modules
read by path (`e2e/browser-reads.bzl`), which `e2e/browser-imports.ts` walks over the package's
modules (`:e2e_closure_srcs`) in the tree being built. It resolves each import with TypeScript's
resolver, under the options of the program that holds the module: `e2e/tsconfig.json` or a
program it references. A spec you add, remove or rename, or a module whose imports you change,
needs no file written again. An import of a file outside `:e2e_closure_srcs` fails that build (a
module under `e2e/__tests__/`, or a test file, is not in it), and so does an import whose path is
computed, unless it is inside a callback Playwright runs in the browser (`page.evaluate`,
`evaluateHandle`), whose module the served web build offers.

`bazel build //packages/dispatch:e2e_population` writes `e2e_population.json`, the index of this
suite in the graph: each target that runs a browser spec with its identity tags, its stack, the
Playwright projects it runs and the spec files it runs, and each `e2e/**/*.e2e.ts` file with the
targets that run it or the reason no CI target does.
Every check that counts targets reads it, and `//packages/dispatch:e2e_all` runs every target in
it.
`//packages/dispatch:population_test` fails a spec file that no target runs and no reason covers,
a target that runs no spec, and a target whose projects are not the ones its own runner selects;
the projects come from `_LANE_PROJECTS` and `_STEP_PROJECTS` in `e2e/population.bzl`.
Run `bazel test //packages/dispatch:population_test` to run these checks. `bun run test` does not
run them because only the Bazel target supplies the index.

A SIGTERM stops the stacks this suite starts and no more. A run that holds a stubbed row also
starts Playwright's own `webServer` (`e2e/stub/static-server.ts`), which Playwright stops on a
SIGINT and leaves running on a SIGTERM: measured on playwright 1.64.1, a signalled mixed run
exited 143 with every stack of this suite gone and that static server still serving its fixed
port, so the
next run holding a stubbed row was refused with
`http://127.0.0.1:4319/index.html is already used`. It is Playwright's own leak, not this
suite's - a run of the stubbed layer alone, which installs no signal handler here, leaks the
same server - so `kill` that process, or use a Ctrl-C, which stops everything.

Playwright's UI mode starts the stacks itself. The UI server runs `globalSetup`
when a client connects rather than when it begins listening, so a session
opened on the listening URL starts its own stacks, runs rows against them, and
stops them when the session ends: measured on playwright 1.64.1,
a second Run all in
the one session left no second set of stacks, and closing it left nothing
behind. Every project is in play in such a session, whatever `--project` the
command line held, so it needs all three engines downloaded
(`bun run e2e:install`); with only Chromium, it stops at its `global-setup.ts`
node while the same command line without `--ui` runs green.

To point a session at a stack that is already up instead, start one, apply the
variables it prints, and start the UI in that environment. The file holds the
stack's `DATABASE_URL` with any password it carries, so it is made for you
alone: the subshell creates it under `umask 077` and then runs the harness in
its place, so `$!` is the harness, and a file an earlier run left is removed
first, since an existing file keeps its mode:

```bash
cd packages/dispatch
rm -f exports.sh
(umask 077 && exec bun e2e/harness-up.ts > exports.sh) &
# wait for its last line, `export DISPATCH_E2E_REUSE_SERVERS=1`, then
. ./exports.sh
bunx playwright test --config e2e/playwright.config.ts --ui
```

`kill` that harness when the session ends. `e2e/visual-run.sh` is the same
recipe written as a script, for the container it runs Playwright in. A session
of the stubbed layer alone needs no stack at all, since it addresses none:
`--project=stub --ui` opens as it is.

`bun run e2e:ask-card` builds the contracts and the web app, then runs the Rewrite, Define,
menu and Quote reply specs in Chromium and the iPhone project against the real stack. CI runs
these rows in the full lane's `chromium` and `iphone` projects.
`e2e/ask-card-badge.e2e.ts` checks each surface of `SURFACES` and `ISSUE_PAGE_SURFACES` (`e2e/ask-card.ts`) at 1440 px and on the iPhone project's own screen.
It also runs the reading-pane sequence at exactly 32rem of ask body and the Dashboard sequence at that width with a long stamped asker name inside `NoTooltips`.
On the iPhone project, three more rows run the reading-pane sequence at a 700 px viewport, one each with a 12 px, a 16 px and a 20 px default font.
Each sizes the ask body to exactly 32rem and asks through a session that acts for alice, with a token of its own.
Each checks native touch queries, the 44 px control floors, the long timestamp, and the attribution.
The rewrite badge follows who asked and when, on the timestamp's line, with the same header height and stable card content in every state.
Below 32rem of ask body, kind/state/copy occupy the first line and provenance starts below them, even without a badge.
From 32rem, provenance starts below that first group too wherever one line cannot hold the kind, who asked and when at its least width, the widest state of the badge with its margin, and the label/copy group, each at the size the page draws it.
The touch floor's 44 px boxes do not grow with the font, so they take more of a 32rem body at a small default font than at a large one.
The header chooses its lines before Rewrite, from sizes that no badge state changes, so the choice holds in every state and with the badge's wrapper hidden.
The timestamp's long and short forms still switch at 32rem.
Where who asked at its least width, the time and the widest state of the badge do not fit on one line, the time and the badge take the next line together in every state, before Rewrite too.
Outside `NoTooltips`, the time and badge do not wrap or shrink.
There the name and a session's attribution truncate when the line has insufficient room.
Then only the name's width and the time's horizontal position change.
When the line has enough room, the name and time stay fixed.
Inside `NoTooltips`, the name, its attribution and the time wrap whole, and their line breaks hold the widest badge state's room, so none of them moves.
The header sweeps check these ordered groups geometrically at every sampled width (`e2e/ask-header-reader.ts`, over the readings of `readHeader` in `e2e/ask-header-geometry.ts`).
All requested widths are sampled in one browser call, which sizes the header to each width, reads it there and then restores its original style.
Headers a page draws side by side, each in a card or block of its own, are swept in that one call together (`holdsTogether`): each step sizes every one of them to its next width and reads each, since a header's layout reads its own box's width and no other's.
A range sweep reads the host width separately to set its upper bound.
A step that sizes a card header reads it once the first native rendering step after the sizing has ended - a task queued from that step's animation frame - since its resize observer chooses the lines in that step and draws them before the step ends; the reader waits the same once the styles are back.
With `page.clock` installed, the reader uses Playwright's bound native `requestAnimationFrame` and `setTimeout`, not the clock's callbacks.
Decision-block and record headers use CSS layout and need no frame wait.
Outside `NoTooltips`, the asker/session group stays on one line and only time may add the next provenance line; an extra line cannot hide a reordered group.
The spec measures room before Rewrite and does not use displacement.
It includes the state/copy group and its reserved float.
When the failed badge is hidden, every box returns to its position before Rewrite.
When the badge is shown again, every box returns to its failed-state position.
The badge rows hold the stand-in model's reply until they finish reading the pending badge, then release it and check the result.
`e2e/ask-card-badge-narrow-phone.e2e.ts` holds every part of the top row inside the card on 320 px, 360 px and 390 px phones, and `e2e/ask-card-badge-notooltips.e2e.ts` holds the `NoTooltips` rows.
Run them with `bun run e2e -- --project=chromium --project=iphone e2e/ask-card-badge.e2e.ts e2e/ask-card-badge-narrow-phone.e2e.ts e2e/ask-card-badge-notooltips.e2e.ts`.
`e2e:ask-card:run` does not name them; the full lane runs them.

`e2e/ask-card-define-ends.e2e.ts` checks Define under a model delayed by 40 seconds, model refusals of 429 and 500, a database insert delayed by 45 or 200 seconds, a refused insert, and a second press on the same word 35 seconds into the 200-second hold (check df2038f1, cases a–f and h).
It also checks a model delayed by 20 seconds, past the page's 15-second try, while the database refuses every insert (case i).
It is an untagged general spec, so the full browser lane (`dispatch-browser`) runs it in its desktop Chromium project; `bun run e2e:ask-card` does not run it.
The before-merge proof of check df2038f1 also runs it by name: `bun run e2e:define-ends:run` runs those eight rows over an already-built dashboard, with four isolated stacks and no retries.
Each row asserts the fault's own evidence before the outcome: an answer within 150 seconds of the first press, visible defining words until then, no pending-change card for Define, no send under its key after the answer or the bound, and the case's definition, failure reason, model-call count and stored-row count.
The test measures the actual browser keydown and records page mutations, every keyed send and its answer, the stand-in's actual response and times, and every trigger attempt.
It observes sends until 30 seconds after the popover answers or 210 seconds after the press, whichever comes first, and leaves the page open until held inserts finish or Dispatch cancels them before counting rows.
Trigger evidence uses sequences, including a separate record for a completed sleep, a caught statement cancellation and a refused insert, so a rollback cannot erase the fault's evidence; a statement Dispatch ends without the handler's record is read from the trigger's polls, where the last time the insert was seen sleeping is the lower bound of its end.
Each row writes the timeline to `define-timeline.json` and a screenshot of the page, taken once the observation ends and before the page closes, to `define-result.png`, both in its own output directory (`testInfo.outputPath`).
It attaches both by path, so a passing row keeps them as a failing one does; the timeline includes a loading-only popover or late-change cards when an outcome fails.
The rows use their own timeout and `SLOW(>=2s)` comments because their real fault intervals and observation windows are the behavior under test.

`e2e/model-aid-latency.e2e.ts` measures how soon Rewrite and Define show a person their words, from the key that pressed to the first frame that shows them, on fresh asks whose record is about 13,000 tokens.
Its rows are never retried: three controls, Rewrite with a live asking session that answers its side question once the card shows the rewrite, Rewrite with a session the fake Envoy reads unresponsive, and Define.
One control holds every read that can carry the words back by the bar and 5 s more, and passes only when its press shows its words and misses that bar; one draws words into a hidden element and shows them 400 ms later, and passes only when the measure counts them from the frame that shows them; one runs the live-session row with a first Rewrite whose stand-in answer stalls past its 2 s limit, and passes only when that press is recorded as timed out and the row measures the next one (it needs the stand-in, so it is skipped with a model group of the caller's own).
Each row presses `MODEL_AID_PRESSES` times (3 unless set), prints each press's first-word and whole-answer milliseconds, its outcome, and the p50 and p90 of the presses that showed words, and fails on any failed press; a press that shows nothing within its 90 s limit is recorded as timed out, the row goes on to its other presses, and the press counts as failed.
With the stand-in model the stand-in must get each press's call within 1,000 ms of the press, and the page draw its words within 1,000 ms of the stand-in's reply, so a run that waits before its model call fails as one that draws late does; with a model group of the caller's own (`DISPATCH_REWRITE_DEFINE_MODEL_*`, which `e2e/run-server.sh` passes to the server) each row must meet its aid's bars, a first-word p90 of at most 15 s for Rewrite and a whole-answer p90 of at most 20 s for both.
Run it from this package with `bun run build:contracts && bun run build:web:test && bunx playwright test --config e2e/playwright.config.ts --project=chromium e2e/model-aid-latency.e2e.ts`, with the model group's variables and `MODEL_AID_PRESSES=10` for the real model.
`e2e/model-aid-latency-lib.ts` holds the parts another latency file of a model aid reuses: the page's stamps of one press (`armPress`, `pressEnded`), read at each animation frame from before the press, where text in a hidden element or one of no size is not shown; the p50 and p90 of the shown presses (`figuresOf`); the table it prints (`reportFigures`); the bars a row missed (`barsMissed`); and the control's hold (`delayWordReads`).

The ask card's 25 pictures (check e9277b51) are one row of
`e2e/ask-card-pictures.e2e.ts`, which runs only where the command names its
project: `bun run e2e -- --project=ask-card-pictures`. It seeds the demo's
fixture text (`e2e/ask-card-fixtures.ts`) through the stack's server, with the
stand-in model, and writes each picture under the row's output directory. With
`DISPATCH_E2E_ASK_CARD_DEMO` naming a directory of the demo's pictures it lays
each beside the demo's with its share of changed pixels
(`bunx pixelmatch@5.3.0`), and
`bun e2e/tools/ask-card-pictures-diff.ts <built> <demo> <out>` does the same for
pictures taken elsewhere. The pictures are drawn in Inter, as the demo's were,
and the app asks for the family `Inter`. On a machine that lacks it, point
Chromium's fontconfig (`FONTCONFIG_FILE`) at a file that adds Inter 4.1's
`InterVariable.ttf` (from `Inter-4.1.zip`, the release
`web/src/fonts/inter/subset.sh` pins) and maps the family `Inter` onto
`Inter Variable`, the name that file gives itself; without that mapping
Chromium draws every screen in a fallback, and each picture differs from the
demo's in every line of text.

`bun e2e/tools/carry-timing.ts` times the structural carry of `@legion/proof-editor` in headless Chromium.
Its page side is `packages/proof-editor/tests/carry-timing-page.ts`, whose path (`CARRY_TIMING_PAGE`) and type (`CarryTimingPage`) it takes from `@legion/proof-editor/testing`, and which it bundles in memory with `Bun.build`.
It times one full alignment at the alignment's size bound (999 by 999 and 9 by 99,999 tokens), the band's attempts up to its cell limit (1,000 by 1,000 and 600 by 1,800 tokens of two independent random texts), and `explainLogged` alone on an item of 999 letters, one of which the page deleted deliberately beside an equal one, so it places that letter by the unique embedding of the copy into the item's 999 members (1,000,000 entries), 15 times each after a run it does not time.
It times three whole `planCarry` cases 7 times each, every run building its documents anew:
that 999-letter item, which the planner aligns by its whole table (999,000 entries) before the embedding;
the fallback on a 1,048,000-character item, the largest a server write makes, where the page typed `KEPT`;
and the same fallback where the page typed 1,000 letters under the authorship mark, each of which the plan looks for among the update's spare characters.
On the head's page alone, since c04d7c22's page reads no frame's delete set, it times one more whole `planCarry`, 15 times after a run it does not time: the plan of a reconnect's answer in one frame that brings 60,000 structs of another writer beside the replacement of an item of the page's 100 letters and `KEPT`, which asks that frame's delete set at the item's tokens and pairs the collected copy of the page's last letter.
That case is held to an alignment's gate, its decode of the delete set included, and in a paired run to that gate scaled by the ratio of the `explainLogged` case's whole `planCarry` on the 999-letter item, the one whole plan both pages time that aligns.
Its control, the same plan with the delete set decoded again at each token it asks about, timed 3 times, must be over the case's gate, so the case shows that the set is read once for the frame.
It runs only in a builds-linux Job of the class its gates are set for (gVisor, 4 CPUs requested and 8 as the limit, 8 GiB, the Chromium of `@playwright/test` 1.64), never in CI or an issue pod, where the load of other work would read as the carry's.
The Job's spot class makes several types of node, such as e2-highmem, on which one timing Job read the same code about twice as slow as on e2-standard, and GKE's admission on the build workers refuses the node selectors that would tell them apart (`node.kubernetes.io/instance-type`, and `cloud.google.com/machine-family` beside a custom compute class, as the running-heavy-jobs skill's `references/admission.md` states; that label reads `e2` on both e2 kinds of node).
So the Job hands the tool its pod's node name, and its container's CPU request and limit in millicores, through the downward API, in its container's `env`:

```yaml
env:
  - name: CARRY_TIMING_NODE
    valueFrom: { fieldRef: { fieldPath: spec.nodeName } }
  - name: CARRY_TIMING_CPU_REQUEST
    valueFrom: { resourceFieldRef: { resource: requests.cpu, divisor: 1m } }
  - name: CARRY_TIMING_CPU_LIMIT
    valueFrom: { resourceFieldRef: { resource: limits.cpu, divisor: 1m } }
```

The tool reads the machine type from the node's name, which holds as much of it as fits for a node of a pool GKE made itself (`gk3-<cluster>-nap-e2-standard--<hash>-<suffix>`; a c2d-highcpu-112 reads `c2d-highcp` and a c2d-highcpu-56 `c2d-highcpu`), and reads `unknown` from any other name, such as a node of a pool with hashed names (`gk3-<cluster>-nap-<hash>-<suffix>`) or no name at all.
It times only in the pod and browser the e2 gates were measured in, since more cores hide a slowdown that garbage collection causes: a machine type that is no shared-core type (e2-micro, e2-small, e2-medium, f1-micro or g1-small), a CPU request and limit of 4000 and 8000 millicores, an x64 process (`process.arch`), and a Chromium that sees 8 cores (`navigator.hardwareConcurrency`, read in every pass, so a run that breaks it stops after its first pass).
It holds what the Job states to what the pod can read itself: the limit to the quota the pod's cgroup enforces (cgroup v2's `cpu.max`, else cgroup v1's `cpu.cfs_quota_us` over `cpu.cfs_period_us`; neither readable is a refusal), and the type the node's name holds to the machine type the metadata server names (`instance/machine-type` at 169.254.169.254, asked with `Metadata-Flavor: Google` straight to that address, past any proxy `HTTP_PROXY` names), which must begin with the name's type and be no shared-core type.
Where the metadata server names no machine type within 2 s of the request, whatever its connection does meanwhile (a server that trickles its answer, an address that drops packets), the run goes on with the name alone and records the type as unverified.
Otherwise it prints `CARRY-TIMING not run: <reason>` on stderr and exits 2, and the Job's run is no c-limits result; these conditions hold on e2-standard as on every other type.
A timing result recorded from a run carries the Job's manifest, which shows `spec.nodeName` and the downward API's `resourceFieldRef` entries the tool read; one whose line marks the type unverified also carries the node's `node.kubernetes.io/instance-type` label, read with `kubectl get node <name> -o json` at the time of the run.

Only where the node's name reads exactly e2-standard and the metadata server confirms an e2-standard machine type does the tool time the page once and hold each case to Verification's gates: 50 ms for the median of each alignment, band and embedding case, 1,000 ms for each whole `planCarry`'s, and 1.5 times that for the slowest run.
The spot class ranks e2 last of its machine families, so it seldom makes an e2-standard node.
On any other node, an e2-standard name the metadata server does not confirm, a cut name or `unknown` included, the run is paired: the tool also times c04d7c22's page, the file `CARRY_TIMING_BASELINE` names, against gates that are never looser than the fixed ones.
Before it times anything there, it checks that the file is that commit's page (`baselineProvenance`): `git rev-parse --show-toplevel HEAD`, run from the file's directory, finds a checkout at c04d7c22 (`C04D_COMMIT`), `git status --porcelain -- packages/proof-editor` prints nothing there, `git ls-files -v -- packages/proof-editor` marks no entry assume-unchanged (a lower-case tag) or skip-worktree (`S`), whose edits `git status` does not read, and the file's real path is that checkout's `packages/proof-editor/tests/carry-timing-page.ts`.
It then bundles that real path, not the name it was given, so a link retargeted after the check does not change what it times.
With no file named, or one that fails the check, such as the head's own page or a checkout that failed and left the head's tree, it times nothing: it prints `CARRY-TIMING not run: …` on stderr and exits 2.
It runs `PASSES` passes, each timing every case of c04d7c22's page and of the head's in turn, c04d7c22's first on odd passes, in a fresh Chromium for each page.
Each case's ratio is c04d7c22's median there over its median on e2-standard (`C04D_E2_MEDIANS`, from the Job its comment names), at most 1 (`RATIO_CAP`), since the budget is e2-standard's.
The head's median of its per-pass medians is held to the e2 gate times the ratio from c04d7c22's median of its per-pass medians, and each pass's slowest run to the e2 slowest gate times that pass's own ratio, so a pass that load slowed, which slows c04d7c22 too, gets its own gate.
So the head passes where its time, against c04d7c22's on the same node, fits the margin c04d7c22 had on e2-standard, a rule that asks nothing of the node's type.
Where c04d7c22's median of a case over the passes is over that case's e2-standard gate, or its slowest run of a case in a pass is over that pass's slowest gate (1.5 times the e2-standard gate, scaled by the pass's ratio), the node is too slow to judge: the run judges nothing, prints `CARRY-TIMING not run: <node type> is too slow to judge: …`, naming each such case with c04d7c22's median and the gate, or the pass, its slowest run and that pass's gate, and exits 2, so the Job's run is no c-limits result.
Otherwise it prints one line, `CARRY-TIMING <json>`, with each case's sizes, gates and ratio, c04d7c22's medians on the node and on e2-standard, each of the head's passes with its runs, its median and its slowest run, the collected-answer case (`collected`) the same way with the case whose ratio it takes (`ratio_of`) and its control's median and runs, c04d7c22's page by its real path and commit (`baseline`), c04d7c22's runs, the order of the passes, the node's name, type (the metadata server's machine type, else the name's, `type_verified` saying which), cores, CPU request and limit and architecture (`node`), the browser and its version, `navigator.hardwareConcurrency` and the user agent.
It exits 1 naming each gate a case is over, and a control that is not over its case's gate, with the node's type and whether it is unverified, and 0 otherwise; it writes nothing.

To run it on a node other than e2-standard, the Job checks out c04d7c22 beside the head, installs both, and sets `CARRY_TIMING_BASELINE` to that checkout's `packages/proof-editor/tests/carry-timing-page.ts`.

`packages/proof-editor/tests/second-case-at-main.test.ts` holds main's result in six examples, the five of the carry's second case and the one of its sixth case, which the c-limits check runs at the merge base.
Its rows run only where `PROOF_EDITOR_MERGE_BASE` is set and the package has no `src/structural-carry.ts`, the carry's module, which the merge base lacks; at the head they skip, with the variable set or not.
To run them, lay the head's copy of that file and of `tests/ygo-answer.ts` over a checkout of the merge base and install it:

```bash
# From the repository root of the head's checkout; BASE is the PR's merge-base commit and BASE_CHECKOUT a new directory.
git worktree add --detach "$BASE_CHECKOUT" "$BASE"
cp packages/proof-editor/tests/second-case-at-main.test.ts packages/proof-editor/tests/ygo-answer.ts "$BASE_CHECKOUT/packages/proof-editor/tests/"
(cd "$BASE_CHECKOUT" && bun install --frozen-lockfile)
(cd "$BASE_CHECKOUT/packages/proof-editor" && PROOF_EDITOR_MERGE_BASE="$BASE" bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline tests/second-case-at-main.test.ts)
```

Playwright's own `--workers <n>` runs the suite in parallel, and the config's
default is 1. `e2e/global-setup.ts` starts one stack
per worker before the first row. A stack is a whole harness of its own — a
Dispatch server, the three fakes, the plain-HTTP proxy, a file-store bucket and
ports the OS chose — and a Postgres of its own, because `e2e/reset.ts` empties
its stack's database before every row by default. A worker finds its stack by
`TEST_PARALLEL_INDEX`, which Playwright gives it and a restarted worker keeps;
`e2e/harness-ports.ts` resolves it against the `DISPATCH_E2E_STACKS` manifest
the hook wrote, for the ports and for psql's database alike.

A stack's Postgres comes from one of two variables, and a run of more than one
stack that sets neither is refused. On a machine with Docker and no Postgres
binaries, `DISPATCH_E2E_PG_IMAGE` is a `docker run` of the image digest you
name. dispatch-browser.yaml's visual, multiprocess and embedder jobs, and the
Playwright targets that ci.yaml's test-x86_64 legs run on the host, also use
it because they run on the runner. On a machine
with a Postgres installation and no Docker, such as an issue pod or CI's shard
and alone jobs, which run in a container carrying PostgreSQL 18 with `vector`,
`DISPATCH_E2E_PG_BIN` is a directory holding `initdb` and `pg_ctl`.
Each stack's data lives in its own `worker-<i>` directory under the run's own
temporary directory and goes with the run. Either way the server runs with
crash safety off (`fsync`, `full_page_writes`, `synchronous_commit`), so no
commit waits for the disk: a database you name in `DATABASE_URL` keeps its
own settings, and where its commits wait for a disk that stalls, a write a
closed page left in flight can hold a table past the reset's 5 s.

A Firefox that a worker launches makes its profile on `/dev/shm` where that is
a writable tmpfs with 256 MiB free, else in `$TMPDIR` as before, for the same
disk (e2e/browser-profiles.ts says why).

```bash
cd packages/dispatch
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  bun run e2e -- --workers 4
```

`DISPATCH_E2E_PG_STALL_DIR`, an absolute directory that is empty or does not
exist yet, makes either provider build `e2e/fsync-stall.c` into it with `cc`
and start the server with that library preloaded: while `stalled` exists in the
directory, every `fsync` and `fdatasync` of the server waits, as on a disk that
has stopped answering. The harness makes the directory readable by every user
and mounts all of it into a container, so it refuses one that holds anything
but an earlier build's files, and one whose path holds any whitespace or a
colon: the loader's `LD_PRELOAD` splits on a space and a colon.
`e2e/read-marker-disk-stall.multiprocess.e2e.ts` stalls it so. Without the
variable it is skipped, in an agent's shell too, which sets `CI`; on GitHub
Actions (`GITHUB_ACTIONS=true`) it fails naming the variable
(`e2e/disk-stall.ts`). A server you start yourself, one a run reaches
through `DATABASE_URL`, takes part once you build the library for it, since
the harness builds it only for a server it starts:

```bash
cd packages/dispatch
cc -shared -fPIC -O2 -o <dir>/fsync-stall.so e2e/fsync-stall.c
```

Start that server with `LD_PRELOAD=<dir>/fsync-stall.so` and
`PG_STALL_FILE=<dir>/stalled` in its environment, where it sees `<dir>` at the
same path, and make the directory and the library readable by the user the
server runs as (a container's `postgres`, for instance), or its loader skips
the library with a warning. The run then sets `DISPATCH_E2E_PG_STALL_DIR=<dir>`
beside `DATABASE_URL`, so the row stalls the disk through the same file. As it
stalls the disk, the row reads on the server, as the superuser the suite
connects as, that the stall holds it: a `wal_sync_method` of `fsync` or
`fdatasync`, that very call made by the server (`COPY ... TO PROGRAM` of
`timeout 1 sync --data /dev/null` for `fdatasync`, `sync /dev/null` for
`fsync`, so `timeout` and coreutils `sync` must be on the server's `PATH`)
going through before the stall and waiting during it, and `<dir>`'s library in
its memory map. A server short of any of them fails the row, naming what it
lacks.

A run of more than one worker is one stack per worker, each with a Postgres, a
file-store bucket, ports and, in a bus run, a bus of its own, so six variables
that name one of those are refused before anything starts:

- `DATABASE_URL`, because each stack runs its own Postgres, whose URL the
  harness hands its servers and its psql,
- `DISPATCH_E2E_NATS_URLS`, because each stack of a bus run runs its own
  JetStream server, whose stream and buckets that stack's server and fake
  listener read, so one bus would hand every stack's listener the other
  stacks' frames,
- `PLAYWRIGHT_BASE_URL`, because a deployed run has one server every stack
  would share,
- `DISPATCH_E2E_REUSE_SERVERS`, because the servers a person started are one
  set,
- `DISPATCH_E2E_PROCESSES=2`, because two-process mode is two servers on one
  stack's database,
- any harness port you set yourself, because a port is one listener's.

Run instead a Postgres provider with those six unset: `DISPATCH_E2E_PG_BIN`, a
directory holding `initdb` and `pg_ctl`, or `DISPATCH_E2E_PG_IMAGE`, each of
which is a Postgres per stack. The other way is one worker, which the config
defaults to and the one case that takes a `DATABASE_URL`.
`e2e/global-setup.ts` refuses the run before it starts anything, naming the
variable and the reason, so you meet a sentence rather than an `EADDRINUSE`.
The refusal is the harness's own rule, not one caller's habit: a run of more
than one worker meets it however you started it, because one stack owns each of
the six. CI's shard leg sets `DISPATCH_E2E_PG_BIN` and none of the six, so
the rule reaches no job of this repository and only a run by hand.

Every other mode runs on the default one worker, and so one stack: the deployed
run, two-process mode,
a run against servers you started (`DISPATCH_E2E_REUSE_SERVERS=1`) and
`bun run dispatch:local`. `e2e/harness-pool.ts` and `e2e/harness-ports.ts` hold the whole model.

`e2e/run-server.sh` on its own is the server for a shell caller: with
`DATABASE_URL`, `FAKE_ENVOY_PORT`, `FAKE_GITHUB_PORT` and the broker switch's
input (`FAKE_BROKER_PORT`, or an empty `DISPATCH_E2E_AGENT_SECRETS_URL`) set and
`DISPATCH_E2E_PORT` unset, it writes
`msg="dispatch: listening" addr=127.0.0.1:<port>` to stderr once the server
serves; read the port from that line. `$!` of a backgrounded run is the server's
pid. A caller that needs the port before the server starts (the broker docs rig
names it in the broker's settings) starts `scripts/e2e/lib/held-port.py keep`
first and sets `DISPATCH_E2E_LISTEN_FROM` to the keeper's unix socket: the
server serves on the keeper's port.

Two-process mode runs two Dispatch servers against the one database, behind a round-robin proxy, the way a rolling release serves a browser from two builds at once:

```bash
cd packages/dispatch
DATABASE_URL='postgres://127.0.0.1:55432/dispatch_<issue>?user=postgres&password=dispatch&sslmode=disable' \
  bun run e2e:multiprocess
```

CI's multiprocess job runs it on the harness's own Postgres instead, with the disk stall the read-mark row needs, which a run by hand can do the same way:

```bash
cd packages/dispatch
DISPATCH_E2E_PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6 \
  DISPATCH_E2E_PG_STALL_DIR="$(mktemp -d)" bun run e2e:multiprocess
```

The Bazel target `//packages/dispatch:e2e_multiprocess` keeps the image when the
job names it. Otherwise, if no provider is named, it sets `DISPATCH_E2E_PG_BIN`
to the bin directory of the declared PostgreSQL tool. That directory must
provide `initdb`, `pg_ctl`, `psql`, `pg_dump` and `pg_restore`. The
previous-release preparation and Playwright output paths are the same for both
providers.

It builds the contracts and the dashboard (`web/dist`), then runs Playwright with `DISPATCH_E2E_PROCESSES=2`.
`bun run e2e:multiprocess:run` is that last part alone, over a dashboard that is already built, which CI's Bazel browser targets run over `//packages/dispatch:web_dist`, the dist they name in `DISPATCH_E2E_WEB_DIST`.
The run is: Dispatch A on `DISPATCH_E2E_PORT_A` serving this tree's web dist (`DISPATCH_E2E_WEB_DIST`, else `web/dist`), Dispatch B on `DISPATCH_E2E_PORT_B` serving `DISPATCH_E2E_WEB_DIST_B` (A's dist where it is unset), and `e2e/round-robin-proxy.ts` on `DISPATCH_E2E_PORT`, which alternates requests and websockets between them.
As every harness port, each is used as given when set and chosen by the OS when unset.
The proxy starts before the servers, since both serve its origin, so A's and B's ports are held first (a `held-port.py keep` each) and each server serves on its keeper's port.
Both servers sign cookies with one key the run generates, so a person stays signed in whichever answers.
`DISPATCH_E2E_SERVER_BIN` runs a prebuilt `envoy-dispatch` instead of the one `run-server.sh` builds from this checkout, and `DISPATCH_E2E_BINARY_B` gives Dispatch B one of its own (the harness hands it on as B's `DISPATCH_E2E_SERVER_BIN`), so a run can put two builds of the server against the one database.
`scripts/e2e/dispatch-two-builds.sh` and the cross-build spec below are the proofs that use it.
It runs the `*.multiprocess.e2e.ts` specs but the sign-in spec below, in Chromium, which the default run leaves out; arguments after `--` reach Playwright (`bun run e2e:multiprocess -- <name>.multiprocess.e2e.ts`).
Of those, `e2e/two-builds.multiprocess.e2e.ts` runs only in a run that names a B of its own, with `DISPATCH_E2E_WEB_DIST_B` or `DISPATCH_E2E_BINARY_B`, the way the sign-in spec runs only under `oidc`: without one, B serves A's dist, and there is no pair to test.
`e2e/concurrent-witness.multiprocess.e2e.ts` runs only in a run that names it, with `DISPATCH_E2E_TWO_PROCESS_WITNESS=1`, or in witness mode (`DISPATCH_E2E_WITNESS=1`): CI runs its rows in a job of their own ("The Playwright configuration", the paragraph of `twoProcessWitnessSpecs`).
The same-build dashboard shards run `e2e/newer-content.multiprocess.e2e.ts` and `e2e/rum.multiprocess.e2e.ts` against each process.
The first checks that a page refuses to replace a document containing a newer element and leaves its stored tree and update head unchanged. The second checks that each server forwards the Inbox view to the loopback browser-monitoring intake and returns its receipt.
A spec pins a request to one process with the `X-Dispatch-E2E-Process: a|b` header or a whole browser context with the `dispatch-e2e-process` cookie, or splits a context with the `dispatch-e2e-page` and `dispatch-e2e-api` cookies (its page from one process, its API, sockets and `/auth` from the other).
It reads which process served what from the proxy's `/_proxy/requests` and `/_proxy/sockets`; `e2e/harness-processes.ts` and `e2e/round-robin-proxy.ts` hold the whole contract.
Each relayed HTTP response also carries `X-Dispatch-E2E-Response`: JSON containing its `process`, upstream `origin` and unique request `id`.
That id appears on the matching `/_proxy/requests` entry.
The proxy sets this test-only header after the upstream answers; neither a proxy-owned response nor an unreachable upstream gets one.
A row that must read every Dispatch answer whole, also one the browser drops unread, arms the proxy's answer capture (`POST /_proxy/answers/start`), reads it from `GET /_proxy/answers` and disarms it when it ends (`POST /_proxy/answers/stop`): the token scans of `e2e/github-account-link.multiprocess.e2e.ts` do, since the GitHub link's relay page leaves without reading the completion's answer.
While armed, the proxy answers each request only once its upstream has ended the answer, so an event stream does not stream; each answer it captures carries the same header, and its record the same `id`.
A row stops, kills and starts one process through its stack's control: `stopProcess`, `killProcess`, `startProcess` and `restoreProcesses` (`e2e/process-control.ts`) call the control server the harness pool runs beside each stack (`e2e/harness-pool.ts`), at `POST /stop/{a|b}`, `/kill/{a|b}`, `/start/{a|b}` and `/restore`.
While a process is stopped, the proxy sends every request and websocket meant for it to the one still serving, as a load balancer does for a pod that has gone.
`startProcess` can start a process on another web dist (the `/start` body's `webDist`) or on another envoy-dispatch (its `binary`, which run-server.sh runs as `DISPATCH_E2E_SERVER_BIN`), each an absolute path.
It can also start a process with its own `settleDelayMs`, a whole number of milliseconds from 1 to 9223372036854 (the longest whole-millisecond Go duration).
The harness passes it to run-server.sh as `DISPATCH_TEST_SETTLE_DELAY`, overriding the run's delay (250ms by default), so a row can keep that process's settlement from storing what its rooms hold: with `holdPersistenceOn` (`e2e/process-hooks.ts`), a long delay keeps that process's updates unstored.
That holds only while a page stays connected to the room: when the room's last page leaves, the server runs the room's armed settlement at once (`settleLastPeer`, which `packages/envoy/internal/dispatch/docs/service.go` sets as ygo's `OnLastPeer` and `websocket.go` defines), whatever the hold and the delay say.
The reset before each row (`resetDatabase`, `e2e/reset.ts`) restores both processes with the builds and settle delays the run gave them, so a row that failed leaves the next row the run's own pair.
`stopProcess` sends SIGTERM, and SIGKILL 10 s later if the process still runs, and lets in-flight answers drain, so the server stores what it holds; `killProcess` uses `POST /kill/{a|b}`, marks the exit as expected, sends SIGKILL to that exact process group and waits for its exit without draining, as a crash ends a process, so a row can end a process before it stores an edit it applied and relayed.
Both tell the proxy to route around the process before signaling it, and both leave its kept socket available for `startProcess` or the next reset's restore.
A SIGKILLed process runs no deregister, so its registry row would stay for the prune loop's ten minutes; a row that kills a process deletes its registry rows as its own deregister would, so the next multiprocess row finds two registered live processes: `deregisterKilledProcess` (`e2e/process-control.ts`) names the killed process from its last registration line, and the Define row's `forgetKilledProcess` (`e2e/define-faults.ts`) from the heartbeat that stopped.
`e2e/define-lost-answer.multiprocess.e2e.ts` pins the browser to A with `dispatch-e2e-process`, holds the committed Define's answer in a `request_keys` update trigger, proves the row committed without answering, kills A, drops the trigger and requires B to return that definition without another model call (check df2038f1, case g), then starts A again.
The full lane's multiprocess job runs it with the other `*.multiprocess.e2e.ts` specs, and the before-merge proof of check df2038f1 also runs it by name over an already-built dashboard: `bun run e2e:multiprocess:run -- --project=chromium --workers=1 --retries=0 define-lost-answer.multiprocess`.
It writes and attaches the same timeline and final page screenshot, and observes the same 150-second answer bound and post-answer send window, as the one-process rows.
The harness also copies each server's output, every restart appended, to `dispatch-a.log` and `dispatch-b.log` in the directory the stack record names as `DISPATCH_E2E_PROCESS_LOG_DIR`, beside wherever the output goes; `processLogLines(target)` reads one process's lines, so a row asserts what that process logged.
The proxy sends every `/_test/` request to both processes and answers with A's, so a row that reads one process's room or holds one process's appends calls that process's test hook at its own port with the dashboard's `Host` (`e2e/process-hooks.ts`: `yjsStateOn`, `holdPersistenceOn`, `injectOutsideSchemaOn`, `processRequest`).
`e2e/ordinary-edits-checked.multiprocess.e2e.ts` checks two concurrent body-row deletions both through test hooks and through document sockets. Its socket row restarts both processes, then on each reads the yjs-state store (which holds the merge though it is outside the schema) and the API text, so it reads the merge that stays applied without a separate build of main.
Any `DISPATCH_E2E_PROCESSES` other than `1`, `2` or unset is refused.

A B of its own comes from `packages/envoy/scripts/build-dispatch-build.sh`, which builds a release of this repository into one directory: the server as `envoy-dispatch`, its web dist as `web/`, and the commit it built as `COMMIT`.
`--previous-release` builds the newest `legion-envoy-v*` release in the history of `git merge-base HEAD origin/main`, which is CI's B, and `--commit <sha|tag>` builds any release from `legion-envoy-v30.11.0` on.
It reads `origin/main` and the release tags, which a clone may have to fetch first, from the repository root:

```bash
git fetch origin '+refs/heads/main:refs/remotes/origin/main' '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'
packages/envoy/scripts/build-dispatch-build.sh --previous-release --out "$TMPDIR/dispatch-previous"
```

`e2e/live-socket.e2e.ts` also exercises a real historical web bundle that predates build attribution.
The pinned commit, `03f954138111f057bddf7dec881eeadbc4a57966`, opens `/ws/live` without `web_build`.
Set `DISPATCH_E2E_LEGACY_WEB_DIST=<dir>/web` (with sibling `COMMIT` holding that commit SHA) to reuse a prebuilt web dist built with `packages/envoy/scripts/build-dispatch-build.sh --web-only --commit 03f954138111f057bddf7dec881eeadbc4a57966 --out <dir>`.
For a manual prebuild on a shallow checkout, first fetch that SHA into a scratch bare repository with `git -C <git-dir> fetch --depth=1 --no-tags https://github.com/cybermonklabs/legion.git 03f954138111f057bddf7dec881eeadbc4a57966`, then add `--repo <git-dir>` to the build command.
`--repo` requires `--web-only` and bypasses the ancestor-of-`HEAD` check.
`COMMIT` marks a complete build in the requested mode; a full build can supply web-only output, but a full request refuses a web-only directory.
When unset, `e2e/legacy-web-dist.ts` reuses or builds it under `$TMPDIR` with `--web-only` (fetching that commit from the public repository into a private scratch repository under `$TMPDIR` on a shallow checkout).

To run one build's page against another build's server, give B the whole build, as e2e/cross-build-run.sh does for //packages/dispatch:e2e_cross_build_previous in ci.yaml's test-x86_64 legs:

```bash
DISPATCH_E2E_BINARY_B=<dir>/envoy-dispatch DISPATCH_E2E_WEB_DIST_B=<dir>/web \
  bun run e2e:multiprocess -- cross-build.multiprocess
```

B then runs that envoy-dispatch and serves that web dist (both paths absolute or from `packages/envoy`).
That build must be `legion-envoy-v30.11.0` or later, which `build-dispatch-build.sh` refuses to go below: it writes the default assignee every project needs since migration `20261111210103`, it serves on the port the harness holds for it, as A does, and signs cookies with the run's shared key, so no run names a port for B and the run's global setup checks it like any other B.
`e2e/cross-build.multiprocess.e2e.ts` splits each browser context, its page from one build and its API, sockets and `/auth` from the other.
It refuses a `DISPATCH_E2E_WEB_DIST_B` other than A's dist without `DISPATCH_E2E_BINARY_B`, since it reads a page of B only from the build beside that binary.
The two cross-build targets run it on the machine's own network, as every run does: each Chromium of the run preloads `e2e/chromium-netlink.c` (`projects`, "The Playwright configuration"), so a container that starts or stops elsewhere on the machine fails none of the pages' requests with `net::ERR_NETWORK_CHANGED`, and no page reloads itself under a row.

The two-builds rows take B's web dist alone, served by this tree's server, as CI's multiprocess job gives them the previous release's:

```bash
DISPATCH_E2E_WEB_DIST_B=<dir>/web bun run e2e:multiprocess -- two-builds.multiprocess
```

Before any row, the spec reads the pair file by file (`e2e/two-builds-pair.ts`) and says what it is, in the log and in an annotation of each row.
It is one build where B's web dist holds the same files with the same bytes as A's, and two builds otherwise, with each direction's witnesses: the lazily loaded files only the outgoing build of a roll holds.
The walk and focus rows run either kind.
The roll rows stop every process of one build under a tab of that build, and the tab then loads each of its lazy files from the process left.
A direction with no witness cannot show that the survivor answered the outgoing build's own files, so where the pair lacks one either way, the retention rows run the roll again with B serving the newest earlier release that holds witnesses both ways with A.
`bun e2e/tools/retention-pair.ts --a <A's web dist> --b <B's web dist> --out <dir>` finds that release.
It prints the pair's verdict, and where a retention pair is needed it builds the release tags newest first with `build-dispatch-build.sh` until one qualifies.
Its last line is that build's directory, or empty where none is needed, and its header holds the rest of its contract.
`DISPATCH_E2E_RETENTION_BUILD` names a directory the tool took, as CI's multiprocess job sets it; where it is unset, the retention rows run the tool themselves, into a directory of the run's own.

The walk rows also check browser RUM where the run serves it.
While B runs this tree's server (no `DISPATCH_E2E_BINARY_B`), the harness gives both servers fixture RUM settings that forward to the loopback round-robin proxy's `POST /api/v2/rum` receiver, never Datadog.
On each walk whose page build loads the RUM SDK (A's always, B's once its release holds the SDK's chunk), the walk waits for the real SDK to start the Inbox view, triggers a flush while the page is still open, and checks that its own Dispatch returned the receiver's acknowledgement for that view.
The receiver refuses a direct browser POST.
The harness does not enable RUM for the OIDC sign-in test or when B runs a release's server binary.

`DISPATCH_E2E_SIGNIN=oidc` signs people in as a deployment does instead of through dev sign-in:
the harness also starts `packages/envoy/cmd/dev-oidc-issuer` (`e2e/run-signin-issuer.sh`), and
both servers take it as their sign-in issuer, under one `DISPATCH_SIGNING_KEY` per run. Only
`e2e/signin.multiprocess.e2e.ts` and the verified GitHub specs run then.
The sign-in spec starts a sign-in at `/auth/start` on Dispatch A and completes it at `/auth/callback` on B.
The command names it alone, since the verified GitHub specs also need the inputs of [The verified GitHub profile](#the-verified-github-profile):

```bash
DATABASE_URL='postgres://127.0.0.1:55432/dispatch_<issue>?user=postgres&password=dispatch&sslmode=disable' \
  DISPATCH_E2E_SIGNIN=oidc bun run e2e:multiprocess e2e/signin.multiprocess.e2e.ts
```

It needs `DISPATCH_E2E_PROCESSES=2`, which `e2e:multiprocess:run` sets and `e2e:multiprocess`
reaches through it; any value other than `oidc` or unset is refused.

The Inbox tests compute their expected order with `sortedIds` (`e2e/inbox-view.ts`).
It compares server timestamps with `newestTimeFirst` (`web/src/lib/timestamps.ts`), not as text.
The server writes them through Go's `time.RFC3339Nano`, which drops a fraction's trailing zeros, so as text `…00.12Z` sorts after the later `…00.123456Z`.
`e2e/__tests__/inbox-view-order.test.ts` holds that case.

The rows `k-one-row`, `k-bar` and `k-no-growth` of `e2e/table-controls.stub.e2e.ts` each attach `table-controls coverage`: a JSON record of every check the row completed, each by its page, its size, the state or act it read, and the check (`e2e/table-controls-coverage.ts`).
`k-one-row` and `k-no-growth` open each page once at each size for the checks they make on it, `k-one-row` reading the header line of the Inbox and of its drawer on that visit, but where a state needs a table or a page of its own: both choose the priorities page's two fault tabs in that page, as a press on a tab does, and `k-no-growth` reads the priority page under two narrowings, a word in its search box and its Unclaimed flag, each with its own acts on a page opened afresh.
A narrowing a page keeps in its address goes on in the page the row holds (`navigateInApp`), as the page's own picks write it, and the Inbox drawer's six are picked at one opening of its Filter panel.
`e2e/__tests__/fixtures/table-controls-base-inventory.tsv` lists the checks those rows ran in `stub` and `stub-phone` at the commit its header names, read from that commit's code, with a fork wherever the page decides which checks follow: the bar's layout, narrow under 640 px, and whether its chips line draws a `+N more`.
Where that code read a page in two passes, the row reads it once and makes the checks of both: on a page read once, a base check of the second pass that reads what a check of the first just read is kept with its message and its tuple, and it passes whenever that check passes.
`bun e2e/tools/check-table-controls-coverage.ts <report.json>`, run from this package, compares the records of a Playwright JSON report of those rows in both projects with the inventory, prints each problem, each tuple a record lacks among them, and exits 1, and exits 0 once each record holds one way of each fork it reaches and every base check of the ways it took.
A check added to one of those rows records itself through the row's `CoverageSpot`, and its name joins `CHECKS` in `e2e/table-controls-coverage.ts`: the tool refuses a record that names a check `CHECKS` does not hold, and it requires no check that the inventory, frozen at its commit, does not list.

`e2e/settled.ts` keeps Playwright's normal actionability wait with a trial click before it bounds the real click.
While the trial click waits, the helper asks the page to answer `page.evaluate(() => 1 + 1)` after each second.
A probe normally waits for the suite's expect timeout (`e2e/expect-timeout.ts`, 15 s) before reporting that the renderer stopped answering.
Before the trial passes, that full silence bound applies to the first state read and to probes during actionability.

When the trial passes, the helper takes one deadline 40 s later.
Every real click, retry, renderer probe and expected-state wait is capped by its own bound and the time remaining before that deadline.
A probe or a retry with less than one 1 s probe window left does not start, and that time counts as spent: a probe with a few milliseconds measures no silence, so it may not report a stopped renderer.
An expected-state read measures what it reads in any time, so it takes whatever time is left, down to 1 ms: a control that reaches its state in the last second passes.
At the deadline it reports the cause the newest probe with a full window measured, leaving 5 s under the suite's 45 s action timeout (`actionTimeout` in `e2e/playwright.config.ts`) to report the failure.

The real click also gets 15 s, with 250 ms for Playwright to report its own timeout before the watchdog ends the wait; a click capped by the deadline keeps those 250 ms.
A click that finishes inside that bound passes even if its renderer was busy for several seconds.
`clickExpandedControl` judges a click that may have sent its input by its expected `aria-expanded` state.
It starts its 15 s state-judgment budget after the bounded click attempt and any post-click probe return, and reads the state in windows of 1 s, the last one cut to the time left before the deadline.
After each window that misses the state, it probes the renderer again while a full probe window is left, so the last window and its probe can end after that judgment budget, but never beyond the shared 40 s deadline.

`setExpanded` clicks only when the control does not already show the requested state.
Its first read of that state uses the same windows and silence bound as the trial click.
Both click helpers retry once, and only when Playwright's call log confirms that no input was dispatched.
The normal actionability trial runs only before the first attempt.
The retry uses the real click's 15 s bound, capped by the remaining shared time, instead of starting another 45 s trial wait.
`clickWithRendererDiagnosis` checks click completion alone, so callers keep their own waits for results.

The bounds above are `clickBounds` in `e2e/settled.ts`, which every caller of the helpers takes unless it passes its own `ClickBounds`, as `openIssueDetails` passes on whatever it is given.
The 250 ms watchdog margins are Playwright's time to report, not bounds, so no `ClickBounds` changes them.

`e2e/issue-details.diagnostic.stub.e2e.ts` tests these helpers.
Its rows run them on shorter bounds (`fast`): a tenth to a twentieth of the suite's for the clicks, judgment, probes, state reads and deadline (1 s clicks, 0.75 s judgment, 1.5 s probes, 0.1 s state reads and a 3.1 s deadline), and half its probe window (0.5 s). Each renderer hold or delay a row writes is reckoned from those bounds, so each row meets the failure a bound ends in a second or two rather than waiting out the suite's bound; the rows that time a failure also check that `clickBounds`' deadline leaves 5 s under the project's action timeout.
From the repository root, build the prerequisites, then run that file:

```bash
cd packages/dispatch
bun run build:contracts
bun run build:web:test
bunx playwright test --config e2e/playwright.config.ts --project=stub e2e/issue-details.diagnostic.stub.e2e.ts
```

### The verified GitHub profile

The verified GitHub specs (`verifiedGithubSpecs` in `e2e/configurations.ts`) run in the `DISPATCH_E2E_SIGNIN=oidc` two-process run above alone: `e2e/github-line-snippets.e2e.ts` (UI), `e2e/github-account-link.multiprocess.e2e.ts` (ACCOUNT), `e2e/github-snippet-cache.multiprocess.e2e.ts` (CACHE) and `e2e/github-bodies.multiprocess.e2e.ts` (BODIES).
Each person signs in as a verified issuer and subject of their own (`e2e/verified-identity.ts`), queued at the issuer's loopback `POST /_dev/sign-in-as`; no subject is derived from an email.
The claims come from `e2e/testdata/identity/`, decoded and verified by the existing issuer and verifiers in a remote build job, never a live provider's answer.
The fake GitHub (`e2e/fake-github.ts`, `e2e/fake-github-oauth.ts`) serves the OAuth web flow with ONE registered callback, `<DISPATCH_SERVER_URL>/auth/github/callback`, for both trusted Dispatch origins (`127.0.0.1` and `localhost` on the proxy's port), with per-user repository authority, visibility, rate buckets keyed by the numeric GitHub user, and holds; every answer's shape comes from `e2e/testdata/github-provider/`, whose READMEs say which bodies are live captures and which are provider examples.
It records every repository read as it arrives, before it checks the credential or charges a bucket, so a read with an expired, revoked or unknown token, or one a quota refused, is counted too; each credential is named by its numeric user, token sequence and state, never by its value.
Rows move authority through time with `ageGithubState` (`e2e/github-account.ts`), the `DISPATCH_TEST_HOOKS` route `POST /api/v1/github/_test/age`, never by sleeping.

`DISPATCH_E2E_GITHUB_EVENTS=1` adds the real webhook listener for CACHE's event rows: the pool gives the stack its bus (`e2e/harness-bus.ts`) and a throwaway webhook secret, and `e2e/run-github-listener.sh` starts the head's `envoy-listener` that `DISPATCH_E2E_LISTENER_BIN` names, with the caller's environment swept, before Dispatch A and B.
No listener creates a key-value bucket it copies, so the script first provisions the stack's bus with the `fixturebuckets` that must stand beside that listener: the Bazel target below takes both from one directory, and a run outside Bazel builds it from packages/envoy with `go build -o <build>/ ./internal/testnats/cmd/fixturebuckets`.
The same run puts the Postgres notification relay (`e2e/pg-notify-relay.ts`) between both Dispatch processes and Postgres: it passes every byte, and while a row turns its blackout on it withholds each notification, so a row can guarantee that no process hears one while both still serve reads.
The relay connects upstream to the TCP host or unix socket directory and port the stack's libpq URL names; each Dispatch process connects to the relay's loopback TCP port, with no query `host`, `port` or `hostaddr` left to override it.
It is refused outside the OIDC two-process run, without that binary or the `fixturebuckets` beside it, and for any value but `1`; the harness builds no listener.

`DISPATCH_E2E_GITHUB_BODIES=1`, beside `DISPATCH_E2E_GITHUB_EVENTS=1`, has `e2e/run-github-listener.sh` start that listener with `ENVOY_GITHUB_BODIES=on`, so each envelope of a non-CI kind carries GitHub's body (`github_body`), or its marker (`github_body_omitted`) for a body past the bus's max payload.
BODIES' rows post signed deliveries of each such kind and read every envelope the listener stored for each from the stack's JetStream: with the variable they hold each to its body byte for byte, and without it to no `github_*` field. It is refused for any value but `1`, and outside an events run.
`//packages/dispatch:e2e_github_bodies` runs BODIES once each way; run with the variable against a listener built before the bodies, its first row fails at `github_body`, which is the rows' control.

ACCOUNT's signed-IAP rows start an isolated pair of their own (`e2e/iap-pair.ts`) with `DISPATCH_E2E_IDENTITY=iap` behind `e2e/iap-fixture-proxy.ts`, which signs a fresh ES256 assertion per request with a throwaway key and strips every incoming `X-Goog-*` header.
The pair's server is the test-only entry `DISPATCH_E2E_IAP_SERVER_BIN` names, cmd/dispatch's test binary: the Bazel target below takes Bazel's build of `//packages/envoy/cmd/dispatch:dispatch_test_inner`, the Go test binary under `dispatch_test`'s deadline wrapper, and a run outside Bazel builds it with `go test -c -tags testhooks -o <build>/dispatch-iap-e2e ./cmd/dispatch` in packages/envoy; production's issuer, audience, signature and expiry checks stay, and only the key set address is the fixture's.
A pair started on the stack's database shares its signing key too, so one row can hold a link made under the OIDC issuer and read it under IAP's.
An isolated pair changes only the URL's database name (including any query `dbname` override), leaving encoded credentials, socket or TCP routing and other options intact; only its own database is created and dropped, never the stack's.

Bazel builds the web app and every Go program the profile runs: `//packages/dispatch:web_dist`; `//packages/envoy:dispatch_e2e_binaries` with the server, the dev OIDC issuer and natsd; and `//packages/envoy:dispatch_e2e_verified_github_binaries` with the listener, its `fixturebuckets` and the IAP server.
`//packages/dispatch:e2e_verified_github` runs the profile over them: its command starts with `.github/scripts/dispatch-browser-built-inputs.sh`, which exports from the target's runfiles the variables its header lists.
It runs in a copy of the files it declares with the declared install (`bazel/bun/runner.sh`), builds the API documents and contracts' dist there first, and declares what its stacks run beside those programs (`_HOST_BROWSER_TOOLS` in `packages/dispatch/BUILD.bazel`): Playwright's Chromium as `playwright install chromium` lays it out, at the revisions this Playwright names (`bazel/chromium.bzl`), and the PostgreSQL 18 tree of `//bazel/postgres`, with pgvector and pg_textsearch, which its script, `e2e/verified-github-run.sh`, hands the harness as `DISPATCH_E2E_PG_BIN`.
The UI and account rows run beside the cache rows. They have separate stacks and one Chromium worker each. Only the cache stack starts JetStream and the PostgreSQL notification relay (`DISPATCH_E2E_GITHUB_EVENTS=1`). The script lists both sets with `--list` before it runs them.
Both runs keep separate traces and Playwright reports under the target's undeclared outputs (`test.outputs` beside `test.log`).
Run it on a remote build machine or in CI rather than a shared workstation, on Linux x86_64. Bazel supplies Chromium, its libraries and fonts, and PostgreSQL, so the machine needs no browser or database install. Playwright uses the machine's Node, and Chromium uses its glibc runtime:

```bash
bazel test //packages/dispatch:e2e_verified_github
```

Pass no `DISPATCH_E2E_PG_IMAGE` (`--test_env`): the command names `DISPATCH_E2E_PG_BIN`, and the harness refuses a run that names both.
CI runs the target in a `test-x86_64` leg of `.github/workflows/ci.yaml` wherever a change reaches it, and every night in the verified-github job of `.github/workflows/dispatch-browser.yaml`.
The sign-in spec stays in `//packages/dispatch:e2e_multiprocess`, whose sign-in run names it alone (`e2e/multiprocess-run.sh`).

`e2e/github-snippet-places.e2e.ts` is not one of them: it draws a pinned snippet in every block-body place and Proof editor mount through the route map the table rows use (`visitBlockPlaces`, `e2e/markdown-table-places.ts`), in the ordinary Chromium profile.

### The alone and embedder targets

The Chromium alone, Chromium bus and counting embedder targets use Bazel's Chromium and PostgreSQL.
The Firefox and WebKit alone targets also use Bazel's PostgreSQL. Their browsers still come from the browser image.
For these five targets, `e2e/name-files.sh` binds declared files over `/etc/hosts` and `/etc/resolv.conf` inside the test. It fails before launching Playwright if the bind does not take effect.
Bazel stores the Playwright report and traces in the target's `test.outputs`, not in the checkout or the workflow's temporary directory.
The four alone and bus targets also write the blob report and row count the browser row reader reads (`blob-report/report-alone-<project>.zip`, `rows/alone-<project>.txt`, `e2e/sealed-browser-run.sh`).
Their `dispatch-e2e-record/workers/worker-0/dispatch.log` holds the Dispatch server and Playwright output, and `dispatch-e2e-record/workers/worker-0/postgres.log` holds the stack's PostgreSQL log.

### Served browser component records

`e2e/browser-consumption.ts` measures the first document and entry-chunk responses of each tested page/build side in the cross-build and two-build specs.
It installs its response waits before navigation and hashes `Response.body()`, not a second fetch, a DOM filename or bytes read from the dist.
Each response must answer 200, match the expected dist's component digest, and carry a fresh proxy request id for its URL and answering process.
A missing body, wrong bytes under the right filename, old request id, missing attribution or service-worker response fails the row.
`readDist` supplies the existing index and asset digests, and `entryChunkIn` reads the entry named by the actual document.
The legacy `/ws/live` cutover row still uses `routeLegacyDist`'s locally fulfilled historical bytes and its existing byte comparisons.
Those bytes are not a response from the Dispatch server and produce no served-component claim.

Every measurement writes `browser-consumption-<uuid>.json` and attaches that file to its Playwright row.
Under Bazel it lives in `$TEST_UNDECLARED_OUTPUTS_DIR/browser-consumption/`; elsewhere it uses that row's `testInfo.outputPath()`, like the suite's other retained evidence.
Unique filenames keep separate Playwright calls in one Bazel action from overwriting one another.
The schema is `dispatch-browser-consumption/v1`:

| Field | Contents |
| --- | --- |
| `id`, `measured_at` | Measurement UUID and timestamp. |
| `invocation` | Worker-invocation UUID, PID, working directory, the base directory for envoy-relative inputs, and an allowlisted `environment` object preserving original variable names and values, including `null` for unset values. |
| `test` | Playwright `id`, `file`, `title_path`, `project`, `retry`, `repeat_each_index`, `worker_index`, `parallel_index` and `output_directory`. |
| `page` | Browser-page UUID, named `side`, proxy `origin`, and the requested `page_process`, `asset_process` and `api_process`. Actual document and entry answerers are recorded separately below. |
| `artifact` | Original and resolved web-dist directory, absolute index and entry paths, and `source_binding`, what ties that dist to a build (`sourceBindingOf`): `native-test-spawn-declared-input-digests` for this tree's dist, in a Bazel browser target `//packages/dispatch:web_dist`, a build output and a declared input of the test spawn whose file digests Bazel records; `build-dispatch-build-directory-commit-file` for a `build-dispatch-build.sh` directory, known only by the `COMMIT` beside its `web/`, a label that claims no build spawn and no receipt; and `none` for any other dist. |
| `document`, `entry` | Response `url`, `status`, `body_bytes`, raw `sha256`, `component_sha256`, `expected_component_sha256`, receipt-relative `receipt_component_path`, proxy `attribution` (`id`, `origin`, `process`) and the matching `proxy_request`. The document also retains `body_base64` and `named_entry`. These document-only fields are `null` on the entry. |
| `document.runtime_insertion` | `null`, or the exact RUM insertion's `format`, byte `offset` and `bytes_base64`, as described below. The entry's insertion is always `null`. |
| `valid`, `problems` | Whether every required measurement passed, and each refusal. A failed or absent response remains visible in an invalid record; a missing response object is `null`. |

The environment object keeps `DISPATCH_PREVIOUS_BUILD`, `DISPATCH_E2E_BINARY_B`, `DISPATCH_E2E_SERVER_BIN`, `DISPATCH_E2E_WEB_DIST`, `DISPATCH_E2E_WEB_DIST_B` and `DISPATCH_E2E_RETENTION_BUILD`.
It also keeps the available Bazel test target/run/attempt/shard/output identifiers and GitHub run/attempt/job/SHA.
It never copies the stack manifest, which contains database credentials.
Directory and component paths are join keys for the native expectation, not permission for a downstream reader to open them.
Receipt component paths are `web/index.html` and `web/assets/<entry>.js`.

The two-build harness enables fixture RUM when B runs this tree's server.
Dispatch then inserts one inert `<script id="dispatch-rum-config" type="application/json">` element into the served document.
Its generated application id and public client token make the raw document differ from the compiled index.
The record keeps the raw bytes and their hash unchanged.
For this case alone, the helper checks the fixture's exact fields and JSON encoding, removes that one insertion at the last `</head>` or at the document's end when no closer exists, and hashes the remaining compiled bytes for the receipt comparison.
Its format is `dispatch-rum-config/application-json-v1`.
It refuses duplicate, missing or unexpected insertion forms and any other document edit.
A native reader can decode `document.body_base64`, verify `sha256`, check the insertion's exact bytes at its byte offset, remove only those bytes, and recompute `component_sha256` before comparing it to the receipt's `web/index.html` digest.
Without an insertion, `component_sha256` equals the raw response hash.
The entry chunk always uses its raw response hash.

The recording points cover the following browser sides.
Every existing compatibility, migration, roll and rollback assertion still runs.

| Row | First served-body measurement |
| --- | --- |
| Cross-build main direction, both directions | Initial project-list page on its page/API split, then the opposite build's read-back context on its first spec page. |
| Kept write, both directions | Initial page and the first reload into the other build in the same tab. |
| Retired tab | Initial B tab and the notice's reload into A. |
| Newer-content hook | First spec page on each process when that row is applicable; it still skips with a historical B binary. |
| Comment edit (a) | A's page against B's API. No B browser is opened by this row. |
| Comment edits (b), (c) | First B page and first reload into A. Row (b)'s later rollback keeps its original B-body measurement and its existing rollback assertions. |
| Comment edit (d) | First A page and first rollback into B against A's API. Its final roll back to A keeps the original A-body measurement and its existing save/ETag assertions. |
| Two-build route walks, both directions | First visit: document from the page process, entry bytes of that document's build from the asset process. |
| Both focus rows | First page of the focused A or B tab. |
| Given-pair rolls and applicable retention-pair rolls, both directions | Outgoing tab before the stop, plus a fresh survivor tab after it. The outgoing tab stays in its original document for every lazy-file and route assertion. |
| Residuals R-1, R-2 | B's page against A's API, the context's first B page. Its entry chunk names B's build, and its document sockets open on A. |
| Saved edits (c-pages, the root's test) | B's page against A's API, the context's first B page. The later pass against B's API loads B's entry from the context's cache, so it records no measurement. In both passes, before and after the prune's reload, its entry chunk names B's build and its document sockets open on that pass's server. |

Later same-side navigations do not replace a first served measurement with a cached entry.
The measured same-tab switches already install HTTP routes for their fault scenarios, including the retired tab's held label save before its reload.
[Playwright's existing routing behavior disables HTTP cache](https://playwright.dev/docs/api/class-page#page-route); the measurement helper adds no route or cache override.
The missing-asset row remains a negative routing control: it opens a JSON 404, not an app document with an entry chunk.
Skipped rows produce no required measurement.
A downstream proof must require the expected row/side coverage from a freshly executed, passing native test invocation; records from a failed, skipped or cached test result cannot fill that requirement.

These records identify consumed component bytes, not a source commit or equivalence to a fresh build.
For a build-directory side, the native consumer must still match the original test-spawn input names/directories to the captured build spawn and its receipt, preserve the existing build/cache source-identity evidence, and check each component hash.
This tree's dist is `//packages/dispatch:web_dist` in a Bazel browser target, a build output the target declares as input, so one execution log holds both the build spawn that wrote it and the test spawn that read it.
For that side, the native consumer compares each component hash with the digest of the same file among that test spawn's declared inputs, and follows that file to the build spawn that wrote it, whose inputs are the sources it was built from.
No browser target inherits `GITHUB_SHA`, so no expected commit comes from the test spawn's environment.
A side whose binding is `none` fills no required side.
A role label, `GITHUB_SHA`, a sibling `COMMIT` file or equal hashes alone supplies no such source binding.
This measurement adds no cache rule, restore change or fresh-compilation requirement.

With dependencies, dashboard builds, browsers and the isolated Postgres provider already prepared, these are the narrow checks from `packages/dispatch`:

```bash
bun run test:harness e2e/__tests__/browser-consumption.test.ts e2e/__tests__/round-robin-proxy.test.ts

DISPATCH_E2E_BINARY_B="$DISPATCH_PREVIOUS_BUILD/envoy-dispatch" \
DISPATCH_E2E_WEB_DIST_B="$DISPATCH_PREVIOUS_BUILD/web" \
  bun run e2e:multiprocess:run -- --workers=1 \
  --output e2e/test-results/consumption-previous cross-build.multiprocess

env -u DISPATCH_E2E_BINARY_B \
  DISPATCH_E2E_WEB_DIST_B="$DISPATCH_PREVIOUS_BUILD/web" \
  bun run e2e:multiprocess:run -- --workers=1 \
  --output e2e/test-results/consumption-two-builds two-builds.multiprocess
```

The last command takes an existing `DISPATCH_E2E_RETENTION_BUILD` when the pair needs one; without it, the unchanged retention tool may build its candidates.
The helper controls include wrong entry bytes under the same filename, missing expectation or attribution, stale response ids, the wrong process, service workers, exact runtime-document reconstruction and an extra document edit outside the insertion.
They do not replace the real browser checks.

To run only the same-filename mismatch and extra-document-edit controls:

```bash
bun run test:harness e2e/__tests__/browser-consumption.test.ts \
  -t 'an entry with the right filename|a runtime insertion never hides'
```

For a Bazel run, inspect each retained row/side without following a path from the record:

```bash
find "$TEST_UNDECLARED_OUTPUTS_DIR/browser-consumption" -name '*.json' -exec \
  jq -c '{test: .test.title_path, retry: .test.retry, side: .page.side,
          document: .document.attribution, entry: .entry.attribution,
          index: .document.component_sha256, chunk: .entry.sha256,
          valid, problems}' {} +
```

### Attribution-move event views

`e2e/attribution-move.e2e.ts` seeds two neutral issues in the same project, a move of `acme/widgets#42` with its deciding body trailer, and an older `#41` event without `reason`.
It checks both issues' payloads through the real events API, then reads each issue's Activity rows and pins both events through their Pin buttons.
The margin's Pinned tab exercises `PinnedTab` → `EventBody` → `eventDescription`; Activity uses `activityDescription`, so the row reaches both existing renderers without a new page.
It checks the PR, both issue keys and source on old and new events, and the full trailer on new events, and saves `departed-activity.png`, `reached-activity.png`, `departed-pinned.png` and `reached-pinned.png` under `testInfo.outputPath()`.

An attribution reason quotes the deciding input, so Markdown punctuation and reference-looking text remain literal characters.
The recording contract follows `attribution-move-reason` in `packages/contracts/src/dispatch-reading-surfaces.ts` and exempts only that event's top-level `payload.reason`, not its other Markdown fields or nested reasons.

The full lane runs the row; to run it alone, select it explicitly:

```bash
cd packages/dispatch
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium \
  e2e/attribution-move.e2e.ts --workers=1
```

Build the contracts once with `bun run build:contracts` and install Chromium before this command; it builds no web bundle.
Give the harness a prebuilt `web/dist`, or set `DISPATCH_E2E_WEB_DIST` to the web build to prove, an absolute path or one from `packages/envoy`, which the server and the specs then both read.
Run this same test unchanged against the pre-change build and the head build.
Its selectors use the existing PR identity, not the new reason, so the pre-change failure must be the missing explanation after fixture, navigation and pin assertions have passed.
Use the PostgreSQL 18 provider above with `DATABASE_URL` unset, or replace that provider with an isolated loopback `DATABASE_URL`; the harness empties its database.
Run neither variant against production.

### Subject and literal-paint extents

`e2e/subject-extent.e2e.ts` reads real comment-thread subjects in the Inbox list and reading pane, and comment titles on a person's page.
It records summary GETs separately for a key after a leading U+FEFF in a whole text and in a line cut from inside a text, and checks the references each surface draws.
Its live-turn row holds the parse worker's chunk and requires the whole text's leading key to be linked while the body still carries `data-markdown-pending`.
Its unavailable-engine row refuses the headless-engine chunk, lets the page spend its normal reload budget, and checks both extents in the literal fallback.
The piece's leading occurrence stays text while a later occurrence of the same key links.

Run all four rows against an already-built dashboard and the real stack:

```bash
cd packages/dispatch
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium \
  --workers=1 --retries=0 e2e/subject-extent.e2e.ts
```

### Lists of options

`e2e/table-controls-interactions.e2e.ts` generates six independent tests under the title prefix `every list of options a reader picks from holds a text box that narrows it, at 1440 and 390`: Search, Issues and Inbox, Agents, Documents, Issue properties and Settings, and Delivery.
Each test keeps `@webkit` and the file's Chromium selection; its narrow viewport is part of the test, not an `iphone` project row.
The 24 single-pick descriptors and the Edit priorities multi-pick body run at both widths, giving 50 case-viewport combinations per browser.
Each test seeds once through `seedPickLists(group)`, which writes only what that group's lists read, then reads its group at 1440x900 and 390x664, with `step` 0 and 1.
Each viewport starts with `page.goto("/")`, because an in-app route change keeps the shell's open dialogs, including Search.
Reaches within a viewport retain in-app route changes to avoid extra page loads.
Each group keeps descriptor order and state dependencies.
The List, Board and Inbox pick P3 to P1 to P2 to P0.
The two Snoozes grow Snoozed to 1 then 2 at 1440 and 3 then 4 at 390.
The assignee, repository, document comparison and saved multi-pick changes stay in their group across both widths.
Only Issue properties and Settings runs Edit priorities, after its single-pick lists.
Each viewport asserts the group's expected single-pick descriptor count before reading its lists.
Each test has its own 360000 ms guard and its own final assertions that no list or closed-trigger keyboard defect was recorded.

With the Postgres provider available as described above, run the complete targeted set on Chromium and WebKit:

```bash
cd packages/dispatch
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  bun run e2e -- e2e/table-controls-interactions.e2e.ts \
  --project=chromium --project=webkit --workers=4 --retries=0 \
  --grep='every list of options a reader picks from holds a text box that narrows it, at 1440 and 390'
```

### The c-doc-links driver

`e2e/doc-links.e2e.ts` drives `c-doc-links` in Chromium at 1280 by 800.
It runs all eight steps against the real stack, with fresh contexts where the check requires them, and skips unless `DOC_LINKS_MODE` is set.
The fixture has the two documents, linked records, 40 ask blocks and Conversation posts the check names.
The 40 block asks and the Conversation's ask are open, so the issue margin's Needs you list draws a card for each, and the seed writes two replies with known text on the ask of block `q5` before any load.
It seeds through the API except for the second feed cut: `scale-seed.ts::writeCommentsWithEvents` inserts 3,050 comments and their real events in one transaction, so the writes can finish within the 20-second cut.
Each cut restores the network on its own 20-second schedule and fails if its writes have not finished.

Run the same five `e2e/doc-links*.ts` files first at the commit of `main` the change starts from, then at the pull request's head.
Every load opens with the review margin open; the run records its state for each context, the base fails if it is not open, and at the head it fails the step.
The base run records each link's text, title and target, and each margin card's question, options, option titles and thread, with minted ids normalized to tokens.
It must observe both negative controls: on the first load at least 150 linked single-comment reads, 40 ask-map reads, and two single reads of each of the 40 open block asks, which the margin's cards send; and the Conversation's linked post reads repeated after a tab is hidden for 35 seconds.
The base writes its ledger before it asserts those controls, so the head checks them too: it refuses a base ledger unless `negative_controls` holds exactly `s1` and `s5`, each with `pass: true`, and its error names each control that is missing or did not observe its failure.
The base also fails unless the margin draws a card for each open ask and the card of `q5`'s ask shows both replies' text.
At the base, the document's ask blocks share the margin cards' query keys, so the ledger counts single reads of the open asks without naming the surface that sent each.
The head compares its links and margin cards with that ledger and requires all eight steps to pass.
Step (1) counts every request that reads several records, and every single read of the kinds the check names from any part of the page, the margin's open-ask cards and the page's own issue summary included.
It lists, and does not count, only the shortened id's graph read and a graph read of an address no link writes.
Every nonfinal batch is checked against every later item on the same route, including prefix-dependent and `#id` reads; every batch must keep both bounds.
Step (4) holds every request that reads several records, plus the single reads and question-map reads a base build sends in their place.
While they are held, each margin card must draw its question and as many options as at the base; within 5 seconds of the release, each card's thread must match the base and the `q5` card must show both replies.
The same deadline holds every link title, every ask-block `#id` title and every margin option title to the base.
Before the release, step (4) starts recording the editor's links and pointers and the margin's cards in the page: one drawing at once, which is the held drawing, each changed drawing in the first frame after a mutation, and one last drawing when it stops.
Each of its four drawings counts at the first recorded drawing by that deadline that meets the same comparison with the base, and one already drawn at the release counts as drawn then.
A drawing that met its deadline also fails if the last recorded drawing no longer meets that comparison.
The ledger's `s4` records each drawing's time from the release as the page timed it, `timed_by`, both clocks and every recorded drawing's time from the release as `drawing_times_ms`, and beside them the driver's own reading times as `driver_read_ms`, which decide nothing.
Step (6) records the editor before the three writes start, taking one drawing at once, each changed drawing in a frame after a mutation, and one last drawing when it stops.
Each edit keeps its own 5-second deadline from the test process's write answer, but its hold is timed by the page's `Date.now()` rather than the delayed answer to a driver reading.
A drawing counts only if it meets the same changed-title and base-drawing tests and every required read was sent between the write and that drawing.
The ledger records `held_ms`, `timed_by` and the driver's own first hold time, `read_ms`, plus both clocks at recorder installation, the bounds on the page-minus-process difference, and the normalized drawing history under `s6.drawings`.
Steps (4) and (6) compare raw `Date.now()` values, and step (6) compares each drawing's page time with each read's browser request start time (`browser_sent_at`, else the driver's send time where Playwright gives none), on the assumption that Chromium and the test process share the same host wall clock; the recorded offset range is diagnostic only, with no offset correction.
Each recorder stops in its step's `finally`, including on failure; the other steps keep their reading times.
Step (8) also opens a Conversation-only issue with no document links and no open asks.
Its failed comment, ask and message references must recover through their own single reads on focus, with no gathered observer that can fill the same cache keys.
The ledger's schema is `c-doc-links/3`, and a head refuses a base ledger of any other schema.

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
Optional `DOC_LINKS_COMMIT` names the served commit in the ledger.
Run outside the issue pod: the driver builds the stack, waits through the specified focus windows and cuts, and writes the replay fixture.
`--retries=0` preserves the first attempt's evidence.
`scripts/e2e/dispatch-doc-links.sh` runs these commands on a stack built at a given commit, with every `e2e/doc-links*.ts` file of its own checkout copied over that commit's tree, for the after-merge check `c-doc-links-production` and its negative control.
It adds that check's assertion that no first load sends a single comment, ask or message read for a link written with a whole id or for an open-ask card (`scripts/e2e/docs/dispatch-doc-links.md`).

Each mode writes `doc-links-<mode>.json`, `doc-links-<mode>-network.jsonl` and the steps' screenshots before asserting the verdict, including on failure; the row's trace is the one the Playwright configuration records.
The JSON records each step, excluded reads, bounds, batch fullness, response bytes, headers and browser resource timings.
Each initial batch carries its own User-Agent, `doc-links/<mode>/<context>/multi-<n>`, so its server access-log line supplies `elapsed_ms`, `db_ms`, `db_wait_ms` and `bytes`.
Browser resource timing is not server time; a one-stack run writes the server's log to its own stderr.

## The concurrent-edit witness

`e2e/witness/` drives a concurrent edit of a document on the real stack and records what each surface a person reads keeps.
`runWitness` (`e2e/witness/run.ts`) takes a case of the table in `e2e/witness/cases.ts`, its topology (`topologyOf`, `e2e/witness/run-plan.ts`), one of the case's orders (`ordersOf`) and each writer's step prepared with a producer, a gesture on the writer's page or a write through the API.
It seeds the case's corpus fixture as an agent and opens a raw room observer on each process (`e2e/witness/room-probe.ts`).
It opens each writer's page in a context pinned to the writer's process, with its document socket on a wire that holds and logs both directions (`e2e/witness/doc-wire.ts`).
A case can make unheld steps before its held steps and after the run has settled (`before`, `after`), each checked on its writer's own tree and settled before the next.
The record keeps these in `sequence`, with the phase, edit, producer and checked tree.
The seed state stored for frame replay is the state after the `before` steps.
It then holds every writer's frames, makes each held step, and requires the writer's own tree to show it.
Before releasing a writer, the harness waits for a content-changing update relative to the stored seed, not merely any queued sync reply or derived-attribute update.
Yjs formatting cleanup can emit further empty transactions after that update; those transactions do not erase the update's content classification.
A derived prerequisite is retained when later content depends on its client clocks.
It then releases the frames in the order the case names.
A run that reaches the end judges every surface by the fixture's words, marks and box states, less what each writer deleted on purpose, with what the writers added and each box they deliberately toggled flipped (`e2e/witness/judge.ts`).
It counts the steps' net words (`netChange`): typing undone is not still expected, and Redo brings it back once.
It writes the record under the row's `testInfo.outputPath()` and attaches it before it returns (`e2e/witness/record.ts`).
Every read is made inside the row, before the next row's reset quiesces the rooms.
A run that met an error, such as a producer that did not make its step, an order whose precondition failed, a malformed frame or a surface it could not read, throws `WitnessError` once its record is attached, so an error never reads as a loss or as no loss.
`e2e/witness/run-plan.ts` defines the prepared steps, writer placement and release orders.
`e2e/witness/known-losses.ts` lists the measured baseline losses that skip outside witness mode.

The witness reads the routes, test hooks and tables the server under test has, so it measures a build's server and web unchanged.
One hook it reads is there for it: each process counts the passes of its schema-admission re-check and the writable document sockets they closed (`GET /api/v1/artifacts/_test/schema-rechecks`).
After the run settles it reads the room's verdict, waits until the count has risen on every process that serves one (below), within three live windows of the registry, and reads the verdict again (`awaitRecheck`, `e2e/witness/recheck.ts`); a server whose re-check never runs fails that wait.
Where the passes closed sockets, the wait then takes each close, the server's admission-revoked close `4412` or the `1006` or code-less end a page too slow for that close frame reads, and each writer whose connection from before the wait was closed so must have its replacement admitted and sent the initial state, or refused, before the second verdict is read; a close the page made, whatever its code, is not the re-check's.
The witness targets run their servers with a one-second registry heartbeat (`DISPATCH_TEST_PROCESS_HEARTBEAT`, `packages/dispatch/BUILD.bazel`), so a pass runs every 3 s; without it the window is 15 s.
The witness asks every process for that count, and the wait above takes each process that serves one, whichever build it serves.
A process that answers 404 or 405 serves none, as the previous release does.
Where it serves another build, Dispatch B of a two-build run (`DISPATCH_E2E_BINARY_B`) or any process of a run that lays this harness over another commit (`DISPATCH_E2E_WITNESS_HARNESS_COMMIT`), it gets one live window of the registry and 2 s for a pass of its own, which the run's record notes; where it serves this run's own build, the row fails.
After that window the run settles again before its second verdict, and the settle does not end while a writer whose connection from before the window the re-check closed, before the settle or during it, waits for its replacement's answer (`recheckEachProcess`, `e2e/witness/recheck.ts`).
A settle (`e2e/witness/settle.ts`) waits until, for 1.5 s, no sync frame, close or navigation moved on a writer's wire and no sync frame or close on a room observer, and the store, each process's live text, each room and each writer's admission read the same twice in a row.
Every Markdown read the witness judges goes through one headless reader process for each Playwright worker (`e2e/witness/markdown-tree.ts`), and a step's producer is qualified once for each worker, seed and process (`prepareSteps`, `e2e/witness/gestures.ts`); a case's controls and orders run on one worker so its later rows take that qualification.
Its process-local test hooks go to each process's own port with the dashboard's `Host` (`e2e/witness/surfaces.ts`), because the round-robin proxy sends every `/_test/` request to both processes.
The stored state is read as a document load reads it (`e2e/witness/shadow.ts`).
The order that holds storage at the seed takes the document's advisory lock on a psql of its own (`e2e/witness/store-gate.ts`).
Under that lock `both-local` releases both outgoing queues and proves, before the lock holder's transaction commits, that each room holds exactly the stored seed and every update its own writer's release sent (`exactStateOf`, `e2e/witness/shadow.ts`).
That expected state takes a derived-only update the release sent too, though the content barrier above leaves it out of the writer's content updates.
It compares the room's state vector and its delete set with those of that state, each on its own, records both comparisons in the order's events, and fails the row where either differs: the other writer's structs in a room, or a deletion of the other writer's that the room's own updates do not make.
Yjs merges delete sets by union, so where the other writer's updates insert nothing and delete only clocks the room's own updates delete, they change nothing in that room whether they reached it or not.
The record names that overlap `deletion-only` (`overlapOf`), and it lets the order through; updates that no room's state could show otherwise fail the order before the lock.

A later check uses it in one of three ways:

- With one process, the default run, every writer and the API are on Dispatch A, and a case runs in the orders `ordersOf(case, 1)` gives.
  `bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 <spec>`

- With two processes, the default placement keeps page A on Dispatch A, page B on Dispatch B and the API on Dispatch A.
  Structural cases also run the named placements below in witness mode.
  A two-page case runs `both-local`, both rooms applying before either stores.
  `DISPATCH_E2E_PROCESSES=2 bunx playwright test --config e2e/playwright.config.ts --workers=1 <spec>.multiprocess.e2e.ts`

- With two builds, Dispatch B serves a previous release built with
  `packages/envoy/scripts/build-dispatch-build.sh --previous-release --out <previous>`.
  Set `DISPATCH_E2E_BINARY_B=<previous>/envoy-dispatch` and
  `DISPATCH_E2E_WEB_DIST_B=<previous>/web`, both absolute paths, with
  `DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1`.
  Only `@typist-on-b`, `@replacer-on-b`, `@api-b` and the rollback rows run (below): every page is this release's, loaded from Dispatch A.
  Each record names the commits, web dists and dashboard entries the two processes serve, and
  separately records each page's assets process and socket/API process.

Every command runs from this package, after `bun run build:contracts` and a built `web/dist`.
The rows need Chromium: a writer's tree is read through its ProseMirror view over Chromium's DevTools protocol (`keepDocumentView`, `e2e/unread-caret.ts`).

A record names the commits it ran from.
`DISPATCH_E2E_WITNESS_SOURCE_COMMIT` names the commit the server and web were built from; unset, the record takes `git rev-parse HEAD` of this checkout, and a run that can read neither records the error.
`DISPATCH_E2E_WITNESS_HARNESS_COMMIT` names the commit whose `e2e/witness/` the run laid over that source, where the two differ; unset, the record takes the source commit.
`bun e2e/witness/report.ts --records <dir> --out <dir> --job <name> --command <text> --whole-records <text> --link-base <text>` turns a run's records into Markdown documents and leaves each record on disk whole.
The first, `witness-summary.md`, has a table for each class and topology (one process, two processes, two processes on two builds) with a row for each record: its case, its order, its verdict (`loss`, `no loss`, `not producible` or `error`), and a link to the document that holds the record, beside the record's heading there.
The link is `--link-base`, such as `dispatch://LINUX-3300/artifact/`, followed by the slug Dispatch gives the document's file name (`ArtifactSlug`, `packages/envoy/internal/dispatch/model/model.go`).
The row also names each word, mark and box state of the class's fixture that the record lost, and each text it duplicated, as its judgement names them, with the surfaces that lost or duplicated it, or `every surface`; a schema result gives its explanation, and an error its errors.
After those it names what the record observed beside its verdict, which counts no block.
Each block of the fixture that a surface lacks is named by its type, the words it held and its place, with the surfaces that lack it, the merged tree before any cleanup among them (`e2e/witness/blocks.ts`).
A block is labelled as deleted on purpose only where steps deleted every word it held and every block inside it, so an item whose paragraphs went on purpose but which also held a rule carries no such label.
A block whose kept words the surface holds in a block of another type names that block, such as a body row a repair promoted into the header.
An agent's inserted paragraph names where each of its words landed in the stored tree, and a step that left a table with no header row names the promotion table repair made on its writer's view.
Then `witness-<class>-one-process.md` and `witness-<class>-two-processes.md` hold each class's records on each process count, and `witness-cross-build.md` holds the runs whose two processes served two commits or two dashboard builds.
Named placements add `-<topology>` to those document names, the record names and the summary groups.
Their headings and test titles include `@<topology>`; default names and headings stay unchanged.
Every document opens with the source, harness and serving commits, the Job, the command and the `--whole-records` text, which names where the whole records are kept: the Jobs' `results.tgz`.
A record document then has a table of each case, topology and order with its verdict and what its summary row names, and then each record as one line of compact JSON under its heading, with every field but `logs.frames`, every frame of every page's wire, which is replaced by its count, `logs.frameCount`.
A record document holds its records by case, then topology, then order.
One past 1 MiB, its final newline counted, is packed into numbered parts, `-1`, `-2` and on, each holding as many whole records as fit after the part before it, so the records take as few documents as hold them in that order; a record whose document of its own would pass 1 MiB is refused, naming its case, order and topology, and no document is written.
A name whose slug an earlier document's slug is, as two class names read from disk can make it, takes a numeric suffix before its document is made, so each document's title is its final name and no link reaches another document.
A summary past 1 MiB is split by class, `witness-summary-<class>.md`, and a class whose summary of its own would pass 1 MiB is refused in the same way.
It exits 1 when any record holds an error.

`concurrent-witness.e2e.ts` runs the case table on one process in the full browser lane's `chromium` project.
`concurrent-witness.multiprocess.e2e.ts` runs it with two processes only under `DISPATCH_E2E_PROCESSES=2`, and only in a run that names it with `DISPATCH_E2E_TWO_PROCESS_WITNESS=1` or in witness mode (`DISPATCH_E2E_WITNESS=1`), so CI runs it in the full browser lane's multiprocess-witness job and in no other two-process run.
The existing spec suffix patterns, e2e TypeScript include and Bazel `:e2e_data` include both files without per-file registration.
Outside witness mode, the one-process file keeps every original case array and every order in their original order: the list-item, API-delete, table, cell-producer and list-kind cases.
It then runs only the five new scenario/order pairs in `oneProcessCiScenarios` (`witness/cases.ts`).
Its negative controls use one seed shape per original class (`oneShapeControls`), without adding the variants' single-writer controls.
The two-process file keeps its two real-stack controls, two controls of each original class's one shape (`twoProcessCiControls`), and its five original case/order pairs in order (`twoProcessCiCases`).
It adds three measured fixes across the relay and two production-reporter rows.
The selection is explicit and bounded; it is not the full scenario/order matrix.
Witness mode still runs every control and every case in every applicable order and topology, plus all fourteen reporter rows where the fixture is available.

| New default-CI row | Why this row |
| --- | --- |
| One process: `K-undo-delete-retype a-first` | Undo must clear the logged item delete before a peer retypes it; the item stays once |
| One process: `K-redo-delete-retype a-first` | Redo must log the item delete again and remove the peer's retyped copy |
| One process: `K-api-move api-while-held` | Carry beside an agent's move, not only a page's move |
| One process: `T-menu-delete-type-strong a-first` | Typed text inside a strong run stays strong through header promotion |
| One process: `K-tab-checked a-first` | A checked task keeps its box through the Tab's copy |
| Two processes: `T-menu-delete-type both-local` | Typed text survives page promotion when both rooms apply before storage |
| Two processes: `T-two-header-deletes both-local` | Concurrent page promotions keep one copy, not `AA1` and `AA2` |
| Two processes: `K-markdown-replace page-before-api` | Both API replaces precede the page's carry; the typing still survives |
| Two processes: `c-report:fresh-character-at-end` | The production delete report of the end-of-text case crosses the real SDK and receiver with case-only context |
| Two processes: `c-report:alignment-fallback` | The production fallback report sends whole-element and target lengths once |

Each content-measuring row asserts its classified result after attaching its record.
With this release's writers, that is no loss, or exactly the word its order deletes on purpose.
Cross-build rows assert their one-build result; merge-base rows use main's classification.
Only a measured baseline loss belongs in `knownLoss`, with its record's link; such rows use `test.fixme` outside witness mode.
In witness mode each row of such a case, at the head as at the merge base, is `lost as at main`: exactly the losses, the duplicates and the extras (a kept deleted word among them), each list as `measure-merge-base.ts` reads it from the merge base's records of its case and order (`witness/merge-base-results.ts`), an empty one included, on every judged surface, citing its record, so the head loses exactly what main loses and keeps no word main does not keep, and a fix of the case takes its entry out.
A row of such a case and an order the merge base's records hold no result of fails rather than asserting nothing.
The main-results table for the merge-base controls is separate (`witness/expectations.ts`), so it never skips a fixed case.

The judge finds each word wherever a surface holds it, so a word carried into the wrong cell, text whose words changed places, and the header cell `AA1` that two promotions both wrote read as no loss.
A case whose step replaces the block a word is typed in (a header-row delete, the promotion table repair makes after a delete that promotes no row, a Tab, a Shift-Tab, a list's retype or a Markdown replace) therefore also names, for each order it runs in, where that word must stand once the run ends (`placement` in `e2e/witness/cases.ts`), and each of its writer-alone controls names where its writer alone leaves it.
`placementOf` (`e2e/witness/placement.ts`) reads one tree against one placement.
A placement names its target, a table cell by its row and column or a list item by the text its first paragraph starts with, which no step changes.
It requires the target to stand once, to read exactly the expected text, to carry on each character of each of its words exactly the formatting marks that word names, and, for an item, to hold the expected box.
The editor's authorship mark (`proofAuthored`), which it puts on what a person types, is not compared:
the stored Markdown does not write it, so the Markdown surfaces never carry it (`PROVENANCE_MARKS`).
It requires the table's header rows and every other cell's text, or the list's type, items, boxes and nesting with the target in its place, to be as named.
No word it names may stand in the tree more often than its table or list holds it, inside the target or outside it, and no word the order deletes on purpose may stand anywhere.
Each failure names its kind (`missing target`, `duplicated target`, `wrong target`, `order`, `text`, `mark`, `checked`, `header rows`, `table shape`, `list shape`, `duplicate` or `deleted word kept`) and what the tree holds instead.
`witnessRow` (`e2e/witness/rows.ts`) holds the order's placement after the judge's verdict, on each surface the record keeps:
the stored state, each process's live text and newest version, parsed again as `markdownTree` parsed them for the judge, each writer's page before its reload (`page:<writer>`) and after it, and each fresh reader.
The room observers keep frames and not a tree, so the judge alone reads the rooms.
Where a row carries a typed word, each surface read as a tree also holds the word in the textblock, and in the list item, that holds the block ID of the seed's element the word was typed into (`carriedIdFailures`, `e2e/witness/control-ids.ts`); Markdown carries no block ID.
T-two-header-deletes requires its header cells to read exactly `A1` and `A2`, with `A1` strong.
`K-markdown-replace`'s fixture producer writes item 2 as `KTARGET` alone, but both orders are loss rows that expect `KEPT` carried into item 2 with its block ID, not deletion controls.
In `page-before-api`, the first replace is appended before the page's outgoing frames reach the room, with the API paused after that append.
The page's incoming frames, and with them its carry, stay held until the API's write answers for both replaces.
Neither replace reads visible `KEPT`, so it is concurrent with both, just as in `api-while-held`.
The order events record that the API appended every replace (`replaces: 2`) before the incoming release; a write that has not answered fails the row.

The variants of the structural and ordinary cases run in witness mode on one process and two, each with its writer-alone controls:

| Cases | What the row requires |
| --- | --- |
| `T-menu-delete-type-strong`, `T-api-delete-row-strong`, `K-tab-strong`, `K-shift-tab-strong`, `K-markdown-markers-strong`, `K-markdown-replace-strong`, `K-set-markup-strong`, `K-list-order-strong`, `K-drag-strong`, `K-move-up-strong`, `K-move-down-strong`, `K-api-move-strong`, `K-api-move-nested-strong` | KEPT typed after A1 or KTARGET inside a strong run that continues through STRONGTAIL, carried in that cell or item, strong on every character; the fixture producer's replace writes `witness-K-strong-run-ordered` and then `witness-K-strong-run` |
| `K-tab-checked`, `K-tab-unchecked`, `K-shift-tab-checked`, `K-shift-tab-unchecked` | The target task moved with its checked state; the items beside it have the opposite state |
| `K-markdown-markers`, `K-markdown-markers-checked`, `K-markdown-markers-unchecked` | The list retyped to ordered and back, KEPT and each box kept, including in `page-before-api` |
| `K-markdown-replace-delete-item`, `K-markdown-replace-rewrite` | A corpus fixture replaces the list with one missing item 2 or rewriting it as KREWRITTEN; the item's KEPT stays deleted in both orders |
| `T-two-header-deletes-api` | The API deletes row 0 beside the page's header-row delete; one A1 and one A2 in the header, A1 strong |
| `K-tab-delete-word`, `K-tab-delete-item`, `K-tab-toggle`, `K-api-move-delete-word`, `K-api-move-delete-item`, `K-api-move-toggle`, `K-markdown-markers-delete-word`, `K-markdown-markers-delete-item`, `K-markdown-markers-toggle`, `K-list-order-delete-word`, `K-list-order-delete-item`, `K-list-order-toggle` | A Tab, the API's move after KLAST, the marker-only producer's retype to ordered and back, or page A's list-order plugin retyping the list to ordered, replaces item 2 while the other page cuts KDROP, deletes the item or checks its box; the delete or toggle holds in the replacement, and after the retype back in the replacement of that replacement |
| `T-menu-delete-cut`, `T-api-delete-cut` | Page B cuts A1 from the first body cell while the table menu or the API deletes the header row, which promotes that row; the cut holds, and the header's own `1`, which the promotion's text diff keeps and marks strong, stays, as at `main`: the header reads `**1**` and A2, which the judge reads as a fragment of H1, A1 and B1, so each row requires exactly that fragment (`keptFragments` in `witness/cases.ts`); a rollback read judges the stored tree against its own words, where `1` is a word, and requires no duplicate |
| `K-tab-undo`, `K-tab-redo` | One Undo after the carry removes KEPT without undoing the Tab; Redo puts KEPT back once |
| `K-undo-delete-tab`, `K-undo-delete-drag`, `K-undo-delete-retype` | A page deliberately deletes item 2 and undoes it before a peer moves or retypes it; the item stays once |
| `K-redo-delete-tab`, `K-redo-delete-drag`, `K-redo-delete-retype` | The same delete and Undo before the hold, then the page's Redo beside the peer's move; the peer's copy is deleted |
| `K-drag`, `K-move-up`, `K-move-down`, `K-api-move` | The outliner's handle drag, its platform up and down chords and the API's move, beside the typist; each move also runs as a single-writer `alone` control |
| `K-api-move-nested` | The API moves KFIRST, which holds the nested KTARGET, after KLAST while the typist types KEPT into KTARGET; KEPT stays in the nested item under the moved KFIRST |
| `K-api-move-paragraph` | On `witness-P-paragraphs`, the API moves the top-level paragraph PTARGET after PLAST while the typist types KEPT into it; the server rewrites the paragraphs in place, as `main`'s does, so the row is an ordinary edit (line 6) whose document is `main`'s on every surface: `PFIRST`, `PLASTKEPT`, `PTARGET` |
| `K-tab-api-word` | On `witness-K-drop`, page B's Tab replaces item 2 while page A types KEPT after KTARGET and the API writes KAPI after KDROP; A carries KEPT into the element holding item 2's block id, and KAPI goes as `main` leaves it (`asAtMain`): lost on every surface, and the write refused with `409 EDIT_LOST_TO_CONCURRENT_CHANGE` in `page-before-api` |
| `K-api-move-list`, `K-api-move-list-adjacent` | On `witness-K-two-lists` (a paragraph between the lists) and `witness-K-two-lists-adjacent` (none), the API moves the whole list AFIRST, ASECOND, ATHIRD past the shorter list BFIRST, BSECOND while page B types KEPT after AFIRST and checks ASECOND's box (one held step, `keyboard-type-toggle`) and page A types KNEW after ATHIRD; with the paragraph, both servers write the moved list again with its block ids and the carry keeps every edit in its own item, which `main` loses, and a typist page of the previous release carries nothing (D1); with the lists side by side, both servers keep the moved list's element and its first two items and write BFIRST and BSECOND into them, so B's word and box stay there as at `main` (`asAtMain`), and ATHIRD, written again with its block id, carries KNEW, which `main` loses; those kept items need no carry, so the row is the same beside a page of the previous release |
| `K-api-move-list-delete-second`, `-delete-third`, `-delete-word` | R7 in the same move: on `witness-K-two-lists`, page B deletes the item ASECOND or the item ATHIRD while the API moves list A, and on `witness-K-two-lists-drop` it cuts ADROP from the item ASECOND ADROP; `main` brings each deleted item or word back; the deletes of ATHIRD and ADROP hold, while the deleted ASECOND, which the rewrite writes into an element it keeps, comes back as at `main` in every run (`keepsMainResult` in `witness/cases.ts`, class `lost as at main`); each row asserts its whole document |
| `K-list-order` | A programmatic transaction sets the first item's `listType` to ordered and the items' labels; Milkdown's list-order plugin appends the transaction that retypes the list, beside the typist |
| `T-menu-delete-last-row`, `T-api-delete-last-row`, `K-delete-last-item`, `K-api-delete-last-item` | A deliberate delete of the last body row or last list item, by a page and by the API, beside a page typing elsewhere; the row or item gone, the typing kept |

`K-markdown-markers` uses `api-markdown-markers`, not the fixture producer.
Before each replace it reads the text and token on the API's process, changes only the list's markers and writes with that token as its precondition.
Its `list-retyped-in-turn` edit names both types and the producer reads back each write's type, so a final bullet list alone cannot qualify an omitted ordered write.
In `page-before-api`, the marker-only producer's first read precedes the first append and shows no `KEPT`.
The page's incoming frames stay held through its second write, so that read cannot show carried `KEPT` either.
Its rows, including the strong and task variants, therefore expect `KEPT` carried with the change, as `K-markdown-replace` does.
The fixture producer remains `K-markdown-replace`, whose `page-before-api` row requires `KEPT` carried as described above.
Only its `-rewrite` and `-delete-item` variants are deletion controls.
Each Markdown shape is a corpus file; adding a seed requires regenerating the shared fixtures with the pmdoc generator, not writing a shape into a spec.

The outliner spec and witness share the handle drag and platform chords in `e2e/outliner.ts`.
The move chord is Alt+Shift+ArrowUp/Down on Linux, Meta+Shift+ArrowUp/Down on macOS (`outliner-keys.ts`), not Alt+Arrow alone.
The Undo-only deliberate-delete cases have one held step, the peer's move.
They run `a-first` on both process counts: the other page's outgoing queue has no held edit, so reversing its empty release is the same schedule.
The Redo cases have two held steps and run all three page schedules where two processes permit `both-local`.

`K-tab` also runs `b-offline` on one process and two.
B types while held, and `DocWire.sever()` closes its open links with code 1012 while leaving the holds in force on the reconnect.
Each close is recorded as `by: "harness"` in `logs.severed`, never as a server refusal in `refusals.closes`, and each queued frame on the old link becomes `never sent`.
After A's Tab reaches the room, the harness releases B's outgoing frames, waits for the reconnect's incoming SyncStep2 and then releases B's incoming frames.
The room's SyncStep1 lets B send its unsent text back; the room's SyncStep2 brings the replacement to B, where it must be carried.
Its captured frames are `packages/proof-editor/tests/fixtures/structural-carry/K-tab-b-offline-1-process.json`, which the row `carries through a captured SyncStep2` replays.
That directory's README gives the capture filter; keep its `step` field and never-sent frames.
In that order the room relays A's Tab to B's held reconnect before it answers B's SyncStep1, so B takes the copy and the delete of the item it replaces in one message.
Where b serves the previous release, `K-tab b-offline @typist-on-b` takes B's answer from b, which heads it with no answer-start message: the no-marker limit (`noMarkerLimitWhy`, `witness/cases.ts`), which the row asserts as `main`'s result measured at the merge base, `KEPT` lost (`noMarkerLimited`, `witness/expectations.ts`, class `lost as at main`).
That row fails itself unless B took that answer as its class and order read it (`answerTakingFault`), as each `b-away` row below does.
Each row of the limit, this one and `K-tab-delete-word-no-marker-limit b-away @typist-on-b` below, gives as its reason the limit and the decisions it rests on (`noMarkerLimitDecision`), and counts only once a person approves spec v34, since R5 of the approved v33 asks R3 of it.
Every other `b-offline` row's B takes this release's answer and keeps `KEPT` carried: the rows of one build, `@replacer-on-b`, whose B is on a, and `@rollback`, which runs every page on a.

`K-tab-delete-word-no-marker-limit` runs `b-away` instead, and only where b serves the previous release.
`DocWire.keepOffServer()` keeps B's reconnect off the server until B's process's room holds A's Tab, and `reachServer()` then dials it, so the room relays B nothing and B takes the Tab only in the answer to its SyncStep1.
ygo writes that answer as Updates and a closing SyncStep2, and the delete of the item A's copy replaces names clocks of the seed's client, whose every struct B holds, so it rides in the SyncStep2, after the Update that brings A's copy, whatever the answer's size.
The order records each message of the answer, with its bytes and what it inserts and deletes, and each Stateless message B's connection was sent (`answerTaking`, `e2e/witness/doc-wire.ts`), and fails the row unless the copy comes in an earlier message than the delete (`answerTakingFault`, `witness/expectations.ts`).
It also fails the row unless those Stateless messages fit the row's class: no answer-start message in `@typist-on-b`, and the answer-start message in `@replacer-on-b` (none there in a merge-base run), naming the marker (`no marker`, `marker present`) rather than a word (`answerStartFault`, `witness/expectations.ts`).
This release's page reads the answer as one arrival from the answer-start Stateless message that heads it, and a process of the previous release writes none.
So in `@typist-on-b` B reads the two messages apart, as `main` does, and A's copy brings back the KDROP B cut: the spec's compatibility limit, which the row asserts as `main`'s result (`noMarkerLimit` in `witness/cases.ts`, class `lost as at main`), `K-tab-delete-word`'s as measured at the merge base.
In `@replacer-on-b` B takes the answer of a, which this release's server heads with the answer-start message, and the row asserts KDROP cut.
The case has no rollback row and no writer-alone controls of its own: its sequence is `K-tab-delete-word`'s, whose controls run on one build.

`gestures.ts` tries a step's producers in order, reading each candidate's own settled tree on a fresh document and in a fresh writer context.
The record keeps each attempted producer's tree and the reason it did not make the step.
The selected producer then runs from a fresh seed; the single-writer controls use the same step, seed and producer order.
A programmatic producer is identified in the first line of its record in the generated report.
`C-programmatic` and its writer-alone controls instead read the mounted editor's cell content match and record `not producible` when its rule is exactly one `paragraph`.
They attempt no producer step, transaction or raw Yjs frame, and conclude nothing about content loss.
Their result names the source commit from `record.commits.source`, cites `@milkdown/preset-gfm/src/node/table/schema.ts` and `packages/proof-editor/src/table-editing.ts`, and keeps the observed rule in the order events.
If a tested schema admits two paragraphs, this assessment fails rather than reporting that the step is still impossible.
The summary's table and each record document's table distinguish that schema result from `loss`, `no loss` and harness errors.
An API producer's read-back may already contain another writer's released edit, so its producer check verifies its own target rather than requiring the earlier whole tree unchanged.
The final judge accounts for both writers' intended deletions and still records every other missing word, mark or box as a loss.
The header-row menu deletes the row; the separate header drag and Backspace case empties its cells and keeps the row.
The whole-table control first tries a table-node selection and Delete, then the API's block delete if the click did not select the table.
`C-drag`'s step is what a person's drag of the paragraph Intro onto the cell B1 does in Chromium, with the drop aimed at a point the view maps back into B1's paragraph.
Intro leaves its paragraph, which stays empty, for a new cell immediately before B1's cell; B1 stays unchanged in its own cell; and table repair appends one empty cell to every other row.
`draggedTableShape` (`e2e/witness/step-edits.ts`) is the step's check of the writer's own tree, in a producer trial and in the run alike, and requires exactly that tree: Intro's paragraph kept and empty, the new cell in B1's row right before B1, B1's own paragraph with its block id in the next cell, every row one cell longer, and each other row's added cell holding one empty paragraph.
Intro inside B1's cell, a cell of two paragraphs, the new cell anywhere else or a row left short is a producer that did not make its step, so an error.
The record names that change of the table's shape in the drag's producer entry (`tableShape`): each row's cell count before and after, the new cell, B1's cell and each padded cell.
It is no part of the judgement, which counts words, marks and box states as for every case, never cells.

### Named placements

`default` keeps the existing titles and placements.
In witness mode, the two-process file also runs each structural case and each order in every placement that applies:

| Suffix | Page assets | Socket/API process |
| --- | --- | --- |
| `@replacer-b` | Replacing page b, other page a | Replacing page b, other page a; API a |
| `@api-b` | Pages a | API b, pages a; only cases whose held steps hold an API write, and in a cross-build run only those whose API writes are neither a list-type replace nor a move |
| `@old-page-new-server` | Replacing page b, typist a | Replacing page a, typist b; API a |
| `@typist-on-b` | Pages a | Each page that types, deletes or toggles beside the structural edit b; replacing page and API a; cross-build only |
| `@replacer-on-b` | Pages a | Replacing page b; every other page and API a; cross-build only, for a case whose structural edit a page makes |

`@old-page-new-server`, `@typist-on-b` and `@replacer-on-b` split `pagePinCookie` from `apiPinCookie`, including in producer trials.
The raw observer used to prove a writer's release follows its socket, not its assets.
Keeping those sockets on different processes lets `both-local` prove the same two-room schedule.
The replacing writer normally makes the first held step: its delete, move, retype or promotion.
For API-plus-page header promotions, page variants place the page promoter; `api-b` places the API promoter, and `@typist-on-b` and `@replacer-on-b` put the page promoter on b.
Either page promoter can remove duplicates.
Single-writer controls keep their default placement and run on one process and on two.

With `DISPATCH_E2E_BINARY_B` set, b serves the previous release's server, and the file registers only `@typist-on-b`, `@replacer-on-b`, `@api-b` and `@rollback` rows.
Every page is this release's, loaded from a, and no list-type replace or move by the API goes to b: no requirement covers what a page of the previous release shows or does, and the previous server's results for those two API writes are read from that release's code, not asserted by a row.
Each of the first three asserts the result its case asserts on one build, while b's server applies and relays the frames of the page or the API it serves, the carry's among them, but for the two rows whose B reconnects with its socket on b, `K-tab b-offline @typist-on-b` and `K-tab-delete-word-no-marker-limit b-away @typist-on-b`, which assert `main`'s result as the no-marker limit (above).

`mainResults` in `witness/expectations.ts` keeps the words `main` lost in each case, order and process count that the witness's recorded runs at `main` hold, with each source record.
A merge-base row with such a record asserts exactly those losses on every judged surface, and the placement measured at the merge base.
A merge-base limit row with neither a record nor a measured result asserts that the typist's net added words are absent (`typed-word loss asserted; rest recorded`), and a row that would assert nothing so fails before it runs.
An after step that acts on the carried text, such as `K-tab-undo`'s Undo of `KEPT`, finds nothing where `main` loses that text, so the record keeps it with why (`notMade`) and the run is judged without it.
Deliberate-deletion controls still assert the same delete.

### Rollback

A cross-build collection adds `witness <id> <order> @rollback` for every structural case and order but `both-local`, whose two rooms need the pages on two processes.
The row reads what this release stored with the previous release's server alone: no page of the previous release loads, and no page or reader connects to b.
It stops b before it seeds and runs its case on a alone, every page and the API on a (`all-on-a`), which each record's `topology.placement` names.
Once it has read a's result, it closes a's raw observer, every reader and every writer page, stops a, and reads the stored state.
It then takes the length in bytes of b's log, starts b on the same database, attaches a raw room observer to b, waits one schema-admission re-check of b's own, and waits for b to settle.
It reads b's live Markdown, newest version and blocks (`GET /api/v1/artifacts/{id}/blocks`), and the path of each stored list item's first block (`GET /api/v1/artifacts/{id}/blocks/{block_id}`), each pinned to b, then the stored state again and each line b wrote to its log since it started.
The stopped process's intentional observer shutdown is not a probe error.
No process-local hook runs against a stopped process.
The driver's `finally` starts both processes again before the next row (`restoreProcesses`), including when an assertion fails or the row stops between stopping b and starting it.

The rollback judgement requires every stored word, formatting mark and checked state still present on b's room observer, in the stored document and in b's live and version Markdown, with placement checked again for carried rows.
Its findings must be empty.
Every close of the observer on b is a finding, whatever its code, and the stored state vector must not change across the rollback.
Every block of the stored tree read before b started must read back from b's blocks.
A block b lists by its id must cover, in b's live Markdown, the letters and digits of its stored text where it is a text block.
A table's rows and cells must be in that table's block, each cell with its opening words, and a task item must hold its box just before its first block.
b's blocks list no list item, so a list item's own block ID is read through b's block path of its first block: the node that path puts directly above that block must be a list item with the stored item's ID, and a stored list item whose first block has no block ID is a finding.
The blocks read and the paths give findings only, not a judged surface: the blocks' ranges index the live Markdown the judgement already reads.
No line b logged since it started may report a schema or admission refusal, a deletion, a repair of a document's stored history or a failed document room; a schema refusal includes a skip by one of b's readers (the block index, the refs forms index, the reference excerpts, an approval's carry, an issue's ask states) of a document holding an element b's build cannot read or outside the Proof schema.
`witness/rollback.ts` lists the messages of each kind that the files of `packages/envoy/internal/dispatch/docs` it names log, in this tree and in the release `--previous-release` builds for the merge base, each by the start of its `msg`.
b's log is `dispatch-b.log` in `DISPATCH_E2E_SERVER_LOG_DIR`, which `e2e/harness-pool.ts` sets for each stack in witness mode, and a rollback row fails where the stack names no such directory.
Do not set `DISPATCH_E2E_REUSE_SERVERS=1`: rollback needs the harness process controller.

### Merge-base controls and ordinary edits

`DISPATCH_E2E_WITNESS_MERGE_BASE=1` classifies each row by main's result and selects the full inventory within the spec.
Also set `DISPATCH_E2E_WITNESS=1` so Playwright selects the witness file.
The record's `expectation` and the list reporter's title (`[main: <class>]`) say which class:

- `lost as at main`: exactly the word losses `mainResults` records, on every judged surface, with the placement measured at the merge base, including
  `K-markdown-replace page-before-api`, where item 2 reads `KTARGET` and `KEPT` is lost;
  for a case `mainResults` does not record, exactly the losses and the whole document measured at the merge base (`atMergeBase` in `witness/cases.ts`), as in `K-api-move-list` and `K-api-move-list-adjacent`;
  for every other case and order, exactly the losses, the target's text, marks, boxes and list or table, the whole document around a list item, the runs of fixture words the judge reads inside other text (in `K-api-move-strong`, `K` and `LAST` within `KKEPTLAST`), and main's refusal of the API's write where it refused, that `witness/merge-base-results.ts` holds, which `bun e2e/witness/measure-merge-base.ts <merge-base records dir>...` reads from the merge base's records, single-build and cross-build alike, refusing a case and order whose records disagree;
  the marker-only producer's `page-before-api` rows, whose first read holds no typed word, are among them: `KEPT` lost;
  a case this release leaves as `main` gives it (`keepsMainResult`), such as `K-api-move-list-delete-second`, asserts that measured result at the head too;
  a case `knownLoss` lists names no placement, so its rows, at the head too, assert exactly the losses, duplicates and extras that the measurer reads from its records;

- `doubled header`: `AA1` and `AA2` in the two-header-delete rows;

- `deletion control`: the same delete as with the change, including `K-markdown-replace-rewrite`,
  `K-markdown-replace-delete-item` and the body-row/list-item deletes beside typing elsewhere;

- `recorded only`: a single-writer control, whose stored document and Markdown `compare-controls.ts` holds to the head's instead, and every row of a class the structural driver does not run, records its verdict and passes.

Where main leaves an after step nothing to act on, as in `K-tab-undo` and `K-tab-redo`, whose Undo takes out a carried `KEPT` that main never carried, the record keeps the step with why (`notMade`), and the run is judged without it.
Where main's server refuses the parked API write with `409 EDIT_LOST_TO_CONCURRENT_CHANGE`, as in `K-api-move-delete-item page-before-api`, whose page deletes the item that main's move rewrites, the row requires that refusal and then the document as the page left it.
Any other harness error still fails the row.

Build the merge base's server and dashboard, but run this checkout's harness and tests:

```bash
# From the repository root, in a build Job; BASE is the PR's merge-base commit.
packages/envoy/scripts/build-dispatch-build.sh --commit "$BASE" --out "$BASE_BUILD"
# From packages/dispatch; HEAD and previous builds use absolute paths too.
DISPATCH_E2E_WITNESS=1 DISPATCH_E2E_WITNESS_MERGE_BASE=1 DISPATCH_E2E_SERVER_BIN="$BASE_BUILD/envoy-dispatch" DISPATCH_E2E_SERVER_WEB_DIST="$BASE_BUILD/web" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/witness-base/one e2e/concurrent-witness.e2e.ts
DISPATCH_E2E_WITNESS=1 DISPATCH_E2E_WITNESS_MERGE_BASE=1 DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SERVER_BIN="$BASE_BUILD/envoy-dispatch" DISPATCH_E2E_SERVER_WEB_DIST="$BASE_BUILD/web" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/witness-base/two e2e/concurrent-witness.multiprocess.e2e.ts
DISPATCH_E2E_WITNESS=1 DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_BINARY_B="$PREVIOUS/envoy-dispatch" DISPATCH_E2E_WEB_DIST_B="$PREVIOUS/web" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/witness-head/cross e2e/concurrent-witness.multiprocess.e2e.ts
# Cross-build negative control: keep B's previous build, serve A's merge-base build.
DISPATCH_E2E_WITNESS=1 DISPATCH_E2E_WITNESS_MERGE_BASE=1 DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SERVER_BIN="$BASE_BUILD/envoy-dispatch" DISPATCH_E2E_SERVER_WEB_DIST="$BASE_BUILD/web" DISPATCH_E2E_BINARY_B="$PREVIOUS/envoy-dispatch" DISPATCH_E2E_WEB_DIST_B="$PREVIOUS/web" bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/witness-base/cross e2e/concurrent-witness.multiprocess.e2e.ts
```

Set `DISPATCH_E2E_WITNESS_SOURCE_COMMIT` to the build's source and `DISPATCH_E2E_WITNESS_HARNESS_COMMIT` to the harness commit in every Job.
`webDistOf("a")` honours `DISPATCH_E2E_SERVER_WEB_DIST`, so records name the dist actually served.
The preservation witness inventory is 590 rows on one process, 975 on two of one build, and 444 across builds: 175 rows of `@typist-on-b`, 117 of `@replacer-on-b`, 14 of `@api-b` and 138 rollback rows, one for each structural case and order but `both-local`, whose two rooms need pages on two processes, and but the no-marker limit.
Two-process variants add 294 rows to the 679 defaults.
Observer/store-gate controls are included in those totals and must pass before collection.
The two-process file also defines fourteen reporter rows in witness mode, described below.
A cross-build collection registers none of them, and they skip with an explicit restriction in a merge-base collection; they do not change the preservation inventory's orders or topologies.

Every ordinary control asserts no loss and that deliberately deleted words stay gone.
Move controls also assert the item's order/nesting through placement.
Retype controls compare the kept items' IDs, their unchanged descendants' IDs and paired changed untyped containers' IDs unmasked with that row's stored seed (`control-ids.ts`).
After the API's replace that changes only a list's type, the list holds no other ID of the seed: the new outer list takes a fresh one (`d-retype-ids`).
The whole-table and whole-list delete controls are held to the document they leave, `Intro` alone.
The outer retyped list is not a kept ID.
The four deliberate body-row/list-item deletes beside typing elsewhere live in the case table and run with their single-writer controls on both process counts.
`control:K-tab:api-move-paragraph` moves the top-level paragraph Intro after the list through the API alone.
This release's server cuts and pastes only a move that keeps a list item a list item, and rewrites every other moved block in place, as `main`'s does, so this control is the ordinary move whose stored document and Markdown bytes must equal `main`'s.

After head and merge-base collections, compare the ordinary rows (line 6: the controls and `K-api-move-paragraph`; and the four deliberate deletes beside typing elsewhere, `deliberateDeletes` in `witness/expectations.ts`) from the matching run directories:

```bash
bun e2e/witness/compare-controls.ts e2e/test-results/witness-head/one e2e/test-results/witness-base/one
bun e2e/witness/compare-controls.ts e2e/test-results/witness-head/two e2e/test-results/witness-base/two
```

The command prints one line per ordinary row (`same` or its first differing path/byte), exits 1 on any difference, missing row or missing/error record, and exits 3, printing `no control in either records directory`, where neither directory holds an ordinary row, so nothing was compared.
A row whose merge-base record is classed `not producible` prints `not compared, main cannot produce its step` and is no difference; where every row it holds is such a row, the command exits 3, printing `no control in either records directory that main can produce`.
It compares stored final trees with every `blockId` masked and each process's live/version Markdown bytes exactly.
The head's kept retype IDs are checked separately and unmasked against that head's seed, never against random IDs from another run.
Base has no ID check: fresh IDs there are the intended behaviour change.
Attachment copies are excluded; for reruns the newest record of each key wins.

A run of every row (`scripts/e2e/structural-witness-job.sh --rows all`) judges each row the merge base's run classes `recorded only` against the head's row of its title by their witness records: `bun e2e/witness/compare-rows.ts <row pairs>` reads a JSON array of pairs, each side's title, status and the directory its record was kept in, and prints one verdict a pair as JSON, `regression` with what the head's record holds beyond the merge base's (`lost`, `duplicated`, `extra`, `errors` or `order`), `no regression`, or `unjudged` with why, exiting 0, or 2 on a usage error.
The module's header holds the algorithm.

Before baseline collection, run the observer and store-gate controls alone, on each topology.
A Playwright run empties its output directory when it starts, so each run below writes under a directory of its own (`--output`, resolved from this package), and no run deletes another's records:

```bash
DISPATCH_E2E_WITNESS=1 bunx playwright test --config=e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --output=e2e/test-results/witness-controls/one e2e/concurrent-witness.e2e.ts --grep 'witness control:(observer|store-gate)'
DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config=e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --output=e2e/test-results/witness-controls/two e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness control:(observer|store-gate)'
```

Do not collect witnesses if either control fails.
The observer control proves each raw observer receives new editor words while sending only authentication and SyncStep1, never content.
The store-gate control proves each local room edit arrives while storage stays at the seed, and that the held API edit completes after release with every word in storage and fresh pages.
Both use the default settlement delay.
After those controls pass, collect every case without stopping at the first preservation assertion:

```bash
DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/witness-head/one e2e/concurrent-witness.e2e.ts
DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/witness-head/two e2e/concurrent-witness.multiprocess.e2e.ts
```

The report reads both collection runs' records, and none of the controls':

```bash
bun e2e/witness/report.ts --records e2e/test-results/witness-head --out <dir> --job <name> --command <text> --whole-records <text> --link-base <text>
```

Preservation assertions alone may make a baseline run exit nonzero.
Keep that exit status and every corresponding loss record; any missing record or other error prevents the witness check from passing.

### The production deliberate-delete reporter

`witness/report-rows.ts` reuses `prepareSteps` and `runWitness`.
It watches the original live pages through wrappers around `PreparedStep.run`; it creates no model editor or mock SDK.
The pages run production `createEditor` → `createDeliberateDeleteReporter` → `rumMark` → the real Datadog SDK → Dispatch's `/api/v2/rum/forward` → the loopback receiver.
`deliberate-delete-report.json` attaches the actions the receiver retained, with their full contexts, how many events of each type it retained, the observed SDK forward batches and answers, page warnings, Yjs identities, and delete-to-delivery times.
The witness record alongside it holds the source/harness/serving commits, transport frames, final stored tree, Markdown and reloaded/fresh readers.
The Job name and uploaded results are supplied by the caller, not invented by the row.

From a row's start of its keeping (`POST /_proxy/rum-events/start`) to its stop, the receiver retains every event of each batch Dispatch forwards, and the row reads the deliberate-delete actions among them.
The positive rows require `type=action`, `action.type=custom`, and `action.target.name=dispatch.editor.deliberate-delete`.
Their context, minus the `web_build` the web app adds to every event, must deep-equal `{case}`, or `{case,element_length,target_length}` for a fallback.
That `web_build` must equal `entryChunkOf(webDistOf(the reporting page's process))`, read independently.
The action must contain none of the recorded document block IDs, words of the case and characters a step deletes or types (`caseText`, `witness/report-evidence.ts`), whatever their length.
One of four characters or more must be nowhere in the event, and a shorter one nowhere as a word of its own, with no letter or digit beside it; the page's build is masked first, since a run of its hash can read as a short word.
The action must contain no Yjs client of an item a frame of the run names (`clientsOf`), so no item ID, as `client:clock` or as `{client,clock}`.
Counts are per compensating delete of the pasted element, not per descendant.

| Exact row title after `witness ` | What it checks |
| --- | --- |
| `c-report:fresh-character-at-end` | The end-of-text case, on the azb seed's last letter: B deletes the b at the end of azb; A takes the delete, so its copy reads az, Tabs and types a fresh A-owned b at the copy's end; B takes the copy and fresh b together, deletes that b, and B's page reports one `fresh-character` action; final nested item is az |
| `c-report:paste-list-item` | A saves KTARGET with its item block ID, takes B's intentional delete, then reinserts the saved item with that ID and a fresh Yjs element; B deletes the stale paste once |
| `c-report:paste-row` | The same for the last body row B1/B2, not a header promotion; the final table retains only the header and A1/A2 |
| `c-report:alignment-fallback` | B's K+999a element against A's 999a+1002q copy, made in one programmatic transaction, takes the fallback once with lengths 1000/2001; final text is exactly K+999a+1002q |
| Each of those four with ` @tracking-off` | Identical document and transport assertions after the SDK's real consent is set to not-granted; no action after the flush boundary |
| Each of those four with ` @no-user` | Identical document and transport assertions after the app clears its RUM user, so the page's own tracking is off; no action after the flush boundary |
| `c-report:no-report-fresh-inside` | B deletes z from azb; A takes the delete, Tabs and types a fresh A-owned z right after the copy's a; B takes the copy and fresh z together and keeps that z, which is no copy of B's logged delete; B sends no delete of it, neither page sends a deliberate-delete action, and the final nested item is azb |
| `c-report:no-report-carry` | Normal K-tab carry keeps KTARGETKEPT in the nested item and sends no deliberate-delete action |
| `c-report:no-report-own-delete` | A's own deliberate KLAST deletion stays deleted and sends no deliberate-delete action |

The two azb rows differ only in where A types: a letter typed at the end of the copy has no right origin, so Yjs can merge it into the copy's item, and the carry reads it as the copy's own letter, which B deleted; a letter typed inside the copy is a later letter, not a copy (`packages/proof-editor/tests/structural-carry.test.ts` case 8).
`no-report-fresh-inside` runs through the report rows' own assertions with tracking on alone, since it sends nothing with tracking on.
The saved item and saved row producers, and the fallback's one-transaction append-and-nest producer (`programmatic-sink-type`), are explicitly **programmatic**.
The saved item and saved row producers save the live node JSON before deletion, refuse to paste while its logical ID is still present, and insert through the mounted view's own schema and transaction.
A normal table clipboard paste drops the row wrapper, so it cannot prove preservation of the row ID.
A person's 1,002 keystrokes leave as many updates, so the fallback row's copy and typing would reach B's carry in pieces; one transaction of A's mounted view makes the one remote transaction with one element that the fallback needs.
The two azb rows and the fallback row use the existing `b-offline` reconnect schedule, not a fabricated SyncStep2.
Their frame checks require the first incoming frame that holds any of the other writer's held step to hold all of it, including its fresh copy.
That frame may be the room's broadcast update on the reconnected connection or the reconnect's SyncStep2: the carry accepts either merged delivery, as `packages/proof-editor/tests/structural-carry.test.ts` case 8 does.
The end-of-text check also identifies the fresh A-owned b and B's outgoing deletion of its exact Yjs item; the inside check identifies the fresh z and requires no outgoing deletion of it.
Each deliberate-delete-to-remote-delivery interval must be below 60000 ms; where B deletes nothing, the first frame it took of A's step, or the release of its held frames where later, is the delivery.
The generic word judge may call the removed fresh b a loss; these rows assert the stated limitation and exact placement instead of calling `witnessRow`'s generic no-loss assertion or adding a known loss.

The rows require two same-build processes, dev sign-in, and the harness's RUM fixture.
They explicitly skip under OIDC, with `DISPATCH_E2E_BINARY_B`, with a separate B web dist, or in merge-base mode.
A same-build run missing the fixture fails while waiting for the real SDK's issue route view and Alice/Bob user; it does not pass with an empty receiver.
`@tracking-off` takes the SDK's consent away: the page's own tracking, `rumTracking()`, which checks loading and login, still holds, so the reporter builds its action and the SDK drops it.
`@no-user` posts the sign-in channel's word that the writer signed out in another tab (`{signedOut, tab}` on `dispatch-sign-in`), on which the app clears its RUM user.
The session cookie stays, so the page keeps editing with `rumTracking()` false until its reload, and the row requires the SDK to track no session and no user before the page's first step.
The page-code unit tests (`web/src/lib/deliberate-delete-report.test.ts`) hold the disabled reporter to no context and no reporting function for each kind, one row each.
They also run a real fallback through the page's editor (`createEditor`), with tracking off to one `enabled()` and no `report`, and with tracking on to one report of both lengths.

The driver's real writer reload is the page-exit flush boundary.
No synthetic `PageTransitionEvent` is used: SDK 7.19.0 ignores an untrusted one.
Listeners are installed before edits; receiver reads wait until all writer contexts are closed and the proxy/receiver have stayed quiet for 6000 ms, longer than Dispatch's 5-second intake timeout.
An immediate empty GET is not the tracking-off oracle.
Each row requires every watched page's flush (`flushFailures`): the run reloaded the page after it took the other writer's step, a page whose SDK tracked it posted a batch from that step to the reload, and the reloaded page's SDK posted a batch Dispatch forwarded.
So a tracking-off row's empty receiver is not a forward that delivered nothing.
A page's batches are those Playwright reports of its context and those the proxy logged with an event of the page's SDK session (`rum` of `GET /_proxy/requests`, `e2e/round-robin-proxy.ts`; `pageBatches` in `e2e/witness/report-evidence.ts`): Playwright can report no request of the batch the SDK sends as the page exits, though Dispatch forwards it, and that batch can be the page's only one from the step to the reload.

The two new corpus seeds are `witness-R-azb.md` and `witness-R-fallback.md`; the end-of-text row takes the azb seed's last letter in place of a seed of its own.
Regenerate the shared fixtures in a build Job before running the tests; never hand-edit `fixtures.json`.
From the repository root, then `packages/dispatch`, respectively:

```bash
(cd packages/envoy/internal/dispatch/pmdoc/gen && bun run gen && bun run check)
```

```bash
# From packages/dispatch, with contracts and web/dist already built.
DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/c-report/all e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness c-report:'
# Each positive row alone; replace fresh-character-at-end by paste-list-item, paste-row or alignment-fallback.
DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/c-report/fresh-on e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness c-report:fresh-character-at-end$'
# Each consent-off row alone, with the same four row-name choices.
DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/c-report/fresh-off e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness c-report:fresh-character-at-end @tracking-off$'
# Each no-user row alone, with the same four row-name choices.
DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/c-report/fresh-no-user e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness c-report:fresh-character-at-end @no-user$'
# The three no-report rows.
DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/c-report/no-report e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness c-report:no-report-'
```

#### Reporter negative controls

Run each mutation in a **fresh disposable source checkout** in a build Job, from the repository root, after its unmodified counterpart passes.
Each control below names the file and the code it changes, and you write that change by hand in the checkout.
Each mutates production code or the real SDK consent path; the validator unit tests are not substitutes for these browser controls.
Build the mutated web bundle before the browser command.
Keep the failed run's output and attachments, then discard that checkout rather than reusing its mutated bundle.

Remove both production report calls in the carry's plugin (`packages/proof-editor/src/structural-carry-plugin.ts`): the fallback's report of its two lengths after its warning (`this.report("alignment-fallback", [element, target])`, which asks `enabled()` itself before it calls the reporter), and the loop that reports each compensating delete the page made (`reporter.report(each.kind)`).
Each of the four positive rows must fail its receiver action-count assertion.

```bash
(cd packages/dispatch && bun run build:web && DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/c-report/control-removed e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness c-report:(fresh-character-at-end|paste-list-item|paste-row|alignment-fallback)$')
```

Add to `reportRuns` (`witness/cases.ts`) a copy of the `fresh-character-at-end` run named `fresh-character-at-end-kept`, whose expectation adds `kept: true`.
That row must fail its action-count assertion (`1 dispatch.editor.deliberate-delete action(s) where 0 was wanted`), which the report rows assert before the document and the frames: a page that deletes a fresh character fails the assertions of `no-report-fresh-inside`.

```bash
(cd packages/dispatch && DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/c-report/control-kept e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness c-report:fresh-character-at-end-kept$')
```

Make the page delete the fresh `z` of `no-report-fresh-inside`: in `explainLogged` (`packages/proof-editor/src/structural-carry-alignment.ts`) the count rule takes any live fresh letter of the replacing writer with the logged character's content, whatever its look and whether or not she typed it into her copy afterwards, and `Carry.explain` (`structural-carry.ts`) hands it no members of the copy.
That row must fail its action-count assertion (`1 dispatch.editor.deliberate-delete action(s) where 0 was wanted`), which the report rows assert before the document and the frames.

```bash
(cd packages/dispatch && bun run build:web && DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/c-report/control-fresh-inside e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness c-report:no-report-fresh-inside$')
```

Leak a short word of the document into the real action: the reporter's `report` (`packages/dispatch/web/src/lib/deliberate-delete-report.ts`) adds `text: "b"` to the context it hands `rumMark`.
The positive row of each word must fail its no-content assertion (`holds the document's <word>`) beside its context assertion: `text: "b"` the fresh-character-at-end row, `text: "B1"` the paste-row row and `text: "K"` the alignment-fallback row.
For a block-ID leak, add `block_id: document.querySelector(".ProseMirror li[data-block-id]")?.getAttribute("data-block-id")` in place of `text`, which reads a real item's ID from the mounted document; the fresh-character-at-end row must fail the same way.

```bash
(cd packages/dispatch && bun run build:web && DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/c-report/control-leak e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness c-report:fresh-character-at-end$')
```

Leak a Yjs item ID.
In the carry's plugin, the loop that reports each compensating delete hands the reporter the deleted item's client and clock (`[each.id.client, each.id.clock]`) as a second argument, and the fallback's report names the page's own client (`this.doc.clientID`) in place of the element's length.
In the reporter, the context of a `fresh-character` or `paste` report that comes with those two numbers adds them as `item: "<client>:<clock>"`.
Each of the four positive rows must fail its item-ID assertion (`holds the Yjs client`).

```bash
(cd packages/dispatch && bun run build:web && DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/c-report/control-leak-item e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness c-report:(fresh-character-at-end|paste-list-item|paste-row|alignment-fallback)$')
```

Add a field beside the case: the reporter's `report` adds `source: "carry"` to the context it hands `rumMark`.
Each of the four positive rows must fail its context assertion (`holds the context … beside web_build`) and nothing else.
Reporting the element's length as the target's (`target_length: lengths[0]` in `contextOf`) must fail the alignment-fallback row the same way.

```bash
(cd packages/dispatch && bun run build:web && DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/c-report/control-field e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness c-report:(fresh-character-at-end|paste-list-item|paste-row|alignment-fallback)$')
```

Send while the row has withdrawn consent.
Removing the reporter's tracking check alone cannot do this: `rumTracking()` remains true, but SDK consent rejects the action.
This control deliberately breaks the SDK-consent safeguard at the production send boundary, `rumMark` in `packages/dispatch/web/src/lib/rum.ts`.
After its tracking check, a `dispatch.editor.deliberate-delete` mark with the SDK loaded sets the SDK's consent to granted and returns, and a timer sends the action once the SDK's `getInternalContext()` reports a renewed session, trying every 20 ms at most 100 times.
It fabricates no RUM event and posts nothing directly to the receiver.
Each of the four consent-off rows must fail its no-action assertion, not its initial consent precondition.

```bash
(cd packages/dispatch && bun run build:web && DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/c-report/control-consent e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness c-report:.* @tracking-off$')
```

Send while the app has no signed-in user for its RUM.
The reporter's `enabled()` answers true and its `report` drops its tracking check, and `rumMark` makes the previous control's consent grant and send before its own tracking check.
Each of the four no-user rows must fail its no-action assertion, not its precondition.

```bash
(cd packages/dispatch && bun run build:web && DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/c-report/control-no-user e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness c-report:.* @no-user$')
```

Point the SDK at a path Dispatch does not forward, so no batch of any page reaches the receiver: in `rum.ts`, the SDK's `datadogRum.init` takes as `proxy` the configured forward's path with `-unrouted` appended.
Each of the four positive rows must fail its action-count assertion (`0 dispatch.editor.deliberate-delete action(s) where 1 was wanted`), which the report rows assert before the flush.
Every other row must fail its flush assertion (`each watched page's flush`), the tracking-off, no-user and no-report rows alike, whose receiver is empty in a passing run too.

```bash
(cd packages/dispatch && bun run build:web && DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WITNESS=1 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list --output=e2e/test-results/c-report/control-no-forward e2e/concurrent-witness.multiprocess.e2e.ts --grep 'witness c-report:')
```

Allocate the context before the production reporter's tracking check, without sending while disabled: the reporter's `report` builds its context first, and hands that context to `rumMark` after the check.
This builds both delete contexts and the fallback context containing its two lengths.
The reporter's off-path unit rows must fail, one for each case: `fresh-character`, `paste`, `alignment-fallback`, `answer-bound`, `no-marker-reconnect` and `relay-race-withheld`: each hands the reporter a context builder that records its calls, and a browser's empty receiver cannot observe an allocation.

```bash
(cd packages/dispatch && bun run test:web web/src/lib/deliberate-delete-report.test.ts -t 'with tracking off, the reporter of')
```

Report a fallback without asking `enabled()` first: in the carry's plugin, the fallback's report calls the host's reporter itself (`this.reporter?.report("alignment-fallback", [element, target])`) in place of `this.report("alignment-fallback", [element, target])`, which asks `enabled()` first.
The page-code unit rows that run a real fallback through the page's editor must fail: with tracking off `report` is called, and with tracking on `enabled()` is not asked.

```bash
(cd packages/dispatch && bun run test:web web/src/lib/deliberate-delete-report.test.ts -t 'a real fallback on the page')
```

Keep only the actions of each batch in the receiver: `receiveRum` in `packages/dispatch/e2e/round-robin-proxy.ts` keeps only the events whose `type` is `action`.
The receiver's harness rows must fail.

```bash
(cd packages/dispatch && bun run test:harness e2e/__tests__/round-robin-proxy.test.ts -t "the RUM fixture's receiver")
```

## The task-comment drawing rows

`e2e/task-comment-drawing.e2e.ts` and `e2e/task-comment-drawing.multiprocess.e2e.ts` drive each production surface that draws a stored text's tree with the task form's comment, `<!-- -->` alone in the first paragraph of a checked or unchecked task.
The surfaces are the live editor, a closed issue's current document, a stored version from its tree and from its Markdown, and an ask's card question in one piece and in slices.
They also include the Inbox short row with its title and control name, the palette's document and ask hits, a reference's hover card and the `[[` picker's ask row.
They also include the graph excerpts a read of the reference graph answers (`GET /api/v1/references`): a project document's Referenced by list, each long excerpt clamped and then opened, and the `[[` picker's block rows.
Those excerpts are document blocks' stored cuts, which the authenticated `_test/block-cut` hook writes on Dispatch A's own port, a comment block's stored cut, and an ask's question head, which the read cuts.
The `excerpt-kept` rows also read an ask hit's answer start in the palette, and a mention inside a task form, whose excerpt must be the heading that holds it, alone.
They also read a mention in the `title` of a callout over the task form, in the spec of an issue its real create writes, so the live text equals the stored version.
The unindexed callout's spec is the stamped text, whose comment is alone in its paragraph; its twin with words after the comment shares its first 480 runes, which end right after the comment, and a mention's stored cut is those 480 runes.
So the row stands for a cut an earlier build stored from live text that differed from the stamped version only past the cut, which the real save of the stamped text reproduces byte for byte.
A callout whose id is past a graph node's bound (`text.MaxBlockIDBytes`) is no block of the graph, so the document's own mention edge serves that cut, which no text proves: the comment keeps its node and misses with the cause `no proven whole text`.
The indexed callout's spec has words after the comment, and the callout of an ordinary id is the mention's block edge, whose stored cut is decided on the block's latest recorded text, which its SHA-256 proves: the row reads that text from the database at the read, asserts it is the live text's callout, and expects the node kept and no miss.
The controls are the bodies whose display read drops comments, a preview holding its source while a parse is owed or because its drawing failed, and the source outputs no drawing touches.
Each row is named `task drawing/<row>` and attaches its evidence as JSON (`RowEvidence`, `e2e/task-drawing/surfaces.ts`), a failing row too.

No row reads the server's log, which a run of one stack writes to the run's own stderr.
Each graph excerpt row's evidence names instead, for each excerpt of each read, the `log/slog` lines the server owes (`owedExcerptLog`, `e2e/task-drawing/excerpts.ts`).
For body reads it records the observed request's identity and start/end times; the checker assigns each physical log record to at most one request and refuses ambiguous attribution.
One is `dispatch: a graph excerpt's cut holds the task form's empty comment`, with `node_kind`, `node`, `comments` and `hidden`.
The other, for an excerpt that keeps the comment with no whole text to decide it, is `dispatch: a graph excerpt keeps the task form's empty comment with no whole text to decide it`, with `cause` (`gone source` or `no proven whole text`), `node_kind`, `node` and `comments`.
An excerpt read in the body mode, such as a comment's block, owes one excerpt event per read whose cut holds `<!-- -->`, and no miss event.
That path counts the cut's literal comments without task-form classification or a whole-text lookup; its existing body drawing stays unchanged.

The helpers are `e2e/task-drawing/`:

- `fixtures.ts`: the corpus forms and negative shapes, the near set, and the search-origin sources of `packages/envoy/internal/dispatch/api/testdata/search_task_origins/`, with their eligible ordinals (`task-comments.json`, the oracle only) and the cut captured at f6e969538d9747d457ad3cf40e39593b7e7e07c6 (`main.json`), which the head's cut must keep.

- `seed.ts`: a document by its published write, or by the authenticated `_test/stored-version` hook on Dispatch A's own port after the published write's answer is recorded, with the generator's Yjs update for either the corpus or the near set.
  The stored-version hook uses `processHook` (`e2e/witness/surfaces.ts`).

- `paint-probes.ts`: the tree each drawing function was handed in the built page.
  It finds `paintInlineMarkdown`, `paintBlock`, `replaceBlockInSlices`, `buildBlockInSlices` and `plainLines` through the build's hidden source maps (`web/dist/source-maps/`) and serves each chunk with one statement at each function's start that reads its arguments and changes none.
  A function the maps do not place fails the row, and so does a chunk served with bytes other than the dist's, which is served unprobed.

- `excerpt-seeds.ts`: the graph excerpt sources and their stored cuts, which the authenticated `_test/block-cut` hook writes through the same `processHook`, and the wait for each edge to be indexed.
  A citing document is created on Dispatch A, and its cuts are hooked only once no index pass, block-index or reference forms, will index it again; each row reads every hooked cut back before each build reads it (`expectCutsHeld`).
  Its cuts include c-drawing's over-wide-table, weighed-limit and guard-stopped texts, and the picker's ask holder lists its question's block as an ask's part.

- `excerpts.ts`: the Referenced by list's and the picker's reads, each excerpt's tree checks, the log lines each read owes, and what decided each callout mention's comment as the database holds it at the read (`expectCalloutProvenance`).

- `mounts.ts`, `surfaces.ts`, `trees.ts`, `rows.ts`: the mounts, the reads of a page, the JSON tree checks and the checks the two files share.

- `builds.ts`, `keys.ts`: the two contexts pinned to Dispatch A, the reference answers and the page opener, and the caret placement and the reading after each step.

- `drawing-editor-rows.ts`, `drawing-source-rows.ts`, `drawing-excerpt-rows.ts`: the one-process rows' editor reads (the live editor, the current document read-only, a stored version drawn from its tree and from its Markdown, a definition's browser parse and the read-access selection), source-output reads, including the pending and failed fallbacks, and graph-excerpt reads.

- `reference-rows.ts`, `transitions.ts`: the multiprocess file's shared row drivers, and its keyboard, input-method and selection steps.

- `transitions-hiding-off.ts`, `transitions-hiding-off.json`, `capture-transitions-hiding-off.sh`, `hiding-off.patch`: the expected document and selection after each transition step, what the step does when the comment is shown. The script re-records the file from this tree with `hiding-off.patch` applied (comment hiding switched off in the browser and the server), asserting every html node of every step drawn shown: `bash packages/dispatch/e2e/task-drawing/capture-transitions-hiding-off.sh` from the repository root.

The `task drawing/read-access selection` row of the one-process file opens each form as its stored version and, its issue closed, read-only, and drags the mouse from just past the task's box into the block after the task's first paragraph.
The page's selection must cover the comment's element, read from the DOM range the browser selects, and the element must draw no mark and paint no glyph: the live editor's mark of a selected comment draws in an editable view alone.

The one-process file runs in the `chromium` project, and its `task drawing/inbox-question` row in `iphone` as well:

```bash
cd packages/dispatch
bunx playwright test --config=e2e/playwright.config.ts --project=chromium --workers=1 e2e/task-comment-drawing.e2e.ts
bunx playwright test --config=e2e/playwright.config.ts --project=iphone --workers=1 e2e/task-comment-drawing.e2e.ts --grep 'task drawing/inbox-question'
```

The multiprocess file runs when both processes serve this tree, as in CI's dashboard run; its contexts are pinned to Dispatch A, and its seeding writes go through the round-robin proxy, so either process may take them.
A compact surface's words must equal the head's drawing of a copy of its own answer with exactly one identified comment atom removed, and that atom's ordinal taken out of a cut's eligible ordinals beside it (`serveReference`, `e2e/task-drawing/builds.ts`), so the copy hides nothing: the card question in one piece and in slices, the Inbox short row and its title and control name, the palette's document and ask hits with an answer's start, a reference's hover card and the `[[` picker's ask row.
A negative shape or a control, of which the reference takes nothing out, must draw as the reference does and show each of its comments.
The editor, version, source-fallback, body and graph-excerpt reads run in the one-process file; the server leaves a graph excerpt's hidden comment out of its tree, so a reference copy would take nothing out of it.
Each transition seeds the fixture's own tree and block ids through Dispatch A's stored-version hook, which refuses a tree the head does not accept and records the task count.
A fresh reader of the document's socket holds no editor and sends an empty state vector.
It applies the server's updates through the first SyncStep2, which ends that first sync answer, and the full decoded tree must equal the fixture's tree before the first key.
The remote-text transition opens a peer page, bob's, on the same server; after each of the peer's keys the head's tree must become the peer's before it is read, and each reading is recorded with the Yjs updates the peer sent since its key.
The input-method rows place the caret before and after the comment, compose a kana word with `Input.imeSetComposition` on the page's CDP session and commit its converted form with `Input.insertText`.
They read the drawing at the start, after every composition update and commit, and after Enter or each Backspace of the rows that continue with those keys.
The selection rows, `task drawing/transition arrow-right-before`, `shift-arrow-right-before` and `arrow-left-after` in each form, place the caret before the comment and press ArrowRight, which puts a node selection over it, or Shift+ArrowRight, which puts a text selection over it, and then ArrowRight, or place it after the comment and press ArrowLeft, which puts a node selection over it, and then ArrowLeft.
After each key the editor's selection must be that selection over the comment and then the caret past it.
The page's selection must cover the comment and its box draw a mark the width of a caret while that selection stands, and neither at the start nor once the caret is past it, and the box must paint no glyph of the comment in any of the three.
The mark is read from the element's computed outline: its style, width and colour, and the extent it outsets from the box (`DrawnMark`, `e2e/task-drawing/surfaces.ts`).
An outline on an element that is not visible, or that is or lies inside an element at opacity 0 (`checkVisibility`), is drawn where no reader sees it, so it counts as no mark, and a mark wider than `CARET_MARK_MAX_WIDTH`, 3 px, is no caret's width and fails the row.
After every step of every transition, each `html` node must draw as the predicate reads the editor's own tree, and each comment the head hides must draw a mark the width of a caret, and the page's selection must cover its element, exactly while the editor's selection covers it (`expectMarksFollowSelection`); and the document and the selection must equal the step's entry in `transitions-hiding-off.json`, so a key that edits differently while the comment is hidden fails the row, naming the step.
Every read step is recorded in the row's evidence.
CI's multiprocess job runs the file with its other multiprocess specs in two concurrent one-worker dashboard shards (`e2e/multiprocess-run.sh`); to run it alone:

```bash
cd packages/dispatch
bun run e2e:multiprocess:run -- --project=chromium --workers=1 task-comment-drawing.multiprocess
```

Every command runs after `bun run build:contracts` and a built `web/dist`, whose `source-maps/` the probes read.

## Projects

`e2e/playwright.config.ts` declares the projects.
In a one-process run, `chromium` runs every spec except the two plain-HTTP specs, the multiprocess specs, the wall-clock specs (`aloneProjects` in `e2e/playwright.config.ts`), the view-switch timing spec (`viewAckTimingProjects`, the same file), the one `chromium-bus` takes (below), the nesting-layout specs `chromium-layout` takes (below), `visual.e2e.ts`, `ask-card-pictures.e2e.ts` and the stubbed layer's own (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
The three stub projects run that layer.
Within the specs it selects, `chromium` leaves out the `@phone-only` rows and the WebKit phone Delivery row (`webkitPhoneDeliveryRow` in `e2e/playwright.config.ts`).

`e2e/conversation-refresh-retention.e2e.ts` holds comment responses to check that older ask and handoff controls keep their original elements and local state when a refresh adds another page.
It also moves a thread above an already-read cursor and checks its original Reply field through the complete walk that omits it and the owed refetch.
The two rows in `e2e/conversation-page-boundary.e2e.ts` cover an arriving root during the first read and an open Reply displaced to the next page.

`e2e/deep-layout.e2e.ts` draws the seven documents named by `DEEP_DOCUMENTS` on an issue's spec, on version 1 of it and on a priority's description at 1280 by 720, and `e2e/shallow-layout.e2e.ts` opens every other corpus document as a stored version at each of 1280 by 720 and 390 by 844.
Their head comments name each step, and `e2e/nesting-layout.ts` holds their readers.
They and `e2e/margin-ask-layout.e2e.ts` run only in `chromium-layout`. CI divides the rows across `//packages/dispatch:e2e_layout_shard_1` and `//packages/dispatch:e2e_layout_shard_2`, apart from the other spec groups ([layout job](../../../.github/ci-notes/dispatch-browser.md#layout-job)). Each step or document has its own deadline within the Playwright test.
The deep rows attach a JSON record and screenshots under each row's output directory, and the shallow rows a JSON record.
The shape comparisons keep heading levels and container boundaries, so replacing a heading level or merging sibling items changes the verdict.
Reading rectangles can force layout inside skipped content without making its text visible.
The shared browser readers therefore distinguish native box occupancy, content exposure and each element's visibility; `contentVisibilityAuto` stays off so ordinary offscreen text is not missing.
The visibility controls reject hidden headings while retaining boxless visible overrides and drawn empty or zero-width blocks.
A separate control folds and unfolds a deep list through its real outline control, verifies the product's `hidden="until-found"` state, and keeps the model and stored document unchanged.
Room measurements omit undrawn text, but line blockers keep hidden or transparent boxes that still consume space.
Each level's widest-font calculation still includes every stored text block, including empty and undrawn descendants.
Shallow stored-tree and block-box comparisons retain those nodes and compare their drawn bits, so hiding a base-drawn block at the head is a difference, never an eligibility exclusion.
Only the head must match the stored tree: a real base's layout and text room alone decide eligibility, and its actual drawn blocks are the geometry reference.
An always-run shallow control opens an independent gate-free page with a different rendered source tree and requires a 2 px head shift to remain a comparison failure, including without an optional base build.
After typing, the caret reading requires editor focus and a collapsed DOM selection synchronized with the model at the required last/deepest target's end.
It measures that DOM range's own exposed rectangle inside the column and does not substitute model coordinates or an earlier visible target.
`e2e/deep-layout.e2e.ts` also holds two independently selectable ask rows: `an open ask in a 33-deep list keeps twenty characters of room` and `an open ask in 60 nested quotes keeps twenty characters of room`.
Both take their Markdown and expected parsed shape from the shared fixture table.
The first reads `ask`, `ask-in-list-nested-8-deep` and `ask-in-list-nested-33-deep`; the second reads `ask-in-quotes-nested-60-deep`.
The closed ask rows compare their full authored structural DOM, including folded source-option lists, and separately require the question's text to be drawn.
All four cases check the question's room, and both narrow cases put back a frame gate that counts its left side alone as a negative control.
The top-level and 8-deep cases also compare the frame's geometry with the base, and the 33-deep case checks that removing the nesting gates reports the editor's page-scroll.
The nested-ask corpus documents remain in the shallow rows' selection too.
`e2e/shallow-layout.e2e.ts` also holds one row that reads the corpus documents that hold a list or a quote until its 2 px control has parted a kept one from the base at each window.
The deep and shallow specs compare against a base, and each record names it.
By default the base is the head's own page with the nesting gates taken out of its stylesheets (`nestingGates` in `e2e/nesting-layout.ts`).
With `DISPATCH_E2E_LAYOUT_BASE_WEB_DIST` set, the base is another build's web dist: each row opens a second page whose document, scripts and stylesheets come from that dist, against this run's server, and refuses a base page that holds a nesting gate.
Build the base and run the layout specs against it, from the repository root, with the harness's Postgres provider set as above:

```bash
packages/envoy/scripts/build-dispatch-build.sh --commit <base> --web-only --out "$TMPDIR/layout-base"
cd packages/dispatch
DISPATCH_E2E_LAYOUT_BASE_WEB_DIST="$TMPDIR/layout-base/web" \
  bun run e2e -- --project=chromium-layout
```

`iphone` runs, from those same specs, only the tests tagged `@phone` (written at the end of the
test's or its `test.describe`'s title). A phone width is one under 768 px. A test takes the tag
only where the phone can change what it asserts: its layout, touch (`e2e/touch.ts`), a surface
only a phone has, a row only a phone runs, or a request count `iphone` got wrong; not where it
only reaches the same control by another route. `iphone` does not replace the check on a real
phone (packages/dispatch/README.md, "Phone check"). `iphone`, `webkit` and `firefox` pick rows by title tag, so a test
that loses its tag drops out of them with no failure: read a project's rows with
`bunx playwright test --config e2e/playwright.config.ts --project=<name> --list`. And
`e2e/__tests__/row-configurations.test.ts` refuses a row that runs twice in one
engine, viewport, origin and server-process count. The iPhone project uses Chromium with iPhone
13 viewport, touch, and user-agent emulation.

The components-write row in `architecture.e2e.ts` carries `@phone` because removing its saved
row can shorten the page below the reader's current offset.
The two live-loss send rows in `keyboard-agents.e2e.ts` carry it because conversation growth
above the composer can trigger native scroll anchoring at the narrow layout.
Both send timings run: after the sending state renders, and before that render.
These rows require unchanged window and box offsets, not only an absence of focus or scroll calls.

A deployed run (`bun run e2e:deployed`) uses the
same projects but the three stubbed ones, the three `-alone` ones, `chromium-view-ack-timing` and
`chromium-bus`, so its `iphone` project also runs only the `@phone` tests, and it holds no
wall-clock or view-switch timing row: that command names no project, and the three wall-clock
projects and `chromium-view-ack-timing` are out of the default selection. A deployed
run holds every row of its projects but the wall-clock ones, which are a run of their own, under
the same base URL:
`bun run build:contracts && PLAYWRIGHT_BASE_URL=… bunx playwright test --config e2e/playwright.config.ts --project=chromium-alone --project=firefox-alone --project=webkit-alone --workers=1`,
which is `bun run e2e:clock` less the SPA build that script runs first and a deployed run has
no use for. `bunx` and not a bare `playwright`, which is on no PATH here (`command -v
playwright` in this package exits 1), and `build:contracts` because a fresh checkout has no
`@legion/contracts` build for the configuration to load - the same build `bun run e2e:deployed`
runs before its own Playwright command. The stubbed layer is left out of a deployed run because
it replays a recording
against a build this checkout made, which says nothing about a deployed image, and because that
command builds no `web/dist` for its server to serve. `webkit` and `firefox` select by tag as
well, `@webkit` and `@firefox`: each tagged row exercises one engine behaviour the comment above
the project in `e2e/playwright.config.ts` names, and a comment beside the tag names which.
`webkit` covers where a caret lands beside a collaborator's cursor, and `firefox` covers text
typed over what follows a block's last line break, which that engine's own editing mishandles.
Both run `e2e/download-names.e2e.ts`, which reads how the engine names a download from the
`filename*` and `filename` of its `Content-Disposition`, and whether it asks the server again
for a download address it holds. WebKit writes each space of the name it reads from `filename*`
as `_`, which that file's row of a name with spaces expects.
`firefox-download-navigation` runs the one row of
`e2e/shell.e2e.ts` that follows a Download link before a chunk fails. `webkit-iphone` runs the
phone-layout rows of `e2e/agent-view.e2e.ts`, `e2e/agent-view-settings.e2e.ts`,
`e2e/delivery-live.e2e.ts` and `e2e/decision-card-first-line.e2e.ts`, the rows of
`e2e/phone-conversation.e2e.ts` that check what the Conversation's floating pills cover, the
row of `e2e/live-socket.e2e.ts` that checks a tab holds one live socket for every live view,
`e2e/ask-header-at-width.e2e.ts`'s row on the empty reason box and answer box, the phone
layout and interaction rows of `e2e/inbox-phone.e2e.ts`, `e2e/inbox-reading-pane.e2e.ts` and
`e2e/inbox.e2e.ts`, and the touch chooser row of `e2e/agent-attach-file.e2e.ts`, selected by
title, in WebKit with the iPhone 13 profile, since iOS Safari is the engine a phone opens those
pages in.
`chromium-plain-http` runs `e2e/plain-http-origin.e2e.ts` and `e2e/plain-http-proxy.e2e.ts`, with
the page opened at `http://dispatch-e2e.test:<PLAIN_HTTP_PORT>` (Chromium maps that name to the
local proxy), a plain-HTTP origin that is not loopback and so not a secure context. The proxy
forwards to the dev sign-in server at its loopback origin. The project proves a document takes a
new paragraph and a comment renders formatted there, where `crypto.randomUUID` does not exist, and
that the proxy refuses any other `Host` as the server's own fence does and keeps no request open
upstream once a page has closed. `chromium-plain-http-sign-out` runs the sign-out rows of
`e2e/keyed-writes.e2e.ts` on that same origin, where the browser has no `navigator.locks`, so a
tab holds the person's writes for another tab's sign-out on a renewed lease rather than on that
tab's lock.
The last three projects run the rows whose claim is a wall-clock time, with the machine to
themselves: `chromium-alone` runs `e2e/heavy-bodies.e2e.ts` and `e2e/nested-directive.e2e.ts`
(a card draws without holding the main thread for a second)
and `e2e/agent-workspace-timing.e2e.ts` (a sleeping live view of an ordinary conversation comes
back inside half a second on the fastest of up to five fresh wakes, a sleeping view at the
stream's worst case comes back inside 1.2 seconds on the fastest of up to eight fresh wakes, and
the Agents page paints six hundred sessions inside 100 milliseconds while holding the main
thread under 150 ms, the first load inside both of those bounds of up to twenty taken).
`chromium-alone` also runs `e2e/agent-workspace-budget.e2e.ts`, which checks the pane and
subscription budget and times a sleeping conversation's wake, and
`e2e/selection-in-view-cost.e2e.ts`.
The timing rows of `e2e/selection-in-view-cost.e2e.ts` print the busy time per remote character that another reader's typing costs a reader who holds a selection over a 1804-block document, and assert no time.
The audit row of that spec holds a Mod+A selection there and asserts that no box y-prosemirror's in-view test reads while the other reader types reaches beyond the focus's own node.
`e2e/block-places.e2e.ts` uses that same document and two-reader surface.
Its caret and Mod+A rows save a CDP CPU profile for each of twenty remote characters and print placement costs without reading an oracle.
Its comparison row seeds a comment, suggestion and ask below the edit and compares every map passed to the margin against the unmodified full-read functions, synchronously in that layout.
It checks a remote character, paragraph growth and block insertion, including the latest report's freshness.
The placement report hook exists only when an init script opts in; the `selection-in-view-cost.e2e.ts` timing rows install no placement hook.
Both specs take the document, its block count, its first and last paragraphs and the 20 typed characters from `e2e/big-document.ts`, so their workloads cannot drift apart.

Run the placement spec alone against an already-built dashboard and real stack:

```bash
bunx playwright test --config e2e/playwright.config.ts --project=chromium-alone --workers=1 e2e/block-places.e2e.ts
```

The Inbox's separate timing row measures its Dismissed view:
`e2e/inbox-dismissed-timing.e2e.ts` measures the median time to the first drawn row with 5,000 dismissed
threads: at most 1.25 times the median with 250, from thirty-two loads of each.
The loads go in pairs, one of each list, and the pairs alternate which list goes first; six pairs
before them warm up and are not counted, and each page leaves the view as soon as its load is read.
Its report gives each load's time to the first row and when whoami, the Inbox's asks and the
Dismissed page's read ran.
`chromium-alone` also runs `e2e/conversation-large.e2e.ts`, which holds the Conversation of an
issue larger than the largest in production to every card drawn within 10 s of the press, with no
long task over 500 ms, at 1440 px and at 390 px, and to a failed comments read that the tab says.

`chromium-alone` also runs `e2e/deep-documents.e2e.ts`, one row for each of the five deep corpus
documents (the chained and nested lists, the 100-deep quotes and the 32-deep typed blocks).
A row loads the document's tree into the live spec editor with its document socket cut, writes it
back with `getMarkdown` and reads that writing back through Dispatch and the headless engine.
As the row's negative control, the same comparison runs against the read-back with its deepest
text block removed, and must find differences, one of which names that block by its path.
It stores the document, then has a reader who may not write open a numbered version of it and a
priority whose description is it.
It cold-loads the issue's spec page, types at the end of the deepest text block, and writes and
reads the edited document back.
The runner gives every step a deadline, so a page that hangs fails that step softly and the row
goes on to its next sample or step.
Each fresh page, stored page and cold load opens a context of its own, but the writing before any
edit runs in the first fresh page and the typing in the last cold load: when that page failed, that
step fails without running and opens no context.
A context close that throws or passes its deadline fails the row softly too.
In CI, Playwright goes on to a row's next step after a missed deadline, but the 8-minute bound of
the `chromium-alone` leg's browser step bounds the whole leg, so a row that spends more on missed
deadlines than that bound's margin ends the leg at that step, which fails by name
([the alone job's budget](../../../.github/ci-notes/dispatch-browser.md#alone-budget)).
`DISPATCH_E2E_DEEP_SAMPLES` is the count of fresh pages, cold loads and presses each row takes: a
whole number from 1, in decimal digits, and 1 where it is unset or empty, which is the lane's
run; any other text is refused as the file loads.
Every count holds each `setDocumentJSON` and `getMarkdown` call to 1 s.
Every count also records the 90th percentiles of the first screen and of a press to its display.
From 20 samples the row holds them to 2.5 s and 200 ms.
The check's measured run is 20 samples, one worker wide:

```bash
DISPATCH_E2E_DEEP_SAMPLES=20 bun run e2e -- --project=chromium-alone \
  e2e/deep-documents.e2e.ts --workers=1
```

`firefox-alone` and `webkit-alone` run `e2e/heavy-bodies.e2e.ts` in the other two engines.
Each sets `default: false`, so a run that names no project runs none of their rows. Each caps
its own workers at one.
Run wall-clock tests with one worker so that other rows do not affect the readings.
`e2e/main-thread-hold.ts` fails a measuring row of `e2e/heavy-bodies.e2e.ts` or
`e2e/nested-directive.e2e.ts` if the run uses more than one worker.
`e2e/agent-workspace-budget.e2e.ts`, `e2e/agent-workspace-timing.e2e.ts`,
`e2e/selection-in-view-cost.e2e.ts`, `e2e/block-places.e2e.ts`,
`e2e/deep-documents.e2e.ts`, `e2e/inbox-dismissed-timing.e2e.ts` and
`e2e/textarea-list-newline-timing.e2e.ts` read their own clocks and
take the one worker from the command that runs them.
Run `bun run e2e:clock` to select all three projects with `--workers=1`. To run just the
workspace budget check, use
`bun run e2e -- --project=chromium-alone e2e/agent-workspace-budget.e2e.ts --workers=1`.
Use `--project=<name>` because the option takes multiple values and would read the file after
a space as a second project name.
The Dismissed focus and row-count proof reads no clock.
Run it on Chromium with `bun run e2e -- --project=chromium e2e/inbox-dismissed-window.e2e.ts --workers=1` and a real Dispatch stack.

`chromium-view-ack-timing` runs `e2e/issue-page-view-ack.e2e.ts`, and only where a command names it:
no run that names no project, no CI job and not `bun run e2e:clock` holds its rows.
The paragraph of `viewAckTimingProjects` in "The Playwright configuration" gives each of its settings and the reason for it.
Its two named cases create their own device contexts: Desktop Chrome at 1440x900 and CPU 2, and iPhone 13 at 390x844 and CPU 4.
Each switch's reading is the time from the trusted click to the frame the browser presents for it: the largest Event Timing `startTime + duration` among the entries of the click's interaction, minus the click's `timeStamp`.
Where the browser exports no entry of that interaction, the reading is "below 16 ms", since it exports none shorter than its minimum `durationThreshold` of 16 ms.
Frame samples show that the selected control and the loading line stood in that frame and the destination did not; they supply no latency reading.
The cases attach the raw click, Event Timing and frame records of each switch, compare the final view's rows with those of the same view opened at its address, and check where the focus ends.
Run it with no other work on the machine, from `packages/dispatch`:

```bash
bun run e2e -- --project=chromium-view-ack-timing e2e/issue-page-view-ack.e2e.ts --workers=1
```

`chromium-bus` runs `e2e/answer-parties.bus.e2e.ts`, the rows whose claim is a delivery the
server's outbox makes, which runs only for a server that has NATS: an answer reaching each agent
its text names, an agent the answer named getting the next reply in the ask's thread, and the
writing list's answer box (`BUS_BOXES`, `e2e/writing-boxes.ts`), whose answer is held to the copy
its party gets and which `e2e/writing-surfaces.e2e.ts` therefore leaves out. A run of that
project is a bus run: `globalSetup` gives each stack a natsd of its own before its harness
(`e2e/harness-bus.ts`; `natsd` of `DISPATCH_E2E_BROKER_BIN_DIR` where that is set, otherwise one
it builds into `packages/envoy/out/dispatch-e2e-bus`), whose address the stack carries as
`DISPATCH_E2E_NATS_URLS` for its server and its fake Envoy, which reads the frames the outbox
publishes (`GET /__fixture/bus-frames`, 409 on a listener started with no bus). A bus changes the
server for every row of its stack, so the project sets `default: false`, `workers: 1` and
`retries: 0`, and a run that names it beside another project is refused before anything starts.
`bun run e2e:bus` runs it; CI runs it as a leg of the alone job.
`ask-card-pictures` runs `e2e/ask-card-pictures.e2e.ts`, the ask card's 25 pictures, and only
where the command names it (above, after the harness inputs).
`bun run e2e:install` installs all three browsers.

## The tools that measure the suite

The tools under `e2e/tools/` that measure the browser suite for INFRA-8839 run from this package, and the header of each file holds the rest of its contract.
`bash e2e/tools/browser-job.sh --commit <sha> --targets <labels> --out <dir>` runs `bazel test --config=ci` of the targets at a pushed commit in a build Job, in the image that ci.yaml's `&browser-image` names at that commit, and copies the records of each target back to `<dir>`.
The launcher accepts a commit that contains `.github/scripts/dispatch-browser-runtime-inputs.sh`, and the Job runs that script.
Without the script, the commit must define `func browser()` in `tools/bazelci/cmd/runtime-inputs/main.go`, which provides lane-free `runtime-inputs browser` (on main, `688f1614` or later).
The Job runs the launcher's copy in that case; the launcher refuses any other commit before it starts a Job.
`bun e2e/tools/lane-cost.ts --population <json> --records <dir>` counts fresh browser rows from the run's target outputs and Bazel `TestResult` events. A merged `--report` without records is diagnostic only; it cannot satisfy either row-seconds budget. See [What a spec costs the browser lane](../../../docs/testing/what-a-spec-costs-the-browser-lane.md).
With `--requests`, the tool joins each fresh row to its worker's request log. The legacy seed figures use navigation start, not first page load. They are diagnostic and do not satisfy the first-hook-to-first-load seed check; a browser archive without a page-load receipt leaves that interval unknown.
Those figures port two scripts of BrowserRows, kept as written in `e2e/tools/reference/` so that the port can be checked against them on the same run: `python3 e2e/tools/reference/prof.py <out prefix> <blobs dir> <artifacts dir>` (the requests a row's worker served while the row ran) and `python3 e2e/tools/reference/setup.py <blobs dir> <artifacts dir> <spec>...` (the seed phase, the seed calls and the duplicate seed groups).
`bun e2e/tools/selection-replay.ts --base <sha> --changes e2e/tools/replay/changes.json` reports, for each recorded change, what CI's selection and Bazel's test cache would run of the browser lane.
BrowserSelect's coverage Job is kept so that the baseline on INFRA-8839 can be measured again as it was measured.
`bash e2e/tools/browser-cover/all.sh <sha> <real shards> <out dir>` runs the full lane at `<sha>` with the JavaScript and Go coverage of each row, one build Job for each shard, and `bash e2e/tools/browser-cover/run.sh <sha> <real|stub> <shard> <shards>` runs one shard.
`python3 e2e/tools/browser-cover/replay.py <coverage dir> e2e/tools/replay/rows.tsv e2e/tools/replay/changes.json <out dir> e2e/tools/replay/defects.json` then finds, for each recorded change, the spec files its paths reach, and the rows and row-seconds those specs hold.

## Module-loading timing evidence

`e2e/module-timing.ts`, which `e2e/playwright.config.ts` imports, and `e2e/tools/module-timing-preload.cjs`:
GitHub Actions (`GITHUB_ACTIONS=true`) and local opt-in (`DISPATCH_E2E_MODULE_TIMING=1`) enable the same observation collector.
The shard and alone commands, the sign-in command of the `e2e_multiprocess` target in `packages/dispatch/BUILD.bazel`, `e2e:multiprocess:run`, `e2e:embedder:run` and the visual Node command preload it before Playwright binds its loader exports.
Their activation is scoped to the Playwright command and preserves caller Node options.
The visual launcher forwards the five execution identity fields and a separate CI-provenance flag without changing Playwright's metadata or color handling through `GITHUB_ACTIONS`.
Actual parsed list mode never starts an invocation; `--list` as an option value or after `--` remains a row run.
A config-only import or an unrelated preloaded Node/Bun process creates no timing directory, handoff, exit handler or output.
The config import is a late fallback for a Playwright command without the preload, such as the nightly re-record invocation `DISPATCH_E2E_STUB_RECORD=1 bunx playwright test --config e2e/playwright.config.ts --project=stub --project=stub-phone` in `.github/workflows/dispatch-browser-nightly.yaml`.
Late records explicitly report the unobserved earlier config graph and complete `loadTestFile` call counts; the reader refuses them.

The source boundaries are Playwright 1.64.1's `configLoader.loadConfigFromFile` (driver) or `deserializeConfig` (worker), and every `testLoader.loadTestFile` call, from entry through awaited settlement.
The latter includes cached returns, dependency collection and `requireOrImport`'s final `nextTask`, not merely Node's inner import span.
The collector also encloses global-hook and reporter imports through `transform.requireOrImport`, global setup and teardown execution, returned setup cleanup, worker-fixture `teardownScope("worker")`, and custom reporter `onEnd`/`onExit`.
Setup and teardown have separate buckets; nested measured spans are not added twice.
Worker cleanup uses its own teardown slot even when called during a failed row.
The worker's `_runTest` envelope marks row-time imports as non-billable; before/after-all hooks, whose timeout slots are outside the reported row duration, explicitly leave that envelope.
Other loads outside an observed boundary retain an `outside` classification, not an invented zero.
A file configured for both global setup and global teardown has an ambiguous lifecycle role at the import boundary.
The collector leaves its import and callbacks unwrapped, records an explicit gap, and the reader refuses the invocation as unknown rather than assigning a misleading setup or teardown cost.
Playwright still executes the configured hooks; complete lifecycle evidence requires distinct setup and teardown modules.

An outer `module.registerHooks` observer records project-file resolution, loading, first-load membership and containing span in each process, including the config and its static graph.
It registers after Playwright installs its synchronous transform hook, before the config graph loads.
Hooks establish membership and cache provenance, not parse/evaluation timers or additional billable costs.
Each process records its own Node version, bootstrap-derived role, pid, indexes at observation time, invocation, explicit CI/local provenance, and the transform cache's initial file digests and integrity state; the reader refuses a process whose invocation or CI identity differs from the block's.
Observed cache reads distinguish valid SHA-1-header hits, misses, invalid entries and unreadable entries; a load with no observed cache lookup explicitly says `unobserved`.
Serialized compilation-cache transfers identify the runner's entries handed to a worker, including entries outside that worker's configured cache directory; their contents are checked only when Playwright actually reads them.
Neither module caching nor the transform cache is cleared, warmed, disabled or rewritten by the collector.
Every `loadTestFile` call has a per-file, per-process ordinal and a final count, including reuse of a worker for multiple groups.

The collector observes and decides nothing: each Playwright call it wraps runs exactly once and keeps its own result, error or rejection, and the process keeps its exit.
A failed observer read or write, at a process start, a span, a module hook, the hashing of a cache read, a fork, or the exit-time collection, cleanup and output, is caught and kept as a gap, and the reader refuses the invocation as unknown; evidence a failure kept from being written at all is missing or truncated, which the reader refuses too.
The driver reads the worker ledgers and removes their directory before it records its own completion and prints the block.
A worker closes its ledger before it appends its completion in a write of its own, and when that write fails it leaves an incomplete marker, which the driver reports as a gap.

The driver prints `DISPATCH_E2E_MODULE_TIMING_BEGIN` and the invocation's identity, protocol version 3, before work.
Workers persist starts, completions and hook events synchronously; at exit the driver prints them in stderr, leaving reporter stdout unchanged.
A `CONTEXT` line names one process identity: its role, pid, Node version, worker and parallel indexes (a worker's are null until Playwright assigns them, and a change of index is a new context), and the invocation and CI identity that process observed.
A `MANIFEST` line holds one distinct transform-cache state a process started in, once however many processes started in it, named by the SHA-256 of its entries.
The `RECORD` and `OBSERVATION` lines name their context, and a process start names its manifest; the `END` footer holds the SHA-256 of the header and every payload, each followed by LF, and the count of each kind.
A frame is a line that begins with `DISPATCH_E2E_MODULE_TIMING_` as it was written, or after one GitHub Actions envelope and its one space (`<timestamp> `, or `gh run view --log`'s `<job>\t<step>\t<timestamp> `), with ANSI codes, a trailing CR, and one U+FEFF at the line's start or just before its `<timestamp>` removed.
The marker anywhere else, as in quoted JSON metadata or after an indentation, is ordinary output; an unknown kind at the start of a message is malformed framing.
CI's graph legs retain each target's complete output, whether it passes or fails, through `.github/scripts/leg-evidence.sh`.
Find the target label in `ordinary/bep.json` across the run's `bazel-bep-*` artifacts (`bazel-bep-<job>-<leg>`).
The matching artifact holds `ordinary/testlogs/<package>/<target>/test.log`, `test.xml` and `test.outputs/`.
Use the test result's `test.log` URI to locate its directory if the configuration changes its path; packing can move a target between legs.
With `--test_output=errors` in `.bazelrc`, a passing target's output is absent from the GitHub job log.
A failed target's complete log appears there.

For the full-lane `//packages/dispatch:e2e_multiprocess` target, look in the `test-x86_64` legs' artifacts by label, not by leg number.
The cross-build label `//packages/dispatch:e2e_cross_build_previous` also runs in `test-x86_64`.
Its complete log is retained in the same layout.

The call in `.github/workflows/dispatch-browser-nightly.yaml` passes no `ci-ok-changes`.
Its by-name `bazel test --config=ci` steps upload no BEP artifact and retain no passing target's `test.log`.
Native browser commands outside Bazel print their output in the GitHub job log.

The Bazel browser targets with an early timing preload label CI evidence with five CI identity fields: `GITHUB_RUN_ID`, `GITHUB_RUN_ATTEMPT`, `GITHUB_JOB`, `RUNNER_NAME` and `GITHUB_SHA`.
No target inherits them, since a per-run value in a test's environment is in its action key and would make every run's key unique.
Each job's "Set up Bazel" step (`.github/actions/setup-bazel`) writes them to `$RUNNER_TEMP/run-identity.env`, which is no input of any test.
Each such target in `packages/dispatch/BUILD.bazel` starts its command with `.github/scripts/dispatch-browser-run-identity.sh`, which exports the five fields from that file when the test runs and ignores every other line.
A result the cache serves keeps the identity of the run that executed it, which is the run its timing evidence describes.
`//packages/dispatch:e2e_multiprocess_witness` also names `GITHUB_SHA` as its records' source commit (`DISPATCH_E2E_WITNESS_SOURCE_COMMIT`), since the copy it runs in holds no git history; a record the cache serves names the commit of the run that executed it.
The `.bazelrc` CI configuration passes `CI` and `GITHUB_ACTIONS`, but not the five identity fields.

The sequence ledger, worker-fork inventory, process completions, span pairs, module-load pairs and final counts make missing or killed imports unknown rather than empty successful observations.
The five CI identity fields must all be non-empty when CI provenance is claimed; only explicit local provenance accepts an all-null identity.
`bun e2e/tools/module-timing-records.ts <log-file>` validates one whole raw or timestamp-prefixed log and prints every invocation as JSON.
Use a retained target `test.log` or a complete job log that contains the timing block.
One invalid invocation, unknown frame kind, or unknown or redefined context or manifest anywhere in the log fails the whole read.
Its JSON gives each record and observation the `role`, `pid`, `nodeVersion`, `workerIndex` and `parallelIndex` of its context and its own `seq`, and each process start the `cacheEntries` of its manifest; the invocation's `argv`, `ci` and `provenance` are the block's own.
It refuses missing, late, malformed, partial, gapped, checksum-corrupt and overlapping billable evidence.
Monotonic timestamps share one machine's clock, not a wall-clock epoch.
Each span start and its record carry `entryResources`, read just before `entryNs`, and each record carries `exitResources`, read just after `exitNs`.
Only those resource snapshots are outside the timestamps: span-start persistence, load-hook observations and cache hashing still run inside the measured interval.
A snapshot's `atNs` is read first, on that monotonic nanosecond clock; `cpuUserUs` and `cpuSystemUs` are the whole process's cumulative user and system CPU microseconds (`process.cpuUsage()`); `eventLoop` holds the main thread's cumulative `idleMs` and `activeMs` milliseconds (`performance.eventLoopUtilization()` from `node:perf_hooks`), or is `null` before that loop starts, while Node reports zeros.
A span's CPU time is exit (user + system) minus entry (user + system), and its event-loop time is exit minus entry.
Both are summed over billable spans only, as wall time is, so no nested span counts twice.
An entry `eventLoop` of `null` leaves that span's idle time unknown.
CPU time includes every thread of the process, so it is not capped at the span's wall time and can exceed it; its resolution is the kernel's, and under gVisor it can advance in 10 ms steps.
Under gVisor, time can move between the user and system counters, so a per-part delta can be negative while the total is non-decreasing.
Event-loop idle time is the main thread waiting for I/O or a timer: it shows that other main-thread work could run during an await, not that the process was idle.
The reader refuses a missing, negative or non-finite counter, a CPU counter that is not a safe integer, an entry snapshot after `entryNs` or an exit snapshot before `exitNs`, a CPU total (user + system) or event-loop counter that decreases from entry to exit, an event loop that becomes unknown after starting, and a span start whose entry snapshot differs from its record's.
These counters attribute no span's cost to parsing, compilation, garbage collection or any other cause.
The collector requires Node's synchronous `registerHooks` and Playwright's synchronous transform loader; unsupported loaders remain unknown.
`bun test e2e/__tests__/module-timing-collector.test.ts`, `e2e/__tests__/module-timing-reader.test.ts` and `e2e/__tests__/module-timing-observer.test.ts` prove the mechanism without browsers: lifecycle and row witnesses, cache, failed, killed and replacement workers, activation modes, the reader's refusals and framing, and observer-only IO failures.
Each `describe` starts only the fixture runs its rows read.
`MODULE_TIMING_PROOF_DIR` retains each subprocess's raw logs, witnesses and metadata, as `<group>.<run>.*`, outside the test's temporary-directory cleanup.

The collector's timings guide which setup to cut; they decide no merge.

## The Playwright configuration

Each paragraph below holds the record of one setting of `e2e/playwright.config.ts`, named by the setting.

`plainHttpSpecs`:
The plain-HTTP project's origin is a proxy on PLAIN_HTTP_PORT, reached by a host name Chromium
maps to loopback. The page is a non-loopback plain-HTTP origin, while the proxy forwards to the
dev sign-in server under its own loopback origin. `plainHttpSpecs` are the files that project
runs, the origin's own rows and the proxy's; `chromium` and `iphone` ignore them, since they
open the plain-HTTP name, which only that project maps, and the origin rows' first assertion
fails on loopback by design.

`phoneTagged`:
The `iphone`, `webkit` and `firefox` projects run only the rows tagged `@phone` (or the
`@phone-only` in the paragraph of `phoneOnlyTagged`), `@webkit` and `@firefox`, written at the end of the test's title.
Which tests take `@phone` is in `e2e/README.md`, "Projects"; an engine
tag names a row for one of two reasons, and a comment above the row says which. Either the
row exercises one engine behaviour the paragraphs of `webkit` and `firefox` list - the usual reason - or every measured failure of that row was in that engine, so the row is kept where its
cause lives: a row green only on an engine its defect was never seen on proves nothing about
that defect. Two rows carry a tag for the second reason today: `keyed-writes.e2e.ts`'s ask
answer whose answer is lost (two timeouts in 213 CI runs, both in WebKit) and
`keyboard-agents-picker.e2e.ts`'s row back after the reader left mid-send (six failures on six
branches, every one in WebKit). A row that only
repeats an assertion Chromium already made, and whose failures are not an engine's, carries
no tag. An untagged test drops out with no failure. The pattern is anchored so a tag matches
only as a whole whitespace-separated token, never inside a longer one such as `@phones`,
`x@phone`, `@webkit-iphone` or `@firefox-alone`.

`phoneOnlyTagged`:
A row of the phone projects alone, which `@phone` does not say: `@phone` means "runs on the
phone AS WELL", and `chromium`, `stub` and `visual` run those rows at their own width. A row
whose claim exists only below the phone breakpoint carries ` @phone-only` BESIDE its `@phone`,
and the desktop half of each pair inverts that second tag alone. `@phone` is never inverted:
a review of the stubbed layer read the three rows that cost when `stub` inverted it, and the
paragraph of `stub-phone` holds that reading.
The pair is a selector, not a skip. Each of these rows used to be scheduled in the desktop
project and call `test.skip` against `testInfo.project.name` in its own body, so the report
named a row that was never going to run; the tag lets the project that owns the row select it.
Playwright reads an array of patterns as OR, so a phone project names both tags and takes a row
carrying either.

`webkitPhoneDeliveryRow`:
`delivery-live.e2e.ts`'s one phone row, which `webkit-iphone` owns by itself: it carries no
`@phone`, since the Chromium phone project never ran it, and no `@phone-only` would say that
either - that tag would hand it to `iphone`. `chromium` is the only other project the file
reaches. Both projects name this constant: `webkit-iphone`'s `grep` selects the row by it,
and `chromium`'s `grepInvert` drops the row by it. The fragment is written here once, so a
title edit changes both projects together. A second copy of it could miss such an edit and
leave the row in `chromium`, where its phone assertions fail at the desktop width rather
than passing unseen.

`signInSpecs`:
The one sign-in spec of DISPATCH_E2E_SIGNIN=oidc (e2e/harness-signin.ts), whose servers sign
people in through the dev OIDC issuer alone: it runs only then, and every other multiprocess
spec, which signs in through dev sign-in, runs only without it.

`verifiedGithubSpecs`:
The UI, ACCOUNT and CACHE specs of the verified GitHub profile (above, "The verified GitHub
profile"): they run in the chromium project of DISPATCH_E2E_SIGNIN=oidc alone, beside the
sign-in spec, and every other project ignores them, so none of their rows runs, or is skipped,
in an ordinary profile.

`twoProcessWitnessSpecs`:
The two-process witness file, `e2e/concurrent-witness.multiprocess.e2e.ts`, which two-process mode runs only where the run names it: under `DISPATCH_E2E_TWO_PROCESS_WITNESS=1`, or in witness mode, under `DISPATCH_E2E_WITNESS=1` (`namesTwoProcessWitness` in `e2e/playwright.config.ts`).
Each variable names the file only as `1`, which is how `witnessMode` (`e2e/witness/rows.ts`) reads `DISPATCH_E2E_WITNESS`.
Outside witness mode the file runs a few controls and cases of each class (`twoProcessCiControls` and `twoProcessCiCases`, `e2e/witness/cases.ts`) at about 48 s a row, more than the multiprocess job's browser step has room for under its job's ceiling.
So CI runs them in a job of their own, the multiprocess-witness job of `.github/workflows/dispatch-browser.yaml`, and in ci.yaml's test-x86_64 legs, whose target (`//packages/dispatch:e2e_multiprocess_witness`) sets the variable and names the file, and every other two-process run, `bun run e2e:multiprocess` among them, leaves the file out.
The witness collection (the commands under "The concurrent-edit witness") sets `DISPATCH_E2E_WITNESS=1`, so it takes the file with no second variable.
`DISPATCH_E2E_TWO_PROCESS_WITNESS=1 bun run e2e:multiprocess -- concurrent-witness.multiprocess` runs the file's CI rows by hand, from a checkout, whose `git rev-parse HEAD` each record names.
The Bazel target runs in a copy of its declared files, which holds no git history, so its records name `DISPATCH_E2E_WITNESS_SOURCE_COMMIT`, else the `GITHUB_SHA` the run identity reader exports from a CI job's identity file; a run of it outside CI names the commit itself, or its rows fail with "no source commit":

```bash
bazel test --test_env=DISPATCH_E2E_WITNESS_SOURCE_COMMIT="$(git rev-parse HEAD)" //packages/dispatch:e2e_multiprocess_witness
```

`refuseUnknownReuseServers`:
`DISPATCH_E2E_REUSE_SERVERS=1` says the harness ports name servers that are already running:
a harness a person started and left listening, or the one `e2e/harness-up.ts` printed for
another process to read. Any other value is refused rather than quietly read as "no".
The refusal is made here, rather than in the hook, because this evaluates for every run, a
listing included, where `globalSetup` does not. What the value MEANS - that this run starts
no stack - is the hook's, and it reads the variable itself, by then knowing that it holds
"1" or nothing.

`stub`:
THE PORTS ARE UNSET WHEN THIS EVALUATES, AND THAT IS THE DESIGN. Playwright loads `e2e/playwright.config.ts`
before it runs `globalSetup`, which is what starts the stacks (e2e/global-setup.ts), so in this
process every harness port is unset and `harnessPorts()` answers 0 for each of them - no
refusal, no listener addressed, nothing read from them here. Every worker process re-evaluates
`e2e/playwright.config.ts` AFTER `globalSetup`, with the manifest that hook wrote in its environment, and it is
that evaluation which decides the worker's `use.baseURL` and every import-time origin beside it
(e2e/api.ts, e2e/plain-http-origin.ts). The four refusals `e2e/playwright.config.ts` used to make - the unset
ports, the missing `DISPATCH_E2E_REUSE_SERVERS`, a `--workers` that disagreed with the number
of harnesses the wrapper had started and a worker count it had started none for - were all
about a harness that had to be up before Playwright started, which is no longer how a run
works.
What this run wants of the stubbed layer, read once (e2e/stub/selection.ts): whether it is
recording, whether it holds a stubbed row at all - which is what decides the static file
server (`webServer` in `e2e/playwright.config.ts`) - and whether it is the stubbed layer alone, which is what tells `globalSetup` to
start nothing. That module says why each question is asked and why the third travels to the
workers in an environment variable.

`timingFile`:
A command that names a timing spec file as a filter without the project that runs it
(`timingFileWithoutProject`, e2e/configurations.ts), of either of two kinds, which the answer
names (`TimingFile`'s `kind`).
A wall-clock spec file in a command that names no project: the three wall-clock projects
(`clockProjectNames`, e2e/configurations.ts) are out of the default selection, so no run that
names no project holds a row of the file such a command named, whatever Playwright then does
with the rest of the line - for example, answer "No tests found", or run the whole default
selection, which is what a filter dropped after a `--` leaves (e2e/configurations.ts).
The view-switch timing file (`viewAckTimingSpecNames`, e2e/configurations.ts), written as its
stem, its file name or that name with a line number, in a command whose projects leave out
`chromium-view-ack-timing`: one that names no project, or one that names others,
`chromium-alone` among them. No project but `chromium-view-ack-timing` selects that file
(`viewAckTimingProjects`), so such a command holds none of its rows either. A longer name that
only begins with the stem is left alone.
No such answer names a cure; this says the command that does run the file, in the message the
answer's kind picks. For a wall-clock file the first line is
`bun run e2e -- --project=chromium-alone <filter> --workers=1`, and for the view-switch timing
file it is
`bun run e2e -- --project=chromium-view-ack-timing <filter> --workers=1`, followed by a line that
says the project is out of the default selection, CI and `bun run e2e:clock`. Throwing as this
module evaluates is what puts the message on standard error and the run's status above zero,
and Playwright prints a config error with a stack after it, so the first line is the command
and nothing else.
That line names its own worker count. The measurement a timing row makes is a reading only in
a run one worker wide, and `refuseASharedRun` (e2e/main-thread-hold.ts) fails a measuring
wall-clock row in any wider run, so the command printed here says `--workers=1` rather than
resting on `e2e/playwright.config.ts`'s default (`workers: 1`), which a `--workers` of the reader's
own would override without changing a word of this line.
It stands under no guard at all, where `refuseUnknownReuseServers` in `e2e/playwright.config.ts` is the only other one
`e2e/playwright.config.ts` makes: a command line that would list nothing is as wrong in a run of the stubbed
layer alone as in any other.

`testTimeout`:
The per-test budget, measured rather than inherited. Playwright's own default is 30 s, chosen
when this suite ran one row at a time; it now runs four workers on a four-core runner. Read from
the report.json artifact of 201 ci.yaml runs between 2026-11-05T08:56:19Z and
2026-11-05T20:32:13Z (78 merge_group, 119 pull_request, 4 push), at base b7866f96d7fe.
The population is the one this number governs, and the filter is the point of it: the results
that passed, in that window, on rows of the spec files this tree has that ran under the
inherited budget rather than one of their own. The filter is per row, not per file, because
29 of the tree's 32 `test.setTimeout`/`test.slow()` calls sat inside a single row: a file is
not out of the population, a row is, and the other rows of `keyed-writes`, `live-socket`,
`phone`, `refetch-budget`, `claim-refilling`, `composer-body-cap`, `machine-login` and
`threads-order` were governed by this budget whatever their one slow neighbour asked for. Only
`prefix-links`, `reference-cards` and `reference-titles` set a timeout for every row they held.
Derive it from the measurement rather than from the sources: a report carries, per row, the
timeout that row ran under, so a result taken at its project's own timeout is one this budget
governed, and the filter cannot age. A source-level filter cannot be written as one line - a
call inside a row's body is the row's and a call at module scope is the file's, which is an AST
question, and `--list` reads module scope only, so it misses all 29.
  jq -r '(.config.projects|map({key:.name,value:.timeout})|from_entries) as $c
    | [..|objects|select(has("specs"))|.specs[]][] | . as $s | $s.tests[]
    | select(.timeout == $c[.projectName]) | .results[] | select(.status=="passed")
    | [($s.file|sub(".*/";"")), .projectName, .duration] | @tsv' <report.json…>
then keep the rows of files `ls e2e/*.e2e.ts` lists, which drops the window's results of files
this tree does not have - 1,560 of them in 12 files, other branches' rows. Compare `passed`
results alone: a skipped row reports the static timeout, never the one its body would have set.
Over that population: 320,101 results, median 2,543 ms, 95th percentile 6,773 ms, 99th
9,886 ms, 99.9th about 15,097 ms (15,056 by floor, 15,101 by nearest rank), maximum 29,856 ms,
in deep-links.e2e.ts's "emitted document item hrefs select and scroll their anchored thread" on
WebKit. Over the whole of what this tree has, rows with their own timeout included, the
maximum is 126,560 ms, and the 21 results above this budget are all in three rows of
agent-list-refilling.e2e.ts, whose rows asked for 150 s to 300 s themselves that day.
What the window bounds, and what it does not. The population is passing results, and every
governed row of the window ran under Playwright's 30 s default, so a row that wanted longer was
killed rather than measured: 27 governed results timed out at that cap and are not in the
population at all - 19 in pictures.e2e.ts on chromium, 5 in deep-links.e2e.ts on firefox and
one on WebKit, which is the very row that set the figure below, and 2 in keyed-writes.e2e.ts on
WebKit, each ending between 30,000 and 30,006 ms. So 29,856 ms is the slowest result that
survived the cap, not the distribution's maximum, and the tail above 30 s is unknown.
The budget does not rest on that figure being a maximum. It is sized to let a healthy row
finish, and the distribution of rows that did finish says what healthy costs: 60 s is 2.01
times the slowest survivor, 4.0 times the 99.9th percentile and 24 times the median, no
governed result of the window reaches it, and nothing in the window shows a row finishing its
work and needing more. A censored tail changes what the maximum means, not what the budget has
to cover; a row that hangs still fails inside a minute.
It lengthens no row's work; a row that needs it has already lost whatever it was waiting for.
Raise it only from a measurement of the same shape, over the same population.

`actionTimeout`:
The per-action deadline, and the one timeout Playwright leaves at 0 by default - no deadline at
all, so an action whose target has gone runs until the row's budget ends and is reported at
whatever line the row's `finally` holds rather than at the call that hung. A 60 ms product race
cost 120 s twice that way, at `await context.close()`. It bounds one
action - a click, a fill, a press - and not a row: an `expect` carries `expectTimeout`, a whole
row `testTimeout` in `e2e/playwright.config.ts`, and a navigation its own `navigationTimeout`, which is set apart from
this one and stays 0 (node_modules/.bun/playwright@1.64.1/node_modules/playwright-core/lib/
coreBundle.js:64256-64257). It is the context's default timeout as well (`actionTimeout || 0`,
node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/index.js:360), so a
`waitForResponse` or `waitForFunction` that names no timeout of its own takes it too. The
`replayed()` wait in `e2e/keyed-writes.ts` receives the keyed comment after the row
disarms the slow-write hook, once Dispatch has answered the repeat with `409 KEY_IN_FLIGHT`.
Derived from the population the paragraph of `testTimeout` measures, not asserted: over those 320,101
passing results of 201 ci.yaml runs the slowest WHOLE row is 29,856 ms, so no single action in
any of them reached 30 s. An action a governed row can afford at all is under that row's 60 s,
since the row pays for everything else it does out of the same budget. That leaves the band
between, and 45 s sits in it: above every passing result the window measured, and below the
budget that would otherwise swallow the failure.
The same limit applies as to `testTimeout` (the paragraph of `testTimeout`), rather than being papered over: the population
is censored at Playwright's old 30 s default, where 27 governed results were killed (19 in
pictures.e2e.ts, 6 in deep-links.e2e.ts, 2 in keyed-writes.e2e.ts), so the tail above 30 s is
unknown and a governed row's single action between 30 s and 45 s has been measured by nobody.
Move it only on a measurement of the same shape.

`multiprocessProjects`:
Two-process mode's one project: the multiprocess specs, in Chromium, the sign-in spec and the
verified GitHub specs alone under DISPATCH_E2E_SIGNIN=oidc and every other one without it, the
two-builds spec among them only where the run names a B (`namesBuildB` in `e2e/playwright.config.ts`),
and the two-process witness file only where the run names it (`namesTwoProcessWitness`, the paragraph
of `twoProcessWitnessSpecs`).
`retries: 0`, against the one retry the run takes on CI, and for a reason of its own: the `-alone` projects (`aloneProjects` in `e2e/playwright.config.ts`) also set it, but their argument is about the wall clock and does not reach here.
This project's argument is that nothing publishes its flaky rows.
The jobs that run it (.github/workflows/dispatch-browser.yaml's multiprocess, verified-github and multiprocess-witness jobs) write no blob report, and the merge job that reports the run's flake rate reads the shard and alone legs' blobs alone, so a row that failed and passed on a retry here would appear in no rate and no list.
Each job's test-results upload is `if: failure()`, so a retried row would leave no trace either.
The multiprocess job uploads `e2e/test-results` of the checkout it ran in; the verified-github and multiprocess-witness jobs upload their target's test outputs (the `test.outputs` directory `bazel info bazel-testlogs` names), since those targets run in a copy of their declared files and write their traces there (`--output "$TEST_UNDECLARED_OUTPUTS_DIR/..."`), which ci.yaml's legs also keep in their `bazel-bep-*` artifacts.
With no retry each job stays what it has always been: a failed row fails it, the upload runs, and the trace of that one attempt is kept (`trace: 'retain-on-first-failure'` in `e2e/playwright.config.ts`).
A blob leg for any of them would end the argument, and there is none.

`readersPlaceRows`:
The three rows of `heavy-bodies.e2e.ts` that read where a reader's place ends up once a long
body fills under them. The compensation they measure is layout Chromium and WebKit anchor
differently, and those are the two engines it was ever measured on, so `firefox-alone` in `e2e/playwright.config.ts`
inverts them. Each fragment names one row of that file and no other.

`visualSpecs`:
The one spec of the containerised visual review (`visual.e2e.ts`), which runs in the `visual`
and `visual-phone` projects of `visualProjects` in `e2e/playwright.config.ts` and in no other project: a project
whose configuration key equals one of theirs - the same engine, viewport, origin and
server-process count - would run the same row twice, which
e2e/__tests__/row-configurations.test.ts refuses. `iphone` is that project for `visual-phone`,
which spreads the same device, and the three other projects that name a `testIgnore` name
this one too for the reason given in the paragraph of `webkit`: without a `testMatch` a project sees every
spec in this directory, so the ignore is what keeps this file to its own two projects.

`parallelProjects`:
Every project that runs as wide as the run's own workers.

`chromium`:
The desktop half of the pair: every row of the suite except the three kinds this project is
not the one for. A `@phone-only` row has no desktop case to make, the one row of
`delivery-live.e2e.ts` that `webkit-iphone` owns has none either, and a row whose claim is a
delivery the outbox makes over a bus is in a file of its own that this project's
`testIgnore` holds (`busSpecPattern`, e2e/configurations.ts), which `chromium-bus` runs.

`webkit`:
WebKit runs the rows a WebKit decision can change, and nothing else: it selects by the
`@webkit` tag, so each row it runs carries that tag and a comment naming the clause below it
exercises. Every clause here names one engine behaviour and the rows that exercise it.
Auto table layout over each column's narrowest and one-line widths, and a reference's cap in a
cell: `markdown-table-width`'s wide-places rows.
Collapsed borders and cell alignment: `markdown-table-width`'s looks row.
Column widths and scroll containment in each host: `markdown-table-width`'s each-place rows.
Caret placement after a click in a cell: `markdown-table-width`'s edits row.
Native textarea editing and undo: the tagged rows of `textarea-undo`, in which each box's own undo history (`web/src/features/conversation/textarea-history.ts`) answers this engine's keys and editing events, and the rows assert text and, where checked, caret or selection after edits and undo.
They cover a typed run and what ends one, a pick, a list Tab over a selection, a quote, an attachment's reference, two boxes of one draft, a write of the whole draft, and a page that changes between two keys: a list, a refusal line, a reference, a read mark, a turn, or a read that folds, hides or moves a node.
An arrow key that an open list takes moves no caret, so the typed run goes on across it.
The undo of a pick, a list Tab, a quote into an already drawn box or an attachment's reference puts back the text and the selection the box held just before it.
The redo of a pick with text after it, and of a list Tab, puts back the selection the step left, in its direction.
A delivery-mode pick between words leaves the caret at the end of the box; undo puts back the token and the caret after it, and redo the end of the box, also when the native edit command is unavailable.
After a write of the whole draft, such as Clear Other on an answer an undo had already emptied, neither undo nor redo changes the box.
The row where a quote opens the box checks restored text only.
A row that claims a typed run as one undo step times each input of its keys by the key's own event (`inputClock`) and plays again, on a newly seeded page or after a deletion of the box's text, until each input of the run came within 500 ms of the one before: `withinRunPause` plays at most three times, and `typeAcrossUpdate` tries at most five times.
It fails when no play of those bounded few does, and reads a slower play neither as a pass nor as a skip.
A row that pauses longer than 500 ms on purpose expects the run to split there, and the pause is part of neither run.
The status-move, Conversation `New`-marks and read rows use `typeWhileLanding` to type at most 60 letters while the action and its page assertions are pending; they fail if the change has not landed after those letters.
Other server-effect rows that hold a run whole wait for the change between keys rather than typing continuously, then enforce the 500 ms input gaps within bounded attempts.
The spec declares the rows, and its support modules hold the rest: `e2e/undo-reading.ts` what a row reads of a box and presses into it, `e2e/undo-timing.ts` the run's timing and its bounded plays, `e2e/undo-writing.ts` the typing a step at a time, `e2e/undo-boxes.ts` the boxes the rows open, `e2e/undo-updates.ts` the page updates landed between two keys, and `e2e/undo-reads.ts` the read rows' scenes.
Where a caret lands beside a collaborator's own caret: `collab-cursor`'s three rows.
The edit the engine makes for a text inserted in one piece, as an input method's commit or
autocorrect inserts it, which ProseMirror reads back as one text input the editor's input rules
see whole, and which this engine makes of a line break in it unless the editor puts the text in:
`whole-text-input`'s eighteen rows of words put in as one inserted text - the three rows at its
three places, the rows of `**Zed**` and a line break inside a paragraph and at the end of one, the
rows of `x **Zed**`, `**Zed**More` and `d**` after `x **Ze`, the rows of a line break at the end of a
heading, in the middle of one, in a table cell and in a code block, the rows of words that end in a
line break at the end of a paragraph and in the outer item of `- - Bravo`, the rows of words that end
in two line breaks at the end of a list item and of a quote, and the rows of a line break over a
selection across two paragraphs and over the whole document.
The engine's native one-piece insertion over cross-block selections, including its Undo grouping:
the four `whole-text-input` rows `<words> inserted <selection> keeps every character and its marks, then one Undo restores the document`, for `Zed` and `**Zed**` over a selection from `Al|pha` to `Bra|vo` and over the whole document.
The engine's native one-piece insertion where old and new text share letters:
`whole-text-input`'s three rows `<words> inserted <selection> leaves every inserted character the typist's`, for `phZ` over that cross-block selection, `Alo` over the whole document and `pa` over `pha` inside `Alpha`.
The engine's native typed-key replacement inside one text block:
`whole-text-input`'s row `pa typed key by key over pha inside Alpha leaves both characters the typist's, as before`.
The engine's native one-piece replacement of text sharing a selected prefix or suffix:
the two `whole-text-input` rows `a whole input with a shared selected prefix` and `a whole input with a shared selected prefix and suffix` keep the whole input's delimiters literal even where the DOM diff keeps that shared text.
These ten rows and the eighteen inserted-text rows above make twenty-eight `whole-text-input` rows in WebKit.
A closed select's `change` dispatched inside the key's own task, which the live header
pickers' keyboard-step rule rests on: all five rows of `keyboard-session-pickers`.
The keys a text box takes, and how the engine takes the focus out of one on Tab, which the
Agents composer's Issue list is driven by: the five rows of `keyboard-agents-picker` that
drive that list from the keyboard, and the row of `table-controls-interactions` that Tab
and Escape never leave a panel for the page behind it. It leaves a list's text box by Tab
on a page and by Shift+Tab in a dialog, and reads the focus on the list's trigger.
Where the shared list focuses its text box when a press opens it, which options typing leaves,
and which keys close the list or pick a person: the six independent list groups in
`table-controls-interactions` (the "Lists of options" section above). Hand on's list is that
same list, so its Inbox move rows in `asked-of` and `issue-page-m` run in Chromium alone:
this engine's Linux build focuses a pressed control as Chromium does (`e2e/safari-press.ts`).
Focus at the phone Inbox options panel and the chips beside it: four
`table-controls-interactions` rows walk the chips by Tab, open the overflow panel and pick
a chip by pointer, press Escape on the closed Inbox options trigger with selection active,
and recover focus inside Inbox options when Mark all read goes.
A send held open across two in-app navigations, with the row's draft, its picker and its
Reply held until the server answers: `keyboard-agents-picker`'s row back after the reader
left mid-send, which carries `@webkit` alone because each of its six measured failures was
in WebKit.
The engine's cancellation of a chunk the navigation away from it left downloading, and the
margin hold's frame and scroll order: seven `deep-links` rows - the held chunk's, the press
raced against the landing's own frames, the two hidden-editor rows that run with the page's
animation frames held, the per-frame scroll of a past version's landing, the placement the
margin's own scroll must not move, and the composer opened from the document after a comment
link, whose selection bar the landing's frames can carry off screen.
IndexedDB-backed recovery of an edit the server has not taken: three `offline-edits` rows -
the edit restored across a reload, the acknowledged one cleared, and two tabs holding two
connections to one store.
The SVG parser, the shadow DOM and the ELK layout a diagram draws through: `mermaid`'s one
row.
A Web Worker's chunk, its deadline and a paint that arrives after it: `heavy-streamed-turn`'s
row, where the body grows under its own paint as a turn streams. The body a reader opens is
`heavy-bodies`, which runs in `webkit-alone` in `e2e/playwright.config.ts`, since its rows are read from the clock.
The one-socket invariant: `live-socket`'s row that a tab holds one live socket for every live
view, since WebKit is the engine iOS Safari opens every subscription in.
The keyed write path's request failure, its abort, a tab's storage across a reload and the
ask before a tab unloads: nine `keyed-writes` rows and two `keyed-send` rows, one of which
asks whether the engine's IndexedDB gives a kept upload its `File` back, which WebKit's does
not. One of those nine, the ask answer whose answer is lost, carries `@webkit` alone: both of
its measured failures were in WebKit.
`spec-form`'s four rows of a review or an answer a reload left unconfirmed, whose Retry the
reader presses from the keyboard after the reload, read the tab's storage too: the kept Approve
refused after the reader moved, in the issue header and in the Dashboard's answer form, and the
kept answer accepted after the reader left its form and came back and as the reader stays in it.
The reload line a read-only admission names: `doc-reload-line`'s one row, which reads the
socket the engine reconnects and the paint after it.
A focused control taken away, itself or with a parent, which the HTML spec's focus fixup
does with no `focusout`, is read by rows of `table-controls` and
`table-controls-interactions`: the page-own focus row, the row whose focused row a
live update takes away, the row that Edit priorities opens its list in view with the focus in
its text box and Escape gives the focus back, whose Escape takes the focused text box away,
its row that Change answer opens the answer form with its first choice whole in the window,
whose button takes itself away, its row that an ask withdrawn
while the reader types its answer in the Inbox's list takes none of their next keys as text,
whose answer box the record takes away, its row that a Conversation turn resolved
elsewhere while its Reply holds the focus hands the focus into no other turn, whose turn the
Open filter takes away, its row that a pinned card unpinned on another device while its
Unpin holds the focus hands the focus into no other card, whose card the Pinned tab takes
away, its row that a date the reader gives the search bar's Updated since is their press,
whose box the date takes away, its row that a Snooze pick in the reading column's head
takes none of the reader's next keys as text, whose Snooze the snoozed row takes away, its
row that clear brush window pressed with the Window control scrolled out of sight scrolls
the Delivery page nothing, whose button the cleared brush takes away and whose landing each
engine scrolls into view its own way, its row that a bulk Dismiss deep in the Inbox's list
hands the focus to the row now at the marked row's place in sight, whose bar and rows the
Dismiss takes away, its row that a bulk action that takes the marked rows out of the project
List's view hands the focus to the row now at their place, whose bar and rows the action
takes away, its row that Unpin on a pinned agent keeps the keyboard focus on a control in
sight, whose row the unpin moves to its new place, its row that a thread's Dismiss in the
Inbox's list scrolls nothing, and its row that the same Dismiss at 1440 leaves a reading
column that can scroll where it stood, whose row the Dismiss takes away, its five rows that a control
held under the reader's press keeps the keyboard focus - the Inbox's Decline dialog, a
references Retry on the Artifacts tab, the Inbox card's Referenced by Retry, Unfollow and
Unsubscribe on an Inbox card's recipients, and a group card's Rename in the Session groups
dialog - which a native `disabled` takes the focus from, its row that offline, Take out
of epic hands the focus to the marked row's checkbox in the render the bar goes, whose bar
and rows the action takes away and whose frames each engine paces its own way, its row
that an epic group's Merge hands the focus to the Epic actions of the heading line now at
their place, whose heading line the merge takes away with the focused Epic actions, and
`inbox-reading-pane`'s row that a question the server withdraws below 1280 px under the focus
in its reading view leaves the focus on the body, whose answer box the view's going takes away.
`inbox-reply-focus`'s first two rows, whose Send the column's switch takes away, read the same fixup when another tab dismisses the comment thread of the reader's own Inbox Reply.
In the first the Reply's POST commits and its response is held: the live removal of the row leaves the held Send focused in the retained column, and once the response lands, the Inbox reads back and selects the next thread, the focus is on the body and no offset has moved.
The second lets the Reply land and read back first, with its row kept, its Send focused and the reply stored, and only then dismisses the thread, with the same reading of focus and offsets.
Run them with `bun run e2e -- e2e/inbox-reply-focus.e2e.ts --project=chromium --project=webkit --workers=1 --retries=0`.
`inbox-reply-focus`'s three other rows read the same focus and offsets where the Reply waits at another step.
In the first, the draft names an agent session the page has not read, so Send first reads that session's state (`GET /api/v1/agents/states`), and the row holds that read.
Another tab dismisses the thread while no POST has gone out, and the column shows the next thread with the focus on the body and no offset moved.
Once the row releases the read, the Reply goes out and lands, and the focus and offsets are still the same.
The second holds the POST's response of a Reply on the Inbox's only thread, so once it lands the list is empty, and the focus stays on the body rather than on the list's own stop.
The third holds that response for the same only thread open in the reading view at 1024 px, which gives way to the empty list once the Reply lands, with the same reading of focus and offsets.
Its sixth row holds the first row's response after the reader stepped with `j` or `k` to the next thread and picked the thread again with the pointer.
The read that hands the selection on to the next thread matches that earlier step, which the pick ended, so the focus stays on the body and no offset moves.
Its seventh and eighth rows hold the POST's response of a Reply under an ask's record, in the reading column at 1440 px and in the reading view at 1024 px.
The ask waits on bob, its issue's assignee, and a close withdrew it, so its thread is one of the reader's Reply rows and its record takes a Reply.
Another session then reopens the issue, which brings the ask back open, and an open ask takes no reply, so the Reply's form goes with its focused button.
The thread stays listed, since an open ask leaves only the Reply rows of the person it waits on.
A Reply keeps its thread, so its form's going while the Reply is out is no act of the reader's, and the focus stays on the body and no offset moves.
The command above runs all eight.
`inbox-phone`'s row of a marked question another session withdraws while the reader's Reply is held reads the same fixup at a phone's whole screen, in `iphone` and in `webkit`.
The reader marks the question, opens a comment thread, sends a Reply whose POST commits and whose response is held, and moves the focus by Shift+Tab onto More in the selection bar over the thread.
The withdrawal empties the selection, and the bar goes with the focused More while the Reply's press is still live.
No change of the marks of the reader's made the bar go (`barByReader` in `useInboxSelection.ts`), so the focus stays on the body and no offset moves.
Run it with `bun run e2e -- e2e/inbox-phone.e2e.ts --project=iphone --project=webkit --workers=1 --retries=0 -g "Reply on the opened thread is held"`.
A form's going with the focus in it is read by `spec-form`'s two rows of a kept answer that
Dispatch accepts, whose record takes the answer form's place: the row that leaves the focus on
the body once the reader left the form and came back, and the row that hands it to `main` as
the reader stays in the form.
`issue-page-l`'s three rows of a send landing after a live update removed the parent's link
the reader moved to cover the same removal: a comment from the line at the foot, a reply to a
turn of the history, and a reply under a view; the module doc of
`web/src/components/focus-place.ts` states the hand-off rule.
Its four held-frame Reply rows first prime the same reply target, then hold the writer's repeated caret placement after prefill has finished.
The counterpart places the caret in the line when frames resume.
The focus-only case preserves focus and scroll after a live update removes the parent link that took focus.
The key-only case presses Shift on the Reply's own row.
The combined case presses a key after moving focus to that parent link, before the live update removes it.
They assert that the repeated Reply queued an additional held frame before testing either guard.
The late view landings after that removal run in `issue-page-q` (the Decisions foot, an
addressed decision, and the stage's take without an address), `issue-page-k` (the Plan stage's
take and chart landing), and `issue-page-j` (the Spec view's absent line), and `inbox`'s row
that a chip clicked with nothing taken off hands no focus on when another tab's sidebar
narrowing removes it after a live focus loss; see the module doc of
`web/src/components/focus-place.ts`.
`issue-page-h`'s 21-pin row removes the focused Unpin and draws the held-back pin's Unpin in
one commit, checking the item identity used by the keeper; see the module doc of
`web/src/components/focus-place.ts`.
`issue-page-threads`'s stored-page-choice row removes New thread at the same Threads address
when a second tab turns the new issue page off, then reads the body focus and scroll offsets;
see the module doc of `web/src/components/focus-place.ts`.
`agent-workspace`'s Jump to latest row presses Shift+S on the open column's focused Open to the
side: the sidebar it shows narrows the pane area, whose commit disables that control, and the
row reads the focus on the pane; a native `disabled` takes the focus with no `focusout`. See the
module doc of `web/src/components/focus-place.ts`.
`agent-workspace`'s empty-composer row takes the focused right composer away through another tab's sidebar.
It checks body focus and every scroll offset beside the populated left transcript as its pane widens.
The empty composer must keep its height.
See the module doc of `web/src/components/focus-place.ts`.
`agent-workspace`'s wrapping-draft row reads the same passive removal with a fresh pair of sessions and an explicitly empty right transcript.
Its fixed left draft must wrap in the split and fit on one line after the pane widens.
It checks unchanged draft text, body focus, and the window and retained scroll boxes, excluding the removed right pane's detached elements.
Typing afterward must still shrink the composer, grow it for multiple lines, and shrink it when cleared.
Delayed margin disclosures, whose focus and scroll frames the engine schedules: `issue-page-h`'s
marked card reaching Details after the reader's first act, and `deep-links`' document item reaching
the phone review sheet after that act, each keeping the closed disclosure and the reader's focus;
see the module doc of `web/src/components/focus-place.ts`.
`ask-card-quote`'s cached-read recovery rows hold a successful Retry after a background error while Quote reply waits for its field.
The quote must enter the draft without taking outside focus or body focus after another session removes the reader's control.
The rows use default browser scroll anchoring and require unchanged scroll offsets.
Pointer and real-touch Retry counterparts keep the reader's focus and caret landing when the reader stays.
Measured in WebKit as well as Firefox:
neither fires a `focusout` for it. And a table scrolled while one of its rows holds the
focus, whose row the virtual list takes away out of sight: `table-controls`'s
scrolling-table row.
The order in which the engine fires a text box's blur and lets React commit the save the
blur made, which takes the box away: `issue`'s row that Enter in the title's editor, and a
click outside it, close it and leave the next key to the page: Enter blurs the box
(`saveTitleOnEnter` in `IssueHeader.tsx`) and a click on the page's text blurs it too, so the
box no longer holds the focus when the save takes it away.
The engine's own Tab order - a stop for each field of a date box, one for a radio group -
which decides when a Tab leaves a panel's last control, where the panel puts the focus on its
trigger: the row of `table-controls-interactions` that Tab and Escape never leave a panel
for the page behind it.
How the engine lays out a scroll box, lands a wheel step's scroll and clamps a scroll, which
a panel cut to a short window is scrolled by: the row of `table-controls-interactions` that
such a panel scrolls to its last control, by the wheel and by Tab.
How the engine names a download from the `filename*` and `filename` of its
`Content-Disposition`, and whether it asks the server again for a download address it holds,
where an older version's name changes once a newer one exists: `download-names`'s six rows.
WebKit writes each space of the name it read from `filename*` as `_`, which the row of a name
with spaces reads.
The following tester rows are in `table-controls` and `table-controls-interactions`.
The rows the round-25 tester pinned, each measured in this engine: the
rows that the issue header's Status list keeps the option its arrows mark active inside its
box, that a second Enter on the held Snooze selected asks leaves the focus where the pick
alone puts it, that a Move with only closed issues marked keeps no press live, and that taking
off the Inbox's only narrowing at 390 leaves the focus on a control in sight.
The rows the round-26 tester pinned, each measured in this engine: the
rows that the shared list keeps the option it marks active inside its box when a typed word
narrows it and when Enter ticks a value, that a double click on a marked row's held control and
the List bar's partly cut landing leave the focus where it belongs, and that a Board move whose
dry run is out leaves the focus where the reader's click put it.
The rows the round-27 tester pinned, each measured in this engine: the
rows that a Tab onto the moving card's link while a Board move's dry run is
out leaves the focus on the moved card, and that the selection bar's return shows its landing
whole by the least scroll: to a row the table has not drawn, to a row at the place cut by 70%,
and at 390 to a checkbox cut by the window's bottom edge.
The rows the round-28 tester pinned, each measured in this engine: the
rows that the selection bar's return shows its landing whole by the least scroll: on the Inbox
after Dismiss with the row marked last cut by 30%, after Dismiss with it cut by 70% and after
Snooze with it cut by 70%, and at 390 on the List after Take out of epic with the rows marked
last far below the view.
The rows the round-29 tester pinned, each measured in this engine: the
rows that a `j` while the selection bar's landing is
owed leaves the focus on a control of the Inbox list once the rows the bar took have gone; that
after the Inbox bar's Snooze lands with the pointer travelling the list's box scrolls by
nothing; that the project List's box keeps its frame after Take out of epic lands; and that with
Take out of epic's writes held and both marks unticked the List keeps the focus on the list.
The same rounds pinned rows whose claim is a count or a notice drawn from what a read has
answered - the Delivery page's Filter panel and session-groups editor, the Inbox's Type list
and a card's Reaches, and the project List's Claimed by and header filters with the agent list
held, refused, polled or refilling: each failed in Chromium as in this engine, and no engine
decides when a read has answered, so they run in Chromium alone.
The Inbox's reading view (INFRA-5200): `table-controls-interactions` covers Clear selection at
390 with one row marked and another row's reading view open. Focus lands on the view's scroller.
HTML drag and drop, which the engine dispatches to the element under the pointer by its own
rule and which the target must take with `preventDefault` for a drop to land: `priorities`'
one drag row, which drags a row of the priorities table by its grip and reads the order back.
Safari's pointer press, which this engine's Linux build does not make (`e2e/safari-press.ts`),
so the rows make it themselves: `document-way-back`'s row of the title form's Cancel and Save and
`issue-page-h`'s of the blocked-by editor's, each form closing under the press, the blocked-by
row at 1440 px, where the walk leaves the focus on the body, and at 390 px, where it focuses
Details' sheet; `issue`'s row of Save route, the route editor closing under Save, whose walk
focuses the page's main element, which holds the header's Details; `issue-page-p`'s row of Copy
issue key whose clipboard refuses, whose fallback box takes the focus from the element the walk
focused; `keyboard-agents`' row of the composer's Send, whose walk focuses the row, and its row
of Send pressed while the composer's send is out, which the held fieldset refuses and whose walk
to the row the send's watch keeps for the press's own; `issue-page-m`'s row of Show more pressed
while the page an earlier press of it reads is out, whose walk to the history's box that press's
hold keeps; `spec-form`'s rows of the Retry of an Approve a reload left unconfirmed, refused as
the reader stays, in the issue header, whose walk focuses an element outside the chip and whose
refusal gives the focus to Approve, and in the Dashboard's answer form, whose walk focuses an
element that holds the form and whose refusal gives the focus to Answer;
and `answers`' row of Change answer, whose walk focuses the page's main element,
which holds the change card, and whose form takes that focus as the ask's thread lands. A
hand-on that takes the walk's focus for the press's own must still leave where it is a focus
that a live update dropped on the body, so the row of a hand-on that lands after a live update
took away the control the reader moved to runs here too: `document-way-back`'s correction,
`issue-page-h`'s blocked-by save, `issue-page-p`'s copy of the issue key that lands and its copy
whose clipboard refuses, `keyboard-agents`' send, with the reader's move made after the page drew
the send out and before it, `issue-page-m`'s Show more, whose page lands after the update,
`spec-form`'s refused Retry of an Approve a reload left unconfirmed, in the issue header and in
the Dashboard's answer form, whose refusal lands after the update, and
`answers`' change form, whose thread lands after the update.
The events the engine fires for a socket the server closes right after the handshake, where
an `error` before the `close` would hide the close code the page stops on: `live-socket`'s
retired-build row, whose socket Dispatch closes with 4002 as it opens.
The CSP report the engine sends for a script from an origin the report-only policy does not
allow: `csp`'s delivery row, which adds such a script element to the page and reads the
server's count of the report the engine sends to the policy's `report-uri`.
CSS custom highlight inheritance (`::highlight()`): `search`'s highlight-paint row checks that
`dispatch-search` paints its light and dark background on text inside a document.
The view chooser's rows in `issue-page-d`, each closing its menu with the focus on the control
it belongs to: Space on its checked choice, for which this engine sends no click; a second
press on its control, whose press and click this engine orders by its own focus rule for a
pressed button; and Outline pressed while its menu is open, the press taking no focus as
Safari's takes none, so the sheet's Escape reads where this engine leaves the focus.
Without a `testMatch` the project would see every spec in this directory, so it names the
same `testIgnore` as `chromium`: no tagged row may sit in a plain-HTTP, multiprocess,
clock-read or bus spec, and `heavy-bodies.e2e.ts` belongs to `webkit-alone` alone. That ignore
keeps the clock-read files in `aloneProjects` in `e2e/playwright.config.ts`. The other
parallel projects that name the ignore also leave these files out.

`webkit-iphone`:
The live view's phone layout (its keyboard cap, gutter and scroll locks), its model
pill's ellipsis (the two engines lay out a flex child's min-width differently), the
header's model and thinking pickers on a phone, what the Conversation's floating pills
cover on a phone, the decision card's phone layout on Dashboard
(`decision-card-first-line.e2e.ts`'s phone row), which WebKit lays out from its own flex and
container-query engine, and the one-socket invariant also run in WebKit, the engine iOS
Safari uses. So does an empty box that grows with its text, which WebKit sizes without its
placeholder and the touch floor holds to one line: `ask-header-at-width`'s row on the empty
reason box and answer box.
`agent-view`'s empty-composer row checks that the actual textarea does not scroll with the phone keyboard up.
The complete delivery-mode prefix stays visible while the footer and its picker are hidden.
So do the nine phone Inbox rows (bar and chips, reading strip, keyboard and navigation),
the two Snooze refusals that must wrap without widening the page, the phone reading view
row that answers, reviews and hands on a question, and the three rows in which a dialog meets
More (the search bar opened over it, Request changes and Reviews opened in it), as on an
iPhone.
The saved-file chooser row also runs in WebKit at phone width, in addition to both
Chromium projects.
This project keeps its file `testMatch` and its title `grep` rather than an engine tag. The
titles select only those rows. Playwright reads an array of regexes as OR
(`createTitleMatcher` answers on the first that matches), so adding a tag beside the titles
in `webkit-iphone`'s `grep` (`e2e/playwright.config.ts`) would widen the project rather than narrow it.
One of those rows, `delivery-live.e2e.ts`'s phone row, is this project's alone, and
`chromium` inverts it. Both name `webkitPhoneDeliveryRow`, the one place that title
fragment is written, and the paragraph of `webkitPhoneDeliveryRow` says why the row is this project's.

`firefox`:
Firefox runs the rows a Firefox decision can change, and nothing else: it selects by the
`@firefox` tag, so each row it runs carries that tag and a comment naming the clause below it
exercises. Every clause here names one engine behaviour and the rows that exercise it.
Auto table layout over each column's narrowest and one-line widths, and a reference's cap in a
cell: `markdown-table-width`'s wide-places rows.
Collapsed borders and cell alignment: `markdown-table-width`'s looks row.
Column widths and scroll containment in each host: `markdown-table-width`'s each-place rows.
Caret placement after a click in a cell: `markdown-table-width`'s edits row.
Native textarea editing and undo: the tagged rows of `textarea-undo`, in which each box's own undo history (`web/src/features/conversation/textarea-history.ts`) answers this engine's keys and editing events, and the rows assert text and, where checked, caret or selection after edits and undo.
They cover a typed run and what ends one, a pick, a list Tab over a selection, a quote, an attachment's reference, two boxes of one draft, a write of the whole draft, and a page that changes between two keys: a list, a refusal line, a reference, a read mark, a turn, or a read that folds, hides or moves a node.
An arrow key that an open list takes moves no caret, so the typed run goes on across it.
The undo of a pick, a list Tab, a quote into an already drawn box or an attachment's reference puts back the text and the selection the box held just before it.
The redo of a pick with text after it, and of a list Tab, puts back the selection the step left, in its direction.
A delivery-mode pick between words leaves the caret at the end of the box; undo puts back the token and the caret after it, and redo the end of the box, also when the native edit command is unavailable.
After a write of the whole draft, such as Clear Other on an answer an undo had already emptied, neither undo nor redo changes the box.
The row where a quote opens the box checks restored text only.
A row that claims a typed run as one undo step times each input of its keys by the key's own event (`inputClock`) and plays again, on a newly seeded page or after a deletion of the box's text, until each input of the run came within 500 ms of the one before: `withinRunPause` plays at most three times, and `typeAcrossUpdate` tries at most five times.
It fails when no play of those bounded few does, and reads a slower play neither as a pass nor as a skip.
A row that pauses longer than 500 ms on purpose expects the run to split there, and the pause is part of neither run.
The status-move, Conversation `New`-marks and read rows use `typeWhileLanding` to type at most 60 letters while the action and its page assertions are pending; they fail if the change has not landed after those letters.
Other server-effect rows that hold a run whole wait for the change between keys rather than typing continuously, then enforce the 500 ms input gaps within bounded attempts.
The spec declares the rows, and its support modules hold the rest: `e2e/undo-reading.ts` what a row reads of a box and presses into it, `e2e/undo-timing.ts` the run's timing and its bounded plays, `e2e/undo-writing.ts` the typing a step at a time, `e2e/undo-boxes.ts` the boxes the rows open, `e2e/undo-updates.ts` the page updates landed between two keys, and `e2e/undo-reads.ts` the read rows' scenes.
Firefox's layout reconstruction, which discards a text box's native history when an ancestor's `::after` appears or disappears: `textarea-undo`'s `a typed run survives when its column…` rows, which undo from the box's own history after the column takes, releases or resizes its room.
Native editing over what follows a block's last line break, which this engine mishandles:
`code-line-replace`'s two rows.
The edit the engine makes for a text inserted in one piece, as an input method's commit or
autocorrect inserts it, which ProseMirror reads back as one text input the editor's input rules
see whole: `whole-text-input`'s three shape rows, using only the seven shapes with no line break,
and the rows of `x **Zed**`, `**Zed**More` and `d**` after `x **Ze`.
The engine's native one-piece insertion over cross-block selections, including its Undo grouping:
the four `whole-text-input` rows `<words> inserted <selection> keeps every character and its marks, then one Undo restores the document`, for `Zed` and `**Zed**` over a selection from `Al|pha` to `Bra|vo` and over the whole document.
The engine's native one-piece insertion where old and new text share letters:
`whole-text-input`'s three rows `<words> inserted <selection> leaves every inserted character the typist's`, for `phZ` over that cross-block selection, `Alo` over the whole document and `pa` over `pha` inside `Alpha`.
The engine's native typed-key replacement inside one text block:
`whole-text-input`'s row `pa typed key by key over pha inside Alpha leaves both characters the typist's, as before`.
The engine's late DOM read of a one-piece replacement after `compositionend`, where the diff keeps a selected prefix or suffix:
the two `whole-text-input` rows `a whole input with a shared selected prefix` and `a whole input with a shared selected prefix and suffix` keep the whole input's delimiters literal.
These ten rows and the six inserted-text rows above make sixteen `whole-text-input` rows in Firefox.
Playwright's `keyboard.insertText` sends text with a line break to Firefox as one composition.
The file covers only compositions with no line break, so its line-break inserted-text rows run
in Chromium and WebKit alone.
The engine's focus rule for a click on a link inside the editor, where Firefox focuses the
editing host rather than the link: `picture-link-click`'s one row.
A closed select's `change` dispatched inside the key's own task, which the live header
pickers' keyboard-step rule rests on: all five rows of `keyboard-session-pickers`.
The keys a text box takes, and how the engine takes the focus out of one on Tab, which the
Agents composer's Issue list is driven by: the five rows of `keyboard-agents-picker` that
drive that list from the keyboard, and the row of `table-controls-interactions` that Tab
and Escape never leave a panel for the page behind it. It leaves a list's text box by Tab
on a page and by Shift+Tab in a dialog, and reads the focus on the list's trigger.
The engine's cancellation of a chunk the navigation away from it left downloading, and the
margin hold's frame and scroll order: seven `deep-links` rows - the held chunk's, the press
raced against the landing's own frames, the two hidden-editor rows that run with the page's
animation frames held, the per-frame scroll of a past version's landing, the placement the
margin's own scroll must not move, and the composer opened from the document after a comment
link, whose selection bar the landing's frames can carry off screen.
IndexedDB-backed recovery of an edit the server has not taken: three `offline-edits` rows -
the edit restored across a reload, the acknowledged one cleared, and two tabs holding two
connections to one store.
The SVG parser, the shadow DOM and the ELK layout a diagram draws through: `mermaid`'s one
row.
A Web Worker's chunk, its deadline and a paint that arrives after it: `heavy-streamed-turn`'s
row, where the body grows under its own paint as a turn streams. The body a reader opens is
`heavy-bodies`, which runs in `firefox-alone` in `e2e/playwright.config.ts`, since its rows are read from the clock.
The one-socket invariant: `live-socket`'s row that a tab holds one live socket for every live
view, which must hold in every engine people read in.
The socket rotation the engine makes a page spend, and the reads the page makes around it:
`live-socket`'s rotation row, which this engine failed with an extra read of the issue, and
a row is kept in the project that failed it so that failure cannot come back unseen.
The keyed write path's request failure, its abort, a tab's storage across a reload and the
ask before a tab unloads: eight `keyed-writes` rows and two `keyed-send` rows, whose upload
row carries the kept-file question with it.
The reload line a read-only admission names: `doc-reload-line`'s one row.
A focused control taken away, itself or with a parent, or disabled under a press: this engine
fires no `focusout` for the one and does not blur the other by itself, as WebKit does neither
(the paragraph of `webkit`), where Chromium does both. The code a page runs for such a loss is
therefore the same in the two engines, and its rows run in WebKit alone. With the focus counted
as dropped onto the page only after a `focusout` said so (`focusOnDocument`,
`web/src/features/shell/roving.ts`), the 47 rows of that clause in
`table-controls` and `table-controls-interactions` all passed in Chromium and 26 failed in
WebKit; this engine ran 41 of them and failed 21, each of which failed in WebKit too, so no row
failed in this engine alone. Two of those rows also run here, for a Firefox behaviour
of their own: `table-controls`'s scrolling-table row, whose wheel steps each engine lands over
its own frames, and `table-controls-interactions`' row of a date given to the search bar's
Updated since, for which this engine fires `input` alone as the digit that completes the date
is typed.
The order in which the engine fires a text box's blur and lets React commit the save the blur
made, which takes the box away: `issue`'s row that Enter in the title's editor, and a click
outside it, close it and leave the next key to the page, as in the paragraph of `webkit`.
The engine's own Tab order - a stop for each field of a date box, one for a radio group -
which decides when a Tab leaves a panel's last control, where the panel puts the focus on its
trigger: the row of `table-controls-interactions` that Tab and Escape never leave a panel
for the page behind it.
How the engine lays out a scroll box, lands a wheel step's scroll and clamps a scroll, which
a panel cut to a short window is scrolled by: the row of `table-controls-interactions` that
such a panel scrolls to its last control, by the wheel and by Tab.
How the engine names a download from the `filename*` and `filename` of its
`Content-Disposition`, and whether it asks the server again for a download address it holds,
where an older version's name changes once a newer one exists: `download-names`'s six rows.
Two tester rows of `table-controls-interactions` and `table-controls`, each a Firefox behaviour
of its own: the round-25 row that each chip Tab reaches in the Inbox's Filter panel stands wholly
inside it, where this engine alone scrolled the panel short of the last chip, and the round-26
row that Enter on a value of the shared multi-select keeps the option it marks active inside its
box, where this engine alone scrolled the box back to its top at the tick.
HTML drag and drop, where Firefox starts no drag whose `dragstart` carries no data, so the
grip writes the id it moves into the drag: `priorities`' one drag row, which drags a row of the
priorities table by its grip and reads the order back.
The engine makes a box that scrolls a Tab stop of its own, holding controls or not, where
Chromium and WebKit make no stop of a box that holds a control, so these rows read each
such box's stop: `scroll-box-names`' three rows, the sweep that finds every box that
scrolls on each scanned page by its computed style, the Tab walk over a wide table, code
block and Mermaid preview in a document and in a node's words and a wide code block in an ask
footer, and the Tab walk over a handoff's data in the issue's history ("a handoff whose data
runs past its box makes no unnamed Tab stop"); and the per-site rows in `issues-table.e2e.ts`
("the issues table box makes no unnamed Tab stop"), `board.e2e.ts` ("a board lane box that
draws no card is a Tab stop with a name"), `nav.e2e.ts` ("the sidebar navigation box makes no
unnamed Tab stop"),
`keyed-writes.e2e.ts` ("the pending changes list makes no unnamed Tab stop"),
`agent-view.e2e.ts` ("the agent thread viewport makes no unnamed Tab stop" and "a tool
call's arguments that stream in past their box are a Tab stop with a name"),
`issue-page-i.e2e.ts` ("a tall staged document box makes no unnamed Tab stop"),
`inbox-reading-pane.e2e.ts` ("the Inbox list beside the reading column is a Tab stop with a
name"), `delivery.e2e.ts` ("the Delivery page at 1280 px makes no unnamed Tab stop" and
"the PR list box makes no unnamed Tab stop"), `issue-page-j.e2e.ts` ("the Outline sheet list
makes no unnamed Tab stop"), `margin-composer-hold.e2e.ts` ("the phone margin Thread dialog
box makes no unnamed Tab stop"), `phone-conversation.e2e.ts` ("the phone Conversation Thread
list makes no unnamed Tab stop" and "a phone reply composer taller than its frame makes no
unnamed Tab stop"), `inbox-phone.e2e.ts` ("the phone Inbox More menu taller than its box
makes no unnamed Tab stop"), and `broadcast.e2e.ts` ("the Broadcast notice on a short screen
makes no unnamed Tab stop"). Each per-site row carries the same tag and names this clause.
The CSP report the engine sends for a script from an origin the report-only policy does not
allow: `csp`'s delivery row, which adds such a script element to the page and reads the
server's count of the report the engine sends to the policy's `report-uri`.
CSS custom highlight inheritance (`::highlight()`), which Firefox does not inherit from `:root`
to descendants: `search`'s highlight-paint row checks that `dispatch-search` paints its light
and dark background on text inside a document.
The view chooser's rows in `issue-page-d`, each closing its menu with the focus on its control:
Space on its checked choice, for which this engine sends the press's click where Chromium and
WebKit send none, and a second press on its control, whose press and click this engine orders
by its own focus rule for a pressed button.
The `testIgnore` is `chromium`'s, for the reason given in the paragraph of `webkit`.

`firefox-download-navigation`:
The one row of `shell.e2e.ts` that follows a Download link before a chunk fails. It keeps its
file `testMatch` and its title `grep` rather than an engine tag, for the reason given in the paragraph of
`webkit-iphone`: one row is as narrow as a tag would make it, and a tag added beside the
title in `firefox-download-navigation`'s `grep` (`e2e/playwright.config.ts`) would be read as OR and widen the project.

`chromium-plain-http-sign-out`:
The keyed write path's sign-out rows on that same plain-HTTP origin, which is no secure
context, so the browser has no `navigator.locks`: there a tab holds the person's writes for
another tab's sign-out on the lease that tab renews (`SIGN_OUT_RENEW_MS`,
`SIGN_OUT_LEASE_MS`), which a secure context never reaches.

`nestingLayoutProject`:
`chromium-layout`, the one project of `e2e/deep-layout.e2e.ts`, `e2e/margin-ask-layout.e2e.ts` and `e2e/shallow-layout.e2e.ts`
(`nestingLayoutSpecs`, e2e/configurations.ts), which `chromium`, `iphone`, `webkit` and `firefox` ignore.
Each layout target runs a separate Playwright shard with four workers. The other spec groups do not select this project ([layout job](../../../.github/ci-notes/dispatch-browser.md#layout-job)).
It stays in the default selection, unlike the `-alone`, view-switch timing and bus projects: the duplicate-row guard
(`e2e/__tests__/row-configurations.test.ts`) and the no-browser listing name no project, so a
project out of the default selection would drop both files from them.
`retries: 0`, so a layout check that fails once fails the target rather than passing on a retry,
and the target's deadline, read from one attempt per row, holds each run.

`aloneProjects`:
The projects a command names: the rows whose claim is a wall-clock time, with the machine to
themselves.
Each sets `default: false`, which leaves all three out of a run that names no project and
takes nothing from a run that names one. `filterProjects` answers
`projects.filter(p => includeNonDefault || p.default)` where the command line named no
project, and ignores `default` altogether where it named any (`function filterProjects` at
node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/runner/index.js:2134);
`default?: boolean` is a field of `TestProject` and is `true` where it is unset
(playwright/types/test.d.ts:170). So `--project=chromium-alone` selects this project as it
always did, `bun run e2e:clock` selects all three, and a run that names none holds no row of
theirs.
That field is also what keeps a file filter cheap, and it replaced something that did not.
Each of these projects named every project before it in `dependencies`: that ordered the run,
and it also pulled the whole suite in behind any
command naming one of their files, because a filter narrows a project it selects and
never a project selected to run before it. With no dependency and no place in the default
selection, such a command now selects nothing at all, so the configuration refuses it at the
top of `e2e/playwright.config.ts` (`timingFile`) and prints the command that runs the file.
What gives these rows the quiet machine is no longer the order they run in: it is a run one
worker wide. For the rows that measure through `e2e/main-thread-hold.ts` the row itself holds
the run to that: its guard fails a measuring row in a run of more than one worker rather than
letting it report a reading of what the other workers were running, so such a reading survives
only where it was taken alone, whatever project it was taken in. `agent-workspace-timing.e2e.ts`,
`agent-workspace-budget.e2e.ts`, `selection-in-view-cost.e2e.ts`, `block-places.e2e.ts`,
`deep-documents.e2e.ts` and `inbox-dismissed-timing.e2e.ts` read their own clocks rather than
using that guard.
For those files, the refusal at the top of `e2e/playwright.config.ts` (`timingFile`) prints `--workers=1`, and
`bun run e2e:clock` names it too.
Each still caps its own workers at one, which holds a project's own rows to one at a time
however wide the run is: `workers: 1` in `e2e/playwright.config.ts` is that config's default, which a command
line replaces, and CI names its own (.github/scripts/dispatch-browser-shard-suite.sh and
dispatch-browser-alone-suite.sh). Playwright 1.64.1 takes that cap per project -
`testProject.workers`, "The maximum number of concurrent worker processes to use for
parallelizing tests from this project"
(node_modules/.bun/playwright@1.64.1/node_modules/playwright/types/test.d.ts:761), which its
dispatcher holds a project's running jobs to (`_workerLimitPerProjectId`,
`playwright/lib/runner/index.js`) - and the run's own `workers` stays what it was given, so
the rest of the suite runs as wide as ever. A worker here resolves a stack as any other
worker does (`TEST_PARALLEL_INDEX`, e2e/harness-ports.ts), so these rows run against one
stack's harness while the other stacks stand idle.
Each engine keeps the rows it ran. `heavy-bodies.e2e.ts` ran in `chromium`, `firefox` and
`webkit`, for the reasons written in the paragraphs of `chromium`, `firefox` and `webkit`, and runs here in all three;
`nested-directive.e2e.ts` ran in `chromium` alone and runs in `chromium-alone` alone, as does
`agent-workspace-timing.e2e.ts`, whose rows time the live view and the Agents page in the one
engine the timed halves are claimed for (the untimed halves of those checks stay in `chromium`
and `iphone`, in `agent-view-cost.e2e.ts` and `agents-window.e2e.ts`).
`agent-workspace-budget.e2e.ts` also runs only in `chromium-alone`. It times a sleeping
conversation's wake after exercising the pane and subscription budget.
`selection-in-view-cost.e2e.ts` runs only in `chromium-alone` too, the one engine whose task time
it reads (the CDP `TaskDuration` metric).
`block-places.e2e.ts` also runs only in `chromium-alone`, since it profiles placement work with CDP.
`inbox-dismissed-timing.e2e.ts` also runs only in `chromium-alone`; the focus and row-count
proof runs in `chromium`, in `inbox-dismissed-window.e2e.ts`.
`deep-documents.e2e.ts` also runs only in `chromium-alone`; its default one-sample run asserts
the editor call bounds and records the first-screen and key-to-display p90s, and
`DISPATCH_E2E_DEEP_SAMPLES=20` asserts their measured targets too.
`textarea-list-newline-timing.e2e.ts` also runs only in `chromium-alone`: it times the newline
key in each writing box on a text of the boxes' size, and the key's other rows run in `chromium`,
in `textarea-list-continue.e2e.ts`.
The clock projects select by `testMatch` alone, where `webkit` and `firefox` select by an engine tag:
their axis is the file, not a behaviour. Every row of a clock-read file runs here whatever it
asserts, because what puts it here is that its claim is a wall-clock time, and
`heavy-bodies.e2e.ts` carries no engine tag at all - the two tagged projects ignore it.
Each also sets `retries: 0`, which Playwright takes per project as it takes `workers`,
against the one retry the run takes on CI. The reason is these rows' own, and holds whatever
the reporting around them does: a row whose claim is a wall-clock time has nothing to gain
from a second attempt, because a threshold that a regression misses half the time would fail
the first attempt, pass the retry, be reported `flaky`, and leave the run green where it
should be red. `multiprocessProjects` (the paragraph of `multiprocessProjects`) sets the same value on a different argument.

`viewAckTimingProjects`:
The one project that times a view switch on the new issue page, `chromium-view-ack-timing`
(`viewAckTimingProjectNames`, e2e/configurations.ts). It selects `e2e/issue-page-view-ack.e2e.ts`
by `testMatch` (`viewAckTimingSpecPattern`), and every project in `parallelProjects` ignores that
file, so no other project runs it. It is declared in one-process runs only, beside
`aloneProjects` and `busProjects`. Desktop Chrome, the configuration `chromium` runs; each case
then opens a context of its own with its device, viewport and CPU rate.
`default: false`, so a run that names no project holds no row of it, for the reason the
paragraph of `aloneProjects` gives, and no script or CI job names it: its rows are a
measurement taken by hand, and they add no time to CI or to `bun run e2e:clock`.
`workers: 1`: each case reads a wall clock against its 200 ms bound, so the project's own rows
run one at a time however wide the run is, as the paragraph of `aloneProjects` says that cap
works. Another project's rows can still run beside them, which is why the command the
configuration prints (`timingFile`) and the one in "Projects" name `--workers=1` for the run.
`retries: 0`: a switch that misses its bound on the first attempt and meets it on a second would
be reported `flaky` and leave the run green, which is the paragraph of `aloneProjects`'s reason
too.
`trace: "off"`, whatever the run's own `trace` holds: a trace with DOM snapshots, which a
local run turns on to read a failure (the paragraph of `trace`), records them on the page's
main thread around each action and `expect`, so it would add work inside the interaction a
case times.
No `dependencies`: a filter narrows a project it selects and never a project selected to run
before it, so a dependency would pull the rest of the suite in behind any command that names
this file, as the paragraph of `aloneProjects` says of the projects that once had them.

`busProjects`:
The project whose stack runs a bus (`busProjectNames`, e2e/configurations.ts): the rows whose
claim is a delivery Dispatch's outbox makes, which runs only where the server has NATS.
`e2e/global-setup.ts` sees it among the run's projects and has the pool start a JetStream
server for each stack before its harness (e2e/harness-bus.ts), and hands the stack its address
as `DISPATCH_E2E_NATS_URLS`, which e2e/run-server.sh gives the server as its `NATS_URLS` and
e2e/fake-envoy.ts reads its frames from. A bus changes the server for every row of the run, so
that hook refuses a run that selects this project beside any other, and every project in `parallelProjects` (`e2e/playwright.config.ts`)
that would otherwise see its files ignores them (`busSpecPattern`).
`default: false`, so a run that names no project holds no row of it, and `bun run e2e:bus`
names it; Desktop Chrome, the configuration `chromium` runs the rest of the suite in. `workers:
1`, which is one stack and one bus: each row reads the frames of one fake listener, and two
rows on one stack would empty each other's frames as they empty each other's database.
`retries: 0`, against the one retry the run takes on CI: a delivery these rows read missing
once and present on a second attempt is a copy the outbox lost or sent late, which is the
defect they exist to find, and a retry would report it `flaky` and leave the run green.

`VISUAL_CAPTURE`:
`--disable-partial-raster`, on both visual projects: Chromium then draws every tile it redraws
whole, rather than only the part of it a later paint invalidated. A tile drawn once and then
partly redrawn differs at the edges of what was redrawn from the same tile drawn whole, so with
partial raster on, one page at one layout came out in more than one rendering, depending on the
order its paints came in. The Inbox, shot 20 times in the visual image with its own fonts, came
out in two renderings in light, 7 and 13 times, and with the DevTools LayerTree domain on in the
one the committed baseline refused, 20 times of 20. Every difference was at x 832 or right of
it, which is the main column's left edge plus one 512 px tile, and main's build of that page
varied the same way on the other side of that edge. With the flag the same 20 shots gave one
rendering in light and one in dark, and the same two with LayerTree on.
The flag changes what is captured, not what is compared: the spec's comparison and its
tolerance are as before.

`visualProjects`:
The containerised visual review: one row per page of `e2e/review-routes.ts`'s shot set, each
comparing that page against a committed baseline in light and in dark, and the pages a phone
width rearranges once more in that viewport (e2e/visual.e2e.ts).
Both projects run that one spec and split its rows by the ` @phone` tag its phone rows carry,
the tag the suite already selects phone rows by (`phoneTagged` in `e2e/playwright.config.ts`): `visual-phone` greps
it and `visual` inverts it, so every row runs under exactly one project and reads the
baseline directory of that project alone. Each also names ` @phone-only` on its own side of
that split, so a phone row written here with that tag alone lands in `visual-phone` rather
than in both projects at once; no row of this spec carries it today.
A baseline a person takes and a baseline CI compares must be the same rendering, so both
projects run inside the pinned Playwright image and nowhere else: `e2e/visual-run.sh` seeds on
the host, starts that container and runs exactly these two projects in it. A run outside the
container reaches the rows, and every one of them skips itself, because the host's browser
builds, fonts and GPU stack are not the image's and its shots would be a different rendering
of the same page (the skip and its message are in the spec).
They are declared unconditionally, never behind the variable that turns the rows on.
`e2e/__tests__/row-configurations.test.ts` lists `e2e/playwright.config.ts` in a subprocess whose environment
is cut to `HOME`, `PATH` and `DISPATCH_E2E_PROCESSES`, so a project declared only when a
variable is set is invisible to that guard: its rows would never be checked for a duplicate
configuration while the test still read green.
They sit after `aloneProjects` in a group of their own rather than among the parallel
projects, because `parallelProjects` in `e2e/playwright.config.ts` is the projects that run as wide as the run's own
workers and each of these caps its own workers at one, for the reason below.
`workers: 1`, which Playwright takes per project: these rows compare images, and two of them
drawing at once on one machine is the contention that makes a comparison read a half-drawn
frame. `retries: 0`, against the one retry the run takes on CI, for a reason of their own: a
screenshot comparison that fails and then passes is a tolerance that is too tight or a page
that is not settled, and either one is the thing this layer exists to find, so it is reported
as a failure rather than as a flake.

`snapshotPathTemplate`:
A baseline is an input a person reads in a review, not an output of a row, so these files
live beside the suite at `e2e/__screenshots__/<project>/<route>-<scheme>.png` and are
committed - the one place in this suite a spec's file is not under `testInfo.outputPath()`.
The template carries no `{platform}` segment, which the
default template adds: every shot is taken in the one pinned Linux image, so the segment
would say the same thing on every file and in the name of each the route and the scheme
are what a reader is looking for.

`stubProjects`:
The stubbed layer: a real browser against a recording of the API (e2e/stub/).
It is declared unconditionally, like `visualProjects` in `e2e/playwright.config.ts` (the paragraph of `visualProjects`) and for the same reason: the guard
that finds a row running twice in one configuration lists `e2e/playwright.config.ts` in a subprocess whose
environment is cut to `HOME`, `PATH` and `DISPATCH_E2E_PROCESSES`
(e2e/__tests__/row-configurations.test.ts), so a project declared only when a variable is set
would be invisible to it.
Its origin is its own, a static file server over this tree's web dist rather than a Dispatch server
(e2e/stub/origin.ts), which is also what gives it a configuration key of its own: `chromium`
runs the same engine at the same viewport, and the origin is what tells the two apart.
Each names a `testIgnore` of its own because `e2e/playwright.config.ts`'s own `testIgnore` holds
`stubSpecs`, to keep a project that names neither selector from picking these rows up; a
project's `testIgnore` replaces this one's, so an array without `stubSpecs` is what lets these
rows reach the projects that exist for them: `[]` for `stub-phone` and `stub-layout`, and for
`stub` the layout spec alone (`layoutRuleSpecs`), whose rows `stub-layout` runs.
Recording (`DISPATCH_E2E_STUB_RECORD=1`) is the one run where these rows meet the real stack:
the project takes the harness's base URL, the static server is not started, and each row writes
what it fetched (e2e/stub/stub-test.ts).
`retries: 0` on all three, for two reasons of this layer's own. On replay a stubbed row reaches
no server, no database and no fake: its answers come from a committed file, so a row that
fails once and passes once is not a flake to be retried past but a defect of the recording,
the page or the row, and the lane should say so. A recording run does reach the real
harness, and it takes no retry either, deliberately: it is the run that writes what every
later replay reads, so a row that only passed on a second attempt would commit whatever
that attempt happened to fetch. And the dead-recording guard
(`deadRecordingGuard`, e2e/stub/stub-test.ts) would otherwise be retried away: measured in
this issue's pod, Playwright re-runs a row that called `test.skip` without running its
fixtures at all, so the guard's refusal is raised on the first attempt and never on the
retry, and the run reports the row flaky and exits 0.

`stub-phone`:
The phone half, which `iphone` is to `chromium`, and exactly that: `stub` runs every stub row,
`stub-layout`'s apart, as `chromium` runs every row of the suite, and this one greps `@phone` as
`iphone` does. `stub` does **not** invert the tag, which it did until a review read the
three rows that cost: a `@phone` row that `chromium` ran at the desktop width lost that
case in the move, and a moved row has to assert what it asserted before. A row that is a
phone row alone carries ` @phone-only` beside its `@phone`, which this project greps and
`stub` inverts - the second tag, and not the first, is the one a desktop project may
invert. Those rows used to say it in their own bodies instead, with a `test.skip` against
`testInfo.project.name`, so `stub` scheduled a row it was never going to run.

`stub-layout`:
The layout rows of the stubbed layer (`layout-rule.stub.e2e.ts`, which `layoutRuleSpecs`
names), with `stub`'s browser, origin, `grepInvert` and `retries: 0`, plus `workers: 1`.
`stub` ignores that file and this project selects no other, so its rows run here alone; none
of them carries `@phone`, so `stub-phone` runs none of them either. `layoutRowTimeoutMs`
(e2e/layout-check.ts) gives a row 6 s for each reading it takes, and never less than 60 s.
Measured in build Jobs with a 4-CPU limit and four Playwright workers, a layout row run alone
read in a median of 1.1 to 2.0 s and at most 3.7 s. Four heavy layout rows run at once on the
four workers, as one CI shard leg ran them, read in medians of 3.3 to 5.2 s and at most
15.9 s, and one of them failed. With the cap a run takes its layout rows one at a time while
its other workers run its other rows: Playwright takes `workers` per project, as the paragraph
of `aloneProjects` says, and the run's own `workers` stays what it was given. The cap is the
project's one remedy: a row's time budget is `layoutRowTimeoutMs`'s, `retries: 0` is `stub`'s,
and no row skips. The rows' recordings are under `e2e/__recordings__/stub-layout/`, since a
recording's directory is named for its project (e2e/stub/recordings.ts).

`testIgnore`:
The projects in `e2e/playwright.config.ts` that name no `testIgnore` of their own inherit this one. `stubSpecs` is
here so that a project which names neither selector never picks a stubbed row up: each stub
project names a `testIgnore` of its own that leaves `stubSpecs` out, which is what lets those
rows reach it.

`fullyParallel`:
Every row is independent: it empties its stack's database and fake listeners itself
(e2e/reset.ts), and a worker never runs two rows at once, so rows of one file may run in
different stacks. A file whose rows must run in order says so itself, with
`test.describe.configure({ mode: "serial" })` and the reason.

`workers`:
One worker by default, where Playwright's own default is half the machine's cores. A worker
costs a whole stack - a Postgres, a Go server and three to six fake listeners
(e2e/harness-pool.ts) - so a 16-core workstation would otherwise start eight of them before
its first row. CI names its own `--workers`, which `globalSetup` reads as `config.workers`
and starts that many stacks for.

`retries`:
One retry on CI, none locally. A row that fails once and passes on the retry is reported
`flaky` rather than failed, which is what the merged report of the dispatch-browser lane
publishes its flake rate from. Locally a retry would hide a failure the developer is looking
at, and `bun run e2e` is read as pass or fail. This is the value of every project that sets
none of its own: the three `-alone` projects, `chromium-view-ack-timing`, `chromium-bus`,
`chromium-layout`, the two `visual` ones, the three stubbed ones and the multiprocess one each set
`retries: 0`, each for a reason its own paragraph gives.

`reporter`:
`failure-reporter.ts` writes nothing and prints nothing, and is the one way `globalTeardown`
learns how this run's rows ended, which is what decides whether its stack logs are kept
(e2e/run-outcome.ts says why no other way reaches it). It is in every run that takes this
list - and a `--reporter` on the command line REPLACES this list rather than adding to it,
which is why a run given one keeps its logs whatever it did, and why
.github/scripts/dispatch-browser-shard-suite.sh and dispatch-browser-alone-suite.sh name
this file in theirs. `shard-reporter.ts` does nothing in a run without `--shard`, and in one
with it places the rows on the legs by measured row time in place of Playwright's split by
count (e2e/shard-split.ts says why), so a local `--shard` run holds the rows the CI leg of
that number holds; the shard job names it in its own list for the same reason as above. With
E2E_MEASURE_FILE set, the timing fixture's reporter writes one row per test beside the list
reporter's own output (e2e/measure-reporter.ts); the optional timing reporter is absent when E2E_MEASURE_FILE is unset. Under
Bazel, where TEST_UNDECLARED_OUTPUTS_DIR is set, the list also holds Playwright's own `json`
reporter, which writes playwright-report.json into the target's undeclared outputs, where
tools/bazelci/cmd/bazel-cache and the stable-proof evaluator read it; a run given a
`--reporter` of its own writes no such report, and a target that runs Playwright more than
once in one action keeps the last run's report. Where XML_OUTPUT_FILE is set, as Bazel sets it
for a test action, the list also holds Playwright's `junit` reporter, writing the target's
test.xml with each case's project in its name and each failed try before the last
(`includeProjectInTestName`, `includeRetries`): the daily flaky-test reading
(tools/bazelci/results) reads a browser target's cases from it. With PLAYWRIGHT_BLOB_OUTPUT_NAME
set, as e2e/sealed-browser-run.sh sets it for the alone and bus targets, the list also holds
Playwright's `blob` reporter. CI's browser targets run
Playwright with a `--reporter` list of their own (.github/scripts/dispatch-browser-shard-suite.sh
and dispatch-browser-alone-suite.sh), so each names `junit` there too, with the same file and
options through Playwright's `PLAYWRIGHT_JUNIT_*` environment variables.

`trace`:
One value for both runs. `retain-on-first-failure` records the first attempt and keeps it
when that attempt failed (`mode === "retain-on-first-failure" && this._testInfo.retry
=== 0`, node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/worker/
workerProcessEntry.js:554), so a flaky row carries the trace of the attempt that failed,
which is the one that explains it. `on-first-retry` records on the retry alone (:550,
`retry === 1`), and a row is flaky exactly when its retry passed, so that mode would keep
a trace of a green run and leave the failure none. Locally, with `retries: 0`, the first
attempt is the only attempt, so this is the `retain-on-failure` the suite had before.
The trace records every action, the console and the sources, and leaves out three things:
the screencast, a stream of JPEG frames of the page (`screenshots: false`), the DOM snapshot
Playwright takes before and after each action (`snapshots: false`), and the network, which
Playwright 1.64.1 records only beside the DOM snapshots (its tracing starts the HAR tracer
`if (options.snapshotDom)`, node_modules/.bun/playwright-core@1.64.1/node_modules/
playwright-core/lib/coreBundle.js:26932-26933). So a failed row's trace lists what the row
did with no view of the page and no request; the `screenshot` below is the page's view. A
trace is recorded on every first attempt and kept for the few that fail, so what recording
costs, every row pays, and the shard machines are CPU-bound, so that CPU is the lane's
machine time. Measured in the shard job's CI image on 4 CPUs, over one leg of the full lane
(`--shard=1/24`, 158 rows): with the screencast and the DOM snapshots, three runs took 331 to
342 s and 842 to 885 CPU-seconds; with neither, 277 s and 621 CPU-seconds, and Chromium's GPU
process used 17 CPU-seconds against 87 to 92; with only the screencast left out, 303 s; with only
the DOM snapshots left out, 297 s.
Playwright 1.64.1 applies one `snapshots` value to every attempt it records, so recording
DOM snapshots on a retry alone would take a fixture of our own, and the suite has none.
The full trace of a failure, with the screencast, the DOM and the network, comes from a local
run of the row with `screenshots: true` and `snapshots: true` set in the `trace` of
`e2e/playwright.config.ts`, from packages/dispatch: `bunx playwright test --config
e2e/playwright.config.ts --project=<project> e2e/<file>:<line> --retries=0 --trace on`.
`--trace on` alone, without that edit, replaces the option's mode and keeps the rest of it
(node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/common/index.js:583-585).
Recording every first attempt leaves each worker's trace files in its artifacts directory
(`<outputDir>/.playwright-artifacts-<n>/traces`) until the worker exits, with no screencast
frames among them (`screenshots: false`). The same directory holds the temporary pictures of
the `screenshot` below: one for each page open at a context's close, taken in every row, moved
into a failed row's results and left there by a passing one (`_createTemporaryArtifact` and
`_snapshotPage`, node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/index.js:611-626).
Playwright 1.64.1's runner removed them before it
let the worker's stop end, and timed that wait by heartbeats of a worker that had already
exited, so a slow disk printed "worker-<n> process did not exit within 300000ms after stop"
for a worker that had exited. patches/playwright@1.64.1.patch removes them in the background
instead, and e2e/__tests__/playwright-worker-exit.test.ts holds that.

`screenshot`:
The one picture of the page when a row fails: the trace records neither screencast
frames (`screenshots: false`) nor DOM snapshots (`snapshots: false`). Each time a context
closes during a row, Playwright 1.64.1 takes a temporary picture of every page still open
in it, and keeps those pictures only when the row failed (`captureTemporary` and
`persistTemporary`, node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/
index.js:585-600); a failed row's pages still open when its function ends are pictured
then. So a passing row still pays one picture for each page open at each context's close,
and keeps none of them.

`globalSetup`:
Starts this run's stacks and checks each of them before any row (e2e/global-setup.ts), and
stops them afterwards (e2e/global-teardown.ts). Both hooks are declared for every run,
including the two that start nothing - the stubbed layer alone, and a run against servers a
person started - because that decision is the hook's own, which is where a reader now finds
it. A deployed run starts a stack of the fakes alone, and the hook says why.
Before any of that, in every run, it builds the library every Chromium preloads (`projects`
below) with `cc`, in a directory it makes for the run under the machine's temporary directory,
which this user alone reads and no other run names; the teardown removes it. A machine without
`cc` fails the run there. A run whose caller names the library in `DISPATCH_E2E_CHROMIUM_NETLINK`
builds and removes nothing, and stops there only if it cannot read that file:
`e2e/visual-run.sh` builds the library on the host, since its pinned Playwright image has no
`cc`, and mounts it into the container read-only.

`webServer`:
The one server `e2e/playwright.config.ts` declares itself, and it serves files: the built SPA, for the
stubbed layer's own origin (e2e/stub/static-server.ts). The harness is the pool's, which
`globalSetup` starts (e2e/harness-pool.ts).
It is declared for a run that holds a stubbed row and for no other (e2e/stub/selection.ts
says which runs those are and why the question has to be asked at all).
`reuseExistingServer: false`, deliberately, and it is the one thing that makes the fixed
port safe. The port has to be fixed because Playwright polls a URL before the command it
starts exists; reusing whatever answers it would let a second checkout on one machine
replay this one's rows against that one's `web/dist`, silently, since the probe only asks
for a document every build serves. Refusing instead makes the collision a message:
Playwright says the port is in use and names it, and `DISPATCH_E2E_STUB_PORT` moves this
run off it.

`cwd`:
Playwright runs a `webServer` command in the config's own directory, and every
command of this package is written from the package root, as `package.json`'s
scripts are.

`projects`:
A deployed run (`PLAYWRIGHT_BASE_URL`, `bun run e2e:deployed`) gets no stub project at
all: the stubbed layer replays a recording against a build this checkout made, so against
a deployed server it would prove nothing about either, and `e2e:deployed` names no project
and builds no `web/dist` to serve. `stub.declared` is that answer, and `holdsStubRow`
in `webServer` (`e2e/playwright.config.ts`) is built on the same one, so a server can never start for a project this list leaves
out, nor a project be declared with no server to answer it.
Both visual projects (`visualProjects`) are declared in every run, as the paragraph of `visualProjects` says.

Every project that runs Chromium launches it with e2e/chromium-netlink.c preloaded
(`LD_PRELOAD`; `heldFromHostNetwork` and `chromiumLaunch`, e2e/chromium-network.ts). Chromium
reads the host's addresses and links through a NETLINK_ROUTE socket and, at each change, fails
every request still waiting for a connection with `net::ERR_NETWORK_CHANGED`; on a machine where
other containers start and stop, a page that kept ten requests queued met that error 34 to 64
times in 8 s, and a row then failed as its page's navigation failed, or as its page reloaded
itself after a script failed to download. The library refuses Chromium that one socket, so
Chromium reads no change of the host's network, which the suite, all on 127.0.0.1, has no use
for. A spec that sets Chromium's `launchOptions` itself sets them through `chromiumLaunch`, since
its own replace its project's. Firefox and WebKit take nothing of it.
