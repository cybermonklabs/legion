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

`DATABASE_URL` is a one-stack run's input unless it names a Postgres of its own
(stacks, below), and must name an isolated
loopback database: `e2e/seed.ts` empties it before every row and never selects a shared
default, and the dev sign-in flag refuses a non-loopback host. psql runs without
`PGHOSTADDR` (`e2e/psql.ts`), which would otherwise send it somewhere the server
never checked. The harness ports `DISPATCH_E2E_PORT`, `FAKE_ENVOY_PORT`,
`FAKE_GITHUB_PORT`, `PLAIN_HTTP_PORT` and `FAKE_BROKER_PORT` are its other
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
switch). It also starts
`e2e/plain-http-proxy.ts` for the plain-HTTP project.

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

Playwright's own `--workers <n>` runs the suite in parallel, and the config's
default is 1. `e2e/global-setup.ts` starts one stack
per worker before the first row. A stack is a whole harness of its own — a
Dispatch server, the three fakes, the plain-HTTP proxy, a file-store bucket and
ports the OS chose — and a Postgres of its own, because `e2e/seed.ts` empties
its stack's database before every row. A worker finds its stack by
`TEST_PARALLEL_INDEX`, which Playwright gives it and a restarted worker keeps;
`e2e/harness-ports.ts` resolves it against the `DISPATCH_E2E_STACKS` manifest
the hook wrote, for the ports and for psql's database alike.

A stack's Postgres comes from one of two variables, and a run of more than one
stack that sets neither is refused. On a machine with Docker and no Postgres
binaries, `DISPATCH_E2E_PG_IMAGE` is a `docker run` of the image digest you
name; CI's visual, multiprocess and embedder jobs and the two-build job's
browser half use it too, since they run on the runner. On a machine with a
Postgres installation and no Docker, such as an issue pod or CI's shard and
alone jobs, which run in a container carrying PostgreSQL 18 with `vector`,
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

Two-process mode runs two Dispatch servers against the one database, behind a round-robin proxy,
the way a rolling release serves a browser from two builds at once:

```bash
cd packages/dispatch
DATABASE_URL='postgres://127.0.0.1:55432/dispatch_<issue>?user=postgres&password=dispatch&sslmode=disable' \
  bun run e2e:multiprocess
```

CI's multiprocess job runs it on the harness's own Postgres instead, with the disk stall the
read-mark row needs, which a run by hand can do the same way:

```bash
cd packages/dispatch
DISPATCH_E2E_PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11 \
  DISPATCH_E2E_PG_STALL_DIR="$(mktemp -d)" bun run e2e:multiprocess
```

