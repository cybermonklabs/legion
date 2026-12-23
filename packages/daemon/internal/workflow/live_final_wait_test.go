package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A launch still live at a step's end, whose read the fact could not reach, is awaited only where
// the read marked its final totals as on the way (FactPendingFinals): its shim closed during the
// read and its final totals' write can still be under way, so a late count ends it once they land.
// A live launch with no such mark is not awaited, because a later read of it would count calls the
// launch made after the step's end. One whose final totals are already kept ends at them, mark or
// no mark. The mark names the live launch by its own key, so a mark for another launch awaits
// nothing.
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
	// began is the start's own live launch at generation 2, whose read the start kept. The launch
	// is still live at the end, so its generation now is the start's.
	began := record.StartTotals{Generation: 2, Live: true, Read: read(1, calls(modelA, 1)), FromZero: 3}
	liveNoEnd := record.AgentLaunches{Generation: 2, Live: true, Launches: []record.Launch{{Generation: 2}}}
	liveFinalKept := record.AgentLaunches{Generation: 2, Live: true, Launches: []record.Launch{
		{Generation: 2, Final: read(3, calls(modelA, 2))}}}
	// noStartBegan is the same live launch, but the start kept no read of it, so its span has no
	// start baseline.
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
			spans, used, awaits := stepSpans(agent, tc.began, tc.now, false, FactReads{}, tc.pending)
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

// The end of a run keeps a late count for a live launch awaited on its final totals, as it does for
// one that ended: the run knows a start baseline for the launch but not its end, which only the
// awaited final totals bring (CountLateFinal ends it then). A live launch with no start baseline
// keeps no late count, since no final totals could complete a run whose launch it cannot count.
func TestLateCountCoversALiveLaunchAwaitingItsFinal(t *testing.T) {
	t.Parallel()
	write := record.StepRecord{ID: "0ff864dd-db8d-5414-a33b-b9edaf2d05bd", Task: "default", Step: 1, Kind: "step",
		Role: "planner", Agent: "legion-legion-legion-208-planner", Generation: 2}
	awaits := []record.AwaitedEnd{{Span: 0, Generation: 2}}
	t.Run("a live launch with a start baseline keeps a late count", func(t *testing.T) {
		spans := []launchSpan{{setModel: modelA, start: totalsOf(modelA, calls(modelA, 1))}}
		count, ok := lateCountOf("LEGION-208", write, spans, awaits)
		if !ok {
			t.Fatal("no late count kept for a live launch awaited on its final totals, want one")
		}
		if !slices.Equal(count.Awaits, awaits) {
			t.Fatalf("the late count awaits %+v, want the live launch at generation 2 %+v", count.Awaits, awaits)
		}
	})
	t.Run("a live launch with no start baseline keeps none", func(t *testing.T) {
		spans := []launchSpan{{setModel: modelA}}
		if _, ok := lateCountOf("LEGION-208", write, spans, awaits); ok {
			t.Fatal("a late count kept for a launch with no start baseline, want none: no final totals could count it")
		}
	})
}

// pendingFinalEnd applies a fact by ending a step through the engine's real count writer. Embedding
// Engine gives intake the same ReadFact implementation the daemon uses before the transaction. The
// run it ends is the agent's run the store holds, with the start totals its start kept.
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
// An end fact carries the live launch marked by ReadTotals through ReadFact into writeCounts.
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
	engine.cfg.ReadTotals = func(_ context.Context, agents []claim.Token) (FactReads, FactPendingFinals) {
		called = slices.Contains(agents, agent)
		return nil, FactPendingFinals{key: true}
	}
	fact := intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: agent, Reason: "the harness exited"}
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "test", "pending-final-end", fact, pendingFinalEnd{Engine: engine, agent: agent}); err != nil {
		t.Fatalf("apply the end fact: %v", err)
	}
	if !called {
		t.Fatal("ReadFact did not read the step agent")
	}
	var awaited []int64
	if err := pool.QueryRow(t.Context(), `select awaits from step_late_counts where agent = $1`, string(agent)).Scan(&awaited); err != nil {
		t.Fatalf("read the end's late count: %v", err)
	}
	if !slices.Equal(awaited, []int64{2}) {
		t.Fatalf("the end awaits generations %v, want [2]", awaited)
	}
}
