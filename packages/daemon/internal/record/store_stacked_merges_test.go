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

// StackedMergesInto reads only the merges into another issue's branch recorded on one base.
// Its generic plan uses the partial index on pull_request_merges. The control drops the index
// in a transaction it rolls back and requires the same plan to scan the table.
// Job daemon-go-6zcxn ran both plans and observed the scan only after the index was dropped.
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
	if _, err := st.Pool().Exec(ctx, "analyze pull_request_merges"); err != nil {
		t.Fatalf("analyze pull_request_merges: %v", err)
	}

	inTx(t, st, func(tx pgx.Tx) {
		for _, c := range []struct {
			repo, base string
			want       int
		}{{"acme/widgets", stackedBase, stacked}, {"Acme/Widgets", stackedBase, stacked}, {"acme/widgets", "main", 0}} {
			got, err := records.StackedMergesInto(ctx, tx, []string{c.repo}, c.base)
			must(t, err)
			if len(got) != c.want {
				t.Errorf("StackedMergesInto(%s, %s) = %d rows, want %d", c.repo, c.base, len(got), c.want)
			}
			for _, pr := range got {
				if !pr.MergedIntoIssueBase || pr.Base != c.base {
					t.Errorf("StackedMergesInto(%s, %s) answers %+v, want only merges into another issue's branch on %s", c.repo, c.base, pr, c.base)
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
			"prepare stacked_merges_into (text[], text) as " + stackedMergesIntoSQL} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (format json) execute stacked_merges_into (array['acme/widgets'], 'legion/LEGION-300')").Scan(&raw); err != nil {
			t.Fatalf("explain the generic plan of StackedMergesInto: %v", err)
		}
		if _, err := tx.Exec(ctx, "deallocate stacked_merges_into"); err != nil {
			t.Fatalf("deallocate the prepared StackedMergesInto: %v", err)
		}
		return raw
	}
	inTx(t, st, func(tx pgx.Tx) {
		plan := pgplan.OnePlan(t, explain(tx))
		if seq := pgplan.SeqScans(t, plan, "pull_request_merges"); len(seq) != 0 {
			t.Errorf("the generic plan of StackedMergesInto scans pull_request_merges:\n%s", pgplan.Outline(t, plan))
		}
		indexed := false
		for _, scan := range pgplan.IndexScans(t, plan, "pull_request_merges") {
			indexed = indexed || scan.Index == "pull_request_merges_into_branch"
		}
		if !indexed {
			t.Errorf("the generic plan of StackedMergesInto reads no pull_request_merges_into_branch:\n%s", pgplan.Outline(t, plan))
		}
		t.Logf("the generic plan of StackedMergesInto:\n%s", pgplan.Outline(t, plan))
	})

	// The control: without the index, the same plan scans pull_request_merges.
	err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "drop index pull_request_merges_into_branch"); err != nil {
			return err
		}
		plan := pgplan.OnePlan(t, explain(tx))
		if seq := pgplan.SeqScans(t, plan, "pull_request_merges"); len(seq) == 0 {
			t.Errorf("control: without pull_request_merges_into_branch the plan holds no scan of pull_request_merges:\n%s",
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
