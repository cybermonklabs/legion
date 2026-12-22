package record

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// StackedMergesOnBase reads the merges into another issue's branch recorded on one base, and its
// prepared statement's generic plan reads them through the partial index
// pull_requests_stacked_on_base (migration 20261220204641), with no sequential scan of
// pull_requests. Of 2,000 rows of LEGION-208 in acme/widgets, 1,500 open on main, 480 merged
// into main and 20 merged into legion/LEGION-300 as merges into another issue's branch, it answers
// the 20, by the repository in another case too, and none for main. The control drops the index in
// a transaction it rolls back: the same plan then scans pull_requests, so the check can see a scan.
//
// The fault it catches is a read of the stacked merges that scans pull_requests at each merge into
// a branch that is not another issue's, or a query whose state is a parameter the partial index's
// predicate cannot be proved from.
func TestTheStackedMergesOfABaseAreOneIndexedRead(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	const stackedBase, stacked, open, merged = "legion/LEGION-300", 20, 1500, 480
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issueFixture("LEGION-208")))
		number := 0
		put := func(count int, state PullRequestState, base string, intoIssueBase bool) {
			for range count {
				number++
				pr := PullRequest{Issue: "LEGION-208", Repo: "acme/widgets", Number: number, Branch: fmt.Sprintf("legion/LEGION-208.t%d", number),
					Base: base, HeadSHA: fmt.Sprintf("%040d", number), State: state, Failing: []string{}}
				if state == PullRequestMerged {
					pr.MergeSHA, pr.MergedAt, pr.MergedIntoIssueBase = fmt.Sprintf("%040d", number+100000), at, intoIssueBase
				}
				must(t, records.PutPullRequest(ctx, tx, pr))
			}
		}
		put(open, PullRequestOpen, "main", false)
		put(merged, PullRequestMerged, "main", false)
		put(stacked, PullRequestMerged, stackedBase, true)
	})
	if _, err := st.Pool().Exec(ctx, "analyze pull_requests"); err != nil {
		t.Fatalf("analyze pull_requests: %v", err)
	}

	inTx(t, st, func(tx pgx.Tx) {
		for _, c := range []struct {
			repo, base string
			want       int
		}{{"acme/widgets", stackedBase, stacked}, {"Acme/Widgets", stackedBase, stacked}, {"acme/widgets", "main", 0}} {
			got, err := records.StackedMergesOnBase(ctx, tx, c.repo, c.base)
			must(t, err)
			if len(got) != c.want {
				t.Errorf("StackedMergesOnBase(%s, %s) = %d rows, want %d", c.repo, c.base, len(got), c.want)
			}
			for _, pr := range got {
				if pr.State != PullRequestMerged || !pr.MergedIntoIssueBase || pr.Base != c.base {
					t.Errorf("StackedMergesOnBase(%s, %s) answers %+v, want only merges into another issue's branch on %s", c.repo, c.base, pr, c.base)
				}
			}
		}
	})

	// explain prepares the query as a statement of its own and explains its execution with the plan
	// cache forced to the generic plan, the plan of a prepared statement that knows no parameter
	// value, so the index must serve any repository and base. It deallocates the statement again.
	explain := func(tx pgx.Tx) []byte {
		t.Helper()
		for _, sql := range []string{"set local plan_cache_mode = force_generic_plan",
			"prepare stacked_merges_on_base (text, text) as " + stackedMergesOnBaseSQL} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (format json) execute stacked_merges_on_base ('acme/widgets', 'legion/LEGION-300')").Scan(&raw); err != nil {
			t.Fatalf("explain the generic plan of StackedMergesOnBase: %v", err)
		}
		if _, err := tx.Exec(ctx, "deallocate stacked_merges_on_base"); err != nil {
			t.Fatalf("deallocate the prepared StackedMergesOnBase: %v", err)
		}
		return raw
	}
	inTx(t, st, func(tx pgx.Tx) {
		plan := pgplan.OnePlan(t, explain(tx))
		if seq := pgplan.SeqScans(t, plan, "pull_requests"); len(seq) != 0 {
			t.Errorf("the generic plan of StackedMergesOnBase scans pull_requests:\n%s", pgplan.Outline(t, plan))
		}
		indexed := false
		for _, scan := range pgplan.IndexScans(t, plan, "pull_requests") {
			indexed = indexed || scan.Index == "pull_requests_stacked_on_base"
		}
		if !indexed {
			t.Errorf("the generic plan of StackedMergesOnBase reads no pull_requests_stacked_on_base:\n%s", pgplan.Outline(t, plan))
		}
		t.Logf("the generic plan of StackedMergesOnBase:\n%s", pgplan.Outline(t, plan))
	})

	// The control: without the index, the same plan scans pull_requests.
	err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "drop index pull_requests_stacked_on_base"); err != nil {
			return err
		}
		plan := pgplan.OnePlan(t, explain(tx))
		if seq := pgplan.SeqScans(t, plan, "pull_requests"); len(seq) == 0 {
			t.Errorf("control: without pull_requests_stacked_on_base the plan holds no scan of pull_requests, so the check above could not see one:\n%s",
				pgplan.Outline(t, plan))
		}
		return errRollBack
	})
	if !errors.Is(err, errRollBack) {
		t.Fatalf("control: drop the index in a transaction: %v", err)
	}
}

