---
title: Envoy read service
parent: envoy
depends_on:
  clock: build
  contracts: build
  envoy: build
  envoy-listener: build
paths: [.dispatch/architecture/envoy-read-service.md, packages/envoy/cmd/catchup, packages/envoy/internal/catchup]
---

The service answers the sessions of the native path: their heartbeats, and the calls by which each says what it follows, gets its mail, confirms it and turns a copy down.

| Part | What it does | What it may use of the others |
| --- | --- | --- |
| `internal/catchup` | The logins, the subscriptions, the places and the metrics | All of them |
| `internal/catchup/calls` | Answers what a session asks | `lists`, `topics`, `chains`, `copies`, `forms`, `stores`, `mailrules`, `listentry` |
| `internal/catchup/duties` | What one replica at a time does for all sessions | `lists`, `stores` |
| `internal/catchup/lists` | Keeps one session's list right across the log, its copy and fan-out's row | `forms`, `stores`, `mailrules`, `listentry` |
| `internal/catchup/topics` | Judges what a session may follow | `stores`, `mailrules` |
| `internal/catchup/chains` | Reads what a session lacks of one mailbox, and asks the reader of old copies for the rest | `copies`, `stores`, `mailrules` |
| `internal/catchup/oldmail` | Reads old copies for all sessions through the one consumer of the mailboxes | `backlog`, `chains`, `copies`, `lists`, `stores` |
| `internal/catchup/backlog` | Decides which old copies to read next, and what a session hears of them | None |
| `internal/catchup/copies` | Reads one stored entry of a mailbox, and says what of it a session may get | None |
| `internal/catchup/forms` | Turns stored values into those of the rules and back | `stores`, `mailrules`, `listentry`, `jsonobject` |
| `internal/catchup/stores` | Reads and writes the stores of the session mail | `listentry`, `jsonobject` |
| `internal/catchup/listentry` | The form of a list's entry in the log, which fan-out reads too | `jsonobject` |
| `internal/catchup/jsonobject` | Reads and writes a JSON object and keeps the fields that this build does not know | None |
| `internal/catchup/mailrules` | Decides, from the facts that it is given | None |

`packages/envoy/ARCHITECTURE.md` has their invariants, the stores and the rights on them.
