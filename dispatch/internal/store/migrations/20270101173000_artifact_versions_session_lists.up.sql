-- pgmigrate:non-transactional
-- Visit each different list of sessions that a document's versions name once, at the first version that has it.
--
-- A write that reaches the sessions which a document credits reads them before its commit
-- (recipients.DocumentCreditsSQL). A document can have thousands of versions by a few sessions, and this index finds
-- each list of sessions without a read of every version. That read asks the catalog whether this index is valid, and
-- reads every version until it is, so the release may serve while the background job still builds it.
--
-- The key starts with uuid_send(artifact_id), which takes as much room as artifact_id and which no other index has.
-- With artifact_id there, Postgres can take the index by artifact_id and number for a step of that read, and then the
-- step reads every version that is left.
--
-- The key holds a hash of the list, not the list: a long list would pass the size limit of an index entry, and the
-- save of the version would then fail. It leaves out the other fields of an author, which can change while the
-- session stays the same. In its default lax mode the path raises no error on any JSON, so the index refuses no write.
create index concurrently if not exists artifact_versions_session_lists
    on public.artifact_versions (
        uuid_send(artifact_id),
        (md5((jsonb_path_query_array(authors, '$[*] ? (@.kind == "session").id'))::text)::uuid),
        number
    );
