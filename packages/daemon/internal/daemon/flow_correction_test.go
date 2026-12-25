package daemon

import (
	"context"
	"encoding/json"
	"math/big"
	"slices"
	"sync/atomic"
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
			targets := map[string]*big.Rat{before: big.NewRat(36, 1), after: big.NewRat(36, 1)}
			r.admission.UseFlowTargets(targets, w.flowReadingReasons)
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
			state := &stateRig{pool: r.pool, records: record.NewStore()}
			state.records.PublishState(stateTestRun, nil)
			state.serveState(t, source{runtime: "tmux", admissionCap: 8, startedAt: correctionMoment, now: func() time.Time { return correctionMoment },
				flowReasons: w.flowReadingReasons, flowTargets: targets, stateRun: stateTestRun})
			_, _, deliveredBefore, _ := servedCorrectionFlow(t, state)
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
			entries, inFlight, delivered, rows := servedCorrectionFlow(t, state)
			var starts []servedFlowEntry
			for _, entry := range entries {
				if entry.Kind == "start" && entry.Issue == waiter {
					starts = append(starts, entry)
				}
			}
			wantStart := servedFlowEntry{Kind: "start", Issue: waiter, RunID: started, Repo: before, InFlight: 2, Delivered: 2, TargetHours: "36", Limit: "3"}
			if len(starts) != 1 || starts[0] != wantStart {
				t.Fatalf("%s's start entry in legion state --json, which records what the correction's pass read before %s started: got %+v, want %+v",
					waiter, waiter, starts, wantStart)
			}
			passInFlightA := slices.DeleteFunc(slices.Clone(inFlight[before]), func(id int64) bool { return id == started })
			if want := sortedIDs(ids[otherA], ids[thirdA]); !slices.Equal(passInFlightA, want) {
				t.Errorf("A's in flight at the correction's pass, before %s started (served runs of A in flight without %s's run %d): got %v, want %v",
					waiter, waiter, started, passInFlightA, want)
			}
			if want := sortedIDs(ids[onlyB], ids[correctionKey]); !slices.Equal(inFlight[after], want) {
				t.Errorf("B's in flight at the correction's pass: got %v, want %v", inFlight[after], want)
			}
			if want := sortedIDs(ids["LEGION-630"], ids[correctionKey]); !slices.Equal(delivered[before], want) {
				t.Errorf("A's delivered at the correction's pass: got %v, want %v", delivered[before], want)
			}
			if !slices.Equal(delivered[after], deliveredBefore[after]) {
				t.Errorf("B's delivered: got %v after the correction, want it unchanged from %v", delivered[after], deliveredBefore[after])
			}
			if row := rows[ids[correctionKey]]; row.Repo != after || row.DeliveryRepo != before || !row.DeliveredAt.Equal(at) {
				t.Errorf("%s's row in legion state --json: got current repository %q, delivery repository %q, delivered at %s; want current %s, delivery %s, delivered at %s",
					correctionKey, row.Repo, row.DeliveryRepo, row.DeliveredAt, after, before, at)
			}
			if want := sortedIDs(ids[otherA], ids[thirdA], started); !slices.Equal(inFlight[before], want) {
				t.Errorf("A's in flight after %s started at the correction's pass: got %v, want %v", waiter, inFlight[before], want)
			}
		})
	}
}

