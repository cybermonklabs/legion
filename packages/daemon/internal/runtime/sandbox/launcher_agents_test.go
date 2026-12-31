package sandbox

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func TestTheRuntimeAnswersForTheAgentsOfItsOwnLaunchers(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	session := g.r.launchers.Accept(implementerToken, launcherIssue(implementerToken), time.Time{},
		shimwire.LauncherHello{LauncherID: "launcher", PodUID: "pod", AgentPrograms: []string{shimwire.AgentProgramClaudeCode}})
	launcher, _ := serveLauncherPipe(t, session)
	sendFrame(t, launcher, launcherFirstState(3))
	g.eventually("the launcher's state to be read", session.Ready)
	if _, connected := g.r.AgentConnection(implementerToken, "pod", 3); !connected {
		t.Error("the launcher of the agent is connected to this runtime, and the runtime does not know it")
	}
}
