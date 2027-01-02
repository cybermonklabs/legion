package topology_test

import (
	"bytes"
	"fmt"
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

// A machine with 20 GiB free has room for the one-machine setup's stores, also where an earlier
// setup's listener made the notification stream without a limit: the server lets its stores reserve
// three quarters of what is free.
func TestEveryStoreUnderACapFitsAMachineWith20GiBFree(t *testing.T) {
	js, run := startOneServer(t, 15<<30)
	_, err := js.AddStream(&nats.StreamConfig{Name: topology.Stream, Subjects: []string{"notifications.agent.>"}, Discard: nats.DiscardNew, AllowDirect: true})
	require.NoError(t, err)

	flags := []string{"--copies=1", "--max-store-bytes=1073741824"}
	code, _, problems := run("apply", flags...)
	require.Equal(t, 0, code, problems)
	stream, err := js.StreamInfo(topology.Stream)
	require.NoError(t, err)
	require.EqualValues(t, 1<<30, stream.Config.MaxBytes, "the notification stream's first limit is not the cap")
	code, differences, problems := run("check", flags...)
	require.Equal(t, 0, code, "%s\n%s", differences, problems)
	requireOwedOnly(t, differences)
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