It builds the dashboard twice (`web/dist`, and `web/dist-b` under another build id), then runs
Playwright with `DISPATCH_E2E_PROCESSES=2`.
Each half is a script you can call on its own: `bun run build:web-b` writes the second bundle,
and `bun run e2e:multiprocess:run` runs Playwright over bundles that are already built, which
is what CI's `dispatch-two-builds` job does after one `bun run build:web`, since its B is a
previous build that brings its own web dist.
The run is: Dispatch A on
`DISPATCH_E2E_PORT_A` serving `web/dist`, Dispatch B on `DISPATCH_E2E_PORT_B` serving
`DISPATCH_E2E_WEB_DIST_B` (here `web/dist-b`; default A's), and `e2e/round-robin-proxy.ts` on
`DISPATCH_E2E_PORT`, which alternates requests and websockets between them. As every harness
port, each is used as given when set and chosen by the OS when unset; the proxy starts before
the servers, since both serve its origin, so A's and B's ports are held first (a
`held-port.py keep` each) and each server serves on its keeper's port. Both servers sign
cookies with one key the run generates, so a person stays signed in whichever answers.
`DISPATCH_E2E_SERVER_BIN` runs a prebuilt `envoy-dispatch` instead of the one `run-server.sh`
builds from this checkout, and `DISPATCH_E2E_BINARY_B` gives Dispatch B one of its own (the
harness hands it on as B's `DISPATCH_E2E_SERVER_BIN`), so a run can put two builds of the server
against the one database as `DISPATCH_E2E_WEB_DIST_B` puts two builds of the dashboard there;
`scripts/e2e/dispatch-two-builds.sh` and the cross-build spec below are the proofs that use
them. It runs
the `*.multiprocess.e2e.ts` specs but the sign-in spec below, in Chromium, which the default run
leaves out; arguments after `--` reach Playwright
(`bun run e2e:multiprocess -- <name>.multiprocess.e2e.ts`). A spec
pins a request to one process with the `X-Dispatch-E2E-Process: a|b` header or a whole browser
context with the `dispatch-e2e-process` cookie, or splits a context with the `dispatch-e2e-page`
and `dispatch-e2e-api` cookies (its page from one process, its API, sockets and `/auth` from the
other), and reads which process served what from the proxy's `/_proxy/requests` and
`/_proxy/sockets`; `e2e/harness-processes.ts` and `e2e/round-robin-proxy.ts` hold the whole
contract. Any
`DISPATCH_E2E_PROCESSES` other than `1`, `2` or unset is refused.

To run one build's page against another build's server, give B a previous release, as CI's
`dispatch-two-builds` job does with the directory `packages/envoy/scripts/build-dispatch-build.sh`
writes:

```bash
DISPATCH_E2E_BINARY_B=<dir>/envoy-dispatch DISPATCH_E2E_WEB_DIST_B=<dir>/web \
  bun run e2e:multiprocess -- cross-build.multiprocess
```

B then runs that envoy-dispatch and serves that web dist (both paths absolute or from
`packages/envoy`). That build must be `legion-envoy-v30.11.0` or later, which
`build-dispatch-build.sh` refuses to go below: it writes the default assignee every project needs
since migration `20261111210103`, it serves on the port the harness holds for it, as
A does, and signs cookies with the run's shared key, so no run names a port for B and the run's
global setup checks it like any other B. `e2e/cross-build.multiprocess.e2e.ts` splits each browser
context, its page from one build and its API, sockets and `/auth` from the other.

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

`e2e/tools/forced-bounded-diagnostic.sh` forces the two timeout diagnostics that INFRA-3904's checks record.
Run it from the repository root: `bash packages/dispatch/e2e/tools/forced-bounded-diagnostic.sh`.
At the head, it runs the checked-in tests of the two diagnostics, in `e2e/__tests__/bounded-subprocess.test.ts` and `e2e/__tests__/outside-agent-public.test.ts`, with `bun run test:harness`.
At the merge base, set `BASE_DIR` to the directory you run it from, and set `FORCED_HEAD_DIR` to the root of a checkout of the head.
The script then copies the head's two test files into the base before it runs them, so that each test reaches the old bounded-subprocess implementation.
It exits 0 when both tests pass with their forced timeout fired, 1 when both fail with it fired, and 2 otherwise.

## Projects

The suite has sixteen projects. `chromium` runs every spec except the two plain-HTTP specs, the
three the `-alone` projects below take (`aloneProjects` in `e2e/playwright.config.ts`), the one
`chromium-bus` takes (below) and the stubbed layer's own (packages/dispatch/e2e/stub/README.md, "The stubbed layer"), which the
last two projects of the list run.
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
13 viewport, touch, and user-agent emulation. A deployed run (`bun run e2e:deployed`) uses the
same projects but the two stubbed ones, the three `-alone` ones and `chromium-bus`, so its
`iphone` project also runs only the `@phone` tests, and it holds no wall-clock row: that command
names no project, and the three wall-clock projects are out of the default selection. A deployed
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
row of `e2e/live-socket.e2e.ts` that checks a tab holds one live socket for every live view, and
`e2e/ask-header-at-width.e2e.ts`'s row on the empty reason box and answer box, selected by title,
in WebKit with the iPhone 13 profile, since iOS Safari is the engine a phone opens those pages in.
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
thread under 150 ms, the first load inside both of those bounds of up to twenty taken), and
`firefox-alone` and `webkit-alone` run `e2e/heavy-bodies.e2e.ts` in the other two engines.
Each sets `default: false`, so a run that names no project holds none of their 51 rows, and each
caps its own workers at one.
What holds a reading to a quiet machine is the run being one worker wide, and the three files
reach that in two ways: `e2e/main-thread-hold.ts` fails a measuring row of
`e2e/heavy-bodies.e2e.ts` or `e2e/nested-directive.e2e.ts` in a run of more than one worker,
since four workers on one machine make a second of wall clock unmeasurable, and the rows of
`e2e/agent-workspace-timing.e2e.ts`, which read a clock of their own, take that one worker from
the command that runs them.
`bun run e2e:clock` is the command that runs all three projects, and it names `--workers=1`
beside them; one file in one engine is
`bun run e2e -- --project=chromium-alone e2e/heavy-bodies.e2e.ts --workers=1`, which names that
worker count itself rather than taking the configuration's default, and which writes the project
as `--project=<name>`, since the option is variadic and would read the file after a space as a
second project name.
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
`bun run e2e:install` installs all three browsers.
