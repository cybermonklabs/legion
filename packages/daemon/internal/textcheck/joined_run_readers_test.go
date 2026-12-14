package textcheck

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A run's kind and role, rather than a global phase-to-role lookup, determine its phase.
// The architect's acceptance is a step, while admitted is not a run.
func TestRunPhaseKeepsTheRoleOfEachJoinedStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		kind string
		role claim.Role
		want phase.Phase
		ok   bool
	}{
		{"tester", "step", claim.RoleTester, phase.Testing, true},
		{"reviewer", "step", claim.RoleReviewer, phase.Reviewing, true},
		{"owner acceptance", "step", claim.RoleArchitect, phase.Accepting, true},
		{"deployment role", "step", claim.Role("critic"), phase.Step, true},
		{"retro", "retro", claim.RoleImplementer, phase.Retro, true},
		{"merge", "merge", claim.RoleMerger, phase.Merging, true},
		{"step without role", "step", "", "", false},
		{"no run at admitted", "admitted", claim.RoleArchitect, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := pods.RunPhase(tc.kind, tc.role)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("RunPhase(%q, %q) = %q, %t; want %q, %t", tc.kind, tc.role, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// A plan row naming a worker cannot create an architect's phase worker before the task starts.
func TestAdmittedIssueRunsNoPlanStep(t *testing.T) {
	t.Parallel()
	rows := []pods.RunningRow{{Task: "a", Kind: "step", Position: 1, At: 1, Role: "acceptance", Key: "owner"}}
	if got := record.RunningOf(record.PhaseCopy{Phase: phase.Admitted}, true, rows); len(got) != 0 {
		t.Fatalf("RunningOf(admitted) = %+v; want no running steps", got)
	}
}

// Joined steps retain their own roles and positions at the tester's phase. A reported step is
// absent, not substituted for the other worker. TestAJoinKeepsEachReportUntilItsTaskMoves covers
// the database read and writes that produce these rows.
func TestJoinedRunningRowsKeepEachWorkersRoleAndPlace(t *testing.T) {
	t.Parallel()
	tester := pods.RunningRow{Task: "a", Kind: "step", Position: 2, At: 2, Role: "tester", Agent: "tester", Lead: "tester"}
	reviewer := pods.RunningRow{Task: "a", Kind: "step", Position: 2, At: 3, Role: "reviewer", Agent: "reviewer", Lead: "tester"}
	for _, tc := range []struct {
		name   string
		rows   []pods.RunningRow
		roles  []claim.Role
		places []int
	}{
		{"both run", []pods.RunningRow{tester, reviewer}, []claim.Role{claim.RoleTester, claim.RoleReviewer}, []int{2, 3}},
		{"tester reported", []pods.RunningRow{reviewer}, []claim.Role{claim.RoleReviewer}, []int{3}},
		{"reviewer reported", []pods.RunningRow{tester}, []claim.Role{claim.RoleTester}, []int{2}},
		{"both reported", nil, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := record.RunningOf(record.PhaseCopy{Phase: phase.Testing}, true, tc.rows)
			if len(got) != len(tc.roles) {
				t.Fatalf("running steps = %+v; want %d", got, len(tc.roles))
			}
			for i, step := range got {
				if step.Task != "a" || step.Role != tc.roles[i] || step.Phase != phase.Testing || step.Place.Position != 2 || step.At.Position != tc.places[i] || step.RunsAsAgent != claim.Agent(tc.roles[i]) {
					t.Errorf("running step %d = %+v; want task a, role %s, phase testing, join place 2 and own place %d", i, step, tc.roles[i], tc.places[i])
				}
			}
		})
	}
}

// The reviewer's presence opens review at testing; the tester alone must not. The joined round
// can remain open after that step reports, but that separate question is not ReviewOpen.
func TestJoinedReviewOpenTracksTheReviewingStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rows []pods.RunningRow
		want bool
	}{
		{"both run", []pods.RunningRow{
			{Task: "a", Kind: "step", Position: 2, At: 2, Role: "tester", Agent: "tester", Lead: "tester"},
			{Task: "a", Kind: "step", Position: 2, At: 3, Role: "reviewer", Agent: "reviewer", Lead: "tester"},
		}, true},
		{"reviewer alone", []pods.RunningRow{
			{Task: "a", Kind: "step", Position: 2, At: 3, Role: "reviewer", Agent: "reviewer", Lead: "tester"},
		}, true},
		{"tester alone", []pods.RunningRow{
			{Task: "a", Kind: "step", Position: 2, At: 2, Role: "tester", Agent: "tester", Lead: "tester"},
		}, false},
		{"neither runs", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := record.Issue{Phase: phase.Testing, Running: record.RunningOf(record.PhaseCopy{Phase: phase.Testing}, true, tc.rows)}
			if got := issue.ReviewOpen(); got != tc.want {
				t.Fatalf("ReviewOpen() = %t with %+v; want %t", got, issue.Running, tc.want)
			}
		})
	}
}
