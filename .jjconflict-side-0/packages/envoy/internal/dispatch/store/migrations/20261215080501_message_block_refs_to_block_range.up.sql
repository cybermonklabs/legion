-- pgmigrate:non-transactional
-- replaces: 20261215080501_message_block_refs_to_block_range.up.sql sha256:af795f37b660fb8f7a1d334f506bbf2b596a2b739732799f78660c25d859e43f
create index concurrently if not exists message_block_refs_to_block_range on message_block_refs (to_kind, to_id collate "C")
    where to_kind in ('block', 'comment_block', 'message_block', 'ask_block');
