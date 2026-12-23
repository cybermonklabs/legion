# Query agent activity

Use `POST /api/ask` to ask a question, or use `tq sql` to run a known read without a model.

Set `ACTIVITY_URL` to the running explorer’s origin.
Open `$ACTIVITY_URL/api` for examples you can run, or fetch `$ACTIVITY_URL/api/openapi.json` for parameter schemas and defaults.
Absolute times in responses are UTC ISO 8601 strings; durations with an `Ms` suffix are milliseconds.

## Direct API reads

Use `GET` for recorded activity that does not need a model. Pass `root` and an optional comma-separated `related` list to select one or more issue trees.

- **Timeline:** `GET /api/timeline?root=VLX-5003`. The default is the last 24 hours. `from` and `to` accept ISO 8601 offsets; both event markers and session spans return UTC times. Read `/api/timeline/transcript` for a session and `/api/timeline/leads` for text mentions.
- **Status since:** `GET /api/status-since?root=VLX-5003&related=VLX-5011&since=2026-12-23T03:44:00Z`. `changes` lists `{issue, from, to, time, link}` state transitions; `filed` lists issues filed in the window. `opened` lists pull requests with an opening receipt in the window; `open` lists the other pull requests still open. `checkpointReason` explains a missing checkpoint or why an explicit `since` takes precedence over the last recorded comment.
- **Sessions by issue:** `GET /api/sessions-by-issue?root=VLX-5003&related=VLX-5011`. The window follows Timeline’s `from` and `to` parameters. `issues` sorts by distinct `(host, session)` count, largest first, using the same ties as Timeline. `latestActivity` is the latest recorded session or activity timestamp inside the window, or `null`. An empty `pullRequests` list means no pull request credit was recorded for the issue by the window end.
- **Rounds:** `GET /api/rounds?root=VLX-5003&related=VLX-5011&pull=owner/repo/2`. Use the `repo` and `number` from an entry in `pulls`, joined by `/`. Omit `pull` to select the pull request with the most recent rounds in the window when one exists. An invalid selector returns `400`; a pull request without recorded credit returns `404`. Use ISO `from` and `to` or `allTime=1` to read from the Unix epoch up to `to`. When the selected pull has no rounds, `coverage` reports whether the repository has review and check receipts in the returned window. A receipt for the repository does not prove a round ran on that pull request.
- **When done:** `GET /api/when-done?root=VLX-5003&related=VLX-5011`. `dependencies.waiting` lists blockers; `dependencies.parentEdges` lists parent links, not dependencies. `longestChain` lists known open prerequisites in order, or `cycle` identifies a loop. `treeRangeUnavailable` explains why the similar-issue range is absent and counts distinct comparable cases. `throughput.ignoredBlockedIssues` counts open issues with recorded open blockers; the throughput range does not model their order.
- **Fleet:** `GET /api/fleet?hours=24&quiet=60`. `hours` is the lookback in hours, and `quiet` is the activity-gap threshold in minutes. `rows[].lastCall.count` counts the exact tool and stored arguments in the selected window, not just consecutive calls. Historical `at` can show surviving pods but not a full past fleet census.

Use `/api/when-done` for forecasts; there is no `/api/forecast` endpoint.

## Ask endpoint

```sh
curl --fail-with-body "$ACTIVITY_URL/api/ask?root=VLX-5003&related=VLX-5011" \
  -H 'Content-Type: application/json' \
  -d '{"question":"Which issues in this tree are in progress?"}'
```

`ACTIVITY_URL` is the deployed explorer URL.
`root` and `related` are optional; the latter accepts a comma-separated list of issue keys.
If you supply a tree scope, the server expands it through the same reader as `/api/tree` and the Timeline. `related` without `root` adds trees to the default root; omitting both leaves scope to the question.
Send optional `from` and `to` as UTC ISO 8601 timestamps for a half-open window.
A time span named in the question takes precedence; a supplied `to` anchors relative wording such as “since 03:44 UTC today.”
Without dates, ordinary reads default to 24 hours and historical comparisons or revision lookups default to 90 days.
For UTC ranges in generated SQL, `activity_from` and `activity_to` are bound on the server.
Scoped SQL can refer to the server-bound `activity_issue_keys` array, `activity_sessions` relationship rows, and `activity_markers` Timeline events.
`activity_sessions` uses the same title, working-folder and claim rules as Timeline. It can contain multiple issue ties per session; count or rank session copies by `(host, id)`.
These names are local to the Ask query. For a direct read, use `server/sql/timeline/sessions.sql` with the resolved keys, projects and window.

