/*
beside any commit: this only reads whether the undo of the trial of 2bf9464c left anything
*/
\pset format unaligned
select coalesce(to_regclass('public.search_halves')::text, 'no table') as the_halves, coalesce(to_regclass('public.search_text_versions_ended')::text, 'no table') as the_table, pg_size_pretty(pg_database_size(current_database())) as database_size;
