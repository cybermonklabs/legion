package topology_test

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestTopologyMakesEveryStoreOnAHubOfOneServerWithOneCopy(t *testing.T) {
	t.Setenv("ENVOY_TOPOLOGY_HOLD", "off")
	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "create")
	seed, public := testnats.User(t)
	grant := natsgrant.Topology()
	_, url := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: public, Publish: grant.Publish, Subscribe: grant.Subscribe}), nil, false)
	seedFile := writeFile(t, t.TempDir(), "topology.seed", seed)
	run := func(word string, more ...string) (code int, stdout, stderr string) {
		t.Helper()
		var out, problems bytes.Buffer
		args := append([]string{word, "--servers", url, "--seed-file", seedFile, "--set", topology.OneSet, "--max-store-bytes", "1048576"}, more...)
		code = command.Command(testwait.Context(t), args, &out, &problems)
		return code, out.String(), problems.String()
	}

	for _, more := range [][]string{nil, {"--copies", "5"}} {
		code, _, problems := run("apply", more...)
		require.Equal(t, 1, code, "%q: a single server made a store of several copies, so this test shows nothing", more)
		require.Contains(t, problems, "replicas")
	}

	code, made, problems := run("apply", "--copies", "1")
	require.Equal(t, 0, code, problems)
	require.NotEmpty(t, storeLines(made))
	code, differences, problems := run("check", "--copies", "1")
	require.Equal(t, 0, code, "%s\n%s", differences, problems)
	requireOwedOnly(t, differences)

	code, differences, _ = run("check")
	require.Equal(t, 1, code)
	require.Contains(t, differences, "num_replicas is 1, declared 3")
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