The response has `sql`, `rows`, and `reading`. Rows appear in SQL order.
It returns the first 50 rows when a 51st row exists. In that case `limitReached` is true and `rowCount` reports `{ "observed": 51, "exact": false }`, not a total.
`receipt` reports the resolved roots and issue count, the UTC window and its source, whether the SQL used the server scope and time bindings, and the checks it actually ran.
All-projects reads report no resolved issue count. A binding not referenced by the SQL is not presented as an enforced filter.
A `4xx` response means the request or its scope is invalid.
A `502` means Ask could not complete a read after retrying; `503` means the gateway is not configured.
Errors include `stage`, `message`, and `error`, plus the available receipt after valid input. A failed model reading can still return a bounded result with a short row summary.
Inspect SQL and rows before using a reading as evidence.
An empty result means the answer is unknown, not that nothing happened.
With a tree scope, Ask retries once if its first query returns no rows but Timeline has a recorded session or event in that scope and window.
Raw text that mentions an issue is a lead, not an issue tie.
A merge is not proof of deployment, and a time gap is not proof of a hold.

## Public views and tables

The explorer asks ClickHouse for the columns the team reader (`ts_team`) can see.
The `events` database holds these public views:

| Read | Views |
| --- | --- |
| Issues, lifecycle and timing | `issue_lives_public`, `issue_events_public`, `issue_timeline_public`, `issue_intervals_public`, `issue_state_spans_public` |
| Dispatch actions, asks and pull request links | `dispatch_events_public`, `dispatch_records_public`, `person_waits_public`, `issue_pull_requests_public` |
| Legion state, stage visits and workers | `legion_state_events_public`, `stage_visits_public`, `legion_worker_events_public` |
| GitHub receipts and checks | `github_deliveries_public`, `ci_runs_public`, `ci_jobs_public`, `ci_markers_public` |
| Envoy deliveries | `envoy_delivery_ends_public` |

The `transcripts` database has `sessions_latest` and `calls` for current session and call rows, plus `messages` and `usage`.
Use `sessions` and `tool_calls` for revisions, not for uncomplicated counts.
It also exposes `digests`, `line_receipts`, `load_starts`, `loads`, `omp_context_entries`, `passages`, `resets` and `system_prompts`.
Usage costs are estimates from transcripts, not billed charges.

## Ten reads to start with

Run each block by passing it to `tq sql -` on standard input.
Use one read at a time and keep the issue, repository or time bound.

### 1. Read the title and status of the experiment

```sql
SELECT title, status
FROM events.issue_lives_public
WHERE issue_key = 'VLX-5003'
ORDER BY last_event_at DESC LIMIT 1
SETTINGS max_memory_usage = 1500000000
```

### 2. Read the workflow issue's title and status

```sql
SELECT title, status
FROM events.issue_lives_public
WHERE issue_key = 'VLX-5011'
ORDER BY last_event_at DESC LIMIT 1
SETTINGS max_memory_usage = 1500000000
```

<!-- ask-examples:start -->

### 3. Find pull requests linked to the experiment

```sql
SELECT DISTINCT toString(repo) AS repository, number, merged_at
FROM events.issue_pull_requests_public
WHERE issue_key = 'VLX-5003'
ORDER BY repository, number LIMIT 20
SETTINGS max_memory_usage = 1500000000
```

### 4. See which stages have recorded visits

```sql
SELECT stage
FROM events.stage_visits_public
WHERE issue_key = 'VLX-5011' AND started_at >= toDateTime('2026-12-01', 'UTC') AND stage != ''
GROUP BY stage ORDER BY stage LIMIT 30
SETTINGS max_memory_usage = 1500000000
```

