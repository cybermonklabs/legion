package store

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAClaimReadsCompletionAndProcessLifetimeTogether(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		populated bool
	}{{"both records", true}, {"neither record", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			c := tmuxClaim("legion-LEGION-209-tester")
			var want supervise.PhaseCompletion
			var wantOperation string
			if tc.populated {
				c.ProcessEnded = supervise.EndedProcess{At: at(2), Generation: c.Generation,
					Incarnation: c.Locator.Incarnation, TurnStart: at(1), TurnClosedAt: at(2), TurnEndBefore: at(0)}
				c.StartOwedSince, c.StartOwedGeneration = at(3), c.Generation
				c.WorkRevision = 1
				wantOperation = "assignment"
				c.WorkAdvance = supervise.WorkAdvance{IDs: []string{"assignment"}}
				d := supervise.Delivery{ID: "phase-task", Task: "test", Phase: phase.Testing, Generation: c.Generation,
					PhaseAssignment: true, PhaseAssignmentEntry: 4, PhaseAssignmentRevision: 1}
				if err := st.PutClaimAndDelivery(ctx, c, d); err != nil {
					t.Fatal(err)
				}
				c.WorkAdvance = supervise.WorkAdvance{}
				want = supervise.PhaseCompletion{Session: c.Session, Generation: c.Generation, Phase: phase.Testing, Entry: 4, Revision: 1}
				c.CompletionWrite = want
				if err := st.RetireDelivery(ctx, c, d.ID); err != nil {
					t.Fatal(err)
				}
			} else if err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			got, found, err := st.ReadClaim(ctx, c.Token)
			if err != nil || !found || got.CompletedPhase != want || got.WorkRevision != c.WorkRevision || got.WorkRevisionOp != wantOperation ||
				got.ProcessEnded.Generation != c.ProcessEnded.Generation || got.ProcessEnded.Incarnation != c.ProcessEnded.Incarnation ||
				!got.ProcessEnded.At.Equal(c.ProcessEnded.At) || !got.ProcessEnded.TurnStart.Equal(c.ProcessEnded.TurnStart) ||
				!got.ProcessEnded.TurnClosedAt.Equal(c.ProcessEnded.TurnClosedAt) || !got.ProcessEnded.TurnEndBefore.Equal(c.ProcessEnded.TurnEndBefore) ||
				!got.StartOwedSince.Equal(c.StartOwedSince) || got.StartOwedGeneration != c.StartOwedGeneration {
				t.Fatalf("read claim = %+v, found %v, error %v; want completion %+v, process %+v and owed start %s/%d",
					got, found, err, want, c.ProcessEnded, c.StartOwedSince, c.StartOwedGeneration)
			}
		})
	}
}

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
	c.WorkRevision = 2
	c.WorkAdvance = supervise.WorkAdvance{Base: 1, IDs: []string{"background-loss"}}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.WorkAdvance = supervise.WorkAdvance{}
	for _, revision := range []supervise.WorkRevision{1, 2} {
		c.CompletionWrite = supervise.PhaseCompletion{Session: c.Session, Generation: 1, Phase: phase.Testing, Entry: 4, Revision: revision}
		if err := st.RetireDelivery(ctx, c, d.ID); err != nil {
			t.Fatalf("retire the old delivery with revision %d: %v", revision, err)
		}
		got, found, err = st.ReadClaim(ctx, c.Token)
		if err != nil || !found || got.WorkRevision != 2 || got.Pending != nil || got.CompletedPhase.Session != "" {
			t.Fatalf("the stale retirement left %+v, found %v, error %v", got, found, err)
		}
		if revision == 1 {
			if err := st.PutClaimAndDelivery(ctx, c, d); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestAStaleCompletionDoesNotRefuseRetirement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		freshSession  bool
		otherSession  bool
		differentTask bool
	}{
		{name: "fresh session", freshSession: true},
		{name: "another certificate session", otherSession: true},
		{name: "different task", differentTask: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := migratedStore(t)
			c := tmuxClaim("legion-LEGION-209-tester")
			if err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			c.WorkRevision = 1
			c.WorkAdvance = supervise.WorkAdvance{IDs: []string{"assignment"}}
			d := supervise.Delivery{ID: "phase-task", Task: "test", Phase: phase.Testing, Generation: 1,
				PhaseAssignment: true, PhaseAssignmentEntry: 4, PhaseAssignmentRevision: 1}
			if err := st.PutClaimAndDelivery(ctx, c, d); err != nil {
				t.Fatal(err)
			}
			c.WorkAdvance = supervise.WorkAdvance{}
			c.CompletionWrite = supervise.PhaseCompletion{Session: c.Session, Generation: 1, Phase: phase.Testing, Entry: 4, Revision: 1}
			if tc.freshSession {
				c.Session = "fresh-session"
			}
			if tc.otherSession {
				c.CompletionWrite.Session = "another-session"
			}
			if tc.differentTask {
				c.CompletionWrite.PlanTask = "another-task"
			}
			if err := st.RetireDelivery(ctx, c, d.ID); err != nil {
				t.Fatalf("retire the delivery without its stale certificate: %v", err)
			}
			got, found, err := st.ReadClaim(ctx, c.Token)
			if err != nil || !found || got.Pending != nil || got.Session != c.Session || got.CompletedPhase.Session != "" {
				t.Fatalf("the retirement left %+v, found %v, error %v; want session %q, no delivery and no completion", got, found, err, c.Session)
			}
		})
	}
}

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

