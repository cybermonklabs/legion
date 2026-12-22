package eventstore

import (
	"bytes"
	"text/template"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// AccessSyncSeconds is the access-sync script's pause between two rounds.
const AccessSyncSeconds = 30

// accessSync is ScriptsDir's AccessSyncFile.
var accessSync = template.Must(template.New(AccessSyncFile).Parse(`#!/bin/sh
# access-sync: the event store's administrator, user default over loopback, every {{.Seconds}} s.
# It makes the database {{.Database}} while the server has none, before Dispatch's first migration,
# which needs it. It reloads users.xml once Legion's three roles exist and {{.Reader}} or
# {{.DispatchReader}} does not hold its role yet: users.d grants a role only when the server reads the
# file, and Dispatch's first migration makes the roles after the server starts.
set -u
q() {
	clickhouse-client --host 127.0.0.1 --port {{.NativePort}} --user default --query "$1"
}
trap 'exit 0' TERM INT
while :; do
	if [ "$(q "SELECT count() FROM system.databases WHERE name = '{{.Database}}'" 2>/dev/null)" = 0 ]; then
		q "CREATE DATABASE IF NOT EXISTS {{.Database}} ENGINE = Replicated('/clickhouse/databases/{{.Database}}', '{shard}', '{replica}')" &&
			echo "access-sync: created the database {{.Database}}"
	fi
	roles=$(q "SELECT count() FROM system.roles WHERE name IN ('{{.RoleReader}}', '{{.RoleDispatchReader}}', '{{.RoleBusWriter}}')" 2>/dev/null)
	held=$(q "SELECT count() FROM system.role_grants WHERE (user_name = '{{.Reader}}' AND granted_role_name = '{{.RoleReader}}') OR (user_name = '{{.DispatchReader}}' AND granted_role_name = '{{.RoleDispatchReader}}')" 2>/dev/null)
	if [ "$roles" = 3 ] && [ "$held" != 2 ]; then
		q "SYSTEM RELOAD USERS" &&
			echo "access-sync: reloaded users.xml, since the roles exist and the read logins held $held of their 2 roles"
	fi
	# In the background, so a TERM ends the script at once rather than after the pause.
	sleep {{.Seconds}} &
	wait $!
done
`))

// AccessSync is the script the server's access-sync sidecar runs, ScriptsDir/AccessSyncFile, in
// the server's own image, whose clickhouse-client it calls as user default over loopback. Every
// AccessSyncSeconds it makes the database Database, with the Replicated engine, while the server
// has none, and runs SYSTEM RELOAD USERS when the roles legion_reader, legion_dispatch_reader and
// legion_bus_writer exist and legion_read or legion_dispatch does not hold its role in
// system.role_grants. So the read logins take their roles once Dispatch's first migration has made
// them, and the server never restarts for it. The sidecar makes the database rather than a hook
// of the server's start: a start hook that fails kills the server's container, and a hook's output
// reaches no log.
func AccessSync() string {
	var out bytes.Buffer
	if err := accessSync.Execute(&out, struct {
		Seconds, NativePort                           int
		Database, Reader, DispatchReader              string
		RoleReader, RoleDispatchReader, RoleBusWriter string
	}{
		AccessSyncSeconds, NativePort, Database, ReaderUser, DispatchReaderUser,
		telemetry.RoleReader, telemetry.RoleDispatchReader, telemetry.RoleBusWriter,
	}); err != nil {
		panic(err)
	}
	return out.String()
}
