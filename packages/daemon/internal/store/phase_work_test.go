package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A stale delivery cannot install a certificate at either its old revision or the new one.
// Its failed retirement leaves the delivery available for recovery.
func TestAStaleDeliveryCannotCertifyANewerWorkRevision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-tester")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.WorkRevision = 1
	c.WorkAdvance = supervise.WorkAdvance{Base: 0, IDs: []string{"assignment"}}
	d := supervise.Delivery{ID: "phase-task", Task: "test", Phase: phase.Testing, Generation: 1,
		PhaseAssignment: true, PhaseAssignmentEntry: 4, PhaseAssignmentRevision: 1}
	if err := st.PutClaimAndDelivery(ctx, c, d); err != nil {
		t.Fatal(err)
	}
	// Repeating the same transaction must not advance its revision a second time.
	if err := st.PutClaimAndDelivery(ctx, c, d); err != nil {
		t.Fatalf("repeat the assignment: %v", err)
	}
	got, found, err := st.ReadClaim(ctx, c.Token)
	if err != nil || !found || got.WorkRevision != 1 || got.Pending == nil || got.Pending.PhaseAssignmentRevision != 1 {
		t.Fatalf("the repeated assignment left %+v, found %v, error %v", got, found, err)
	}
	for _, ids := range [][]string{{""}, {"duplicate", "duplicate"}} {
		invalid := c
		invalid.WorkRevision = 1 + supervise.WorkRevision(len(ids))
		invalid.WorkAdvance = supervise.WorkAdvance{Base: 1, IDs: ids}
		var refused *supervise.RowRefusedError
		if err := st.PutClaim(ctx, invalid); !errors.As(err, &refused) || refused.Rule != supervise.RuleWorkRevision {
			t.Fatalf("accept invalid work operations %q: %v", ids, err)
		}
		after, ok, err := st.ReadClaim(ctx, c.Token)
		if err != nil || !ok || after.WorkRevision != 1 || after.Pending == nil {
			t.Fatalf("invalid operations changed the row to %+v, found %v, error %v", after, ok, err)
		}
	}
	if _, err := st.Pool().Exec(ctx, `update pending_task_deliveries set plan_task='changed' where claim_token=$1`, string(c.Token)); err != nil {
		t.Fatal(err)
	}
	staleTask := c
	staleTask.WorkAdvance = supervise.WorkAdvance{}
	staleTask.CompletionWrite = supervise.PhaseCompletion{Session: c.Session, Generation: 1, Phase: phase.Testing, Entry: 4, Revision: 1}
	if err := st.RetireDelivery(ctx, staleTask, d.ID); err == nil {
		t.Fatal("a completion for an older task was accepted on the same delivery id")
	}
	if held, found, err := st.ReadClaim(ctx, c.Token); err != nil || !found || held.Pending == nil {
		t.Fatalf("the refused task completion left %+v, found %v, error %v; want the delivery kept", held, found, err)
	}
	if _, err := st.Pool().Exec(ctx, `update pending_task_deliveries set plan_task='' where claim_token=$1`, string(c.Token)); err != nil {
		t.Fatal(err)
	}
	c.WorkRevision = 2
	c.WorkAdvance = supervise.WorkAdvance{Base: 1, IDs: []string{"background-loss"}}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.WorkAdvance = supervise.WorkAdvance{}
	for _, revision := range []supervise.WorkRevision{1, 2} {
		c.CompletionWrite = supervise.PhaseCompletion{Session: c.Session, Generation: 1, Phase: phase.Testing, Entry: 4, Revision: revision}
		err := st.RetireDelivery(ctx, c, d.ID)
		var refused *supervise.RowRefusedError
		if !errors.As(err, &refused) || refused.Rule != supervise.RuleWorkRevision {
			t.Fatalf("retire the old delivery with revision %d: %v, want a work-revision refusal", revision, err)
		}
		got, found, err = st.ReadClaim(ctx, c.Token)
		if err != nil || !found || got.WorkRevision != 2 || got.Pending == nil || got.CompletedPhase.Session != "" {
			t.Fatalf("the refused retirement left %+v, found %v, error %v", got, found, err)
		}
	}
}

