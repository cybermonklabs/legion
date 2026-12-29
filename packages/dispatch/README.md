# Dispatch

The Go server in `packages/envoy/cmd/dispatch` serves the production build from `web/dist`.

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

`e2e/review-routes.ts` is the list of routes two layers read: the axe scan of
`e2e/accessibility.e2e.ts` and the visual review
of `e2e/visual.e2e.ts`, whose baselines are committed as
`e2e/__screenshots__/<project>/<route>-<scheme>.png`. An axe finding is fixed in `web/src`.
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
<<<<<<< 7e88b86073e3345cd42889689480e4c545a67dc1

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
if the file changes across those reads. Go `slog` text lines and JSON objects on separate lines
stream during each scan: a JSON object is a Cloud Logging entry, or a line Dispatch wrote on its
own stderr, such as its access line (one JSON object whose message is its `message`). A Cloud
Logging JSON array loads in full for each scan for compatibility.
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

`bazel test --config=ci //packages/dispatch:expert_path_access_test` checks the request projection from structured JSON and legacy text, with and without a Cloud Logging envelope.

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
If all four settings are empty, Dispatch disables RUM without a warning.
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
Below 1024 px, the reading view replaces the list, so its owner line supplies the target.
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
   `request_route`. Its own read is the ask, the comment thread, the issue-message conversation
   or the session's messages the open reads. That read can be one that was already out before the
   press, or the refetch of a list the cache held without the thread's root. Only a read the
   result still needs can be pending: a refetch made after the result had its data is not that
   read, even while it is still out at the bound. A document read the result also waits on is
   never named.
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
An issue comment sent from a document's margin is measured to its saved row in that margin.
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
Current reports use `Timing report format: 7.` and include `Server GET /api/v1/comments/{id}`
and `Server GET /api/v1/issues/{key}/messages/{id}` for Inbox opens.
The checker still accepts formats 3–5 without either row and format 6 without the issue-message row.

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

### Page weight

CI runs `//packages/dispatch:route_budget_test` against `//packages/dispatch:route_budget_web_dist`, which uses the production build inputs and adds only `--manifest`. The manifest is not shipped in the Envoy image.
The test checks which chunks each route loads and reports the raw JavaScript bytes for each route, the entry and other chunks, plus the gzip-9 entry size. It compares raw bytes with `web/route-budgets.json`.
To run the budget command from this directory on a build without test hooks:

```sh
env -u DISPATCH_TEST_HOOKS bun run build:web -- --manifest
bun run check:bundle-budget
```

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

Run the same record validator that the reader uses:

```bash
bun packages/dispatch/scripts/expert-path/expert-path-timing.ts --check-record "$RENDERED_RECORD"
dispatch doc-read --issue "$RECORD_ISSUE" --artifact "$RECORD_SLUG" |
  bun packages/dispatch/scripts/expert-path/expert-path-timing.ts --check-record -
```

`--check-record` validates timing report format 7 for current reports, and each older format a published record holds.
Format 4 records hold no per-build rows.
Format 3 has one answer row and one comment row for both issues, `Issue answer ask` and `Issue post comment`.
A record with no format line is the first record: it has no press server parts and no delivery split, and times `Inbox Filter`, `Issue A Details`, `Issue B Details` and `Agent live Help`.
Each record must hold every row its own format requires.
In formats 5, 6 and 7, when the prelude lists two or more `- Server build <commit>, browser asset <asset>` deployments, every row must have per-build rows labelled exactly by those builds and assets plus the unattributed share, in that row's window, with counts and runs over the bound that add up to that row's; a record with its per-build rows removed fails.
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
=======
>>>>>>> d13d4984341f11b79e952beb5146c1363e478625
