-- pgmigrate:non-transactional
-- Plain source and target keys keep mention-suppression probes indexed under row security.
create index concurrently if not exists comment_block_refs_source_target
    on public.comment_block_refs (comment_id, to_kind, to_id);