// A claim write unrelated to work does not erase the certificate installed by retirement.
func TestAnOrdinaryClaimWriteCannotEraseAPhaseCompletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-tester")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	stale := c
	c.WorkRevision = 1
	c.WorkAdvance = supervise.WorkAdvance{Base: 0, IDs: []string{"assignment"}}
	d := supervise.Delivery{ID: "phase-task", Task: "test", Phase: phase.Testing, Generation: 1,
		PhaseAssignment: true, PhaseAssignmentEntry: 4, PhaseAssignmentRevision: 1}
	if err := st.PutClaimAndDelivery(ctx, c, d); err != nil {
		t.Fatal(err)
	}
	c.WorkAdvance = supervise.WorkAdvance{}
	want := supervise.PhaseCompletion{Session: c.Session, Generation: 1, Phase: phase.Testing, Entry: 4, Revision: 1}
	wrong := c
	wrong.CompletionWrite = want
	wrong.CompletionWrite.Session = "another-session"
	if err := st.RetireDelivery(ctx, wrong, d.ID); err == nil {
		t.Fatal("a completion for another registered session was accepted")
	}
	if held, found, err := st.ReadClaim(ctx, c.Token); err != nil || !found || held.Pending == nil {
		t.Fatalf("the refused completion left %+v, found %v, error %v; want the delivery kept", held, found, err)
	}
	c.CompletionWrite = want
	if err := st.RetireDelivery(ctx, c, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.PutClaim(ctx, stale); err != nil {
		t.Fatal(err)
	}
	got, found, err := st.ReadClaim(ctx, c.Token)
	if err != nil || !found || got.WorkRevision != 1 || got.CompletedPhase != want {
		t.Fatalf("the ordinary write left %+v, found %v, error %v; want revision 1 and completion %+v", got, found, err, want)
	}
	revision, completion, err := ReadPhaseCompletion(ctx, st.Pool(), c.Token)
	if err != nil || revision != 1 || completion != want {
		t.Fatalf("the resume lookup returned revision %d and %+v, error %v; want revision 1 and %+v", revision, completion, err, want)
	}
	if _, _, err := ReadPhaseCompletion(ctx, st.Pool(), "absent"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the absent resume lookup returned %v, want no rows", err)
	}
}

// A release that writes a new delivery without the added columns leaves the old id behind.
// That leftover cannot mark the new delivery as a phase assignment or give it the old revision.
func TestALegacyDeliveryReplacementDoesNotInheritAWorkRevision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-tester")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.WorkRevision = 1
	c.WorkAdvance = supervise.WorkAdvance{Base: 0, IDs: []string{"assignment"}}
	d := supervise.Delivery{ID: "phase-task", Task: "test", Phase: phase.Testing, Generation: 1,
		PhaseAssignment: true, PhaseAssignmentEntry: 4, PhaseAssignmentRevision: 1}
	if err := st.PutClaimAndDelivery(ctx, c, d); err != nil {
		t.Fatal(err)
	}
	tag, err := st.Pool().Exec(ctx, `update pending_task_deliveries set delivery_id='legacy-task', task='legacy'
		where claim_token=$1`, string(c.Token))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("replace the delivery as the older release: rows %d, error %v", tag.RowsAffected(), err)
	}
	got, found, err := st.ReadClaim(ctx, c.Token)
	if err != nil || !found || got.Pending == nil || got.Pending.ID != "legacy-task" ||
		got.Pending.PhaseAssignment || got.Pending.PhaseAssignmentRevision != 0 {
		t.Fatalf("the legacy replacement is %+v, found %v, error %v; want no inherited work revision", got.Pending, found, err)
	}
}

// A retry may carry one already committed operation and one later invalidation. It applies only
// the suffix, and a late retry of the earlier operation cannot move the revision back.
func TestAWorkRevisionRetryAppliesOnlyItsUncommittedSuffix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-tester")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	first := c
	first.WorkRevision = 1
	first.WorkAdvance = supervise.WorkAdvance{Base: 0, IDs: []string{"first"}}
	if err := st.PutClaim(ctx, first); err != nil {
		t.Fatal(err)
	}
	both := c
	both.WorkRevision = 2
	both.WorkAdvance = supervise.WorkAdvance{Base: 0, IDs: []string{"first", "second"}}
	if err := st.PutClaim(ctx, both); err != nil {
		t.Fatalf("commit the unrecorded suffix: %v", err)
	}
	// A completion written after the batch must survive a retry of that same batch.
	want := supervise.PhaseCompletion{Session: c.Session, Generation: 1, Phase: phase.Testing, Entry: 4, Revision: 2}
	tag, err := st.Pool().Exec(ctx, `update claims set completed_phase_session=$2, completed_phase_generation=1,
		completed_phase_name='testing', completed_phase_entry=4, completed_phase_revision=2 where token=$1`,
		string(c.Token), c.Session)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed the completion after the batch: rows %d, error %v", tag.RowsAffected(), err)
	}
	if err := st.PutClaim(ctx, both); err != nil {
		t.Fatalf("repeat the committed batch: %v", err)
	}
	if err := st.PutClaim(ctx, first); err == nil {
		t.Fatal("a late retry of the older operation was accepted over the newer one")
	}
	got, found, err := st.ReadClaim(ctx, c.Token)
	if err != nil || !found || got.WorkRevision != 2 || got.WorkRevisionOp != "second" || got.CompletedPhase != want {
		t.Fatalf("the retries left %+v, found %v, error %v; want revision 2 at second with %+v", got, found, err, want)
	}
}
