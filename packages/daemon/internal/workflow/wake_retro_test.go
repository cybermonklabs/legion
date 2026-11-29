package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// retroWakesOf is the starts newer than mark of key's architect marked as a retro's wake
// (record.SuperviseRequest.RetroWake).
func retroWakesOf(t *testing.T, r *retroRig, key string, mark int64) []record.SuperviseRequest {
	t.Helper()
	var wakes []record.SuperviseRequest
	for _, request := range supervisesSince(t, r.pool, key, mark) {
		if request.Op == "start" && request.RetroWake {
			wakes = append(wakes, request)
		}
	}
	return wakes
}

// A finding the agent of a retro after a close publishes to the role topic of the architect of its
// issue's gate root on the Dispatch chain, while no live session holds that role, reaches the
// daemon as the Envoy listener's role_message wake (P6). The gate root here is the root LEGION-208,
// a person closed it after its child LEGION-209 closed, and its close suspended its architect's
// claim as the daemon's own (suspended_by daemon), which a wake of a released pod never takes;
// while a retro after the close of an issue it is the gate root of is open, the daemon wakes that
// claim all the same: one start of the gate root's architect, marked as that wake
// (record.SuperviseRequest.RetroWake), of the wake's kind, naming no phase and no run, whose task
// names the topic the message was published to. With no such retro open the same message wakes
// nothing, as before (s19: TestAWakeDoesNothingOnceTheDaemonTookTheClaimOver and
// TestAWakeDoesNothingOnceTheIssueHasLeftTheWorkflow), and nor does it once the gate root is back
// in Legion's work, whose own starts bring its architect back. A gate root a person moved to
// backlog, which leaves Legion's work but does not close, is woken the same way, and the wake's
// task does not say that it closed.
func TestAMessageToTheGateRootsArchitectWakesItWhileARetroUnderItIsOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// started runs the child into implementing before its close, so the close owes its retro;
		// a child closed before its first phase owes none, and no retro under the root is open.
		started bool
		// rootTo is the status a person moves the root to once the child closed: done, which closes
		// it, or backlog, which stops it with no close.
		rootTo string
		// back is whether a person then sets the root back to todo, which returns it to work.
		back bool
	}{
		{name: "a retro after the close of an issue under it is open", started: true, rootTo: "done"},
		{name: "no retro after a close of an issue under it is open", rootTo: "done"},
		{name: "a retro after the close of an issue under it is open, the root moved to backlog and not closed", started: true, rootTo: "backlog"},
		{name: "a retro after the close of an issue under it is open, the root back in work", started: true, rootTo: "done", back: true},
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
			if root := issueRecord(t, r.pool, "LEGION-208"); root == nil || record.InLegionsWork(*root) {
				t.Fatalf("the root after a person's %s = %+v, want it out of Legion's work", tc.rootTo, root)
			}
			if tc.back {
				r.person(t, "LEGION-208", "todo")
				if root := issueRecord(t, r.pool, "LEGION-208"); root == nil || !record.InLegionsWork(*root) {
					t.Fatalf("the root after a person's todo = %+v, want it back in Legion's work", root)
				}
			}
			seedRunClaim(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, "suspended", "daemon", "session-architect")

			mark := r.mark(t)
			token := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
			r.apply("role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: token, At: r.clock.now, Report: "report-1"})
			wakes := retroWakesOf(t, r, "LEGION-208", mark)
			if !tc.started || tc.back {
				if len(wakes) != 0 {
					t.Fatalf("retro wakes of the gate root's architect after the message = %+v, want none", wakes)
				}
				return
			}
			if len(wakes) != 1 {
				t.Fatalf("retro wakes of the gate root's architect after the message to %s = %+v, want the one wake for the open retro", token, wakes)
			}
			wake := wakes[0]
			if wake.Role != claim.RoleArchitect || wake.WakeKind != pods.WakeRoleMessage || wake.Phase != "" || wake.RetroRun != 0 ||
				wake.Generation != 1 || !strings.Contains(wake.Task, token) {
				t.Fatalf("the wake of the gate root's architect = %+v, want its architect's start marked as a wake for an open retro, of kind %s, no phase and no run, its task naming %s",
					wake, pods.WakeRoleMessage, token)
			}
			if !strings.Contains(wake.Task, "left Legion's work") || strings.Contains(wake.Task, "issue closed") {
				t.Fatalf("the wake's task of the gate root's architect, moved to %s, does not say it left Legion's work, or says it closed: %s", tc.rootTo, wake.Task)
			}
		})
	}
}

// A retro's agent publishes its finding and reports a moment later, so the listener's report of
// the message can reach the daemon after that report ended the last open retro after a close under
// the gate root. Envoy keeps the message for an hour (pods.RetroWakeWindow), and for that hour after
// that retro ended, the gate root's architect its close suspended is woken for it as while a retro
// is open: one start of the architect marked as a retro's wake. Here the root's own retro is the
// only one, the root being its own gate root. A message more than that hour after the end wakes
// nothing.
func TestARetroWakeStandsForTheHourAfterTheLastRetroUnderTheGateRootEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		after time.Duration
		wakes bool
	}{
		{name: "the last retro ended a minute before the message", after: time.Minute, wakes: true},
		{name: "the last retro ended more than an hour before the message", after: time.Hour + time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.engine.cfg.Pods = wakePods(t, r.pool)
			r.root(t, phase.Admitted)
			r.runTo(t, "LEGION-208", phase.Implementing)
			r.person(t, "LEGION-208", "done")
			seedRunClaim(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, "suspended", "daemon", "session-architect")
			if result := r.report(t, "LEGION-208", 1); result.Refusal != nil {
				t.Fatalf("the report of the root's retro was refused: %+v", result.Refusal)
			}
			if row, found := runRetroOf(t, r.pool, "LEGION-208", 1); !found || row.open() {
				t.Fatalf("the root's run_retros row after its report = %+v (found %t), want its retro ended: no retro under the gate root is open", row, found)
			}

			r.at(tc.after)
			mark := r.mark(t)
			token := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
			r.apply("role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: token, At: r.clock.now, Report: "report-late"})
			wakes := retroWakesOf(t, r, "LEGION-208", mark)
			if !tc.wakes {
				if len(wakes) != 0 {
					t.Fatalf("retro wakes of the gate root's architect %s after the end = %+v, want none", tc.after, wakes)
				}
				return
			}
			if len(wakes) != 1 || wakes[0].Role != claim.RoleArchitect || wakes[0].WakeKind != pods.WakeRoleMessage || !strings.Contains(wakes[0].Task, token) {
				t.Fatalf("retro wakes of the gate root's architect %s after the last retro ended = %+v, want its one wake for the message to %s", tc.after, wakes, token)
			}
		})
	}
}
