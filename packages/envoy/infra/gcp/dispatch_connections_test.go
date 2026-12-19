package gcp

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The component sizes the app pod's connections by envoy-dispatch's own count: a counted pool of
// the server's store that grows without dispatchConnectionsPerPod following it fails here.
func TestDispatchConnectionsPerPodIsTheServers(t *testing.T) {
	t.Parallel()
	require.Equal(t, store.ConnectionsPerProcess, dispatchConnectionsPerPod,
		"dispatchConnectionsPerPod must be envoy-dispatch's store.ConnectionsPerProcess")
}

// infra/README.md's production baseline for connectionBudget states roles.server as 5 times
// dispatchConnectionsPerPod, gives a block the component accepts, and names what the app pods
// then render. Each figure follows this build's constant: a pool that grows changes
// dispatchConnectionsPerPod (TestDispatchConnectionsPerPodIsTheServers), and the README's
// figures, written by hand, would otherwise go on stating the old sum. The block is run through
// newDispatchConnectionBudget at the baseline's 2 rolled replicas, so a block whose account does
// not fit its own instance fails here too.
func TestTheREADMEsConnectionBaselineIsThisBuilds(t *testing.T) {
	t.Parallel()
	readme, err := os.ReadFile("../README.md")
	require.NoError(t, err)
	text := string(readme)
	const replicas, pods = 2, 5
	server := pods * dispatchConnectionsPerPod

	stated := regexp.MustCompile("`roles.server` is 5 times `dispatchConnectionsPerPod`, (\\d+) in this build").FindStringSubmatch(text)
	require.NotNil(t, stated, "infra/README.md no longer states roles.server as 5 times dispatchConnectionsPerPod")
	require.Equal(t, strconv.Itoa(server), stated[1], "infra/README.md states roles.server as %s; 5 pods at dispatchConnectionsPerPod %d is %d", stated[1], dispatchConnectionsPerPod, server)

	block := regexp.MustCompile("(?s)```yaml\n(connectionBudget:\n.*?)```").FindStringSubmatch(text)
	require.NotNil(t, block, "infra/README.md has no ```yaml block of connectionBudget")
	var parsed struct {
		ConnectionBudget struct {
			MaxConnections int            `yaml:"maxConnections"`
			OtherDatabases int            `yaml:"otherDatabases"`
			Roles          map[string]int `yaml:"roles"`
			OtherProcesses []struct {
				Kind        string `yaml:"kind"`
				Count       int    `yaml:"count"`
				Connections int    `yaml:"connections"`
			} `yaml:"otherProcesses"`
		} `yaml:"connectionBudget"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(block[1]), &parsed))
	b := parsed.ConnectionBudget
	require.Equal(t, server, b.Roles[dispatchServerRole], "infra/README.md's block sets roles.server %d; this build's pods need %d", b.Roles[dispatchServerRole], server)
	args := &DispatchArgs{ConnectionBudget: &DispatchConnectionBudgetArgs{
		MaxConnections: b.MaxConnections, OtherDatabases: b.OtherDatabases, Roles: b.Roles,
	}}
	for _, p := range b.OtherProcesses {
		args.ConnectionBudget.OtherProcesses = append(args.ConnectionBudget.OtherProcesses,
			DispatchProcessArgs{Kind: p.Kind, Count: p.Count, Connections: p.Connections})
	}
	got, err := newDispatchConnectionBudget(args, replicas, false)
	require.NoError(t, err, "infra/README.md says the component accepts its block; it refuses it")
	require.Equal(t, pods, got.processes, "the baseline's %d rolled replicas hold %d pods at one time", replicas, got.processes)

	rendered := fmt.Sprintf("`DISPATCH_CONNECTION_BUDGET=%d` and `DISPATCH_CONNECTION_PROCESSES=%d`", got.budget, got.processes)
	require.True(t, strings.Contains(text, "render "+rendered), "infra/README.md does not say the app pods render %s", rendered)
}
