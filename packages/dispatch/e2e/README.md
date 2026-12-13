# The Dispatch browser suite

In this file, "this package" is `packages/dispatch`, a path is from `packages/dispatch` where that directory holds it and from the repository root otherwise, and each command runs where its own text says.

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

Playwright runs under Node, which reads `@legion/contracts` from that package's
built `dist/`, and a fresh checkout has no `dist/`: `bun install` makes none.
The hook does not build it and cannot. Playwright loads
`e2e/playwright.config.ts` before it runs any hook, and that config imports the
package, so a run that has not built it is already dead when the hook is
reached. Whoever starts Playwright builds it instead: `bun run e2e` and the
package's other e2e scripts run `build:contracts` first, every CI job that runs
the suite carries a `Build contracts for dispatch e2e` step
(`.github/workflows/dispatch-browser.yaml`), and a Playwright command you type
yourself needs `bun run build:contracts` once.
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
Before starting Dispatch with a caller-supplied bus, start the Envoy listener on that bus and wait for `/readyz` to answer 200, or start the test `natsd` with `-envoy-stream` and wait for `natsd: provisioned ENVOY_NOTIFICATIONS`.

`DATABASE_URL` is a one-stack run's input unless it names a Postgres of its own
(stacks, below), and must name an isolated
loopback database: `e2e/seed.ts` empties it before every row by default (the paragraph of the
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
worker inherits, which is the only variable that hook writes, so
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
view-switch timing, bus or stub project, starts neither, so a run of `e2e/rich-list-tab.e2e.ts`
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

The reset before each row (`resetDatabase`, `e2e/seed.ts`) accounts for every table of the
schema in one of four groups: the tables its list names and every table whose foreign key
reaches one of those, directly or through another such table; the store's tables it deletes a
scenario's rows from; the rows it writes back; and the tables it keeps, each with its reason
beside its name (`kept`). A migration that adds a table puts it in one of them: the row of
`e2e/reset.e2e.ts` reads the schema the server migrated and fails naming each table in none, an
empty table included.
The required root and kept lists also cover older server builds.
A missing listed table is skipped only when one checked-out migration creates it and `public.schema_migrations` does not record that version.
A later recorded version does not prove that an earlier one ran, since migrations can merge out of order.
An existing listed table is always included, even when its creating version is not recorded.
A missing table whose version is recorded, or whose creator is not unique, still fails with its name.

Search reads `search_items`, which the server's search items worker fills from the live tables on a one-second tick, so a write becomes searchable within about one tick of its commit, not at once.
A row that searches for what it has just written waits for each such item first with `searchable` (`e2e/search.ts`), which polls the keyword search for the item for at most 5 s.
The reset runs before every row by default, as the automatic fixture `freshDatabase`
(`e2e/test.ts`). One file runs it once instead: `e2e/conversation-large.e2e.ts`, whose three
rows read one issue whose seed takes about a minute. Its rows are one serial group that
overrides `freshDatabase` with no reset, and the group's `beforeAll` resets the database once
and then seeds, before the first row; each row opens a browser context of its own.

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

For a spec you add or change, the browser CI checks that run it must pass at the head to prove
the change: `dispatch-browser-pr` on a pull request, and `dispatch-browser` under the
`lane:dispatch_browser` label and in the merge queue.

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
menu and Quote reply specs in Chromium and the iPhone project against the real stack.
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
The header sweeps check these ordered groups geometrically at every sampled width (`readHeader`, `e2e/ask-header-reader.ts`).
All requested widths are sampled in one browser call, which sizes the header to each width, reads it there and then restores its original style.
A range sweep reads the host width separately to set its upper bound.
Only card headers wait two native browser rendering frames, in the page, after each width and after the restoration, so their resize observers can choose the lines.
With `page.clock` installed, the reader uses Playwright's bound native `requestAnimationFrame`, not the clock's callbacks.
Decision-block and record headers use CSS layout and need no frame wait.
Outside `NoTooltips`, the asker/session group stays on one line and only time may add the next provenance line; an extra line cannot hide a reordered group.
The spec measures room before Rewrite and does not use displacement.
It includes the state/copy group and its reserved float.
When the failed badge is hidden, every box returns to its position before Rewrite.
When the badge is shown again, every box returns to its failed-state position.
`e2e/ask-card-badge-narrow-phone.e2e.ts` holds every part of the top row inside the card on 320 px, 360 px and 390 px phones, and `e2e/ask-card-badge-notooltips.e2e.ts` holds the `NoTooltips` rows.
Run them with `bun run e2e -- --project=chromium --project=iphone e2e/ask-card-badge.e2e.ts e2e/ask-card-badge-narrow-phone.e2e.ts e2e/ask-card-badge-notooltips.e2e.ts`.
`e2e:ask-card:run` does not name them, so they run on the full lane.

`e2e/ask-card-define-ends.e2e.ts` checks Define under a model delayed by 40 seconds, model refusals of 429 and 500, a database insert delayed by 45 or 200 seconds, a refused insert, and a second press on the same word 35 seconds into the 200-second hold (check df2038f1, cases a–f and h).
It also checks a model delayed by 20 seconds, past the page's 15-second try, while the database refuses every insert (case i).
It is an untagged general spec, so the full browser lane (`dispatch-browser`) runs it in its desktop Chromium project; neither `bun run e2e:ask-card` nor the pull-request lane runs it.
The before-merge proof of check df2038f1 also runs it by name: `bun run e2e:define-ends:run` runs those eight rows over an already-built dashboard, with four isolated stacks and no retries.
Each row asserts the fault's own evidence before the outcome: an answer within 150 seconds of the first press, visible defining words until then, no pending-change card for Define, no send under its key after the answer or the bound, and the case's definition, failure reason, model-call count and stored-row count.
The test measures the actual browser keydown and records page mutations, every keyed send and its answer, the stand-in's actual response and times, and every trigger attempt.
It observes sends until 30 seconds after the popover answers or 210 seconds after the press, whichever comes first, and leaves the page open until held inserts finish or Dispatch cancels them before counting rows.
Trigger evidence uses sequences, including a separate record for a completed sleep, a caught statement cancellation and a refused insert, so a rollback cannot erase the fault's evidence; a statement Dispatch ends without the handler's record is read from the trigger's polls, where the last time the insert was seen sleeping is the lower bound of its end.
Each row writes the timeline to `define-timeline.json` and a screenshot of the page, taken once the observation ends and before the page closes, to `define-result.png`, both in its own output directory (`testInfo.outputPath`).
It attaches both by path, so a passing row keeps them as a failing one does; the timeline includes a loading-only popover or late-change cards when an outcome fails.
The rows use their own timeout and `SLOW(>=2s)` comments because their real fault intervals and observation windows are the behavior under test.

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

Playwright's own `--workers <n>` runs the suite in parallel, and the config's
default is 1. `e2e/global-setup.ts` starts one stack
per worker before the first row. A stack is a whole harness of its own — a
Dispatch server, the three fakes, the plain-HTTP proxy, a file-store bucket and
ports the OS chose — and a Postgres of its own, because `e2e/seed.ts` empties
its stack's database before every row by default. A worker finds its stack by
`TEST_PARALLEL_INDEX`, which Playwright gives it and a restarted worker keeps;
`e2e/harness-ports.ts` resolves it against the `DISPATCH_E2E_STACKS` manifest
the hook wrote, for the ports and for psql's database alike.

A stack's Postgres comes from one of two variables, and a run of more than one
stack that sets neither is refused. On a machine with Docker and no Postgres
binaries, `DISPATCH_E2E_PG_IMAGE` is a `docker run` of the image digest you
name. CI's visual, multiprocess, embedder and ask-card jobs and the two-build
job's browser half also use it because they run on the runner. On a machine
with a Postgres installation and no Docker, such as an issue pod or CI's shard
and alone jobs, which run in a container carrying PostgreSQL 18 with `vector`,
`DISPATCH_E2E_PG_BIN` is a directory holding `initdb` and `pg_ctl`.
Each stack's data lives in its own `worker-<i>` directory under the run's own
temporary directory and goes with the run. Either way the server runs with
crash safety off (`fsync`, `full_page_writes`, `synchronous_commit`), so no
commit waits for the disk: a database you name in `DATABASE_URL` keeps its
own settings, and where its commits wait for a disk that stalls, a write a
closed page left in flight can hold a table past the reset's 5 s.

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
DISPATCH_E2E_PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:769c2693efe456e6c27ad4f1a587a09b0bb921263051fbab0bfacced217425e7 \
  DISPATCH_E2E_PG_STALL_DIR="$(mktemp -d)" bun run e2e:multiprocess
```

It builds the contracts and the dashboard (`web/dist`), then runs Playwright with `DISPATCH_E2E_PROCESSES=2`.
`bun run e2e:multiprocess:run` is that last part alone, over a dashboard that is already built, which CI runs after building `web/dist` (`dispatch-two-builds`) or downloading the `dashboard` job's artifact (`dispatch-browser.yaml`'s multiprocess job).
The run is: Dispatch A on `DISPATCH_E2E_PORT_A` serving `web/dist`, Dispatch B on `DISPATCH_E2E_PORT_B` serving `DISPATCH_E2E_WEB_DIST_B` (A's dist where it is unset), and `e2e/round-robin-proxy.ts` on `DISPATCH_E2E_PORT`, which alternates requests and websockets between them.
As every harness port, each is used as given when set and chosen by the OS when unset.
The proxy starts before the servers, since both serve its origin, so A's and B's ports are held first (a `held-port.py keep` each) and each server serves on its keeper's port.
Both servers sign cookies with one key the run generates, so a person stays signed in whichever answers.
`DISPATCH_E2E_SERVER_BIN` runs a prebuilt `envoy-dispatch` instead of the one `run-server.sh` builds from this checkout, and `DISPATCH_E2E_BINARY_B` gives Dispatch B one of its own (the harness hands it on as B's `DISPATCH_E2E_SERVER_BIN`), so a run can put two builds of the server against the one database.
`scripts/e2e/dispatch-two-builds.sh` and the cross-build spec below are the proofs that use it.
It runs the `*.multiprocess.e2e.ts` specs but the sign-in spec below, in Chromium, which the default run leaves out; arguments after `--` reach Playwright (`bun run e2e:multiprocess -- <name>.multiprocess.e2e.ts`).
Of those, `e2e/two-builds.multiprocess.e2e.ts` runs only in a run that names a B of its own, with `DISPATCH_E2E_WEB_DIST_B` or `DISPATCH_E2E_BINARY_B`, the way the sign-in spec runs only under `oidc`: without one, B serves A's dist, and there is no pair to test.
A spec pins a request to one process with the `X-Dispatch-E2E-Process: a|b` header or a whole browser context with the `dispatch-e2e-process` cookie, or splits a context with the `dispatch-e2e-page` and `dispatch-e2e-api` cookies (its page from one process, its API, sockets and `/auth` from the other).
It reads which process served what from the proxy's `/_proxy/requests` and `/_proxy/sockets`; `e2e/harness-processes.ts` and `e2e/round-robin-proxy.ts` hold the whole contract.
Each relayed HTTP response also carries `X-Dispatch-E2E-Response`: JSON containing its `process`, upstream `origin` and unique request `id`.
That id appears on the matching `/_proxy/requests` entry.
The proxy sets this test-only header after the upstream answers; neither a proxy-owned response nor an unreachable upstream gets one.
A row stops, kills and starts one process through its stack's control: `stopProcess`, `killProcess`, `startProcess` and `restoreProcesses` (`e2e/process-control.ts`) call the control server the harness pool runs beside each stack (`e2e/harness-pool.ts`).
While a process is stopped, the proxy sends every request and websocket meant for it to the one still serving, as a load balancer does for a pod that has gone.
`startProcess` can start a process on another web dist, and the reset before each row (`resetDatabase`, `e2e/seed.ts`) restores both processes with the builds the run gave them, so a row that failed leaves the next row the run's own pair.
`stopProcess` sends SIGTERM and lets in-flight answers drain; `killProcess` uses `POST /kill/{a|b}`, marks the exit as expected, sends SIGKILL to that exact process group and waits for its exit without draining.
Both tell the proxy to route around the process before signaling it, and both leave its kept socket available for `startProcess` or the next reset's restore.
`e2e/define-lost-answer.multiprocess.e2e.ts` pins the browser to A with `dispatch-e2e-process`, holds the committed Define's answer in a `request_keys` update trigger, proves the row committed without answering, kills A, drops the trigger and requires B to return that definition without another model call (check df2038f1, case g).
A SIGKILLed process runs no deregister, so its registry row would stay for the prune loop's ten minutes; the row deletes A's registry rows as A's own deregister would and starts A again, so the next multiprocess row finds two registered live processes (`forgetKilledProcess`, `e2e/define-faults.ts`).
The full lane's multiprocess job runs it with the other `*.multiprocess.e2e.ts` specs, and the before-merge proof of check df2038f1 also runs it by name over an already-built dashboard: `bun run e2e:multiprocess:run -- --project=chromium --workers=1 --retries=0 define-lost-answer.multiprocess`.
It writes and attaches the same timeline and final page screenshot, and observes the same 150-second answer bound and post-answer send window, as the one-process rows.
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

To run one build's page against another build's server, give B the whole build, as CI's `dispatch-two-builds` job does:

```bash
DISPATCH_E2E_BINARY_B=<dir>/envoy-dispatch DISPATCH_E2E_WEB_DIST_B=<dir>/web \
  bun run e2e:multiprocess -- cross-build.multiprocess
```

B then runs that envoy-dispatch and serves that web dist (both paths absolute or from `packages/envoy`).
That build must be `legion-envoy-v30.11.0` or later, which `build-dispatch-build.sh` refuses to go below: it writes the default assignee every project needs since migration `20261111210103`, it serves on the port the harness holds for it, as A does, and signs cookies with the run's shared key, so no run names a port for B and the run's global setup checks it like any other B.
`e2e/cross-build.multiprocess.e2e.ts` splits each browser context, its page from one build and its API, sockets and `/auth` from the other.
It refuses a `DISPATCH_E2E_WEB_DIST_B` other than A's dist without `DISPATCH_E2E_BINARY_B`, since it reads a page of B only from the build beside that binary.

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
`e2e/signin.multiprocess.e2e.ts` runs then, which starts a sign-in at `/auth/start` on Dispatch A
and completes it at `/auth/callback` on B:

```bash
DATABASE_URL='postgres://127.0.0.1:55432/dispatch_<issue>?user=postgres&password=dispatch&sslmode=disable' \
  DISPATCH_E2E_SIGNIN=oidc bun run e2e:multiprocess
```

It needs `DISPATCH_E2E_PROCESSES=2`, which `e2e:multiprocess:run` sets and `e2e:multiprocess`
reaches through it; any value other than `oidc` or unset is refused.

The rows `k-one-row`, `k-bar` and `k-no-growth` of `e2e/table-controls.stub.e2e.ts` each attach `table-controls coverage`: a JSON record of every check the row completed, each by its page, its size, the state or act it read, and the check (`e2e/table-controls-coverage.ts`).
`k-one-row` and `k-no-growth` open each page once at each size for the checks they make on it, `k-one-row` reading the header line of the Inbox and of its drawer on that visit, but where a state needs a page of its own: both open the priorities page's two fault tabs, and `k-no-growth` reads the priority page under two narrowings, a word in its search box and its Unclaimed flag, each with its own acts on a page opened afresh.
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

`e2e/issue-details.diagnostic.stub.e2e.ts` tests these helpers.
From the repository root, build the prerequisites, then run that file:

```bash
cd packages/dispatch
bun run build:contracts
bun run build:web
bunx playwright test --config e2e/playwright.config.ts --project=stub e2e/issue-details.diagnostic.stub.e2e.ts
```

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
| `artifact` | Original and resolved web-dist directory, absolute index and entry paths, and `source_binding`, what ties that dist to a build (`sourceBindingOf`): `native-test-spawn-declared-input-digests` for this tree's `web/dist`, a declared input of the test spawn whose file digests Bazel records; `build-dispatch-build-directory-commit-file` for a `build-dispatch-build.sh` directory, known only by the `COMMIT` beside its `web/`, a label that claims no build spawn and no receipt; and `none` for any other dist. |
| `document`, `entry` | Response `url`, `status`, `body_bytes`, raw `sha256`, `component_sha256`, `expected_component_sha256`, receipt-relative `receipt_component_path`, proxy `attribution` (`id`, `origin`, `process`) and the matching `proxy_request`. The document also retains `body_base64` and `named_entry`. These document-only fields are `null` on the entry. |
| `document.runtime_insertion` | `null`, or the exact RUM insertion's `format`, byte `offset` and `bytes_base64`, as described below. The entry's insertion is always `null`. |
| `valid`, `problems` | Whether every required measurement passed, and each refusal. A failed or absent response remains visible in an invalid record; a missing response object is `null`. |

The environment object keeps `DISPATCH_PREVIOUS_BUILD`, `DISPATCH_FIRST_ROLLOUT_BUILD`, `FIRST_ROLLOUT_COMMIT`, `DISPATCH_E2E_FIRST_ROLLOUT_COMMIT`, `DISPATCH_E2E_BINARY_B`, `DISPATCH_E2E_SERVER_BIN`, `DISPATCH_E2E_WEB_DIST_B` and `DISPATCH_E2E_RETENTION_BUILD`.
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
Every existing compatibility, migration, first-rollout, roll and rollback assertion still runs.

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

Later same-side navigations do not replace a first served measurement with a cached entry.
The measured same-tab switches already install HTTP routes for their fault scenarios, including the retired tab's held label save before its reload.
[Playwright's existing routing behavior disables HTTP cache](https://playwright.dev/docs/api/class-page#page-route); the measurement helper adds no route or cache override.
The missing-asset row remains a negative routing control: it opens a JSON 404, not an app document with an entry chunk.
Skipped rows produce no required measurement.
A downstream proof must require the expected row/side coverage from a freshly executed, passing native test invocation; records from a failed, skipped or cached test result cannot fill that requirement.

These records identify consumed component bytes, not a source commit or equivalence to a fresh build.
For a build-directory side, the native consumer must still match the original test-spawn input names/directories to the captured build spawn and its receipt, preserve the existing build/cache source-identity evidence, and check each component hash.
This tree's `web/dist` has no build spawn: the job's dashboard step builds it before Bazel, and the browser target declares it as input (`e2e_inputs` in `packages/dispatch/BUILD.bazel`).
For that side, the native consumer compares each component hash with the digest of the same file among that test spawn's declared inputs, and takes the expected commit from the `GITHUB_SHA` Bazel records in the same spawn's environment.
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

DISPATCH_E2E_BINARY_B="$DISPATCH_FIRST_ROLLOUT_BUILD/envoy-dispatch" \
DISPATCH_E2E_WEB_DIST_B="$DISPATCH_FIRST_ROLLOUT_BUILD/web" \
DISPATCH_E2E_FIRST_ROLLOUT_COMMIT="$FIRST_ROLLOUT_COMMIT" \
  bun run e2e:multiprocess:run -- --workers=1 \
  --output e2e/test-results/consumption-first-rollout cross-build.multiprocess

env -u DISPATCH_E2E_BINARY_B -u DISPATCH_E2E_FIRST_ROLLOUT_COMMIT \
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
The row has no `@pr` tag; select it explicitly:

```bash
cd packages/dispatch
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium \
  e2e/attribution-move.e2e.ts --workers=1
```

Build the contracts once with `bun run build:contracts` and install Chromium before this command; it builds no web bundle.
Give the harness a prebuilt `web/dist`, or set `DISPATCH_E2E_SERVER_WEB_DIST` to an absolute path to the web build to prove.
Run this same test unchanged against the pre-change build and the head build.
Its selectors use the existing PR identity, not the new reason, so the pre-change failure must be the missing explanation after fixture, navigation and pin assertions have passed.
Use the PostgreSQL 18 provider above with `DATABASE_URL` unset, or replace that provider with an isolated loopback `DATABASE_URL`; the harness empties its database.
Run neither variant against production.

### Lists of options

`e2e/table-controls-interactions.e2e.ts` generates six independent tests under the title prefix `every list of options a reader picks from holds a text box that narrows it, at 1440 and 390`: Search, Issues and Inbox, Agents, Documents, Issue properties and Settings, and Delivery.
Each test keeps `@webkit` and the file's Chromium selection; its narrow viewport is part of the test, not an `iphone` project row.
The 24 single-pick descriptors and the Edit priorities multi-pick body run at both widths, giving 50 case-viewport combinations per browser.
Each test seeds once through `seedPickLists`, then reads its group at 1440x900 and 390x664, with `step` 0 and 1.
Each viewport starts with `page.goto("/")`, because an in-app route change keeps the shell's open dialogs, including Search.
Reaches within a viewport retain in-app route changes to avoid extra page loads.
Each group keeps descriptor order and state dependencies.
The List, Board and Inbox pick P3 to P1 to P2 to P0.
The two Snoozes grow Later to 1 then 2 at 1440 and 3 then 4 at 390.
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

## Redesigned issue-page fixtures

`e2e/issue-page-redesign.e2e.ts` uses `e2e/redesign/public-source.ts` to seed synthetic records through supported product routes.
Each fixture name gets its own project within a scenario, and repeated loads of that name reuse its fixture.

`BF-01` uses the plan fixture so every node-based view has a specific words surface to compare.
It waits for that fixture node's words before each frame measurement and requires both rectangles.
Documents records the words comparison as inapplicable because it draws resource entries, while retaining the other frame assertions.

`OR-05` derives expected membership from complete canonical walks, including every cursor page and older-comment window.
A closed, view-independent classification excludes named non-row identities, wire-marked memos, data-only kinds, and every descendant whose parent closure reaches a memo or margin thread; unknown kinds throw.
Each earlier view loads its canonical and local pages, then checks its settled drawn ids against the expected set without adding to it.
Graph must retain every expected identity in its complete server walk and loaded rows; surface-hosted descendants remain required in the server walk but are exempt from row checks.

`GV-07` shares that classification and browser page loader, but takes its complete independent API walk from Graph itself, including results and all plan tasks.
The public plan fixture supplies its owner, anchored margin comment, seeded plan descendant and wire-marked memos without a native manifest; unknown kinds and unseeded issue identities still throw.
`OR-05` keeps its native capability gate, canonical witnesses and earlier-view membership claims.
`GV-07` requires every API-admitted node through `nodeRow`, retaining the exact-SHA legacy identity mapping and its collision refusal.
It compares every flattened UI row's ancestor path with API-derived placements, including serving parents, nearest drawn ancestors, descendant checks and results repeated under shared checks.
Every Graph `[data-decision-statements] a` must resolve from its owning row and actual address to a recorded, directed `shaped` tuple using API block and document metadata.
Decision cards remain allowed, and the provenance-free statement must have no shaping link.
That check counts the `[data-decision-statements] a` links inside every row `nodeRow` matches for the statement, reads the count with `settledValue` (`e2e/settled.ts`) until two reads a poll apart agree, and compares the settled count with 0 in an ordinary `expect`.
A link that stays drawn gives a stable nonzero count, which fails that comparison; the check does not wait for the count to fall to 0.
The `gv07-api-oracle` attachment records the first admitted node with a canonical child as `erasureCandidate` and the provenance-free statement's ID as `inventionTarget`.
It declares both targets before capture so evidence tooling does not reselect them from fixture order or rendered words.
Isolated frontend controls must fail membership or placement for erasure, and provenance for an invented decision link, not setup.

`OR-17`'s read mark is a PUT, and the API client sends `Idempotency-Key` only with a POST or a PATCH (`goesUnderKey`, `web/src/api/client.ts`).
`outline/read-dwell-success` reads the mark's key from the write store instead, with `watchStoredPuts` (`e2e/keyed-writes.ts`) installed after the hold, so the watcher reads the key before the hold takes the request.
It requires exactly one stored PUT, with the mark's body and a nonempty key, beside its own count of the requests, the body and head sent, the stored mark and no second write on a return to the end.

Only the two positive Conversation setups wait for successful app reads before taking reader control.
They observe the browser's own GETs for `asks?state=all`, unfiltered `comments`, unpaged `messages`, and `events?limit=1&order=desc` for the fixture issue.
Each response must succeed, finish its body and decode as its actual JSON shape; the head's first `seq` must be positive.
Asks and comments validate each item's `id`; messages validate each item's `message.id`.
Failed requests, HTTP errors, incomplete bodies and invalid JSON fail setup; none counts as readiness.
The paused-clock polls keep `runFor(1)` so query answers can reach the page.
On the pinned base, the setup also witnesses the natural opening focus on a `[data-node-row]`.
On the current frontend, it instead requires the successful initial `/api/v2/issues/<key>/tree?view=conversation&frame=1`, validated by the exported `decodeOutlineResponse` for the requested issue and view, and rendered Conversation rows, without demanding or forcing autofocus.
Only then does `recordInput` end the base's continuing placement hold, followed by a settled geometry sample.
These observations do not expose the writer's private enabled effect; the correctly keyed PUT after the prescribed dwell remains the end-to-end proof.
The intentionally missing-read case keeps its failed read, no-write and persistence assertions without this success gate.

`outline/read-dwell-boundary` gives the first row its existing `200vh` minimum height before positioning the marker at a requested share of `0.74`.
The marker keeps its `100px` height and `200vh` bottom margin, and the setup samples the achieved share before the dwell: it must be greater than zero and less than `0.75`.
The real IntersectionObserver and dwell retain the two below-threshold 1,000 ms dwells, full visibility, the exact 999 ms advance without a write, Home and focus moving the marker offscreen, two more dwells without a write, and persisted mark zero.

`outline/read-mark-host-inventory` opens each served host at its real route and waits for that host's rendered content, not Conversation-only reads.
Plan and Threads may instead settle on their own failed-read line, scoped to the issue's content column for Plan and `[data-thread-list]` for Threads.
Both that host's no-PUT and marker evidence record the observed state as `rendered` or `read-failed`; a failed-read state is not ready-path proof.
For each host it drives End and the dwell, asserts and records the host-specific no-PUT guard, then asserts and records marker absence; persisted mark zero remains required.
The pinned base compares Spec, Verification, Plan, Decisions and Threads.
Graph and Documents are recorded separately as `no-base-surface`, neither passed nor pending: the pinned base's `parseIssuePath` and `VIEW_SLOTS` contain neither view, and `IssueOutlinePage` renders `NotFoundPage` for those routes.
The base's `/artifacts` suffix selects Conversation in `issueAddress`, so it is no substitute for Documents.
The current frontend and final runs retain all seven hosts and all marker, write and persisted-state assertions.
Graph and Documents each require the current-frontend control that mounts the real `IssueReadMark` in the shared view frame.
Each control must send an actual PUT and fail at its host's no-write assertion; a setup or marker-absence failure, or no actual PUT, makes the control unavailable, not passed.

`DISPATCH_E2E_LEGACY_BASE_FRONTEND` selects the frozen base renderer.
Only `33c09deb8c61b701d1a26b5cb90338e34dd2e05b` enables stored slug/block row mapping and the base DecisionCell locator.
Unset or empty values keep canonical-only identities and locators.
Any other nonempty value throws when the helper module is imported.
Block-row mappings cover both admission and exclusion assertions, expected DOM parents, Plan order comparisons, document-decision rows and `data-decisions-part` lookups.
They use each fixture node's stored slug and block metadata; missing metadata or two canonical identities mapping to one renderer identity fail setup.
Repeated placements of the same canonical node remain valid.
Canonical fixture identities, ask and comment identities, references, API requests and serving relationships do not change.

`LI-08` and `RO-01` require each host's successful browser data and a visible fixture witness before running that host's absence assertions.
`e2e/redesign/host-readiness.ts` installs request, response, request-failure and navigation listeners before each full navigation.
It arms only on the intended main-frame document request, after any independent Plan probe, and starts owning app API GET request objects when that navigation commits at its target URL.
An old page's same-document/hash navigation during the probe cannot arm collection; late responses or abort failures from its requests cannot prove or fail the new host, even at the same URL in the same Frame.
Static assets are not retained.
All four listeners are removed on success, pending and error paths.
The helper waits for completed bodies, requires HTTP success and JSON, and validates the actual response shape and identity.
Independent `source.request` and `page.request` reads are not browser-readiness evidence.
The current frontend's own `GET /api/v2/issues/<encoded-key>/tree?view=<host>&frame=1` must succeed; `decodeOutlineResponse` checks the requested issue, view and canonical schema after the helper checks and records the actual HTTP result.
The witness must then stand visibly inside that host, not just in the shell or a hidden marker.

The pinned base uses its real legacy reads instead.
Every host first requires its own successful issue response; `primarySpec` and `roleDocument` resolve document UUIDs from that response's actual role IDs and artifacts.
The remaining required reads are:

| Host | Frozen-base browser reads | Positive fixture witness |
| --- | --- | --- |
| Spec | Coverage, results, decisions, `asks?state=all`, Spec blocks and Verification blocks | Unique mapped requirement row and its actual browser coverage text inside `[data-spec-body]` |
| Verification | Coverage, results and Verification blocks | Unique mapped requirement row and its actual browser coverage text inside `[data-verification-body]`; the shared check need not be globally unique |
| Conversation | Coverage, results, decisions, `asks?state=all`, unfiltered comments, unpaged messages and every actually selected Spec/Verification/Plan document's blocks | Open fixture ask UUID and question inside `[data-issue-body]` |
| Decisions | Decisions and `asks?state=all` | Open fixture ask UUID and question inside `[data-decisions-body]` |
| Plan | Spec blocks and any actual Plan document's blocks | Exact visible `This issue has no plan tasks yet.` line in the issue column; the base empty Plan tree must also have `aria-busy="false"` |
| Graph | No base surface, as in the OR-17 comparison above | Current frontend only: unique canonical requirement row and its stored words inside `[data-graph-body]` |

On Spec and Verification, the witness uses the browser coverage answer's requirement text.
`spec_artifact_id` must equal the Spec UUID resolved from that browser's issue answer.
The selected requirement's `block_id` and `ref` must match the witnessed fixture statement.
The row's `[data-node-words]` must equal the returned `text`, with Playwright's `toHaveText` whitespace normalization.
The helper does not use the multiline seed prose or add a text fallback.
Missing or empty text, or a mismatched issue, Spec UUID or requirement entry, fails readiness.

The open ask is chosen because Conversation keeps it on the tree's frontier and Decisions puts it outside the initially folded agent section.
Those source-backed reasons explain the witness choice; the assertions require its unique visible row, ask type and stored question inside the selected host, not separate frontier or section predicates.

Block identities use `nodeRow` and `rendererNodeId`, including only the exact frozen-SHA mapping described above.
Shared query observers do not require duplicate requests, and no block request is invented for an absent document.
Ordinary and lenses seed no Plan document or tasks.
Their successful empty Plan state is required; an arbitrary empty tree, failed read or timeout never establishes readiness.
The canonical empty paragraph precedes `[data-plan-body]`, so its locator uses the actual issue column.

Only Plan can remain pending, and only through the unchanged `requirePlanView` probe's exact HTTP 400 `INVALID_QUERY` refusal, exact top-level message and valid serving-head receipt.
That independent probe records `capability-1-plan-view`; a successful probe still requires the host's own browser response and rendered witness.
The cases record a refused Plan host as pending, run the other hosts, and throw `PendingCapability(1)` only after their final guards.
`LI-08` keeps its final positive Spec statement guard; `RO-01` keeps its before/after/reload persisted Spec comparisons.
`RO-05` keeps its capability-3 gate, catches only the actual row-1 `PendingCapability` from `RO-01`, runs unchanged `RO-03`, then rethrows that same pending error.
Other `RO-01` errors propagate immediately, and any `RO-03` error takes precedence over retained Plan pending.
Frozen-base Graph is `no-base-surface`, neither a negative pass nor capability pending, while the current-frontend Graph guard stays required.

Each host attaches `li-08-host-<view>-readiness` or `ro-01-host-<view>-readiness`, then its corresponding `-negative` outcome.
Ready records contain the actual browser responses and visible fixture witness.
Failed readiness records fail the case and mark the negative as not run; negative failures also fail rather than becoming pending.
A negative failure refers to its already written readiness record instead of attaching the full response bodies again.
Pending and excluded hosts record why their negative did not run.
`RO-01` retains Spec Enter and double-click attempts, with a separate outcome for each.
Its absence guards select the early `[data-node-editor]` root and `ProofDocument`'s `article[aria-label="Document"]`, including an article mounted before `data-document-drawn` is set.
`NodeEditor` draws that root before its dynamic imports construct the `[data-node-editor-box]` textbox or make it mutable; legal answer and reply composers do not carry it.
The guards also select `root(page).locator("[data-node-row] [data-editor-box]")`, the row-owned whole-document stage.
`StagedDocument` mounts this existing `EditorBox` marker before `whoAmIQuery` data allows `ProofDocument` to mount, so the guard catches the loading stage too.
The row scope excludes standalone or cached documents outside rows and does not ban answer or reply composers.
Both Spec entry attempts and every successful host check these writer surfaces; each host's negative evidence records `wholeDocumentStages: 0`.
The original Spec-only `root(page).locator('[contenteditable="true"]')` checks remain after both entry attempts, in addition to these writer-surface guards.
Other hosts use neither nonexistent document markers nor a generic no-textbox/contenteditable ban.
These absence assertions do not prove every asynchronous update has finished: `useNodeEditing` reports editing from an effect.
`onEditorConstructed` hands over its editor before block drawing; `onEditorHandle` and `data-document-drawn` identify the later built document, not a successful settlement state established by an absence assertion.
Documents is outside `RO-01`; `RO-03` keeps its separate positive document-editing proof.

`PL-05` resolves its live, cycle and overtaken tasks from fixture metadata before checking order or absence.
On the pinned base it requires every noncycle live task individually and one cycle row whose tokens equal the mapped fixture cycle identities.
That row's representative identity must belong to the recorded cycle.
On the current frontend it requires every live task individually, including cycle members, without requiring the legacy cycle-row marker.
Every overtaken task must be present once and follow the complete expected live placement set.
Its row must hold no planned bar and no numeric `data-plan-start`.
The current frontend must also draw the exact canonical `[data-plan-task-id]` wrapper without `data-plan-position`.
Plan's planned-bar locators use `plannedBar` (`e2e/redesign/plan.ts`), which looks only inside the row or other container it is given, never across the issue.
On the pinned base it matches every `[data-plan-bar]` there: the base draws one bar at the task's planned position in each step's chart row, marked with the task's id, and draws no actual bar.
On the current frontend it matches only `[data-plan-bar="planned"]` or `[data-gantt-bar="planned"]`, so the actual bar stays a check of its own (`actualBar`).

`PL-11` tests literal unfolding, not navigation to Details or Documents.
At 390px it uses one fixture step's own `button[data-node-bullet]`: require Fold and one visible `[data-plan-step-detail]`, press Fold, then require Unfold, `aria-expanded="false"` on the row and its control, and no detail.
It presses Unfold exactly once, then requires one visible detail with one link naming that step's canonical id, and Fold with `aria-expanded="true"` on both elements.
The step's always-visible words cannot satisfy this assertion.
The mouse and touch contexts use genuine clicks and taps, respectively.
`pl-11-opening-closed` records the observed state before the one Unfold press; `pl-11-opening` records the observed opened state.
For a reproducible extra-Unfold control, change the step's own fold callback in `PlanViewBody.tsx` so its first Unfold returns without toggling while the initial Fold still toggles.
That control must fail `one Unfold press draws the step's own detail without a second press`, not a fixture or capability guard.

The exact frozen base has no Fold/Unfold or closed-step detail surface in `PlanFilterBody.tsx`'s Chart.
Its `pl-11-opening` record is `no-base-comparison-surface` with `executed: false`, not an opening pass or capability refusal.
The base still runs the keyboard/visual comparison over both bar rows and its visually focusable cycle row.
Skipping that cycle row with the actual arrow keys remains an order assertion failure, not an unsupported surface.

Both contexts sweep viewport widths 390, 760, 761, 900 and 1440, retaining each context's configured height and touch configuration.
These are the established finite widths from `outline/plan-view.test.tsx`, not a claim about every possible width.
The current frontend requires all 141 fixture tasks, including the descendant, in the complete independent Plan walk, then loads the browser's pages with `loadOutlinePages`.
The base compares all 140 owner tasks, with its three cycle members represented by their one real cycle row.
All identities come from the fixture's stored document/block reads; only the exact frozen frontend uses `rendererNodeId` mapping and its collision checks.
An empty, truncated or duplicate row set cannot pass.

Each width measures every navigable row, including rows outside the viewport, and sorts their measured top/left positions.
Surface-relative coordinates remain comparable when focusing a row scrolls an ancestor.
After one initial row focus, real ArrowDown presses walk the full list; ArrowDown at the end, Home, ArrowUp at the beginning and End check its boundaries.
A temporary keydown/keyup observer records trusted input and the actual focused row element before and after every press; it never moves focus.
The source-backed keydown handlers move focus synchronously, so keyup observes each transition without a per-row sleep.
Every recorded transition must equal its measured visual neighbor or boundary, and focus on a row's link cannot count as row focus.
`pl-11-keyboard-<width>` records the configured and actual viewport, allocated BodyFrame width, Plan container width, all row rectangles and identities with raw `tabindex` attributes, sorted visual ids, and the actual focus trace with viewport/scroll positions.
Each width's comparisons run immediately after its record is written.
The first failing comparison throws after that record, leaving later widths unobserved.
A passing run walks and compares every row and boundary key at all five widths.
The base has no BodyFrame allocation to report: that field is null, while its actual Plan container is still measured.
Listeners are removed after each walk, and a `finally` restores and settles the context's configured viewport before capture; `pl-11-restored-viewport` records that restoration.
`pl-11-task-identities` records canonical/renderer identities and the current frontend's independent served pages; `pl-11-loaded-pages` records its browser paging.
The row uses the suite's 60000 ms `testTimeout` and sets no timeout of its own.
The independent `requirePlanView` probe holds it pending only for HTTP 400 with top-level `code` `INVALID_QUERY`, the exact top-level `error` `view takes conversation, graph, spec, verification, decisions; "plan" is none of them` and a valid serving-head receipt.
Every other answer reaches the actual data, opening and keyboard assertions.

`DI-04` alone also maps the answered ask's packet within its exact UUID row on that pinned base.
It requires one `[data-node-content]` packet and reads the stored answer from `[data-node-answer] [data-answer-text]`.
It requires a nonempty stored answer, counts its visible occurrences after settlement and checks the drawn packet for visible high, medium or low level words.
The current frontend still requires `[data-ask-body]` and forbids `[data-decision-level]`.
`CV-01`, `CV-04` and `DI-03` keep their strict shared-ask packet and radio selectors on both frontends.
They never map to the base's private option buttons.

`SP-01` and `SP-03` read a statement's shaping decision, on the current frontend, in the one `[data-spec-item]` whose own row is the statement (`specItem`, `e2e/redesign/page.ts`).
Their shared `expectSpecItem` guard requires that item to be unique.
Inside that item they read the `[data-spec-decision]` packet whose `[data-spec-source]` names the decision's node, so a packet of another item does not count; the packet must also be unique.
`SP-01` follows that packet's "whole decision" link, requires the decision's row where it leads, and goes Back to the statement.
On the pinned base, `SP-01` reads the statement row's `[data-spec-because]` line and follows its `[data-spec-because-link]`, and `SP-03` reads the decision's `[data-spec-cell]` that names the statement in `data-spec-statements`.

`LI-10` requires nonempty statement and constraint identities, constraint words, and a reference naming that exact constraint.
An independent `readOutlineWalk` of Graph must contain the directed `constrained_by` tuple between those identities.
On the current frontend, `expectSpecItem` requires the statement's own unique Spec item; only the `[data-constrained-by]` immediately after its exact row in the statement column counts, not the provenance column or another statement's line.
In Graph, that line must immediately follow the exact statement row's `[data-node-renderer]` wrapper, because `SharedNodeItem` wraps the row but not its sibling `CanonicalLenses`.
The pinned base keeps its mapped `nodeRow` scope and the required “Constrained by” assertion.
Both views require one statement row, one owned constraint scope and one chip with the full constraint words and exact `lensGraphHref`; Graph still presses that chip and requires the exact constraint's unique row to take focus in the viewport.
No issue-wide text search, fallback locator or new DOM marker supplies the association.

`specProvenanceColumn` selects the statement's complete sibling `[data-spec-because]` column on the current frontend, or the pinned base's `[data-spec-cell][role="treeitem"]` whose `data-spec-statements` names its mapped row.
`SP-04`, `SP-05`, `DI-03` and `DN-08` use `expectSpecColumn` to require the statement's own item first on the current frontend, then one associated column on both frontends, before reading its content.
`SP-04` keeps the provenance-free statement's identity and words, reads its honest no-decision line from that column, and rejects decision packets, sources, cards and links there, including a placeholder drawn beside the statement.
`SP-04` also rejects `[data-decision-card]` and `[data-spec-because] a` inside the statement's own row.

`SP-05` and `DI-03` each insert their own ask block into their scenario's spec through `editArtifact`, with Amber and Birch options and a `shaped` reference to the inspected statement.
`addShapingAsk` discovers its real ask ID through `listIssueAsks`, selecting the ask whose `block_artifact` is the spec and whose `block_id` is that block: an issue's own block ask has no `artifact_id`.
The ask's ID, API reads and writes stay the ask's UUID.
It also carries the ask's stored block and its document's slug, which the pinned base's block-row mapping uses: that base draws a block ask as the row `<slug>#b-<block>`.
`SP-05` and `DI-03` read the ask's row through `nodeRow`, and `chooseAnswer` takes that renderer node; `CV-04` passes its existing issue-level ask record, which has no slug or block, so its row stays the ask's UUID on both frontends.
`expectAskShapesStatement` requires that answered ask's tie in `getIssueDecisions`.
`SP-05` answers it for setup, follows its own Spec packet's link, checks the landing ask's identity, then changes that answer through the shared card's Change answer, Birch radio and Save answer controls.
On the pinned base it also requires the exact `/issues/<KEY>/asks/<askId>` pathname after following the mapped link.
On the current frontend the identified landing row and shared-card checks establish the same record without requiring a particular pathname.
It reads that exact ask's changed selection and words through the API, a fresh load, Spec context and Inbox's Answers view.
The pinned base names additional shaping decisions in the statement's inline because line, each as a link whose words are cut at 32 characters.
`SP-05` selects the link whose path is its ask's own, with or without a query, not the leading decision's link.
Both `SP-05` answers and the `DI-03` answer fit within 32 characters and omit Amber and Birch.
Free text therefore cannot satisfy their selected-option DOM assertions.
`DI-03` first requires the exact open Inbox row, keeps `chooseAnswer`'s strict Amber radio and Answer controls, then reads the same ask through its API, fresh Decisions row, Inbox answer and Spec packet.
It also keeps the existing recorded agent decision's words in the statement's column.
`expectInboxAsk`, also used by `CV-04`, still requires the answered ask to leave the open Inbox and its issue's asks read to succeed.
After navigation it waits for `inboxList(page)` to be visible before checking absence, so an initial pending or failed asks read cannot count as absence.
This waits for the asks/sign-in list state, not for thread or credential reads.
Its Answers assertion requires the exact `[data-answer-row="<askId>"]` with a Change answer control, so an earlier answer or another ask cannot supply the selected option or question.

`DN-08` requires nonempty statement, person and agent identities and words, and checks that both decisions really shape that statement.
It selects both entries by exact `node.id` and checks `decided_by.kind`: `person` for the person's decision and `session` for the agent's.
Both entries have `kind: "agent"` because they are decision blocks; that field does not identify who decided.
It reads both identified packets in the statement's one complete column on the current frontend.
On the pinned base it reads the complete ordered run from the statement row's inline because line, not the cell that holds only the leading decision.
Both words must be present and both text indexes nonnegative before the person-before-agent comparison.
In Decisions it requires the person's own grouping, no waiting state, no Keep or Change, no review count or level, and no review wording.
Its Decisions row and grouping are found through `rendererNodeId(person)`.
API lookups, edits and exact reference readback keep canonical identities.
It then sends one `retype` edit to the person's decision artifact and stored block ID, keeping every read `shaped` reference and setting `replaced: true` without rewriting the words or supplying the server-owned `decided_by`.
The existing `readDecision` helper reads that same decision back to require unchanged node and document identities, person attribution, words and shaping references, with `replaced: true` and no waiting state.
The final Decisions-view assertions still require "Replaced" and reject "Waiting for review", "Kept by" and "Changed by".

`VT-01` validates the complete nonempty `/coverage` and `/results` requirement, check and result identities, stored result parents and serving relationships against the fixture.
It compares every placement's full ancestor path, retaining repeated results under each requirement their check serves.
`VT-04` requires the requirement's whole proof-context words, no independent Edit statement, Keep or Change controls, and one owned Open in Spec link with the exact encoded Spec address that retains `issue_page=new`.
It presses that link and requires the same requirement's rendered Spec row to be focused in the viewport before returning through `openView`.

`VT-03` keeps the complete requirement-card count and selects the ordinary fixture's second requirement, `r-two`, its serving check and that check's newest recorded result.
It establishes their identities, nesting and whole visible text before reading all three rectangles as one settled measurement.
The check must follow and indent within its requirement; the result must follow and indent at least as far as its check.
An independent assertion rejects visible Spec provenance cells, inline shaping-decision regions and provenance headers, even when responsive CSS stacks them vertically.
Hidden unused headers are allowed, and evidence attribution, verdict, repository and commit text is not prohibited.
The copied-provenance control is a required separate proof step, not a repository script.
That proof must visibly copy the actual Spec decision/provenance source column into Verification at each tested viewport.
Its visible `[data-spec-cell]` must fail the named assertion, “Verification has no visible Spec shaping-decision/provenance region, even when stacked”, before the flow measurement.
No execution of that separate control is claimed here.

`VT-06` fails the read its frontend draws the checks from: on the pinned base the issue's results read, and on the current frontend the canonical tree read in Verification's scope (`view=verification`).
It holds that GET from a reload, checks that the held request is that read, aborts it, and requires each aborted attempt to report its failure, a Retry and no Passed state.
Once the Retry no longer reads busy, it presses Retry, which must send the same read again and get an answer.
The checks must then return with no Passed state and no Retry, and the page must not navigate between the press and that recovery.
After that recovery the case reads the Verification document at its named cut, as a check of its own.
The cut is the missing fixture's own: `seedMissingEvidence` (`e2e/fixtures/redesign/missing-evidence.ts`) writes the five checks in `verification.md`, names that version with `POST /api/v1/artifacts/<id>/versions`, and then replaces the words of `c-out-of-date`, `Amber out-of-date evidence.`, with `Birch changed-definition evidence.`.
The public source keeps, as `missingEvidence`, the `number` that write answered, the changed check's canonical identity (its document's `ref_key`, `#`, its stored block id) and both words.
The words of `c-historical` never change, so they cannot tell the cut from the current version, and neither can a Spec version.
The changed check must be one of the fixture's checks, in the same document and block, and the current page must first draw its whole words as `Birch changed-definition evidence.`.
The case then sends `GET /api/v2/issues/<encoded-KEY>/tree?view=verification&frame=1&v=<cut>` with `Dispatch-Trees: 1` itself, on both frontends, reads `/healthz`, and attaches `capability-1-historical-verification`.
The attachment holds `head` (`/healthz`'s `commit`), the read's method, path and headers, the answer's status, `code` and `message` (the API's top-level `code` and `error` values, respectively) and its body text, and whether it was the exact refusal.
A `/healthz` that fails, or answers with no 40-character lowercase hexadecimal `commit`, fails the case.
Only an HTTP 400 answer whose JSON holds the top-level `code` `INVALID_QUERY` and the top-level string `error` `v selects historical content, which this route does not serve` exactly leaves the case pending on capability row 1.
Any other answer runs the case's historical assertions, including a 200, another 400, a 404 and a body that is not JSON.
The read must answer 200, echo `view` `verification` and hold the changed check once, its `text` holding `Amber out-of-date evidence.` and not `Birch changed-definition evidence.`.
The case then opens Verification with `v=<cut>`, requires that check's row to draw its whole words as `Amber out-of-date evidence.` and none of `Birch changed-definition evidence.`, and only then requires every check drawn with no Passed state.

