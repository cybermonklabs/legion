# Dispatch

The Go server in `packages/envoy/cmd/dispatch` serves the production build from `web/dist`.

## Development

Run commands from this package:

```bash
bun run ui
bun run ui:shot /
bun run dev
bun run build:web
bun run typecheck
bun run lint
bun run test
bun run test:web web/src/path/to/file.test.tsx
```

`bun run ui` draws the dashboard from the working tree in the Vite development server against a
fake Dispatch API, with no Go server, database, build or commit. It prints the page to open;
an edit to `web/src` redraws the open page in about a second. The fake answers from a scenario in
`e2e/fake/scenarios/` (`--scenario <name>`; `shell` by default) with the same endpoints the
stubbed browser rows use. It answers a request it does not model with 501 and lists it, with any
answer the API contract does not hold, at the `/__fake/report` address it prints.

To see how the page looks while an answer is slow, or after it is refused, post a rule as JSON to
the fake's `/__fake/answer` address, which the command also prints:

```bash
curl -X POST -H 'content-type: application/json' <fake>/__fake/answer \
  -d '{"method": "POST", "path": "/api/v1/issues/{key}/comments", "delay_ms": 3000}'
```

That rule makes each reply wait 3 s, and `"refuse": {"status": 409, "code": "CONFLICT", "error":
"..."}` refuses it in the form Dispatch uses for that route. A rule for the same method and path
replaces the older one. `GET` lists the rules and `DELETE` removes them all; a `POST` in any other
content type gets 415, so a page on another origin cannot set a rule. The Host and Origin checks
run first, then Dispatch's checks of a write: 409 `LOGIN_CHANGED` when `Dispatch-Login` names
someone else, and 413 `REQUEST_TOO_LARGE` for a JSON body over 1 MiB. So a rule cannot let through
a write that Dispatch would refuse. A refusal is checked against the API contract like any other
answer. A write that names an `Idempotency-Key` on a route where Dispatch reads one is held under
it as Dispatch holds it: a repeat while the first waits gets 409 `KEY_IN_FLIGHT`, a repeat after it
replays the first answer, and the same key on a changed request (its body, query or media type)
gets 422 `KEY_REUSED`.

A scenario lists its endpoints in order, and the first one whose method and path take a request
answers it, even where that endpoint then refuses the request's query. To answer with a
scenario's own endpoint in place of one from a shared group, list
`...replacing(shellEndpoints, ownInbox)` where the scenario would list `...shellEndpoints`
(`e2e/fake/hidden.ts`): the scenario's own endpoints come first, and a shared one that answers
paths they do not take still answers those. The report's `hidden` list names each endpoint that
never answers because one listed before it takes every request it would, with the position and
the group or scenario of each and how to fix it; the fake also prints each one when it starts.
`offContract` also names a successful or 304 answer without a header the page needs and the
contract does not declare: `Dispatch-As-Of` on `GET /api/v2/me/inbox`, or a strong `ETag` on
`GET /api/v2/comments/{id}/body`.

