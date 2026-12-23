package gcp_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClusteredNatsHubAdvertiserScriptHoldsNoDeadHealthGate(t *testing.T) {
	t.Parallel()
	template := deploymentPodTemplate(t, runClusteredHub(t, clusteredArgs()), clusteredTailnetName)
	command := podContainer(t, template, "advertiser")["command"].([]any)
	require.Len(t, command, 3, "the advertiser runs /bin/sh -c with one script")
	script := command[2].(string)

	lines := strings.Count(script, "\n")
	require.NotZero(t, lines, "the advertiser's script is empty, so its absences prove nothing")
	for _, dead := range []string{"\nhealth=", "\nhealth_timeout=", "\nrise=", "\nfall=", "healthy()"} {
		require.NotContains(t, script, dead, "the advertiser's script still carries the dead health gate (%q)", dead)
	}
	t.Logf("%d line(s) examined in the advertiser's script", lines)
}
