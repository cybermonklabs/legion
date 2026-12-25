select set_config('dispatch.migration_file', '99990101000000_graph_lock_following.up.sql', true);
select graph_tx_open('{"kind":"migration","service":"migration:99990101000000_graph_lock_following.up.sql"}'::jsonb,
	'{}'::text[], '{}'::text[], '{person}'::text[], '{migration-lock-following}'::text[]);
select graph_tx_append_tuples('{person}'::text[], '{migration-lock-following}'::text[],
	'{probe}'::text[], '{value}'::text[], '{following}'::text[], '{true}'::boolean[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;
