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
While the pass is paused, or a rollback holds its advisory lock, it checks again about once a minute.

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

### Roll back to the earlier schema

Dispatch can go back to `legion-envoy-v64.5.0` or a later release with no script: those releases read a shortened text through `document_block_history` and save through `document_block_text_store`.
Every older release writes the column `text`, so run `packages/envoy/scripts/rollback-block-texts.sh` before you go back to one.
It restores shortened block texts from their versions, checks each SHA-256, renames `kept_text` back to `text`, and removes the records of the range migrations that were applied.
A later upgrade applies those migrations again.

Use a checkout that holds the script and its migration files.
Connect with libpq's `PGHOST`, `PGPORT`, `PGDATABASE` and `PGUSER`, and supply the password through `PGPASSFILE` or `PGPASSWORD`.
The database role must own the affected tables and views.

1. Deploy `legion-envoy-v64.5.0` or a later release that does not hold the migration `20261229071433_document_block_texts_kept_text`, and wait until it alone serves.
   A server that holds the migration applies it again at each start, and then the older release fails at its first save of a block's text.

2. Pause the pass:

   ```sh
   psql -X --no-password -v ON_ERROR_STOP=1 -c \
     'update public.document_block_text_compaction set paused = true where singleton'
   ```

3. Restore the texts and undo the schema change:

   ```sh
   packages/envoy/scripts/rollback-block-texts.sh --batch-size 100
   ```

4. Right before the deploy, check that the table has the column `text`:

   ```sh
   psql -X --no-password -v ON_ERROR_STOP=1 -At -c \
     "select count(*) from information_schema.columns where table_schema = 'public' and table_name = 'document_block_texts' and column_name = 'text'"
   ```

   Where this prints `0`, a server that holds the migrations started after step 3 and applied them again.
   Go back to step 1: the pass is paused after those migrations too.

5. Deploy the older release.

The script holds the pass's advisory lock across its restore batches.
Each batch commits independently, and each progress notice follows that commit.
Restart the same command after an interruption.
A repeated run after success reports that the original column already exists.
The batch size defaults to 100 and accepts an integer from 1 to 999999.

After the restore, the script waits until no session holds a snapshot or an open write from before its end, at most 300 seconds or the number of seconds that `--snapshot-wait` gives.
A snapshot from before the restore would read a shortened text as removed once the schema has changed.
Where a transaction outlasts the wait, such as a `pg_dump`, the script stops and names the sessions: the texts are restored, and the schema is unchanged.
End those transactions or wait for them, then run the command again.

A missing version, a changed slice or a remaining mark fails the command before the rename.
Earlier committed batches remain restored.
Read the failing row's version with `select artifact_version_text(artifact_id, shortened_version)` from `document_block_texts`, selecting that row by its artifact, block and version.
The row's `shortened_offset` and `shortened_length` select bytes of that version's UTF-8 Markdown, starting at byte one.
Its `shortened_sha256` identifies the exact block text to recover from a backup.
Recover the version text that reproduces that slice and digest before restarting.
The final schema changes acquire their locks without waiting and release all acquired locks between attempts.
A busy database can make that step fail after 30 seconds.
Restart the command when the locks are available.
Validation scans for remaining marks before the final exclusive lock, while reads and saves can continue.

To give up a rollback and stay on this release, drop the constraint that a failed run can leave on the table, and only then start the pass again:

```sh
psql -X --no-password -v ON_ERROR_STOP=1 --single-transaction -c "set lock_timeout = '5s'" -c \
  'alter table public.document_block_texts drop constraint if exists document_block_texts_rollback_whole' -c \
  'update public.document_block_text_compaction set whole_due_at = null, whole_artifact = null, whole_block = null, whole_version = null where singleton'
```

While that constraint stands, every batch that shortens a text fails.
Clearing `whole_due_at` and the pass's place makes a pass over the whole table start at once at its first row, so it shortens every restored text again.
