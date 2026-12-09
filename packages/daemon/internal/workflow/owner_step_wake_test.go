package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// newOwnerWakeRig is the rig with LEGION-208 at step 1 of `implementer:owner tester`, the owner's
// own step, which the gate's opening started, and the owner's released claim serving no run. It
// answers the rig and the owner's claim.
func newOwnerWakeRig(t *testing.T) (wakeRig, claim.Token) {
	t.Helper()
	rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
		seedStepsPlan(t, pool, "LEGION-208", wakeIssueGeneration, "implementer:owner", "tester")
	})
	owner := wakeToken(t, claim.RoleArchitect)
	setWakeIssuePhase(t, rig.pool, phase.Admitted)
	seedTreeLifecycle(t, rig.pool, "LEGION-208")
	move(t, rig.pool, rig.engine, "LEGION-208", TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	execSQL(t, rig.pool, `update claims set serving_generation = 0 where token = $1`, string(owner))
	return rig, owner
}

// startClaimOf is the claim a supervise start row of LEGION-208 stands for: the claim it names,
// else its role's own token, which a row of a role's own claim names none of
// (record.SuperviseClaimNamed). The owner is the issue's own architect, so its row names none.
func startClaimOf(t *testing.T, start record.SuperviseRequest) claim.Token {
	t.Helper()
	token, err := start.ClaimOf(wakeProjectToken(t), "LEGION-208")
	if err != nil {
		t.Fatalf("read the claim of the start %+v: %v", start, err)
	}
	return token
}

// At the owner's own place, a step of the key owner is the owner's work, so a settlement on the
// head of the issue's pull request wakes the owner's released claim, the issue's own architect,
// with the settlement's task, as it wakes a released worker at a worker's step. That claim serves
// no run here, as a child's architect started with no task serves none: an architect is told its
// steps by notices, which no delivery of a run carries, and the owner is the issue's by rule
// whatever run its claim served last. The woken owner is told no role message of the settlement
// that woke it. The control is a wake that reads the worker of the open phase alone, which names
// none at the owner's place and so wakes nobody.
func TestASettlementWakesTheReleasedOwnerAtItsOwnStep(t *testing.T) {
	t.Parallel()
	rig, owner := newOwnerWakeRig(t)
	assertWalksAt(t, rig.pool, rig.engine, "LEGION-208", phase.Implementing, stepPlace(1))

	rig.apply("settled", settlement("head1", "build"))

	oneWake(t, rig.pool, claim.RoleArchitect, pods.WakeChecks, "head1", "build")
	if starts := superviseRowsOf(t, rig.pool, "LEGION-208", "start"); len(starts) != 1 || startClaimOf(t, starts[0]) != owner {
		t.Fatalf("the settlement's starts = %+v, want the one wake naming the owner's claim %s", starts, owner)
	}
	if told := roleMessageTokens(t, rig.pool); slices.Contains(told, string(owner)) {
		t.Fatalf("the settlement's role messages = %v, want none to the owner %s: its wake task names the settlement", told, owner)
	}
}

// At the owner's own place, the backstop a release arms for the owner at its own step
// (internal/daemon's armBackstops) brings the owner back when it comes due, for a step that waits
// on something no CI settlement reports, a deploy say. Once the first owner-step of the open run
// is published (gone from the outbox) and none is queued, the backstop of the role architect wakes
// the owner's released claim (record.OwnerClaim), whatever run its claim served last, with the
// backstop's task, and tells the owner its step again through the one writer of the notice: exactly
// one owner-step of that run, its task the task the step's start told it, line for line.
func TestTheBackstopWakesTheReleasedOwnerAtItsOwnStep(t *testing.T) {
	t.Parallel()
	rig, owner := newOwnerWakeRig(t)
	first := ownerSteps(t, rig.pool, "LEGION-208")
	if len(first) != 1 {
		t.Fatalf("the gate's opening told %+v, want one owner-step", first)
	}
	dropNotices(t, rig.pool, "LEGION-208")
	id := armBackstop(t, rig.pool, claim.RoleArchitect, wakeAt.Add(-time.Minute))
	rig.apply("backstop", intake.PodBackstopDue{ID: id, Issue: "LEGION-208", Role: claim.RoleArchitect})

	oneWake(t, rig.pool, claim.RoleArchitect, pods.WakeBackstop)
	if starts := superviseRowsOf(t, rig.pool, "LEGION-208", "start"); len(starts) != 1 || startClaimOf(t, starts[0]) != owner {
		t.Fatalf("the backstop's starts = %+v, want the one wake naming the owner's claim %s", starts, owner)
	}
	told := ownerSteps(t, rig.pool, "LEGION-208")
	if len(told) != 1 || told[0].OwnerStep == nil || *told[0].OwnerStep != *first[0].OwnerStep {
		t.Fatalf("the backstop told %+v, want exactly one owner-step of the open run %+v", told, first[0].OwnerStep)
	}
	if told[0].Reason != first[0].Reason {
		t.Fatalf("the backstop's owner-step holds %q, want the task the step's start told, line for line: %q", told[0].Reason, first[0].Reason)
	}
}
