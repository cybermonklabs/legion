package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

var keptAdmittedAt = fixedNow.Add(-time.Hour)

func slottedRoot(t *testing.T, pool *pgxpool.Pool, key string, stands phase.Phase, status, rank string, index int, waits ...string) record.Slot {
	t.Helper()
	putIssue(t, pool, record.Issue{Key: key, Tree: key, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: testProject, Title: key, Phase: stands, Generation: 1,
		Status: status, DispatchStatus: status, Rank: rank, HandedOver: true, LastDispatchSeq: 1})
	seedMirror(t, pool, key, status, waits...)
	seedLifecycle(t, pool, key)
	slot := record.Slot{Issue: key, Index: index, AdmittedAt: keptAdmittedAt}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutSlot(context.Background(), tx, slot); err != nil {
			t.Fatalf("put the slot of %s: %v", key, err)
		}
		if record.PastReviewSlotPhase(stands) {
			binding := record.SlotBinding{Tree: key, Generation: 1, Task: "default", PullRequest: 42,
				ReviewEntry: 1, Head: "approved-head", ApprovedAt: keptAdmittedAt}
			if err := record.NewStore().BindSlot(t.Context(), tx, key, binding); err != nil {
				t.Fatalf("bind the approved slot of %s: %v", key, err)
			}
		}
	})
	return slot
}

func accepted(t *testing.T, pool *pgxpool.Pool, id string, fact intake.Fact, handlers ...intake.Handler) {
	t.Helper()
	result, err := applyRankedFact(t, context.Background(), pool, "dispatch", id, fact, handlers...)
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	if result.Refusal != nil {
		t.Fatalf("apply %s: refused %+v", id, result.Refusal)
	}
}

func standsIn(t *testing.T, pool *pgxpool.Pool, key string, want phase.Phase, why string) {
	t.Helper()
	if got := issue(t, pool, key); got.Phase != want {
		t.Fatalf("%s stands in %s, want %s: %s", key, got.Phase, want, why)
	}
}

func claimableFor(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, why string) midPhaseStart {
	t.Helper()
	start := theOneStart(t, pool, key)
	if start.role != role || start.task == "" || !start.claimable {
		t.Fatalf("the start of %s = %+v, want the %s's, carrying its task and claimable now: %s", key, start, role, why)
	}
	return start
}

func onItsSlot(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, why string) {
	t.Helper()
	if start := claimableFor(t, pool, key, role, why); !start.needsSlot {
		t.Fatalf("the start of %s = %+v, want it marked for the issue's slot: %s", key, start, why)
	}
}

func heldWithNoSlot(t *testing.T, pool *pgxpool.Pool, competitor string) {
	t.Helper()
	if holdsSlot(t, pool, competitor) {
		t.Fatalf("slots = %#v, want %s holding none: the cap is full", slots(t, pool), competitor)
	}
	if claimableStart(t, pool, competitor) {
		t.Fatalf("the starts of %s = %+v, want none claimable: it holds no slot and the cap has none to give",
			competitor, startsOf(t, pool, competitor))
	}
}

func competing(t *testing.T, pool *pgxpool.Pool, competitor string) {
	t.Helper()
	slotlessRoot(t, pool, competitor, phase.Implementing, "in_progress", "C")
	oweMemberStart(t, pool, competitor, competitor, phase.Implementing)
}

func completeKeptRetro(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string) {
	t.Helper()
	accepted(t, pool, "retro-complete-"+key, intake.HandoffComplete{Issue: key, Role: claim.RoleImplementer,
		Generation: 1, Claim: roleToken(t, key, claim.RoleImplementer), Commit: "head-42"}, admission.engine, admission)
}

func sendBackKeptWork(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string, from phase.Phase) {
	t.Helper()
	role := recordtest.LineRole(from)
	entry := roleEntry(t, pool, key, role)
	accepted(t, pool, "sent-back-"+key, intake.BackwardMove{Issue: key, Requester: role,
		To: phase.Implementing, Reason: "the change needs another implementation pass", PhaseEntry: entry}, admission.engine)
	standsIn(t, pool, key, phase.Implementing, "the worker sent the task back to implementing")
}
