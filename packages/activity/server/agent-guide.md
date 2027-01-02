# Activity for agents

Use the same preview URL as the browser. On the preview, the private network edge signs you in and sets your identity, so do not send an identity header there. When you call a build that is not behind the edge, such as a local or port-forwarded build, send `Tailscale-User-Login: <your login>` with every request.

1. Read `GET /api/preview` to confirm your identity and the build revision.
2. Read `GET /api/openapi.json` for the paths, inputs and response fields of this build.
3. Use the steps below to select the work and check the evidence for your briefing.

Authenticated Activity responses carry `Activity-Revision`, so read `/api/openapi.json` again when the revision changes.

## Select the work

- `root=DEMO-17&related=DEMO-25` selects both issues and their descendants. Repeat `related` for each other root.
- `project=DEMO` selects one project. `scope=all` selects all projects that the reader can see. Do not combine these with issue roots.
- `experiment=exp-alpha&experiment=exp-beta` selects a set of experiments. Use it on its own, with a window.
- `hours=24` or `hours=168` selects the hours that end at the latest snapshot's data cut, not at your clock. A new snapshot moves this window. To read the same bounds again, send `from` and `to` in UTC from `receipt.window`. The start is inclusive. The end is exclusive.

Each response has a `receipt`. In a briefing, report its scope, window and generation. Read `receipt.coverage` before you report a zero or an empty list. If a source could not read the data, report the result as unknown, not as zero. `receipt.dataThrough` is the exclusive end of the snapshot's read window. `receipt.window` is the part of your selection that was read. Check each source's `state` in `receipt.coverage`: complete, partial or unknown. A source's `through` is a separate value from its completeness.

## Read the timeline

Start with `GET /api/timeline/summary` for totals, or `GET /api/timeline` for the first issue page and its activity buckets:

```sh
curl --fail-with-body "$ACTIVITY_URL/api/timeline?root=DEMO-17&related=DEMO-25&hours=24&compactions=1"
```

With `compactions=1` and an issue-tree, project or all-projects scope, the first issue page includes `recordedCompactions` for the served window.
Use the receipt to check whether the relevant records are complete before treating that count as a total.
Later pages do not repeat the count.
An issue tree can omit descendants whose parents Activity could not establish.

In an issue-tree, project or all-projects scope, `GET /api/timeline` lists only the issues whose status is not `done`.
Its first page gives `finishedIssues`: the number of `done` issues in the selection.
To list the `done` issues, send `finished=1`. Each page of that list, the first page too, has only `receipt` and `issues`.
Both lists are in order of active effort, highest first, then by key. `totals.issues` counts all issues.
An experiment scope refuses `finished=1` with 400.

Other surfaces add their paths to OpenAPI. Read each surface's receipt to confirm that it covers the work you report.

If a page has a `next` value, send it as `cursor` with the same selection. A 409 with code `stale_generation` means a newer snapshot replaced that generation: load the first page again. Do not mix results from different generations.

For one issue's detail, call these with the issue key, the first response's `generation` and the window from its receipt:

1. `GET /api/timeline/roles`: the roles that worked on the issue, by active effort in the window, highest first, page by page with `cursor`; `total` counts them all.
2. `GET /api/timeline/sessions` with a `role` from step 1: that role's sessions. In an issue scope, each row has `compactions`: the buckets, in ascending order, in which that session compacted its context while it worked on the issue.
3. `GET /api/timeline/transcript` with a session's `host` and `session`: its entries, page by page with `cursor`.

Send the same issue key, generation and window to `GET /api/timeline/markers`.
Supply both `host` and `session` to read one session's events.
The events come newest first.
Send `filter=comments` for comments by people, `filter=status` for status changes (`issue.created`, `issue.updated` and `issue.closed`), or `filter=asks` for events whose kind starts with `ask.`.
The default is `filter=all`. Another value returns 400. A cursor is good only for the filter that gave it.
Each event has an `author`:

- `{"kind":"person","name":...}`: a person.
- `{"kind":"agent","host":...,"sessionId":...,"role":...}`: an agent session. `host` and `role` are null when Activity does not know exactly one host for that session on the issue.
- `null`: the record names no author, for example a pull request step.

Send `visibilityRevision=1` to receive the issue's opaque marker visibility revision.
If a later page has a different revision, discard the earlier pages and start over at the same generation.

