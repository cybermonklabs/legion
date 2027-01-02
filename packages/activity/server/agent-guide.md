# Activity for agents

Use the same preview URL as the browser. On the preview, the private network edge signs you in and sets your identity, so do not send an identity header there. When you call a build that is not behind the edge, such as a local or port-forwarded build, send `Tailscale-User-Login: <your login>` with every request.

1. Read `GET /api/preview` to confirm your identity and the build revision.
2. Read `GET /api/openapi.json` for the paths, inputs and response fields of this build. The routes under `/api/v2` are in `GET /api/v2/openapi` instead.
3. Use the steps below to select the work and check the evidence for your briefing.

Authenticated Activity responses carry `Activity-Revision`, so read `/api/openapi.json` again when the revision changes.

## Select the work

- `root=DEMO-17&related=DEMO-25` selects both issues and their descendants. Repeat `related` for each other root.
- `project=DEMO` selects one project. `scope=all` selects all projects that the reader can see. Do not combine these with issue roots.
- `experiment=exp-alpha&experiment=exp-beta` selects a set of experiments. Use it on its own, with a window.
- `hours=24` or `hours=168` selects the hours that end at the latest snapshot's data cut, not at your clock. A new snapshot moves this window. To read the same bounds again, send `from` and `to` in UTC from `receipt.window`. The start is inclusive. The end is exclusive.

Each response to a selection has a `receipt`. In a briefing, report its scope, window and generation. Read `receipt.coverage` before you report a zero or an empty list. If a source could not read the data, report the result as unknown, not as zero. `receipt.dataThrough` is the exclusive end of the snapshot's read window. `receipt.window` is the part of your selection that was read. Check each source's `state` in `receipt.coverage`: complete, partial or unknown. A source's `through` is a separate value from its completeness.

## Read the timeline

Start with `GET /api/timeline/summary` for totals, or `GET /api/timeline` for the first issue page and its activity buckets:

```sh
curl --fail-with-body "$ACTIVITY_URL/api/timeline?root=DEMO-17&related=DEMO-25&hours=24&compactions=1"
```

With `compactions=1` and an issue-tree, project or all-projects scope, the first issue page includes `recordedCompactions` for the served window.
Use the receipt to check whether the relevant records are complete before treating that count as a total.
Later pages do not repeat the count.
An issue tree can omit descendants whose parents Activity could not establish.

Other surfaces add their paths to OpenAPI. Read each surface's receipt to confirm that it covers the work you report.

If a page has a `next` value, send it as `cursor` with the same selection. A 409 with code `stale_generation` means a newer snapshot replaced that generation: load the first page again. Do not mix results from different generations.

For one issue's detail, call these with the issue key, the first response's `generation` and the window from its receipt:

1. `GET /api/timeline/roles`: the roles that worked on the issue, by active effort in the window, highest first, page by page with `cursor`; `total` counts them all.
2. `GET /api/timeline/sessions` with a `role` from step 1: that role's sessions.
3. `GET /api/timeline/transcript` with a session's `host` and `session`: its entries, page by page with `cursor`.

Send the same issue key, generation and window to `GET /api/timeline/markers`.
Supply both `host` and `session` to read one session's events.
Send `visibilityRevision=1` to receive the issue's opaque marker visibility revision.
If a later page has a different revision, discard the earlier pages and start over at the same generation.

A row's `status` is the status in the issue's latest snapshot before the generation's data cut. It is not the status at the end of the selected window.

All durations are in milliseconds. `timeByState` splits a session's time by the classifier's states:

- `model`: the model producing a reply. `tool_work`: a tool call doing work.
- `poll_loop`: inside a running poll tool. `message_wait`: inside a running wait-for-message tool. `parked`: between turns.
- `stalled`: a background launch that stalled. `interrupted`: an interrupted turn.
- `outside_classifier`: time within the session's transcript span before its first classified interval or after its last. Work totals exclude this state. The span ends at the newest source entry, including entries that were discarded. That entry can follow the last classified message.
- `residual_gap`: inside the classifier's span, but in no counted interval.

