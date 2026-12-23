package daemon

import (
	"context"
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestFlowRepositoryCorrectionMovesInFlight(t *testing.T) {
	t.Parallel()
	for _, follow := range []bool{false, true} {
		name := "live event"
		if follow {
			name = "boot follow"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const before, after, otherA, thirdA, onlyB, waiter = "acme/widgets", "acme/tools", "LEGION-631", "LEGION-632", "LEGION-633", "LEGION-634"
			ctx := pg.InClass(t.Context(), pg.ClassFacts)
			r, w, branches := newRuntimeCorrectionRig(t)
			r.admission = admit.New(r.records, r.engine, 8, correctionProject, quietLogger())
			r.admission.UseClock(func() time.Time { return correctionMoment })
			r.admission.UseFlowTargets(map[string]*big.Rat{before: big.NewRat(36, 1), after: big.NewRat(36, 1)}, w.flowReadingReasons)
			w.engine, w.admission = r.engine, r.admission
			if _, err := branches.Named(ctx, ghrepo.MustParse(before)); err != nil {
				t.Fatal(err)
			}
			recordCorrectionRoot(t, r.pool, r.records, otherA, "second in A", 1)
			recordCorrectionRoot(t, r.pool, r.records, thirdA, "third in A", 2)
			recordCorrectionRoot(t, r.pool, r.records, onlyB, "one in B", 3)
			at := correctionMoment.Add(-time.Hour)
			ids := map[string]int64{}
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := testpg.TakeExclusive(ctx, tx); err != nil {
					return err
				}
				if _, err := r.records.CorrectIssueRepository(ctx, tx, onlyB, after, "release/v7.1", after, at); err != nil {
					return err
				}
				candidate := record.Issue{Key: waiter, Tree: waiter, Project: correctionProject, Title: "waiter in A", Phase: phase.Admitted,
					Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: true, LastDispatchSeq: 1,
					Repo: before, GitHubRepo: before, DefaultBranch: "main"}
				if err := recordtest.WriteIssue(ctx, tx, r.records, candidate); err != nil {
					return err
				}
				for index, key := range []string{correctionKey, otherA, thirdA, onlyB, "LEGION-630"} {
					var delivered, ended *time.Time
					var deliveryRepo, endedBy *string
					var pr *int
					if index == 0 || index == 4 {
						delivered, deliveryRepo, pr = &at, new(before), new(index+1)
					}
					if index == 4 {
						ended, endedBy = &at, new("done")
					}
					var id int64
					if err := tx.QueryRow(ctx, `insert into flow_runs(project,issue,began_at,began_by,delivered_at,delivery_repo,delivery_pr_repo,delivery_pr_number,ended_at,ended_by)
						values ($1,$2,$3,'admission',$4,$5,$5,$6,$7,$8) returning id`, correctionProject, key,
						at.Add(-time.Hour), delivered, deliveryRepo, pr, ended, endedBy).Scan(&id); err != nil {
						return err
					}
					ids[key] = id
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			w.dispatch.(*repositoryDispatch).listed = []dispatch.IssueSummary{
				{Key: correctionKey, Title: "root", Status: "in_progress", Rank: "A", HandedOver: true, LastSeq: 1, ResolvedRepo: after},
				{Key: waiter, Title: "waiter in A", Status: "todo", Rank: "B", HandedOver: true, LastSeq: 1, ResolvedRepo: before},
			}
			seedFixtureRank(t, r.pool, correctionProject, nil, []string{waiter}, nil)
			if _, err := intake.ApplyFact(ctx, r.pool, "flow-test", "before-correction", intake.ProjectResumed{}, r.engine, r.admission); err != nil {
				t.Fatal(err)
			}
			if flowCorrectionStart(t, r.pool, waiter) != 0 {
				t.Fatalf("before correction: %s has a run, want it held at A's flow limit of three", waiter)
			}
			if follow {
				left, err := w.followListing(ctx, map[string]bool{correctionKey: true})
				if err != nil || len(left) != 0 {
					t.Fatalf("boot follow: got left=%v, err=%v; want the correction committed", left, err)
				}
			} else {
				fact, err := w.prepareRepository(ctx, intake.DispatchIssue{Key: correctionKey, Seq: 2, Type: "issue.updated", Status: "in_progress",
					Title: "root", Rank: "A", HandedOver: true, ResolvedRepo: after})
				if err != nil {
					t.Fatal(err)
				}
				if result, err := intake.ApplyFact(ctx, r.pool, "dispatch", "correction", fact, r.engine, r.admission); err != nil || result.Refusal != nil {
					t.Fatalf("live correction: got refusal=%v err=%v; want the correction committed", result.Refusal, err)
				}
			}
			r.corrected(r.issue(), after, "release/v7.1", after, before)
			started := flowCorrectionStart(t, r.pool, waiter)
			if started == 0 {
				t.Fatalf("%s moved %s to B: got no run for %s, want it started in the same transaction without an owed pass", name, correctionKey, waiter)
			}
			src := source{project: correctionProject, records: r.records, flowReasons: w.flowReadingReasons}
			if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				flow, err := src.flowState(ctx, tx, correctionMoment)
				if err != nil {
					return err
				}
				inFlight, delivered := map[string][]int64{}, map[string][]int64{}
				for _, run := range flow.Runs {
					if run.EndedAt == nil {
						inFlight[run.Repo] = append(inFlight[run.Repo], run.ID)
					}
					if run.DeliveredAt != nil && run.DeliveryRepo != nil {
						delivered[*run.DeliveryRepo] = append(delivered[*run.DeliveryRepo], run.ID)
					}
					if run.ID == ids[correctionKey] && (run.Repo != after || run.DeliveryRepo == nil || *run.DeliveryRepo != before || run.DeliveredAt == nil || !run.DeliveredAt.Equal(at)) {
						t.Errorf("corrected run's current and delivery repositories: got %+v, want %s and %s at %s", run, after, before, at)
					}
				}
				if want := []int64{ids[otherA], ids[thirdA], started}; !slices.Equal(inFlight[before], want) {
					t.Errorf("in flight in A: got %v, want %v", inFlight[before], want)
				}
				if want := []int64{ids[correctionKey], ids[onlyB]}; !slices.Equal(inFlight[after], want) {
					t.Errorf("in flight in B: got %v, want %v", inFlight[after], want)
				}
				if want := []int64{ids[correctionKey], ids["LEGION-630"]}; !slices.Equal(delivered[before], want) || len(delivered[after]) != 0 {
					t.Errorf("recorded deliveries after correction: got A=%v B=%v, want A=%v and B empty", delivered[before], delivered[after], want)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func flowCorrectionStart(t *testing.T, db *store.Pool, key string) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(t.Context(), `select coalesce((select id from flow_runs where project=$1 and issue=$2 and ended_at is null),0)`, correctionProject, key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
