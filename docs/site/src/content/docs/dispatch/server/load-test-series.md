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

Alongside these five and the judge's other three, `/metrics` serves the series listed under "Prometheus metrics" in [`cmd/dispatch/doc.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/doc.go), each process's own.
That reference defines the statement ownership and fingerprint labels, database and horizon samples, relation-size folding and retry, committed events, outbox sends, webhook projections, room and socket instruments, pool connections and CI-head samples.
It also gives the rules for combining database figures across replicas and computing transaction ids used per hour.
The [access writer reference](/legion/dispatch/server/access-log/#access-writer) defines `envoy_dispatch_access_lines_total`, its outcome values and shutdown bounds.
