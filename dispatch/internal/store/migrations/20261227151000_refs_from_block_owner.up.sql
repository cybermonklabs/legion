-- pgmigrate:non-transactional
-- A changed block owner must find the references from its blocks without reading every other reference.
create index concurrently if not exists refs_from_block_owner
    on public.refs (split_part(from_id, '#', 1) collate "C")
    where from_kind in ('block', 'comment_block', 'ask_block', 'message_block')
      and (split_part(from_id, '#', 1) collate "C") is not null;
