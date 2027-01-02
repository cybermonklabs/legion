package eventstoreaccess

import (
	_ "embed"
	"strings"
)

// ReaderConfig is the configuration of the reader, which signs in to NATS with a user and a password.
//
//go:embed redpanda-connect.yaml
var ReaderConfig []byte

// ReaderNkeyConfig is ReaderConfig with an nkey file in place of the user and the password.
var ReaderNkeyConfig = []byte(nkeyForm.Replace(string(ReaderConfig)))

var nkeyForm = strings.NewReplacer(
	"            user: \"${LEGION_READER_NATS_USER}\"\n            password: \"${LEGION_READER_NATS_PASSWORD}\"\n",
	"            nkey_file: \"${LEGION_READER_NATS_NKEY_FILE}\"\n",
	"#   LEGION_READER_NATS_USER             the NATS user it reads the durables as\n#   LEGION_READER_NATS_PASSWORD         that user's password: an issuer-signed NATS user JWT, or the\n#                                       platform token that the auth service's clickhouse kind admits\n",
	"#   LEGION_READER_NATS_NKEY_FILE        the path of a file holding its NATS user's nkey seed\n",
)

// Grant is one grant to a login of the event store.
type Grant struct {
	Privileges  string
	On          string
	GrantOption bool
}

// SchemaGrants are the grants of the login that runs the migrations.
var SchemaGrants = []Grant{
	{Privileges: "SELECT, INSERT, CREATE TABLE, CREATE VIEW, ALTER TABLE, ALTER VIEW, DROP TABLE, DROP VIEW", On: "events.*", GrantOption: true},
	{Privileges: "CREATE ROLE, CLUSTER", On: "*.*"},
	{Privileges: "ALTER ROLE", On: RoleReader},
	{Privileges: "ALTER ROLE", On: RoleDispatchReader},
}

// BusWriterGrants are the grants of RoleBusWriter.
var BusWriterGrants = []Grant{
	{Privileges: "INSERT, SELECT", On: "events.bus_in"},
}

// The roles that the migrations of the event store make.
const (
	RoleReader         = "legion_reader"
	RoleDispatchReader = "legion_dispatch_reader"
	RoleBusWriter      = "legion_bus_writer"
)
