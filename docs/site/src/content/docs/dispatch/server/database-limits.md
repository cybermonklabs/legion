---
title: Database limits
---

Dispatch bounds how many connections its processes hold, how long it keeps one, how long a statement runs and how long a migration waits for a lock.
It also shows which callers spend the database's time.
This page says what each bound does and what an operator sees when one is reached.
The [operating limits](/legion/dispatch/reference/limits/) list the size of each pool.

## Connection budget

`DISPATCH_CONNECTION_BUDGET` is the most connections to Postgres that the processes of one role entry may hold together.
`DISPATCH_CONNECTION_PROCESSES` is the most of those processes that hold connections at one time.
For a roll, count the new replicas, the surge pods and the old pods still in their grace period.
With `DISPATCH_MIGRATE_STEP=on`, the entry that runs `api`, or the single app, also counts the `envoy-dispatch migrate` processes that can run beside them.

Before it opens a connection, the server multiplies `DISPATCH_CONNECTION_PROCESSES` by the most connections that one process of its roles can open at its configured pool sizes.
It checks this worst case and not the connections open now, because a roll can reach it.

The server refuses to start in these cases:

- The product is above the budget.
  The error names both settings with their values, the connections of one process and the product.
  Raise the budget to at least the product, or lower the processes.

- Only one of the two settings is set.
  The error names the missing one.
  Set both, or neither.

- A setting is not a positive integer.
  The error names that setting and its value.

`envoy-dispatch migrate` makes the same check, and exits 1 where the server would refuse to start.

A server that starts with a budget logs `dispatch: connection budget` once, with `budget`, `processes`, `connections_per_process` and `connections`, the product.
With neither setting it checks nothing and logs `dispatch: no connection budget is set`.
It never compares the budget with the `max_connections` of Postgres.
Before you raise a budget, make sure that Postgres has room for the budgets of all role entries and for everything else that connects to it.

The product leaves out five kinds of connection:

