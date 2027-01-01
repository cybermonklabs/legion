package core

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAnAgentThatNamesAHiddenProjectIsHiddenWhereTheListOfAgentsShowsIt(t *testing.T) {
	t.Parallel()
	const agent, seenDaemon, hiddenDaemon = "agent", contracts.LegionDaemonSessionPrefix + "SEEN", contracts.LegionDaemonSessionPrefix + "HIDDEN"
	viewer := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"SEEN"}}
	hides := AgentsHiddenFrom(viewer, map[string]bool{agent: true, seenDaemon: true, hiddenDaemon: true})
	for _, row := range []struct {
		name   string
		agent  contracts.DispatchWorkflowActor
		hidden bool
	}{
		{"an agent that names no project", contracts.DispatchWorkflowActor{Kind: "session", ID: agent}, false},
		{"an agent of a project in sight", contracts.DispatchWorkflowActor{Kind: "session", ID: agent, Project: "SEEN"}, false},
		{"an agent of a hidden project", contracts.DispatchWorkflowActor{Kind: "session", ID: agent, Project: "HIDDEN"}, true},
		{"the daemon of a project in sight", contracts.DispatchWorkflowActor{Kind: "session", ID: seenDaemon}, false},
		{"the daemon of a hidden project", contracts.DispatchWorkflowActor{Kind: "session", ID: hiddenDaemon}, true},
	} {
		if hidden, asked := hides(row.agent), len(AgentsToAskFor(viewer, []contracts.DispatchWorkflowActor{row.agent})) != 0; hidden != row.hidden || asked == row.hidden {
			t.Errorf("%s: hidden %t and asked for %t, want hidden %t and asked for %t", row.name, hidden, asked, row.hidden, !row.hidden)
		}
	}
}
