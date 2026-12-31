package sandbox

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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

func TestALauncherHearsThatItsSavedWaitsAreTaken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		serves, says bool
	}{
		{"a daemon that serves agents, and a launcher that sends waits", true, true},
		{"a launcher from before the waits", true, false},
		{"a daemon without agents", false, true},
	} {
		r := &Runtime{launchers: testLaunchers()}
		if tc.serves {
			r.launchers.AgentRuns = struct{ launcherconn.AgentRuns }{}
		}
		ack := r.launcherHelloAck(issuePod{}, shimwire.LauncherHello{SavedWaits: tc.says})
		if want := tc.serves && tc.says; ack.DeclaredWaits != want {
			t.Errorf("%s: the answer says that waits are taken: %t, want %t", tc.name, ack.DeclaredWaits, want)
		}
	}
}