- The [lock watch](#migration-bounds-and-the-lock-watch) of a migration.
  In a budget that you set by hand, leave one more connection for each process that applies migrations at one time.

- The session that a migration run holds on a key that all runs share, so that no `bm25` index build starts between its attempts.
  The run keeps it through its retry pauses.
  In a budget that you set by hand, leave one more connection for each migration run that can go at one time.

- A connection that the server takes out of its pool to close it, because it could not release a session-level advisory lock on it, or could not roll back a room append.
  It closes within 15 seconds.
  Until then, the pool can open another one.

- The connection of an index build that still runs when its server stops.
  Postgres keeps that session until the build ends, also after the server has exited.

- A connection whose statement still runs 15 seconds after its connection closed, because the request that sent it ended or its own deadline passed.
  The pool counts it until then, and can open another one after that.
  The `room-appends` pool can open another one at once, except where the append was stopped while it opened its transaction, waited for the document's lock or first read the document's state.
  The `health` pool can too, while no other of its connections is still closing, but the product counts that one.

The `gcp:Dispatch` component sets both settings from its `connectionBudget` input and checks at preview that all the declared processes fit the database instance.
Its [Connection budget](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/gcp-dispatch-inputs.md#connection-budget) section says how it counts the pods and the migrate Jobs, and how to declare the lock watch and the runs' shared-key sessions.

## How long a request waits for a connection

A request waits a limited time for a database connection, so that a full server answers at once what it can and tells the rest to come back.
It takes a connection for each read or transaction, and can wait several times.

- Until the request has had a connection of its own, all its waits together last at most `DISPATCH_CONNECTION_WAIT_FIRST`, half a second by default.
  A request that is let in late, as described below, can wait up to half as long again.
  Dispatch then answers `429 OVERLOADED`: nothing of the request ran.
  Where the request has called another service, such as GitHub, the answer is `503 DATABASE_BUSY`.

- After that, each wait lasts at most `DISPATCH_CONNECTION_WAIT_LATER`, 2 seconds by default.
  Dispatch then answers `503 DATABASE_BUSY`, and has stored nothing that the request writes.

- Once one wait has passed its limit, Dispatch ends each later wait of the request at once, also after it has sent the refusal.
  A create goes on without its check for near copies, and its answer says so.
  Before each call of GitHub, Dispatch reads the rate limit that its processes share, so a request that is refused there sends GitHub nothing more.

- A request that has committed waits without a limit, so it answers its own result.
  An undo that has reversed a part of its changes counts as one that has committed.
  The store of a renewed login or GitHub link, a stop of an agent's turn that its session has got or may have got, a request whose write the secrets broker has done, and a request whose answer has begun without a refusal, such as an open socket, wait without a limit too.

Requests that have had a connection of their own go before new ones.
Dispatch lets a new request in to a pool only while requests have, or wait for, fewer of its connections than the limit of that pool.
Until then the new request waits, and that time counts as its first wait.
One that is let in at the end of that wait has at least half of `DISPATCH_CONNECTION_WAIT_FIRST` left to get its connection.
A request that has had one never waits for this limit, and a request that waits for something else, such as GitHub or a slow client, takes up no connection in the count.
A connection that a request shares with others, such as that of the read of a person's session, is not its own.
A new request of a route that reads from the request pool is let in only while both parts of the shared pool are below their limits.
It then counts at the request pool from the start, for at most 100 ms before it comes there.

The limit of each pool is its size.
`DISPATCH_CONNECTION_REQUEST_SHARE`, a number above 0 and at most 1, lowers it for the shared pool, or for its system part where the process has a request pool.
At `0.5`, new requests wait once requests have or wait for half of those connections.
The server's own work can still use them all.
The limit counts connections: it does not hold new requests back where the server's own processor, and not the database, is what runs out.

Both answers carry a `Retry-After` of 1 to 3 seconds, drawn for each answer, so that the refused requests do not all come back together.
A request that is one of several waiting for one shared read, such as the read of a person's session, is refused by its own limit and leaves the read to the others.
A request that joins the renewal of a login or GitHub link waits without a limit once the issuer or GitHub has answered, as the store of the new token does.
The refusal goes out before Dispatch frees the request's `Idempotency-Key`.
The same key can be sent again, and gets `409 IDEMPOTENCY_KEY_IN_FLIGHT` until Dispatch has had a connection to free it.

The limits hold for requests on both parts of the shared pool, the request pool and the system pool, and on the pool of the event log's safe horizon.
They do not hold for the server's own work, for a write of an approved Going row, or on the pools that only open pages, documents, calls to GitHub, room appends or health checks use.

`/metrics` shows the two limits as `dispatch_db_first_connection_wait_bound_seconds` and `dispatch_db_later_connection_wait_bound_seconds`.
For each pool that requests have waited at or go on to, it shows how many of its connections requests have or wait for (`dispatch_db_request_places_taken`), up to how many a new request is let in (`dispatch_db_request_places_limit`), and how many new requests wait for that (`dispatch_db_request_places_waiting`).
[`envoy_dispatch_overload_refusals_total`](/legion/dispatch/running-dispatch/) counts each refused request.
At most once a minute, the server also logs the WARN line `dispatch: refused requests that got no database connection in time`, with `refused`, `first_wait` and `later_wait`, the counts since the last such line.
A refused request writes no ERROR line.

If refusals go on, look for what holds the connections: the [callers that spend the database's time](#caller-share-of-database-time), long statements, and [lock waits](#lock-waits).

## Connection lifetime

The server keeps a database connection for 8 hours, and for up to 2 more that it picks at random for each connection, so that the connections of one start do not all end together.
It closes the connection once its holder has given it back.
A connection that nobody uses for 30 minutes closes before that, except those of the delivery relay, which stay open for their whole time.
The first saves on a new connection are slower, because its Postgres session has nothing cached yet.

`pool_max_conn_lifetime` in `DATABASE_URL` replaces the 8 hours, and then the random part is only what `pool_max_conn_lifetime_jitter` gives.

Postgres gives a session the settings of its role and its database when the session starts.
So a change by `ALTER ROLE ... SET` or `ALTER DATABASE ... SET` reaches a pooled connection of a running server up to 10 hours later.
A process also holds connections outside its pools, to listen for notifications and to send those of the document rooms; no lifetime ends them, so a change reaches them only when they end.
Restart the server's processes to apply it at once.

A process reads the password in `DATABASE_URL` only at its start.
After a change of the password, its open connections go on, and Postgres refuses each new one until the process restarts with the new password.

## Default statement timeout

A session that the server's database role opens in Dispatch's database starts with a `statement_timeout` of 30 seconds.
A migration sets it on the role in that database, so it reaches every process that connects as that role, and an operator's `psql` session too.
A statement that runs or waits past it ends with SQLSTATE `57014`, and its caller fails.

A statement that is known to need longer sets a bound of its own; any other ends at 30 seconds.
Two kinds of connection send another default when they open: the display tree fill's pool sends 1 minute, and `dispatch-seed` sends 0, which is no bound.
Most [lock waits](#lock-waits) of the server pass the default.

The setting reaches only the sessions that start after it.
A connection that a server opened before the migration ran keeps no default until it closes at the end of its [lifetime](#connection-lifetime).

To remove the default, run `alter role <role> in database <database> reset statement_timeout` as that role.
Leave the migration's row in `schema_migrations`: no later run sets the default again while it stands, and a release without the migration's file refuses a database without it.
A session that is open when you run it keeps the 30 seconds until it ends.
A rollback of the image alone keeps the default.

## Caller share of database time

Dispatch charges the database time of a request to one caller as the request ends.
It builds the request's access-log line at the same time.
If the log's queue is full and drops that line, the charge stays.
Requests for which Dispatch builds no line, such as checks on `/healthz`, scrapes of `/metrics`, the dashboard's pages and the dashboard files of the process's own build, are charged to no one.
It only measures: it refuses no request for the time its caller spent.
A request under `/assets/` for a file that this build does not have has a line when Dispatch looks for the file among those of other builds, which the database keeps.
It is charged to its `address`, since Dispatch reads no sign-in for it.
A read of a script's source map has a line too, and is charged to its caller as a request of the API is.
The caller is the first of these that applies:

- `person`: a signed-in person, by login.
  A read or an approved command-bar write that an agent makes for a person's command run is charged to that person, and so is the run's reversal, which the person starts.

- `session`: an agent session, by session id.
  It is the session that the token proves and, with a delegated token, the session that acts.
  With a personal token, a service-account token or the shared token, it is the session that the request names, if the server accepts that session as the one that makes the request.
  Most writes name it in `actor`.
  A request that acts for the token's person can also name it in its session parameter.

- `token`: a personal token or a service-account token, by the token's own id and not its owner.
  A service-account token without an id of its own goes by the uid of its pod, and one with neither is charged to its `address`.

- `address`: the client's address, for every other request, such as one with the shared token and no session.

A session that the server does not accept as the one that makes the request, or that the route does not read, changes nothing: the request is charged as if it did not name that session.
An unchanged answer or decline checks an unproved body's session before charging it.
A write that Dispatch runs again after a conflict is charged once, for the time of all its runs, to the caller of its last run.

Dispatch can answer a repeated keyed request without running it, for example with the result of its first run, with `KEY_COMMITTED` if that run's write was committed and its result was lost, or with `KEY_IN_FLIGHT` if that run has not stored its result.
When a run of the request commits a write or stores its result, Dispatch stores with the key the session that the request names and that this run accepted, or none, in place of what the key held.
If the key holds a session, a repeat that Dispatch answers without running it is charged to that session, provided that it is sent with a personal token, a service-account token or the shared token, and that Dispatch has read the repeat and found it the same.
Every other repeat that Dispatch does not run is charged as its own sender's request.
A release from before migration `20261229043957` does not write the session.
So during a roll, a key that such a process runs again keeps the session of an earlier run, and a repeat is charged to that session.

The time shows in two places:

- The counter `envoy_dispatch_caller_database_seconds_total` holds the seconds for each `caller_kind`.
  It has no series for a single caller.

- The log line `dispatch: caller share` names each caller that held more than a tenth of the time charged in the minute that ended, the largest first.
  A minute with no such caller logs nothing.

```json
{"time":"2026-10-25T05:56:00.003Z","severity":"INFO","message":"dispatch: caller share","minute":"2026-10-25T05:55:00Z","caller_kind":"person","caller":"alice@example.com","db_ms":4210,"share":"0.412","process_db_ms":10218}
```

`db_ms` is the time charged to the caller in that minute, and `process_db_ms` is the time charged to all callers.
`share` is the caller's part of that total, worked out before both times are cut to whole milliseconds.
A request is charged when it ends, so its time counts in that minute.
A statement that still runs at that point, as one of the server's own can after the client leaves, is charged to no one.
Each process reports its own minute, so a share is a share of the process that served the caller.
A process that is told to stop reports each minute that ends before it exits.
The minute in which it exits has no line, and only the counter holds its time.
The server's background work is charged to no one, so a low `process_db_ms` does not show that the database is idle.

## Lock waits

When a statement of the server does nothing but take a lock, it waits past the 30-second default, because the lock's holder can rightly hold it longer.
For example, the write of a whole document version has a longer limit of its own, and it holds its owner's lock until it commits.

The wait still ends in these cases:

- The transaction set a statement bound of its own, and the wait reaches it.
  For example, `POST /api/v1/me/inbox/read`, `POST /api/v1/me/inbox/dismiss` and `PATCH /api/v2/me/marks` wait at most 10 seconds for each lock.
  A bound equal to the session's default counts as the default, and the wait passes it.

- A `lock_timeout` is in force, and the wait reaches it.

- The context of the wait's caller ends.
  A write that runs on after its request ended keeps waiting until its own limit.

- Postgres ends it, for a deadlock or at the transaction's `transaction_timeout`.

The statements after the wait run under the bound that was in force before it.
A statement that also reads or writes rows keeps the bound in force, even where it has to wait for a lock first.
Dispatch sends a few such statements, which read or write only a few rows, as lock waits all the same.
A few locks keep a shorter bound of their own.
For example, a request for some table locks, such as the one that attaches a partition, holds back every session that queues behind it while it waits, so the server gives up soon and tries again later.

The server's code waits through the store's helpers, such as `store.ExecLockWait` and `store.QueueLockWait`, or through the registry of its advisory locks, `advisorystore`.
Preparing a statement can itself wait for a table's lock, so the helpers lift the default before Postgres prepares a statement whose preparation can wait.

## Migration bounds and the lock watch

A migration runs under bounds of its own, not the role's default:

| What | Bound | Constant in `pgmigrate` |
| --- | --- | --- |
| Each statement of a transactional migration | 5 minutes, or the bound that the migration declares or sets for itself | `MigrationStatementTimeout` |
| Each lock wait of a transactional migration | 5 seconds, or the bound that the migration sets for itself | `LockTimeout` |
| The lock that the runner takes on a table before the migration's statements | 2 seconds | `FirstLockTimeout` |
| A migration that drops an index concurrently | 10 minutes, or the bound that the migration declares | `IndexBuildStatementTimeout` |
| Each lock wait of a concurrent index build or drop | 5 minutes; for a build within the 30-second budget below, what is left of it | `IndexBuildLockTimeout` |

A run builds the indexes on tables of up to 64 MiB within one budget of 30 seconds.
Where the budget ends such a build or its lock wait, the run records the build as owed and goes on.
It records a build on a larger table as owed at once.
A server whose roles include `worker` builds the owed indexes in the background ([Migrations](/legion/dispatch/running-dispatch/#migrations)).
Each lock wait of such a build has the longest bound that Postgres takes, almost 25 days.

A few builds have no budget, because their release must wait for them.
They have no statement bound, because a build that ends early leaves its index `INVALID`.
The drop of the index that such a build left has none either.

When a lock wait times out, the runner ends the attempt, logs a warning and tries again.
It stops when those attempts and the pauses between them would pass 3 minutes together (`LockTimeoutRetryBudget`).
A concurrent drop, or a build without the budget, that waited its 5 minutes has spent that already, so the run does not try it again.
Outside the budget, a statement that reaches its statement bound fails with SQLSTATE `57014`, and the run does not try it again either.

What a failure stops depends on what applied the migration:

- With `DISPATCH_MIGRATE_STEP` off, the server's boot fails.

- With `DISPATCH_MIGRATE_STEP=on`, `envoy-dispatch migrate` exits 1.

- A command that migrates before its own work, such as `envoy-dispatch backfill-files`, stops.

- For an owed index that a server builds in the background, the server logs `dispatch: an index build failed` or, where it tries again, `dispatch: an owed index build did not finish; trying again later`, and keeps serving.

The error of a lock timeout names the migration and the runner's bound and, when the lock watch saw them, the lock and the sessions that hold it.
Let the holder finish or end it, then start that run again.

The lock watch reads what a migration's statement waits for while the statement runs.
It dials a connection of its own, outside every pool, and closes it when the statement returns.
The watch of a background build of an owed or search index takes a connection of the index builds' own pool instead.
The watch of a meaning graph build, or of the drop of a retired index, takes one of the system pool, the larger part of the shared pool.
Where that pool is too small for the watch of a graph build, the build has none.
When an attempt runs past what is left of the run's 3 minutes, the watch cancels the migration's own statement if that statement waits for an `ACCESS EXCLUSIVE` lock on a table or index, or waits for any lock while the migration holds an `ACCESS EXCLUSIVE` lock on a table or index that existed before the attempt.
The reads that queue behind such a lock then go on.
The only other session that a run cancels is that of the background job for owed index builds, where that session's lock on a table or index is in the migration's way.

A long index build or drop can also pass the limits of a `gcp:Dispatch` deployment:

- With the migrate step off, the startup probe stops a container that does not serve within 30 minutes of its start, so it can stop a server while it applies a migration.
  This probe stops no background index build.
  The build of an owed index starts only once the server serves, and a server that stops leaves each background build that it has already sent running in Postgres.
  The server asks Postgres to cancel the migration's statement as it stops, but it can exit before it sends that request.
  A cancelled build leaves its index `INVALID`.
  The next run records that build as owed, and the background job drops the index and builds it again.
  Where the release must wait for the build, the next run itself does both.

- With the migrate step on, the migrate Job ends at its deadline, 30 minutes by default, and sends Postgres no cancel.

Postgres runs a statement on after its client is gone, unless the instance sets `client_connection_check_interval`.
That statement keeps its advisory lock, and the next run waits for the lock until the statement ends.
