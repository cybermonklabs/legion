---
title: Dropped requests
---
## Dropped requests

When a client ends its request while one of the request's statements runs, Dispatch cancels that statement.
It keeps the database connection for the next request if Postgres takes the cancel and the statement ends on a cancel, both within 3 seconds (`store.AbortedStatementBound`).
Otherwise, or where the cancel's own connection is refused, it closes the connection, as it does at a statement's own deadline.
The request's [access line](/legion/dispatch/server/access-log/) reads `499`.
[`dispatch_db_dropped_statements_total`](/legion/dispatch/server/metrics/#dropped-statements-and-foreign-cancels) counts what became of each such statement's connection.

### A socket whose client leaves

When a live socket ends, the statements of its subscriptions keep their connections by the same rule.
So does the read, every 15 seconds, of whether a document socket's caller may still see the document's project.
The read of who a socket's caller is runs to its end, because other requests can wait for the same answer.
The socket's access line still reads `101`.

### A connection that closes while its statement runs

The connection keeps its place in the pool until Postgres has ended the session, for up to 15 seconds more.
A statement that runs on past that is no longer counted in the pool, so the process can then hold more sessions than its connection budget allows for.

### Connections that Dispatch never keeps

A statement on the health, room-appends, listener or lease pool, and a statement that takes a session-level advisory lock, close their connection when their request ends.

### A statement that fails while it is prepared

Postgres keeps the name of a statement that it has parsed and then fails to describe, on a cancel or at the statement's timeout for example.
Dispatch closes that name before the failed statement answers, since a later statement with the same text on that connection would fail with SQLSTATE `42P05` or `26000`.
It takes up to 3 seconds more for this, and closes the connection if Postgres refuses or does not answer.
The health, room-appends, listener and lease pools give it only the time that the statement has left.

### A document edit whose client leaves

Where `COMMIT` was not sent, or Postgres answered it with an error, the edit is rolled back, and the document stays open for its other editors with their pending updates.
Where `COMMIT` was sent and its answer was lost, nobody knows whether the edit was stored, so the document's room closes and loads again from the database.
A room that already showed its editors a repair which was then not stored closes too, before a waiting edit goes on, since that edit would build on the lost repair.