`timeByPart` groups them: work is `model` plus `tool_work`; waiting is `poll_loop`, `message_wait` and `parked`; stalled, interrupted, outside classifier and residual gap stand alone; unknown is time from another classifier version or an unknown state. `density[i]` is the number of distinct sessions with recorded activity in bucket i, which covers `[window.from + i × bucketMs, window.from + (i + 1) × bucketMs)`. A row's `buckets` hold the same count for that row's sessions.

A host and a session ID together identify a session. A link between a session and an issue does not tell when the session worked on the issue. Model and tool time is work only where the interval source certified the session. Report pending or unknown time separately.

## Read and compare experiments

The experiment routes under `/api/v2` answer `GET`. They do not read the selection in "Select the work": each reads only the query keys named below, and refuses any other key, such as `hours`, with 400 `QUERY_KEY_UNKNOWN`, whose `declared` member lists the keys it reads. They send no `receipt` and take no generation, so a new snapshot can change the answer between two reads.

```sh
curl --fail-with-body "$ACTIVITY_URL/api/v2/projects/ACME/activity/experiments/experiment:exp-a?from=2026-12-26T00:00:00Z&to=2026-12-27T00:00:00Z&include=sessions"
```

### The collection and the items

`GET /api/v2/projects/{key}/activity/experiments` takes `from`, `to`, and optionally `limit` (1 to 200, 50 when absent) and `offset` (0 or more, 0 when absent). It lists the project's confirmed experiment labels, most sessions in the window first. Each item has `label`, `experiment` and `sessions`, which is 0 for a label with no session in the window. `total` counts every label, and is null while the list may be incomplete: `total_unknown.reason` is `unverified_candidate`, `membership_refused`, `window_not_covered` or `membership_not_proved`, and `total_unknown.detail` says why. With `membership_not_proved`, the store does not yet show its records of which sessions belong to an experiment complete, so each item's `sessions` is null with that reason and the list is ordered by label, not by sessions.

`GET /api/v2/projects/{key}/activity/experiments/{label}` reads one label of the project, such as `experiment:exp-a`. `GET /api/v2/activity/experiments/{id}` reads one experiment by its ID, such as `exp-a`, with the same answer and `label` null. Both take `from`, `to`, and optionally `include=sessions`. The label route reads the sessions tied to the project's label and the ID route the sessions launched with the ID, so their numbers can differ. The answer has:

