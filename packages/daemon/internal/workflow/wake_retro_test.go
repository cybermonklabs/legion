package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAMessageToTheRootArchitectOfAClosedTreeWakesItWhileARetroIsOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		started        bool
		rootTo         string
		releaseStopped bool
		wakes          bool
	}{
		{name: "a retro after a close of the tree is open", started: true, rootTo: "done", wakes: true},
		{name: "no retro of the tree is open", rootTo: "done"},
		{name: "a retro after a close of the tree is open, the root moved to backlog and not closed", started: true, rootTo: "backlog", wakes: true},
		{name: "a retro after a close of the tree is open, its architect stopped by the project release", started: true, rootTo: "done",
			releaseStopped: true, wakes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.engine.cfg.Pods = wakePods(t, r.pool)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			if tc.started {
				r.runTo(t, "LEGION-209", phase.Implementing)
			}
			r.person(t, "LEGION-209", "done")
			r.person(t, "LEGION-208", tc.rootTo)
			lingering(t, r.pool, "LEGION-208")
			if tc.releaseStopped {
				seedReleaseStoppedRun(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, "session-architect")
			} else {
				seedRunClaim(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, "queued", "session-architect")
			}

			mark := lastOutboxID(t, r.pool)
			token := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
			r.apply("role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: token, At: r.clock.now, Report: "report-1"})
			starts := startsSince(t, r.pool, "LEGION-208", mark)
			if !tc.wakes {
				if len(starts) != 0 {
					t.Fatalf("starts of the root after the message, %s, = %+v, want none", tc.name, starts)
				}
				return
			}
			if len(starts) != 1 {
				t.Fatalf("starts of the root after the message to %s = %+v, want the one wake of its architect for the open retro", token, starts)
			}
			wake := starts[0]
			if wake.Role != claim.RoleArchitect || !wake.RetroWake || wake.WakeKind != pods.WakeRoleMessage || wake.Phase != "" || wake.RetroRun != 0 ||
				wake.Generation != 1 || !strings.Contains(wake.Task, token) {
				t.Fatalf("the wake of the root architect = %+v, want its architect's start marked as a wake for an open retro, of kind %s, no phase and no run, its task naming %s",
					wake, pods.WakeRoleMessage, token)
			}
			if tc.rootTo != "done" && strings.Contains(wake.Task, "tree closed") {
				t.Fatalf("the wake's task of the root architect, its root moved to %s and not closed, says its tree closed: %s", tc.rootTo, wake.Task)
			}
		})
	}
}

func TestARetroWakeStandsForTheHourAfterTheTreesLastRetroEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		linger, after time.Duration
		wakes         bool
	}{
		{name: "the tree's last retro ended a minute before the message", linger: 3 * time.Hour, after: time.Minute, wakes: true},
		{name: "the tree's last retro ended more than an hour before the message", linger: 3 * time.Hour, after: time.Hour + time.Minute},
		{name: "the tree is past its linger, its last retro ended within the hour", linger: 30 * time.Minute, after: 31 * time.Minute, wakes: true},
		{name: "the tree is past its linger, its last retro ended more than an hour before the message", linger: 30 * time.Minute, after: time.Hour + time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.engine.cfg.Pods = wakePods(t, r.pool)
			r.engine.cfg.Linger = tc.linger
			r.root(t, phase.Admitted)
			r.runTo(t, "LEGION-208", phase.Implementing)
			r.person(t, "LEGION-208", "done")
			lingering(t, r.pool, "LEGION-208")
			seedRunClaim(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, "queued", "session-architect")
			if result := r.report(t, "LEGION-208", 1); result.Refusal != nil {
				t.Fatalf("the report of the root's retro was refused: %+v", result.Refusal)
			}
			if row, found := runRetroOf(t, r.pool, "LEGION-208", 1); !found || row.open() {
				t.Fatalf("the root's run_retros row after its report = %+v (found %t), want its retro ended: no retro of the tree is open", row, found)
			}

			r.at(tc.after)
			mark := lastOutboxID(t, r.pool)
			token := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
			r.apply("role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: token, At: r.clock.now, Report: "report-late"})
			var wakes []record.SuperviseRequest
			for _, request := range supervisesSince(t, r.pool, "LEGION-208", mark) {
				if request.Op == "start" && request.RetroWake {
					wakes = append(wakes, request)
				}
			}
			if !tc.wakes {
				if len(wakes) != 0 {
					t.Fatalf("retro wakes of the root architect %s after the end = %+v, want none", tc.after, wakes)
				}
				return
			}
			if len(wakes) != 1 || wakes[0].Role != claim.RoleArchitect || wakes[0].WakeKind != pods.WakeRoleMessage || !strings.Contains(wakes[0].Task, token) {
				t.Fatalf("retro wakes of the root architect %s after the tree's last retro ended = %+v, want its one wake for the message to %s", tc.after, wakes, token)
			}
		})
	}
}
