// Package eventstorewire holds the event store's names that Dispatch's migrations make and
// Envoy's infrastructure grants and ships: the ClickHouse roles and grants, and the reader's
// Redpanda Connect configuration.
package eventstorewire

type Grant struct {
	Privileges  string
	On          string
	GrantOption bool
}

var SchemaGrants = []Grant{
	{Privileges: "SELECT, INSERT, CREATE TABLE, CREATE VIEW, ALTER TABLE, ALTER VIEW, DROP TABLE, DROP VIEW", On: "events.*", GrantOption: true},
	{Privileges: "CREATE ROLE, CLUSTER", On: "*.*"},
	{Privileges: "ALTER ROLE", On: RoleReader},
	{Privileges: "ALTER ROLE", On: RoleDispatchReader},
}

var BusWriterGrants = []Grant{
	{Privileges: "INSERT, SELECT", On: "events.bus_in"},
}

const (
	RoleReader         = "legion_reader"
	RoleDispatchReader = "legion_dispatch_reader"
	RoleBusWriter      = "legion_bus_writer"
)