Send the same issue key (or `experimentId`), generation and window with a session's `host` and `session` to `GET /api/timeline/subagents` to count that session's direct subagents: the transcript sessions on the same host whose parent is that session.
`buckets[i]` counts those whose recorded span overlaps bucket i of the first Timeline page's `density`, with the same `bucketMs`, and `sessions` counts those whose span overlaps the window.
When Activity cannot prove the subagents or their spans at the generation's cutoff (a batch still loading, a replaced or reset row, a load in progress, a subagent with no recorded start or end, host transcripts not complete through the window, a replica change or a store error), `buckets` and `sessions` are `null` and `reason` says why: report them as unknown, not as zero.

A row's `status` is the status in the issue's latest snapshot before the generation's data cut. It is not the status at the end of the selected window.

All durations are in milliseconds. `timeByState` splits a session's time by the classifier's states:

- `model`: the model producing a reply. `tool_work`: a tool call doing work.
- `poll_loop`: inside a running poll tool. `message_wait`: inside a running wait-for-message tool. `parked`: between turns.
- `stalled`: a background launch that stalled. `interrupted`: an interrupted turn.
- `outside_classifier`: time within the session's transcript span before its first classified interval or after its last. Work totals exclude this state. The span ends at the newest source entry, including entries that were discarded. That entry can follow the last classified message.
- `residual_gap`: inside the classifier's span, but in no counted interval.

`timeByPart` groups them: work is `model` plus `tool_work`; waiting is `poll_loop`, `message_wait` and `parked`; stalled, interrupted, outside classifier and residual gap stand alone; unknown is time from another classifier version or an unknown state. `density[i]` is the number of distinct sessions with recorded activity in bucket i, which covers `[window.from + i × bucketMs, window.from + (i + 1) × bucketMs)`. A row's `buckets` hold the same count for that row's sessions.

A host and a session ID together identify a session. A link between a session and an issue does not tell when the session worked on the issue. Model and tool time is work only where the interval source certified the session. Report pending or unknown time separately.

## Read an experiment

To list experiments, send `GET /api/experiment/list` with `scope=all` and the window.
To read one experiment, send `GET /api/experiment` with its `experiment` ID and the window.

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

- All projects ("across all projects", "fleet-wide", "globally"), or a project named in any case ("in the FIXTURE project", "FIXTURE issues") unless the selection is that whole project: `scope_conflict`.
- A word that widens the question beyond the selection, unless the selection is all projects: for example "overall", "total", "the rest", "other", "another", "whole", "entire", "company", "team", "team-wide", "in Dispatch", "outside", "beyond", "store" or "database". Ask checks a fixed list of these words, so it also refuses some questions that mean only the selection: `scope_conflict`.
- An issue outside the selection, or an issue key used in any way other than after "on", "under", "below", "beneath", "within", "in", "for", "about", "of", "to", "regarding", "concerning", "investigate" or "investigating" in a clause with no other condition, unless the key is a selected root and the question names every selected root and no other issue. For example, "without X", "not counting X", "compare X", "X plus Y", "the epic of X" and "X has no pull request" return `scope_conflict`. Ask reads "DEMO 17", "DEMO17" and "demo_17" as DEMO-17. It refuses other wordings that may name an issue: a word shaped like an issue key whose project the snapshot lacks ("ENG-12", also "UTF-8"), an unknown prefix and a number ("ENG 12", "ENG12"), "issue 16" and "#16" (except after "pull request"): `scope_conflict`.
- A period that is not the selected window, for example "today", "yesterday", "this month", "on Monday", "in 2025", "since December 1", "two days ago", "the last 7 days" or "the weekend": `window_conflict`. Ask also refuses any word from a fixed list of time words that it cannot place, such as "before", "after", "recently", "ever", "so far", "history", "weekly", "morning", "release" or a month name. A part of the selected window ("the last hour of the window") and "in this window" are allowed. "This week" is allowed only when the selected window is the 7 days before the data cut (`hours=168`, or a 7-day `from`/`to` window that ends at the data cut); with any other window it returns `window_conflict`. An answer to a dated question starts with a `Window: <from> to <to> UTC` line. A unit such as "hours" is an amount, not a period, in "how many hours", "the number of hours", "hours of work", "per hour" and "in hours" at the end of a clause. A threshold such as "more than 2 hours" returns `window_conflict`.

A period, all-projects or wide-scope conflict returns 409 from `POST /api/ask`.
A question that uses the word "experiment" outside an experiment selection also returns 409.
A named project, issue or experiment ID that needs the snapshot check starts a job that fails before any model call.
Change the URL or edit the question.
Ask does not recognize every way to name a scope or period: report the receipt's scope and window, not the wording of the question.

