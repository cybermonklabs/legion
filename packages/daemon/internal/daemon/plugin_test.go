package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func newPluginSupervisor(t *testing.T, contract int, relaunchable bool) (*supervisor, *fake.Runtime) {
	t.Helper()
	rt := fake.NewRuntime()
	sup := newSupervisor(context.Background(), nil, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: &outboxClaimStore{}, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
		Limits:   supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts: supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
	}
	t.Cleanup(sup.stop)
	return sup, rt
}

func pluginTestLocator(token claim.Token) *runtime.Locator {
	return &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:1", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
}

func jsonLogger(buf *syncBuffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, nil))
}

const refusalWait = 10 * time.Second

func wantStoppedBeforeResumed(t *testing.T, rt *fake.Runtime, stale runtime.Locator) {
	t.Helper()
	stopped, resumed := -1, -1
	for i, call := range rt.Calls() {
		switch {
		case stopped < 0 && call.Method == "Stop" && call.Locator.Claim == stale.Claim && call.Locator.Incarnation == stale.Incarnation:
			stopped = i
		case resumed < 0 && call.Method == "Resume" && call.Spec.Claim == stale.Claim:
			resumed = i
		}
	}
	if stopped < 0 || resumed < 0 || stopped > resumed {
		t.Fatalf("the runtime saw %v, want %s's process %s suspended before its claim's first resume", rt.Methods(), stale.Claim, stale.Incarnation)
	}
}
