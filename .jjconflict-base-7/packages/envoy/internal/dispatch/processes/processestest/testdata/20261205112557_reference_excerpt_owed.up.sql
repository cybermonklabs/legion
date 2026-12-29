-- 20261205112557_reference_excerpt_owed.up.sql
-- One row per document whose version a writer could not cut in its request - one of more than
-- 2,000 blocks written through the upload path, or an upload whose replacement left the document
-- as it was - holding that version: the document owes every mention row it writes in refs an
-- excerpt of that version, in one row rather than in a null excerpt_version on each mention row
-- (dispatch://INFRA-7808). The document is owed while this row's version is above its freshness
-- (reference_excerpt_freshness, missing reads as 0), so a record that moves the freshness to the
-- version, of this build or of the release before, ends it.
--
-- Its writers: refs.OweExcerpts, which the version write queues in place of setting every mention
-- row null (docs' replaceVersionRefs), raises it to the version and never lowers it; each recorder
-- of this build (refs.QueueRecordExcerpts and refs.RecordExcerpts) deletes it where the version it
-- records is at or above this row's. Its readers, each through its key: refs.StoredExcerpts, which
-- serves no excerpt of an owed document; the retry reads (refs.NextExcerptRetry,
-- refs.NextExcerptRetryAt), which count it as owing; refs.ExcerptsMoved, which answers an owed
-- document's mentions as serving nothing before the record; and refs.MarkStaleExcerpts, which
-- leaves out a document whose row holds its latest version. The drift (refs.DriftedExcerptsAt),
-- which lists an owed document that holds a mention, reads the table whole, since it holds a row
-- only while a document waits for its pass, and the rows the release before's records leave.
--
-- It has no foreign key, as reference_excerpt_freshness (20261204150510) has none:
-- refs.ForgetDocument deletes the row of the document it removes, and rebuild-refs' orphan sweep
-- (refs.sweepOrphans) the row of a document that is gone, so the census sizes no table for it. It
-- holds a row only while a document waits for its pass, and a row the release before's record
-- leaves behind at or below the freshness it wrote, and has no index but its key. The release
-- before never reads or writes it.
--
-- server_processes (migration 0135) gains excerpts_owed_by_document: true for a process of this
-- build, which reads the owed state from this table as well as from each refs row
-- (processes.ExcerptsOwedByDocument), and null, the default, for a row of a build before it,
-- which names its columns and not this one and reads the owed state from each refs row alone.
-- While a live row reads null, a version that owes its document also sets every mention row null
-- (refs.ClearExcerpts), as that build's writers do (processes.ExcerptsOwedByRow). The column has
-- no default to record, so the ALTER takes ACCESS EXCLUSIVE on server_processes only for the
-- catalog write and rewrites no row; a heartbeat waits for the commit. The new table is named by
-- no earlier release. Nothing existing is refused or rewritten.
create table reference_excerpt_owed (
  artifact_id uuid primary key,
  version integer not null
);

alter table server_processes
  add column excerpts_owed_by_document boolean;
