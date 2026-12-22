package ompsessions

import "math"

// OpenRead16 opens each read-only transaction on supported servers below PostgreSQL 17.
// OpenRead17 serves PostgreSQL 17 and later. Each is a complete, plain SQL message a reader
// can send with psql -c as it stands. inTransaction sends one whole message through BeginQuery,
// with no intervening client message, so a left idle_in_transaction_session_timeout cannot
// end the connection between BEGIN and its reset.
//
// The 17 forms stop the inherited transaction_timeout as their first SQL statement, before
// BEGIN, application_name or any other statement executes. The leading SET LOCAL takes no
// snapshot; BEGIN converts the message's implicit block to an explicit one and sets its
// isolation and access mode. PostgreSQL starts the inherited timer before parsing the Query,
// so a stall in that pre-execution interval can still end the connection, under its previous
// application_name. This is a first-executed-statement guarantee, not a pre-parse guarantee.
//
// After BEGIN each message marks application_name, resets exit_on_error and the timeouts,
// pins search_path, restrict_nonsystem_relation_kind and row_security, resets the remaining
// SET LOCAL entries of LeftSettings in list order, and runs the set_config reset.
// That reset also restores transaction_timeout's reset value where the server has it. Each
// message then creates SAVEPOINT work: an error in the work aborts the subtransaction, keeping
// the opening's local settings in force until the client rolls back the transaction. A refused
// opening is handled by closing the connection. The 16 forms omit the leading timer stop.
const OpenRead16 = `BEGIN ISOLATION LEVEL READ COMMITTED READ ONLY;
SET LOCAL application_name = 'legion-session-client';
SET LOCAL exit_on_error TO DEFAULT;
SET LOCAL statement_timeout TO DEFAULT;
SET LOCAL lock_timeout TO DEFAULT;
SET LOCAL idle_in_transaction_session_timeout TO DEFAULT;
SET LOCAL search_path = pg_catalog, pg_temp;
SET LOCAL restrict_nonsystem_relation_kind = 'view, foreign-table';
SET LOCAL row_security = off;
SET LOCAL array_nulls TO DEFAULT;
SET LOCAL backend_flush_after TO DEFAULT;
SET LOCAL client_encoding = 'UTF8';
SET LOCAL client_min_messages TO DEFAULT;
SET LOCAL commit_siblings TO DEFAULT;
SET LOCAL constraint_exclusion TO DEFAULT;
SET LOCAL cpu_index_tuple_cost TO DEFAULT;
SET LOCAL cpu_operator_cost TO DEFAULT;
SET LOCAL cpu_tuple_cost TO DEFAULT;
SET LOCAL debug_parallel_query TO DEFAULT;
SET LOCAL debug_print_plan TO DEFAULT;
SET LOCAL default_table_access_method TO DEFAULT;
SET LOCAL default_tablespace TO DEFAULT;
SET LOCAL default_toast_compression TO DEFAULT;
SET LOCAL effective_cache_size TO DEFAULT;
SET LOCAL effective_io_concurrency TO DEFAULT;
SET LOCAL enable_async_append TO DEFAULT;
SET LOCAL enable_bitmapscan TO DEFAULT;
SET LOCAL enable_gathermerge TO DEFAULT;
SET LOCAL enable_hashagg TO DEFAULT;
SET LOCAL enable_hashjoin TO DEFAULT;
SET LOCAL enable_incremental_sort TO DEFAULT;
SET LOCAL enable_indexonlyscan TO DEFAULT;
SET LOCAL enable_indexscan TO DEFAULT;
SET LOCAL enable_material TO DEFAULT;
SET LOCAL enable_memoize TO DEFAULT;
SET LOCAL enable_mergejoin TO DEFAULT;
SET LOCAL enable_nestloop TO DEFAULT;
SET LOCAL enable_parallel_append TO DEFAULT;
SET LOCAL enable_parallel_hash TO DEFAULT;
SET LOCAL enable_partition_pruning TO DEFAULT;
SET LOCAL enable_partitionwise_aggregate TO DEFAULT;
SET LOCAL enable_partitionwise_join TO DEFAULT;
SET LOCAL enable_presorted_aggregate TO DEFAULT;
SET LOCAL enable_seqscan TO DEFAULT;
SET LOCAL enable_sort TO DEFAULT;
SET LOCAL enable_tidscan TO DEFAULT;
SET LOCAL from_collapse_limit TO DEFAULT;
SET LOCAL geqo TO DEFAULT;
SET LOCAL geqo_effort TO DEFAULT;
SET LOCAL geqo_generations TO DEFAULT;
SET LOCAL geqo_pool_size TO DEFAULT;
SET LOCAL geqo_seed TO DEFAULT;
SET LOCAL geqo_selection_bias TO DEFAULT;
SET LOCAL geqo_threshold TO DEFAULT;
SET LOCAL gin_fuzzy_search_limit TO DEFAULT;
SET LOCAL gin_pending_list_limit TO DEFAULT;
SET LOCAL hash_mem_multiplier TO DEFAULT;
SET LOCAL jit TO DEFAULT;
SET LOCAL jit_above_cost TO DEFAULT;
SET LOCAL jit_expressions TO DEFAULT;
SET LOCAL jit_inline_above_cost TO DEFAULT;
SET LOCAL jit_optimize_above_cost TO DEFAULT;
SET LOCAL jit_tuple_deforming TO DEFAULT;
SET LOCAL join_collapse_limit TO DEFAULT;
SET LOCAL log_parameter_max_length_on_error TO DEFAULT;
SET LOCAL maintenance_io_concurrency TO DEFAULT;
SET LOCAL maintenance_work_mem TO DEFAULT;
SET LOCAL max_parallel_maintenance_workers TO DEFAULT;
SET LOCAL max_parallel_workers TO DEFAULT;
SET LOCAL max_parallel_workers_per_gather TO DEFAULT;
SET LOCAL min_parallel_index_scan_size TO DEFAULT;
SET LOCAL min_parallel_table_scan_size TO DEFAULT;
SET LOCAL parallel_leader_participation TO DEFAULT;
SET LOCAL parallel_setup_cost TO DEFAULT;
SET LOCAL parallel_tuple_cost TO DEFAULT;
SET LOCAL plan_cache_mode TO DEFAULT;
SET LOCAL random_page_cost TO DEFAULT;
SET LOCAL seq_page_cost TO DEFAULT;
SET LOCAL synchronous_commit = on;
SET LOCAL temp_buffers TO DEFAULT;
SET LOCAL temp_tablespaces TO DEFAULT;
SET LOCAL transform_null_equals TO DEFAULT;
SET LOCAL work_mem TO DEFAULT;
SET LOCAL role TO DEFAULT;
SELECT pg_catalog.set_config(s.name, s.reset_val, true) FROM pg_catalog.pg_settings s WHERE s.name IN ('cloudsql_session_read_only', 'google_db_advisor.ai_rewritten_query_return_count', 'google_db_advisor.debug_option', 'google_db_advisor.enable_ai_perfagent_advice', 'google_db_advisor.enable_ai_tune_sql', 'google_db_advisor.enable_llm_call_in_background_job', 'google_db_advisor.enable_workload_capture', 'google_db_advisor.flash_llm_model_id', 'google_db_advisor.llm_model_id', 'google_db_advisor.max_index_width', 'google_db_advisor.max_num_cached_query_costs', 'google_db_advisor.max_num_indexable_columns', 'google_db_advisor.max_statement_length', 'google_db_advisor.max_storage_size_in_mb', 'google_db_advisor.min_workload_cost_saving_ratio', 'google_db_advisor.recommendation_max_time_in_seconds', 'google_db_advisor.recommend_indexes_on_partitions', 'google_db_advisor.reset_query_rewrite_stats', 'google_db_advisor.test_hook', 'google_db_advisor.top_k_slowest_statements', 'google_db_advisor.without_cost_comparison', 'google_db_advisor.without_rewrite_rules', 'google_job_scheduler.debug_option', 'google_job_scheduler.enable_task_scheduler', 'google_job_scheduler.max_parallel_workers_per_job', 'io_combine_limit', 'transaction_timeout');
SAVEPOINT work`

