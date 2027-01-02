package topology_test

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// startOneServer starts a server whose stores may reserve room bytes, and returns a client of it and
// envoy-infra topology run there for the set of one server.
func startOneServer(t *testing.T, room int64) (js nats.JetStreamContext, run func(word string, more ...string) (code int, stdout, stderr string)) {
	t.Helper()
	t.Setenv("ENVOY_TOPOLOGY_HOLD", "off")
	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "create")
	seed, public := testnats.User(t)
	everythingSeed, everything := testnats.User(t)
	grant := natsgrant.Topology()
	_, url := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: public, Publish: grant.Publish, Subscribe: grant.Subscribe},
		testnats.StaticUser{NKey: everything, Publish: []string{">"}, Subscribe: []string{">"}})+
		fmt.Sprintf("\njetstream { max_file_store: %d }\n", room), nil, false)
	seedFile := writeFile(t, t.TempDir(), "topology.seed", seed)
	conn, err := testnats.ConnectSeed(t, url, everythingSeed)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err = conn.JetStream()
	require.NoError(t, err)
	return js, func(word string, more ...string) (int, string, string) {
		t.Helper()
		var out, problems bytes.Buffer
		args := append([]string{word, "--servers", url, "--seed-file", seedFile, "--set", topology.OneSet}, more...)
		code := command.Command(testwait.Context(t), args, &out, &problems)
		return code, out.String(), problems.String()
	}
}

func TestTopologyMakesEveryStoreOnAHubOfOneServerWithOneCopy(t *testing.T) {
	_, run := startOneServer(t, int64(testnats.LargeFileStoreLimit))
	const small = "--max-store-bytes=1048576"

	for _, more := range [][]string{nil, {"--copies", "5"}} {
		code, _, problems := run("apply", append(more, small)...)
		require.Equal(t, 1, code, "%q: a single server made a store of several copies, so this test shows nothing", more)
		require.Contains(t, problems, "replicas")
	}

	code, made, problems := run("apply", "--copies", "1", small)
	require.Equal(t, 0, code, problems)
	require.NotEmpty(t, storeLines(made))
	code, differences, problems := run("check", "--copies", "1", small)
	require.Equal(t, 0, code, "%s\n%s", differences, problems)
	requireOwedOnly(t, differences)

	code, differences, _ = run("check", small)
	require.Equal(t, 1, code)
	require.Contains(t, differences, "num_replicas is 1, declared 3")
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
			js, run := startOneServer(t, 15<<30)
			_, err := js.AddStream(&nats.StreamConfig{Name: topology.Stream, Subjects: []string{"notifications.agent.>"}, Discard: nats.DiscardNew, AllowDirect: true})
			require.NoError(t, err)
			for range c.messages {
				_, err := js.Publish("notifications.agent.one", make([]byte, message))
				require.NoError(t, err)
			}

			flags := []string{"--copies=1", fmt.Sprintf("--max-store-bytes=%d", c.cap)}
			code, done, problems := run("apply", flags...)
			require.Equal(t, 0, code, problems)
			declared := topology.Declared()
			row := slices.IndexFunc(declared, func(row topology.Store) bool { return row.Name() == topology.Stream })
			require.Contains(t, done, "stream "+topology.Stream+": "+fmt.Sprintf(c.says, declared[row].Config().MaxBytes))
			stream, err := js.StreamInfo(topology.Stream)
			require.NoError(t, err)
			require.Equal(t, c.limit, stream.Config.MaxBytes)
			require.EqualValues(t, c.messages, stream.State.Msgs)
			code, differences, problems := run("check", flags...)
			require.Equal(t, c.check, code, "%s\n%s", differences, problems)
			requireOwedOnly(t, differences)
		})
	}
}

func TestTopologyRefusesANumberOfCopiesThatNoServerKeeps(t *testing.T) {
	t.Parallel()
	for _, copies := range []string{"-1", "6"} {
		t.Run(copies, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			require.Equal(t, 2, command.Command(testwait.Context(t), []string{"apply", "--servers", "nats://127.0.0.1:1", "--seed-file", "unread", "--copies", copies}, &stdout, &stderr))
			require.Contains(t, stderr.String(), "--copies must be from 1 to 5, or 0 for the table's own")
		})
	}
}
