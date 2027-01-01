---
title: Delivery
description: What Dispatch records of merges and deploys, the live socket, and the merge window.
sidebar:
  order: 7
---

Dispatch records how work reaches production: every merge, deploy and failed run, kept from what
GitHub reports.
It keeps this record only in a deployment that has stored delivery settings.
They name the deploy repository, its workflows, its production jobs, and whose merged pull requests count.
No page and no `dispatch config` setting shows or changes them.
Dispatch has no page that shows this record. An old `/delivery` address opens the Inbox, and an old
`/projects/<KEY>/delivery` or `/projects/<KEY>/pipeline` address opens the project's **Issues** tab.

## What Dispatch records

Dispatch records merges and deploy runs from GitHub webhook deliveries.
The [redelivery sweep](/legion/dispatch/server/webhook-redelivery/) requests failed deliveries again while GitHub keeps them.
A delivery whose facts cannot be stored goes back to NATS, or is kept in the database, as [the rule of the GitHub intake](/legion/dispatch/server/background-loops/#the-github-intake) says.
The five-minute reconcile does the work of each kept delivery: a pull request's event, a push, a settlement of a pull request's checks, or a deploy run.
Only a deploy run and a merge's row of this record need the settings, so without settings the reconcile does the rest, and a kept deploy run waits.
While the settings cannot be read, or the App has no access to the deploy repository, the reconcile stores the head of each kept pull request's event, and a merge waits for its row of this record.
A merge of the deploy repository by a population author that has neither the `task` nor the `non-task` label is saved at once when only the label is missing.
If its head row cannot be stored either, the delivery goes back to NATS first.
An event that the merge window cannot apply is parked, for a repair that reads from GitHub what it names, only once the rest of its delivery has its last answer: if another part goes back, nothing is parked.
If the park fails, the delivery goes back too, however often it has come.
The reconcile retries an unlabeled merge until it has one of the labels, and stores it when the label is `non-task`.
For failures other than GitHub rate limits, reconcile increases the delay between saved-delivery attempts, up to an hour.
Rate-limited attempts wait twice the reconcile interval without increasing the failure count.
A failed saved delivery does not mark the reconcile failed.
Dispatch gives a saved delivery up when an attempt shows that nothing can apply it, or when it is 28 days old, and [logs and counts](/legion/dispatch/server/metrics/#github-events-that-were-not-applied) each one.
The reconcile does not search for merges or list deploy runs.
With `DISPATCH_NATS_DISABLED=1`, Dispatch receives no deliveries, so it finds no new merges or deploy runs.
Dispatch does not count a merge delivery superseded by a reopen with a later GitHub `updated_at`, even if the reopen arrives first.

Dispatch stores the jobs of a deploy run when the run ends, so a deploy shows then and not when its production job finishes.

A deploy run on `main` that concluded with success and holds no production job of the settings
never counts as a deploy, and neither does one whose production job lacks the production apply step
that the settings name. Each reconcile pass logs a warning for such a run of the last 28 days,
once for each run and configuration, from five minutes after the run completed. A renamed production
job shows there first.

A deploy is a run of the deploy workflow on `main` whose production job succeeded: a job that the
stored delivery settings name as one (a renamed job has its old and new names there) and, when they
name a production apply step, one whose step of that name succeeded too, so a run that stood down
without applying is no deploy.

A pull request is deployed by the first deploy of its repository, recorded and deployed at or after
the merge, whose commit holds the merge commit. Dispatch asks GitHub once for each pair of a deploy
and a merge, and keeps the answer, so a pull request merged just before a deploy can wait for its
deploy for up to a few reconcile passes. A rollback deploys no pull request again.

## The live socket

`GET /ws/live` is the one websocket each browser tab keeps open for all of its live views.
A signed-in person's upgrade must carry a nonempty `web_build` query parameter; otherwise Dispatch refuses it before upgrading with HTTP 400 `WEB_BUILD_REQUIRED`.
The browser supplies its build; a signed-in probe may use `web_build=dev`.
The browser also names itself and its tab in `web_browser` and `web_tab`, which the access log shows and no rule reads.
The shared agent bearer, personal `dsp_` tokens, broker-issued DPoP session tokens and Kubernetes service tokens do not need that parameter.
Browser cookies are not exempt.
Only a person may subscribe to an agent conversation.
Every client message is one JSON object:

```json
{"type":"subscribe","sub":"<client id>","view":{"kind":"legion_issue","issue":"<KEY>-<number>"}}
```

`sub` identifies that subscription in every response. `unsubscribe` with the same `sub` ends it.
A Legion view is `{"kind":"legion","project":"<KEY>"}`, the project's Legion board, or
`{"kind":"legion_issue","issue":"<KEY>-<number>"}`, what Dispatch knows of Legion's work on one issue;
it may resume with `{"seq":"…","revs":{…}}`. An event-feed view is
`{"kind":"events"}` and resumes with `{"since":"<event id>"}`. An agent view is
`{"kind":"agent","session_id":"<uuid>"}` and never has a resume. A resume of the wrong shape, or
a resume that carries a member its view does not take, is an `INVALID_FRAME` error. Any other
member a frame does not declare is ignored, so a page of a newer build can reach this build.

A page of an older build can still ask for `timeline`, `measures` or `pipeline`. It is answered
`UNKNOWN_VIEW`, and the socket stays open. Any other view that this build does not know is an
`INVALID_FRAME` error, on which the page opens another socket, since a newer build can serve it.

Dispatch answers a Legion view with:

- a `snapshot`: the view's body, the change it reflects (`seq`), when that change was recorded
  (`changed_at`), and a revision for every field it holds (`revs.fields`). The log of those changes has
  the ones of every project, so for a reader who does not see each project `seq` is `0` and
  `changed_at` is null, here and in each `delta`;
- then only `delta` frames, with the fields that changed, whole (`set`), and their revisions;
- `error`, with the code `INVALID_FRAME`, `INVALID_PROJECT`, `PROJECT_NOT_FOUND`, `NOT_FOUND` or
  `LEGION_NOT_CONFIGURED`; and
- `heartbeat`, every 15 seconds. While nothing the view shows changes, the heartbeat is the only
  frame sent.

An events subscription first receives `events_start` with the decimal id it starts after and
`replay_complete`, then `event` frames with their id and event. A page that has no cursor or whose
replay is incomplete adopts `events_start.since`, even when it is lower than its old cursor, so the
next subscription resumes without a gap. `replay_complete` is true
when the subscription resumed from 0 or from an event the log still holds, and the replay is
within its bounds: Dispatch replays every event after it, so the page refreshes only what those
events change. It is false with no resume, for a resume whose event the log does not hold (a log
that was reset, or a database that was restored to before that event), and for a replay past its
bounds, none of which can cover the gap. It is also false for a resume from before the reader lost
a project, since no event tells the reader so, and for each resume of a limited member, for whom
Dispatch cannot tell whether they lost one. When it is false, the page
refreshes everything it holds but the per-source question-map bindings, the
`GET /api/v1/references/questions` read of an ask, a comment or a message, which says only which
document a text no read named belongs to. The map of each shown document is refreshed, and so are
the reader-specific reads that name each text's document (`question_document`), the comment, ask
and message lists among them; a change of project access, whose own refresh names every
question-map read, still reaches each binding of a reader who sees the project. A reader who lost
the project does not get that change, and keeps a binding until its own read refuses the document.
An agent subscription receives `agent` frames
whose `event` is `responder`, `replay`, or `frame`; their `data` is the session's JSON. Either kind
may receive `ended` with `behind` or `dropped`; subscribe that view again at once. An events view
also ends `behind` when its reader stops seeing a project. The `project.access_changed` of a private
project goes only to those who see the project.

While a project is private, and for a limited member at any time, an events view leaves out what its
reader may not see, in the replay as well. An event needs a reader who sees its project, and also the
project of the second issue that a child or check-result event names. An event of a conversation with
an agent needs a reader who may read that agent's conversation. An event that tells what became of a
delivery to a role (`comment.delivery`, `message.delivery`, `message.accepted`, `message.withdrawn`)
needs a reader who sees each project that the role's name gives, or the session that the delivery
reached. A `user_agent_state.updated` needs a
reader who sees the agent. The person who made the mark also gets it at their own sign-in, and their
agents get it only as any other reader does. A limited member gets a `user_state.updated` or a
`user_thread_state.updated` only for their own mark. Every full member gets `priority.updated`, and
everybody gets `github_repository.invalidated`. Any other event of no project goes only to a full
member who sees every project, and so do `role.undelivered` and an event of a type for which Dispatch
has no rule yet. An `issue.*` event tells a limited member in `changed` that the issue's priorities
changed, and names none: its `advances` is empty and its `advances_revision` is 0. An event that is
left out does not make a replay incomplete.

No events view sends a `controller.feed` event, to any reader, live or in a replay: Dispatch sends
each one only to the controller role of its project, and the event log (`GET /api/v1/events/log`,
`GET /api/v2/events`) leaves them out too. They do not count toward a replay's bounds.

An agent whose conversation the reader may not read answers as one that does not exist: a `responder`
that is not `responding`, and no history. A token sees a private project only where its list names it,
so that is also its answer for its own person's agent that worked in another one. When the answer
changes for its reader, in either direction, an open agent view ends `behind`, and it ends `dropped`
when Dispatch cannot read the answer. Both come within ten seconds of the change, or four seconds
later while the database answers slowly. Only the first project that turns private and the first
limited member can take longer, while the database gives Dispatch no answer at all.

An events view that ends with no `events_start` since it was sent is one Dispatch could not start,
which it ends a second after each subscription while its database does not answer: subscribe it again
after a backoff from 1 s, doubling up to 30 s, as after an events `error`, and refresh what the page
holds once, at the next `events_start`, unless that start says its replay is complete. An agent
refusal is terminal for that view (`OAUTH_SCOPE_REQUIRED`, `SESSION_ID_INPUT`, or
`STREAM_UNAVAILABLE`).

A client that reconnects subscribes a Legion view again with `"resume": {"seq", "revs"}`, the
last change it applied and the revisions it holds, and is sent a delta of what changed since. A
snapshot answers a resume from before the day of changes that Dispatch keeps, so also one from the
`0` of a reader who does not see every project. The `items`, `maps` and `counts` of a snapshot's
`revs` and of a delta are always empty.

Reconnect every subscription when the socket closes. A 4001 `max age` close is routine: Dispatch
chooses an age in [30, 60) minutes, and the page reconnects at once without refreshing. Dispatch
closes every socket with code 1012 when it restarts, and the page reconnects after a random wait of
under two seconds, so the pages one restart closed do not all reach the next server at the same
moment, and resumes; the `events_start` that follows decides what the page refreshes, as above. A
1008 close means the caller no longer resolves; re-check sign-in before retrying. A 1013 full-queue
close, 1009 oversized frame, 1011 internal error, or an ordinary connection loss backs off and
resumes. The page may close a silent socket with 4000 before it opens its replacement.

`packages/dispatch/e2e/delivery-live-probe.ts` is the way to watch one subscription from
a checkout:

```sh
cd packages/dispatch
bun e2e/delivery-live-probe.ts --url <dispatch> --token-file <file> \
  --view '{"kind":"legion","project":"<KEY>"}' --minutes 10 --compare
```

It subscribes under the token in the file, writes one JSON line per frame (`at`, `type`, `bytes`,
`seq`, `changed_at` and the `set` fields the frame carries), applies each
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
writes none. `--compare` takes a `legion` view alone. When the time is up, it reads the project's
Legion board (`GET /api/v1/projects/<KEY>/legion/board`) and writes whether it equals what the
probe holds, with the path of each value that differs in `differ`; it exits 1 when it does not, when no snapshot arrived to compare, or when a read
receives nothing for `--read-within <seconds>`, a time that starts over as each piece of the answer
arrives; without that flag a read has the page's own request deadline, `REQUEST_DEADLINE_MS` (30 s).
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

## Merge window

The merge window posts a `merge-window` check at the head of each open pull request it judges.
A merge that would add a conflict to a ready pull request of higher delivery rank must wait.
For priority outside the queue, a pull request must not belong to an issue in Backlog and, where no approval check decides instead, a standing review must approve its current head, or an earlier commit from which only verified merges of the default branch lead to the head.
See [the merge-window check](/legion/dispatch/server/merge-window/#the-merge-window-check-run) for approved reviews and queue protection, and [`DISPATCH_MERGE_WINDOW_APPROVAL_CHECK`](/legion/dispatch/reference/configuration/#dispatch_merge_window_approval_check) for trusted approval checks.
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
At equal rank, the earlier recorded readiness time goes first, but for a stack's layer, which waits for the layers below it, with an unknown time last.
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
