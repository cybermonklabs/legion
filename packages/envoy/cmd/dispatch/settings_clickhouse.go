package main

// clickHouseSettingGroup is the DISPATCH_CLICKHOUSE_* group; its test reads the URL's description.
var clickHouseSettingGroup = declareSettingGroup(settingGroup{
	Order: 96,
	Settings: []setting{
		{Name: "DISPATCH_CLICKHOUSE_URL", Default: "none: Dispatch runs without the event store", Required: "no",
			Description: "Base URL of the HTTP interface of the ClickHouse that holds Legion's event store, an absolute http(s) URL such as `http://clickhouse.<namespace>.svc:8123`. Set, the server applies the store's migrations (`internal/dispatch/telemetry`) at boot, in the background once its Postgres migrations have run, while it holds a Postgres advisory key of their own, and records each applied version in `events.legion_schema_versions`; a run that does not apply them all is one ERROR line, `dispatch: the ClickHouse migrations did not all apply; Dispatch serves without the event store and tries again`, and the server serves on and runs them again every 5 minutes. The database `events` must exist, with the `Replicated` engine, whose cluster the migrations' access statements name (`ON CLUSTER events`). The server must keep its access entities (roles and grants) in replicated storage, a `<replicated>` entry of `<user_directories>`: a server that keeps them in `local_directory` holds each one on the replica that made it alone, so a replica the autoscaler adds later has no reader role and refuses a reader's query. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
		{Name: "DISPATCH_CLICKHOUSE_SCHEMA_USER", Required: "when DISPATCH_CLICKHOUSE_URL is set",
			Description: "The ClickHouse user the migrations run as. It needs, on `events.*`, SELECT and INSERT with the grant option and every CREATE, ALTER and DROP of tables and views; CREATE ROLE; and CLUSTER, which an `ON CLUSTER` statement requires. It needs no CREATE SETTINGS PROFILE, and must not hold it: the readers' limits are their roles' own settings, and that grant alone lets its holder make every login read-only. It is the definer of the store's views (`SQL SECURITY DEFINER`): each materialized view inserts, and each view reads, with its rights, so the reader's user (role `legion_bus_writer`) and the readers' users need no grant on the tables under them, and the user keeps these grants for as long as the store runs."},
		{Name: "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD", File: true, Required: "when DISPATCH_CLICKHOUSE_URL is set and the schema user has a password",
			Description: "The password of `DISPATCH_CLICKHOUSE_SCHEMA_USER`; `DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE` names a file holding it instead."},
	},
})
