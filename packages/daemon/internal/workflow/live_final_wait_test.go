package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

func TestStepSpansAwaitsALiveLaunchWhoseFinalIsOnTheWay(t *testing.T) {
	t.Parallel()
	agent := claim.Token("legion-legion-legion-208-planner")
	read := func(n uint64, counts ...shimwire.ModelCount) *record.LaunchRead {
		totals := totalsOf(modelA, counts...)
		totals.Read = n
		return &record.LaunchRead{Totals: *totals, At: time.Unix(int64(n), 0).UTC()}
	}
	key := func(generation uint64) record.LaunchKey {
		return record.LaunchKey{Claim: agent, Generation: generation}
	}
	began := record.StartTotals{Generation: 2, Live: true, Read: read(1, calls(modelA, 1)), FromZero: 3}
	liveNoEnd := record.AgentLaunches{Generation: 2, Live: true, Launches: []record.Launch{{Generation: 2}}}
	liveFinalKept := record.AgentLaunches{Generation: 2, Live: true, Launches: []record.Launch{
		{Generation: 2, Final: read(3, calls(modelA, 2))}}}
	noStartBegan := record.StartTotals{Generation: 2, Live: true, FromZero: 3}
	for _, tc := range []struct {
		name       string
		began      record.StartTotals
		now        record.AgentLaunches
		pending    FactPendingFinals
		wantSpans  []launchSpan
		wantFinals []bool
		wantAwaits []record.AwaitedEnd
	}{
		{name: "a live launch the fact did not read is not awaited with no mark",
			began: began, now: liveNoEnd, pending: nil,
			wantSpans: []launchSpan{{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals}}},
		{name: "a live launch whose final totals are on the way is awaited",
			began: began, now: liveNoEnd, pending: FactPendingFinals{key(2): true},
			wantSpans:  []launchSpan{{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals}},
			wantAwaits: []record.AwaitedEnd{{Span: 0, Generation: 2}}},
		{name: "a mark for another launch does not await this live launch",
			began: began, now: liveNoEnd, pending: FactPendingFinals{key(7): true},
			wantSpans: []launchSpan{{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals}}},
		{name: "a live launch whose final totals are already kept ends at them despite a mark",
			began: began, now: liveFinalKept, pending: FactPendingFinals{key(2): true},
			wantSpans:  []launchSpan{{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals, end: &read(3, calls(modelA, 2)).Totals}},
			wantFinals: []bool{true}},
		{name: "a marked live launch with no kept start is awaited, for the count to refuse",
			began: noStartBegan, now: liveNoEnd, pending: FactPendingFinals{key(2): true},
			wantSpans:  []launchSpan{{}},
			wantAwaits: []record.AwaitedEnd{{Span: 0, Generation: 2}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spans, used, awaits := stepSpans(agent, tc.began, tc.now, false, FactReads{}, tc.pending, time.Unix(10, 0))
			if !reflect.DeepEqual(spans, tc.wantSpans) {
				t.Fatalf("stepSpans spans = %+v, want %+v", spans, tc.wantSpans)
			}
			finals := make([]bool, len(used))
			for i := range used {
				finals[i] = used[i].final
			}
			if !slices.Equal(finals, tc.wantFinals) {
				t.Fatalf("the reads the end used are final totals as %v, want %v", finals, tc.wantFinals)
			}
			if !slices.Equal(awaits, tc.wantAwaits) {
				t.Fatalf("stepSpans awaits = %+v, want %+v", awaits, tc.wantAwaits)
			}
		})
	}
}

func TestAnEndReadBeforeTheStartReadAmendsTheExactRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		start, end  uint64
		endSequence uint64
		want        *[]record.ModelCalls
		sweep       bool
		final       bool
	}{
		{name: "nonfinal end precedes start", start: 4, end: 7, endSequence: 3, want: answered(record.ModelCalls{Model: modelA, Calls: 3})},
		{name: "one correlated reply proves zero", start: 4, end: 4, endSequence: 2, want: answered(), sweep: true},
		{name: "different replies at the same read number stay unknown", start: 4, end: 7, endSequence: 2},
		{name: "strictly older end stays unknown", start: 4, end: 7, endSequence: 1},
		{name: "final committed and swept before the end reports it", start: 4, end: 7, endSequence: 3, final: true,
			want: answered(record.ModelCalls{Model: modelA, Calls: 3})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkEndBeforeStart(t, tc.start, tc.end, tc.endSequence, tc.want, tc.sweep, tc.final)
		})
	}
}

