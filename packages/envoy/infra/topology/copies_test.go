//go:build unix

package topology_test

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func startOneServer(t *testing.T, room int64) (h *commandHub, restart func()) {
	t.Helper()
	t.Setenv("ENVOY_TOPOLOGY_HOLD", "off")
	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "create")
	seed, public := testnats.User(t)
	adminSeed, admin := testnats.User(t)
	grant := natsgrant.Topology()
	config := testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: public, Publish: grant.Publish, Subscribe: grant.Subscribe},
		testnats.StaticUser{NKey: admin, Publish: []string{">"}, Subscribe: []string{">"}}) +
		fmt.Sprintf("\njetstream { max_file_store: %d }\n", room)
	server, url := testnats.StartConfig(t, config, nil, false)
	conn, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	require.NoError(t, err)
	h = &commandHub{url: url, adminConn: conn, admin: js, seedFile: writeFile(t, t.TempDir(), "topology.seed", seed)}
	return h, func() { server.Restart(t, config) }
}

func TestTopologyMakesEveryStoreOnAHubOfOneServerWithOneCopy(t *testing.T) {
	h, restart := startOneServer(t, int64(testnats.LargeFileStoreLimit))
	const limit = 1 << 20
	table := []string{"--set", topology.OneSet, "--max-store-bytes", strconv.Itoa(limit)}
	with := func(replicas string) []string { return slices.Concat(table, []string{"--replicas", replicas}) }

	for _, flags := range [][]string{table, with("5")} {
		refused := h.run(t, "apply", flags...)
		require.Equal(t, 1, refused.code, "%q: a single server made a store of several copies, so this test shows nothing", flags)
		require.Contains(t, refused.stderr, "replicas")
	}

	require.Equal(t, setRun{stdout: madeUnder(limit, everyRow())}, h.run(t, "apply", with("1")...))
	require.Equal(t, setRun{}, h.run(t, "check", with("1")...))
	restart()
	require.Equal(t, setRun{}, h.run(t, "check", with("1")...), "after the server's restart")

	differs := h.run(t, "check", table...)
	require.Equal(t, 1, differs.code)
	require.Contains(t, strings.Join(differs.stdout, "\n"), "num_replicas is 1, declared 3")
}

func TestACapIsTheFirstLimitOfAStoreThatStandsWithoutOne(t *testing.T) {
	const message = 100 << 10
	for _, c := range []struct {
		name     string
		cap      int64
		messages int
		limit    int64
		says     string
		check    int
	}{
		{"an-empty-log", 1 << 30, 0, 1 << 30, "set max_bytes from -1 to 1073741824, below the declared %d", 0},
		{"a-log-past-70-percent", 1 << 20, 8, -1, "max_bytes is -1, capped at 1048576, below the declared %d: owed", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, _ := startOneServer(t, 15<<30)
			_, err := h.admin.AddStream(&nats.StreamConfig{Name: topology.Stream, Subjects: []string{"notifications.agent.>"}, Discard: nats.DiscardNew, AllowDirect: true})
			require.NoError(t, err)
			for range c.messages {
				_, err := h.admin.Publish("notifications.agent.one", make([]byte, message))
				require.NoError(t, err)
			}

			flags := []string{"--set", topology.OneSet, "--replicas=1", fmt.Sprintf("--max-store-bytes=%d", c.cap)}
			var stdout, stderr bytes.Buffer
			apply := append([]string{"apply", "--servers", h.url, "--seed-file", h.seedFile}, flags...)
			require.Equal(t, 0, command.Command(testwait.Context(t), apply, &stdout, &stderr), stderr.String())
			declared := topology.Declared()
			row := slices.IndexFunc(declared, func(row topology.Store) bool { return row.Name() == topology.Stream })
			require.Contains(t, stdout.String(), "stream "+topology.Stream+": "+fmt.Sprintf(c.says, declared[row].Config().MaxBytes))
			stream, err := h.admin.StreamInfo(topology.Stream)
			require.NoError(t, err)
			require.Equal(t, c.limit, stream.Config.MaxBytes)
			require.EqualValues(t, c.messages, stream.State.Msgs)
			require.Equal(t, setRun{code: c.check}, h.run(t, "check", flags...), "check names another difference than an owed one")
		})
	}
}
