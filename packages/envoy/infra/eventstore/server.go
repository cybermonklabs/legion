package eventstore

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"
	"text/template"

	"github.com/cybermonklabs/legion/packages/envoy/eventstoreaccess"
)

var configXML = template.Must(template.New(ConfigFile).Parse(`<!--
{{- if .Keeper}}
  Legion's event store: one ClickHouse server of several replicas, on the image's own config.xml
  with these overrides.
{{- else}}
  Legion's event store: one ClickHouse server, on the image's own config.xml with these overrides.
{{- end}}
  The logs go to the console alone: a log file would fill the container's own disk.
-->
<clickhouse>
    <logger>
        <level>information</level>
        <console>1</console>
        <log remove="1"/>
        <errorlog remove="1"/>
    </logger>
    <path>{{.DataDir}}/</path>
    <!-- Clients reach the HTTP and native ports; the MySQL and PostgreSQL ports are closed. -->
    <listen_host>0.0.0.0</listen_host>
    <http_port>{{.HTTPPort}}</http_port>
    <tcp_port>{{.NativePort}}</tcp_port>
    <mysql_port remove="1"/>
    <postgresql_port remove="1"/>
{{- if .Keeper}}
    <!--
      Each replica fetches the parts it lacks from another over the interserver port, at the name
      the other recorded in Keeper: the server's own stable name, from {{.InterserverHostEnv}}.
    -->
    <interserver_http_port>{{.InterserverHTTPPort}}</interserver_http_port>
    <interserver_http_host from_env="{{.InterserverHostEnv}}"/>
    <!--
      ClickHouse Keeper runs apart, as an ensemble of three, so the store keeps its quorum while
      one Keeper server is away: Legion's tables are Replicated, its database is a Replicated one,
      and its access statements run ON CLUSTER events, the cluster of that database, which needs
      distributed_ddl.
    -->
    <zookeeper>
{{- range .Keeper}}
        <node>
            <host>{{.}}</host>
            <port>{{$.KeeperPort}}</port>
        </node>
{{- end}}
    </zookeeper>
{{- else}}
    <!--
      The Replicated database engine refuses to run without an interserver port. The server is the
      database's one replica, which fetches parts from no other, so it names itself by loopback, an
      address that never changes.
    -->
    <interserver_http_port>{{.InterserverHTTPPort}}</interserver_http_port>
    <interserver_http_host>127.0.0.1</interserver_http_host>
    <!--
      ClickHouse Keeper inside the server, a one-node ensemble: Legion's tables are Replicated, its
      database is a Replicated one, and its access statements run ON CLUSTER events, the cluster
      of that database, which needs distributed_ddl.
    -->
    <keeper_server>
        <tcp_port>{{.KeeperPort}}</tcp_port>
        <server_id>1</server_id>
        <log_storage_path>{{.DataDir}}/coordination/log</log_storage_path>
        <snapshot_storage_path>{{.DataDir}}/coordination/snapshots</snapshot_storage_path>
        <raft_configuration>
            <server>
                <id>1</id>
                <hostname>127.0.0.1</hostname>
                <port>{{.KeeperRaftPort}}</port>
            </server>
        </raft_configuration>
    </keeper_server>
    <zookeeper>
        <node>
            <host>127.0.0.1</host>
            <port>{{.KeeperPort}}</port>
        </node>
    </zookeeper>
{{- end}}
    <distributed_ddl>
        <path>/clickhouse/task_queue/ddl</path>
    </distributed_ddl>
    <macros>
        <shard>01</shard>
        <replica from_env="{{.ReplicaEnv}}"/>
    </macros>
    <!--
      The roles and grants Legion's migrations make go to replicated storage, which Keeper holds,
      so a replica added later has them; users.xml, with users.d, holds the logins.
    -->
    <user_directories replace="replace">
        <replicated>
            <zookeeper_path>/clickhouse/access</zookeeper_path>
        </replicated>
        <users_xml>
            <path>users.xml</path>
        </users_xml>
    </user_directories>
</clickhouse>
`))

func ConfigXML() string {
	return renderConfig(nil)
}

func EnsembleConfigXML(keeperHosts []string) string {
	if len(keeperHosts) == 0 {
		panic("eventstore: EnsembleConfigXML needs the Keeper ensemble's hosts")
	}
	return renderConfig(keeperHosts)
}

func renderConfig(keeperHosts []string) string {
	var out bytes.Buffer
	if err := configXML.Execute(&out, struct {
		DataDir                                                               string
		HTTPPort, NativePort, InterserverHTTPPort, KeeperPort, KeeperRaftPort int
		ReplicaEnv, InterserverHostEnv                                        string
		Keeper                                                                []string
	}{DataDir, HTTPPort, NativePort, InterserverHTTPPort, KeeperPort, KeeperRaftPort, ReplicaEnv, InterserverHostEnv, keeperHosts}); err != nil {
		panic(err)
	}
	return out.String()
}

var usersXML = template.Must(template.New(UsersFile).Parse(`<!--
  The event store's logins. Each password is held as its SHA-256 alone.
  default is the image's administrator, with no password: it is reached over loopback alone, by
  the access-sync sidecar and by an operator inside the server's pod.
  A role users.d grants takes effect only when the server reads this file, and the roles are made
  by Dispatch's first migration, after the server starts: so legion_connect holds legion_bus_writer's
  grants itself, and the access-sync sidecar reloads this file once the roles exist.
-->
<clickhouse>
    <users>
        <default>
            <networks replace="replace">
                <ip>127.0.0.1</ip>
                <ip>::1</ip>
            </networks>
            <access_management>1</access_management>
        </default>
{{- range .}}
        <{{.Name}}>
            <password_sha256_hex>{{.Digest}}</password_sha256_hex>
            <networks>
                <ip>::/0</ip>
            </networks>
            <profile>default</profile>
            <quota>default</quota>
            <grants>
{{- range .Grants}}
                <query>{{.}}</query>
{{- end}}
            </grants>
        </{{.Name}}>
{{- end}}
    </users>
</clickhouse>
`))

func UsersXML(passwords Passwords) string {
	type login struct {
		Name, Digest string
		Grants       []string
	}
	logins := []login{
		{SchemaUser, PasswordDigest(passwords.Schema), grantQueries(eventstoreaccess.SchemaGrants)},
		{BusWriterUser, PasswordDigest(passwords.BusWriter), grantQueries(eventstoreaccess.BusWriterGrants)},
		{ReaderUser, PasswordDigest(passwords.Reader), []string{"GRANT " + eventstoreaccess.RoleReader}},
		{DispatchReaderUser, PasswordDigest(passwords.DispatchReader), []string{"GRANT " + eventstoreaccess.RoleDispatchReader}},
	}
	var out bytes.Buffer
	if err := usersXML.Execute(&out, logins); err != nil {
		panic(err)
	}
	return out.String()
}

func grantQueries(grants []eventstoreaccess.Grant) []string {
	queries := make([]string, len(grants))
	for i, grant := range grants {
		query := fmt.Sprintf("GRANT %s ON %s", grant.Privileges, grant.On)
		if grant.GrantOption {
			query += " WITH GRANT OPTION"
		}
		var escaped strings.Builder
		if err := xml.EscapeText(&escaped, []byte(query)); err != nil {
			panic(err)
		}
		queries[i] = escaped.String()
	}
	return queries
}