type lateCountBarrier struct {
	record.Store
	onKept func(record.LateCount)
}

func (s lateCountBarrier) KeepLateCount(ctx context.Context, tx pgx.Tx, count record.LateCount) error {
	if err := s.Store.KeepLateCount(ctx, tx, count); err != nil {
		return err
	}
	pg.OnCommit(ctx, func() { s.onKept(count) })
	return nil
}

func checkEndBeforeStart(t *testing.T, startCalls, endCalls, endSequence uint64, want *[]record.ModelCalls, duringSweep, final bool) {
	t.Helper()
	ctx := t.Context()
	pool := migratedPool(t)
	const issue = "LEGION-208"
	seedAt(t, pool, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: issue, Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	agent := seedPhaseWorker(t, pool, issue, claim.RoleImplementer, "")
	run := claimRunOf(t, pool, issue, 1, agent)
	if _, err := pool.Exec(ctx, `update claims set locator = '{}'::jsonb where token = $1`, string(agent)); err != nil {
		t.Fatal(err)
	}
	engine := testEngine(config.DesignGateRootIssues, nil)
	key := record.LaunchKey{Claim: agent, Generation: 2}
	engine.cfg.ReadTotals = func(string, FactAgents) *FactTotals { return nil }
	workflowPool := store.NewPool(pool)
	workflowPool.UseProject("LEGION")
	runSweep := func() {
		t.Helper()
		if err := store.TransactScoped(ctx, workflowPool, "run the project final sweep", treelock.Exclusive(), engine.CountLateFinal); err != nil {
			t.Fatal(err)
		}
	}
	if duringSweep {
		engine.store = lateCountBarrier{Store: engine.store, onKept: func(count record.LateCount) {
			if count.StartGeneration == 0 && count.AwaitRead == nil && len(count.Awaits) == 0 {
				runSweep()
				writes := stepWrites(t, pool, issue)
				if len(writes) != 2 || writes[1].ID != run.Kept.ID || !reflect.DeepEqual(writes[1].Answers, answered()) {
					t.Fatalf("project sweep before callback settlement wrote %+v, want one zero-count amendment of %s", writes, run.Kept.ID)
				}
			}
		}}
	}
	var start, end func(context.Context, *record.LaunchRead)
	hold := func(target *func(context.Context, *record.LaunchRead)) *FactTotals {
		return &FactTotals{AfterRead: func(got record.LaunchKey, deliver func(context.Context, *record.LaunchRead)) {
			if got != key || *target != nil {
				t.Fatalf("registered for launch %v, want one registration for %v", got, key)
			}
			*target = deliver
		}}
	}
	boundary := run.StartedAt.Add(time.Minute)
	if err := store.TransactScoped(ctx, workflowPool, "commit retained start", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return engine.keepStartTotals(withAppliedFact(ctx, nil, workflowPool, hold(&start), boundary), tx, run.Ref, &run.Kept)
	}); err != nil {
		t.Fatalf("commit start without its read: %v", err)
	}
	if err := store.TransactScoped(ctx, workflowPool, "commit retained end", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ended, err := engine.endRun(withAppliedFact(ctx, nil, workflowPool, hold(&end), boundary), tx, run,
			StepEnd{Result: ResultPassed, Commit: headOne}, func(ended record.Run) record.StepRecord { return ended.Kept })
		if err == nil && !ended {
			return fmt.Errorf("the original run did not end")
		}
		return err
	}); err != nil {
		t.Fatalf("commit end without either read: %v", err)
	}
	if start == nil || end == nil {
		t.Fatal("the committed boundaries must each register their read callback")
	}
	read := func(sequence, count uint64) *record.LaunchRead {
		totals := totalsOf(modelA, calls(modelA, count))
		totals.Read = sequence
		return &record.LaunchRead{Totals: *totals, At: run.StartedAt.Add(time.Duration(sequence) * time.Second)}
	}
	var next record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		next, err = engine.store.StartRun(ctx, tx, run.Ref.Task(),
			record.TaskPlace{Kind: run.Ref.Kind(), Position: run.Ref.Position()},
			record.RunStart{Claim: agent, StartedAt: run.StartedAt.Add(time.Minute), PullRequestRead: true,
				Record: func(ref record.StepRef) record.StepRecord {
					write := run.Kept
					write.ID = StepID(issue, ref.Generation(), ref.Place(), ref.Starts())
					return write
				}})
		if err != nil {
			return err
		}
		if err := record.NewStore().KeepStartTotals(ctx, tx, next.Ref, record.StartTotals{
			Generation: 3, Live: true, FromZero: 4, Read: read(1, 90),
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update claims set generation = 3 where token = $1`, agent); err != nil {
			return err
		}
		return record.NewStore().KeepFinal(ctx, tx, record.LaunchKey{Claim: agent, Generation: 3}, *read(4, 99), "")
	})
	if final {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().KeepFinal(ctx, tx, key, *read(endSequence, endCalls), "")
		})
		runSweep()
		end(ctx, nil)
	} else {
		end(ctx, read(endSequence, endCalls))
	}
	var kept record.LateCount
	if err := pool.QueryRow(ctx, `select count from step_late_counts where issue = $1 and id = $2`, issue, run.Kept.ID).Scan(&kept); err != nil {
		t.Fatalf("read the committed end observation before delivering the start: %v", err)
	}
	if kept.Starts != run.Ref.Starts() || kept.StartGeneration != key.Generation || len(kept.Spans) != 1 ||
		kept.Spans[0].End == nil || kept.Spans[0].End.Read != endSequence || !slices.Equal(kept.Spans[0].End.Counts, []shimwire.ModelCount{calls(modelA, endCalls)}) {
		t.Fatalf("committed end = %+v, want cumulative count %d at read %d for original run %v on launch %d", kept, endCalls, endSequence, run.Ref, key.Generation)
	}
	ended := runWaitOf(t, pool, run.Ref)
	before := stepWrites(t, pool, issue)
	if ended.Mark != record.RunEnded || ended.StartTotals == nil || ended.StartTotals.Read != nil ||
		len(before) != 1 || !isEnd(before[0]) || before[0].Answers != nil {
		t.Fatalf("before start read: run = %+v, writes = %+v, want the ended run with unknown answers", ended, before)
	}

	start(ctx, read(2, startCalls))
	after := stepWrites(t, pool, issue)
	if want == nil {
		if len(after) != 1 || after[0].Answers != nil {
			t.Fatalf("inconsistent observations wrote %+v, want only the original end with unknown answers", after)
		}
	} else if len(after) != 2 || after[1].ID != run.Kept.ID || after[1].EndedAt != nil || !reflect.DeepEqual(after[1].Answers, want) {
		t.Fatalf("after start read: writes = %+v, want the original end and one amendment of step %s with %s",
			after, run.Kept.ID, shownAnswers(want))
	}
	runSweep()
	end(ctx, read(4, 100))
	start(ctx, read(1, 1))
	if got := stepWrites(t, pool, issue); !reflect.DeepEqual(got, after) {
		t.Fatalf("the sweep and repeated callbacks changed the step writes from %+v to %+v", after, got)
	}
	replacement := runWaitOf(t, pool, next.Ref)
	if replacement.Mark != record.RunOpen || replacement.StartTotals == nil || replacement.StartTotals.Generation != 3 ||
		replacement.StartTotals.Read == nil || !slices.Equal(replacement.StartTotals.Read.Totals.Counts, []shimwire.ModelCount{calls(modelA, 90)}) {
		t.Fatalf("replacement run = %+v, want its own open run and baseline on launch 3", replacement)
	}
	launches, err := store.ReadOnly(ctx, pool, "read the replacement launch after the old callbacks", func(ctx context.Context, tx pgx.Tx) (record.AgentLaunches, error) {
		return engine.store.AgentLaunches(ctx, tx, agent, 3)
	})
	if err != nil {
		t.Fatal(err)
	}
	launch := launches.At(3)
	if launch == nil || launch.Newest != nil || launch.Final == nil ||
		!slices.Equal(launch.Final.Totals.Counts, []shimwire.ModelCount{calls(modelA, 99)}) {
		t.Fatalf("replacement launch = %+v, want its original final and no nonfinal sample", launch)
	}
}

func TestALaterAppliedStartDoesNotRecountThePreviousRunsCalls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		hasFirstSample bool
		olderStart     bool
	}{
		{name: "older start after a measured run", hasFirstSample: true, olderStart: true},
		{name: "older start after a pre-upgrade run", olderStart: true},
		{name: "valid start after a measured run", hasFirstSample: true},
		{name: "valid start after a pre-upgrade run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkAdjacentRunCounts(t, tc.hasFirstSample, tc.olderStart)
		})
	}
}

func checkAdjacentRunCounts(t *testing.T, hasFirstSample, olderStart bool) {
	t.Helper()
	ctx := t.Context()
	pool := migratedPool(t)
	const issue = "LEGION-208"
	seedAt(t, pool, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: issue, Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	agent := seedPhaseWorker(t, pool, issue, claim.RoleImplementer, "")
	first := claimRunOf(t, pool, issue, 1, agent)
	if first.StartTotals != nil {
		t.Fatalf("expected the initial run to have no saved start totals, got %+v", first.StartTotals)
	}
	if _, err := pool.Exec(ctx, `update claims set locator = '{}'::jsonb where token = $1`, agent); err != nil {
		t.Fatal(err)
	}
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.Clock = func() time.Time { return first.StartedAt.Add(time.Minute) }
	engine.cfg.ReadTotals = func(string, FactAgents) *FactTotals { return nil }
	workflowPool := store.NewPool(pool)
	workflowPool.UseProject("LEGION")
	key := record.LaunchKey{Claim: agent, Generation: 2}
	sampled := func(ctx context.Context, seconds time.Duration, sequence, callsN uint64) context.Context {
		boundary := first.StartedAt.Add(seconds * time.Second)
		totals := totalsOf(modelA, calls(modelA, callsN))
		totals.Read = sequence
		read := record.LaunchRead{Totals: *totals, At: boundary.Add(time.Millisecond)}
		return withAppliedFact(ctx, nil, workflowPool, &FactTotals{
			Snapshot: func() (FactReads, FactPendingFinals) { return FactReads{key: read}, nil },
		}, boundary)
	}
	transact := func(label string, apply func(context.Context, pgx.Tx) error) {
		t.Helper()
		if err := store.TransactScoped(ctx, workflowPool, label, treelock.Exclusive(), apply); err != nil {
			t.Fatal(err)
		}
	}
	end := func(ctx context.Context, tx pgx.Tx, run record.Run) error {
		ended, err := engine.endRun(ctx, tx, run, StepEnd{Result: ResultPassed, Commit: headOne},
			func(ended record.Run) record.StepRecord { return ended.Kept })
		if err == nil && !ended {
			return fmt.Errorf("retained run %v did not end", run.Ref)
		}
		return err
	}
	var wantFirst, wantSecond *[]record.ModelCalls
	if hasFirstSample {
		transact("commit the first start", func(ctx context.Context, tx pgx.Tx) error {
			return engine.keepStartTotals(sampled(ctx, 1, 1, 1), tx, first.Ref, &first.Kept)
		})
		wantFirst = answered(record.ModelCalls{Model: modelA, Calls: 1})
	}
	var secondStart appliedFact
	if olderStart {
		secondStart, _ = appliedFactOf(sampled(ctx, 2, 2, 1))
	} else {
		secondStart, _ = appliedFactOf(sampled(ctx, 5, 4, 2))
		wantSecond = answered(record.ModelCalls{Model: modelA, Calls: 1})
	}
	transact("commit the first end before applying the next start", func(ctx context.Context, tx pgx.Tx) error {
		return end(sampled(ctx, 4, 3, 2), tx, first)
	})
	ended, err := store.ReadOnly(ctx, workflowPool, "read the ended first run", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
		run, found, err := engine.store.Run(ctx, tx, first.Ref)
		if err == nil && !found {
			err = fmt.Errorf("missing ended run %v", first.Ref)
		}
		return run, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if (ended.StartTotals != nil) != hasFirstSample {
		t.Fatalf("ended run's start totals = %+v, had a saved start sample: %t", ended.StartTotals, hasFirstSample)
	}
	var second record.Run
	transact("apply the second start", func(ctx context.Context, tx pgx.Tx) error {
		var err error
		second, err = engine.store.StartRun(ctx, tx, first.Ref.Task(),
			record.TaskPlace{Kind: first.Ref.Kind(), Position: first.Ref.Position()},
			record.RunStart{Claim: agent, StartedAt: first.StartedAt.Add(5 * time.Second), PullRequestRead: true,
				Record: func(ref record.StepRef) record.StepRecord {
					write := first.Kept
					write.ID = StepID(issue, ref.Generation(), ref.Place(), ref.Starts())
					return write
				}})
		if err != nil {
			return err
		}
		return engine.keepStartTotals(withAppliedFact(ctx, nil, workflowPool, secondStart.totals, secondStart.boundary), tx, second.Ref, &second.Kept)
	})
	transact("commit the second end", func(ctx context.Context, tx pgx.Tx) error {
		return end(sampled(ctx, 6, 5, 3), tx, second)
	})
	writes := stepWrites(t, pool, issue)
	if len(writes) != 2 {
		t.Fatalf("adjacent runs published %d writes, want the two original ends", len(writes))
	}
	if writes[0].ID != first.Kept.ID || !reflect.DeepEqual(writes[0].Answers, wantFirst) ||
		writes[1].ID != second.Kept.ID || !reflect.DeepEqual(writes[1].Answers, wantSecond) {
		t.Fatalf("two adjacent runs on launch %d wrote calls %v and %v, want %v and %v",
			key.Generation, shownAnswers(writes[0].Answers), shownAnswers(writes[1].Answers),
			shownAnswers(wantFirst), shownAnswers(wantSecond))
	}
}

func TestAnEndedStepUsesOnlyAFinalThatCoversItsFact(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		beforeBoundary    bool
		stable            bool
		pendingWrongFinal bool
		want              *[]record.ModelCalls
	}{
		{name: "final kept before the fact", beforeBoundary: true, want: answered(record.ModelCalls{Model: modelA, Calls: 2})},
		{name: "later final proved stable across the fact", stable: true, want: answered(record.ModelCalls{Model: modelA, Calls: 2})},
		{name: "later final without coverage"},
		{name: "a pending inexact final cannot displace the correlated reply", pendingWrongFinal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := migratedPool(t)
			const issue = "LEGION-208"
			seedAt(t, pool, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: issue, Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
			agent := seedPhaseWorker(t, pool, issue, claim.RoleImplementer, "")
			run := claimRunOf(t, pool, issue, 1, agent)
			records := record.NewStore()
			key := record.LaunchKey{Claim: agent, Generation: 2}
			start := totalsOf(modelA, calls(modelA, 1))
			start.Read = 1
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return records.KeepStartTotals(ctx, tx, run.Ref, record.StartTotals{
					Generation: key.Generation, Live: true, FromZero: 3,
					Read: &record.LaunchRead{Totals: *start, At: time.Now()},
				})
			})
			stableSince := time.Now()
			final := totalsOf(modelA, calls(modelA, 3))
			final.Read = 3
			finalRead := record.LaunchRead{Totals: *final}
			keepFinal := func() {
				if finalRead.At.IsZero() {
					finalRead.At = time.Now()
				}
				seedRecord(t, pool, func(tx pgx.Tx) error {
					if tc.stable {
						finalRead.StableSince = stableSince
					}
					return records.KeepFinal(ctx, tx, key, finalRead, "")
				})
			}
			if tc.beforeBoundary {
				keepFinal()
			}

			engine := testEngine(config.DesignGateRootIssues, nil)
			engine.cfg.Clock = time.Now
			engine.cfg.ReadTotals = func(string, FactAgents) *FactTotals { return nil }
			var deliverEnd func(context.Context, *record.LaunchRead)
			if tc.pendingWrongFinal {
				if _, err := pool.Exec(ctx, `update claims set locator = '{}'::jsonb where token = $1`, agent); err != nil {
					t.Fatal(err)
				}
				engine.cfg.ReadTotals = func(string, FactAgents) *FactTotals {
					return &FactTotals{AfterRead: func(observed record.LaunchKey, deliver func(context.Context, *record.LaunchRead)) {
						if observed != key {
							t.Fatalf("subscribed to %v, want %v", observed, key)
						}
						deliverEnd = deliver
					}}
				}
				engine.cfg.FinalWriteCovers = func(observed record.LaunchKey, boundary time.Time) bool {
					return observed == key && finalRead.FinalCovers(boundary)
				}
			}
			workflowPool := store.NewPool(pool)
			workflowPool.UseProject("LEGION")
			factCtx := engine.ReadFact(ctx, workflowPool, intake.HandoffComplete{Issue: issue, Claim: agent})
			endReadAt := time.Now()
			if tc.pendingWrongFinal {
				finalRead.At = time.Now()
			}
			if !tc.beforeBoundary && !tc.pendingWrongFinal {
				keepFinal()
			}
			if err := store.TransactScoped(factCtx, workflowPool, "commit the ended step", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				ended, err := engine.endRun(ctx, tx, run, StepEnd{Result: ResultPassed, Commit: headOne},
					func(run record.Run) record.StepRecord { return run.Kept })
				if err == nil && !ended {
					return fmt.Errorf("the original run did not end")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			writes := stepWrites(t, pool, issue)
			if len(writes) != 1 || writes[0].ID != run.Kept.ID || !isEnd(writes[0]) {
				t.Fatalf("retained writes = %+v, want one end for step %s", writes, run.Kept.ID)
			}
			if !reflect.DeepEqual(writes[0].Answers, tc.want) {
				t.Fatalf("step %s counted %s, want %s", run.Kept.ID, shownAnswers(writes[0].Answers), shownAnswers(tc.want))
			}
			if tc.pendingWrongFinal {
				keepFinal()
				if err := store.TransactScoped(ctx, workflowPool, "sweep the now-kept inexact final", treelock.Exclusive(), engine.CountLateFinal); err != nil {
					t.Fatal(err)
				}
				if got := stepWrites(t, pool, issue); !reflect.DeepEqual(got, writes) {
					t.Fatalf("the inexact final wrote %+v, want the unchanged end %v", got, writes)
				}
				if deliverEnd == nil {
					t.Fatal("the inexact pending final displaced the correlated end reply")
				}
				exact := totalsOf(modelA, calls(modelA, 2))
				exact.Read = 2
				deliverEnd(ctx, &record.LaunchRead{Totals: *exact, At: endReadAt})
				got := stepWrites(t, pool, issue)
				want := answered(record.ModelCalls{Model: modelA, Calls: 1})
				if len(got) != 2 || got[1].ID != run.Kept.ID || !reflect.DeepEqual(got[1].Answers, want) {
					t.Fatalf("after delivering the correlated reply, writes = %+v, want one amendment with %s", got, shownAnswers(want))
				}
			}
		})
	}
}

func TestLateCountCoversALiveLaunchAwaitingItsFinal(t *testing.T) {
	t.Parallel()
	write := record.StepRecord{ID: "0ff864dd-db8d-5414-a33b-b9edaf2d05bd", Task: "default", Step: 1, Kind: "step",
		Role: "planner", Agent: "legion-legion-legion-208-planner", Generation: 2}
	awaits := []record.AwaitedEnd{{Span: 0, Generation: 2}}
	t.Run("a live launch with a start baseline keeps a late count", func(t *testing.T) {
		spans := []launchSpan{{setModel: modelA, start: totalsOf(modelA, calls(modelA, 1))}}
		count, ok := lateCountOf("LEGION-208", write, spans, awaits, 0, nil)
		if !ok {
			t.Fatal("no late count kept for a live launch awaited on its final totals, want one")
		}
		if !slices.Equal(count.Awaits, awaits) {
			t.Fatalf("the late count awaits %+v, want the live launch at generation 2 %+v", count.Awaits, awaits)
		}
	})
	t.Run("a live launch with no start baseline keeps none", func(t *testing.T) {
		spans := []launchSpan{{setModel: modelA}}
		if _, ok := lateCountOf("LEGION-208", write, spans, awaits, 0, nil); ok {
			t.Fatal("a late count kept for a launch with no start baseline, want none: no final totals could count it")
		}
	})
}

type pendingFinalEnd struct {
	*Engine
	agent claim.Token
}

func (h pendingFinalEnd) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	run, ran, err := h.store.RunOfClaim(ctx, tx, "LEGION-208", 1, h.agent)
	if err != nil || !ran {
		return intake.Result{}, fmt.Errorf("read the run of %s: ran %t, %v", h.agent, ran, err)
	}
	run.StartTotals = &record.StartTotals{
		Generation: 2, Live: true, Read: &record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 1))}, FromZero: 3,
	}
	write := record.StepRecord{ID: "0ff864dd-db8d-5414-a33b-b9edaf2d05bd", Task: "default", Step: 2,
		Kind: "step", Role: "implementer", Agent: string(h.agent), Generation: 1}
	return intake.Result{}, h.writeCounts(ctx, tx, run, 0, &write)
}

// If this test fails because it is brittle, delete it.
func TestAnEndFactKeepsTheLiveFinalMarkedByItsRead(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	agent := seedPhaseWorker(t, pool, "LEGION-208", claim.RoleImplementer, "")
	if _, err := pool.Exec(t.Context(), `update claims set locator = '{}'::jsonb where token = $1`, string(agent)); err != nil {
		t.Fatal(err)
	}
	engine := testEngine(config.DesignGateRootIssues, nil)
	key := record.LaunchKey{Claim: agent, Generation: 2}
	called := false
	engine.cfg.ReadTotals = func(issue string, discover FactAgents) *FactTotals {
		if issue != "LEGION-208" {
			t.Fatalf("sampled issue %q, want LEGION-208", issue)
		}
		agents, err := discover(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		called = slices.Contains(agents, agent)
		return &FactTotals{Snapshot: func() (FactReads, FactPendingFinals) { return nil, FactPendingFinals{key: true} }}
	}
	fact := intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: agent, Reason: "the harness exited"}
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "test", "pending-final-end", fact, pendingFinalEnd{Engine: engine, agent: agent}); err != nil {
		t.Fatalf("apply the end fact: %v", err)
	}
	if !called {
		t.Fatal("ReadFact did not read the step agent")
	}
	var waiting record.LateCount
	if err := pool.QueryRow(t.Context(), `select count from step_late_counts where agent = $1`, string(agent)).Scan(&waiting); err != nil {
		t.Fatalf("read the end's late count: %v", err)
	}
	if len(waiting.Awaits) != 1 || waiting.Awaits[0].Generation != 2 {
		t.Fatalf("the end awaits %v, want only generation 2", waiting.Awaits)
	}
}

func TestAnEndFactAwaitsTheFinalOfALaunchSupersededAfterSampling(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	const issue = "LEGION-208"
	seedAt(t, pool, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: issue, Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	agent := seedPhaseWorker(t, pool, issue, claim.RoleImplementer, "")
	run := claimRunOf(t, pool, issue, 1, agent)
	seedPR(t, pool, record.PullRequest{Issue: issue, Repo: "acme/widgets", Number: 42, Branch: run.Branch,
		State: record.PullRequestOpen, HeadSHA: headOne, CheckedHead: headOne})

	records := record.NewStore()
	launch := func(generation uint64) record.LaunchKey {
		return record.LaunchKey{Claim: agent, Generation: generation}
	}
	read := func(sequence uint64, after time.Duration, counts ...shimwire.ModelCount) record.LaunchRead {
		totals := totalsOf(modelA, counts...)
		totals.Read = sequence
		return record.LaunchRead{Totals: *totals, At: run.StartedAt.Add(after)}
	}
	baseline := read(1, 0, calls(modelA, 1))
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := records.KeepStartTotals(ctx, tx, run.Ref, record.StartTotals{
			Generation: 2, Live: true, Read: &baseline, FromZero: 3,
		}); err != nil {
			return err
		}
		if err := records.KeepRead(ctx, tx, launch(2), baseline); err != nil {
			return err
		}
		if err := records.KeepFinal(ctx, tx, launch(2), read(2, time.Second, calls(modelA, 1)), ""); err != nil {
			return err
		}
		if err := records.KeepLaunch(ctx, tx, launch(3), ""); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update claims set generation = 3, locator = '{}'::jsonb where token = $1`, string(agent))
		return err
	})

	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.Clock = func() time.Time { return run.StartedAt.Add(time.Minute) }
	var snapshot record.LaunchRead
	sampled := false
	var held pgx.Tx
	engine.cfg.ReadTotals = func(_ string, discover FactAgents) *FactTotals {
		agents, err := discover(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if sampled || !slices.Contains(agents, agent) {
			t.Fatalf("fact sampler called again (%t) or missing its worker %s in %v", sampled, agent, agents)
		}
		sampled = true
		seedRecord(t, pool, func(tx pgx.Tx) error {
			current, err := records.AgentLaunchNow(ctx, tx, agent)
			if err != nil {
				return err
			}
			middle := current.At(3)
			if current.Generation != 3 || !current.Live || middle == nil || middle.Newest != nil || middle.Final != nil {
				return fmt.Errorf("at sampling the worker held %+v, want live launch 3 with no kept read or final", current)
			}
			snapshot = read(1, 2*time.Second, calls(modelA, 1))
			if err := records.KeepRead(ctx, tx, launch(3), snapshot); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update claims set generation = 4 where token = $1`, string(agent)); err != nil {
				return err
			}
			return records.KeepFinal(ctx, tx, launch(4), read(1, 3*time.Second), "")
		})
		held, err = pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = held.Rollback(context.Background()) })
		var locked uint64
		if err := held.QueryRow(ctx, `select generation from claim_launches where claim = $1 and generation = 3 for update`, agent).
			Scan(&locked); err != nil || locked != 3 {
			t.Fatalf("hold the model observation's row: generation %d, error %v", locked, err)
		}
		return &FactTotals{Snapshot: func() (FactReads, FactPendingFinals) { return FactReads{launch(3): snapshot}, nil }}
	}
	bootBefore(t, pool, engine)
	applyCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	const id = "superseded-final-end"
	got, err := intake.ApplyFact(applyCtx, testpg.ForProject(pool), "api", id, intake.HandoffComplete{
		Issue: issue, Generation: run.Ref.Generation(), Task: run.Ref.Task().String(), Role: run.Role, Claim: agent,
		Entry: run.Entry.Entry, Commit: headOne, HandoffRecord: "implementation", HandoffVersion: 1,
	}, completion(pool, engine, id), engine, admissionStub{})
	if err != nil {
		t.Fatalf("settle the implementation handoff while the model observation row is locked: %v", err)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	factLeft(t, pool)
	if got.Refusal != nil || got.Duplicate || !sampled {
		t.Fatalf("settle the implementation handoff: result %+v, sampled worker %t", got, sampled)
	}

	stepID := run.Kept.ID
	writes := func() []record.StepRecord {
		return slices.DeleteFunc(stepWrites(t, pool, issue), func(write record.StepRecord) bool {
			return write.ID != stepID
		})
	}
	before := writes()
	if len(before) != 1 || !isEnd(before[0]) {
		t.Fatalf("handoff wrote %+v, want one end of step %s", before, stepID)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		stored, err := records.AgentLaunches(ctx, tx, agent, 2)
		if err != nil {
			return err
		}
		middle := stored.At(3)
		if stored.Generation != 4 || middle == nil || !reflect.DeepEqual(middle.Newest, &snapshot) || middle.Final != nil {
			return fmt.Errorf("after settlement at launch %d, launch 3 is %+v, want current launch 4 and the sampled read without a final",
				stored.Generation, middle)
		}
		return nil
	})
	var waiting record.LateCount
	err = pool.QueryRow(ctx, `select count from step_late_counts where id = $1 and issue = $2 and agent = $3`,
		stepID, issue, string(agent)).Scan(&waiting)
	if err != nil && err != pgx.ErrNoRows {
		t.Fatalf("read the late count of step %s: %v", stepID, err)
	}
	if len(waiting.Awaits) != 1 || waiting.Awaits[0].Generation != 3 {
		t.Errorf("step %s awaits %v after settlement with answers %v, want only generation 3",
			stepID, waiting.Awaits, before[0].Answers)
	}

	if err := store.Transact(ctx, pool, engine.CountLateFinal); err != nil {
		t.Fatalf("count with only launches 2 and 4 finalized: %v", err)
	}
	if got := writes(); len(got) != 1 {
		t.Errorf("finals for launches 2 and 4 left %d writes of step %s while launch 3 was still missing, want only the end",
			len(got), stepID)
	}

	seedRecord(t, pool, func(tx pgx.Tx) error {
		return records.KeepFinal(ctx, tx, launch(3), read(2, 4*time.Second, calls(modelA, 2)), "")
	})
	if err := store.Transact(ctx, pool, engine.CountLateFinal); err != nil {
		t.Fatalf("count the late final of launch 3: %v", err)
	}
	after := writes()
	want := answered(record.ModelCalls{Model: modelA, Calls: 2})
	if len(after) != 2 {
		t.Errorf("after launch 3's two-call final, step %s has %d outbox writes, want its end and a correction", stepID, len(after))
	} else if !reflect.DeepEqual(after[1].Answers, want) {
		t.Errorf("the correction of step %s has answers %v, want %v", stepID, after[1].Answers, want)
	}
	var remaining int
	if err := pool.QueryRow(ctx, `select count(*) from step_late_counts where id = $1`, stepID).Scan(&remaining); err != nil {
		t.Fatalf("read the remaining late counts of step %s: %v", stepID, err)
	}
	if remaining != 0 {
		t.Errorf("step %s has %d late counts after launch 3's final, want none", stepID, remaining)
	}
}
