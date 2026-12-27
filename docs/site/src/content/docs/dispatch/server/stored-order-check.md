---
title: Stored-order check
---
## Stored-order check

Run `envoy-dispatch stored-order [--artifact <uuid>]... [--since <RFC 3339 time>]` to check stored document history.
An `awaiting` row is not a mismatch: stored history cannot distinguish an edit whose predecessor has not arrived from one whose dependency was never stored.
A dependency that the room held and the store lost can also leave later versions that still hold it rendering text that the fold lacks.
The room stores an out-of-order edit before its dependency arrives so a restart cannot lose it, and the commit that integrates the edit can store it again.
A version saved before a change of the Markdown renderer keeps its older spelling, which is no mismatch where its markdown, rendered again by this build, gives the fold's render.
To check one build, pass its test window's start as `--since` so earlier updates are not compared; a refusal, and a version that rests on an earlier loss, still show.
Read `versions_compacted` before treating a clean result as coverage of the whole window: compaction can remove the updates that a version needs.

Each document's repeatable-read snapshot stays open while the check renders its updates, which can hold back vacuum on the primary.
On production, pass `--since` or point `DATABASE_URL` at a read replica.

