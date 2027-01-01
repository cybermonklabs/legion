---
title: Stored-order check
---
## Stored-order check

Run `envoy-dispatch stored-order [--artifact <uuid>]... [--since <RFC 3339 time>]` to check stored document history.
Without `--artifact`, exit 0 can leave documents `unchecked`, with no version compared: read `mismatched=` and `unchecked=` in the last line.
An `awaiting` row is not a mismatch.
An update that is stored as a change of content and leaves the text as it was is not a mismatch either: its process stores a change where another process's update came in that the edit was not measured on.
The document's line counts such updates in `same_text`.
A dependency that the room held and the store lost can leave later versions that still hold it rendering text that the fold lacks.
The room stores an out-of-order edit that waits for its dependency, so that a restart need not lose it, and the commit that integrates the edit can store it again.
A version saved before a change of the Markdown renderer keeps its older spelling, which is no mismatch where its markdown, rendered again by this build, gives the fold's render.
To check one build, pass its test window's start as `--since` so earlier updates are not compared; a refusal, and a version that rests on an earlier loss, still show.
Read `versions_compacted` before treating a clean result as coverage of the whole window: compaction can remove the updates that a version needs.
`versions_compacted=0` does not show that every update of the window was checked: compaction folds updates into the base, which is not checked.

Each document's repeatable-read snapshot stays open while the check renders its updates, which can hold back vacuum on the primary.
On production, point `DATABASE_URL` at a read replica whose `hot_standby_feedback` is off, and run the check again where the standby cancels it; where there is none, keep the check short with `--since`.