// OpenWrite16 opens each read-write transaction on supported servers below PostgreSQL 17.
// OpenWrite17 serves PostgreSQL 17 and later. They keep their matching read message's order,
// but BEGIN names READ WRITE and row_security takes the login's or database's default.
const OpenWrite16 = `BEGIN ISOLATION LEVEL READ COMMITTED READ WRITE;
SET LOCAL application_name = 'legion-session-client';
SET LOCAL exit_on_error TO DEFAULT;
SET LOCAL statement_timeout TO DEFAULT;
SET LOCAL lock_timeout TO DEFAULT;
SET LOCAL idle_in_transaction_session_timeout TO DEFAULT;
SET LOCAL search_path = pg_catalog, pg_temp;
SET LOCAL restrict_nonsystem_relation_kind = 'view, foreign-table';
SET LOCAL row_security TO DEFAULT;
SET LOCAL array_nulls TO DEFAULT;
SET LOCAL backend_flush_after TO DEFAULT;
SET LOCAL client_encoding = 'UTF8';
SET LOCAL client_min_messages TO DEFAULT;
SET LOCAL commit_siblings TO DEFAULT;
SET LOCAL constraint_exclusion TO DEFAULT;
SET LOCAL cpu_index_tuple_cost TO DEFAULT;
SET LOCAL cpu_operator_cost TO DEFAULT;
SET LOCAL cpu_tuple_cost TO DEFAULT;
SET LOCAL debug_parallel_query TO DEFAULT;
SET LOCAL debug_print_plan TO DEFAULT;
SET LOCAL default_table_access_method TO DEFAULT;
SET LOCAL default_tablespace TO DEFAULT;
SET LOCAL default_toast_compression TO DEFAULT;
SET LOCAL effective_cache_size TO DEFAULT;
SET LOCAL effective_io_concurrency TO DEFAULT;
SET LOCAL enable_async_append TO DEFAULT;
SET LOCAL enable_bitmapscan TO DEFAULT;
SET LOCAL enable_gathermerge TO DEFAULT;
SET LOCAL enable_hashagg TO DEFAULT;
SET LOCAL enable_hashjoin TO DEFAULT;
SET LOCAL enable_incremental_sort TO DEFAULT;
SET LOCAL enable_indexonlyscan TO DEFAULT;
SET LOCAL enable_indexscan TO DEFAULT;
SET LOCAL enable_material TO DEFAULT;
SET LOCAL enable_memoize TO DEFAULT;
SET LOCAL enable_mergejoin TO DEFAULT;
SET LOCAL enable_nestloop TO DEFAULT;
SET LOCAL enable_parallel_append TO DEFAULT;
SET LOCAL enable_parallel_hash TO DEFAULT;
SET LOCAL enable_partition_pruning TO DEFAULT;
SET LOCAL enable_partitionwise_aggregate TO DEFAULT;
SET LOCAL enable_partitionwise_join TO DEFAULT;
SET LOCAL enable_presorted_aggregate TO DEFAULT;
SET LOCAL enable_seqscan TO DEFAULT;
SET LOCAL enable_sort TO DEFAULT;
SET LOCAL enable_tidscan TO DEFAULT;
SET LOCAL from_collapse_limit TO DEFAULT;
SET LOCAL geqo TO DEFAULT;
SET LOCAL geqo_effort TO DEFAULT;
SET LOCAL geqo_generations TO DEFAULT;
SET LOCAL geqo_pool_size TO DEFAULT;
SET LOCAL geqo_seed TO DEFAULT;
SET LOCAL geqo_selection_bias TO DEFAULT;
SET LOCAL geqo_threshold TO DEFAULT;
SET LOCAL gin_fuzzy_search_limit TO DEFAULT;
SET LOCAL gin_pending_list_limit TO DEFAULT;
SET LOCAL hash_mem_multiplier TO DEFAULT;
SET LOCAL jit TO DEFAULT;
SET LOCAL jit_above_cost TO DEFAULT;
SET LOCAL jit_expressions TO DEFAULT;
SET LOCAL jit_inline_above_cost TO DEFAULT;
SET LOCAL jit_optimize_above_cost TO DEFAULT;
SET LOCAL jit_tuple_deforming TO DEFAULT;
SET LOCAL join_collapse_limit TO DEFAULT;
SET LOCAL log_parameter_max_length_on_error TO DEFAULT;
SET LOCAL maintenance_io_concurrency TO DEFAULT;
SET LOCAL maintenance_work_mem TO DEFAULT;
SET LOCAL max_parallel_maintenance_workers TO DEFAULT;
SET LOCAL max_parallel_workers TO DEFAULT;
SET LOCAL max_parallel_workers_per_gather TO DEFAULT;
SET LOCAL min_parallel_index_scan_size TO DEFAULT;
SET LOCAL min_parallel_table_scan_size TO DEFAULT;
SET LOCAL parallel_leader_participation TO DEFAULT;
SET LOCAL parallel_setup_cost TO DEFAULT;
SET LOCAL parallel_tuple_cost TO DEFAULT;
SET LOCAL plan_cache_mode TO DEFAULT;
SET LOCAL random_page_cost TO DEFAULT;
SET LOCAL seq_page_cost TO DEFAULT;
SET LOCAL synchronous_commit = on;
SET LOCAL temp_buffers TO DEFAULT;
SET LOCAL temp_tablespaces TO DEFAULT;
SET LOCAL transform_null_equals TO DEFAULT;
SET LOCAL work_mem TO DEFAULT;
SET LOCAL role TO DEFAULT;
SELECT pg_catalog.set_config(s.name, s.reset_val, true) FROM pg_catalog.pg_settings s WHERE s.name IN ('cloudsql_session_read_only', 'google_db_advisor.ai_rewritten_query_return_count', 'google_db_advisor.debug_option', 'google_db_advisor.enable_ai_perfagent_advice', 'google_db_advisor.enable_ai_tune_sql', 'google_db_advisor.enable_llm_call_in_background_job', 'google_db_advisor.enable_workload_capture', 'google_db_advisor.flash_llm_model_id', 'google_db_advisor.llm_model_id', 'google_db_advisor.max_index_width', 'google_db_advisor.max_num_cached_query_costs', 'google_db_advisor.max_num_indexable_columns', 'google_db_advisor.max_statement_length', 'google_db_advisor.max_storage_size_in_mb', 'google_db_advisor.min_workload_cost_saving_ratio', 'google_db_advisor.recommendation_max_time_in_seconds', 'google_db_advisor.recommend_indexes_on_partitions', 'google_db_advisor.reset_query_rewrite_stats', 'google_db_advisor.test_hook', 'google_db_advisor.top_k_slowest_statements', 'google_db_advisor.without_cost_comparison', 'google_db_advisor.without_rewrite_rules', 'google_job_scheduler.debug_option', 'google_job_scheduler.enable_task_scheduler', 'google_job_scheduler.max_parallel_workers_per_job', 'io_combine_limit', 'transaction_timeout');
SAVEPOINT work`

