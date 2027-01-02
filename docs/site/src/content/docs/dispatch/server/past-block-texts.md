---
title: Past block texts
---
## Past block texts

A block's text is stored for each version of its document that changed the block.
A background pass keeps the newest text of each block whole, and in place of a past text it stores where that text stands in its version, with its SHA-256.
Every read gives the same text before and after the pass.

### Start and pause the pass

The pass starts paused and reads `public.document_block_text_compaction.paused` before each batch.
Start it 12 hours or more after the deploy that applied the migration `20261229110500`: a version that was younger than that at the migration has no `texts_written_at`, so a pass started earlier leaves its texts whole until the next pass over the whole table, seven days later.
Start or resume it with:

```sh
psql -X --no-password -v ON_ERROR_STOP=1 -c \
  'update public.document_block_text_compaction set paused = false where singleton'
```

Pause it at a batch boundary with:

```sh
psql -X --no-password -v ON_ERROR_STOP=1 -c \
  'update public.document_block_text_compaction set paused = true where singleton'
```

The statement waits for a running batch, at most about six seconds, and no batch shortens a text once it returns.
A batch takes that long only for one large version whose text is slow to rebuild, and no read or save waits for that part of it.
While the pass is paused, it checks again about once a minute.

One server process at a time runs two kinds of pass:

- A short pass reads only the documents with a block text written after the last short pass began, less 13 hours (`document_block_versions.texts_written_at`).
  A past text is shortened once its version is 12 hours old, and the 13th hour covers a write that was still open when that pass began.
  The next one is due six hours after the last one began, or went on after a restart, and an hour after the last one ended at the earliest, so that the pass over the whole table gets its turn.

- A pass over the whole table is due about seven days after the last one.
  It finds the past texts that no short pass is told of, such as those that an earlier release wrote, tries skipped versions and texts again, and lets a due short pass go first between two batches.
  While the list for a short pass fails, that list is asked for again a minute after the pause that follows it, and the pass over the whole table goes on.

The same row of `document_block_text_compaction` says when each kind is due (`changed_due_at`, `whole_due_at`).
It also names the last text that an unfinished pass over the whole table read (`whole_artifact`, `whole_block`, `whole_version`), and the last document that an unfinished short pass finished (`changed_artifact`), with the time when that pass began (`changed_began`).
After a restart, a pause or a move to another process, each pass goes on from there.
A document before the place of a short pass that changes in the meantime belongs to the next one.

The pass shares `DISPATCH_MEANING_FILL_DUTY` (default `0.25`) and `DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND` (default `2097152`) with the existing fill workers.
The second setting counts what the whole database writes to its log, so a busier database slows the pass.
However busy it is, that rate never makes the pass rest longer than 19 times its last batch, so it leaves the pass at least 5% of the time.
Dispatch reads these settings at startup.
Restart Dispatch to apply a setting change.

Every 30 seconds and at the end of a pass, the progress log reports `pass`, `shortened`, `rows_skipped`, `versions_skipped`, `versions_damaged`, `scanned`, `artifact`, `block` and `version`.
The line at the end of a pass adds `took`.
The pass goes past what it cannot shorten, and names the document (`skipped_document`) and the version each time:

- A version whose rebuild ran out of time keeps all its texts whole and counts in `versions_skipped`.

- A version that the server cannot rebuild, because its stored form is damaged, keeps all its texts whole and counts in `versions_damaged`.
  Its line is an error and holds the server's own error: recover that version from a backup.

- A text whose update ran out of time, because another transaction held its row, stays whole alone, and the line names its block (`skipped_block`).

A pass does not go past a row of `document_block_texts` whose stored text is damaged on the disk.
It stops there and logs `dispatch: block text compaction failed` with the server's error each minute.
Short passes still run where the pass over the whole table stopped, but where a short pass stopped, neither kind goes on.
Recover the row from a backup.

A read refuses a past text whose version is missing, or whose own bytes there have changed.
In the row of `document_block_texts`, `shortened_offset` and `shortened_length` select the bytes of `artifact_version_text(artifact_id, shortened_version)`, starting at byte one, and `shortened_sha256` identifies the text to recover from a backup.

### Go back to an earlier release

Every release from the [rollback floor](/legion/dispatch/server/processes/#two-builds-at-once) on reads and saves block texts after the pass too, so going back to one needs no script.
