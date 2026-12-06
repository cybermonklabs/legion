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

An upload replaces whatever document the owner already holds under the name being uploaded, so it names the token of the version it replaces.
It reads that document's token when the person chooses the file to upload (`GET /api/v1/issues/{key}/artifacts/{slug}/text`, which resolves a slug or a filename) and sends it as the upload's `precondition`, so a write landing between that choice and the upload is refused `409 PRECONDITION_FAILED` instead of writing over the text it left.
That is the whole window the dashboard guards: a change made before the file was chosen is replaced without a refusal, since the upload names the token the document held at the choice.
Every attempt of one press sends that one token, because the idempotency key covers the whole request body.
A first upload of a name replaces no version and names no token, and neither does a document whose tree is outside the Proof schema: it renders no markdown and so has no token, and an upload is how it is repaired.
Any other failure of that read ends the upload and says so, rather than uploading with no token: the page does not know what it would be replacing.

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
bun run census:data --group wire --baseline
bun run census:data --group reads --against origin/main
```

- **Groups (`--group wire|reads`, required):** `wire` counts 12 breach kinds (`assertion-of-any-or-unknown`, `hand-written-wire-type`, `api-path-literal`, `e2e-api-route-literal`, `fetch-to-dispatch`, `client-route-method`, `api-types-export`, `tab-storage-shape-import`, `zod-import`, `ajv-import`, `api-types-file`, `hand-written-shapes-file`) plus the `fetch-url-not-read` inventory.
  `reads` counts 6 breach kinds (`query-key-literal`, `api-singleton-import`, `event-refresh-rule`, `api-imports-feature`, `event-head-read`, `shared-worker`) plus the `timer-read` inventory (not a breach).
- **Flags:**
  - `--baseline`: compares each count against `web/src/api/data-census-baseline.json` and exits 1 if any count exceeds its baseline.
  - `--against <ref>`: archives `<ref>` into a temporary directory under `$TMPDIR`, runs `bun install --frozen-lockfile`, runs this head's census code on `<ref>`, prints `at <ref> <kind> <count>` for each kind, and exits 1 if any value in the head's baseline file exceeds the same kind's value in `<ref>`'s baseline file, or `<ref>`'s census count for a kind that `<ref>`'s baseline file lacks (every kind, where `<ref>` holds no baseline file).
    The temporary directory is removed when the run ends, on SIGINT or SIGTERM too.
    Its git subprocesses ignore every inherited `GIT_*` variable, so they resolve and archive `<ref>` in this package's repository.
  - `--json`: prints the report as JSON.
- **Exit codes:** `0` when clean (or within baseline/ref bounds under `--baseline`/`--against`); `1` when any breach kind is above `0` (or exceeds baseline / rises against `<ref>`); `2` when the arguments are invalid, which prints `error: …` and the usage.
  It exits `2` with `UNKNOWN` and its reasons when the census could not complete: 0 files were read, an OpenAPI document is missing or does not parse, an import failed to resolve, or running the census failed (a baseline file that cannot be read, a `<ref>` git cannot resolve, a failed `bun install`).
- **Baseline and unit row:** `web/src/api/data-census-baseline.json` holds every kind's committed count, which only goes down; a pull request that lowers a count lowers its value in the same pull request.
  `web/src/__tests__/data-census.test.ts` runs in `bun run test:web` (one program and checker shared across both groups) and fails whenever any count is either above or below its committed baseline, naming the kind, count, baseline, and hits.

## Measuring a tab's work

`bun run measure:tab-work` measures what five tabs of one reader cost the real server, for each event type of `DISPATCH_EVENT_TYPES`, and prints one `tab-work` line for each page.
The tabs are A's issue page, the Inbox with its reading pane on one of A's asks, the board of project P, the agents page with one agent's view, and A's spec opened to read.
Each window holds one event of its class, made by the product write that makes it or by the test hook that publishes an event of a given type, and a closing event on project M, which no tab shows.
A window opens only once the measure's own subscription has received every event at or below the `event_head` that `GET /auth/whoami` answers just before it, and the tabs have flushed the work of each such event that reached that subscription after the clock last flushed, so that no earlier write's late event counts as the window's.
A window that waits for this past 600 s is UNKNOWN, naming the first event the subscription did not receive or that the head could not be read.
Every event above the head read just before the open was committed after that read, so it is in the window wherever the subscription received it, and a second event among them makes the window UNKNOWN.
The reads an event changed are judged by the server's answers before and after the window, as the tab's viewer.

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

The runner (`e2e/tools/tab-work.ts`) builds the contracts and the web app, starts its one stack on a clone of the shape's template through `DISPATCH_E2E_SHAPE`, and runs `e2e/tab-work.e2e.ts` in Chromium.
It migrates no database and runs no seed of its own: the harness makes the shape's template with `dispatch-seed` and clones it into the stack's database (`e2e/README.md`, "The data shapes").
A shape runs with the binaries provider, `DISPATCH_E2E_PG_BIN`, or, for the runner's one stack, on the server of a `DATABASE_URL` you give it.
Under a shape the image provider, `DISPATCH_E2E_PG_IMAGE`, is refused with a message that names `DISPATCH_E2E_PG_BIN`.
`bun run shapes:counts -- --shape <name> [--out <file>]` prints the resolved counts of a shape of `e2e/shapes.ts` as JSON, or writes them to `<file>`, the file `dispatch-seed --counts` reads.
The runner exits 0 when every checked bound holds, 1 when one breaks, naming each breach, and 2 when a checked page, class or group counted nothing (UNKNOWN), and on a usage error, which includes a `DISPATCH_E2E_PROCESSES` other than `1` and a set `PLAYWRIGHT_BASE_URL`; an UNKNOWN whose one cause is a renderer crash of its own page that the run names as a breach exits 1, not 2.
Uncounted list answers are UNKNOWN even beside counted answers for the same read, with a crash as their cause only when that crash prevented counting.
A tab whose renderer crashes, which the run sees by Playwright's `page.on("crash")` alone, is a breach that names the page, the class or step and Chromium's own words: the run reads that tab no more, measures every other tab through every step and class, and prints each class and group the crashed tab could not then measure as UNKNOWN with that crash as its cause.
A tab that, with no crash, receives no frame of a window's marker or no heartbeat in the time the run waits for one went silent: the run reads that tab no more but leaves it open.
A tab whose renderer stops answering, with no crash, holds every call of the run's that waits on it, and each call of the page clock waits on every tab, so each such call after the load is bounded by the load's 600 s: where the bound passes, each tab that does not answer a probe of its own in 120 s stopped answering, and the run names it, where it stopped and the call, closes it and goes on, or fails naming the call where every tab answered.
A tab that went silent or stopped answering breaks no bound: the run measures every other tab through every step and class, and prints each class and group that tab could not then measure as UNKNOWN naming where it was lost, with no crash as its cause, so the run exits 2.
The `empty` shape holds no issue, so its run is UNKNOWN and exits 2.
The sign-in step runs its signed-out clock's 5 minutes in steps of 5 s and stops early once every settled signed-out tab has sent more than 1,000 `/auth/whoami` requests (the cap) or after 180 s of real time, and then reads each tab's count as a breach of at least that count that names where the clock stopped and why, or as UNKNOWN where the tab sent none.
Its sign-out act accepts the one `window.confirm` the page asks while the act runs, which the page asks when another tab does not answer in 300 ms of real time what the sign-out would discard there (`OTHER_TABS_ANSWER_MS`); the `sign-in` group lists each confirm it accepted apart, as no breach, and the act dismisses any other dialog, so the step fails on it.
The run directory holds `tab-work.jsonl` (one line per page), `verdict.json` (every breach and UNKNOWN, which the runner's exit reads) and `raw/` (each tab's requests and frames, and the measure's own subscription).
The subjects file is the stack's (`DISPATCH_E2E_SHAPE_SUBJECTS`), which the template step writes into the harness's own run directory, removed when the stack stops.
A run in a directory an earlier run wrote removes its `tab-work.jsonl`, `verdict.json` and `raw/` first.
A SIGTERM or a SIGINT, and a SIGHUP the runner was not started ignoring (`scripts/signal-ignores.ts`), stops the stack, its Postgres and the Playwright run before the runner ends.
`e2e/tab-work/line.ts` says what each field of a line holds.

Each `verdict.json` (version 2) holds a `run` object naming the checkout's `commit`, whether it was `dirty` (`"unknown"` where `git` is absent), and `web` (`"head build"` or the `--web` path).
The git subprocesses that read `commit` and `dirty` ignore every inherited `GIT_*` variable, so they read this package's checkout.
`bun run measure:tab-work:compare -- <run>/verdict.json [--against <other>/verdict.json]` prints a run's header, per-page totals, per-group counts, UNKNOWNs and grouped breaches, or its breach-by-breach difference against another run (normalizing UUIDs and `after=<digits>` in reads for the comparison while printing each breach's real read).

A seed or a measure of `production` or `production-10x` goes as a Job of the cluster's builds namespace with 4 CPUs and 16 GiB of memory, never in an issue pod, with the same command and counts: such a run beside other work in a pod's shared memory can end every process of the pod.
A run in an issue pod is for `ci` and `empty` alone.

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
starts or reuses the `dispatch-pg` container, and creates database `dispatch_local` in it once.
That script runs the container from its pinned image, pgvector on PostgreSQL 18, the version
Dispatch's tests and dev databases run; Dispatch's migrations need its `vector` extension. They
also need `btree_gin`, a contrib extension that PostgreSQL includes, and a migration creates each
of the two extensions. The script refuses a `dispatch-pg` on any other image or major and prints the
commands that dump its databases and restore them into a new container on the pinned image,
quoted so they paste as they read. The harness ports (`DISPATCH_E2E_PORT`, `FAKE_ENVOY_PORT`,
`PLAIN_HTTP_PORT`, `FAKE_GITHUB_PORT`, `FAKE_BROKER_PORT`) are unset unless you need a fixed one:
unset, the OS chooses each, so two instances never collide; set, the port is used as given, and
an occupied one fails with `address already in use`. psql runs without `PGHOSTADDR`
(`e2e/psql.ts`), and a Ctrl-C ends a psql in flight too.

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
does for anything but a code block, one picture wider than the box, a data table or a board's
lanes, something cut off at a side with no ellipsis (a code block's text, a picture and a fixed
layer's own text among them), a closed `data-layout-group` showing more entries than its cap, a
group that declares a cap other than a whole number from 1 to 10 or marks more than one "+N"
control, and a group the route must mark (`requiredGroups`) of which no shown entry is marked.
Each direct child of a `data-layout-group` element is one entry, except the one "+N" control,
which is marked `data-layout-more`; so each child must be one chip, since a child that draws
several chips still counts as one and its group can show more chips than its cap and pass. The
rows are
`e2e/layout-rule.stub.e2e.ts`, in the stubbed layer on every pull request: their HTTP answers are
recorded as every stubbed row's are, and the document and live sockets beside the HAR
(`e2e/layout-sockets.ts`); `bun run e2e:stub:record -- layout-rule.stub` records them again after
a change to the stress layer. The rows draw the app's font stacks in faces committed under
`e2e/fonts/` (each directory holds its licence), the faces CI resolves for them: the root's
`Inter` in DejaVu Sans, Tailwind's `--font-mono` and `--font-sans` (opened with them for the rows)
in Liberation Mono and Liberation Sans, and the editor's `SF Mono` and the diagrams'
`JetBrains Mono` in DejaVu Sans Mono. A reading fails if any of them does not load. The rows run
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