// OpenRead17 is the complete read-only opening on PostgreSQL 17 and later.
const OpenRead17 = `SET LOCAL transaction_timeout = 0;
BEGIN ISOLATION LEVEL READ COMMITTED READ ONLY;
SET LOCAL application_name = 'legion-session-client';
SET LOCAL exit_on_error TO DEFAULT;
SET LOCAL statement_timeout TO DEFAULT;
SET LOCAL lock_timeout TO DEFAULT;
SET LOCAL idle_in_transaction_session_timeout TO DEFAULT;
SET LOCAL search_path = pg_catalog, pg_temp;
SET LOCAL restrict_nonsystem_relation_kind = 'view, foreign-table';
SET LOCAL row_security = off;
SET LOCAL array_nulls TO DEFAULT;
SET LOCAL backend_flush_after TO DEFAULT;
SET LOCAL client_encoding = 'UTF8';
SET LOCAL client_min_messages TO DEFAULT;
SET LOCAL commit_siblings TO DEFAULT;
SET LOCAL constraint_exclusion TO DEFAULT;
SET LOCAL cpu_index_tuple_cost TO DEFAULT;
SET LOCAL cpu_operator_cost TO DEFAULT;
SET LOCAL cpu_tuple_cost TO DEFAULT;
SET LOCAL debug_parallel_query TO DEFAULT;
SET LOCAL debug_print_plan TO DEFAULT;
SET LOCAL default_table_access_method TO DEFAULT;
SET LOCAL default_tablespace TO DEFAULT;
SET LOCAL default_toast_compression TO DEFAULT;
SET LOCAL effective_cache_size TO DEFAULT;
SET LOCAL effective_io_concurrency TO DEFAULT;
SET LOCAL enable_async_append TO DEFAULT;
SET LOCAL enable_bitmapscan TO DEFAULT;
SET LOCAL enable_gathermerge TO DEFAULT;
SET LOCAL enable_hashagg TO DEFAULT;
SET LOCAL enable_hashjoin TO DEFAULT;
SET LOCAL enable_incremental_sort TO DEFAULT;
SET LOCAL enable_indexonlyscan TO DEFAULT;
SET LOCAL enable_indexscan TO DEFAULT;
SET LOCAL enable_material TO DEFAULT;
SET LOCAL enable_memoize TO DEFAULT;
SET LOCAL enable_mergejoin TO DEFAULT;
SET LOCAL enable_nestloop TO DEFAULT;
SET LOCAL enable_parallel_append TO DEFAULT;
SET LOCAL enable_parallel_hash TO DEFAULT;
SET LOCAL enable_partition_pruning TO DEFAULT;
SET LOCAL enable_partitionwise_aggregate TO DEFAULT;
SET LOCAL enable_partitionwise_join TO DEFAULT;
SET LOCAL enable_presorted_aggregate TO DEFAULT;
SET LOCAL enable_seqscan TO DEFAULT;
SET LOCAL enable_sort TO DEFAULT;
SET LOCAL enable_tidscan TO DEFAULT;
SET LOCAL from_collapse_limit TO DEFAULT;
SET LOCAL geqo TO DEFAULT;
SET LOCAL geqo_effort TO DEFAULT;
SET LOCAL geqo_generations TO DEFAULT;
SET LOCAL geqo_pool_size TO DEFAULT;
SET LOCAL geqo_seed TO DEFAULT;
SET LOCAL geqo_selection_bias TO DEFAULT;
SET LOCAL geqo_threshold TO DEFAULT;
SET LOCAL gin_fuzzy_search_limit TO DEFAULT;
SET LOCAL gin_pending_list_limit TO DEFAULT;
SET LOCAL hash_mem_multiplier TO DEFAULT;
SET LOCAL jit TO DEFAULT;
SET LOCAL jit_above_cost TO DEFAULT;
SET LOCAL jit_expressions TO DEFAULT;
SET LOCAL jit_inline_above_cost TO DEFAULT;
SET LOCAL jit_optimize_above_cost TO DEFAULT;
SET LOCAL jit_tuple_deforming TO DEFAULT;
SET LOCAL join_collapse_limit TO DEFAULT;
SET LOCAL log_parameter_max_length_on_error TO DEFAULT;
SET LOCAL maintenance_io_concurrency TO DEFAULT;
SET LOCAL maintenance_work_mem TO DEFAULT;
SET LOCAL max_parallel_maintenance_workers TO DEFAULT;
SET LOCAL max_parallel_workers TO DEFAULT;
SET LOCAL max_parallel_workers_per_gather TO DEFAULT;
SET LOCAL min_parallel_index_scan_size TO DEFAULT;
SET LOCAL min_parallel_table_scan_size TO DEFAULT;
SET LOCAL parallel_leader_participation TO DEFAULT;
SET LOCAL parallel_setup_cost TO DEFAULT;
SET LOCAL parallel_tuple_cost TO DEFAULT;
SET LOCAL plan_cache_mode TO DEFAULT;
SET LOCAL random_page_cost TO DEFAULT;
SET LOCAL seq_page_cost TO DEFAULT;
SET LOCAL synchronous_commit = on;
SET LOCAL temp_buffers TO DEFAULT;
SET LOCAL temp_tablespaces TO DEFAULT;
SET LOCAL transform_null_equals TO DEFAULT;
SET LOCAL work_mem TO DEFAULT;
SET LOCAL role TO DEFAULT;
SELECT pg_catalog.set_config(s.name, s.reset_val, true) FROM pg_catalog.pg_settings s WHERE s.name IN ('cloudsql_session_read_only', 'google_db_advisor.ai_rewritten_query_return_count', 'google_db_advisor.debug_option', 'google_db_advisor.enable_ai_perfagent_advice', 'google_db_advisor.enable_ai_tune_sql', 'google_db_advisor.enable_llm_call_in_background_job', 'google_db_advisor.enable_workload_capture', 'google_db_advisor.flash_llm_model_id', 'google_db_advisor.llm_model_id', 'google_db_advisor.max_index_width', 'google_db_advisor.max_num_cached_query_costs', 'google_db_advisor.max_num_indexable_columns', 'google_db_advisor.max_statement_length', 'google_db_advisor.max_storage_size_in_mb', 'google_db_advisor.min_workload_cost_saving_ratio', 'google_db_advisor.recommendation_max_time_in_seconds', 'google_db_advisor.recommend_indexes_on_partitions', 'google_db_advisor.reset_query_rewrite_stats', 'google_db_advisor.test_hook', 'google_db_advisor.top_k_slowest_statements', 'google_db_advisor.without_cost_comparison', 'google_db_advisor.without_rewrite_rules', 'google_job_scheduler.debug_option', 'google_job_scheduler.enable_task_scheduler', 'google_job_scheduler.max_parallel_workers_per_job', 'io_combine_limit', 'transaction_timeout');
SAVEPOINT work`

