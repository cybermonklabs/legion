---
title: The load test's series
---
## The load test's series

These five series of `/metrics` serve the load test's judge (`packages/envoy/loadtest`) and production's reads of the server, under these names.
Each latency histogram has one list of bounds, `metrics.LimitBuckets`: 0.005 to 60 s, every response-time limit among them.
A series exists only once what it counts has happened.
The judge also reads three series that are not among the five: the delivery hub's `envoy_dispatch_delivery_view_dirty_age_seconds` and `envoy_dispatch_delivery_view_recompute_seconds`, each with bounds of its own, and the server's count of its GitHub calls, `envoy_dispatch_github_requests_total`.
It scrapes every `envoy_dispatch_` series of each process, and the final lines carry each of them.

- `envoy_dispatch_http_request_duration_seconds{method,route,code}` is the server's time for each request a route's line is written for (`accesslog.Observer`, which the server's base context carries to every request: `accesslog.WithObserver`, set by `newHTTPServer`).
  A reply is timed from the route taking it to the end of its last write: the last `Write`, `ReadFrom` or `Flush`, or the `WriteHeader` of an answer with no body.
  It is observed once the handler returns, so work after the answer is not counted.
  A response that streams is timed to its first byte instead: an upgrade's `101`, a `text/event-stream`, or an attachment (`Content-Disposition: attachment`, which every file version and download sets, a file stored as JSON included).
  An upgrade and an event stream are observed at that byte, as it is sent; an attachment is observed once its handler returns.
  The response decides, not the route: `GET /api/v1/artifacts/{id}/versions/{number}` answers a document's JSON and a file's bytes under one label.
  `route` is the pattern the request line names, `unmatched` and `refused` included.
  `method` is one the router mounts (`HEAD` beside `GET`) or `other`.
  `code` is the status class (`1xx` to `5xx`, a status of 600 or more being `5xx`), a client's close (the line's `499`) being `4xx` and a panic `5xx`, an attachment's abort after its first byte among them, unless the response is an upgrade or an event stream, which keeps the class it had at its first byte.

- `envoy_dispatch_db_pool_acquire_seconds{pool}` is every wait for a connection of each of the store's pools, a failed one included, on any context (`store.Pool.ObserveAcquires`).
  `pool` is `shared`, or the name a separate pool is opened with: `document rooms`, `document room appends`, `health probe`, `listener`, `loop leases`, `events outbox`, `document compaction`, `display tree fill` or `event horizon`.
  A pool opened from `store.Pool.Config`, the process registry's among them, observes none.

- `envoy_dispatch_outbox_oldest_unsent_seconds` is the age in whole seconds of the oldest committed event the outbox still owes a destination, an event in back-off included until it is published.
  The process that holds the publisher hold reads it at most every 5 s, on a ticker of its own beside its publish loop, so a send waiting for its acknowledgement does not stop the read.
  It reads through the shared pool, which leaves the outbox's own two connections to its publishing and its hold's renewal, and through `events_outbox_fresh` and `events_outbox_retry`, never on a scrape.
  It is `0` when the outbox owes none, and there is no sample on a process that does not hold the hold, after a read that failed, or once the last read is older than 30 s.

