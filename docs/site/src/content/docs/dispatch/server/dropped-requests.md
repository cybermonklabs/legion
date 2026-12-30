---
title: Dropped requests
---
## Dropped requests

When a client ends its request while one of the request's statements runs, Dispatch cancels that statement.
It keeps the database connection for the next request if Postgres takes the cancel and the statement ends, on a cancel or with its own result, both within 3 seconds (`store.AbortedStatementBound`).
Postgres has taken the cancel once it closes the cancel's own connection.
Otherwise, or where the cancel's own connection is refused or reset, Dispatch closes the database connection, as it does at a statement's own deadline.
Over TLS, a reset can also count as that close ([A cancel that comes late](#a-cancel-that-comes-late)).
The request's [access line](/legion/dispatch/server/access-log/) reads `499`.
[`dispatch_db_dropped_statements_total`](/legion/dispatch/server/metrics/#dropped-statements-and-foreign-cancels) counts what became of each such statement's connection.

### A socket whose client leaves

When a live socket ends, the statements of its subscriptions keep their connections by the same rule.
So does the read, every 15 seconds, of whether a document socket's caller may still see the document's project.
The read of who a socket's caller is runs to its end, because other requests can wait for the same answer.
The socket's access line still reads `101`.

### A connection that closes while its statement runs

The connection keeps its place in the pool until Postgres has ended the session, for up to 15 seconds more.
On the `room-appends` pool the place is free at once, except where the append was stopped while it opened its transaction, waited for the document's lock or first read the document's state.
On the `health` pool it is free at once while no other of its connections is still closing, and the connection budget counts that one.
A statement that runs on past that is no longer counted in the pool, so the process can then hold more sessions than its connection budget allows for.

### A cancel that comes late

The rule holds for a direct connection to Postgres and for the Cloud SQL Auth Proxy, with one exception.
The proxy can pass a cancel on and then lose its own link to Postgres before Postgres signals the session.
It closes the cancel's connection as after any other cancel, so Dispatch keeps the database connection.
The cancel can then end one later statement or batch on that connection, of any request or background pass of the same process.
That statement fails with SQLSTATE `57014`, its transaction rolls back unless its `COMMIT` is already stored, and [`dispatch_db_foreign_cancels_total`](/legion/dispatch/server/metrics/#dropped-statements-and-foreign-cancels) counts it.
Behind any other proxy, nothing is promised.
Over TLS, Dispatch also keeps the database connection where the cancel's connection ends without a `close_notify` from Postgres.
It cannot always tell a `close_notify` from another TLS record, so a reset after such a record can count as a close too, although a cancel's connection that is reset otherwise costs the database connection.
Nothing is promised in either case.

### Connections that Dispatch never keeps

A statement on the health, room-appends, listener or lease pool closes its connection when its request ends.
So does a statement that takes a session-level advisory lock and fails.

### A statement that fails while it is prepared

Postgres keeps the name of a statement that it has parsed and then fails to describe, on a cancel or at the statement's timeout for example.
Dispatch closes that name before the failed statement answers, since a later statement with the same text on that connection would fail with SQLSTATE `42P05` or `26000`.
It takes up to 3 seconds more for this, and closes the connection if Postgres refuses or does not answer.
The health, room-appends, listener and lease pools give it only the time that the statement has left.

### What a statement leaves on its connection

Postgres keeps the prepared copy of a statement that failed or was cancelled, or that a full statement cache evicted.
Dispatch removes it when the connection goes back to its pool, and before a `COMMIT`, so that no later request does so on its own time.
When the connection goes back, Dispatch waits up to 3 seconds for Postgres, and otherwise closes the connection and logs a warning.
Before a `COMMIT` it waits as long as the transaction may still run, and otherwise sends no `COMMIT` and the write rolls back.

A client that leaves in the instant before Dispatch sends a `BEGIN` or a `COMMIT` still costs its connection.
Nothing was sent then, so a write whose `COMMIT` this meets is rolled back, and neither metric counts the connection.

### A document edit whose client leaves

Where `COMMIT` was not sent, or Postgres refused it with an error that proves the rollback, the edit is rolled back, and the document stays open for its other editors with their pending updates.
Where `COMMIT` was sent and its answer was lost, or was an error that can also follow a stored commit, nobody knows whether the edit was stored, so the document's room closes and loads again from the database.
A room that already showed its editors a repair which was then not stored closes too, before a waiting edit goes on, since that edit would build on the lost repair.
