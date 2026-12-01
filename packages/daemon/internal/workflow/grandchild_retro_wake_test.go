package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// grandchildRetroWakes is every start among requests marked as a retro's wake.
func grandchildRetroWakes(requests []record.SuperviseRequest) []record.SuperviseRequest {
	var got []record.SuperviseRequest
	for _, request := range requests {
		if request.Op == "start" && request.RetroWake {
			got = append(got, request)
		}
	}
	return got
}

// The tester's red test of INFRA-4730 at 58c85f51 (it passes at main 7d1b64cc). The gate root of a grandchild G (LEGION-210) on its Dispatch chain G -> C1 (LEGION-209) ->
// R (LEGION-208) is the root R: C1 never held a gate of its own, and G's retro task after its close
// names R's architect topic. Once C1 has closed (its own retro reported) and R has left Legion's
// work (moved to backlog, or closed with its own retro reported over an hour before), G's retro is
// still open: a message to R's suspended architect (the topic G's task named) should still wake
// it, as it does for a child directly under R (the control), and C1, which never held its own
// gate, takes no wake. The docs' sentence: "through a retro after a close, the agent of that retro
// and the architect of that issue's gate root, whose claim the gate root's stop suspended or its
// close retired".
func TestAGrandchildsRetroWakeStaysWithItsRootOnceItsParentAndRootLeaveWork(t *testing.T) {
	t.Parallel()
	const root, mid, leaf = "LEGION-208", "LEGION-209", "LEGION-210"
	for _, tc := range []struct {
		name   string
		depth2 bool
		rootTo string
	}{
		{name: "control: G directly under R, R to backlog", rootTo: "backlog"},
		{name: "G under closed C1 under R, R to backlog", depth2: true, rootTo: "backlog"},
		{name: "G under closed C1 under R, R closed and its retro reported", depth2: true, rootTo: "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.engine.cfg.Pods = wakePods(t, r.pool)
			r.root(t, phase.Implementing)
			if tc.depth2 {
				r.member(t, mid, root, phase.Admitted, 0)
				r.member(t, leaf, mid, phase.Admitted, 44)
			} else {
				r.member(t, leaf, root, phase.Admitted, 44)
			}
			r.runTo(t, leaf, phase.Implementing)
			mark := r.mark(t)
			r.person(t, leaf, "done")
			starts := retroStartsOf(supervisesSince(t, r.pool, leaf, mark))
			if len(starts) != 1 {
				t.Fatalf("starts of G's retro after its close = %+v, want one", starts)
			}
			rootTopic, midTopic := architectTopic(t, root), architectTopic(t, mid)
			t.Logf("G's retro task names R's topic %t, C1's topic %t", strings.Contains(starts[0].Task, rootTopic), strings.Contains(starts[0].Task, midTopic))
			if !strings.Contains(starts[0].Task, rootTopic) {
				t.Fatalf("G's retro task names no %s, R's architect topic:\n%s", rootTopic, starts[0].Task)
			}
			if tc.depth2 {
				r.person(t, mid, "done")
				if row, found := runRetroOf(t, r.pool, mid, 3); found && row.open() {
					if result := r.report(t, mid, 3); result.Refusal != nil {
						t.Fatalf("the report of C1's own retro was refused: %+v", result.Refusal)
					}
					t.Logf("C1 closed; its own retro after the close reported")
				}
			}
			r.person(t, root, tc.rootTo)
			if row, found := runRetroOf(t, r.pool, root, 1); found && row.open() {
				if result := r.report(t, root, 1); result.Refusal != nil {
					t.Fatalf("the report of R's own retro was refused: %+v", result.Refusal)
				}
				t.Logf("R closed; its own retro after the close reported")
			}
			r.clock.now = r.clock.now.Add(time.Hour + 5*time.Minute)
			for _, key := range []string{root, mid, leaf} {
				if issue := issueRecord(t, r.pool, key); issue != nil {
					t.Logf("%s: status %s phase %s", key, issue.Status, issue.Phase)
				}
				for _, row := range runRetrosOf(t, r.pool, key) {
					t.Logf("run_retros %s: generation %d opened %v ended %v", key, row.generation, row.openedAt, row.ended)
				}
			}
			if row, found := runRetroOf(t, r.pool, leaf, 3); !found || !row.open() {
				t.Fatalf("G's retro = %+v (found %t), want it still open", row, found)
			}
			seedRunClaim(t, r.pool, root, claim.RoleArchitect, 1, "suspended", "daemon", "session-architect-root")
			if tc.depth2 {
				seedRunClaim(t, r.pool, mid, claim.RoleArchitect, 3, "suspended", "daemon", "session-architect-mid")
			}
			woken := r.mark(t)
			r.apply("br7f-gc-role-root", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: treeRoleToken(t, root, claim.RoleArchitect), At: r.clock.now, Report: "br7f-gc-root"})
			wakes := grandchildRetroWakes(supervisesSince(t, r.pool, root, woken))
			t.Logf("retro wakes of R's architect after a message to the topic G's task named: %d", len(wakes))
			if len(wakes) != 1 {
				t.Errorf("retro wakes of R's architect after a message to %s = %+v, want one: G's retro is open and its task sent the finding there", rootTopic, wakes)
			}
			if tc.depth2 {
				woken = r.mark(t)
				r.apply("br7f-gc-role-mid", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: treeRoleToken(t, mid, claim.RoleArchitect), At: r.clock.now, Report: "br7f-gc-mid"})
				midWakes := grandchildRetroWakes(supervisesSince(t, r.pool, mid, woken))
				t.Logf("retro wakes of C1's architect after a message to it: %d", len(midWakes))
				if len(midWakes) != 0 {
					t.Errorf("retro wakes of C1's architect = %+v, want none: C1 never held its own gate", midWakes)
				}
			}
		})
	}
}
