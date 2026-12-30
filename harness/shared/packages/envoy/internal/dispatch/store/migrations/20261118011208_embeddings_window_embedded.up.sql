-- pgmigrate:non-transactional
-- replaces: 20261118011208_embeddings_window_embedded.up.sql sha256:f194fd5412a26e3bf4f8d28b21caf4cd9294cc2b996bf2049b9e1911d2274f2d
-- replaces: 20261118011208_embeddings_window_embedded.up.sql sha256:2ca9a646f56825b281e8a6736a60c7738bc79d3ab010d026b7507d874ce6dcda
-- replaces: 20261118011208_embeddings_window_embedded.up.sql sha256:6e93b4f58ffc3e872de4a59d6151bbfa33016ec1f98e564c8ee03f4bd5938bc6
-- replaces: 20261118011208_embeddings_window_embedded.up.sql sha256:0913d89bc74df3cc47f36a2f7bdc3a366ea78b1dac51e1b03176f97944327641
-- 20261118011208_embeddings_window_embedded.up.sql — the first of the two indexes the search
-- coverage statement reads the window kinds through, built concurrently.
create index concurrently if not exists embeddings_window_embedded
    on embeddings (kind)
    where kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and embedding is not null and embedded_hash = content_hash;
