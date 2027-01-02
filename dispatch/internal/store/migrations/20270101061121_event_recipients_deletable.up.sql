-- pgmigrate:non-transactional
-- Serves the deletion pass of event_recipients (DeleteUnlistedRecipients): the rows that it can delete, and none of a
-- comment's event, each of which stays for good, so that the pass does not read more as those rows grow.
-- event_recipients_unlisted stays beside it, because the pass of the build before reads that one.
create index concurrently if not exists event_recipients_deletable
    on public.event_recipients (event_id)
    where comment_id is null and (addressee_kind = 'role' or not person_words);
