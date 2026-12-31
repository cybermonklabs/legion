/* read only: which owners the repair of the windows could settle here, and which it could only wait for or refuse,
beside the loaded copy */
\pset tuples_only on
\pset format unaligned
\pset fieldsep ' '
select 'DATABASE', current_database(), 'migrations', (select count(*) from public.schema_migrations);
select 'REPAIR', 'drained', writers_drained_at is not null, 'seed_kind', seed_kind, 'completed', completed_at is not null from public.embedding_window_membership_repair;
select 'OWED', kind, coalesce(reason, 'no reason'), count(*) from public.embedding_window_membership_owed group by kind, reason order by kind;
select 'ITEMS comment', (select count(*) from public.comments), 'states', count(*), 'ready', count(*) filter (where body_sha256 is not null and owed_at is null), 'index owed', count(*) filter (where owed_at is not null), 'windows owed', count(*) filter (where windows_owed_at is not null) from public.comment_block_state;
select 'ITEMS ask', (select count(*) from public.asks), 'states', count(*), 'ready', count(*) filter (where body_sha256 is not null and owed_at is null), 'index owed', count(*) filter (where owed_at is not null), 'windows owed', count(*) filter (where windows_owed_at is not null) from public.ask_block_state;
select 'ITEMS message', (select count(*) from public.messages), 'states', count(*), 'ready', count(*) filter (where body_sha256 is not null and owed_at is null), 'index owed', count(*) filter (where owed_at is not null), 'windows owed', count(*) filter (where windows_owed_at is not null) from public.message_block_state;
select 'DOCUMENTS', (select count(*) from public.artifacts), 'states', count(*), 'indexed', count(*) filter (where version is not null), 'windows owed', count(*) filter (where windows_owed_at is not null) from public.document_block_versions;
select 'LIVE', 'doc_snapshots', (select count(*) from public.doc_snapshots), 'doc_updates', (select count(*) from public.doc_updates), 'doc_checkpoints', (select count(*) from public.doc_checkpoints);
select 'BLOCKS', 'comment', (select count(*) from public.comment_blocks), 'ask', (select count(*) from public.ask_blocks), 'message', (select count(*) from public.message_blocks), 'document', (select count(*) from public.document_blocks);
select 'VECTORS', kind, count(*) from public.embeddings group by kind order by kind;
select 'WRITES a search can see', n.nspname || '.' || c.relname, t.tgname from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_namespace n on n.oid = c.relnamespace where c.relname = 'embeddings' and not t.tgisinternal order by 3;
