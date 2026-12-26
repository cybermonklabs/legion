---
title: Delivery
description: The Delivery page's timeline, each project's Delivery and Pipeline tabs, what each figure counts, and the routes an agent reads.
sidebar:
  order: 7
---

The **Delivery** page shows how work reaches production: a timeline of every merge, deploy and
failed run, read from the facts Dispatch stores from GitHub, under one window and set of filters.
Each project's page has **Delivery** and **Pipeline** tabs with the project's lead times and CI
numbers, which the telemetry store computes (see
[A project's Delivery and Pipeline tabs](#a-projects-delivery-and-pipeline-tabs)). Until the
deploy repository and its workflows are set in **Settings → Delivery timeline**, the Delivery page
shows that form instead.

## The window and filters

The page opens on the last 28 days. **Window**, in the page header, sets it: the last 7, 14, 28 or
84 days, or a custom range of whole days in UTC, both ends included. A preset rolls, so a link to
the last 7 days always shows the latest 7; a custom range keeps its dates. The page reads at most
84 days, and refuses a longer custom range, saying so. Changing the window clears a dragged
stretch.

The window, the search box, every filter (Repository, Parent agent, Session, Issue, Priority,
Component, Author, rework, and whether a pull request has deployed) and the list's sort are
written into the address, so a link shows the same figures to whoever opens it. Dragging across
the timeline narrows the timeline, the list and the count of pull requests to the stretch you
dragged over; the filters keep counting the whole window. **clear brush window** puts
the whole window back.

The **Priority** filter reads the priority that a pull request's Dispatch issue works at: its own,
or the one it inherits from the nearest issue above it that has one (see
[Priority](/legion/dispatch/issues-and-projects/#priority)). The list and the details show an
inherited priority with the issue it comes from, such as `ACME-2 · P0 · from ACME-1`.

## Live updates

An open Delivery page keeps itself current over one connection to Dispatch. A merge
or a deploy appears within seconds, without a reload. Nothing reads again on a timer: Dispatch
sends the page an update only when something it shows has changed, and each update carries only
what changed, such as the pull requests and runs that moved and the counts beside the filters. A
preset window keeps its end at the present, so a pull request or run
leaves the page at the moment it ages out of the window. A deploy shows once its production job
finishes, without waiting for the rest of its run.

Dispatch records merges and deploy runs from GitHub webhook deliveries.
The [redelivery sweep](/legion/dispatch/server/webhook-redelivery/) requests failed deliveries again while GitHub keeps them.
For a replayable merge, reopen or deploy-run delivery whose facts cannot be stored, intake normally retries a bounded number of times before saving the envelope for the five-minute reconcile to retry by pull request or run ID.
A merge of the deploy repository by a population author that has neither the `task` nor the `non-task` label is saved at once when only the label is missing.
If its head row or merged-head CI operation also fails, intake normally hands it back first, then saves it once only the label is missing or its retry budget is spent.
A replayable delivery error that reports a GitHub rate limit is saved at once, unless a failed merge-window write still requires a handback.
When merge-window handbacks reach their cap, intake parks the window event and separately saves any joined replayable timeline, head-row or CI failure, using the live handling context even if the message deadline expired.
A failed save is retried until twice the intake retry cap, except a data or integrity error stops retries at once.
If intake cannot save the envelope within those limits, it logs an error and acknowledges the delivery without its facts.
The reconcile retries an unlabeled merge until it has one of the labels, and stores it when the label is `non-task`.
For failures other than GitHub rate limits, reconcile increases the delay between saved-delivery attempts, up to an hour.
Rate-limited attempts wait twice the reconcile interval without increasing the failure count.
A failed saved delivery does not mark the reconcile failed.
Dispatch logs an error and stops retrying saved deliveries after 28 days.
The reconcile does not search for merges or list deploy runs.
With `DISPATCH_NATS_DISABLED=1`, Dispatch receives no deliveries, so it finds no new merges or deploy runs.
Dispatch does not count a merge delivery superseded by a reopen with a later GitHub `updated_at`, even if the reopen arrives first.

The page's freshness row says **Live** while the connection is open, with how long ago the last
change arrived. A source Dispatch reports as stale, or a failed reconcile, still shows
in red with its age and error. While the connection is lost the row reads **Reconnecting** in red,
with how long it has been lost; the page reconnects by itself and is sent only what changed while
it was away. A page away for more than a day reads its window once, whole. The whole verdict
follows a reconnect — which sources are stale, the last reconcile and its error, and how many pull
requests Dispatch can no longer fetch — so a failure that cleared or appeared while the page was
away shows at once rather than at its next full read.

## Grouping sessions

A pull request's **Parent agent** is the first agent session that wrote it, shown by the session's
title. One agent often runs as several sessions (it restarted, or it was resumed), and a session
group puts them back together: every pull request a member wrote first counts under the group's
name, in the Parent agent filter, the colours, the lanes, the list and the details.
The Session filter still lists each session on its own.

**Edit groups**, at the foot of the **Filter** panel, lists the window's sessions with their
titles and how many pull requests each wrote first. Select sessions and name them to make a group,
and rename a group, add the selected sessions to it, remove a member, or delete it. Groups are
shared: everyone who opens the page sees the same ones. A session can be in one group only, and
two groups cannot share a name. A group may take a session's title as its name only when it holds
every session with that title, so one name never means two things. A session that later takes a
group's name as its title, without joining it, shows with its id beside the title. Deleting a
group shows its sessions on their own again.

Colouring the merges by Parent agent adds **Own colour and lane**: the values you choose there each
get a colour of their own, and a lane of their own when swimlanes are on, and every other value
shares one **Other** colour and lane. With none chosen, the colours and lanes are as usual.

## The measures route

The Delivery page no longer shows the delivery measures. `GET /api/v2/delivery/measures` (see
[For agents](#for-agents)) still computes them from the facts Dispatch stores, by these
definitions, and judges each against its target: **met**, **missed**, or no data when the window
holds nothing to measure. Its `measures.daily` gives the per-day figures; a day the window only
partly covers is marked partial.

- **Deploy**: a run of the deploy workflow on `main` whose production job succeeded: a job named
  in **Production jobs** in **Settings → Delivery timeline** (a renamed job lists its old and new
  names) and, when **Production apply step** names a step, one whose step of that name succeeded
  too, so a run that stood down without applying is no deploy. A run counts on the day it started.
  Runs on other branches count in no figure.
- **Deploys a day**: deploys in the window divided by the window's length in days.
- **Lead time**: from a pull request's merge to the first deploy of its repository, recorded and
  deployed at or after the merge, whose commit holds the merge commit. Dispatch asks GitHub once
  for each pair of a deploy and a merge, and keeps the answer, so a pull request merged just before
  a deploy can read as waiting for up to a few reconcile passes. A rollback deploys no pull request
  again. A pull request merged before its repository's first recorded deploy reads deployed but
  counts no lead time, since Dispatch has no record of the deploy that shipped it first: the list
  leaves its **Lead time** empty and sorts it last, and its details say `not measured: merged
  before the first recorded deploy`. The route answers the median, the 90th percentile and the
  longest, and the time from the first commit and from opening the pull request.
- **Pull request open → merge**: the median and 90th percentile, over every pull request merged in
  the window.
- **Change failure rate**: confirmed failed changes over deploys and over pull requests. Only a
  flag the dora role holder has confirmed counts; pending flags are counted separately, as the rate
  if every one were confirmed. Until flags are recorded the rate is zero, and `flags_source` is
  `none`.
- **Time to restore**: the median time from a broken pull request's deploy to its fix's deploy,
  over confirmed flags.
- **Rework share**: pull requests whose title starts with `fix`, `revert` or `hotfix`, over all
  pull requests merged in the window.
- **Deploy runs reaching production**: runs that reached the production job, over runs that
  concluded success or failure. A cancelled run is not an attempt, and the route counts it apart.
- **P0 issues with no owner**: open issues that work at P0, by a priority of their own or one they
  inherit from an issue above them, with neither a claim nor a route, in every project. It follows
  neither the window nor the filters.

The filters narrow every figure drawn from pull requests: lead time, rework share and the per-pull
request failure rate. Deploys and runs follow the window alone, and a deploy counts as one that
shipped a pull request when it is, for at least one pull request, the first production deploy that
contains it, whenever that pull request merged and whatever the filters.

## The targets

| Figure | Target |
| --- | --- |
| Deploys a day | at least 20 |
| Change failure rate, per deploy | under 5% |
| Merge → production, for every change | under 45 minutes |
| Pull request open → merge, median | under 60 minutes |
| Deploy runs reaching production | at least 90% |
| P0 issues with no owner | 0 |

"Under" is met strictly below the target. "At least" is met at the target.

## For agents

`GET /api/v2/delivery/measures?from=<RFC 3339>&to=<RFC 3339>` answers these figures, the
targets, whether each is met, and the unowned P0 issues. It takes the timeline's parameters:
`from` and `to` (the last seven days when both are left out, at most 84 days apart), `q` for the
search, and any filter repeated for several values, such as `&repo=acme/widgets&priority=P0`. Any
signed-in person or agent token reads it. `GET /api/v2/delivery/timeline` carries the same
answer as its `measures` for its own window and filters, so an agent reading both needs only the
timeline. The routes and the page's live updates compute from the same stored facts with the same
code, so they agree. A project's Delivery and Pipeline tabs read other routes, whose numbers the
telemetry store computes, so they need not agree with these. `flags_source` says whether recorded
flags fed the change failure rate;
`none` means no flags are recorded yet. The delivery routes answer alike at the same paths under
the deprecated `/api/v1` until a deployment ends it
([The HTTP API](/legion/dispatch/running-dispatch/#the-http-api)).

`GET /ws/live` is the one websocket each browser tab keeps open for all of its live views.
A signed-in person's upgrade must carry a nonempty `web_build` query parameter; otherwise Dispatch refuses it before upgrading with HTTP 400 `WEB_BUILD_REQUIRED`.
The browser supplies its build; a signed-in probe may use `web_build=dev`.
The shared agent bearer, personal `dsp_` tokens, broker-issued DPoP session tokens and Kubernetes service tokens do not need that parameter.
Browser cookies are not exempt.
Only a person may subscribe to an agent conversation.
Every client message is one JSON object:

```json
{"type":"subscribe","sub":"<client id>","view":{"kind":"timeline","window":{"preset":28},"query":""}}
```

`sub` identifies that subscription in every response. `unsubscribe` with the same `sub` ends it.
A delivery view is `timeline` or `measures` with its window and GET-route query, or `pipeline`
with optional `at`; it may resume with `{"seq":"…","revs":{…}}`. An event-feed view is
`{"kind":"events"}` and resumes with `{"since":"<event id>"}`. An agent view is
`{"kind":"agent","session_id":"<uuid>"}` and never has a resume. A resume of the wrong shape, or
a resume that carries a member its view does not take, is an `INVALID_FRAME` error. Any other
member a frame does not declare is ignored, so a page of a newer build can reach this build.

Dispatch answers a delivery view with:

- a `snapshot`: the matching GET route's body for the window resolved now, the change it reflects
  (`seq`), when that change was recorded (`changed_at`), and a revision for every key it holds;
- then only `delta` frames: the pull requests, runs and session groups that changed (`items`,
  each list's `upsert` and the ids it `remove`s), the map entries and counts that changed (`maps`
  and `counts`, null for a key that left), and the fields replaced whole (`set`, which carries
  `window` whenever it moved, never alone);
- `freshness`, the whole freshness verdict - the `freshness` object the snapshot carries (the last
  event, the last reconcile, its error and how many pull requests cannot be fetched) and the
  `stale` source list - sent right after a subscription's first answer when Dispatch
  holds one, so a socket opened or resumed after the verdict changed still gets it, and to every
  subscriber whenever it changes;
- `error`, with the code the matching GET route would answer (`INVALID_QUERY`,
  `DELIVERY_NOT_CONFIGURED`) or `INVALID_FRAME`; and
- `heartbeat`, every 15 seconds. While nothing the view shows changes, the heartbeat is the only
  frame sent.

An events subscription first receives `events_start` with the decimal id it starts after and
`replay_complete`, then `event` frames with their id and event. A page that has no cursor adopts
`events_start.since`, so the next subscription resumes without a gap. `replay_complete` is true
when the subscription resumed from an id at or below the log's head: Dispatch replays every event
after it, so the page refreshes only what those events change. It is false with no resume, and for
a resume above the head (a log that was reset), whose replay cannot cover the gap: then the page
refreshes everything it holds but the per-source question-map bindings, the
`GET /api/v1/references/questions` read of an ask, a comment or a message, which says only which
document a text no read named belongs to. The map of each shown document is refreshed, and so are
the reader-specific reads that name each text's document (`question_document`), the comment, ask
and message lists among them; a change of project access, whose own refresh names every
question-map read, still reaches each binding. An agent subscription receives `agent` frames
whose `event` is `responder`, `replay`, or `frame`; their `data` is the session's JSON. Either kind
may receive `ended` with `behind` or `dropped`; subscribe that view again at once. An events view
that ends with no `events_start` since it was sent is one Dispatch could not start, which it ends a
second after each subscription while its database does not answer: subscribe it again after a
backoff from 1 s, doubling up to 30 s, as after an events `error`, and refresh what the page holds
once, at the next `events_start`, unless that start says its replay is complete. An agent refusal
is terminal for that view (`OAUTH_SCOPE_REQUIRED`, `SESSION_ID_INPUT`, or `STREAM_UNAVAILABLE`).

A client that reconnects subscribes a delivery view again with `"resume": {"seq", "revs"}`, the
last change it applied and the revisions it holds, and is sent a delta of what changed since; a
resume from before the day of changes Dispatch keeps is answered with a snapshot.

Reconnect every subscription when the socket closes. A 4001 `max age` close is routine: Dispatch
chooses an age in [30, 60) minutes, and the page reconnects at once without refreshing. Dispatch
closes every socket with code 1012 when it restarts, and the page reconnects after a random wait of
under two seconds, so the pages one restart closed do not all reach the next server at the same
moment, and resumes; the `events_start` that follows decides what the page refreshes, as above. A
1008 close means the caller no longer resolves; re-check sign-in before retrying. A 1013 full-queue
close, 1009 oversized frame, 1011 internal error, or an ordinary connection loss backs off and
resumes. The page may close a silent socket with 4000 before it opens its replacement.

`packages/dispatch/e2e/delivery-live-probe.ts` is the way to watch one delivery subscription from
a checkout:

```sh
cd packages/dispatch
bun e2e/delivery-live-probe.ts --url <dispatch> --token-file <file> \
  --view '{"kind":"timeline","window":{"preset":28},"query":""}' --minutes 10 --compare
```

It subscribes under the token in the file, writes one JSON line per frame (`at`, `type`, `bytes`,
and the pull requests, runs, map keys, counts and `set` fields the frame carries), applies each
frame as the page does, and reconnects and resumes as the page does. It writes an `open` line each
time a connection it holds opens and a `close` line each time one it holds closes, whether
Dispatch closed it or the probe replaced it as silent; the one it holds when the watch ends, open
or not, is let go and closed with no close line. A close line carries `wait_ms`: the wait in
milliseconds the probe computed before it would open again, or `null` where it answers that close
with no timer, which is the rotation close it answers at once, the silent socket it replaces at
once, and a first connection Dispatch refused. `--minutes` counts from the
moment its socket first opens. Before that, the first connection has `--open-within <seconds>` to
open; without that flag it has the page's silence rule, `LIVE_SOCKET_SILENT_MS` (45 s). If that
first connection does not open by then, or is refused, the probe ends with exit 1; a later
connection that is refused or does not open is dialled again, as the page does. When `--minutes`
is up, the probe writes an `end` line, `{ at, type: "end" }`; a signal, a refusal or a failure
writes none. When the time is up, `--compare` reads the GET routes for the last window it applied
and writes, for each, whether the pull request ids, run ids and every measure equal what it holds;
it exits 1 when one does not, when no snapshot arrived to compare, or when a read receives nothing
for `--read-within <seconds>`, a time that starts over as each piece of the answer arrives; without
that flag a read has the page's own request deadline, `REQUEST_DEADLINE_MS` (30 s).
`--body-file <file>` writes the body it holds.
`--reconnect-spread-ms <n>` sets the window the probe's first reconnect attempt's wait is drawn
from, uniformly in [0, n), in place of the page's own `RECONNECT_SPREAD_MS` of two seconds; a
later attempt keeps the page's backoff whatever it is set to.
A value above a timer's longest wait, 2147483647 ms, is refused, because the runtime clamps such
a delay to 1 ms and the probe would reopen at once: the opposite of what the option says. That
reason rests on a measurement of the runtime rather than on a row or a code reading: on Bun
1.4.4, `setTimeout` at 2147483648 ms warned `Timeout duration was set to 1` and fired after
118 ms, measured by the tester of dispatch://INFRA-1571 under six busy loops on two CPUs. That
delay is the scheduler's, not the clamp's: the same call fired after 71-110 ms in five more runs
under that load and after 28-42 ms in three idle runs, against the 24.9 days the delay asked for.
A negative value is refused, and so is one that is not a number, and a blank or whitespace one,
which `Number` would otherwise read as a spread of zero. Each of these is a usage error: the
probe writes `--reconnect-spread-ms is a number of milliseconds from 0 to 2147483647, not`
followed by the value it was given, then the usage line, and exits 2 without connecting to
Dispatch. Of what this section says of the probe's lines and of `--reconnect-spread-ms`, these
rest on a reading of the probe's code alone, because no row of its test drives or reads them:
that a frame's line carries `at`; what it says of the silent
socket; that an `open` line comes only for a connection the probe still holds; that the connection
held when the watch ends writes no close line when it had not yet opened; that a negative value
and one that is not a number are refused; and the usage error's text after
`--reconnect-spread-ms`.

A session group's Parent agent value is `group:<id>`, so a rename keeps every filter and link that
names it; the timeline's `session_groups` lists every group with its name and sessions, beside
`session_titles` and `session_pr_counts` for the window's sessions. `POST
/api/v2/session-groups` (`{name, sessions}`) makes a group, `PATCH
/api/v2/session-groups/{id}` (`{name?, add?, remove?}`) changes one, and `DELETE` removes it; a
`PATCH` or `DELETE` whose id names no group answers `404 SESSION_GROUP_NOT_FOUND`. `/api/v1`
serves them as `/api/v1/delivery/session-groups` until it ends, where such an id answers
`404 NOT_FOUND` and one that is not a UUID `400 SESSION_GROUP_ID_INPUT`. Any signed-in person or
agent token may write them. A session another group holds is `409
SESSION_IN_GROUP`, a name another group has `409 SESSION_GROUP_NAME_TAKEN`, and a name that is the
title of a session outside the group `409 SESSION_GROUP_NAME_IS_SESSION_TITLE`, each naming what it
refers to. The [HTTP API reference](/legion/dispatch/reference/api/) lists them with every other
route.

## A project's Delivery and Pipeline tabs

Each project's page has a **Delivery** tab (`/projects/<KEY>/delivery`) and a **Pipeline** tab
(`/projects/<KEY>/pipeline`). Their numbers come from the telemetry store's views, which compute
every count, rate and percentile; Dispatch and the page show each number as the store answers
it and compute none. A shown tab reads its numbers again every minute. Where Dispatch has no
telemetry reader (`DISPATCH_CLICKHOUSE_URL` or `DISPATCH_CLICKHOUSE_READ_USER` unset), each tab
says `telemetry not configured` where its numbers would be; a read the store failed shows the
failure in their place.

The **Delivery** tab covers a window, the last 7 days at first, chosen as on the Delivery page
(at most 84 days). Its tables are:

- **Lead times**: the pull requests credited to the project's issues that merged in the window,
  from opening to merge: how many merged, and the median, 90th percentile and longest minutes, for
  the whole window and for each merge day (`events.project_lead_times`).
- **CI runs**: the workflow runs of the project's repositories that started in the window, for
  each repository, workflow and event: the completed runs, how many succeeded, failed and were
  cancelled, the success rate (success over success plus failure) and the median and 90th
  percentile minutes from a run's start to its end, over the runs that succeeded or failed
  (`events.project_ci_runs`).

The **Pipeline** tab covers the seven UTC days ending today:

- **CI runs**, as on the Delivery tab, for the seven days and for each day a run started on.
- **Slowest jobs**: the five jobs with the highest median minutes over the seven days
  (`events.project_ci_jobs`).
- **Failing jobs**: the jobs that failed in runs that completed in the last 24 hours, most
  failures first, each with a link to the run of its latest failure.
- **Lead times**, as on the Delivery tab, for the seven days and for each merge day.

A failure counts a `failure`, `timed_out` or `startup_failure` conclusion, and a cancelled run or
job counts apart from both.

For agents, `GET /api/v2/projects/{key}/delivery?from=<RFC 3339>&to=<RFC 3339>` and
`GET /api/v2/projects/{key}/pipeline?at=<RFC 3339>` answer the tabs' numbers as the views' rows,
beside a `telemetry` member whose `state` is `configured`, `not_configured` or `failed` and whose
`note` is the words the tab shows in their place. `at` names the day the seven days end on and the
moment the failing jobs look back from; left out, it is now. A person or token that does not see
the project is answered `404 PROJECT_NOT_FOUND`, as for a project that does not exist.

The global Pipeline page is gone. `GET /api/v2/delivery/pipeline` still answers the numbers it
showed, which Dispatch computes from the facts it stores; its optional `at` works as above.

## Merge window

The merge window posts a `merge-window` check at the head of each open pull request it judges.
A merge that would add a conflict to a ready pull request of higher delivery rank must wait.
For priority outside the queue, a pull request must not belong to an issue in Backlog.
A standing review must approve its current head, or an earlier commit from which only verified merges of the default branch lead to the head.
See [the merge-window check](/legion/dispatch/server/merge-window/#the-merge-window-check-run) for approved reviews, trusted approval checks, and queue protection.
The window reads the same delivery-rank order as `POST /api/v2/delivery-rank` in the [HTTP API reference](/legion/dispatch/reference/api/).

An issue's own rank is its board rank compared as bytes, the smaller higher, then its creation
time, the earlier higher, then its key compared as bytes. Its delivery rank is the highest of its
own rank and the own rank of each issue it blocks through unfinished `blocked_by` links, in any
project and down a whole chain of them, where a link is unfinished while neither of its issues is
`done`. A hold compares delivery ranks alone, so two pull requests whose issues share a delivery
rank, such as an unfinished prerequisite and an issue it blocks, or two prerequisites of one
issue, hold nothing for each other. Their issues' own ranks order them only where the window puts
pull requests in a sequence: the order in which the queue cap gives places, and the order in which
verdicts post. No priority and no project orders them, and no project has a setting the window
reads. A pull request with no issue ranks lowest.

The rank of an issue whose dependency closure holds more than 5,000 issues or a cycle is a fact
not read, and so is the rank of every issue when the pull requests the pass judges name more than
2,000 issues. The window gives no new success on a fact it did not read.

A pass runs once at start, after each write of the window's facts, and after each event commit.
An issue status change can change whether a pull request has priority, even when its board rank stays the same.
Two passes run two seconds apart at least, and one runs five minutes after the last at most.

A shared head is judged at its ready pull requests of highest delivery rank.
If several share that rank, the head is held only when every one of them is held.

The check of a lower layer also serves the whole stack, so it is judged at the higher of its own rank and the ranks of the ready layers above it.
Only an eligible upper layer can give the lower layer priority to hold other work.
Each completed pass stores the lending it computed in
`merge_window_stack_lending`, in the same transaction that records the repository's completed
input, replacing the repository's rows with every eligible ready upper layer that lends to each
open lower pull request. A row names the lower layer's pull request and issue, the lender's pull
request and issue, the lender's stack number and trunk as the pass read them, and the pass's
completion time. A pull request with no issue, or whose rank the pass did not read, is in no row,
and an upper layer of the lower layer's own issue lends that issue nothing a row names.
`POST /api/v2/delivery-rank` answers those rows as `stack_lending`, as old as the pass that stored
them, and sends no GitHub request: it selects one readable lender for each lower pull request by
the caller's effective rank, with unreadable issues absent even from transitive rank inputs, and
ties equal ranks to the lower lender pull-request number. An incomplete pass preserves the last
completed pass's rows, and a failed completion write rolls back both the lending and the completed
input, leaves the input incomplete, and runs again after the pass backoff. The version of the
verdict rules (`verdictRules`) counts the write, so the release that adds it judges each repository
once and stores its lending, whatever the repository's input.

A configured queue cap orders pull requests only while the base branch requires `merge-window`.
The pull requests ready for priority take places first: highest delivery rank, then highest own issue rank.
At equal rank, the earlier [recorded readiness time](/legion/dispatch/server/merge-window/#the-merge-window-check-run) goes first, with an unknown time last.
The lower pull request number breaks a tie.
Other pull requests take places only after every pull request ready for priority has one.
Verdicts post in `CompareRank`'s order: each head at the highest effective rank of its
pull requests, then the repository's name and the head.

The check run's summary has one line for each pull request at the head, with its rank and its
readiness. A rank reads `<KEY> at board rank <rank>`, then, where the issue inherits a higher rank,
`, inheriting the rank of <KEY> at board rank <rank>, which waits on it through blocked_by`, and,
for a layer that counts at the rank of a ready layer above it, `, at the rank of #<n> above it`.
GitHub shows the run to every reader of the repository, so it names nothing of an issue of a
private project, neither its key nor its board rank, the pull request's own issue included, which a
rank writes as `an issue of a private project`; where the issue a rank is inherited from is of a
private project, the line reads `, inheriting a higher rank from an unfinished issue that waits on
it through blocked_by`. On a public repository, as the reconcile's last read of the repository
found it (or where no read recorded it), a pull request whose own issue is of a private project and
one with no Dispatch issue both read `no public Dispatch issue`, the same text for both. The
pass's log line, which only operators read, names each issue and its board rank either way.