// The follow of Dispatch's resolution runs the correction's pass in the follow's own transaction,
// while the follow still lists the issues it reads. A run that transaction moved counts in its new
// repository at that pass, so a move that fills B holds B's waiter on a known reading of B. A has
// three in flight and two delivered, a flow limit of three at T=36; B has one in flight and one
// delivered, a flow limit of two at T=48. B's waiter arrives after A's first pass, so the
// correction's pass is the first to read it, and the move takes B's one free place. A fact applied
// after the follow's transaction commits, and before the follow returns, reads B as known too: the
// follow is no longer reading what it wrote.
func TestFlowRepositoryFollowHoldsAtTheLimitItsCorrectionFills(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		every, after bool
	}{{"issue follow", false, false}, {"full follow", true, false},
		{"issue follow, then a fact after its commit", false, true}, {"full follow, then a fact after its commit", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const before, after = "acme/widgets", "acme/tools"
			const otherA, thirdA, onlyB, waiterA, waiterB = "LEGION-631", "LEGION-632", "LEGION-633", "LEGION-634", "LEGION-635"
			ctx := pg.InClass(t.Context(), pg.ClassFacts)
			r, w, branches := newRuntimeCorrectionRig(t)
			r.admission = admit.New(r.records, r.engine, 8, correctionProject, quietLogger())
			r.admission.UseClock(func() time.Time { return correctionMoment })
			targets := map[string]*big.Rat{before: big.NewRat(36, 1), after: big.NewRat(48, 1)}
			r.admission.UseFlowTargets(targets, w.flowReadingReasons)
			w.engine, w.admission = r.engine, r.admission
			var armed atomic.Bool
			afterCommit := make(chan error, 1)
			if tc.after {
				r.admission.UseFlowWake(func(uint64, time.Time) {
					if armed.CompareAndSwap(true, false) {
						_, err := intake.ApplyFact(ctx, r.pool, "flow-test", "after-follow-commit", intake.ProjectResumed{}, r.engine, r.admission)
						afterCommit <- err
					}
				})
			}
			if _, err := branches.Named(ctx, ghrepo.MustParse(before)); err != nil {
				t.Fatal(err)
			}
			recordCorrectionRoot(t, r.pool, r.records, otherA, "second in A", 1)
			recordCorrectionRoot(t, r.pool, r.records, thirdA, "third in A", 2)
			recordCorrectionRoot(t, r.pool, r.records, onlyB, "one in B", 3)
			at := correctionMoment.Add(-time.Hour)
			write := func(change func(ctx context.Context, tx pgx.Tx) error) {
				t.Helper()
				if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					if err := testpg.TakeExclusive(ctx, tx); err != nil {
						return err
					}
					return change(ctx, tx)
				}); err != nil {
					t.Fatal(err)
				}
			}
			waiting := func(key, repo, branch string) func(ctx context.Context, tx pgx.Tx) error {
				return func(ctx context.Context, tx pgx.Tx) error {
					return recordtest.WriteIssue(ctx, tx, r.records, record.Issue{Key: key, Tree: key, Project: correctionProject, Title: "waiter in " + repo,
						Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: true, LastDispatchSeq: 1,
						Repo: repo, GitHubRepo: repo, DefaultBranch: branch})
				}
			}
			write(func(ctx context.Context, tx pgx.Tx) error {
				if _, err := r.records.CorrectIssueRepository(ctx, tx, onlyB, after, "release/v7.1", after, at); err != nil {
					return err
				}
				if err := waiting(waiterA, before, "main")(ctx, tx); err != nil {
					return err
				}
				for number, run := range []struct {
					key, delivered string
					ended          bool
				}{{correctionKey, before, false}, {otherA, "", false}, {thirdA, "", false}, {onlyB, "", false},
					{"LEGION-630", before, true}, {"LEGION-636", after, true}} {
					var delivered, ended *time.Time
					var deliveryRepo, endedBy *string
					var pr *int
					if run.delivered != "" {
						delivered, deliveryRepo, pr = &at, new(run.delivered), new(number+1)
					}
					if run.ended {
						ended, endedBy = &at, new("done")
					}
					if _, err := tx.Exec(ctx, `insert into flow_runs(project,issue,began_at,began_by,delivered_at,delivery_repo,delivery_pr_repo,delivery_pr_number,ended_at,ended_by)
						values ($1,$2,$3,'admission',$4,$5,$5,$6,$7,$8)`, correctionProject, run.key,
						at.Add(-time.Hour), delivered, deliveryRepo, pr, ended, endedBy); err != nil {
						return err
					}
				}
				return nil
			})
			seedFixtureRank(t, r.pool, correctionProject, nil, []string{waiterA}, nil)
			if _, err := intake.ApplyFact(ctx, r.pool, "flow-test", "before-correction", intake.ProjectResumed{}, r.engine, r.admission); err != nil {
				t.Fatal(err)
			}
			if flowCorrectionStart(t, r.pool, waiterA) != 0 {
				t.Fatalf("before the correction: %s has a run, want it held at A's flow limit of three", waiterA)
			}
			write(waiting(waiterB, after, "release/v7.1"))
			seedFixtureRank(t, r.pool, correctionProject, nil, []string{waiterA, waiterB}, nil)
			w.dispatch.(*repositoryDispatch).listed = []dispatch.IssueSummary{
				{Key: correctionKey, Title: "root", Status: "in_progress", Rank: "A", HandedOver: true, LastSeq: 1, ResolvedRepo: after},
				{Key: waiterA, Title: "waiter in " + before, Status: "todo", Rank: "B", HandedOver: true, LastSeq: 1, ResolvedRepo: before},
				{Key: waiterB, Title: "waiter in " + after, Status: "todo", Rank: "B", HandedOver: true, LastSeq: 1, ResolvedRepo: after},
			}
			if tc.every {
				w.requestFollow()
			} else {
				w.requestFollowOf(correctionKey)
			}
			armed.Store(tc.after)
			w.followRecorded(ctx)
			if tc.after {
				select {
				case err := <-afterCommit:
					if err != nil {
						t.Fatalf("%s: the fact after the follow's commit: %v", tc.name, err)
					}
				default:
					t.Fatalf("%s: no fact ran between the follow's commit and its return: the assertions below would prove nothing", tc.name)
				}
			}
			if owed := w.followReasons(); owed != nil {
				t.Fatalf("%s: the follow still owes %q, want it applied", tc.name, owed)
			}
			r.corrected(r.issue(), after, "release/v7.1", after, before)
			state := &stateRig{pool: r.pool, records: record.NewStore()}
			state.records.PublishState(stateTestRun, nil)
			state.serveState(t, source{runtime: "tmux", admissionCap: 8, startedAt: correctionMoment, now: func() time.Time { return correctionMoment },
				flowReasons: w.flowReadingReasons, flowTargets: targets, stateRun: stateTestRun})
			entries := servedFlowEntriesByIssue(t, state)
			if started := flowCorrectionStart(t, r.pool, waiterB); started != 0 {
				t.Fatalf("%s: the move of %s filled B to its flow limit of two, but a pass started %s as run %d, with entries %+v; want it held",
					tc.name, correctionKey, waiterB, started, entries[waiterB])
			}
			wantHold := servedFlowEntry{Kind: "hold", Issue: waiterB, Repo: after, InFlight: 2, Delivered: 1, TargetHours: "48", Limit: "2"}
			if got := entries[waiterB]; len(got) != 1 || got[0].servedFlowEntry != wantHold || !got[0].Known {
				t.Fatalf("%s: %s's entries in legion state --json, which record B as the correction's pass read it: got %+v, want one known %+v",
					tc.name, waiterB, got, wantHold)
			}
			startedA := flowCorrectionStart(t, r.pool, waiterA)
			var starts []servedFlowReadEntry
			for _, entry := range entries[waiterA] {
				if entry.Kind == "start" {
					starts = append(starts, entry)
				}
			}
			wantStart := servedFlowEntry{Kind: "start", Issue: waiterA, RunID: startedA, Repo: before, InFlight: 2, Delivered: 2, TargetHours: "36", Limit: "3"}
			if startedA == 0 || len(starts) != 1 || starts[0].servedFlowEntry != wantStart || !starts[0].Known {
				t.Errorf("%s: the move freed a place in A: got %s's run %d and start entries %+v, want one known %+v",
					tc.name, waiterA, startedA, starts, wantStart)
			}
		})
	}
}

