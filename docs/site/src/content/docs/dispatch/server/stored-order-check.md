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

The oldest retained row is the base: compaction folds older history into it and a rebuild seeds the history there, so its own class is not checked and a version recording an update below it is compared with nothing.
Compaction runs on its own, and no setting holds it off:
a resident room's rows fold once 16 of them are older than two minutes or one is older than fifteen minutes, and an hourly sweep folds every document due that rule.
So a version created inside the checked window can record an update a compaction has already folded into the base.
The check counts those versions `versions_compacted` and prints a reason naming the base;
a document's first version, recorded before any row of it was stored, names no update and is skipped as it always was.
A document the counted versions leave with no version compared is `unchecked`, never clean, whatever classes the fold measured, and a document with versions at or above the base is clean only on what it compared.
A history a prune rewrote after the base (a checkpoint standing, a gap, a version past the head or behind an earlier one) is refused.
`--since` folds rows and versions created before that time without checking them, so history an earlier build wrote is not read as this build's:
run it with the start of the window under test, and read `versions_compacted` for how much of that window a compaction folded away.

A version this renderer version wrote is compared with the fold's render by md5 and length alone.
A version another renderer version wrote, or none stamped (`renderer_version`), whose md5 or length differs is a mismatch only where its markdown, read and rendered again by this build, does not give the fold's render (`judgeRespelledVersions`, `internal/dispatch/docs/storedorder.go`):
a change to `pmdoc`'s Markdown output leaves every version stored before it in its renderer's spelling of the same tree, which is no mismatch.

Every line the check itself writes starts with `stored-order: `; the error and usage text Go's `flag` package writes, for a flag it refuses or for `-h`, does not.
A document's line reads `<uuid> base=… updates_checked=… updates_skipped=… versions_checked=… versions_skipped=… versions_compacted=… mismatches=…`, with `compacted="<reason>"` for a document whose versions record updates below its base, `awaiting="<reason>"` for one holding rows still parked, and `refused="<reason>"` for a refused document.
Each mismatch has a line of its own, the document's `<uuid>` and then `class update=… stored=… expected=…`, `pending update=… parked_items=… parked_delete_ranges=…`, or `version number=… doc_update_version=… stored_md5=… stored_length=… fold_md5=… fold_length=…`, where `fold_renders=false` replaces the two fold fields when the fold does not render.
A document the check cannot read gets the line `<uuid> error (<cause>)` in place of its own.
The last line is a summary (`documents=… clean=… mismatched=… refused=… failed=… unchecked=…`).
It prints no document text.
A document whose check compared no update and no version, one whose versions inside the window all sit below the base included, is `unchecked`, never clean.
Exit 0 when every document checked is clean, 1 on any mismatch, refusal, read failure, missing `DATABASE_URL`, unchecked document `--artifact` names, or a run that checked no document at all (an empty database included), 2 on a usage error.
So exit 0 always means the check compared something.

`packages/envoy/loadtest/browsertype` is the browser side of a load test this check judges:
it connects peers to documents' rooms as people, each named in the server's identity header (`-identity-header`, `X-Dispatch-User` by default, on a server run with `DISPATCH_IDENTITY=header:X-Dispatch-User` and `DISPATCH_IDENTITY_HEADER_TRUSTED=1`, since a room admits no agent token), and types inside existing paragraphs at a set rate (`browsertype -h` lists its flags).
A paragraph whose text holds a `-protect` value (repeatable) is never edited, so the text a load generator's own writes quote stays as it wrote it.

