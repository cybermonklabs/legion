package gcp_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubListenerProbesReadLivezAndMetricsNeverHealthz(t *testing.T) {
	t.Parallel()
	template := deploymentPodTemplate(t, runClusteredHub(t, clusteredArgs()), clusteredListenerName)
	listener := podContainer(t, template, "listener")

	read := 0
	for _, probe := range []struct{ name, route string }{
		{"startupProbe", listenerLoopback + "/metrics"},
		{"livenessProbe", listenerLoopback + "/livez"},
		{"readinessProbe", listenerLoopback + "/livez"},
	} {
		rendered, ok := listener[probe.name]
		require.True(t, ok, "%s is rendered", probe.name)
		command := rendered.(map[string]any)["exec"].(map[string]any)["command"].([]any)
		require.NotEmpty(t, command, "%s runs a command", probe.name)
		words := make([]string, 0, len(command))
		for _, word := range command {
			words = append(words, word.(string))
		}
		line := strings.Join(words, " ")
		require.Contains(t, line, probe.route, "%s reads %s", probe.name, probe.route)
		require.NotContains(t, line, "/healthz",
			"%s reads /healthz, whose handler flushes to NATS and reads the durable", probe.name)
		read++
	}

	require.Equal(t, 3, read, "the listener container's three probes were examined")
	t.Logf("%d probe(s) examined on the listener container", read)
}
