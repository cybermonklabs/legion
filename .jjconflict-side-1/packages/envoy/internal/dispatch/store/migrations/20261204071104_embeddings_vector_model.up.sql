-- pgmigrate:non-transactional
-- replaces: 20261204071104_embeddings_vector_model.up.sql sha256:d903aca00d24d15fffacf5dc8a53c80e11d03858dfc68735136432eaaad7b8cc
-- replaces: 20261204071104_embeddings_vector_model.up.sql sha256:5ba31cbad8cd1ed68a177f01b1df08e1902ecc1346d8d042a2a5294e8ea06ecd
-- 20261204071104_embeddings_vector_model.up.sql — the index of the covered kinds' rows that hold a
-- vector, keyed by the identity that made it, so the coverage pass finds a vector of another
-- identity from the first entry on either side of its own, built concurrently.
create index concurrently if not exists embeddings_vector_model
    on embeddings (model)
    where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part') and embedding is not null;