type servedFlowEntry struct {
	Kind        string `json:"kind"`
	Issue       string `json:"issue"`
	RunID       int64  `json:"runId"`
	Repo        string `json:"repo"`
	InFlight    int    `json:"inFlight"`
	Delivered   int    `json:"delivered"`
	TargetHours string `json:"targetHours"`
	Limit       string `json:"limit"`
}

type servedFlowRun struct {
	ID           int64      `json:"id"`
	Repo         string     `json:"repo"`
	EndedAt      *time.Time `json:"endedAt"`
	DeliveredAt  time.Time  `json:"deliveredAt"`
	DeliveryRepo string     `json:"deliveryRepo"`
}

func servedCorrectionFlow(t *testing.T, state *stateRig) (entries []servedFlowEntry, inFlight, delivered map[string][]int64, rows map[int64]servedFlowRun) {
	t.Helper()
	var served struct {
		Admission struct {
			Flow struct {
				Runs    []servedFlowRun   `json:"runs"`
				Entries []servedFlowEntry `json:"entries"`
			} `json:"flow"`
		} `json:"admission"`
	}
	body := state.getState(t)
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode legion state --json %s: %v", body, err)
	}
	inFlight, delivered, rows = map[string][]int64{}, map[string][]int64{}, map[int64]servedFlowRun{}
	for _, run := range served.Admission.Flow.Runs {
		rows[run.ID] = run
		if run.EndedAt == nil {
			inFlight[run.Repo] = append(inFlight[run.Repo], run.ID)
		}
		if !run.DeliveredAt.IsZero() && run.DeliveryRepo != "" {
			delivered[run.DeliveryRepo] = append(delivered[run.DeliveryRepo], run.ID)
		}
	}
	for _, ids := range []map[string][]int64{inFlight, delivered} {
		for repo := range ids {
			slices.Sort(ids[repo])
		}
	}
	return served.Admission.Flow.Entries, inFlight, delivered, rows
}

type servedFlowReadEntry struct {
	servedFlowEntry
	At      time.Time `json:"at"`
	Known   bool      `json:"known"`
	Reasons []string  `json:"reasons"`
}

func servedFlowEntriesByIssue(t *testing.T, state *stateRig) map[string][]servedFlowReadEntry {
	t.Helper()
	var served struct {
		Admission struct {
			Flow struct {
				Entries []servedFlowReadEntry `json:"entries"`
			} `json:"flow"`
		} `json:"admission"`
	}
	body := state.getState(t)
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode legion state --json %s: %v", body, err)
	}
	byIssue := map[string][]servedFlowReadEntry{}
	for _, entry := range served.Admission.Flow.Entries {
		byIssue[entry.Issue] = append(byIssue[entry.Issue], entry)
	}
	return byIssue
}

func sortedIDs(ids ...int64) []int64 {
	slices.Sort(ids)
	return ids
}

func flowCorrectionStart(t *testing.T, db *store.Pool, key string) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(t.Context(), `select coalesce((select id from flow_runs where project=$1 and issue=$2 and ended_at is null),0)`, correctionProject, key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
