package main

var sqlServerCatalog = map[string]bool{
	"pg_aggregate": true, "pg_am": true, "pg_amop": true, "pg_amproc": true, "pg_attrdef": true,
	"pg_attribute": true, "pg_auth_members": true, "pg_authid": true,
	"pg_available_extension_versions": true, "pg_available_extensions": true,
	"pg_backend_memory_contexts": true, "pg_cast": true, "pg_class": true, "pg_collation": true,
	"pg_config": true, "pg_constraint": true, "pg_conversion": true, "pg_cursors": true,
	"pg_database": true, "pg_db_role_setting": true, "pg_default_acl": true, "pg_depend": true,
	"pg_description": true, "pg_enum": true, "pg_event_trigger": true, "pg_extension": true,
	"pg_file_settings": true, "pg_foreign_data_wrapper": true, "pg_foreign_server": true,
	"pg_foreign_table": true, "pg_group": true, "pg_hba_file_rules": true,
	"pg_ident_file_mappings": true, "pg_index": true, "pg_indexes": true, "pg_inherits": true,
	"pg_init_privs": true, "pg_language": true, "pg_largeobject": true,
	"pg_largeobject_metadata": true, "pg_locks": true, "pg_matviews": true, "pg_namespace": true,
	"pg_opclass": true, "pg_operator": true, "pg_opfamily": true, "pg_parameter_acl": true,
	"pg_partitioned_table": true, "pg_policies": true, "pg_policy": true,
	"pg_prepared_statements": true, "pg_prepared_xacts": true, "pg_proc": true,
	"pg_publication": true, "pg_publication_namespace": true, "pg_publication_rel": true,
	"pg_publication_tables": true, "pg_range": true, "pg_replication_origin": true,
	"pg_replication_origin_status": true, "pg_replication_slots": true, "pg_rewrite": true,
	"pg_roles": true, "pg_rules": true, "pg_seclabel": true, "pg_seclabels": true,
	"pg_sequence": true, "pg_sequences": true, "pg_settings": true, "pg_shadow": true,
	"pg_shdepend": true, "pg_shdescription": true, "pg_shmem_allocations": true,
	"pg_shseclabel": true, "pg_stat_activity": true, "pg_stat_all_indexes": true,
	"pg_stat_all_tables": true, "pg_stat_archiver": true, "pg_stat_bgwriter": true,
	"pg_stat_database": true, "pg_stat_database_conflicts": true, "pg_stat_gssapi": true,
	"pg_stat_io": true, "pg_stat_progress_analyze": true, "pg_stat_progress_basebackup": true,
	"pg_stat_progress_cluster": true, "pg_stat_progress_copy": true,
	"pg_stat_progress_create_index": true, "pg_stat_progress_vacuum": true,
	"pg_stat_recovery_prefetch": true, "pg_stat_replication": true, "pg_stat_replication_slots": true,
	"pg_stat_slru": true, "pg_stat_ssl": true, "pg_stat_subscription": true,
	"pg_stat_subscription_stats": true, "pg_stat_sys_indexes": true, "pg_stat_sys_tables": true,
	"pg_stat_user_functions": true, "pg_stat_user_indexes": true, "pg_stat_user_tables": true,
	"pg_stat_wal": true, "pg_stat_wal_receiver": true, "pg_stat_xact_all_tables": true,
	"pg_stat_xact_sys_tables": true, "pg_stat_xact_user_functions": true,
	"pg_stat_xact_user_tables": true, "pg_statio_all_indexes": true, "pg_statio_all_sequences": true,
	"pg_statio_all_tables": true, "pg_statio_sys_indexes": true, "pg_statio_sys_sequences": true,
	"pg_statio_sys_tables": true, "pg_statio_user_indexes": true, "pg_statio_user_sequences": true,
	"pg_statio_user_tables": true, "pg_statistic": true, "pg_statistic_ext": true,
	"pg_statistic_ext_data": true, "pg_stats": true, "pg_stats_ext": true, "pg_stats_ext_exprs": true,
	"pg_subscription": true, "pg_subscription_rel": true, "pg_tables": true, "pg_tablespace": true,
	"pg_timezone_abbrevs": true, "pg_timezone_names": true, "pg_transform": true, "pg_trigger": true,
	"pg_ts_config": true, "pg_ts_config_map": true, "pg_ts_dict": true, "pg_ts_parser": true,
	"pg_ts_template": true, "pg_type": true, "pg_user": true, "pg_user_mapping": true,
	"pg_user_mappings": true, "pg_views": true,
}

func sqlCatalogRelation(schema, name string) bool {
	switch schema {
	case "pg_catalog", "information_schema":
		return true
	case "":
		return sqlServerCatalog[name]
	}
	return false
}
