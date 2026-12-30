/*
beside any commit: after the trial of d09b8f0f, this only reads whether the undo of the trial of the table left anything
*/
\pset format unaligned
select coalesce(to_regclass('public.search_vectors')::text, 'no table') as the_table, coalesce(to_regclass('public.search_vectors_fill')::text, 'no table') as its_fill,
       (select count(*) from pg_proc where proname like 'search_vectors%') as functions,
       (select count(*) from pg_trigger where tgname like 'search_vectors%') as triggers,
       pg_size_pretty(pg_database_size(current_database())) as database_size;
