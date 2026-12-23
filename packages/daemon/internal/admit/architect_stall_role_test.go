package admit

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The first stall arm reads the architect's own task of the entry its row names, and a task of
// another role on the architect's claim, the implementer's of the owner's retro, is none of it
// however alike its entry reads: the arm answers nothing of it and reads nothing more.
func TestTheFirstStallArmReadsNoTaskOfAnotherRole(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	queued := now.Add(-2 * workflow.StrandedReleaseWake)
	root := record.Issue{Key: "LEGION-803", Tree: "LEGION-803", Phase: phase.Retro, Generation: 7}
	run := record.RoleRun{Claim: &record.RoleClaim{Role: claim.RoleArchitect, State: supervise.StateIdle, LastReady: queued,
		GivenEntry: 1, Pending: &supervise.Delivery{ID: "outbox:5", Task: "the retro", Generation: 7, Entry: 1, Phase: phase.Retro,
			Role: claim.RoleImplementer, QueuedAt: queued}}}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("the arm read on past the implementer's task of entry 1 as the architect's (%v), want it to answer nothing of it", r)
		}
	}()
	said, err := (&Admission{}).architectTookNothing(context.Background(), nil, root, record.PhaseEntry{Entry: 1}, run, stallFloor{}, now)
	if err != nil || said != "" {
		t.Fatalf("the arm answers %q, %v over the implementer's task of entry 1, want nothing: it is no task of the architect's entry", said, err)
	}
}

// architectStallRunReads counts the open-step reads while keeping every store read real.
type architectStallRunReads struct {
	record.Store
	open int
}

func (s *architectStallRunReads) OpenRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]record.Run, error) {
	s.open++
	return s.Store.OpenRuns(ctx, tx, issues)
}

// If this test fails because it is brittle, delete it.
// One root's stall arms read its architect, not the open steps that only the project-wide
// selection uses. The project-wide reading still reads those steps and names the same arm.
func TestOneRootsArchitectStallReadingReadsNoOpenStepRuns(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, nil)
	root := architectWakeRoot("LEGION-804")
	root.claimed = false
	root.raisedAt = fixedNow.Add(-pastTheHandshake)
	seedArchitectWakeRoot(t, pool, root)
	reads := &architectStallRunReads{Store: admission.store}
	admission.store = reads
	var arms []record.ArchitectStallArm
	if err := pgx.BeginTxFunc(t.Context(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		arms, err = admission.ArchitectStallArmsOf(t.Context(), tx, root.key)
		return err
	}); err != nil {
		t.Fatalf("read one root's architect stall arms: %v", err)
	}
	if want := []record.ArchitectStallArm{record.ArchitectClaimUnreachable}; !slices.Equal(arms, want) {
		t.Fatalf("the root's architect stall arms = %v, want %v", arms, want)
	}
	if reads.open != 0 {
		t.Fatalf("one root's architect stall reading read open step runs %d times, want none", reads.open)
	}
	if all := architectStallArmsOf(t, pool, admission, root.key); !slices.Equal(all, arms) {
		t.Fatalf("the project-wide stall reading names the root's arms %v, want %v", all, arms)
	}
	if reads.open != 1 {
		t.Fatalf("the project-wide stall reading read open step runs %d times, want one", reads.open)
	}
}