`bun run ui:shot <route>` checks one page of a running `bun run ui` at desktop size (1440x900) and
at phone size (Playwright's iPhone 13), and saves a PNG of each. For example,
`bun run ui:shot / --expect Inbox --dark` opens the Inbox in dark mode and prints, for each size,
the PNG path, the time the page took to settle, and the checks it ran.
The command exits 1 if a size has a stuck loading indicator, an unresponsive renderer, a closed or
missing live socket in the main page, a different origin, a blank image, or missing `--expect` text.
It also fails if the page goes back to loading or loses expected text during capture.
Text in fixture data can resemble a loading message. If an unmarked loading message matches fixture
text exactly, the command may treat it as content. Mark app loading messages with `LoadingLine`.

Each size must supply at least one fresh response checked against the API contract.
Server errors in the captured main document fail on any same-origin path, including paths outside
the API contract.
An unreadable API response fails that size and names its request, including the query string.
The fake's shared report can fail the run for a problem the command could not attribute to a
captured response.

The command finds the launch by `--port` or uses the only launch it finds.
The first run starts a browser, which stays until `bun run ui` stops or no run comes for 30 minutes.
`--only desktop|phone` checks one size and `--out DIR` names the directory for the PNGs.

`bun run dev` runs the same Vite server against the Dispatch that `DISPATCH_API` names, such as
the one `bun run dispatch:local` prints; unset, it is `http://127.0.0.1:8766`. The proxy
(`web/dev-proxy.ts`) keeps the page on the Vite origin: dev sign-in returns there, and the live
socket connects through it.

To compare a slow write with the real service, sign in on that page and post
`{"method": "POST", "path": "/api/v1/issues/<key>/comments", "delay_ms": 3000}` to
`/api/v1/writes/_test/slow` from it. The local Dispatch is a test build, so it holds each keyed
write on that path for the delay after it claims the key, as a rule of the fake does.
`"delay_ms": 0` removes the hold.
To compare a refusal, put an ask block in a reply.
Both the fake and the real service return 400 `DECISION_BLOCK_IN_BODY`.

`bun run build:web` produces `web/dist` for the Dispatch server. `bun run test:web <file>` runs one
unit test file; a bare `bun test <file>` loads no DOM, since the DOM comes from the preloads
`test:web` names (`web/src/__tests__/register-dom.ts`). That file also turns off React's
development log of each render. The log reads every property of a query result that one
component passes to another, so React Query would draw the component again for a change that
the built page does not draw.

`bun run lint` runs Biome over `web/src`, `e2e`, `scripts` and the proof editor, where a warning
fails too, then ESLint over `web/src` with React's hook rules and
`@typescript-eslint/switch-exhaustiveness-check`. ESLint reads no `eslint-disable` comment. Each old
breach is an entry of `eslint-suppressions.json`. After you fix one, rename a file or delete one,
run `bun run lint:eslint --write <file, folder or 'pattern'>…`, which writes the entries of those
files again; give a renamed file's old and new name. With no file it writes the whole list, in some
minutes. It refuses a list with more breaches of a rule than before. Where the list conflicts with
`main`, take `main`'s and write the files again that you changed.

`bun run check:limits` compares the files of `web/src` that your change touches with the same files
at the merge base with `origin/main`. It fails where they hold more files over 400 lines (1,000 for a
test), or more functions over a cognitive complexity of 15, than before. What is over a limit today
may stay so, and may be cut into parts that are still over it. The limits are in
`biome.limits.jsonc`.

From the repository root, `bazel test //packages/dispatch:bun_test` runs the web unit suite.
Bazel groups most tests by directory and gives each group only its imported files and the
paths it reads from `web/test-reads.bzl`. For example, run
`//packages/dispatch:bun_test_web_main_features_refs` for `web/src/features/refs`.
The Inbox and its send-order tests have separate targets (`bun_test_web_inbox` and
`bun_test_web_inbox_send`). Run the sign-out case separately with
`//packages/dispatch:bun_test_web_sign_out`.

The browser suite's guides are `e2e/README.md` (the end-to-end suite, its projects and its Playwright configuration), `e2e/acceptance/README.md` (the acceptance drivers), `e2e/stub/README.md` (the stubbed layer), `e2e/preview/README.md` (a preview with copied production issues, on the tailnet).
For the current coverage launcher, required build-farm inputs and historical replay prerequisites, see [Browser coverage](e2e/tools/browser-cover/README.md).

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
- the command that runs a spec against it, with the ports it serves on.

Open exactly the printed `127.0.0.1` origin: `localhost` is another `Host`, and the server refuses
it (`421 HOST_MISMATCH`). Ctrl-C stops every process it started, and so does a failure at any
step; the database's container stays.

A spec runs against the instance with the printed command, which sets
`DISPATCH_E2E_REUSE_SERVERS=1`, the five ports, the same `DATABASE_URL` and, where you gave that
URL, `PGPORT`; each spec empties the
database and the
fake Envoy, so restart the command to reseed it. `bun run build:web` while it runs refreshes the
SPA, which the server reads from `web/dist` on each request. `docker rm -f -v dispatch-pg` removes
the container, its anonymous data volume and every database in it.

## Acceptance run against an image built from this tree

The `dispatch.acceptance.compose.yml` Compose file builds the `dispatchd-test` stage of
`packages/envoy/docker/Dockerfile` from this tree and runs it for Playwright with its own Postgres
volume and database.
`FAKE_ENVOY_PORT` and
`ENVOY_IMAGE_TAG` are its only required inputs: the acceptance service derives its `ENVOY_URL`
from `FAKE_ENVOY_PORT`, so it is the one harness port this recipe sets, and `e2e:deployed` starts
the fake listener on it.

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

Each route's review is a `*.review.ts` file in the directory of the module that the route loads
(`ROUTES` in `web/src/route-data.ts`).
Two layers read the reviews: the axe scan of `e2e/accessibility.e2e.ts` and the visual review
of `e2e/visual.e2e.ts`, whose baselines are committed as
`e2e/__screenshots__/<project>/<route>-<scheme>.png`.
An axe finding is fixed in `web/src`.
`bun run contributions` renders `e2e/review.generated.ts` from the review files, which
`e2e/review-routes.ts` reads; install, `typecheck`, the Vite build and the unit tests run it first.
Use `e2e/visual-run.sh --update-snapshots` to capture baselines in the pinned
container. The Bazel target `//packages/dispatch:e2e_visual` keeps failed
comparisons and any newly captured baselines under its test outputs.

`bun run e2e:layout` checks that issue tabs remain reachable and open their panels at narrow and
wide widths, and that resizing an open Inbox approval raises no browser error. The machine
sign-in spec checks its real page for columns that exceed the available room.

## Phone check

Browser emulation covers responsive layout. A phone acceptance check runs against
a tailnet-reachable Dispatch server: configure `DISPATCH_LISTEN_HOST` with the
host's Tailscale IPv4 address (`tailscale ip -4`), use that tailnet address and
`DISPATCH_PORT`, open the Inbox from the phone, and answer an open ask. Set
`DISPATCH_INSECURE_COOKIE=1` only for HTTP; HTTPS keeps the normal secure cookie
setting.
