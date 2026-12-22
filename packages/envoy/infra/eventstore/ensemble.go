package eventstore

import (
	"bytes"
	"fmt"
	"strings"
	"text/template"
)

// KeeperReplicas is the size of the Keeper ensemble a store of more than one replica runs: a Raft
// quorum of three survives the loss of one server, which a spread over three zones turns into the
// loss of a zone. Two would survive no loss, and four would need three up, as three does.
const KeeperReplicas = 3

// InterserverHostEnv holds the name at which the other replicas of a store of several reach this
// server's interserver port (EnsembleConfigXML), its pod's stable name on Kubernetes.
const InterserverHostEnv = "CLICKHOUSE_INTERSERVER_HOST"

// Where an ensemble's Keeper server keeps its log and snapshots, and reads its configuration
// (KeeperConfigXML), and the variable that gives the server its Raft id.
const (
	KeeperDataDir     = "/var/lib/clickhouse-keeper"
	KeeperConfigDir   = "/etc/clickhouse-keeper"
	KeeperConfigFile  = "keeper.xml"
	KeeperServerIDEnv = "KEEPER_SERVER_ID"
)

// keeperXML is KeeperConfigDir's KeeperConfigFile.
var keeperXML = template.Must(template.New(KeeperConfigFile).Funcs(template.FuncMap{"inc": func(i int) int { return i + 1 }}).Parse(`<!--
  One ClickHouse Keeper server of the event store's ensemble of {{len .Members}}.
  Every server reads this file, and each takes its Raft id, its place in raft_configuration, from
  {{.ServerIDEnv}}.
  The logs go to the console alone, where a reader of the cluster's logs looks.
-->
<clickhouse>
    <logger>
        <level>information</level>
        <console>1</console>
        <log remove="1"/>
        <errorlog remove="1"/>
    </logger>
    <!-- A pod's address is given when it starts; the network's own policy fences who reaches it. -->
    <listen_host>0.0.0.0</listen_host>
    <path>{{.DataDir}}/</path>
    <keeper_server>
        <tcp_port>{{.Port}}</tcp_port>
        <server_id from_env="{{.ServerIDEnv}}"/>
        <log_storage_path>{{.DataDir}}/log</log_storage_path>
        <snapshot_storage_path>{{.DataDir}}/snapshots</snapshot_storage_path>
        <coordination_settings>
            <operation_timeout_ms>10000</operation_timeout_ms>
            <session_timeout_ms>30000</session_timeout_ms>
        </coordination_settings>
        <!-- Every member at its stable name, which outlives the pod that holds it. -->
        <raft_configuration>
{{- range $i, $host := .Members}}
            <server>
                <id>{{inc $i}}</id>
                <hostname>{{$host}}</hostname>
                <port>{{$.RaftPort}}</port>
            </server>
{{- end}}
        </raft_configuration>
    </keeper_server>
</clickhouse>
`))

// KeeperConfigXML is the configuration every server of a Keeper ensemble reads: members, in Raft id
// order from 1, each on KeeperRaftPort, clients on KeeperPort, the log and snapshots under
// KeeperDataDir, and the server's own id from KeeperServerIDEnv.
func KeeperConfigXML(members []string) string {
	if len(members) != KeeperReplicas {
		panic(fmt.Sprintf("eventstore: a Keeper ensemble has %d members, not %d", KeeperReplicas, len(members)))
	}
	var out bytes.Buffer
	if err := keeperXML.Execute(&out, struct {
		Members              []string
		DataDir, ServerIDEnv string
		Port, RaftPort       int
	}{members, KeeperDataDir, KeeperServerIDEnv, KeeperPort, KeeperRaftPort}); err != nil {
		panic(err)
	}
	return out.String()
}

// KeeperArgs runs a Keeper server of the ensemble on KeeperConfigXML, with the server's image's
// own binary, so both sides of the coordination protocol are one release. The caller sets
// KeeperServerIDEnv.
func KeeperArgs() []string {
	return []string{"clickhouse", "keeper", "--config-file=" + KeeperConfigDir + "/" + KeeperConfigFile}
}

// keeperInQuorum is a bash script that passes while the Keeper server at host $1 answers mntr as
// the ensemble's leader or a follower, which is to say it has joined the quorum and serves
// sessions. Not ruok, whose answer ClickHouse's documentation says does not mean the server has
// joined the quorum. bash's /dev/tcp makes the connection, since the server's image ships no
// netcat; Keeper closes it after its answer, which ends the read.
var keeperInQuorum = fmt.Sprintf(`exec 3<>"/dev/tcp/$1/%d" && printf mntr >&3 && grep -qE "^zk_server_state[[:space:]]+(leader|follower)$" <&3`, KeeperPort)

// KeeperReadyCommand is a Keeper server's readiness check: the server in the pod answers mntr as
// the ensemble's leader or a follower.
func KeeperReadyCommand() []string {
	return []string{"/bin/bash", "-c", keeperInQuorum, "keeper-ready", "127.0.0.1"}
}

// KeeperWaitCommand is what a replica runs before its server starts: it waits until a member of the
// ensemble at keeperHosts answers mntr as its leader or a follower, giving each 5 s. A server
// whose Keeper does not answer when it starts exits, since its replicated access storage cannot
// load, so a replica started beside a new ensemble would otherwise restart until the quorum forms.
func KeeperWaitCommand(keeperHosts []string) []string {
	return []string{"/bin/bash", "-c", fmt.Sprintf(`quorum() {
  for host in %s; do
    if timeout 5 bash -c '%s' keeper-check "$host" 2>/dev/null; then
      return 0
    fi
  done
  return 1
}
until quorum; do
  echo "waiting for a member of the Keeper ensemble to join its quorum"
  sleep 2
done`, strings.Join(keeperHosts, " "), keeperInQuorum)}
}