- `total`: the sessions, the published session hours that overlap the window (`hours`), the time open (`open_ms`), the time split (`parts`), the sessions whose work is not measured (`unmeasured`) and the tool time by class (`tools`).
- `roles`: for each role, its sessions, hours, time split, tool time, model calls, cost and unmeasured sessions, with up to 8 sessions of most work in `top`. `top_unknown` is null, or says why the ranking is not known, and `top` is then empty. `include=sessions` adds the session rows in `sessions`.
- `cost`: the model cost in USD and the model calls. `others`: the sessions of the project's other issues on the same hosts, each counted once, in the same window. Time they share with an issue that is not proved to be in the project is not counted, and `sessions_unknown`, `usd_unknown` and `tools_unknown` then say so beside the known numbers.
- `proofs`: the grader's two counts from the experiment's record in MLflow, each as a change over the window. The server never counts proofs itself. `points` is the point theorems (the record's `checked.points`). `functions` is the proved functions: `functions.proved` plus `functions.linked` at a reading whose `functions.judged` is 1, with the `end` reading's `linked` and `unmeasured` beside it. The function verdicts are judged against the team's contracts, which CI's checked counts do not include. Each reading of the record is one push: the recorder writes a push's counts and its revision at the push's time, and its not-graded mark where CI did not grade the push, beside the counts of the zero that a submission's fault scores, and where two pushes share one push time. A push whose grading saved no result, or that CI is still grading, has no reading. Each count gives `start`; `end`; `added`, which is `end` minus `start` and can be negative; `from` and `through`, their times; `covers_window`, true when it starts before the window; `total`; and `reason`. The counts take the pushes that the CI grades take (`grades`, below): `start` at the newest push in the 7 days before the window, or else, with no push in those 7 days, at the window's oldest graded push while the window holds two or more graded pushes; `end` at the window's newest push. A count is null with the reason, and no other push stands in, when an endpoint push's grade failed, CI is still grading it, its grading saved no result, the record holds no reading of it, or its reading does not hold the count. Each listed push is found in the record by its revision and its push time, so a commit pushed twice is two pushes. With two or more measures in `grades`, the count takes their pushes only while every measure names the same ones, and its reason says that the one count gives the change of at most one measure. While the CI grades cannot name the window's pushes (they are not read, the window's listing is refused or not complete, or the measures' listings name different pushes), the record's own readings give them: its newest reading in the 7 days before the window, or else the window's oldest reading while the window holds two or more, and the window's newest reading. A reading with the not-graded mark then gives no count, and the reason beside a known count says that failed grades and pushes still grading are not checked. Report a null count as unknown, never as 0 and never as merges. `per_proof`: for `points` and for `functions`, `total.parts.work` and `cost.usd`, each divided by that count's `added`, and null with the reason while `added` is not known or not positive, or while that total is not known. The reason beside a known `per_proof` number is the count's own reason, such as a window that runs past the record's last read.
- `merged_pulls`: the merges of the experiment's repositories, by day, with each merged pull request in `pulls`. A merge is not a proof.
- `grades`: the experiment's CI grades, with one entry in `grades.measures` for each measure. A measure's `runs` are the pushes in the window, each with its grade; `before` is the newest push in the 7 days before the window, and null with the reason when those days hold no push or when that push supplies no counts; `added` is the change in `build_functions` and `points` from `before` to the window's newest push, and `covers_window` is true when it starts at `before`. Only when those 7 days hold no push does `added` start at the window's oldest graded push; when they hold a push that supplies no counts, `added` is null and no other push stands in; `reason` says what the measure does not know. `runs` is null while the read cannot prove that the window's listing is complete, and an empty `runs` is a window with no push. `added` is null when the window's newest push has no grade or no graded push gives a start. `grades.reason` is the reason that holds for every measure; with no measure, it says why none was read. The scoped grade read follows these rules:
  - A push's grade is the saved result of its run's current grading attempt alone. A grading retry replaces it. A retry that only publishes keeps the original attempt's result.
  - An earlier attempt is history, never a fallback. When the current attempt saved no usable result, its `state` is unknown and its `reason` says why, such as `result_missing` or `grading_failed`: report that, not an earlier attempt's score and not 0.
  - When the read cannot prove which attempt saved a result, or one attempt gives two different results, that grade is unknown.
  - A push is in the window by the time of that exact push, not the launch, load or grading time. Missing or conflicting evidence makes the coverage incomplete, never zero runs.

  Until the scoped grade read `events.experiment_grade_facts_scoped` is deployed, every grade on the live store is unknown, and `grades.reason` and `sources.grades.reason` give that read's own reason. Report an unknown grade with its reason: not as 0, and not as a grade from another read.
- `record`: the run that the experiment records of itself in MLflow, as recorded: its `run_id`, its `run_name` (null when the run has no name), its `repository`, and each reading in the window. With no reading in the window, `readings` is empty and `reason` says why; report that as unknown, not as 0. Beside readings, `readings_unknown` says what they may miss, such as a window that runs past the record's last read. The answer reads the record from the server's last MLflow read, never from MLflow during your request. `record` is null, with the reason in `sources.record.reason`, only where the server reads no record.
- `sources`: for each source, when it was read and the publication it read. Report a source's age from its `published_at`. The prototype's publication is its read-model generation, so `sources.sessions` and `sources.calls` give that generation's `published_at` when the read used a published session hour of the window, and null with a reason when it did not.

Until the store shows its records of which sessions belong to the experiment complete through the window's end, each number that sums, counts or ranks the experiment's sessions is null with that reason: the counts, hours, time open, time split and tool time of `total` and of each role, `top` (with `top_unknown`), `cost`, `others` (except `hosts`), and the `work_ms` and `usd` of `per_proof`, whose reason is the membership reason followed by the count's own reason where the count has one. The reason names each host of the read's sessions whose transcripts are not loaded to the window's end; a host that holds only sessions the store does not show cannot be named. The session rows, `merged_pulls`, `proofs` and `grades` stand. In a comparison, each tool class of the session rows keeps its `tool_share` measure, with null numbers and that reason.

While the refresh could not read the store's session invalidations, `notes` holds "events.session_invalidations. Replica status unavailable. Results may be incomplete.". A missed invalidation means a session's rows may have changed after the read, so the hours, time open and time split of `total`, of each role and of each session row are null with that reason, and so are the comparison's part shares; each `per_proof` count's `work_ms`, which divides the time split's work, is null too. The session counts and `unmeasured` stand: they come from ties, which that source does not feed. While the store does not show its session invalidations ready, it cannot verify the saved tool time, so the tool time and model cost are null with "Tool time and model cost are unknown because the store could not verify the saved tool observation."

### The comparison

`GET /api/v2/activity/experiment-comparison` compares two selections, each an experiment over a window:

- `experiment` (required): the baseline, as `<KEY>/experiment:<id>` for a project's label (`ACME/experiment:exp-a`) or as an experiment ID (`exp-a`).
- `from` and `to` (required): the baseline's window.
- `compare_experiment`: the compared experiment, in the same form. It is the baseline's when absent.
- `compare_from` and `compare_to` (required): the compared window, of the same length as the baseline's.
- `change_at`: the time of a change. The baseline ends at or before it and the compared selection starts at or after it. With it, `form` is `before_after` and `compare_experiment` must be absent or the baseline's experiment. Without it, `form` is `two_selections`.

A `change_at` that breaks this order is not refused: the answer is 200 and every measure is `not_verifiable`, with the reason.

`selections` holds the baseline and the compared selection, each with its numbers and its 4 equal `periods`. `measures` has one entry for each measure: the proof rates `points_per_agent_hour`, `points_per_dollar`, `functions_per_agent_hour` and `functions_per_dollar`, the merge rate `merged_pulls_per_agent_hour` (merged pull requests per agent hour; a merged pull request is not a proof), `part_share:<part>` for each part, and `tool_share:<class>` and `role_share:<role>` for each tool class and role that a selection or period lists. Each entry gives `baseline`, `compared`, `difference` (compared minus baseline), `spread` and a `verdict`:

- `real`: for a share, the difference in issue-assigned shares, `issue_difference`, has an absolute value larger than `issue_threshold`; for the merge rate, `difference` has an absolute value larger than `spread_threshold`, the calibrated multiplier times `spread`. Report it with `false_alarm_rate` and `detection_rate`, the rates it was decided under. They are fractions, not percentages. Also report each entry of `unjudged_experiments`, a calibration experiment with its `judged_pairs` that the calibration could not judge: those rates do not cover it.
- `too_small_to_tell`: report that the comparison cannot tell, not that nothing changed.
- `not_verifiable`: report its `reason`. Each proof rate is always `not_verifiable`: no minimum sample of a grader count is measured, so its `reason` is "There is no measured minimum for grader counts.", or the reason of a change time that breaks the order. A measure whose calibration does not qualify is `not_verifiable` with the calibration's reason, and its `baseline`, `compared` and `difference` are still given.

`method` gives the rule and the smallest open hours that a time-split verdict needs. Do not use `method.margin`: each measure's `issue_threshold` or `spread_threshold` is the threshold in force.

### The window

Every experiment route takes the window `[from, to)`, and the comparison also `[compare_from, compare_to)`. A window includes its start, excludes its end, and is 7 days or less. Send each bound once, as an RFC 3339 time with seconds and an offset, such as `2026-12-26T19:30:00Z`. Write a `+` in an offset as `%2B`, as in `2026-12-26T21:30:00%2B02:00`, because a query string reads `+` as a space.

The collection and the item routes read a bound to the nanosecond. The comparison needs whole milliseconds in its four bounds and in `change_at`, because it cuts each selection into 4 exact periods. A bound that breaks a rule returns 400 `INVALID_QUERY`, and `detail` names the rule: a time without seconds or an offset, a nonzero fraction digit after the ninth, a leap second, a date that does not exist, a bound sent twice, a start that is not before the end, a window longer than 7 days, and on the comparison, a bound inside a millisecond or two windows of different lengths.

The `window` of a collection or item answer is the part of your window that the snapshot covers: report it, not the window you sent. When the snapshot covers none of it, `window` is the window you sent, the collection answers 200 with `window_not_covered`, and an item of a known experiment answers 200 with each count null and the snapshot's coverage as the reason. `proofs` and `record` are the exceptions: they come from the experiment's record in MLflow, not from the snapshot, so they stand, over the window you sent when the snapshot covers none of it and over the answer's `window` otherwise.

Each duration is the exact decimal of its whole nanoseconds, so `0.000001` is one nanosecond. A JSON reader holds it as a double, so a duration above about 99 days, such as a total over many sessions, can lose a nanosecond. The stored session spans, work and tool times are whole milliseconds, so a duration has a fraction only where a bound of its window or period falls inside a millisecond. Each `per_proof` count's `work_ms` is rounded down to a whole millisecond, and each USD value is rounded to 6 decimal places.

### Unknown numbers

A number that these routes do not know is null, never 0 and never left out, and a member beside it says why. Show that text where the number would be. The reason is in:

- a `*_unknown` member: `sessions_unknown`, `hours_unknown`, `open_ms_unknown`, `calls_unknown` for the call counts, `usd_unknown`, `tools_work_unknown` for each `work_ms` in `tools`, and `total_unknown`. `total_unknown` and a role's `sessions_unknown` are objects: show `detail`, and read `reason` as a code.
- a `*_reason` member: `work_ms_reason` and `usd_reason`; in a comparison selection or period, `points_reason`, `functions_reason` and `merges_reason`; and in a measure, `baseline_reason`, `compared_reason`, `spread_reason`, `false_alarm_rate_reason` and `detection_rate_reason`. A null `difference` has the reasons of the null `baseline` or `compared`.
- `parts_unknown`, which gives each null part of `parts` with its reason.
- `reason`, for an object whose numbers share one cause: `merged_pulls`, each count in `proofs`, `grades` and each source in `sources`.

A `not_verifiable` measure's `reason` says why it has no verdict, and its `issue_difference`, `issue_threshold` and `spread_threshold` can then be null.

A reason can also stand beside a known number, so report both. `tools_unknown` says that the tool list misses some or all sessions' calls, so a class that the list leaves out is not known to be 0. `parts_may_include` names a known part that may hold time the server could not place, with the reason. In a comparison selection or period, a `*_reason` beside a known number names a source read only up to a time before the window's end. Some nulls are not unknown numbers: the ID route's `label` does not apply, and a pull request's `number` is null when two pull requests share the merge commit. In a comparison measure, `spread_threshold` does not apply to a share or a proof rate, and `issue_difference` and `issue_threshold` do not apply to the merge rate, so they are always null there and have no reason.

### Refusals

A refusal is an RFC 9457 problem with `code` and `detail`, and for some refusals `key`, the query key at fault. Each operation in `GET /api/v2/openapi` lists every code it answers in `x-refusal-codes`, with the codes that every `/api/v2` route answers. Every 503 has `Retry-After`: wait that many seconds and send the request again. The codes particular to the experiment routes:

- 400 `INVALID_QUERY`: a query or path value breaks its rule, and `detail` names it. Change the request before you send it again. This includes the window rules above, a query string with a `;` or a `%` that starts no escape, a `{label}` that is not `experiment:<id>`, an ID that does not match `^[a-z][a-z0-9-]{1,29}$`, an `include` member other than `sessions`, a missing `experiment`, an `experiment`, `compare_experiment` or `change_at` sent twice, an `experiment` or `compare_experiment` of the wrong form, project key included, and a `change_at` with another experiment in `compare_experiment`.
- 400 `INVALID_LIMIT` or `INVALID_OFFSET`, from the collection: `limit` or `offset` is not one integer in its range.
- 400 `INVALID_PROJECT`, from the collection and the label route: `{key}` is not a project key, which is upper-case letters and digits, such as `ACME`.
- 404 `PROJECT_NOT_FOUND`, from the collection, the label route and the comparison: no issue in the current snapshot has that project. Check the key.
- 404 `NOT_FOUND`, from both item routes and the comparison: no session in the snapshot has the experiment ID, or the project's label, in any window. An experiment whose sessions are all outside your window answers 200. Its `total.sessions`, `total.unmeasured` and `total.hours` are 0 once the store shows its membership records complete, and null with the reason until then.
- 503 `MODEL_BUILDING`: Activity is preparing its first snapshot. 503 `MODEL_UNAVAILABLE`: a refresh failed before any snapshot was ready, and `detail` gives the reason. Both come before `PROJECT_NOT_FOUND` and `NOT_FOUND`, so neither means that the project or the experiment is missing.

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
