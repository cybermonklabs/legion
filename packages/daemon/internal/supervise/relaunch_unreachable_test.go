package supervise

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestReachRecoveryRequiresHeartbeatForAnOpenTurn(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	loc := &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "100:200", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	for _, row := range []struct {
		name string
		contract int
		backend runtime.Backend
		generation uint64
		incarnation string
		state ClaimState
		want string
	}{
		{"unknown-contract", 0, runtime.BackendOmp, 4, "100:200", StateWorking, "heartbeat"},
		{"old-contract", 23, runtime.BackendOmp, 4, "100:200", StateWorking, "heartbeat"},
		{"heartbeat-contract", 24, runtime.BackendOmp, 4, "100:200", StateWorking, ""},
		{"later-contract", 25, runtime.BackendOmp, 4, "100:200", StateWorking, ""},
		{"claude-open-turn", 24, runtime.BackendClaude, 4, "100:200", StateWorking, "open turn on Claude Code"},
		{"missing-backend", 24, "", 0, "", StateWorking, "unknown process backend"},
		{"unknown-backend", 24, "future", 4, "100:200", StateWorking, "unknown process backend"},
		{"old-generation", 24, runtime.BackendOmp, 3, "100:200", StateWorking, "unknown process backend"},
		{"old-incarnation", 24, runtime.BackendOmp, 4, "101:201", StateWorking, "unknown process backend"},
		{"idle-old-plugin", 0, runtime.BackendOmp, 4, "100:200", StateIdle, ""},
		{"idle-claude", 24, runtime.BackendClaude, 4, "100:200", StateIdle, ""},
		{"idle-unknown", 0, "", 0, "", StateIdle, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := Claim{State: row.state, Generation: 4, Locator: loc, PluginContract: row.contract,
				LastTurnStart: now.Add(-time.Hour), ActivityAt: now.Add(-30*time.Minute),
				Step: StepRecord{At: now.Add(-40*time.Minute), Tool: "bash"},
				ProcessBackend: ProcessBackend{Backend: row.backend, Generation: row.generation, Incarnation: row.incarnation}}
			why := EvaluateRelaunchGuard(c, time.Time{}, now, 24)
			if row.want == "" && why != "" || row.want != "" && !strings.Contains(why, row.want) { t.Fatalf("guard = %q, want %q", why, row.want) }
			c.Step.At = now.Add(-time.Minute)
			if why := EvaluateRelaunchGuard(c, time.Time{}, now, 24); !strings.Contains(why, "step") { t.Fatalf("earlier guard lost precedence: %q", why) }
		})
	}
}

func TestTheRelaunchGuardRefusesWithNothingStopped(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct { name string; age time.Duration; want bool }{
		{"before", 20*time.Minute-time.Second, true}, {"at", 20*time.Minute, false}, {"after", 20*time.Minute+time.Second, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := Claim{State: StateIdle, ActivityAt: now.Add(-time.Hour), Step: StepRecord{At: now.Add(-row.age)}}
			if why := RelaunchGuard(c, time.Time{}, now); (why != "") != row.want { t.Fatalf("guard at %s = %q", row.age, why) }
		})
	}
}
