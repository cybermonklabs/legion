package eventstore_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/internal/testport/loopbackclaim"
)

// claimHost is a loopback address of the test's own, released when it ends, so servers of
// several tests listen on one port each on an address of their own.
func claimHost(t *testing.T) string {
	t.Helper()
	host, err := loopbackclaim.Claim(loopbackclaim.ClaimDir(), os.Getpid())
	require.NoError(t, err)
	t.Cleanup(func() { _ = loopbackclaim.Release(loopbackclaim.ClaimDir(), host, os.Getpid()) })
	return host
}

// testKeeperHosts are the three members the ensemble goldens name.
var testKeeperHosts = []string{
	"store-keeper-0.store-keeper.ns.svc.cluster.local",
	"store-keeper-1.store-keeper.ns.svc.cluster.local",
	"store-keeper-2.store-keeper.ns.svc.cluster.local",
}

// The goldens are the files a replica of a store of several and each Keeper server run, which a
// change reviews whole.
func TestTheEnsemblesFilesMatchTheirGoldens(t *testing.T) {
	t.Parallel()
	require.Equal(t, readGolden(t, "config.d-legion-ensemble.xml.golden"), eventstore.EnsembleConfigXML(testKeeperHosts))
	require.Equal(t, readGolden(t, "keeper.xml.golden"), eventstore.KeeperConfigXML(testKeeperHosts))
}

// A replica of several runs no Keeper of its own: it lists the ensemble's three members on Keeper's
// client port, names itself to the other replicas by InterserverHostEnv's value, and keeps every
// other override of the one-server file, the replicated access storage and the macros among them.
func TestEnsembleConfigXMLListsTheEnsembleAndNoKeeperOfItsOwn(t *testing.T) {
	t.Parallel()
	one, several := parseXML(t, eventstore.ConfigXML()), parseXML(t, eventstore.EnsembleConfigXML(testKeeperHosts))
	require.NotContains(t, several.names(), "keeper_server")
	zookeeper := child(t, several, "zookeeper")
	require.Len(t, zookeeper.Nodes, eventstore.KeeperReplicas)
	for i, node := range zookeeper.Nodes {
		require.Equal(t, testKeeperHosts[i], child(t, node, "host").Text)
		require.Equal(t, fmt.Sprint(eventstore.KeeperPort), child(t, node, "port").Text)
	}
	host := child(t, several, "interserver_http_host")
	require.Equal(t, eventstore.InterserverHostEnv, host.attr("from_env"))
	require.Empty(t, strings.TrimSpace(host.Text), "the host is the variable's alone")

	keep := func(n node) []string {
		var names []string
		for _, name := range n.names() {
			if name != "keeper_server" && name != "zookeeper" && name != "interserver_http_host" {
				names = append(names, name)
			}
		}
		return names
	}
	require.Equal(t, keep(one), keep(several))
	for _, name := range []string{"user_directories", "macros", "distributed_ddl", "listen_host", "interserver_http_port"} {
		require.Equal(t, child(t, one, name), child(t, several, name), name)
	}
}

// Each Keeper server reads one file: the three members in Raft id order from 1 on the Raft port,
// its own id from KeeperServerIDEnv, its log and snapshots on its data volume.
func TestKeeperConfigXMLNamesEveryMemberAndTakesItsIDFromTheEnvironment(t *testing.T) {
	t.Parallel()
	server := child(t, parseXML(t, eventstore.KeeperConfigXML(testKeeperHosts)), "keeper_server")
	require.Equal(t, eventstore.KeeperServerIDEnv, child(t, server, "server_id").attr("from_env"))
	require.Equal(t, fmt.Sprint(eventstore.KeeperPort), child(t, server, "tcp_port").Text)
	members := child(t, server, "raft_configuration")
	require.Len(t, members.Nodes, eventstore.KeeperReplicas)
	for i, member := range members.Nodes {
		require.Equal(t, fmt.Sprint(i+1), child(t, member, "id").Text)
		require.Equal(t, testKeeperHosts[i], child(t, member, "hostname").Text)
		require.Equal(t, fmt.Sprint(eventstore.KeeperRaftPort), child(t, member, "port").Text)
	}
	for _, path := range []string{"log_storage_path", "snapshot_storage_path"} {
		require.True(t, strings.HasPrefix(child(t, server, path).Text, eventstore.KeeperDataDir+"/"), path)
	}
}

// fakeKeeper answers mntr on host's Keeper client port with the given server state, as Keeper
// answers a four-letter word and closes the connection.
func fakeKeeper(t *testing.T, host, state string) {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, fmt.Sprint(eventstore.KeeperPort)))
	require.NoError(t, err)
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 4)
			_, _ = conn.Read(buf)
			if string(buf) == "mntr" {
				fmt.Fprintf(conn, "zk_version\tv26.8\nzk_server_state\t%s\nzk_znode_count\t4\n", state)
			}
			conn.Close()
		}
	}()
}

// A replica waits while no member answers as the quorum's leader or a follower, a member that
// answers standalone or that does not listen among them, and starts once one does.
func TestKeeperWaitCommandWaitsForAMemberInTheQuorum(t *testing.T) {
	t.Parallel()
	quiet, standalone, leader := claimHost(t), claimHost(t), claimHost(t)
	fakeKeeper(t, standalone, "standalone")
	command := eventstore.KeeperWaitCommand([]string{quiet, standalone, leader})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, command[0], command[1:]...).CombinedOutput()
	require.Error(t, err, "no member is in the quorum: %s", out)
	require.Contains(t, string(out), "waiting for a member of the Keeper ensemble to join its quorum")

	fakeKeeper(t, leader, "leader")
	ctx, cancel = context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	out, err = exec.CommandContext(ctx, command[0], command[1:]...).CombinedOutput()
	require.NoError(t, err, "the leader answers: %s", out)
}
