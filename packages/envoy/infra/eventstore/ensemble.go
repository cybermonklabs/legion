package eventstore

import (
	"bytes"
	"fmt"
	"strings"
	"text/template"
)

const KeeperReplicas = 3

const InterserverHostEnv = "CLICKHOUSE_INTERSERVER_HOST"

const (
	KeeperDataDir     = "/var/lib/clickhouse-keeper"
	KeeperConfigDir   = "/etc/clickhouse-keeper"
	KeeperConfigFile  = "keeper.xml"
	KeeperServerIDEnv = "KEEPER_SERVER_ID"
)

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

func KeeperArgs() []string {
	return []string{"clickhouse", "keeper", "--config-file=" + KeeperConfigDir + "/" + KeeperConfigFile}
}

var keeperInQuorum = fmt.Sprintf(`exec 3<>"/dev/tcp/$1/%d" && printf mntr >&3 && grep -qE "^zk_server_state[[:space:]]+(leader|follower)$" <&3`, KeeperPort)

func KeeperReadyCommand() []string {
	return []string{"/bin/bash", "-c", keeperInQuorum, "keeper-ready", "127.0.0.1"}
}

func KeeperWaitCommand(keeperHosts []string) []string {
	return []string{"/bin/bash", "-c", keeperWaitScript(strings.Join(keeperHosts, " "))}
}

func KeeperWaitScript() string {
	return `#!/bin/bash
keepers=("$@")
` + keeperWaitScript(`"${keepers[@]}"`) + "\n"
}

func keeperWaitScript(hosts string) string {
	return fmt.Sprintf(`quorum() {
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
done`, hosts, keeperInQuorum)
}
