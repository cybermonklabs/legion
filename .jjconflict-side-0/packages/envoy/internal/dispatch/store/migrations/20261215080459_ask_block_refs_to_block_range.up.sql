-- pgmigrate:non-transactional
-- replaces: 20261215080459_ask_block_refs_to_block_range.up.sql sha256:e5800269db397dd5967c1f0904c1d332165f6428c859fa0c193fe98aa79c44e7
create index concurrently if not exists ask_block_refs_to_block_range on ask_block_refs (to_kind, to_id collate "C")
    where to_kind in ('block', 'comment_block', 'message_block', 'ask_block');
