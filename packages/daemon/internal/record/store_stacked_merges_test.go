package record

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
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
			got, _, err := records.TakeBaseMergedDependents(ctx, tx, PullRequest{Repo: repo, Branch: base, Number: 2001, Base: "main"}, "")
			return got, err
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

func TestBaseMergeWaitOperationsUseBothPairIndexes(t *testing.T) {
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	const repo = "acme/widgets"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issueFixture("LEGION-208")))
		_, err := tx.Exec(ctx, `insert into pull_requests
			(issue, repo, number, branch, base, head_sha, head_updated_at, failing, cancelled, fix_attempts, blocked_attempts,
			 check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head,
			 required_workflows, required_workflows_head, mergeability, merge_state)
			select 'LEGION-208', $1, b * 100 + n + 100000 * arm,
			  case when arm = 0 then 'src-' || b else 'dep-' || b || '-' || n end,
			  'main', 'head', now(), '[]', '[]', 0, 0, '[]', 1, '', '', false, 0, 'open', '', '[]', '', '', ''
			from generate_series(1, 300) b, generate_series(1, 5) n, generate_series(0, 1) arm`, repo)
		must(t, err)
		// Every source has five dependents and each dependent has five possible sources.
		_, err = tx.Exec(ctx, `insert into pull_request_base_merge_waits
			(base_repo, base_number, base_branch, dependent_repo, dependent_number)
			select $1, b * 100 + n, 'src-' || b, $1, 100000 + b * 100 + d
			from generate_series(1, 300) b, generate_series(1, 5) n, generate_series(1, 5) d
			union all select $1, 201, 'src-2', $1, 100101`, repo)
		must(t, err)
		_, err = tx.Exec(ctx, `update pull_requests set state = 'merged', merge_sha = 'merge', merged_at = '2026-12-01T00:00:00Z'
			where repo = $1 and number = 301`, repo)
		must(t, err)
		// The already known older candidates make the measured retarget delete only. Each
		// inserted wait would otherwise add a uniqueness-index probe to the scan counter.
		_, err = tx.Exec(ctx, `update pull_requests set created_at = '2026-11-30T00:00:00Z'
			where repo = $1 and number between 302 and 305`, repo)
		must(t, err)
		must(t, records.MarkBaseMergedNotified(ctx, tx,
			&PullRequest{Repo: repo, Number: 301, Branch: "src-3", MergedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
			&PullRequest{Repo: repo, Number: 100301}))
	})
	_, err := st.Pool().Exec(ctx, "analyze pull_requests, pull_request_base_merge_waits")
	must(t, err)
	template := st.Pool().Config().ConnString()
	st.Close()
	st, err = store.Open(ctx, pgplan.Copy(t, template))
	must(t, err)
	t.Cleanup(st.Close)
	openWrite := pgplan.WritesOn(func(tb testing.TB) *pgxpool.Pool {
		cfg, err := pg.PoolConfig(pgplan.Copy(tb, template))
		if err != nil {
			tb.Fatal(err)
		}
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			tb.Fatal(err)
		}
		tb.Cleanup(pool.Close)
		return pool
	})

	source := PullRequest{Repo: repo, Number: 101, Branch: "src-1", Base: "release", MergeSHA: "merge", Issue: "LEGION-208"}
	dependent := PullRequest{Repo: repo, Number: 100101}
	for _, tc := range []struct {
		name  string
		index string
		run   func(pgx.Tx) error
	}{
		{"different merge target", "pull_request_base_merge_waits_pkey", func(tx pgx.Tx) error {
			got, pending, err := records.TakeBaseMergedDependents(ctx, tx, source, "")
			if len(got) != 0 || !pending {
				t.Errorf("different-target merge selected %d direct dependents, pending=%t; want none and saved waits", len(got), pending)
			}
			return err
		}},
		{"direct notice", "pull_request_base_merge_waits_dependent", func(tx pgx.Tx) error {
			next := source
			next.Number = 102
			return records.MarkBaseMergedNotified(ctx, tx, &next, &dependent)
		}},
		{"retarget consumes notice markers by dependent", "pull_request_base_merge_waits_dependent", func(tx pgx.Tx) error {
			reads, err := records.RememberBaseMergeWait(ctx, tx, repo, "", 100301, "src-3", "main",
				time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC), "intake.PullRequestSynchronized")
			if len(reads) != 0 {
				t.Errorf("retarget clock reads = %+v, want none for already known older candidates", reads)
			}
			return err
		}},
		{"clock completion updates each wait by source", "pull_request_base_merge_waits_pkey", func(tx pgx.Tx) error {
			return records.RecordBaseMergeClock(ctx, tx, repo, "", 201, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meter := pgplan.New(t, "pull_request_base_merge_waits", openWrite)
			inTx(t, st, func(tx pgx.Tx) {
				must(t, tc.run(meter.Tx(tx)))
			})
			statements := meter.Statements()
			if len(statements) != 1 || len(statements[0].Measured) != 2 {
				t.Fatalf("measured statements = %+v, want one in both plan forms", statements)
			}
			for _, measured := range statements[0].Measured {
				if measured.Form != pgplan.Generic {
					continue
				}
				for _, scan := range pgplan.IndexScans(t, measured.Plan, "pull_request_base_merge_waits") {
					if scan.Index == tc.index {
						return
					}
				}
				t.Fatalf("generic statement did not use %s:\n%s", tc.index, pgplan.Outline(t, measured.Plan))
			}
			t.Fatal("no generic plan was measured")
		})
	}
	inTx(t, st, func(tx pgx.Tx) {
		result, err := records.ReconcileBaseMergeWaits(ctx, tx, BaseMergeSignal{Repo: repo, Number: source.Number})
		must(t, err)
		if len(result.Notices) != 0 {
			t.Fatalf("different-target merge resolved %d notices, want none", len(result.Notices))
		}
	})
	var marker, unrelated, removed int
	err = st.Pool().QueryRow(ctx, `select count(*) filter (where base_number = 102 and dependent_number = 100101 and notified),
		count(*) filter (where base_number = 201 and dependent_number = 100101 and not notified),
		count(*) filter (where base_number = 101 or (base_number between 103 and 105 and dependent_number = 100101)
			or (dependent_number = 100301 and base_branch = 'src-3'))
		from pull_request_base_merge_waits where base_repo = $1`, repo).Scan(&marker, &unrelated, &removed)
	must(t, err)
	if marker != 1 || unrelated != 1 || removed != 0 {
		t.Fatalf("waits after retirement: marker=%d, unrelated=%d, stale=%d; want 1, 1, 0", marker, unrelated, removed)
	}
	var stamps int
	err = st.Pool().QueryRow(ctx, `select count(*) from pull_request_base_merge_waits where base_repo = $1
		and base_number = 201 and base_created_at = '2026-12-02T00:00:00Z'`, repo).Scan(&stamps)
	must(t, err)
	if stamps != 6 {
		t.Fatalf("clock completion stamped %d waits, want the five ordinary waits and the cross-branch sentinel", stamps)
	}
}
