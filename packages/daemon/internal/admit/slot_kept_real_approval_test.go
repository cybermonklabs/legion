package admit

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func reviewedRoot(t *testing.T, pool *pgxpool.Pool, key string, index int, waits ...string) record.Slot {
	t.Helper()
	return reviewedRootOnPR(t, pool, key, index, 42, waits...)
}

func reviewedRootOnPR(t *testing.T, pool *pgxpool.Pool, key string, index, number int, waits ...string) record.Slot {
	t.Helper()
	slot := slottedRoot(t, pool, key, phase.Reviewing, "needs_review", "B", index, waits...)
	seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: "spec-" + key, LatestVersion: 1, ApprovedVersion: new(1)})
	pwPullRequestNumbered(t, pool, key, number, record.PullRequestOpen)
	seedStandingEntry(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: roleToken(t, key, claim.RoleReviewer), Summary: pwReviewSummary,
		HandoffCommit: "head-42", HandoffRecord: "review-1", HandoffVersion: 1, CompletedAt: fixedNow.Add(-time.Hour)}, 1, "", fixedNow.Add(-2*time.Hour))
	return slot
}

func approve(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string) {
	t.Helper()
	pwApplied(t, pool, admission, "github", "approval-"+key, pwReview("APPROVED", "the change is right"))
	standsIn(t, pool, key, phase.Accepting, "the approval of the head the reviewer completed its round on moves it to its acceptance")
}

func queuedWork(t *testing.T, pool *pgxpool.Pool) record.Slot {
	t.Helper()
	p0Holder(t, pool, "LEGION-1", "A", record.P0)
	p0Queued(t, pool, "LEGION-90", "0", record.P0, nil)
	seedWaiting(t, pool, "LEGION-91", "Z")
	var held record.Slot
	for _, slot := range slots(t, pool) {
		if slot.Issue == "LEGION-1" {
			held = slot
		}
	}
	return held
}

func startsNoQueuedWork(t *testing.T, pool *pgxpool.Pool, why string) {
	t.Helper()
	for _, key := range []string{"LEGION-90", "LEGION-91"} {
		if holdsSlot(t, pool, key) {
			t.Fatalf("slots = %#v, want %s holding none: %s", slots(t, pool), key, why)
		}
	}
}

func TestARealApprovalKeepsApprovedWorkMovingUnderTheCap(t *testing.T) {
	t.Parallel()
	t.Run("the approval keeps the slot, and a send-back runs on it before any pass", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 1)
		admission.UseP0Bound(new(1))
		const reviewed = "LEGION-200"
		kept := reviewedRoot(t, pool, reviewed, 0)
		p0 := queuedWork(t, pool)

		tick(t, pool, admission, "pass-in-reviewing")
		assertSlots(t, pool, []record.Slot{kept, p0})
		startsNoQueuedWork(t, pool, "the cap and the P0 bound are full")

		approve(t, pool, admission, reviewed)
		assertSlots(t, pool, []record.Slot{kept, p0})
		startsNoQueuedWork(t, pool, "the approval's pass gives no slot to work that never started")

		by, generation, entry := rootArchitectsRead(t, pool, reviewed)
		accepted(t, pool, "sent-back", intake.BackwardMove{Issue: reviewed, Requester: claim.RoleArchitect,
			To: phase.Implementing, Reason: "the change needs work the acceptance found", By: by, Generation: generation, Entry: entry},
			admission.engine)
		standsIn(t, pool, reviewed, phase.Implementing, "the architect sent the work back to implementing")
		onItsSlot(t, pool, reviewed, claim.RoleImplementer, "the send-back starts the implementer on the slot the issue kept")
		assertSlots(t, pool, []record.Slot{kept, p0})

		tick(t, pool, admission, "pass-after-the-send-back")
		assertSlots(t, pool, []record.Slot{kept, p0})
		onItsSlot(t, pool, reviewed, claim.RoleImplementer, "the pass after the send-back leaves the implementer on the same slot")
		startsNoQueuedWork(t, pool, "the send-back takes no new slot")
	})
}

func seedKeptSlotPlan(t *testing.T, pool *pgxpool.Pool, key string, position int, words ...string) {
	t.Helper()
	version, tasks, _ := ownersPlanRows(t, key, key, 1, record.PlanTask{State: record.TaskWaiting})
	roles := plan.BuiltinRoles()
	steps := make([]record.PlanStep, 0, len(words))
	for i, word := range words {
		role, agent, _ := strings.Cut(word, ":")
		steps = append(steps, record.PlanStep{Issue: key, Generation: version.Generation, Task: tasks[0].Task,
			Position: i + 1, Role: role, Type: roles[role].Type, AgentKey: agent})
	}
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := t.Context(), record.NewStore()
		at := record.PhaseAt(record.Line(steps, true), record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.TaskRunning)
		if err := replaceSeededPlan(ctx, tx, records, key, version, tasks, steps, at); err != nil {
			t.Fatalf("place %s on its owner's plan: %v", key, err)
		}
		if at == phase.Reviewing {
			if _, err := recordtest.SeedEntry(ctx, tx, records, key, claim.RoleReviewer, record.RunEntry{Entry: 1}, fixedNow.Add(-2*time.Hour)); err != nil {
				t.Fatalf("seed task a's review entry: %v", err)
			}
			row := record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: roleToken(t, key, claim.RoleReviewer),
				StepTask: "a", StepPlace: position, Summary: pwReviewSummary, HandoffCommit: "head-42",
				HandoffRecord: "review-1", HandoffVersion: 1, CompletedAt: fixedNow.Add(-time.Hour)}
			if err := records.PutPhase(ctx, tx, row); err != nil {
				t.Fatalf("seed task a's completed review: %v", err)
			}
		}
	})
}

func signOffForKeptSlot(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string) {
	t.Helper()
	by, generation, entry := rootArchitectsRead(t, pool, key)
	accepted(t, pool, "sign-off-"+key, intake.SignOff{Issue: key, By: by, Generation: generation, Entry: entry},
		admission.engine, admission)
}

func claimableWithoutSlot(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, why string) {
	t.Helper()
	if start := claimableFor(t, pool, key, role, why); start.needsSlot {
		t.Fatalf("the start of %s = %+v, want no slot mark: %s", key, start, why)
	}
}
