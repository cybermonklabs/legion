package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// labelRoot is a root handed to Legion that runs in implementing on its slot, its tree open.
const labelRoot = "LEGION-77"

func runningLabelledRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	putIssue(t, pool, record.Issue{
		Key: labelRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "run", Tree: labelRoot,
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 5,
	})
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutSlot(context.Background(), tx, record.Slot{Issue: labelRoot, Index: 0, AdmittedAt: fixedNow}); err != nil {
			t.Fatalf("seed slot: %v", err)
		}
		seedLifecycleTx(t, tx, labelRoot)
	})
}

// labelEvent is a person's Dispatch event of labelRoot at seq showing status, with the legion
// label where labelled.
func labelEvent(seq int64, status string, labelled bool) intake.DispatchIssue {
	var labels []string
	if labelled {
		labels = []string{dispatch.LegionLabel}
	}
	return intake.DispatchIssue{Key: labelRoot, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status, Title: "run",
		Rank: "A", HandedOver: labelled, Labels: labels, PersonActor: "alice"}
}

// saves is the number of backlog saves queued for labelRoot (record.IssueWorkspaceCheck.Save).
func saves(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2 and (payload->>'save')::boolean`,
		labelRoot, string(record.OutboxKindIssueBundle)).Scan(&n); err != nil {
		t.Fatalf("count the saves of %s: %v", labelRoot, err)
	}
	return n
}

// A boot listing that shows the legion label off a running root, at the status the record holds,
// pauses the root as the label's own event does: the label moved while the daemon was down.
func TestABootListingThatShowsTheLabelOffARunningRootPausesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	runningLabelledRoot(t, pool)

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: labelRoot, ResolvedRepo: "acme/widgets", Title: "run", Status: "in_progress", Rank: "A", HandedOver: false, LastSeq: 7},
	}, 10, 10, true)

	got := issue(t, pool, labelRoot)
	if got.Backlog == nil || got.HandedOver || got.Status != "in_progress" || got.Phase != phase.Implementing || got.LastDispatchSeq != 7 {
		t.Fatalf("%s after the listing = %#v, want it paused at in_progress and implementing, its label off, at the listing's sequence", labelRoot, got)
	}
	if n := saves(t, pool); n != 1 {
		t.Fatalf("the listing queued %d saves of %s, want one", n, labelRoot)
	}
}

// A boot listing at todo of a root the record shows in_progress is no echo of the daemon's own
// write where it moves the root's legion label: taken off, the root is paused at the todo with its
// label off, so its save cannot bring it back; put back on a root the label's removal paused and
// saved, the root carries its label again and its pause returns.
func TestABootListingAtTodoRecordsTheLabelItMoves(t *testing.T) {
	t.Parallel()
	listed := func(seq int64, labelled bool) []dispatch.IssueSummary {
		return []dispatch.IssueSummary{{Key: labelRoot, ResolvedRepo: "acme/widgets", Title: "run", Status: "todo", Rank: "A", HandedOver: labelled, LastSeq: seq}}
	}
	t.Run("the label taken off", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		runningLabelledRoot(t, pool)
		reconcileWithPosition(t, pool, admission, listed(7, false), 10, 10, true)
		if got := issue(t, pool, labelRoot); got.Backlog == nil || got.HandedOver || got.Status != "todo" || got.LastDispatchSeq != 7 {
			t.Fatalf("%s after the listing = %#v, want it paused at todo, its label off, at the listing's sequence", labelRoot, got)
		}
	})
	t.Run("the label put back", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		runningLabelledRoot(t, pool)
		apply(t, pool, admission, "label-off", labelEvent(6, "in_progress", false), admission.engine)
		if _, err := pool.Exec(context.Background(), `update issues set backlog_saved_at = now() where key = $1`, labelRoot); err != nil {
			t.Fatal(err)
		}
		reconcileWithPosition(t, pool, admission, listed(8, true), 10, 10, true)
		if got := issue(t, pool, labelRoot); !got.HandedOver || got.LastDispatchSeq != 8 || (got.Backlog != nil && !got.ReturnsFromBacklog()) {
			t.Fatalf("%s after the listing = %#v, want its label back at the listing's sequence and its pause returning or resumed", labelRoot, got)
		}
	})
}

// Before its save succeeds, a pause the label's removal made stands through a todo while the label
// is still off, since only the label hands the root back; the label put back then ends it, as a
// todo ends a backlog's pause before its save: nothing of the root stopped.
func TestOnlyTheLabelEndsThePauseItsRemovalMade(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	runningLabelledRoot(t, pool)

	apply(t, pool, admission, "label-off", labelEvent(6, "in_progress", false), admission.engine)
	if got := issue(t, pool, labelRoot); got.Backlog == nil || got.HandedOver {
		t.Fatalf("%s after its label came off = %#v, want it paused with the label off", labelRoot, got)
	}
	apply(t, pool, admission, "todo-label-off", labelEvent(7, "todo", false), admission.engine)
	if got := issue(t, pool, labelRoot); got.Backlog == nil || got.Status != "todo" {
		t.Fatalf("%s after a todo with the label off = %#v, want its pause standing at todo", labelRoot, got)
	}
	apply(t, pool, admission, "label-back", labelEvent(8, "todo", true), admission.engine)
	if got := issue(t, pool, labelRoot); got.Backlog != nil || !got.HandedOver {
		t.Fatalf("%s after its label came back = %#v, want its pause ended and the label on", labelRoot, got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: labelRoot, Index: 0, AdmittedAt: fixedNow}})
}

// A root whose run started and then gave its slot back while it waits on another issue
// (record.Issue.ReleasedForWaitAt), its architect still at work, is paused when its label comes
// off, as one that holds its slot is: its run started though it holds no row and stood in no
// phase of its run (reviewer finding 1 of INFRA-3570's label lane).
func TestTheLabelTakenOffARootReleasedForAWaitPausesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	released := fixedNow.Add(-time.Minute)
	putIssue(t, pool, record.Issue{
		Key: labelRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "run", Tree: labelRoot,
		Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 5, ReleasedForWaitAt: &released,
	})
	inTx(t, pool, func(tx pgx.Tx) { seedLifecycleTx(t, tx, labelRoot) })

	apply(t, pool, admission, "label-off", labelEvent(6, "in_progress", false), admission.engine)
	if got := issue(t, pool, labelRoot); got.Backlog == nil || got.HandedOver {
		t.Fatalf("%s after its label came off = %#v, want it paused with the label off", labelRoot, got)
	}
	if n := saves(t, pool); n != 1 {
		t.Fatalf("the label's removal queued %d saves of %s, want one", n, labelRoot)
	}
}
