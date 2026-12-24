# Activity for agents

Use the same preview URL as the browser. The private network edge signs you in and sets your identity. Do not send an identity header.

1. Read `GET /api/preview` to confirm your identity and the build revision.
2. Read `GET /api/openapi.json` for the paths, inputs and response fields of this build.
3. Use the steps below to select the work and check the evidence for your briefing.

## Select the work

- `root=DEMO-17&related=DEMO-25` selects both issues and their descendants. Repeat `related` for each other root.
- `project=DEMO` selects one project. `scope=all` selects all projects that the reader can see. Do not combine these with issue roots.
- `hours=24` or `hours=168` selects the hours that end at the latest snapshot's data cut, not at your clock. A new snapshot moves this window. To read the same bounds again, send `from` and `to` in UTC from `receipt.window`. The start is inclusive. The end is exclusive.

Each response has a `receipt`. In a briefing, report its scope, window and generation. Read `receipt.coverage` before you report a zero or an empty list. If a source could not read the data, report the result as unknown, not as zero.

## Read the timeline

Start with `GET /api/timeline/summary` for totals, or `GET /api/timeline` for the first issue page and its activity buckets:

```sh
curl --fail-with-body "$ACTIVITY_URL/api/timeline?root=DEMO-17&related=DEMO-25&hours=24"
```

Other surfaces add their paths to OpenAPI. Read each surface's receipt to confirm that it covers the work you report.

If a page has a `next` value, send it as `cursor` with the same selection. For Timeline detail, send the issue key, `receipt.generation` and the window from the receipt. A 409 with code `stale_generation` means a newer snapshot replaced that generation: load the first page again. Do not mix results from different generations.

A host and a session ID together identify a session. A link between a session and an issue does not tell when the session worked on the issue. Model and tool time is work only where the interval source certified the session. Report pending or unknown time separately.

## Ask a question

Send the question as JSON, with the selection in the URL:

```sh
curl --fail-with-body "$ACTIVITY_URL/api/ask?root=DEMO-17&related=DEMO-25&from=2025-02-13T00:00:00Z&to=2025-02-14T00:00:00Z" \
  -H 'Content-Type: application/json' \
  --data '{"question":"How many issues are in scope?"}'
```

1. Keep the `id` from the response. The response shows that the service accepted the question. It does not hold the answer.
2. Read `GET /api/ask/status?id=<id>` until `status` is `complete`, `failed` or `cancelled`. Wait at least one second between reads.
3. Read `answer.receipt`, `answer.focus`, `answer.queries` and `answer.links`. Cite the links in your briefing.

The URL selection is the only scope and window. Ask refuses a question that asks for a different one, before any model call:

- All projects ("across all projects", "fleet-wide", "globally"), a project ("in the LINUX project", in any case) unless the selection is that project, or a project's issues that the selection does not hold ("LINUX issues"): `scope_conflict`.
- An issue outside the selection, or an issue key used in any way other than after "on", "under", "about" or "investigate" in a clause with no other condition, unless the key is a selected root. For example, "without X", "not counting X", "compare X" and "X has no pull request" return `scope_conflict`.
- A period that is not the selected window, for example "today", "yesterday", "this week", "this month", "on Monday", "in 2025", "since December 1", "two days ago", "the last 7 days" or "the weekend": `window_conflict`. A part of the selected window ("the last hour of the window") is allowed.

A period or all-projects conflict returns 409 from `POST /api/ask`. A project or issue conflict needs the snapshot, so the question starts and then fails with that code before any model call. Change the URL, or edit the question. Ask does not recognize every way to name a scope or period: report the receipt's scope and window, not the wording of the question.

To ask about one issue in the selection, write "on X" or "under X": Ask then reads only that issue and its descendants, and `answer.focus` lists it with the number of issues read. `answer.focus` is `null` when Ask read the whole selection. To ask about an issue in another way, select it as the scope.

### Verified and exploratory answers

`answer.kind` is `verified` when a server-owned read answered a question whose shape the server recognizes: a bare count ("How many issues are there?"), a pull request number ("Merged pull request number 31"), "Investigate X", a question about a named session ("What did session S on host H do?"), and the evidence or transcript of an earlier answer. The server binds the selected issues and the window.

`answer.kind` is `exploratory` when a model wrote the SQL. This happens when no server-owned read fits the question, or when you send `"mode":"exploratory"`. The SQL runs on a copy of the selection's rows only, so it cannot read outside the scope and window. These tables are available: `issues`, `issue_parents`, `session_links`, `session_activity`, `issue_events` and `pull_request_events`. Work time is not available. Check the SQL and the rows in `answer.queries` before you use an exploratory answer. Report it as a lead, not as a verified result.

An exploratory result holds at most 50 rows and about 1 MB of data. If more rows match, the query's `truncated` is `true`. Ask copies only the tables that the SQL reads, and lists only those copies and reads in `answer.queries`.

Each entry in `answer.queries` shows the source, the SQL, the bound parameters, the returned rows and `truncated` (more rows matched than the entry shows). A store read also has `queryId`, the ID of that query in the store's query log. An empty result from the correct source is a real zero for that source. Read the coverage before you say that nothing happened.

### Follow-ups, transcripts and cancel

To ask a follow-up, send the new `question` and `previous` (the ID of the last completed question) with the same URL selection. A follow-up keeps the issues that the previous question named, unless it names other issues or asks about the whole selection.

A transcript link (`/api/ask/transcript?...&host=...&session=...`) reads the first entries of that session on the current snapshot. It stays valid after a new snapshot while the session is still linked to the selected issues.

To stop a question, send `POST /api/ask/cancel?id=<id>` with `Content-Type: application/json`. You can read or cancel only your own questions. Questions are temporary and are lost when the service restarts. If a question is no longer available (404 `ask_not_found`), ask it again.

The failure codes are listed in the OpenAPI schema of `/api/ask/status`. `deadline` means the question took longer than 90 seconds. `memory_limit` means the question needed more than 2 GiB of memory: ask a narrower question. `source_unavailable` and `answer_unavailable` mean the result is unknown.
