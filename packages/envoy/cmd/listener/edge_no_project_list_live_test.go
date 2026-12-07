//go:build natslive

package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

// TestEdgeNoProjectListEdgeStartsWithNoProjectSetting holds the first clause of R3: Dispatch
// answers the token two random project keys, and none of them is in the edge's environment, in a
// file its environment names, in the hub's BROKER_NATS_SERVICES or in what the edge logged up to
// its readiness, so the edge was told of neither. The edge serves both: its client's socket opens,
// its registration of each project's topic is served, and a comment on each project reaches the
// socket. An edge started with ENVOY_EDGE_PROJECTS beside its settings is refused at its start,
// naming the setting and that the edge reads each token's projects from Dispatch. The negative
// control: an edge started from a setting or a broker entry that names a project fails the row
// naming that project.
func TestEdgeNoProjectListEdgeStartsWithNoProjectSetting(t *testing.T) {
	t.Parallel()
	first, second := randomProjectKey(t), randomProjectKey(t)
	for second == first {
		second = randomProjectKey(t)
	}
	const session = "ses_edge_no_list"
	stack := startEdgeAgentStack(t, edgeAgentStackOptions{})
	edge := stack.edges[edgeAgentMachineA]
	startOutput := edge.Output.String()

	settings := append([]string{"ENVOY_MACHINE_ID=" + edgeAgentMachineA}, stack.edgeEnv[edgeAgentMachineA]...)
	for _, key := range []string{first, second} {
		for _, entry := range settings {
			if strings.Contains(entry, key) {
				t.Errorf("the edge's setting %s names project %s", entry, key)
			}
			name, value, _ := strings.Cut(entry, "=")
			if !strings.HasSuffix(name, "_FILE") {
				continue
			}
			raw, err := os.ReadFile(value)
			if err != nil {
				t.Fatalf("read the file the edge's %s names: %v", name, err)
			}
			if strings.Contains(string(raw), key) {
				t.Errorf("the file the edge's %s names holds project %s", name, key)
			}
		}
		if strings.Contains(stack.hub.services, key) {
			t.Errorf("the hub's BROKER_NATS_SERVICES=%q names project %s", stack.hub.services, key)
		}
		if strings.Contains(startOutput, key) {
			t.Errorf("the edge logged project %s before any request named it:\n%s", key, startOutput)
		}
	}

	token := newEdgeAgentCredential(t, "ada", "tok-no-list", first, second)
	stack.dispatch.live(t, token)
	client := newEdgeAgentClient()
	socket := client.open(t, edge.port, token, session)
	client.mustRegister(t, edge.port, token, session, issueTopic(first, first+"-1"), issueTopic(second, second+"-1"))
	a, _ := stack.hub.storeIssueEvent(t, first, first+"-1")
	b, _ := stack.hub.storeIssueEvent(t, second, second+"-1")
	socket.awaitDelivered(t, "a comment on "+first+"-1 and on "+second+"-1, projects only Dispatch's answer for token "+token.id+" names, to session "+session+"'s socket", a.EventID, b.EventID)

	refused := startEdgeAgentProcess(t, stack.binary, "an edge started with ENVOY_EDGE_PROJECTS", edgeAgentMachineA,
		append(stack.edgeEnvOf(t, edgeAgentMachineA), edgeAgentEnvEdgeProjects+"="+first)...)
	select {
	case <-refused.Exited:
	case <-time.After(listenerWaitBound(t)):
		t.Fatalf("the edge started with %s=%s beside its edge settings was still running %s later; it must refuse to start:\n%s",
			edgeAgentEnvEdgeProjects, first, listenerWaitBound(t), refused.Output.String())
	}
	if out := refused.Output.String(); refused.Cmd.ProcessState.Success() || !strings.Contains(out, edgeAgentEnvEdgeProjects) || !strings.Contains(out, "Dispatch") {
		t.Fatalf("the edge started with %s=%s exited %v, want a refusal naming %s and that the edge reads each token's projects from Dispatch:\n%s",
			edgeAgentEnvEdgeProjects, first, refused.Cmd.ProcessState, edgeAgentEnvEdgeProjects, out)
	}
}
