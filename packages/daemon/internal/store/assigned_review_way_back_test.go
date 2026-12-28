package store

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestAssignedReviewWayBackKeepsOrdinaryStartsAndCompletedReports(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	const version = 20261228025525
	const head = "0123456789abcdef0123456789abcdef01234567"
	const scoped, ordinary = "LEGION-208", "LEGION-209"
	at := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	execAll(t, st,
		`insert into issues (key, tree, project, repo, phase, generation, status, title, tree_generation, rank, last_dispatch_seq) values
		 ('LEGION-208', 'LEGION-208', 'LEGION', 'acme/widgets', 'verifying', 1, 'testing', 'Assigned review', 1, 'U', 1),
		 ('LEGION-209', 'LEGION-209', 'LEGION', 'acme/widgets', 'reviewing', 1, 'review', 'Ordinary review', 1, 'V', 1)`,
		`insert into review_assignments (issue, generation, tree_generation, own_pull_request, repo, number, head, assigned_by, assigned_at, delivered_review) values
		 ('LEGION-208', 1, 1, 42, 'acme/widgets', 42, '`+head+`', 'architect', now(), '{"Entry":9}'),
		 ('LEGION-209', 1, 1, 43, 'acme/widgets', 43, '`+head+`', 'architect', now(), null)`,
		`insert into assigned_review_reports (entry, issue, generation, tree_generation, repo, number, head, scope, session, review_id, handoff, verdict) values
		 (8, 'LEGION-208', 1, 1, 'acme/widgets', 42, '`+head+`', '{"Entry":8}', 'reviewer-session', 17, 'saved-report', 'pass')`)
	for _, issue := range []string{scoped, ordinary} {
		row, err := record.NewOutboxRow(issue, record.SuperviseRequest{Op: "start", Tree: issue,
			Role: claim.RoleReviewer, Task: "Read the assigned pull request", PlanTask: "default", Generation: 1,
			Phase: phase.Reviewing, DeliveredReview: issue == scoped}, at)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, 0, $4, '')`, string(row.Kind), row.Issue, row.Payload, row.NextAt); err != nil {
			t.Fatal(err)
		}
	}
	const queue = `select issue || ' ' || coalesce(payload->>'deliveredReview', 'ordinary') from outbox where kind = 'supervise' order by issue`
	const assignments = `select issue || ' ' || head from review_assignments order by issue`
	const outcomes = `select issue || ' ' || head || ' ' || review_id || ' ' || handoff || ' ' || verdict from assigned_review_reports order by entry`
	if got := rowsAsText(t, st, queue); !slices.Equal(got, []string{scoped + " true", ordinary + " ordinary"}) {
		t.Fatalf("before way back, queued starts = %v, want one scoped and one ordinary start", got)
	}
	if got := rowsAsText(t, st, assignments); !slices.Equal(got, []string{scoped + " " + head, ordinary + " " + head}) {
		t.Fatalf("before way back, assignments = %v, want both issues", got)
	}
	wantOutcome := []string{scoped + " " + head + " 17 saved-report pass"}
	if got := rowsAsText(t, st, outcomes); !slices.Equal(got, wantOutcome) {
		t.Fatalf("before way back, saved outcomes = %v, want %v", got, wantOutcome)
	}
	const ordinaryPayload = `select id::text || ' ' || payload::text from outbox where kind = 'supervise' and issue = 'LEGION-209'`
	before := rowsAsText(t, st, ordinaryPayload)
	execAll(t, st, wayBackOf(t, version, "the release that assigns delivered reviews"))
	if got := rowsAsText(t, st, queue); !slices.Equal(got, []string{ordinary + " ordinary"}) {
		t.Errorf("after way back, queued starts = %v, want only the original ordinary start", got)
	}
	if got := rowsAsText(t, st, ordinaryPayload); !slices.Equal(got, before) {
		t.Errorf("after way back, the ordinary start changed: got %v, want %v", got, before)
	}
	if got := rowsAsText(t, st, assignments); !slices.Equal(got, []string{ordinary + " " + head}) {
		t.Errorf("after way back, assignments = %v, want only the ordinary assignment", got)
	}
	if got := rowsAsText(t, st, outcomes); !slices.Equal(got, wantOutcome) {
		t.Errorf("after way back, saved outcomes = %v, want %v", got, wantOutcome)
	}
	if n := timesRecorded(t, st, version); n != 0 {
		t.Errorf("way back left %d records of the migration", n)
	}
	if n, err := st.Migrate(ctx); n != 1 || err != nil {
		t.Fatalf("roll forward applied %d migrations, %v, want one", n, err)
	}
	if got := rowsAsText(t, st, outcomes); !slices.Equal(got, wantOutcome) {
		t.Errorf("after roll forward, saved outcomes = %v, want %v", got, wantOutcome)
	}
	const update = `update assigned_review_reports set session = 'changed' where entry = 8`
	for _, tc := range []struct {
		name, tree, sql string
		refused         bool
	}{
		{"held tree may update its report", scoped, update, false},
		{"another tree may not update the report", ordinary, update, true},
		{"one tree may not truncate reports", scoped, `truncate assigned_review_reports`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := pg.InClass(t.Context(), pg.ClassFacts)
			tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if err := treelock.Take(heldForTest(t, ctx), tx, treelock.ForTrees(tc.tree)); err != nil {
				t.Fatal(err)
			}
			tag, err := tx.Exec(ctx, tc.sql)
			if tc.refused {
				var rejected *pgconn.PgError
				if !errors.As(err, &rejected) || rejected.Code != "LGT01" {
					t.Fatalf("write under tree %s returned %v, want the tree fence refusal (LGT01)", tc.tree, err)
				}
			} else if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("update held tree %s affected %d reports: %v", tc.tree, tag.RowsAffected(), err)
			}
		})
	}
}