### 5. Count the most common Dispatch events in one day

```sql
SELECT type, count() AS events
FROM (
  SELECT DISTINCT type, event_id
  FROM events.dispatch_events_public
  WHERE issue_key = 'VLX-5003'
    AND issued_at >= toDateTime('2026-12-22', 'UTC')
    AND issued_at < toDateTime('2026-12-23', 'UTC')
)
GROUP BY type ORDER BY events DESC, type ASC LIMIT 4
SETTINGS max_memory_usage = 1500000000
```

<!-- ask-examples:end -->

### 6. Inspect recorded Dispatch actions for one issue

```sql
SELECT issued_at, type, event_id, actor_kind
FROM events.dispatch_events_public
WHERE issue_key = 'VLX-5003'
ORDER BY issued_at DESC, event_id DESC LIMIT 12
SETTINGS max_memory_usage = 1500000000
```

### 7. Inspect visits and their recorded results

```sql
SELECT stage, visit, started_at, ended_at, result
FROM events.stage_visits_public
WHERE issue_key = 'VLX-5011' AND started_at >= toDateTime('2026-12-01', 'UTC')
ORDER BY started_at DESC LIMIT 12
SETTINGS max_memory_usage = 1500000000
```

### 8. Find recent check attempts visible under the reader's grants

```sql
SELECT repository, run_id, run_attempt, name, conclusion
FROM events.ci_runs_public
WHERE received_at >= now() - INTERVAL 1 HOUR AND status = 'completed'
ORDER BY received_at DESC LIMIT 10
SETTINGS max_memory_usage = 1500000000
```

### 9. Find recently imported transcript sessions

```sql
SELECT host, session_id, role, started_at
FROM transcripts.sessions_latest
WHERE started_at >= now() - INTERVAL 3 HOUR
ORDER BY started_at DESC LIMIT 10
SETTINGS max_memory_usage = 1500000000
```

### 10. See when transcript loads reached the store

```sql
SELECT host, max(loaded_at) AS last_load
FROM transcripts.loads
WHERE loaded_at >= now() - INTERVAL 1 DAY
GROUP BY host ORDER BY last_load DESC LIMIT 12
SETTINGS max_memory_usage = 1500000000
```

## Run Discovery

The Discovery reader runs once per invocation: `bun server/discovery-job.ts` from the package directory.
Each run reads the last 24 hours across projects and separately across the default issue trees resolved by `/api/tree`.
The tree checks use recorded Timeline ties and markers, pull request links, open wait records, and GitHub job creation and start times.
Candidates are leads, not diagnoses; a missing record does not establish inactivity or a hold.
Set `ACTIVITY_DISCOVERY_DB` to a local SQLite file and use the same path for the app.
Set `ACTIVITY_DISPATCH_URL` to the Dispatch base URL for links, `ACTIVITY_MODEL_GATEWAY_URL` to the model gateway, and `ACTIVITY_ASK_MODEL` to a gateway model that supports JSON output on `/v1/chat/completions`.
For Google box identity, set `ACTIVITY_MODEL_GATEWAY_AUDIENCE` to the configured token audience.
For a mounted token, set `ACTIVITY_MODEL_TOKEN_FILE` instead.
Set `ACTIVITY_TRANSCRIPT_STORE_URL` for the dev-box reader, or `TRANSCRIPT_STORE_URL` and `TRANSCRIPT_STORE_TOKEN_FILE` for a pod.
An hourly timer can run the command unattended; calls do not overlap if the same service unit is still running.

`GET /api/discovery` returns up to 200 recent candidates across projects and the fleet check summary.
Use `GET /api/discovery?scope=tree&root=VLX-5003&related=VLX-5011` to restrict candidates to recorded issue keys in the selected trees.
Discovery opens on the current tree by default. Choose **All projects** to see the fleet list.
`POST /api/discovery/decision` accepts `{"id":123,"status":"confirmed"}` or `{"id":123,"status":"dismissed"}`.
A decision records a reader's judgement in the local file only.
It does not edit the source records or notify anyone.
