/*
beside any commit: this only reads whether the undo of the trial of f240cdfa left anything
*/
\pset format unaligned
select coalesce(to_regclass('public.search_text_versions_ended')::text, 'no table') as the_table, coalesce(to_regclass('public.search_vectors')::text, 'no table') as the_vectors, pg_size_pretty(pg_database_size(current_database())) as database_size, pg_size_pretty(pg_total_relation_size('public.search_text_versions')) as the_first_table;
