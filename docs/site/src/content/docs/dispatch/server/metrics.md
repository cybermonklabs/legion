---
title: Server metrics
---
## Server metrics

Each Dispatch server process exports the instruments it registers on `/metrics`.
Use that build's `/metrics` output for its registered names, types and help text, emitted from the instruments' registrations by [`metrics.Registry`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/metrics/metrics.go).
A counter or a histogram can show its labels and bucket bounds only from its first observation on; before that, the output holds only its help and type.
So a series with no sample can be idle, not missing: a process that has taken no GitHub webhook shows no sample of `envoy_dispatch_webhook_projection_seconds`.
No label holds an issue key, a session id or a person.
The [access log page](/legion/dispatch/server/access-log/#access-writer) says which lost access lines `envoy_dispatch_access_lines_total` cannot show.

### Combining replicas

Dispatch's request, committed-event and room-sync counters count each process's own work and restart with that process.
For a deployment-wide counter rate, take each process's rate before summing, so a restart is handled before the values are combined.
Room and socket gauges describe each process alone.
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
The process that holds the publisher hold alone serves it, and reads it every 5 s beside its sends, so a send that waits for its answer does not stop it.
It has no sample before its first read ends, when its last read failed, or once that read is more than 30 s old.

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

### Delivery timing and clocks

[`envoy_dispatch_outbox_send_seconds`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/outbox/send_time.go) measures from an event's `created_at` to the moment the outbox reads that a send of the event reached its destination.
`created_at` is the start of the transaction that wrote the event, so the time that transaction took to commit is in the measure.
Its label `destination` names the kind: `owner_topic`, `session`, `task_dependency` (the wake of an issue that depends on the event's issue), `role_forward` or `role_kept`.
A send to a topic, a session or a dependent issue whose answer the outbox never reads, because the batch was canceled first, adds no observation; its retry adds its own.
A role send that is still out when the batch ends is timed when its answer comes.
A failed send adds no observation, with two exceptions, which are timed and then sent again: a forward to a role's holder that the stream stored too late, and a kept copy whose handover to a new holder failed.
`_count` therefore counts the sends that were stored, not unique events or all attempts, and one event can count twice for a destination.
`envoy_dispatch_outbox_events_published_total` separately counts each event the outbox marked published.
`created_at` is on the database's clock and the end of the send on the sending process's, so those clocks must agree.

[`envoy_dispatch_live_delivery_seconds`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/events/live_delivery.go) measures from an event's commit to the latest known acknowledgement of its sends, for events the outbox newly marked published.
It starts when the committing server reads Postgres's answer to the commit, so the time that answer took to arrive is not in the measure.
It ends when the sending server's bus client reads the acknowledgement, not when the outbox handles it.
A kept role copy ends at its keep acknowledgement, not at a later handover to a new holder.
Both servers' clocks must agree.
A missing answer time is not a zero-duration delivery.
An intent that was omitted by the batch or settled without a send has no known answer time, even if another send of the event was acknowledged; that event counts as `no_bus_answer` rather than a histogram observation.
Each `workflow.report.accepted` event counts there too, with or without a notice, since the batch does not read the intent of a notice about a report.
Report the `no_bus_answer` count beside the bus histogram's p99.
An event of the judged commit with no known answer makes its timing unmeasured.
The [server's package comment](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/doc.go) lists the counters of events that it cannot time.

The `dispatch outbox: sent batch` line can follow its sends by up to the 60-second wait for commit stamps.
Its `first_id` and `last_id` are the minimum and maximum newly published event IDs, or `0`/`0` when none were newly published.
Its `sent` count remains the count of events sent.
Its `published` count is the number of those newly published events: the total membership of four disjoint sets, written as short id ranges and omitted when empty:

- `timed_ids`: events with a usable commit stamp and every needed acknowledgement.
- `unstamped_ids`: events whose sends were acknowledged, but whose commit stamp is missing or unusable.
- `no_send_ids`: events whose outcome proves that no message was ever needed for their destinations.
- `unacked_ids`: events with a missing acknowledgement time, a refusal or an unknown prior outcome.

`max_commit_to_ack_ms` and `max_commit_to_ack_id` give the maximum over `timed_ids` alone.
A missing stamp for another event does not suppress that maximum.
`commit_to_ack_before_commit_ids` also names the members of `unstamped_ids` whose acknowledgement precedes the commit stamp by more than 10 ms, as short id ranges omitted when empty.
When those ids exist, `commit_to_ack_before_commit_gap_ms` gives the largest positive gap in milliseconds.
A timing judgment needs a clock-offset correction at least that large, as well as the measured uncertainty between the servers' clocks.

[`envoy_dispatch_webhook_projection_seconds`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/projections.go) starts at the webhook's stream-store timestamp, read from the message's metadata by the [delivery intake](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/intake.go) or, for `ci`, by the [CI intake](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/ci_event_intake.go), and ends at the commit of a write made of it.
`projection` is `head`, a pull request's head row (`event` is the webhook's kind), or `check_states_owed`, the mark that its issues' check states are owed (`event` is `checks` for a settlement and `ci` for a batch of the CI intake, timed from its oldest webhook that changed a commit's checks).
A `check_states_owed` sample counts even where that write marks no issue, such as for a commit that no open pull request holds.
Other writes that a webhook leads to are not timed.
It includes time waiting in the stream and the intake's work before that commit, not time before the listener stored the webhook.
A write that rolls back, a head older than the stored one, a repair's answer and a replayed message add no sample, and neither does a message with no stream timestamp.
The stream's clock and the Dispatch process's clock must agree.
The send and projection histograms clamp a negative duration to zero, so clock skew can hide or inflate latency.
