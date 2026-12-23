# Query activity

Use the browser to inspect an issue tree or issue group, then open a session or event to see what recorded it.
Issue links open the matching Timeline, session links open its transcript, and pull request links open its Rounds.
Use **Ask about this** to fill a question about a record without sending it.
Use the same service's JSON API when a person or agent needs the data without rendering the page.
The service reads as the team transcript-store reader; publish it only to an audience authorized for that scope.

See the Timeline at [desktop](docs/public-timeline-desktop.png) and [phone](docs/public-timeline-phone.png) sizes with fictional records.

## Run locally

From the repository root:

```sh
bun install --filter @legion/activity --ignore-scripts
bun --filter @legion/activity build
ACTIVITY_TRANSCRIPT_STORE_URL=https://transcripts.example.org \
  ACTIVITY_DISPATCH_URL=https://dispatch.example.org \
  bun --filter @legion/activity start
```

`ACTIVITY_TRANSCRIPT_STORE_URL` names the internal transcript-store endpoint that accepts the host's Google identity for the `transcript-store` audience.
A pod sets `TRANSCRIPT_STORE_URL` and `TRANSCRIPT_STORE_TOKEN_FILE` instead; the server rereads the projected token for each call.
`ACTIVITY_DISPATCH_URL` and `VITE_DISPATCH_URL` set browser links to Dispatch records (during server start and web build, respectively).
The server listens on loopback at port 8788 unless `ACTIVITY_PORT` is set.
Set `ACTIVITY_ORIGIN` to the public HTTPS origin if a reverse proxy terminates HTTPS; the server checks that browser POSTs come from this origin.
To build without changing the running app's files, use `bun run build --outDir /absolute/path` from this package and set `ACTIVITY_WEB_DIR` to that path when starting the new process.

For a hosted deployment, keep `bun server/gateway.ts` running separately from the app and point the reverse proxy at it.
It defaults to loopback port 8789 and forwards to loopback port 8788.
Set `ACTIVITY_GATEWAY_PORT` and `ACTIVITY_UPSTREAM_URL` only if those ports differ.
The gateway returns a JSON error if the app disconnects during a restart.

## API reference

Open `/api` for runnable examples or `/api/openapi.json` for the OpenAPI document.
Errors include a stage and message, with field details for invalid input.
Absolute timestamps are UTC ISO 8601 strings; durations marked `Ms` are milliseconds.

## Read the timeline

`GET /api/tree` accepts `root` and optional comma-separated `related` keys.
Use `related=` to select the named root alone.
`GET /api/timeline` takes the same scope and optional `from` and `to` as ISO timestamps with offsets.
The maximum window is seven days.
Without either timestamp, it reads the last 24 hours.

```sh
curl --get "$ACTIVITY_URL/api/timeline" \
  --data-urlencode 'root=VLX-5003' \
  --data-urlencode 'related=VLX-5011' \
  --data-urlencode "from=$FROM" --data-urlencode "to=$TO" |
  jq '{window, sessions: (.sessions | length), events: (.markers | length)}'
```

`GET /api/timeline/transcript` takes a session ID, host, window and optional `offset`.
`GET /api/timeline/leads` takes the scope, window and optional `offset`.
Both return a `next` offset for another page, or `null`.
A window with no records is not evidence of no work.
Open the linked session or issue to inspect the original records.

## Read status and open work

- `GET /api/status-since` takes the issue scope and an optional `since` timestamp.
  Without `since`, the server looks for the last check-in from the login configured by `ACTIVITY_CHECKPOINT_ACTOR`.
- `GET /api/rounds` takes the scope, an optional `from` and `to`, and an optional `pull` in `owner/repository/number` form.
  It returns the pull requests linked to the scope and the selected pull request's timeline.
  Without `pull`, it selects the credited pull request with the most recent recorded round.
  Use `allTime=1` to read all recorded rounds for that pull request through `to`.
- `GET /api/when-done` takes the scope.
  It returns open work and durations for comparable completed work, or explains why it has no range.

See [the agent query guide](docs/agents.md) for Ask, Discovery, and examples of direct SQL reads.

## Read the fleet

`GET /api/fleet` reads the current session roster and recorded launch trees.
Use `at` for an ISO timestamp with an offset, `hours` for the lookback window (1–168, default 24), and `quiet` for the activity threshold in minutes (1–10,080, default 60).
A historical read shows only pods whose currently present session container was already running at the cutoff.
It cannot reconstruct past box sessions or pods that have since been removed.
Fleet measures a gap through the last usable transcript import for the host, not through the current time.
A newer local session file can show that the store is behind; the server reads file metadata, not contents.
A typed first message does not identify its author.

The server needs `envoy`, `kubectl`, and `tq` on `PATH` to read Fleet.
Set `ACTIVITY_FLEET_BOX_HOSTS` to a comma-separated list of box hostnames (the default is the local hostname).
Set `ACTIVITY_FLEET_POD_CONTEXTS` to a comma-separated list of Kubernetes contexts (the default is the current context), and `ACTIVITY_FLEET_POD_NAMESPACE` to the session namespace (default `agent-sessions`).
Set `ACTIVITY_FLEET_TQ_PYTHON` to the Python interpreter for the installed transcript query tool if its location cannot be read from `tq`.

## Read the source views

Named statements use ClickHouse parameters and the team reader.
For example, to check what Dispatch recorded for one project in one day:

```sql
SELECT issue_key, type, issued_at
FROM events.dispatch_events_public
WHERE project = 'VLX' AND issued_at >= now() - INTERVAL 1 DAY
ORDER BY issued_at DESC
LIMIT 20
SETTINGS max_memory_usage = 1500000000
```

`transcripts.sessions_latest` supplies session names and parent sessions.
`transcripts.calls`, `transcripts.messages` and `transcripts.usage` supply activity.
`events.stage_visits_public`, `events.github_deliveries_public`, `events.issue_pull_requests_public` and `events.ci_runs_public` supply delivery markers.
