package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// roleForAnswers is the role phase.RoleFor answers for each phase, written out here rather than
// read from phase.RoleFor, so a phase added to the daemon fails this test until somebody decides
// what role works it. Step answers none: the role that works it is the issue's own, the role of its
// running step (record.Issue.RoleAt). The architect works two of them: admitted, where a root's own
// architect reads its spec and decomposes its tree, and accepting, where it signs the work off on
// an issue with no plan rows. No row of the table starts a claim of the architect for either: a row
// into accepting starts the agent of its place as every row does (startEffects), and where that
// agent is the architect no claim starts (Engine.start); and every site that starts, resumes or
// reports a phase's worker skips the architect, which internal/textcheck's
// TestEveryReaderOfRoleForLeavesTheArchitectUnchanged holds for every reader of RoleFor in the
// daemon. No role works awaiting_children: a parent waiting on its open children holds the start of
// the phase it stopped, and no role of it is woken until the admission pass gives that start back
// (dispatch://INFRA-3320 R11).
var roleForAnswers = map[phase.Phase]claim.Role{
	phase.Admitted:         claim.RoleArchitect,
	phase.AwaitingPerson:   "",
	phase.AwaitingChildren: "",
	phase.Planning:         claim.RolePlanner,
	phase.Implementing:     claim.RoleImplementer,
	phase.Testing:          claim.RoleTester,
	phase.Reviewing:        claim.RoleReviewer,
	phase.Step:             "",
	phase.Accepting:        claim.RoleArchitect,
	phase.Retro:            claim.RoleImplementer,
	phase.Merging:          claim.RoleMerger,
	phase.Done:             "",
	phase.Held:             "",
}

// R1: phase.RoleFor answers the architect for admitted, beside accepting, and this package's
// forwarder of the same name answers what it answers. The phases come from phase.All, so the test
// reads the whole phase set the daemon writes and not a list of its own.
func TestRoleForAnswersEveryPhaseOfPhaseAll(t *testing.T) {
	t.Parallel()
	for _, p := range phase.All {
		want, written := roleForAnswers[p]
		if !written {
			t.Errorf("phase %s is in phase.All and in no entry of this test's table: decide which role works it, and write it here", p)
			continue
		}
		if got := phase.RoleFor(p); got != want {
			t.Errorf("phase.RoleFor(%s) = %q, want %q", p, got, want)
		}
		if got := RoleFor(p); got != want {
			t.Errorf("workflow.RoleFor(%s) = %q, want the %q phase.RoleFor answers: the forwarder restates nothing", p, got, want)
		}
	}
	for p := range roleForAnswers {
		if !slices.Contains(phase.All, p) {
			t.Errorf("this test's table holds phase %s, which phase.All does not: remove it here", p)
		}
	}
}