To ask about one issue in the selection, write one of these questions with nothing else in it (case and the final mark do not matter): "Why is X stuck?", "What is X waiting on?", "What happened on X?", "Is X done?", "Where is X?", "Investigate X.", "Since when is X stuck?" (also "waiting", "blocked" or "open", with "is" or "has been") or "How long has X been stuck?" (with the same words), each optionally followed by "this week". Ask answers each with the verified investigation of X and its source links. The first sentence gives the state of X. When Ask read every Dispatch event of the window and the window ends at the data's end, and the newest ask event of X is an ask that was opened, the sentence gives the time of that ask and its text. Otherwise, when the newest status change of X in the window is to its current status, the sentence gives "since" with the time of that change, and else says that time is not recorded. "Since when" and "how long" are read as part of these questions only; in any other question "since" is a period that is not the selected window. Times are `HH:MM` UTC on the last day of the window and `D Mon, HH:MM` before it. "on X" or "under X" in a longer question also reads only that issue and its descendants. `answer.focus` lists the issue with the number of issues read, and is `null` when Ask read the whole selection. To ask about an issue in another way, select it as the scope.

### Verified and exploratory answers for issues

`answer.kind` is `verified` when a server-owned read answered a question whose whole wording the server recognizes: a bare count ("How many issues are there?", "How many issues are under X?"), a pull request number ("Merged pull request number 31"), one of the one-issue questions above, a named session ("What did session S on host H do?"), and "Show the evidence." or "Show the transcript." right after a verified one-issue question, a verified named-session answer, or such a follow-up. The server binds the selected issues and the window. Every other question runs as exploratory SQL, also when the model picks a server-owned read. Each answer shows the scope and window it read in `answer.receipt`.

`answer.kind` is `exploratory` when a model wrote the SQL. Report it as a lead, not as a verified result. This happens when no server-owned read fits the question, or when you send `"mode":"exploratory"`. The SQL runs on a copy of the selection's rows so it cannot read outside the scope and window. Issue selections offer `issues`, `issue_parents`, `session_links`, `session_activity`, `session_time`, `issue_session_time`, `issue_events` and `pull_request_events`. Check the SQL and the rows in `answer.queries` before using an exploratory answer.

An exploratory result holds at most 50 rows and about 1 MB of data. If more rows match, the query's `truncated` is `true`. Ask copies only the tables that the SQL reads, and lists only those copies and reads in `answer.queries`.

Each entry in `answer.queries` shows the source, SQL, bound parameters, returned rows and whether more rows matched than the entry shows (`truncated`). A store read also has `queryId`, the ID in the store's query log. Read the coverage before reporting a zero.

A session row's `belongingFrom` and `belongingTo` bound the period in which the session belongs to the issue: the session's observed span, or, when a claim is the only link, the parts of that span inside its claims, from the first claim's start to the last claim's end. They are not the times the session worked on the issue. Each link is one row, and an exploratory `session_activity` copy holds only activity inside a belonging period.

For issue and experiment selections, `session_time` holds each session's measured time in milliseconds once over the union of its belonging periods in the selection and window. For issue selections, `issue_session_time` gives the Timeline's measurement for each session inside one issue's belonging periods. Use `session_time` to total a selection because a session linked to two issues has a row for each in `issue_session_time`. SQL that reads `session_time` together with a table that has an issue key (`issues`, `issue_parents`, `session_links`, `issue_events`, `pull_request_events` or `issue_session_time`) returns `unsupported_question`.

Both tables include the measured portion of an open session and any earlier period kept during remeasurement, as the Timeline does. Ask opens time answers with the Timeline's coverage notes for the sessions identified by the companion membership query, shown as a separate entry in `answer.queries`. When the query yields no usable session identities, Ask labels the notes as coverage for the entire selection. Ask reports an empty or zero time result as unknown when there are no work measurements, work coverage is incomplete, some time has unknown classification, or the snapshot cannot confirm how many sessions are unmeasured. SQLite returns text from `printf`, so a value such as `"35.00"` cannot establish a nonzero result. Use `session_time` or `issue_session_time` for working or waiting time, or the session relation's recorded endpoints for an elapsed span. A duration query that reads `session_activity` or lacks a time source returns `unsupported_question`.

Pull request events come from `events.issue_pull_requests_public`, which holds only pull requests linked to an issue key. A zero there means that no linked pull request matched; a pull request that names no issue key is not in the source. The receipt's "pull requests (live read)" coverage row is `unknown` because the source reports no completeness watermark.

