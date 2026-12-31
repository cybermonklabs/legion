---
title: Dropped requests
---
## Dropped requests

When a client ends its request while one of the request's statements runs, Dispatch closes the statement's database connection, as it does at a statement's own deadline.
The Postgres driver sends one cancel for the statement as it closes the connection.
No later statement runs on that connection, so the cancel can end nothing else.
The pool opens a new connection when it next needs one, so a burst of dropped requests costs one new connection each.
The request's [access line](/legion/dispatch/server/access-log/) reads `499`.

A statement that takes a session-level advisory lock and fails closes its connection too, also where its client stays.

### A socket whose client leaves

When a live socket ends, the statements that its subscriptions run close their connections in the same way.
So does the read, every 15 seconds, of whether a document socket's caller may still see the document's project.
The read of who a socket's caller is runs to its end, because other requests can wait for the same answer.
The socket's access line still reads `101`.

### A connection that closes while its statement runs

The connection keeps its place in the pool until Postgres has ended the session, for up to 15 seconds more.
On the `room-appends` pool the place is free at once, except where the append was stopped while it opened its transaction, waited for the document's lock or first read the document's state.
On the `health` pool it is free at once while no other of its connections is still closing, and the connection budget counts that one.
A statement that runs on past that is no longer counted in the pool, so the process can then hold more sessions than its connection budget allows for.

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

A client that leaves in the instant before Dispatch sends a `BEGIN` or a `COMMIT` costs its connection too.
Nothing was sent then, so a write whose `COMMIT` this meets is rolled back.

### A document edit whose client leaves

Where `COMMIT` was not sent, or Postgres refused it with an error that proves the rollback, the edit is rolled back, and the document stays open for its other editors with their pending updates.
Where `COMMIT` was sent and its answer was lost, or was an error that can also follow a stored commit, nobody knows whether the edit was stored, so the document's room closes and loads again from the database.
A client that leaves while the `COMMIT` runs loses its answer in this way.
A room that already showed its editors a repair which was then not stored closes too, before a waiting edit goes on, since that edit would build on the lost repair.
