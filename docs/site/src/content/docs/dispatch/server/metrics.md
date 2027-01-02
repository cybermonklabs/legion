---
title: Server metrics
---
## Server metrics

Each Dispatch server process exports the instruments it registers on `/metrics`.
Use that build's `/metrics` output for its registered names, types and help text, emitted from the instruments' registrations by [`metrics.Registry`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/metrics/metrics.go).
A dynamic counter or histogram can show its labels and bucket bounds only from its first observation on; before that, the output holds only its help and type.
So a series with no sample can be idle, not missing: a process that has taken no GitHub webhook shows no sample of `envoy_dispatch_webhook_projection_seconds`.
No label holds an issue key, a session id or a person.
The [access log page](/legion/dispatch/server/access-log/#access-writer) says which lost access lines `envoy_dispatch_access_lines_total` cannot show.
`envoy_dispatch_diagnostic_lines_total` counts the writes that go through the diagnostic queue and the stop-report queue, those of background jobs among them, separately from access lines, under the same `written`, `dropped`, `failed` and `abandoned` outcomes.
Its fixed outcome series start at zero and restart with the process.
It includes GitHub receipt records, so a lost diagnostic can also make a native-cost interval incomplete.
A search coverage report enters its queue in one write, so all its lines count as one.
The event log writes to standard error by itself, so neither count holds its lines.

### Snippet GitHub waits and access time

`envoy_dispatch_github_snippet_wait_seconds{operation}` observes each snippet request's wait for a linked account's token refresh (`refresh_token`) or repository authority recheck (`recheck_authority`).
Requests to `GET /api/v2/snippets` and to `GET /api/v2/repositories/{owner}/{repo}/snippet` count alike.
It includes the call's database statements and time waiting for shared work, once per invocation, whether it succeeds or fails.
Two requests waiting on one recheck each add their own observation.
A request that rechecks visibility and then its reader's proof adds two observations, so p99 describes one wait rather than the request's total wait.
A canceled request is observed when its call returns; shared work can continue after that return.
Both waits, including the database statements of both refresh and authority recheck, stay outside `envoy_dispatch_auth_duration_seconds`.
`envoy_dispatch_github_request_seconds` instead ends at the headers of each outbound call.

The only label is the fixed `operation`, with `other` for an unknown value.
All three operation series start at zero.
The buckets are `metrics.LimitBuckets`, from 5 ms to 60 s, plus `+Inf`.
These cover whole waits that can span several upstream calls and shared database claims.

For one deployment and the same ten-minute measurement window, report these three results together.
Apply the deployment's scrape-target selector to each expression.
Before the window, send one warm-up request for each credential being measured to every selected process.
Wait for those requests to finish so each process has created the credentials' access series.
Start the ten-minute window and take the first scrape from every selected process inside it.
Only then issue the measured requests, and wait for all of them to return before taking the last scrape from those same processes, before the window ends.
The first and last scrapes must bracket all measured observations; keep the warm-up requests outside the window.
The estimated access sum, in seconds, is:

```promql
sum(increase(envoy_dispatch_auth_duration_seconds_sum[10m]))
```

The estimated number of excluded waits, by operation, is:

```promql
sum by (operation) (
  increase(envoy_dispatch_github_snippet_wait_seconds_count[10m])
)
```

Their estimated p99, in seconds, by operation, is:

```promql
histogram_quantile(0.99,
  sum by (operation, le) (
    rate(envoy_dispatch_github_snippet_wait_seconds_bucket[10m])
  )
)
```

Take each process's increase or rate before combining replicas so a restart is handled first.
Use the same window and targets as the access sum.
Prometheus extrapolates `increase` for each count and bucket series independently, so a window's reported count can be fractional.
The p99 is a bucket estimate; with no observations it is `NaN`, not zero.
Also report the estimated count above `60` seconds, since the `+Inf` bucket gives no finite estimate above that bound.

```promql
sum by (operation) (increase(envoy_dispatch_github_snippet_wait_seconds_count[10m]))
-
sum by (operation) (increase(envoy_dispatch_github_snippet_wait_seconds_bucket{le=~"60([.]0)?"}[10m]))
```

The selector accepts Prometheus 2's `le="60"` and Prometheus 3's normalized `le="60.0"`.
Independent extrapolation can make this estimated difference nonzero even when no observed wait exceeded 60 seconds.
It does not establish that a long wait occurred.
For an isolated run without process restarts or unrelated observations, use the first and last scrapes that bracket the measured requests for exact access time and counts.
For each process and measured credential, subtract the first `envoy_dispatch_auth_duration_seconds_sum` from its last value, then sum those differences for the access time.
For each process and operation, subtract the first `_count` from the last `_count` for the invocation count.
Separately subtract the first finite `_bucket` with the 60-second bound from its last value, accepting either `le="60"` or `le="60.0"`.
Subtract that finite-bucket difference from the count difference for the exact number of waits above 60 seconds, then sum the results across the same selected processes.

### Combining replicas

Dispatch's request, committed-event, room-sync and room-bus counters count each process's own work and restart with that process.
For a deployment-wide counter rate, take each process's rate before summing, so a restart is handled before the values are combined.
Room and socket gauges describe each process alone.
`envoy_dispatch_room_bus_sends_total{kind,result}` counts messages taken off the room bus's sending queue, with `result` set to `sent` or `failed`.
`envoy_dispatch_room_bus_drops_total{kind}` counts room messages dropped at a queue or subscription bound, and messages the room bus refuses.
`envoy_dispatch_room_sync_sends_total{channel}` counts awareness notifications accepted by Postgres.
`envoy_dispatch_room_sync_drops_total{channel}` counts notifications dropped at the awareness receiving queue's bound and payloads left unsent on Postgres.
A failed Postgres send counts the failed payload and every unattempted payload in its batch.
A batch whose wait for the sending turn ends counts every payload as unsent.
These Postgres drops count even when the same payload reached the room bus.
Both room-sync counters have only `channel="dispatch_doc_awareness"`: a process sends there while its own room bus connection is down or while answering another process's outage mark heard on Postgres, for 25 seconds after its last mark.
Postgres room notifications fall silent within 30 seconds after the last process's room bus connection recovers.
`envoy_dispatch_horizon_lag_seconds` comes from a process with the `api` or `worker` role, the roles that read the event log up to its horizon.
Each of them observes the log every 5 seconds for it, and an observation takes one transaction id: up to 17,280 a day for each process from these observations alone.
The observations that live readers ask for take more, and so does each write of the stored horizon, at most one a second for each process that stores it.

This is the rate of the calls that GitHub answered and that carried an installation's token, by installation:

```promql
sum by (installation) (rate(envoy_dispatch_github_requests_total{status_class!="error", installation!~"app-.*|none"}[5m]))
```

The calls labelled `app-<id>` or `none` carried no installation's token, so GitHub charges them to no installation.
The rate is not the use of an installation's budget: one GraphQL call can cost several points, which `envoy_dispatch_github_graphql_points_total` counts.
[Metrics](/legion/dispatch/running-dispatch/#metrics) describes each label.

The [database sampler](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/db_sampler.go), its CI-head readings and the [relation-size reader](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/db_sizes.go) read shared database state at different times.
Combine equivalent database-wide figures across replicas with `max`, never `sum`: another replica does not mean another copy of the data or another set of transaction ids.
The expressions below assume the input selects only replicas of one database.

### Hourly transaction ids

`envoy_dispatch_db_xid_next` is the transaction id assigned to the sampler's own read by `pg_current_xact_id()`.
It advances with assignments across the whole Postgres cluster, including other databases and transactions still open, not just Dispatch's committed writes.
Each process reads at startup and then again 60 s after each read finishes, on the shared pool, in a read-only transaction bounded by 5 s.
Each successful read itself consumes a transaction id; include the sampler's assignments when interpreting the hourly difference.

Take the maximum at each boundary before subtracting:

```promql
max(envoy_dispatch_db_xid_next) - max(envoy_dispatch_db_xid_next offset 1h)
```

The processes at the start and end need not be the same, so the expression still works across a rollout that replaces every process.
Do not use `delta(...[1h])`: it omits the sample at the left boundary and extrapolates from the rest, which can omit a burst in the first interval.
A burst after the read behind an hour's end is counted in the next window that includes it.

### Missing and stale samples

The database sampler serves the XID, frozen-XID age, WAL position and `envoy_dispatch_db_sampled_at_seconds` from one read together.
A failed read logs a warning and leaves the previous read in place, with another attempt a minute later.
All four samples are absent before the first successful read and once the last successful read is more than 3 minutes old.
An absent sample means unknown, not zero usage.

While the [legacy readers](/legion/dispatch/server/ci-intake/) answer, the CI-head gauges also need a fresh database sample and a CI reconcile pass that read its owed heads within the 15 minutes before that sample.
`envoy_dispatch_ci_oldest_unread_head_seconds` is `0` when that pass owed no heads.
When it owed only heads with no event time, the age is absent and `envoy_dispatch_ci_unread_undated_heads` gives their count.
When no sufficiently recent pass read the heads, both gauges are absent; that does not mean the backlog is empty.
`envoy_dispatch_ci_oldest_unread_head_seconds` also needs a successful read of the CI receipts from the last 3 minutes, in both modes, because that read tells the sampler whether the legacy readers answer.

`envoy_dispatch_outbox_oldest_unsent_seconds` is the age of the oldest event, delivery or expired role copy the outbox still owes, one in back-off included, and `0` when it owes none.
A delivery and an expired copy can outlast their event and count from their own record, so a Retry starts at 0.
The delivery of a message deleted while in back-off counts until its next try.
Each server that runs the outbox with NATS serves it, whether or not it holds the publisher hold, so take the highest value over all servers.
While NATS is down no server holds the publisher hold, and the age still rises.
Each server reads it every 5 s beside its sends, so a send that waits for its answer does not stop it.
It has no sample before its first read ends, when its last read failed, or once that read is more than 30 s old.

`envoy_dispatch_outbox_unsent` is the number of events the outbox still owes a destination, by the label `destination`, and `envoy_dispatch_outbox_unsent_age_seconds` is the age of the oldest of them.
The values are `owner_topic`, `session`, `task_dependency` (the wake of an issue that depends on the event's issue), `role_forward` (a role's route, whether or not the role has a holder), `role_kept` (a role's expired copy, owed another keep), `delivery_intent` (a delivery not yet settled, on an event or not) and `other` (an event whose destinations cannot all be named).
An event counts once under each kind it owes, so the counts do not add up to a number of events.
It counts from its commit, before the outbox first tries it.
Its sessions and roles are the ones its write recorded, or, for an event an older release wrote without them, the ones the issue's route, claim, authors and followers name at the read.
A role's holder and the issues that depend on the event's issue are the ones there are at the read.
The publisher holder reads both in one database snapshot, first when it takes the hold and then 5 seconds after the last count ended, and `envoy_dispatch_outbox_unsent_read_timestamp_seconds` is when that read began.
One count gets 12 s.
While the backlog is too large to count in that time, no kind shows a number or an age until the backlog shrinks.
`envoy_dispatch_outbox_oldest_unsent_seconds` comes from a read of its own, so the age of the oldest event stays.
The ages by destination are as of the count's start and do not advance between reads, so two scrapes with one timestamp are one measurement.
The three have a sample together or not at all: none before the first read ends, after a read that failed, could not resolve every event or ran out of time, or once the read is more than 30 s old.
An absent sample means unknown, not an empty backlog, and `envoy_dispatch_outbox_unsent_read_failures_total` counts the reads that answered nothing.

`envoy_dispatch_going_runs{state}` counts the database's command-bar runs as `working`, `queued`, and `waiting` for their person.
Each scrape counts them in one statement of at most 2 s, and a scrape whose statement fails or does not answer in time logs a warning and has no sample.
Every process shows the same counts, the database's, so do not add them across replicas.

### Relation-size freshness

Every process with the `worker` role reads sizes at startup and then every 24 h, off the request path, using a shared-pool connection; no other process serves them.
A rollout therefore starts a size read on each new worker process.
Each relation is sized in its own statement, under a 5 s lock timeout and a 30 s statement timeout.
The [size reader's queries](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/db_sizes.go) define how table sizes include TOAST and indexes, and how partitions and their indexes are grouped.
Do not add the index gauges to the table gauges to obtain total storage: the table figures already include their indexes.

A relation skipped because of a lock, or because its size took too long, keeps its previous size; if it has never been sized, it has no sample.
A read is incomplete while any such name has no size, and retries a minute later rather than waiting 24 h.
Failed reads also retry a minute later.
`envoy_dispatch_db_sizes_read_at_seconds` is the database time at which the last complete read began, and is absent until a complete read exists.
Here, complete means every name has either a newly read size or a retained size.
The timestamp can therefore advance even when a skipped relation kept an older value; the size-read warning lists `skipped` and `never_sized` names.
Unlike the minute sampler's values, size samples do not expire after a freshness bound.
Use each process's `read_at` and warnings to distinguish an old retained size from a recent measurement.

### Dropped statements and foreign cancels

`dispatch_db_dropped_statements_total` counts the statements whose client left while they ran, by `pool` and by `outcome`.
The outcome says what became of the statement's connection ([Dropped requests](/legion/dispatch/server/dropped-requests/)):

| `outcome` | What happened | Connection |
| --- | --- | --- |
| `kept` | Postgres took Dispatch's cancel, and the statement ended, on a cancel or by itself. | Serves the next statement. |
| `cancel_undelivered` | The statement ended, and Postgres did not show that it took the cancel: the cancel's connection was reset, or did not close within 3 seconds. | Closed. |
| `cancel_refused` | The cancel could not be sent: its own connection was refused or failed first. | Closed. |
| `past_bound` | The statement still ran after 3 seconds. | Closed. |
| `connection_lost` | The statement's connection broke before the 3 seconds were over. | Closed. |

The outcomes other than `kept` together count the connections that closed at a dropped statement.
Each can make the pool open one connection in its place.
Connections that a burst opens while a pool grows to its size are not counted here.

`dispatch_db_foreign_cancels_total` counts the statements that failed with SQLSTATE `57014` and the text `canceling statement due to user request` while Dispatch had no cancel of its own under way for their connection.
A `pg_cancel_backend` of an operator, of a job or of a migration counts, and so does a cancel of Dispatch's own that comes late and ends the connection's next statement ([a cancel that comes late](/legion/dispatch/server/dropped-requests/#a-cancel-that-comes-late)).
A statement that ends at its `statement_timeout` does not count, although it fails with the same SQLSTATE.
On a server whose `lc_messages` is not English the text is another one, so nothing counts here.

Neither metric has a series for the `health`, `room-appends`, `listen`, `leases` and `registry` pools.
Another pool's series start when it opens its first connection.
The label `request-role` is the request pool, and `requests` is the system pool, the rest of the shared pool.
A server that opened no request pool has no series with the label `request-role`, and its `requests` is still the system pool alone.

### Delivery timing and clocks

[`envoy_dispatch_outbox_send_seconds`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/outbox/send_time.go) measures from an event's `created_at` to the moment the outbox reads that a send of the event reached its destination.
`created_at` is the start of the transaction that wrote the event, so the time that transaction took to commit is in the measure.
Its label `destination` names the kind: `owner_topic`, `session`, `task_dependency` (the wake of an issue that depends on the event's issue), `role_forward`, `role_kept` or `other` (a destination the outbox has not classified).
Only a recognised agent-session subject counts as `session`; supported Dispatch session-copy forms are normalised before owner-topic classification.
Other subjects under `notifications.dispatch.` count as `owner_topic`, or as `task_dependency` if they end in `.workflow.task.dependency_changed`.
A plain subject outside those families that names no recognised agent session counts as `other`, without changing how the outbox sends or settles it.
A send to a topic, a session or a dependent issue whose answer the outbox never reads, because the batch was canceled first, adds no observation; its retry adds its own.
A role send that is still out when the batch ends is timed when its answer comes.
A failed send adds no observation, with two exceptions, which are timed and then sent again: a forward to a role's holder that the stream stored too late, and a kept copy whose handover to a new holder failed.
`_count` therefore counts the sends that were stored, not unique events or all attempts, and one event can count twice for a destination.
`envoy_dispatch_outbox_events_published_total` separately counts each event the outbox marked published.
`created_at` is on the database's clock and the end of the send on the sending process's, so those clocks must agree.

[`envoy_dispatch_webhook_projection_seconds`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/projections.go) starts at the webhook's stream-store timestamp, read from the message's metadata by the [delivery intake](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/intake.go) or, for `ci`, by the [CI intake](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/ci_event_intake.go), and ends at the commit of a write made of it.
`projection` is `head`, a pull request's head row (`event` is the webhook's kind), or `check_states_owed`, the mark that its issues' check states are owed (`event` is `checks` for a settlement and `ci` for a batch of the CI intake, timed from its oldest webhook that changed a commit's checks).
A `check_states_owed` sample counts even where that write marks no issue, such as for a commit that no open pull request holds.
Other writes that a webhook leads to are not timed.
It includes time waiting in the stream and the intake's work before that commit, not time before the listener stored the webhook.
A write that rolls back, a head older than the stored one, a repair's answer and a replayed message add no sample, and neither does a message with no stream timestamp.
The stream's clock and the Dispatch process's clock must agree.
Both histograms clamp a negative duration to zero, so clock skew can hide or inflate latency.

### GitHub events that were not applied

[`envoy_dispatch_delivery_unapplied_total`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/event_outcome.go) counts the parts of GitHub's events that Dispatch did not apply as they came.
Its label `part` names the part: `envelope`, `pull_request`, `push`, `checks`, `deploy_run`, `merge_window`, `merge_group` or `authority`.
Its label `outcome` says what became of the part: `kept` (the database holds what the repeated work needs), `gave_up` (never applied) or `too_old` (kept until it was too old, and never applied).
[The rule of the GitHub intake](/legion/dispatch/server/background-loops/#the-github-intake) decides between `kept` and `gave_up`.
Each `gave_up` is a lost fact, and an ERROR line `dispatch delivery: gave up a part of a GitHub event` names its event and its error.
Each `too_old` is a lost fact too, and the ERROR line `dispatch delivery: owed envelope expired with its work still owed` names it.

### Comments indexed again after a new document version

A comment, an ask or a message can name a question of its document by its id, such as `#q2`.
So after each new version of a document, and after each new question, the block index looks whether one of these names now leads elsewhere.
`envoy_dispatch_question_scope_passes_total` counts these looks.
Its label `outcome` says what a look needed: `unchanged` (the questions stayed, so no comment was read), `changed` (only the texts that name a changed question were indexed) or `whole` (each text that names any question was).
`envoy_dispatch_question_scope_sources_indexed_total` counts the comments, asks and messages that these looks indexed.
A document that this check has not seen before counts as `whole` once, so `whole` is high after the first release that has these counters, and later it counts each new document.
The INFO line `dispatch: block index reads a document's whole scope` names each such document and the reason.
Only a process with the `worker` role counts here.