// errRollBack ends the control's transaction without keeping its drop of the index.
var errRollBack = errors.New("roll the control's transaction back")

func TestTheOpenDependentsOfABaseAreOneIndexedRead(t *testing.T) {
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	const repo, base = "acme/widgets", "legion/LEGION-300"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issueFixture("LEGION-208")))
		for number := 1; number <= 2000; number++ {
			pr := PullRequest{Issue: "LEGION-208", Repo: repo, Number: number,
				Branch: fmt.Sprintf("legion/LEGION-208.t%d", number), Base: fmt.Sprintf("base-%d", number),
				HeadSHA: fmt.Sprintf("%040d", number), State: PullRequestOpen, Failing: []string{}}
			if number == 1 {
				pr.Base = base
			}
			must(t, records.PutPullRequest(ctx, tx, pr))
		}
	})
	_, err := st.Pool().Exec(ctx, "analyze pull_requests")
	must(t, err)

	for _, tc := range []struct {
		name string
		read func(pgx.Tx) ([]PullRequest, error)
	}{
		{"base push", func(tx pgx.Tx) ([]PullRequest, error) {
			return records.OpenPullRequestsOnBase(ctx, tx, repo, base)
		}},
		{"base merge", func(tx pgx.Tx) ([]PullRequest, error) {
			return records.TakeBaseMergedDependents(ctx, tx, PullRequest{Repo: repo, Branch: base, Number: 2001, Base: "main"}, "")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meter := pgplan.New(t, "pull_requests")
			inTx(t, st, func(tx pgx.Tx) {
				got, err := tc.read(meter.Tx(tx))
				must(t, err)
				if len(got) != 1 || got[0].Number != 1 {
					t.Fatalf("open dependents on %s = %+v, want only #1", base, got)
				}
			})
			statements := meter.Statements()
			if len(statements) != 1 || len(statements[0].Measured) != 2 {
				t.Fatalf("measured statements = %+v, want one in both plan forms", statements)
			}
			for _, measured := range statements[0].Measured {
				if measured.Form != pgplan.Generic {
					continue
				}
				for _, scan := range pgplan.IndexScans(t, measured.Plan, "pull_requests") {
					if scan.Index == "pull_requests_open_on_base" {
						return
					}
				}
				t.Fatalf("generic plan did not use pull_requests_open_on_base:\n%s", pgplan.Outline(t, measured.Plan))
			}
			t.Fatal("no generic plan was measured")
		})
	}
}