func TestRetirementRestoreKeepsTheCompletionIfWritingTheTaskFails(t *testing.T) {
	t.Parallel()
	st, c, d, completed := retiredPhaseFixture(t)
	ctx := t.Context()
	invalid := d
	invalid.Generation = math.MaxUint64
	var refused *supervise.RowRefusedError
	if err := st.PutClaimAndDelivery(ctx, c, invalid); !errors.As(err, &refused) || refused.Rule != supervise.RuleBigintFit {
		t.Fatalf("restore with an out-of-range delivery generation: %v", err)
	}
	read, found, err := st.ReadClaim(ctx, c.Token)
	if err != nil || !found || read.Pending != nil || read.CompletedPhase != completed {
		t.Fatalf("after the refused write the claim holds task %+v and completion %+v, found %t, error %v; want the retirement",
			read.Pending, read.CompletedPhase, found, err)
	}
	if err := st.PutClaimAndDelivery(ctx, c, d); err != nil {
		t.Fatal(err)
	}
	read, found, err = st.ReadClaim(ctx, c.Token)
	if err != nil || !found || read.Pending == nil || read.Pending.ID != d.ID ||
		!read.Pending.ConfirmedAt.IsZero() || read.CompletedPhase != (supervise.PhaseCompletion{}) {
		t.Fatalf("after a valid restore the claim holds task %+v and completion %+v, found %t, error %v; want the unconfirmed task only",
			read.Pending, read.CompletedPhase, found, err)
	}
}

func retiredPhaseFixture(t *testing.T) (*Store, supervise.Claim, supervise.Delivery, supervise.PhaseCompletion) {
	t.Helper()
	ctx := t.Context()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-tester")
	d := supervise.Delivery{ID: "outbox:12", Task: "test", Phase: phase.Testing, Generation: 1,
		PhaseAssignment: true, PhaseAssignmentEntry: 4, PhaseAssignmentRevision: 1}
	c.WorkRevision, c.WorkRevisionOp = 1, "assignment:1:outbox:12"
	c.WorkAdvance = supervise.WorkAdvance{IDs: []string{c.WorkRevisionOp}}
	if err := st.PutClaimAndDelivery(ctx, c, d); err != nil {
		t.Fatal(err)
	}
	c.WorkAdvance = supervise.WorkAdvance{}
	completed := supervise.PhaseCompletion{Session: c.Session, Generation: 1, Phase: phase.Testing, Entry: 4, Revision: 1}
	c.CompletionWrite = completed
	if err := st.RetireDelivery(ctx, c, d.ID); err != nil {
		t.Fatal(err)
	}
	c.CompletionWrite = supervise.PhaseCompletion{}
	c.RetirementRestore = &supervise.RetirementRestore{After: completed}
	return st, c, d, completed
}

func TestRetirementRestoreAndNewWorkTakeTheSameClaimLock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		restoreFirst bool
	}{
		{"restore commits before new work", true},
		{"new work commits before restore", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, c, d, _ := retiredPhaseFixture(t)
			newClaim, newTask := c, d
			newClaim.RetirementRestore = nil
			newTask.ID, newTask.Task, newTask.PhaseAssignmentEntry, newTask.PhaseAssignmentRevision = "outbox:13", "test the new work", 5, 2
			newClaim.WorkRevision, newClaim.WorkRevisionOp = 2, "assignment:1:outbox:13"
			newClaim.WorkAdvance = supervise.WorkAdvance{Base: c.WorkRevision, IDs: []string{newClaim.WorkRevisionOp}}
			restore := func(tx pgx.Tx) error { return st.PutClaimAndDeliveryTx(ctx, tx, c, d) }
			advance := func(tx pgx.Tx) error { return st.PutClaimAndDeliveryTx(ctx, tx, newClaim, newTask) }
			first, second := advance, restore
			if tc.restoreFirst {
				first, second = restore, advance
			}
			held, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer held.Rollback(context.Background())
			waiting, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer waiting.Rollback(context.Background())
			holder, waiter := held.Conn().PgConn().PID(), waiting.Conn().PgConn().PID()
			if err := first(held); err != nil {
				t.Fatalf("first write: %v", err)
			}
			result := make(chan error, 1)
			go func() { result <- second(waiting) }()
			testwait.Eventually(t, "the second write to wait on the first write's PostgreSQL claim lock", func() bool {
				var blocked bool
				err := st.Pool().QueryRow(ctx, `select $2::int = any(pg_blocking_pids($1::int))`, waiter, holder).Scan(&blocked)
				return err == nil && blocked
			})
			if err := held.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			err = testwait.Receive(t, "the second claim decision", result)
			if tc.restoreFirst {
				if err != nil {
					t.Fatalf("the later assignment after a committed restore: %v", err)
				}
				got, found, err := st.ReadClaim(ctx, c.Token)
				if err != nil || !found || got.Pending == nil || got.Pending.ID != d.ID ||
					!got.Pending.ConfirmedAt.IsZero() || got.WorkRevision != c.WorkRevision ||
					got.CompletedPhase != (supervise.PhaseCompletion{}) {
					t.Fatalf("before the later assignment commits: pending %+v, revision %d, completion %+v, found %t, error %v; want the restored task only",
						got.Pending, got.WorkRevision, got.CompletedPhase, found, err)
				}
				if err := waiting.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, supervise.ErrRetirementMoved) {
				t.Fatalf("the restore after the newer assignment: %v, want it refused", err)
			}
			got, found, err := st.ReadClaim(ctx, c.Token)
			if err != nil || !found || got.Pending == nil || got.Pending.ID != newTask.ID ||
				got.WorkRevision != newClaim.WorkRevision || got.CompletedPhase != (supervise.PhaseCompletion{}) {
				t.Fatalf("claim after both decisions: pending %+v, revision %d, completion %+v, found %t, error %v; want only the newer work",
					got.Pending, got.WorkRevision, got.CompletedPhase, found, err)
			}
		})
	}
}
