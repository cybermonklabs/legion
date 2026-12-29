-- pgmigrate:non-transactional
-- replaces: 20261119020900_document_blocks_naming_no_node.up.sql sha256:185bfa4b16df181f89b05275bbc8ea65f5924e7e03343490bc84912091de7229
-- replaces: 20261119020900_document_blocks_naming_no_node.up.sql sha256:2cdd0a541f3ab935e35c87eef0ce41e454ce9a960b5194c40fe06a8bbaa44cce
-- Serves graphcensus.BlockRowsStatement, which walks document blocks with no node in node_id order.
create index concurrently if not exists document_blocks_naming_no_node
    on document_blocks (node_id)
    where node_kind is null and octet_length(node_id) <= 1024;
