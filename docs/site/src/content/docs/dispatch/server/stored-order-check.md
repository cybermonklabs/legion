---
title: Stored-order check
---
## Stored-order check

`envoy-dispatch stored-order [--artifact <uuid>]... [--since <RFC 3339 time>]` reads, and never writes, whether each document's stored history replays:
folding its `doc_updates` rows in version order must give every row's `content_changed` (measured against the render the rows before it fold to, true when either side does not render) and every version's markdown at its `doc_update_version`, and no row may be stored ahead of one it depends on.
A row after which the fold parks structs is that only when no later row carries what it parked again:
the room stores a peer's edit that arrives ahead of the edit it builds on at once, so a restart keeps it, and the commit that integrates it once that edit arrives stores it again, so for each such row the check copies the fold of the rows before it twice, replays on both copies the rows up to the one that integrated what the row parked, one copy without what the row parked, and reports the row as `pending` only when the two copies differ.
A row still parked when the history ends is counted as `awaiting`, not a mismatch:
the store alone cannot tell an edit whose predecessor has not arrived from a dependency never stored, and a dependency the room held and the store lost also leaves every later version rendering text the fold lacks.
It reads `DATABASE_URL` as the other subcommands do and runs no migration; with no `--artifact` it checks every document.
Each document is read in one repeatable-read transaction, which stays open while the check renders the document at every checked update:
tens of thousands of updates hold one snapshot for minutes, and an open snapshot on the primary holds back vacuum.
On production, pass `--since` or point `DATABASE_URL` at a read replica.