`DISPATCH_E2E_CAPABILITY_EVIDENCE` names a JSON file of capability evidence for the serving provider.
When unset, the source supplies no capability evidence, so guarded cases remain pending.
An unreadable file, malformed JSON or an invalid shape fails setup instead of treating the capability as absent.
The file is an object keyed by positive decimal capability-ledger row numbers; each value has exactly these fields:

- `path`: the live product read to probe, starting with `/`.
- `property`: an array of property keys to follow in the probe's JSON answer; an empty array selects the whole answer.
- `expected`: the required JSON value, including `null` where that is the expected answer.
- `carryingCommits`: an array of lowercase, 40-character commit hashes for the provider changes.
- `readyCases`: an array of nonempty case-name strings recording the independent ready-path proof.
- `testedHead`: the lowercase, 40-character commit hash the provider served during that proof.

`requireCapability` still probes the live `path` and reads `/healthz`.
The selected value must match `expected`, `/healthz`'s `commit` must match `testedHead`, and `carryingCommits` and `readyCases` must both be nonempty.
Use the serving provider's commit for `testedHead`, not the separately selected frontend commit.
The evidence file alone does not make a capability ready.
`PL-01`, `PL-02`, `PL-06`, `PL-07` (including `plan/read-order`), `PL-08` and `PL-11` neither read the evidence file nor call `requireCapability`.
On the current frontend, each sends that frontend's own Plan read, `GET /api/v2/issues/<KEY>/tree?view=plan&frame=1` with `Dispatch-Trees: 1`, before it opens Plan.
On the current frontend, `PL-05` sends the same Plan read before opening Plan, but only after its existing `requireCapability` gate for row 1 passes.
`PL-07`'s `plan/read-order` variant sends this probe before installing its held request.
It sends no `Dispatch-Web-Build`: the page's client names its loaded entry chunk there, Dispatch only writes that value on the request's access-log line, and this read runs before any page loads.
Only an HTTP 400 answer whose JSON holds the top-level `code` `INVALID_QUERY` and the top-level string `error` `view takes conversation, graph, spec, verification, decisions; "plan" is none of them` exactly leaves the case pending on capability row 1.
Before it is pending, the case reads `/healthz` and attaches `capability-1-plan-view`.
The attachment holds `head` (`/healthz`'s `commit`), the read's method, path and headers, and the answer's status and body text.
A `/healthz` that fails, or answers with no 40-character lowercase hexadecimal `commit`, fails the case.
Any other answer runs the case's own Plan assertions, including a 200, another 400 and a body that is not JSON.
The pinned base sends no such read and keeps its own Plan path.
`plan/read-order` holds the selected frontend's real initial browser GET: the pinned base's exact `/api/v1/artifacts/<plan.artifact.id>/blocks` with no query, or the current frontend's exact `/api/v2/issues/<encoded-KEY>/tree` with only `view=plan` and `frame=1` in either order.
It does not hold another issue's or artifact's read, another view's read, or any continuation, history or node read.
Its before-response absence and after-release visibility assertions require `No estimate`; the pinned base draws `No size` instead, so the case fails there.

`PL-09` and `PL-10` do not call `requireCapability`.
Each creates `size-probe.md` on its fixture's issue (`plan` for `PL-09`, `ordinary` for `PL-10`), holding one plan task, then reads `GET /api/v1/artifacts/<id>/text?blocks=true` for its stored opening and returned block id.
The probe and `PL-09` use the same size-write builder: `POST /api/v1/artifacts/<id>/edits` with the browser session, replacing the task's rendered words with its complete typed block and retaining the original opening's attributes and task words.
The edit route matches rendered words, not a directive-opening substring.
Each attempt adds just its requested size to the original size-less opening, so neither an accepted probe nor an earlier attempt adds a duplicate size attribute to a later write.
An accepted probe changes only its separate document, never the case's original plan or target task.
`PL-09` uses `dashboardOrigin` for both its invalid and valid writes; it opens Plan only when supplied stored-form targets need row assertions, not to obtain an Origin header.
It retains all four real invalid writes (`2d`, `0m`, `-1m`, `10001m`), their refusal-status and size-message assertions, the exact unchanged-store comparison, and the accepted `45m` write with API attribute readback.
`PL-13`, `PL-15`, `PL-16` and `PL-17` use the same builder, with one original-text read per batch.
`PL-13` still sends its `1h` and `30m` operations in one POST, and `PL-15` still sends its six accepted-size operations in one POST; `PL-16` and `PL-17` retain their `45m` writes.
Their existing capability gates, reloads, readbacks, timing geometry and issue-identity assertions are unchanged; none gains a size-probe gate.

Only an HTTP 400 answer whose JSON holds the `code` `INVALID_OP` and the `error` `operation 0: invalid document operation field "with": markdown is not a Proof document: outside Proof schema: typed block "plan_task" does not declare attribute "size"` exactly can leave the size path pending on capability row 8.
Every answer is attached as `size-probe-answer` with its returned probe identities before provenance reads, so a failed head or schema read does not lose the answer's actual status, code, message or unchanged body text.
After those reads, `capability-8-size-probe` records the document's returned id, slug and `ref_key`, the returned block id and canonical identity, the write's method, path, headers and body, the answer, and whether it was the exact refusal.
For every answer, not only that refusal, this enriched attachment holds `head` (`/healthz`'s `commit`) and `schemaVersion`, the `version` answered by `GET /api/v1/schema/blocks`.
`/healthz`'s `schema_version` is the store migration and is not used as the block-schema version.
A failed `/healthz`, a missing or invalid `commit`, or a failed or malformed block-schema read fails the case instead of leaving it pending.
On the exact refusal, the served schema must also declare `plan_task` with an attributes object, no own `size` attribute, and a version below 16.
A declared `size` or schema version 16 or later contradicts that refusal and fails the case.
With valid provenance, every other answer, including a 200 or any other 400, returns to the case's own assertions.
`PL-10` reuses the probe's head and schema without fetching them again.
It retains its served-size-declaration and carrying-commit assertions, requires recorded ready-path cases and a `testedHead` equal to the actual serving commit, and asserts that the independent write answered 200 and its real block reads back `45m`.
Its `pl-10-real-size-path` attachment records that commit as `providerHead` alongside the tested head, block-schema version and probe identities.

`PL-09`'s stored-form clause reads `plan.storedSizes`: actual producer-returned plan tasks with exact stored values `1h30` and `2d`, each with its document id.
It runs before the size probe, so a supplied list is checked even where the size write is refused.
The public source supplies none, so the case attaches `pl-09-stored-forms` with `pending` `no stored-form producer at this provider`.
If its write clauses then pass without a producer, it throws `PendingCapability` with that exact message and structural `row` field 8; the message itself contains no row number.
A supplied empty, partial or malformed list fails rather than counting as a missing producer.
The list must contain one task for each exact value, with distinct nonempty canonical ids, actual document `ref_key`/block identities, this issue as owner, a plan-task block type and exact stored-value API readback.
Shared documents are read once, in target order.
Each exact Plan row must be drawn once, say No estimate and draw no planned bar.
Actual bars remain allowed because recorded steps do not depend on an estimate.

Without `PLAYWRIGHT_BASE_URL`, the source identifies the harness stack as `isolated`.
With `PLAYWRIGHT_BASE_URL`, it defaults to `production`, which refuses fault-injection scenarios.
Set `DISPATCH_E2E_STACK=isolated` only when that external URL names an isolated test stack and fault injection is permitted there.
This declaration does not change capability readiness.

`holdRequest` (`e2e/redesign/page.ts`) lets a request of another method go on at once, and holds each request of its method until `release`, then lets it go on or hands it to the scenario's `refuse`.
Its `dispose` releases the hold, waits until every request the route took has finished its action, including one that arrived during the wait, and only then removes that one route.
Playwright continues a request still in a route's hands when the page loses its last route (playwright-core 1.64.1, `Route.removeHandler`), so a callback that then continued, aborted or fulfilled the same request would fail with `Route is already handled!`.
A single failed action makes `dispose` reject with that error after the route is removed.
Several failed actions are reported together in an `AggregateError`, in request-arrival order.

The `decisions` fixture builds 19 of the 22 `DI-02` variants through supported product routes, then fails setup explicitly for the three it cannot write:

- `agent-reserved` needs the native visibility writer from capability rows 2 and 3.
- `no-author` needs legacy or unproven actor state that supported writers cannot create.
- `no-text-sum` needs legacy keep state that supported writers cannot create.

These are fixture-setup gaps, not product-assertion failures or passing browser proof.
The fixture uses neither SQL nor a substitute writer to create those states.

## Projects

`e2e/playwright.config.ts` declares the projects.
In a one-process run, `chromium` runs every spec except the two plain-HTTP specs, the multiprocess specs, the wall-clock specs (`aloneProjects` in `e2e/playwright.config.ts`), the view-switch timing spec (`viewAckTimingProjects`, the same file), the one `chromium-bus` takes (below), `visual.e2e.ts`, `ask-card-pictures.e2e.ts` and the stubbed layer's own (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
The three stub projects run that layer.
Within the specs it selects, `chromium` leaves out the `@phone-only` rows and the WebKit phone Delivery row (`webkitPhoneDeliveryRow` in `e2e/playwright.config.ts`).

`e2e/conversation-refresh-retention.e2e.ts` holds comment responses to check that older ask and handoff controls keep their original elements and local state when a refresh adds another page.
It also moves a thread above an already-read cursor and checks its original Reply field through the complete walk that omits it and the owed refetch.
The two rows in `e2e/conversation-page-boundary.e2e.ts` cover an arriving root during the first read and an open Reply displaced to the next page.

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
threads: at most 1.25 times the median with 250, from eleven loads of each.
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
In CI, Playwright goes on to a row's next step after a missed deadline, but the 6-minute bound of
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
`e2e/deep-documents.e2e.ts` and `e2e/inbox-dismissed-timing.e2e.ts` read their own clocks and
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
CI browser runs through `.github/actions/bazel-test` retain each target's complete output, whether it passes or fails.
In `.github/workflows/dispatch-browser.yaml`, calls that pass `ci-ok-changes` use this action for the Bazel browser targets.
Download the job's `bazel-bep-<job>-<unit>-<leg>` artifact.
Each complete log is at `testlogs/<package>/<target>/test.log`, for example `testlogs/packages/dispatch/e2e_multiprocess/test.log`.
With `--test_output=errors` in `.bazelrc`, a passing target's output is absent from the GitHub job log.
A failed target's complete log appears there.

For the full-lane `e2e_multiprocess` target, download `bazel-bep-dispatch-browser-multiprocess-1`.
The two cross-build targets run through the `bazel-test` action in `.github/workflows/ci-job-dispatch-two-builds.yaml`.
Their complete logs are in `bazel-bep-dispatch-two-builds-browser-1`.

The call in `.github/workflows/dispatch-browser-nightly.yaml` passes no `ci-ok-changes`.
Its by-name `bazel test --config=ci` steps upload no BEP artifact and retain no passing target's `test.log`.
Native browser commands outside Bazel print their output in the GitHub job log.
The `ask-card` job's `bun run e2e:ask-card:run` command has no early preload and remains outside complete collector coverage.

The Bazel browser targets with an early timing preload inherit five CI identity fields through `env_inherit` in `packages/dispatch/BUILD.bazel`.
The fields are `GITHUB_RUN_ID`, `GITHUB_RUN_ATTEMPT`, `GITHUB_JOB`, `RUNNER_NAME` and `GITHUB_SHA`.
They come from the real Bazel client environment.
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
The one spec of DISPATCH_E2E_SIGNIN=oidc (e2e/harness-signin.ts), whose servers sign people in
through the dev OIDC issuer alone: it runs only then, and every other multiprocess spec, which
signs in through dev sign-in, runs only without it.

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
29 of the tree's 32 `test.setTimeout`/`test.slow()` calls sit inside a single row: a file is
not out of the population, a row is, and the other rows of `keyed-writes`, `live-socket`,
`phone`, `refetch-budget`, `claim-refilling`, `composer-body-cap`, `machine-login` and
`threads-order` are governed by this budget whatever their one slow neighbour asks for. Only
`prefix-links`, `reference-cards` and `reference-titles` set a timeout for every row they hold.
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
agent-list-refilling.e2e.ts, whose rows ask for 150 s to 300 s themselves.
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
longest such wait this change read is `replayed()` (e2e/keyed-writes.ts), which answers the
18 s server hold of keyed-send.e2e.ts:411, well inside this.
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
Two-process mode's one project: the multiprocess specs, in Chromium, the sign-in spec alone under
DISPATCH_E2E_SIGNIN=oidc and every other one without it, the two-builds spec among them only
where the run names a B (`namesBuildB` in `e2e/playwright.config.ts`).
`retries: 0`, against the one retry the run takes on CI, and for a reason of its own: the
`-alone` projects (`aloneProjects` in `e2e/playwright.config.ts`) also set it, but their argument is about the wall clock and does not
reach here. This project's argument is that nothing publishes its flaky rows. The job that
runs it (.github/workflows/dispatch-browser.yaml's multiprocess job) writes no blob report,
and the merge job that reports the run's flake rate reads the shard and alone legs' blobs
alone, so a row that failed and passed on a retry here would appear in no rate and no list.
Its test-results upload is `if: failure()`, so a retried row would leave no trace either. With
no retry the job stays what it has always been: a failed row fails it, the upload runs, and
the trace of that one attempt is kept (`trace: 'retain-on-first-failure'` in `e2e/playwright.config.ts`). A blob leg
for this job would end the argument, and there is none.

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
Where a caret lands beside a collaborator's own caret: `collab-cursor`'s three rows.
Native replacement of selected task-paragraph words while the item holds a following block:
`markdown-writers-keep-lists`'s two task rows, one with a code block and one with a sublist,
each keeping the box and the block's content inside the item before save and after reload.
A closed select's `change` dispatched inside the key's own task, which the live header
pickers' keyboard-step rule rests on: all five rows of `keyboard-session-pickers`.
The keys a text box takes, and how the engine takes the focus out of one on Tab, which the
Agents composer's Issue list is driven by: the five rows of `keyboard-agents-picker` that
drive that list from the keyboard, and the row of `table-controls-interactions` that Tab
and Escape never leave a panel for the page behind it. It leaves a list's text box by Tab
on a page and by Shift+Tab in a dialog, and reads the focus on the list's trigger.
A press opens Hand on's shared listbox and a person can be picked: the Inbox move rows in
`asked-of` and `issue-page-m`. Where the shared list focuses its text box, which options
typing leaves, and which keys close the list or pick a person: the six independent list groups in
`table-controls-interactions` (the "Lists of options" section above).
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
alone puts it, that the Delivery page's Filter panel and the Inbox's Type list draw no count
before the read they count answers, that a Move with only closed issues marked keeps no
press live, that each chip Tab reaches in the Inbox's Filter panel stands wholly inside it,
and that taking off the Inbox's only narrowing at 390 leaves the focus on a control in sight.
The rows the round-26 tester pinned, each measured in this engine: the
rows that the shared list keeps the option it marks active inside its box when a typed word
narrows it and when Enter ticks a value, that the Delivery page's session-groups editor, the
project List's Claimed by and header filters and an Inbox card's Reaches draw no count before
the read they count answers, that a double click on a marked row's held control and the List
bar's partly cut landing leave the focus where it belongs, and that a Board move whose dry run
is out leaves the focus where the reader's click put it.
The rows the round-27 tester pinned, each measured in this engine: the
rows that with the agent list refused the project List's header filters draw each count the
list does not decide, that a Tab onto the moving card's link while a Board move's dry run is
out leaves the focus on the moved card, and that the selection bar's return shows its landing
whole by the least scroll: to a row the table has not drawn, to a row at the place cut by 70%,
and at 390 to a checkbox cut by the window's bottom edge.
The rows the round-28 tester pinned, each measured in this engine: the
rows that with the agent list refused the project List's header filters keep each count the
list does not decide while a later poll of the list is out, and that the selection bar's
return shows its landing whole by the least scroll: on the Inbox after Dismiss with the row
marked last cut by 30%, after Dismiss with it cut by 70% and after Snooze with it cut by 70%,
and at 390 on the List after Take out of epic with the rows marked last far below the view.
The rows the round-29 tester pinned, each measured in this engine: the
rows that with the agent list refilling from the start the project List still says the list is
refilling while a poll is out five minutes on; that a `j` while the selection bar's landing is
owed leaves the focus on a control of the Inbox list once the rows the bar took have gone; that
after the Inbox bar's Snooze lands with the pointer travelling the list's box scrolls by
nothing; that the project List's box keeps its frame after Take out of epic lands; and that with
Take out of epic's writes held and both marks unticked the List keeps the focus on the list.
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
Native editing over what follows a block's last line break, which this engine mishandles:
`code-line-replace`'s two rows.
Native replacement of selected task-paragraph words while the item holds a following block:
`markdown-writers-keep-lists`'s two task rows, one with a code block and one with a sublist,
each keeping the box and the block's content inside the item before save and after reload.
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
A focused control taken away, itself or with a parent, for which this engine fires no
`focusout`, as measured in the paragraph of `webkit`: the rows of `table-controls` and
`table-controls-interactions` that the `webkit` clause names
for it, from its page-own focus row to its row that offline, Take out of epic hands the focus
to the marked row's checkbox, and its scrolling-table row, whose focused row a scroll takes
away. Each of those rows carries `@firefox` as well as `@webkit`, and its own comment names
this clause.
`issue-page-h`'s 21-pin row exercises the same focused-control removal while the held-back
pin is drawn in that commit; see the module doc of `web/src/components/focus-place.ts`.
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
The following tester rows are in `table-controls` and `table-controls-interactions`.
The rows the round-25 tester pinned, each measured in this engine: the
rows that the issue header's Status list keeps the option its arrows mark active inside its
box, that a second Enter on the held Snooze selected asks leaves the focus where the pick
alone puts it, that the Delivery page's Filter panel and the Inbox's Type list draw no count
before the read they count answers, that a Move with only closed issues marked keeps no
press live, that each chip Tab reaches in the Inbox's Filter panel stands wholly inside it,
and that taking off the Inbox's only narrowing at 390 leaves the focus on a control in sight.
The rows the round-26 tester pinned, each measured in this engine: the
rows that the shared list keeps the option it marks active inside its box when a typed word
narrows it and when Enter ticks a value, that the Delivery page's session-groups editor, the
project List's Claimed by and header filters and an Inbox card's Reaches draw no count before
the read they count answers, and that a double click on a marked row's held control and the
List bar's partly cut landing leave the focus where it belongs.
The rows the round-27 tester pinned, each measured in this engine: the
rows that with the agent list refused the project List's header filters draw each count the
list does not decide, that a Tab onto the moving card's link while a Board move's dry run is
out leaves the focus on the moved card, and that the selection bar's return shows its landing
whole by the least scroll: to a row the table has not drawn, to a row at the place cut by 70%,
and at 390 to a checkbox cut by the window's bottom edge.
The rows the round-28 tester pinned, each measured in this engine: the
rows that with the agent list refused the project List's header filters keep each count the
list does not decide while a later poll of the list is out, and that the selection bar's
return shows its landing whole by the least scroll: on the Inbox after Dismiss with the row
marked last cut by 30%, after Dismiss with it cut by 70% and after Snooze with it cut by 70%,
and at 390 on the List after Take out of epic with the rows marked last far below the view.
The rows the round-29 tester pinned, each measured in this engine: the
rows that with the agent list refilling from the start the project List still says the list is
refilling while a poll is out five minutes on; that a `j` while the selection bar's landing is
owed leaves the focus on a control of the Inbox list once the rows the bar took have gone; that
after the Inbox bar's Snooze lands with the pointer travelling the list's box scrolls by
nothing; that the project List's box keeps its frame after Take out of epic lands; and that with
Take out of epic's writes held and both marks unticked the List keeps the focus on the list.
The Inbox's reading view (INFRA-5200): `table-controls-interactions` covers Clear selection at
390 with one row marked and another row's reading view open. Focus lands on the view's scroller.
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
`trace: "off"`, where the run's own setting is `retain-on-first-failure`: a trace records DOM
snapshots on the page's main thread around each action and `expect`, so it would add work
inside the interaction a case times.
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
Its origin is its own, a static file server over `web/dist` rather than a Dispatch server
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
of them carries `@phone`, so `stub-phone` runs none of them either. A layout row loads the
whole app fresh for each reading, and `layoutRowTimeoutMs` (e2e/layout-check.ts) gives a row
6 s for each reading it takes, and never less than 60 s.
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
(e2e/seed.ts), and a worker never runs two rows at once, so rows of one file may run in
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
none of its own: the three `-alone` projects, `chromium-view-ack-timing`, `chromium-bus`, the
two `visual` ones, the three stubbed ones and the multiprocess one each set `retries: 0`, each
for a reason its own paragraph gives.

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
once in one action keeps the last run's report.

`trace`:
One value for both runs. `retain-on-first-failure` records the first attempt and keeps it
when that attempt failed (`mode === "retain-on-first-failure" && this._testInfo.retry
=== 0`, node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/worker/
workerProcessEntry.js:554), so a flaky row carries the trace of the attempt that failed,
which is the one that explains it. `on-first-retry` records on the retry alone (:550,
`retry === 1`), and a row is flaky exactly when its retry passed, so that mode would keep
a trace of a green run and leave the failure none. Locally, with `retries: 0`, the first
attempt is the only attempt, so this is the `retain-on-failure` the suite had before.
Recording every first attempt leaves each worker's trace files in its artifacts directory
(`<outputDir>/.playwright-artifacts-<n>/traces`) until the worker exits: about 5,500 files
after a hundred rows. Playwright 1.64.1's runner removed them before it let the worker's
stop end, and timed that wait by heartbeats of a worker that had already exited, so a slow
disk printed "worker-<n> process did not exit within 300000ms after stop" for a worker that
had exited. patches/playwright@1.64.1.patch removes them in the background instead, and
e2e/__tests__/playwright-worker-exit.test.ts holds that.

`globalSetup`:
Starts this run's stacks and checks each of them before any row (e2e/global-setup.ts), and
stops them afterwards (e2e/global-teardown.ts). Both hooks are declared for every run,
including the two that start nothing - the stubbed layer alone, and a run against servers a
person started - because that decision is the hook's own, which is where a reader now finds
it. A deployed run starts a stack of the fakes alone, and the hook says why.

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