// OpenWrite17 is the complete read-write opening on PostgreSQL 17 and later.
const OpenWrite17 = `SET LOCAL transaction_timeout = 0;
BEGIN ISOLATION LEVEL READ COMMITTED READ WRITE;
SET LOCAL application_name = 'legion-session-client';
SET LOCAL exit_on_error TO DEFAULT;
SET LOCAL statement_timeout TO DEFAULT;
SET LOCAL lock_timeout TO DEFAULT;
SET LOCAL idle_in_transaction_session_timeout TO DEFAULT;
SET LOCAL search_path = pg_catalog, pg_temp;
SET LOCAL restrict_nonsystem_relation_kind = 'view, foreign-table';
SET LOCAL row_security TO DEFAULT;
SET LOCAL array_nulls TO DEFAULT;
SET LOCAL backend_flush_after TO DEFAULT;
SET LOCAL client_encoding = 'UTF8';
SET LOCAL client_min_messages TO DEFAULT;
SET LOCAL commit_siblings TO DEFAULT;
SET LOCAL constraint_exclusion TO DEFAULT;
SET LOCAL cpu_index_tuple_cost TO DEFAULT;
SET LOCAL cpu_operator_cost TO DEFAULT;
SET LOCAL cpu_tuple_cost TO DEFAULT;
SET LOCAL debug_parallel_query TO DEFAULT;
SET LOCAL debug_print_plan TO DEFAULT;
SET LOCAL default_table_access_method TO DEFAULT;
SET LOCAL default_tablespace TO DEFAULT;
SET LOCAL default_toast_compression TO DEFAULT;
SET LOCAL effective_cache_size TO DEFAULT;
SET LOCAL effective_io_concurrency TO DEFAULT;
SET LOCAL enable_async_append TO DEFAULT;
SET LOCAL enable_bitmapscan TO DEFAULT;
SET LOCAL enable_gathermerge TO DEFAULT;
SET LOCAL enable_hashagg TO DEFAULT;
SET LOCAL enable_hashjoin TO DEFAULT;
SET LOCAL enable_incremental_sort TO DEFAULT;
SET LOCAL enable_indexonlyscan TO DEFAULT;
SET LOCAL enable_indexscan TO DEFAULT;
SET LOCAL enable_material TO DEFAULT;
SET LOCAL enable_memoize TO DEFAULT;
SET LOCAL enable_mergejoin TO DEFAULT;
SET LOCAL enable_nestloop TO DEFAULT;
SET LOCAL enable_parallel_append TO DEFAULT;
SET LOCAL enable_parallel_hash TO DEFAULT;
SET LOCAL enable_partition_pruning TO DEFAULT;
SET LOCAL enable_partitionwise_aggregate TO DEFAULT;
SET LOCAL enable_partitionwise_join TO DEFAULT;
SET LOCAL enable_presorted_aggregate TO DEFAULT;
SET LOCAL enable_seqscan TO DEFAULT;
SET LOCAL enable_sort TO DEFAULT;
SET LOCAL enable_tidscan TO DEFAULT;
SET LOCAL from_collapse_limit TO DEFAULT;
SET LOCAL geqo TO DEFAULT;
SET LOCAL geqo_effort TO DEFAULT;
SET LOCAL geqo_generations TO DEFAULT;
SET LOCAL geqo_pool_size TO DEFAULT;
SET LOCAL geqo_seed TO DEFAULT;
SET LOCAL geqo_selection_bias TO DEFAULT;
SET LOCAL geqo_threshold TO DEFAULT;
SET LOCAL gin_fuzzy_search_limit TO DEFAULT;
SET LOCAL gin_pending_list_limit TO DEFAULT;
SET LOCAL hash_mem_multiplier TO DEFAULT;
SET LOCAL jit TO DEFAULT;
SET LOCAL jit_above_cost TO DEFAULT;
SET LOCAL jit_expressions TO DEFAULT;
SET LOCAL jit_inline_above_cost TO DEFAULT;
SET LOCAL jit_optimize_above_cost TO DEFAULT;
SET LOCAL jit_tuple_deforming TO DEFAULT;
SET LOCAL join_collapse_limit TO DEFAULT;
SET LOCAL log_parameter_max_length_on_error TO DEFAULT;
SET LOCAL maintenance_io_concurrency TO DEFAULT;
SET LOCAL maintenance_work_mem TO DEFAULT;
SET LOCAL max_parallel_maintenance_workers TO DEFAULT;
SET LOCAL max_parallel_workers TO DEFAULT;
SET LOCAL max_parallel_workers_per_gather TO DEFAULT;
SET LOCAL min_parallel_index_scan_size TO DEFAULT;
SET LOCAL min_parallel_table_scan_size TO DEFAULT;
SET LOCAL parallel_leader_participation TO DEFAULT;
SET LOCAL parallel_setup_cost TO DEFAULT;
SET LOCAL parallel_tuple_cost TO DEFAULT;
SET LOCAL plan_cache_mode TO DEFAULT;
SET LOCAL random_page_cost TO DEFAULT;
SET LOCAL seq_page_cost TO DEFAULT;
SET LOCAL synchronous_commit = on;
SET LOCAL temp_buffers TO DEFAULT;
SET LOCAL temp_tablespaces TO DEFAULT;
SET LOCAL transform_null_equals TO DEFAULT;
SET LOCAL work_mem TO DEFAULT;
SET LOCAL role TO DEFAULT;
SELECT pg_catalog.set_config(s.name, s.reset_val, true) FROM pg_catalog.pg_settings s WHERE s.name IN ('cloudsql_session_read_only', 'google_db_advisor.ai_rewritten_query_return_count', 'google_db_advisor.debug_option', 'google_db_advisor.enable_ai_perfagent_advice', 'google_db_advisor.enable_ai_tune_sql', 'google_db_advisor.enable_llm_call_in_background_job', 'google_db_advisor.enable_workload_capture', 'google_db_advisor.flash_llm_model_id', 'google_db_advisor.llm_model_id', 'google_db_advisor.max_index_width', 'google_db_advisor.max_num_cached_query_costs', 'google_db_advisor.max_num_indexable_columns', 'google_db_advisor.max_statement_length', 'google_db_advisor.max_storage_size_in_mb', 'google_db_advisor.min_workload_cost_saving_ratio', 'google_db_advisor.recommendation_max_time_in_seconds', 'google_db_advisor.recommend_indexes_on_partitions', 'google_db_advisor.reset_query_rewrite_stats', 'google_db_advisor.test_hook', 'google_db_advisor.top_k_slowest_statements', 'google_db_advisor.without_cost_comparison', 'google_db_advisor.without_rewrite_rules', 'google_job_scheduler.debug_option', 'google_job_scheduler.enable_task_scheduler', 'google_job_scheduler.max_parallel_workers_per_job', 'io_combine_limit', 'transaction_timeout');
SAVEPOINT work`

// openingVersion caches the capability reported by one physical connection's startup.
type openingVersion uint8

const (
	openingUnread openingVersion = iota
	openingLegacy
	openingCapable
)

// parseOpeningVersion reads the entire leading decimal major, accepting the server's vendor and
// beta/rc/devel suffixes without allocating. It returns unread for a missing leading digit or int
// overflow, rather than saturating. Older majors retain their own setting refusals.
func parseOpeningVersion(status string) openingVersion {
	if len(status) == 0 || status[0] < '0' || status[0] > '9' {
		return openingUnread
	}
	major := 0
	for i := 0; i < len(status) && status[i] >= '0' && status[i] <= '9'; i++ {
		digit := int(status[i] - '0')
		if major > (math.MaxInt-digit)/10 {
			return openingUnread
		}
		major = major*10 + digit
	}
	if major >= 17 {
		return openingCapable
	}
	return openingLegacy
}
