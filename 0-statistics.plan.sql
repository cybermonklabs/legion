/*
beside any commit: this reads the statistics alone
*/
\pset format unaligned
\echo the tables of the past-time search
select relname, last_vacuum, last_analyze, last_autoanalyze, n_live_tup, n_dead_tup, n_mod_since_analyze from pg_stat_user_tables where relname in ('search_text_versions', 'document_search', 'embeddings', 'issues', 'comments', 'artifact_versions') order by 1;
select relname, reltuples::bigint, relpages, relallvisible, reloptions from pg_class where relname in ('search_text_versions', 'document_search', 'embeddings') order by 1;
\echo the columns of search_text_versions
select attname, null_frac, n_distinct, avg_width, correlation, cardinality(most_common_vals::text::text[]) as common_values, cardinality(most_common_elems::text::text[]) as common_words, (most_common_elem_freqs)[1:3] as most_frequent, most_common_elem_freqs[cardinality(most_common_elems::text::text[])] as least_frequent from pg_stats where tablename = 'search_text_versions' order by 1;
select attname, attstattarget from pg_attribute where attrelid = 'public.search_text_versions'::regclass and attnum > 0 and attstattarget is not null;
select statistics_name, attnames, kinds, n_distinct::text from pg_stats_ext where tablename = 'search_text_versions';
show default_statistics_target;
