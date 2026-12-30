---
title: Database limits
---

Dispatch shows which callers spend the database's time.

## Caller share of database time

Dispatch charges the database time of each request that writes an access-log line to one caller.
Requests that write no line, such as checks on `/healthz`, scrapes of `/metrics` and the dashboard's pages and files, are charged to no one.
It only measures: it refuses no request for the time its caller spent.
The caller is the first of these that applies:

- `person`: a signed-in person, by login.
  A read, an approved command-bar write or a routed reversal that an agent makes for a person's command run is charged to that person.

- `session`: an agent session, by session id.
  It is the session that the token proves and, with a delegated token, the session that acts.
  With a token that proves no session, it is the session that the request names, if the server accepts that session as the one that makes the request.
  Most writes name it in `actor`.
  A request that acts for the token's person can also name it in its session parameter.

- `token`: a personal token or a service-account token, by the token's own id and not its owner.

- `address`: the client's address, for every other request, such as one with the shared token and no session.

A session that the server does not accept as the one that makes the request, or that the route does not read, changes nothing: the request is charged as if it did not name that session.
An unchanged answer or decline checks an unproved body's session before charging it.
A write that Dispatch runs again after a conflict is charged once, for the time of all its runs, to the caller of its last run.

Dispatch can answer a repeated keyed request without running it, for example with the result of its first run, with `KEY_COMMITTED` if that run's write was committed and its result was lost, or with `KEY_IN_FLIGHT` if that run has not stored its result.
When a run of the request commits a write or stores its result, Dispatch stores with the key the session that the request names and that this run accepted, or none, in place of what the key held.
If the key holds a session, a repeat that Dispatch answers without running it is charged to that session, provided that it is sent with a token that proves no session, and that Dispatch has read the repeat and found it the same.
Every other repeat that Dispatch does not run is charged as its own sender's request.

The time shows in two places:

- The counter `envoy_dispatch_caller_database_seconds_total` holds the seconds for each `caller_kind`.
  It has no series for a single caller.

- The log line `dispatch: caller share` names each caller that held more than a tenth of the time charged in the minute that ended, the largest first.
  A minute with no such caller logs nothing.

```text
level=INFO msg="dispatch: caller share" minute=2026-10-25T05:55:00Z caller_kind=person caller=alice@example.com db_ms=4210 share=0.412 process_db_ms=10218
```

`db_ms` is the time charged to the caller in that minute, and `process_db_ms` is the time charged to all callers.
`share` is the caller's part of that total, worked out before both times are cut to whole milliseconds.
A request is charged when it ends, so all of its time counts in that minute.
Each process reports its own minute, so a share is a share of the process that served the caller.
A process that is told to stop reports each minute that ends before it exits.
The minute in which it exits has no line, and only the counter holds its time.
The server's background work is charged to no one, so a low `process_db_ms` does not show that the database is idle.
