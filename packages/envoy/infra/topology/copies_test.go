//go:build unix

package topology_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestTopologyMakesEveryStoreOnAHubOfOneServerWithOneCopy(t *testing.T) {
	t.Setenv("ENVOY_TOPOLOGY_HOLD", "off")
	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "create")
	seed, public := testnats.User(t)
	grant := natsgrant.Topology()
	config := testnats.GrantedUsersConfig(testnats.StaticUser{NKey: public, Publish: grant.Publish, Subscribe: grant.Subscribe})
	server, url := testnats.StartConfig(t, config, nil, false)
	h := &commandHub{url: url, seedFile: writeFile(t, t.TempDir(), "topology.seed", seed)}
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
	server.Restart(t, config)
	require.Equal(t, setRun{}, h.run(t, "check", with("1")...), "after the server's restart")

	differs := h.run(t, "check", table...)
	require.Equal(t, 1, differs.code)
	require.Contains(t, strings.Join(differs.stdout, "\n"), "num_replicas is 1, declared 3")
}
