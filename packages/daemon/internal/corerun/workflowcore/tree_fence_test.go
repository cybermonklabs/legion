package workflowcore_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const otherTreeIssue = "LEGION-209"

func seedOtherTree(t *testing.T, r *rig) {
	t.Helper()
	recordtest.Seed(t, r.pool, record.Issue{Key: otherTreeIssue, Tree: otherTreeIssue, Project: "LEGION", Title: "second",
		Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Phase: phase.Planning, Status: "in_progress", Rank: "U", Generation: 1}, phase.Planning)
}

func TestComposedApplyReplaysItsResultUnderItsTreeFence(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	// Fresh workflow events also read the roots of other trees that rest on this issue.
	// A repeat reads the kept result without reloading the workflow state.
	r.apply(report.Key, workflow.NewReport(0, report))
	attempts := 0
	err := store.TransactScoped(t.Context(), r.facts, "apply a workflow report", treelock.ForTrees(issueKey), func(ctx context.Context, tx pgx.Tx) error {
		attempts++
		result, err := r.runner().ApplyIn(ctx, tx, issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report)))
		if err == nil && !result.Repeat {
			t.Error("the composed runner applied its spent event again")
		}
		return err
	})
	if err != nil || attempts != 1 {
		t.Fatalf("composed apply under its own tree: %d attempts, %v; want one attempt and no refusal", attempts, err)
	}
	if n := r.count(`select count(*) from core_live_obligations where issue = $1`, issueKey); n != 1 {
		t.Fatalf("the committed apply wrote %d live obligations for %s, want one", n, issueKey)
	}
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and issue = $1`, issueKey); n != 3 {
		t.Fatalf("the committed apply queued %d points on %s, want three", n, issueKey)
	}
}

func TestCoreEffectOfAnotherTreeIsRefusedBeforeRetry(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	seedOtherTree(t, r)

	stop := errors.New("do not retry this test's write")
	var writeErr error
	err := store.TransactScoped(t.Context(), r.facts, "write another tree's core effect", treelock.ForTrees(issueKey), func(ctx context.Context, tx pgx.Tx) error {
		_, writeErr = tx.Exec(ctx, `insert into core_effects (core, subject, id, kind, effect) values ($1, $2, 1, 'start', '{}')`, workflowcore.Name, otherTreeIssue)
		return stop
	})
	var pgErr *pgconn.PgError
	if !errors.Is(err, stop) || !errors.As(writeErr, &pgErr) || pgErr.Code != "LGT01" {
		t.Fatalf("another tree's core_effects write: %v; transaction: %v; want LGT01", writeErr, err)
	}
}

// A first apply of a project under its own tree's key creates the project's outage row and its
// issue's table and reads no other issue's events, since a point is keyed by its obligation, not by
// an id above every id the project spent: the other tree's spent point key of the release before
// (point:LEGION:40) is no key of this release's points. Its lock of the composition passes under
// the tree's key; the attempt's one refusal is its load's, whose fresh workflow event reads the
// roots of other trees, and the exclusive attempt after it commits.
func TestComposedProjectBootstrapReadsNoOtherIssue(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	seedOtherTree(t, r)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into core_events (core, subject, key, at, source_at, effects)
			values ($1, $2, 'point:LEGION:40', 0, 0, '[]')`, workflowcore.Name, otherTreeIssue)
		return err
	})
	var attempts []error
	err := store.TransactScoped(t.Context(), r.facts, "apply the project's first workflow report", treelock.ForTrees(issueKey), func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.runner().ApplyIn(ctx, tx, issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report)))
		attempts = append(attempts, err)
		return err
	})
	if err != nil || len(attempts) != 2 || !errors.Is(attempts[0], treelock.ErrNeedsExclusive) ||
		!strings.Contains(attempts[0].Error(), "load the state") || attempts[1] != nil {
		t.Fatalf("the project's first apply returned %v from attempts %v; want the load's project-read refusal, then an exclusive commit", err, attempts)
	}
	if outage, tables := r.count(`select count(*) from core_obligation_tables where core = $1 and project = 'LEGION'`, workflowcore.Name),
		r.count(`select count(*) from core_issue_tables where core = $1 and project = 'LEGION' and issue = $2`, workflowcore.Name, issueKey); outage != 1 || tables != 1 {
		t.Fatalf("the first apply left %d outage rows and %d tables of %s; want one each", outage, tables, issueKey)
	}
	if n := r.count(`select count(*) from outbox where issue = $1 and kind = 'core_point'`, issueKey); n != 3 {
		t.Fatalf("the new obligation queued %d points, want three", n)
	}
}

func TestAPointCannotApplyOnAnotherIssueOfItsProject(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	seedOtherTree(t, r)
	id, _ := opened(r, report)
	work := r.holding(id).point(t, composed.PointWork)
	r.clock.Advance(time.UnixMilli(int64(work.Due)).Sub(r.clock.Now()))
	point := corerun.Point{Project: "LEGION", Issue: otherTreeIssue, ID: work.ID, Due: work.Due,
		Kind: id.Kind, Subject: id.Subject, Episode: id.Episode, Point: work.Point}
	applied, err := r.runner().DeliverPoint(t.Context(), point)
	if applied || err == nil || !strings.Contains(err.Error(), "is an obligation of "+issueKey+", queued on "+otherTreeIssue) {
		t.Fatalf("deliver point on the other issue: applied %t, %v; want point ownership refusal", applied, err)
	}
	point.Issue = issueKey
	if applied, err := r.runner().DeliverPoint(t.Context(), point); err != nil || !applied {
		t.Fatalf("deliver the same point on its owning issue: applied %t, %v; want true, nil", applied, err)
	}
}
