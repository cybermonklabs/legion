---
title: What is still open from before a project was hidden
---
## What is still open from before a project was hidden

A project is hidden from the moment at which it turns private.
A request or a transaction that began before that moment can still leave a row readable that belongs to the project, until a repair has put the row's stored keys right.
The same holds for the moment at which a member is limited.
An operator asks what is still open from before a moment:

```sh
envoy-dispatch privacy-open --before <RFC 3339 time>
```

Take the time from the database, after the write that hides the project has committed (`select clock_timestamp()`).
The command prints one line for each kind of which something is open, with how many there are and the time of the oldest where one is known:

```text
$ envoy-dispatch privacy-open --before 2026-12-28T04:00:00Z
pull request words: 3, oldest 2026-12-28T03:58:12Z
transaction: 1, oldest 2026-12-28T03:59:41Z

$ envoy-dispatch privacy-open --before 2026-12-28T04:00:00Z
nothing from before 2026-12-28T04:00:00Z is open

$ envoy-dispatch privacy-open --before 2026-12-28T04:00:00Z
requests from before can run until 2026-12-28T04:11:00Z
```

A request decides at its start whether anything is private, and a write can run for 11 minutes.
So a transaction or a mark counts as from before when it began up to 11 minutes after the moment, and before those 11 minutes are over the command says until when such requests can run.

| Line | What is open | What ends it |
| --- | --- | --- |
| `agent links` | Links of an agent that changed its project | The server repairs them, a batch each second |
| `pull request issues` | A pull request whose issues are being worked out | The server settles it |
| `undelivered messages` | A message about undelivered events whose keys wait for a repair | The server repairs it |
| `pull request words` | A pull request with words, or commits of a later push, that Dispatch has not read | The server reads them from GitHub |
| `row rules and keys` | A table without its row security, a key check that is not validated, or a key fill that has not ended. The line names the first one | The key fill, or an operator |
| `transaction` | A transaction that has not ended | Its session |
| `requests` | Requests from before the moment that can still run | The time that the line names |

An idle session is no open transaction.
A transaction whose start the database does not show counts, and so does a prepared one.
Three things that can run for hours count as nothing, because they leave no mark: a dump by a login of `dispatch_dump_reader`, an autovacuum, and `create index concurrently`.
A dump by any other login counts until it ends.

It reads `DATABASE_URL` as the other subcommands do, runs no migration and writes nothing.
Run it as the login that owns the tables, as the server does: it refuses a login that row security hides a mark from, and to a login without `pg_read_all_stats` the start of every other login's transaction is hidden, so it counts each of them.
It exits 0 only where nothing is open;
1 where something is, and where `DATABASE_URL` is unset or the database cannot be read, with the reason on stderr;
and 2 on a usage error.
