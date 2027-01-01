package sandbox

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/launcherconn"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func TestALauncherHelloAddsAgentRunsOnlyWhenTheDaemonServesThem(t *testing.T) {
	t.Parallel()
	r := &Runtime{launchers: testLaunchers()}
	legacy := r.launcherHelloAck(issuePod{}, shimwire.LauncherHello{})
	if legacy.AgentRuns {
		t.Fatal("a daemon with no agent support advertised it")
	}
	r.launchers.AgentRuns = struct{ launcherconn.AgentRuns }{}
	supported := r.launcherHelloAck(issuePod{}, shimwire.LauncherHello{})
	if !supported.AgentRuns {
		t.Fatal("the active support control advertised no agent runs")
	}
	supported.AgentRuns = false
	if !reflect.DeepEqual(legacy, supported) {
		t.Fatalf("unrelated hello capabilities changed: legacy=%+v supported=%+v", legacy, supported)
	}
}