- `envoy_dispatch_live_delivery_seconds{path}` is the time from an event's commit to its delivery.
  `path` is `socket` for a fresh frame of it written to a live socket (a replayed or caught-up frame is not observed, nor is a write that failed), and `bus` for its publish acknowledged by Envoy's bus, once, after its retries.
  The commit time is the moment Postgres answered the committing transaction's `COMMIT`.
  Every event append stamps it once its transaction commits (`events.Broker.QueueAppend`'s commit stamp, a `store.CommitHook`), whether or not its writer calls `Publish`.
  A process whose broker has its timer sends the stamps queued since its last send in one statement, `select pg_notify('dispatch_event_commits', …)`, on a connection of its own (`store.ListenerConnections` counts it) that the shutdown's close of the pools leaves open until the final lines are written.
  A broker with no timer (the boot's owner fallback, a maintenance command) sends each transaction's stamps in one such statement on the committing connection, right after the `COMMIT`.
  Each notification holds at most 7,000 bytes.
  Every process listens on `dispatch_event_commits` on a connection of its own from its start until its final lines (`store.ListenerConnections`), and keeps each stamp an hour or 262,144 events.
  It times a delivery made before its stamp once the stamp arrives, on its own clock less the committing process's: the pods' clocks are taken to agree.
  A delivery whose stamp has not come within 60 s is observed in `+Inf`, unless its event was committed before the process's stamp listener first listened.
  Once that listener's first `LISTEN` is answered, the process reads the newest committed event's id (`select coalesce(max(id), 0) from public.events`), and every event committed before that `LISTEN` is at or below it.
  The stamp of such an event was most likely sent before the process could hear it, so its delivery is observed from the event's `created_at`, which the delivering code already holds with the event.
  `created_at` is the database's `now()`, the start of the event's transaction, so the time is high by the transaction's length, and it is read on the database's clock against the delivering process's: the database's clock and the pods' are taken to agree, as the pods' clocks are for a stamp.
  A worker that starts behind an outbox backlog, and a pod rolled after the events it then frames, make such deliveries.
  A stamp lost while the listener later has no connection is still observed in `+Inf`.
  The running total of the deliveries observed in `+Inf` for want of their stamp, and of the outbox destination sends whose stamp has not come within 60 s (`envoy_dispatch_outbox_send_seconds`), is logged within a second of each change and at most once a second (`dispatch: live delivery unstamped` with `total`).
  Those outbox sends include events whose stamp was evicted after an hour and events committed before the listener started: their destination histogram has no `created_at` fallback.
  Live deliveries timed from `created_at`, described above, are not in that unstamped total.

- `envoy_dispatch_live_delivery_before_start_total{path}` counts, beside the histogram, the deliveries it observed from their event's `created_at`, by `path` as above.
  Both paths are at `0` from the start.

Two test hooks serve the load test's arms.
Each is set only with `DISPATCH_TEST_HOOKS=1` and refused for a route the API table does not mount, and production sets neither.

- `DISPATCH_TEST_ROUTE_DELAY=<METHOD> <pattern>=<Go duration>`: that route waits the duration before its handler, inside the time its line and its series record.

- `DISPATCH_TEST_PLANT_ITEM=<METHOD> <pattern>=<issue key>`: each 2xx JSON answer of that route holds the issue's `GET /api/v1/issues/{key}` answer as the server's own viewer reads it, whoever asked.
  The item is a member `planted` of an object answer, or one element more of an array answer.

With `DISPATCH_FINAL_METRICS_LOG=1`, which the load test's copy sets and production does not, the shutdown ends with every `envoy_dispatch_` series the process registers in the log, the five and the judge's other three among them.
Once every request is answered, every live socket's handler has returned, the intakes have stopped and the outbox has stopped or reached its budget, it waits up to 2 s for the stamps its waiting deliveries need.
It gives up on each delivery still waiting, as above, and writes one `dispatch: final metrics <line>` per line of those series' text.
Then it writes `dispatch: final metrics end` with `lines` and `complete`, which is `false` when the database stopped answering or the outbox missed its stop budget.

The load test's step report also records sampled peaks from the same 5 s scrapes: `envoy_dispatch_rooms`, `envoy_dispatch_sockets` by `kind`, `envoy_dispatch_document_editors` and `envoy_dispatch_room_resident_bytes`.
Each is the largest value one process reported in one scrape, not a sum across processes.
The report also records the highest per-second rate of `envoy_dispatch_room_sync_sends_total` between two scrapes of one process, with every channel summed.
A sampled peak is not the true maximum: a peak shorter than the scrape interval can fall between scrapes.

## The server's series

Alongside these five and the judge's other three, `/metrics` exports the instruments each server process registers.
Use that build's `/metrics` output for its registered names, help text, labels and bucket bounds, emitted from the instruments' registrations by [`metrics.Registry`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/metrics/metrics.go).
The [access writer reference](/legion/dispatch/server/access-log/#access-writer) defines `envoy_dispatch_access_lines_total`, its outcome values and shutdown bounds.

### Finding a statement's SQL

`envoy_dispatch_db_statement_seconds` labels each observation with `module` and `statement="<function>/<fingerprint>"`.
Use the source revision of the running build: a later revision can change the SQL or its owning function.
`module` is the owner's package path below `internal/dispatch/`, or below the Envoy module root for another package.
The function name includes its receiver; closures use the enclosing function's name.
A statement queued into a batch belongs to the function that queued it, not the function that sends the batch.
The [owner resolver](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/statement_owner.go) defines which forwarding frames are skipped.

Find candidate SQL in that function and compute its suffix with the same revision's exported [`store.StatementFingerprint`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/statement_fingerprint.go).
From the repository root, save one complete SQL text in `statement.sql`, then run:

```sh
(
  set -eu
  scratch=$(mktemp -d "$PWD/packages/envoy/statement-fingerprint.XXXXXX")
  trap 'rm -rf -- "$scratch"' EXIT
  cat > "$scratch/main.go" <<'GO'
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	sql, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(store.StatementFingerprint(string(sql)))
}
GO
  go -C packages/envoy run "$scratch" < statement.sql
)
```

The normalizer drops comments, lowercases unquoted words, replaces values and positional parameters with `?`, and replaces quoted identifiers with `"?"`.
It folds repeated list items, tuples and repeated term sequences joined by `+`, `and`, `or`, commas or `union all`, as well as repeated `case` arms.
The suffix is the first eight lowercase hexadecimal digits of SHA-256 over the normalized text, not over the original SQL and not PostgreSQL's `queryid`.
Use the implementation rather than reproducing its tokenizer in a shell command.
A single pgx call containing several SQL statements has one fingerprint for its whole text; each queued batch statement has its own.
For dynamically assembled SQL, reconstruct the complete text the call sends, including fixed prefixes and suffixes.
The fingerprint is a lookup aid, not a reversible encoding or a unique identifier: distinct normalized texts can collide.
Confirm a candidate against its owner and source rather than treating a suffix match alone as proof.

### Combining replicas

Dispatch's request, committed-event and room-sync counters count each process's own work and restart with that process.
For a deployment-wide counter rate, take each process's rate before summing, so a restart is handled before the values are combined.
Room, socket and pool gauges describe each process alone; the load test's sampled peaks above intentionally take a maximum rather than a deployment total.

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
The [hourly XID rules](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/testdata/xid-per-hour.rules.yaml) also define `dispatch:xid_window_start_seconds` and `dispatch:xid_window_end_seconds`.
Use those to report the actual database-clock read times behind the count, rather than treating scrape times as read times.
Each boundary time comes from the same process's sample as that boundary's largest id; taking the largest timestamp independently can select another read.
The example rules identify a process by its `pod` label.
A burst after the read behind an hour's end is counted in the next window that includes it.

### Missing and stale samples

The database sampler serves the XID, frozen-XID age, WAL position and `envoy_dispatch_db_sampled_at_seconds` from one read together.
A failed read logs a warning and leaves the previous read in place, with another attempt a minute later.
All four samples are absent before the first successful read and once the last successful read is more than 3 minutes old.
An absent sample means unknown, not zero usage.

The CI-head gauges also need a fresh database sample and a CI reconcile pass that read its owed heads within the 15 minutes before that sample.
`envoy_dispatch_ci_oldest_unread_head_seconds` is `0` when that pass owed no heads.
When it owed only heads with no event time, the age is absent and `envoy_dispatch_ci_unread_undated_heads` gives their count.
When no sufficiently recent pass read the heads, both gauges are absent; that does not mean the backlog is empty.
The outbox-age series has its separate holder, failure and 30 s freshness rules described above.

### Relation-size freshness

Every process reads sizes at startup and then every 24 h, off the request path, using a shared-pool connection.
A rollout therefore starts a size read on each new process.
Each relation is sized in its own statement under a 5 s lock timeout.
The [size reader's queries](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/db_sizes.go) define how table sizes include TOAST and indexes, and how partitions and their indexes are grouped.
Do not add the index gauges to the table gauges to obtain total storage: the table figures already include their indexes.

A relation skipped because of a lock keeps its previous size; if it has never been sized, it has no sample.
A read is incomplete while any such name has no size, and retries a minute later rather than waiting 24 h.
Failed reads also retry a minute later.
`envoy_dispatch_db_sizes_read_at_seconds` is the database time at which the last complete read began, and is absent until a complete read exists.
Here, complete means every name has either a newly read size or a retained size.
The timestamp can therefore advance even when a locked relation kept an older value; the size-read warning lists `skipped` and `never_sized` names.
Unlike the minute sampler's values, size samples do not expire after a freshness bound.
Use each process's `read_at` and warnings to distinguish an old retained size from a recent measurement.

### Delivery timing and clocks

[`envoy_dispatch_outbox_send_seconds`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/outbox/send_time.go) measures from an event's commit to the bus's acknowledgement of each successful destination send.
The end is the acknowledgement's own time, not when a later outbox settlement reads the answer.
Failed sends add no observation, and `_count` counts successful destination sends, not unique events or all attempts.
`envoy_dispatch_outbox_events_published_total` separately counts each event the outbox marked published.

The commit stamp is taken when Postgres answers `COMMIT`, on the committing process's clock; the delivery time is on the delivering process's clock.
Those clocks must agree for the interval to be meaningful.
The [delivery correlator](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/events/live_delivery.go) accepts a stamp only if it arrived strictly before the delivery's time plus 60 s.
For an outbox send, that deadline is acknowledgement time plus 60 s, even if registration with the correlator is delayed.
A cached stamp that arrived before the deadline remains timely despite delayed registration; a stamp that arrived at or after it does not become timely because registration happened later.
Without a timely stamp, the destination histogram records the send in `+Inf`, with no `created_at` fallback.
This is distinct from the live-delivery histogram's fallback for events committed before its listener started, described above: that fallback includes the transaction's duration and also assumes agreement between the database's clock and the delivering process's.
An unstamped `+Inf` observation means the start time was unavailable, not a measured delivery duration.

[`envoy_dispatch_webhook_projection_seconds`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/projections.go) starts at the webhook's stream-store timestamp, read from the [intake message's metadata](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/intake.go), and ends at each projection write's commit.
It includes time waiting in the stream and the intake's work before that commit, not time before the listener stored the webhook.
One webhook can produce several samples, and a write that rolls back contributes none.
Whether a committed write that changes nothing contributes a sample depends on that write's own guard, so the sample count is not a count of changed projections.
A missing stream timestamp also supplies no projection sample, rather than a zero-duration observation.
The stream's clock and the Dispatch process's clock must agree.
The projection timer and delivery correlator clamp negative durations to zero, so clock skew can hide or inflate latency.