Each entry of `answer.links` has a `kind` and a `label`. The kinds `dispatch`, `pull` and `transcript` have an `href`, a web address: Dispatch comments, asks and artifacts as `https://…/issues/<key>/comments|asks|artifacts/<id>`, pull requests on GitHub, and transcripts as a relative `/api/ask/transcript?…` path on this service. The kind `issue` has an `issue` key and no `href`: it names an issue that the answer read. Open it as the Timeline of that issue with the answer's window (`/timeline?root=<key>` and the window parameters).

### Experiment selections

Use the same `POST /api/ask` with `experiment=exp-alpha&experiment=exp-beta` and the window in the URL.
Ask verifies a bare session count ("How many sessions are there?", "How many sessions ran?", "How many sessions are in scope?" or "Count sessions."), a named session's transcript, and "Show the transcript." after a verified session answer.
The same session on two hosts counts twice. A session that belongs to two selected experiments on one host counts once.
Use `experiment_sessions`, `session_activity` and `session_time` in exploratory SQL.
Issue counts, numbered pull requests and evidence requests return `unsupported_question` for a nonempty experiment selection.
If the selected experiments have no sessions in the window, the verified answer says so when at least one selected ID is recorded anywhere in this snapshot; when none is, it says that no experiment with those IDs is recorded in this snapshot. A selected ID with no recorded session is named in either case.
When no experiment refresh has finished, Ask returns `source_unavailable`.

### Follow-ups, transcripts and cancel

To ask a follow-up, send the new `question` and `previous` (the ID of the last completed question) with the same URL selection. "Show the evidence." and "Show the transcript." keep the issue and the session of the previous answer only when that answer was a verified one-issue question, a verified named-session answer, or such a follow-up, and Ask checks again that the issue is in the selection. After a count or any other answer, and for any other follow-up, Ask reads what the question names, else the whole selection.

A transcript link (`/api/ask/transcript?...&host=...&session=...`) reads the first 20 entries of that session on the current snapshot, with `truncated` when more exist.
The response gives the issue the session belongs to in `issue`; for an experiment selection, `issue` is `null` and `experiment` gives the experiment.
The link stays valid after a new snapshot while the session still belongs to the selection during the window.
If the store is unavailable, the Ask transcript link returns 503 `unavailable` with `Retry-After`. Try again after that many seconds.
To read the rest, page through `GET /api/timeline/transcript` with its cursor. When its replica check holds the read, it returns 503 `unavailable` with the reason. For transient replication lag, it also sends `Retry-After`. The browser uses this delay when retrying a Timeline transcript read.
Skills, subagent, and workflow-session reads check the same store replica before and after reading.
When the replica check holds a read, the routes return 503 `skills_replica_held` with the reason.
Direct callers can use `Retry-After` when transient lag delays the read.
The Skills panel shows the refusal with a Retry button.

To stop a question, send `POST /api/ask/cancel?id=<id>` with `Content-Type: application/json`.
You can read or cancel only your own questions.
Each caller can run two questions at a time, and the service runs at most eight.
A question counts toward both limits until its launcher has stopped, including after cancellation or failure.
A start beyond either limit returns 429 `ask_busy`.
Questions are temporary and are lost when the service restarts.
If a question is no longer available (404 `ask_not_found`), ask it again.

Status, cancel and follow-up return 503 `source_unavailable` while a hold covers the saved query's scope or a copied event's certified origin. A count of zero has the same scope as a count with matches.
This applies to exploratory issue events and verified Dispatch events.
A root or related issue named in the request still counts if the snapshot has no row for it.
A new event read or a saved answer returns `source_unavailable` when a named or selected issue has an archived placement that still matches an active withdrawal.
That hold continues if the issue moves to a public project.
An all-projects read with server-parsed issue focus checks the focused issues.
A filter chosen by the model leaves the all-projects scope in force.
A fresh all-projects answer can use a certified snapshot of the remaining public projects when its selected issues have no matching active withdrawal.
After a certified restoration, the original answer is available when its original project witnesses match, any new project has a witness and all copied issue events are visible again.
A 409 `answer_scope_unverified` means Activity could not identify what the saved answer covered. A 409 `answer_visibility_unverified` means Activity could not verify the saved evidence.
Ask again without `previous`.

Any Ask request can return 503 `busy`, `warming`, `model_building` or `unavailable` with `Retry-After` while the service is loading or under load: wait that many seconds and send it again. A `POST /api/ask` that returns 503 gave you no question to read, so send it again.

The failure codes are listed in the OpenAPI schema of `/api/ask/status`. `deadline` means the question took longer than 90 seconds. `memory_limit` means the question needed more than 2 GiB of memory: ask a narrower question. `source_unavailable` and `answer_unavailable` mean the result is unknown.
