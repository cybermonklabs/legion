---
title: Delivery
description: The Delivery page's timeline and measures, the Pipeline page's step timings, what each figure counts, the targets, and the routes an agent reads.
sidebar:
  order: 7
---

The **Delivery** page shows how work reaches production. A timeline of every merge, deploy and
failed run sits under a panel of delivery measures. Both read the facts Dispatch stores from
GitHub, and both follow the same window and filters. The **Pipeline** page beside it shows how
long each step of CI and the deploy takes, day by day. Until the deploy repository and its
workflows are set in **Settings → Delivery timeline**, the Delivery page shows that form instead.

![The Delivery page's measures panel: six target cards over a strip of headline numbers](/legion/media/dispatch/delivery-measures.png)

## The window and filters

The page opens on the last 28 days. **Window**, in the page header, sets it: the last 7, 14, 28 or
84 days, or a custom range of whole days in UTC, both ends included. A preset rolls, so a link to
the last 7 days always shows the latest 7; a custom range keeps its dates. The page reads at most
84 days, and refuses a longer custom range, saying so. Changing the window clears a dragged
stretch.

The window, the search box, every filter (Repository, Parent agent, Session, Issue, Priority,
Component, Author, rework, and whether a pull request has deployed) and the list's sort are
written into the address, so a link shows the same figures to whoever opens it. Dragging across
the timeline narrows the timeline, the list, the count of pull requests and the measures to the
stretch you dragged over; the filters keep counting the whole window. **clear brush window** puts
the whole window back.

The **Priority** filter reads the priority that a pull request's Dispatch issue works at: its own,
or the one it inherits from the nearest issue above it that has one (see
[Priority](/legion/dispatch/issues-and-projects/#priority)). The list and the details show an
inherited priority with the issue it comes from, such as `ACME-2 · P0 · from ACME-1`.

## Live updates

An open Delivery or Pipeline page keeps itself current over one connection to Dispatch. A merge
or a deploy appears within seconds, without a reload. Nothing reads again on a timer: Dispatch
sends the page an update only when something it shows has changed, and each update carries only
what changed, such as the pull requests and runs that moved, the counts beside the filters and
the measures' new numbers. A preset window keeps its end at the present, so a pull request or run
leaves the page at the moment it ages out of the window. A deploy shows once its production job
finishes, without waiting for the rest of its run.

Each page's freshness row says **Live** while the connection is open, with how long ago the last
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
name, in the Parent agent filter, the colours, the lanes, the list, the details and the measures.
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

## The measures

Six cards across the top each judge one figure against its target: **met**, **missed**, or **no
data** when the window holds nothing to measure. Below them, one line carries the headline numbers.
**Definitions & alternatives** opens the other definitions of each figure and a per-day table,
newest day first; a day the window only partly covers is marked partial.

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
  before the first recorded deploy`. The cards show the median and the longest; the fold adds the
  90th percentile and the time from the first commit and from opening the pull request.
- **Pull request open → merge**: the median and 90th percentile, over every pull request merged in
  the window.
- **Change failure rate**: confirmed failed changes over deploys (and, in the fold, over pull
  requests). Only a flag the dora role holder has confirmed counts; pending flags are shown
  separately, as the rate if every one were confirmed. Until flags are recorded the card says so,
  and the rate is zero.
- **Time to restore**: the median time from a broken pull request's deploy to its fix's deploy,
  over confirmed flags.
- **Rework share**: pull requests whose title starts with `fix`, `revert` or `hotfix`, over all
  pull requests merged in the window.
- **Deploy runs reaching production**: runs that reached the production job, over runs that
  concluded success or failure. A cancelled run is not an attempt, and the card counts it apart.
- **P0 issues with no owner**: open issues that work at P0, by a priority of their own or one they
  inherit from an issue above them, with neither a claim nor a route, in every project. It follows
  neither the window nor the filters, and each issue on the card links to it.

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

`GET /api/v2/delivery/measures?from=<RFC 3339>&to=<RFC 3339>` answers the same figures, the
targets, whether each is met, and the unowned P0 issues. It takes the timeline's parameters:
`from` and `to` (the last seven days when both are left out, at most 84 days apart), `q` for the
search, and any filter repeated for several values, such as `&repo=acme/widgets&priority=P0`. Any
signed-in person or agent token reads it. `GET /api/v2/delivery/timeline` carries the same
answer as its `measures` for its own window and filters, so an agent reading both needs only the
timeline. The routes and the page's live updates compute from the same stored facts with the same
code, so they agree. `flags_source` says whether recorded flags fed the change failure rate;
`none` means no flags are recorded yet. The delivery routes answer alike at the same paths under
the deprecated `/api/v1` until a deployment ends it
([The HTTP API](/legion/dispatch/running-dispatch/#the-http-api)).

`GET /ws/live` is the one websocket each browser tab keeps open for all of its live views.
A signed-in person's upgrade must carry a nonempty `web_build` query parameter; otherwise Dispatch refuses it before upgrading with HTTP 400 `WEB_BUILD_REQUIRED`.
The browser supplies its build; a signed-in probe may use `web_build=dev`.
The shared agent bearer, personal `dsp_` tokens, broker-issued DPoP session tokens and Kubernetes service tokens do not need that parameter.
Browser cookies are not exempt.
Only a person may subscribe to an agent conversation, a `credential_requests` view or an `inbox` view, and any caller that may open the socket may subscribe to an `agents` view.
Every client message is one JSON object:

```json
{"type":"subscribe","sub":"<client id>","view":{"kind":"timeline","window":{"preset":28},"query":""}}
```

`sub` identifies that subscription in every response.
`unsubscribe` with the same `sub` ends it.
A delivery view is `timeline` or `measures` with its window and GET-route query, or `pipeline` with optional `at`; it may resume with `{"seq":"…","revs":{…}}`.
A list view is `{"kind":"agents","query":"id=…&role=…"}` or `{"kind":"agents","all":true}`, either with `"seen":true` or without, `{"kind":"credential_requests"}` or `{"kind":"inbox"}`, and resumes as a delivery view does.
An event-feed view is `{"kind":"events"}` and resumes with `{"since":"<event id>"}`.
An agent view is `{"kind":"agent","session_id":"<uuid>"}` and never has a resume.
A delivery or event-feed view's resume of the wrong shape, or one that carries a member its view does not take, is an `INVALID_FRAME` error.
A list view's resume is never refused: a member it does not declare is ignored, and one Dispatch cannot use (a `seq` that is no decimal of at least 1, or revisions that are not each 16 lowercase hex digits) is answered with a new snapshot of that view alone.
Any other member a frame does not declare is ignored, so a page of a newer build can reach this build.
A list view is the exception: one that names a member its kind does not read, whatever the member's value, is an `INVALID_FRAME` error naming it.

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
refreshes everything it holds. An agent subscription receives `agent` frames whose `event` is
`responder`, `replay`, or `frame`; their `data` is the session's JSON. Either kind may receive
`ended` with `behind` or `dropped`; subscribe that view again at once. An events view that ends
with no `events_start` since it was sent is one Dispatch could not start, which it ends a second
after each subscription while its database does not answer: subscribe it again after a backoff
from 1 s, doubling up to 30 s, as after an events `error`, and refresh what the page holds once, at
the next `events_start`, unless that start says its replay is complete. An agent refusal is
terminal for that view (`OAUTH_SCOPE_REQUIRED`, `SESSION_ID_INPUT`, or `STREAM_UNAVAILABLE`).

A client that reconnects subscribes a delivery view again with `"resume": {"seq", "revs"}`, the
last change it applied and the revisions it holds, and is sent a delta of what changed since; a
resume from before the day of changes Dispatch keeps is answered with a snapshot.

A list view is one reader's own list, kept current for that reader alone: `agents`, the states of the sessions and roles a page draws as `GET /api/v1/agents/states` answers them, or of every session; `credential_requests`, the reader's credential requests as `GET /api/v1/credential-requests?approver=me` answers them; and `inbox`, the Inbox as `GET /api/v1/inbox` answers it to the browser, display trees included.
A `credential_requests` or `inbox` view names its kind and nothing else, and a credential without the `person` scope is refused with `OAUTH_SCOPE_REQUIRED`.
An `agents` view needs no person scope and names its scope: `query`, the states read's own query string (`id` and `role`, each repeated, 1 to 100 values in all), which is refused as that read refuses it, with its code and message (`INVALID_QUERY`, `INVALID_LIMIT`, `INVALID_OFFSET` or `QUERY_KEY_UNKNOWN`, naming the parameter), or `all`, every session; it may add `seen`.
One that names both or neither, or any other member, is refused with `INVALID_FRAME`.
Dispatch answers it with the same `snapshot` and `delta` frames, whose `changed_at` is null.
An `agents` body is `agents`, the state rows keyed by `session_id` in session id order (at most 5,000 for a view of every session), `total`, `complete`, false when the access rule withheld a session of the view's scope, and `listener`: `answered`, or `refilling` or `unreachable`, when the rows are those of the listener's last answer that held a list.
With `seen` it also holds four maps by session id, for the sessions of its rows alone: `last_seen` (epoch milliseconds), `last_activity`, `open_asks` and `tmux_place`, which with the rows build the full rows of `GET /api/v1/agents`; a heartbeat sends one `last_seen` entry and no row, and a view without `seen` nothing.
A `credential_requests` body is `pending`, at most 200 rows keyed by `record_id`, `total`, and `broker`: `answered`, `unavailable` when the broker's last read failed and the rows are those of the read before, or `none` for a Dispatch with no broker, whose `pending` is null.
An `inbox` body is `asks`, at most 500 rows keyed by `id`, and `total`.
`total` counts every row, those past the bound included, and a snapshot holds a revision for each row by its key.
A delta carries the rows that changed, whole, under the list's name, the keys of the rows that left, and each map entry that moved, null for one that left.
A list view's `seq` counts its subscription's frames: 1 at the snapshot, then one more at each delta, so each delta follows the frame before it.
A client that reconnects resumes it with `"resume": {"seq", "revs"}` on any server and is sent exactly one delta, at its `seq` plus one, even when nothing changed; a resume Dispatch cannot read is answered with a new snapshot of that view alone.
A list view whose reader's access Dispatch cannot read again receives `ended` with `dropped`; subscribe it again at once with its resume.
A page that moves an `agents` view to another set of sessions subscribes a new `sub` with the resume of what it holds, and is sent one delta: the rows that came or changed and the keys of the rows that left.
A join, a leave, a state's move or a new role holder reaches an `agents` view within 10 seconds, and an ask, an issue's close or reopen, or a session's event moves a `seen` view's `open_asks` or `last_activity` entry within 5; a request's arrival, its expiry or a decision on the broker's own page reaches a `credential_requests` view within 20 seconds, and a decision or a dismissal through Dispatch within 3; a write that moves an Inbox row reaches an `inbox` view within 5 seconds.

Reconnect every subscription when the socket closes. A 4001 `max age` close is routine: Dispatch
chooses an age in [30, 60) minutes, and the page reconnects at once without refreshing. Dispatch
closes every socket with code 1012 when it restarts, and the page reconnects after a random wait of
under two seconds, so the pages one restart closed do not all reach the next server at the same
moment, and resumes; the `events_start` that follows decides what the page refreshes, as above. A
1008 close means the caller no longer resolves; re-check sign-in before retrying. A 1013 full-queue
close, 1009 oversized frame, 1011 internal error, or an ordinary connection loss backs off and
resumes. The page may close a silent socket with 4000 before it opens its replacement.

`packages/dispatch/e2e/delivery-live-probe.ts` is the way to watch one delivery or list subscription from a checkout:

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

The probe watches a list view as well:

```sh
bun e2e/delivery-live-probe.ts --url <dispatch> --token-file <file> \
  --view '{"kind":"inbox"}' --minutes 10 --compare
```

Each frame's line carries its `seq`, and a list view's line carries its list, `agents`, `pending` or `asks`: a snapshot's count of rows, or a delta's `upsert` and `remove`, each row by its key (`session_id` for a session, `record_id` for a credential request, `id` for an ask).
The probe fails with exit 1 at a list view's delta whose `seq` is not one more than the frame before it, and at a refusal of the view that waiting cannot change: `INVALID_FRAME`, `INVALID_QUERY`, `INVALID_LIMIT`, `INVALID_OFFSET`, `QUERY_KEY_UNKNOWN` or `OAUTH_SCOPE_REQUIRED`.
For a `credential_requests` or `inbox` view, `--compare` reads `GET /api/v1/credential-requests?approver=me`, or `GET /api/v1/inbox` with `Dispatch-Trees: 1` as the browser sends it, and writes `rows`: the keys only the route holds (`missing`) and only the body holds (`extra`), and in `differ`, `total` where the counts differ, the list's name where the rows both hold stand in another order, and the path of each value that differs in a row both hold, such as `asks[<id>].question`.
It compares the route's first rows up to the kind's bound, 200 credential requests or 500 asks, whatever the body holds, so a body that holds fewer misses the rest.
The credential requests are compared in the view's order, pending before expired and each newest first, since the route answers them in the broker's.
An `agents` view is compared while its socket stays open: once `--minutes` is up, the probe reads `GET /api/v1/agents` for a view of every session, or the states read of a scoped view's query, every 2 s for up to 60 s, and writes `agents`: how many reads it made, how many items passed, and each item that failed or is UNKNOWN.
An item is a session id's presence or a field of a session both hold; it passes once body and route agree on it, and fails once the route's answer for it has stood 15 s while the body differs.
An item still without a verdict at the end, and an id the route holds that a body whose `complete` is false lacks, is UNKNOWN: stderr names it, and it fails nothing.
A view of every session is compared with the route's first 5,000 sessions by session id, the rows it can hold; where its body is not complete and holds all 5,000, with the route's sessions up to the body's last session id.
Of these, the `extra` keys and the `total` and order entries of `differ` when they report a difference rest on a reading of the probe's code alone, because no row of its test drives them.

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

## Pipeline

The **Pipeline** page (`/pipeline`, **Pipeline** in the sidebar under **Delivery**) shows how
long each step between a pull request and production takes, and how often it succeeds, over the
last seven UTC days. Today is the last day, drawn faded because it is not over. The page follows
neither the Delivery page's window nor its filters. It updates itself live, as the Delivery page
does, and a deploy card moves as soon as the deploy job it times finishes. A pull request's CI run
reaches the **PR CI** card and its two tables only when the five-minute reconcile records it,
since Envoy relays no event for a workflow run of a pull request.

![The Pipeline page: six timing cards over the slowest-jobs and failing-jobs tables](/legion/media/dispatch/pipeline.png)

Each run counts on the day it started, and each job on its run's day. Only a result that ended in
success or failure is timed; a timed-out result is a failure. A cancelled run or job is counted
beside the timed ones and kept out of the success rate, and anything else (skipped, still
running) is not counted at all. Success is success over success plus failure. Times are wall
clock; a step's median and 90th percentile are rounded to a tenth of a minute.

- **PR CI**: runs of the pull-request checks workflow on a pull request (GitHub's
  `pull_request` event; merge-queue runs are not counted), from the run's start to its
  completion.
- **Staging end-to-end gate**, **Deploy to staging** and **Deploy to production**: the deploy
  workflow's jobs named in **Settings → Delivery timeline**, in its push runs on `main`. The
  production card follows every listed production job name. A run started by hand, or on another
  branch, is not counted. The first two are optional settings; a pipeline that names neither has no
  such card.
- **Merge to production**: the delivery lead time, by the day each pull request merged. A pull
  request still waiting has none yet, and one merged before its repository's first recorded deploy
  has none. It is judged on the seven days' longest change: the target is under 45 minutes for
  every change.
- **PR open to merge**: every merged pull request, deployed or not, by the day it merged. It is
  judged on the seven days' median: the target is a median under 60 minutes.

**PR CI: slowest jobs** ranks the checks workflow's jobs by their seven-day median, slowest first,
and shows five. A job needs 50 timed results in the seven days to be ranked, so a rarely run job
cannot top the table on a handful of results. Only jobs of runs that ended in success or failure
are counted.

**PR CI: jobs that failed in the last 24 hours** lists every job that failed in a run completed in
the last day, most failures first, with how many of its results there failed and a link to the run
of its latest failure. A cancelled run's jobs are not counted, and neither is the roll-up job
named in **Settings → Delivery timeline**, which only reports the other jobs' result and fails
whenever any of them does, nor a notification or guard step.

For agents, `GET /api/v2/delivery/pipeline` answers the same numbers. Its optional `at`
(RFC 3339) names the day the seven days end on and the moment the failing jobs look back from;
left out, it is now. Any signed-in person or agent token reads it.
