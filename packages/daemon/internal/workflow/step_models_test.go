package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

const (
	modelA = "stand-in/model-a"
	modelB = "stand-in/model-b"
)

func totalsOf(setModel string, counts ...shimwire.ModelCount) *shimwire.Totals {
	return &shimwire.Totals{Read: 1, SetModel: setModel, Counts: counts}
}

func calls(model string, n uint64) shimwire.ModelCount {
	return shimwire.ModelCount{Model: model, Calls: n}
}

func answered(answers ...record.ModelCalls) *[]record.ModelCalls {
	if answers == nil {
		answers = []record.ModelCalls{}
	}
	return &answers
}

var fromZero = &shimwire.Totals{}

func TestCountStepGivesEachRowsArithmetic(t *testing.T) {
	t.Parallel()
	seventeen := make([]shimwire.ModelCount, 0, 17)
	for i := range 17 {
		seventeen = append(seventeen, calls(fmt.Sprintf("stand-in/m-%02d", i), 1))
	}
	outside := totalsOf(modelA, calls(modelA, 2))
	outside.OutsideForm = 1
	overflowed := totalsOf(modelA, calls(modelA, 2))
	overflowed.Overflowed = true
	unavailable := unavailableAccounting(t)
	for _, tc := range []struct {
		name     string
		spans    []launchSpan
		setModel string
		answers  *[]record.ModelCalls
	}{
		{"one launch from zero makes A 3 and B 1", []launchSpan{{setModel: modelA, start: fromZero, end: totalsOf(modelA, calls(modelA, 3), calls(modelB, 1))}},
			modelA, answered(record.ModelCalls{Model: modelA, Calls: 3}, record.ModelCalls{Model: modelB, Calls: 1})},
		{"A 5 in an earlier step, then A 2", []launchSpan{{setModel: modelA, start: totalsOf(modelA, calls(modelA, 5)), end: totalsOf(modelA, calls(modelA, 7))}},
			modelA, answered(record.ModelCalls{Model: modelA, Calls: 2})},
		{"the first launch's final totals never came", []launchSpan{
			{setModel: modelA, start: totalsOf(modelA, calls(modelA, 5))},
			{setModel: modelA, start: fromZero, end: totalsOf(modelA, calls(modelA, 1))}}, modelA, nil},
		{"the first launch's final totals came", []launchSpan{
			{setModel: modelA, start: totalsOf(modelA, calls(modelA, 5)), end: totalsOf(modelA, calls(modelA, 6))},
			{setModel: modelA, start: fromZero, end: totalsOf(modelA, calls(modelA, 2))}}, modelA, answered(record.ModelCalls{Model: modelA, Calls: 3})},
		{"a model outside the form answered", []launchSpan{{setModel: modelA, start: fromZero, end: outside}}, modelA, nil},
		{"17 models answered", []launchSpan{{setModel: modelA, start: fromZero, end: totalsOf(modelA, seventeen...)}}, modelA, nil},
		{"two launches set to A and to B", []launchSpan{
			{setModel: modelA, start: totalsOf(modelA, calls(modelA, 5)), end: totalsOf(modelA, calls(modelA, 6))},
			{setModel: modelB, start: fromZero, end: totalsOf(modelB, calls(modelB, 1))}}, "", answered(record.ModelCalls{Model: modelA, Calls: 1}, record.ModelCalls{Model: modelB, Calls: 1})},
		{"no call", []launchSpan{{setModel: modelA, start: totalsOf(modelA, calls(modelA, 5)), end: totalsOf(modelA, calls(modelA, 5))}}, modelA, answered()},
		{"relaunched between the read and the start", []launchSpan{{setModel: modelA, end: totalsOf(modelA, calls(modelA, 1))}}, modelA, nil},
		{"two launches set to A give A", []launchSpan{
			{setModel: modelA, start: fromZero, end: totalsOf(modelA)},
			{setModel: modelA, start: fromZero, end: totalsOf(modelA)}}, modelA, answered()},
		{"A and a launch whose set model is not known give none", []launchSpan{
			{setModel: modelA, start: fromZero, end: totalsOf(modelA)},
			{start: fromZero, end: totalsOf("")}}, "", answered()},
		{"no launch is no set model and no call", nil, "", answered()},
		{"a count that fell is not known", []launchSpan{{setModel: modelA, start: totalsOf(modelA, calls(modelA, 5)), end: totalsOf(modelA, calls(modelA, 4))}}, modelA, nil},
		{"a model gone from the end is a count that fell", []launchSpan{{setModel: modelA, start: totalsOf(modelA, calls(modelB, 1)), end: totalsOf(modelA, calls(modelA, 1))}}, modelA, nil},
		{"totals that overflowed are not known", []launchSpan{{setModel: modelA, start: fromZero, end: overflowed}}, modelA, nil},
		{"unavailable final totals cannot be counted", []launchSpan{{start: fromZero, end: &unavailable}}, "", nil},
		{"answers run most calls first, then by model", []launchSpan{{setModel: modelA, start: fromZero, end: totalsOf(modelA, calls(modelB, 2), calls(modelA, 2), calls("stand-in/model-c", 4))}},
			modelA, answered(record.ModelCalls{Model: "stand-in/model-c", Calls: 4}, record.ModelCalls{Model: modelA, Calls: 2}, record.ModelCalls{Model: modelB, Calls: 2})},
		{"a count list naming a model outside the form is not known", []launchSpan{{setModel: modelA, start: fromZero, end: totalsOf(modelA, calls("stand-in/model with space", 1))}},
			modelA, nil},
		{"a set model outside the form is none", []launchSpan{{setModel: "a b", start: fromZero, end: totalsOf("a b")}}, "", answered()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setModel, answers, _ := countStep(tc.spans)
			if setModel != tc.setModel || !reflect.DeepEqual(answers, tc.answers) {
				t.Fatalf("countStep = %q, %s; want %q, %s", setModel, shownAnswers(answers), tc.setModel, shownAnswers(tc.answers))
			}
		})
	}
}

func TestAFactAsksOnlyItsOwnIssuesAgentsForTheirCalls(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	openTree(t, pool)
	parent := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parent,
		Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "V", LastDispatchSeq: 1}, phase.Reviewing)
	want := []claim.Token{
		seedPhaseWorker(t, pool, "LEGION-209", claim.RoleArchitect, ""),
		seedPhaseWorker(t, pool, "LEGION-209", claim.RoleImplementer, ""),
	}
	seedPhaseWorker(t, pool, "LEGION-208", claim.RoleArchitect, "")
	seedPhaseWorker(t, pool, "LEGION-210", claim.RoleArchitect, "")
	if _, err := pool.Exec(t.Context(), `update claims set tree = 'LEGION-208'`); err != nil {
		t.Fatal(err)
	}
	for _, fact := range []intake.Fact{
		intake.DispatchIssue{Key: "LEGION-209", Seq: 2, Type: "issue.updated", Status: "needs_review"},
		intake.ClaimFailed{Issue: "LEGION-209", Role: claim.RoleImplementer, Claim: want[1], Reason: "the harness exited"},
	} {
		var asked []claim.Token
		engine := testEngine(config.DesignGateRootIssues, nil)
		engine.cfg.ReadTotals = func(_ string, discover FactAgents) *FactTotals {
			agents, err := discover(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			asked = append(asked, agents...)
			return nil
		}
		engine.ReadFact(t.Context(), testpg.ForProject(pool), fact)
		if !slices.Equal(asked, want) {
			t.Errorf("%T of LEGION-209 asks %v for their calls, want LEGION-209's own agents alone, %v", fact, asked, want)
		}
	}
}

func unavailableAccounting(t *testing.T) shimwire.Totals {
	t.Helper()
	var totals shimwire.Totals
	if err := json.Unmarshal([]byte(`{"read":0,"counts":null,"outsideForm":0,"overflowed":false,"unavailable":true}`), &totals); err != nil {
		t.Fatal(err)
	}
	return totals
}
func shownAnswers(answers *[]record.ModelCalls) string {
	if answers == nil {
		return "unknown"
	}
	return fmt.Sprintf("%v", *answers)
}

func TestTheLaunchesOfAStepAreItsStartsAndEachLaunchFromZero(t *testing.T) {
	t.Parallel()
	agent := claim.Token("legion-legion-legion-208-implementer")
	read := func(n uint64, counts ...shimwire.ModelCount) *record.LaunchRead {
		totals := totalsOf(modelA, counts...)
		totals.Read = n
		return &record.LaunchRead{Totals: *totals, At: time.Unix(int64(n), 0).UTC()}
	}
	key := func(generation uint64) record.LaunchKey {
		return record.LaunchKey{Claim: agent, Generation: generation}
	}
	for _, tc := range []struct {
		name     string
		began    record.StartTotals
		now      record.AgentLaunches
		starting bool
		reads    FactReads
		want     []launchSpan
		finals   []bool
		awaits   []record.AwaitedEnd
	}{
		{name: "a launch absent at the start counts from zero",
			began:  record.StartTotals{Generation: 0, FromZero: 0},
			now:    record.AgentLaunches{Generation: 1, Live: true, Launches: []record.Launch{{Generation: 1}}},
			reads:  FactReads{key(1): *read(2, calls(modelA, 3))},
			want:   []launchSpan{{setModel: modelA, start: fromZero, end: &read(2, calls(modelA, 3)).Totals}},
			finals: []bool{false}},
		{name: "a live launch's end uses the fact's sample even with a later launch observation",
			began:  record.StartTotals{Generation: 2, Live: true, Read: read(1, calls(modelA, 1)), FromZero: 3},
			now:    record.AgentLaunches{Generation: 2, Live: true, Launches: []record.Launch{{Generation: 2, Newest: read(5, calls(modelA, 4))}}},
			reads:  FactReads{key(2): *read(4, calls(modelA, 3))},
			want:   []launchSpan{{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals, end: &read(4, calls(modelA, 3)).Totals}},
			finals: []bool{false}},
		{name: "a live launch the fact did not read has no end",
			began: record.StartTotals{Generation: 2, Live: true, Read: read(1, calls(modelA, 1)), FromZero: 3},
			now:   record.AgentLaunches{Generation: 2, Live: true, Launches: []record.Launch{{Generation: 2, Newest: read(5, calls(modelA, 4))}}},
			want:  []launchSpan{{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals}}},
		{name: "a live launch the fact did not read ends at the final totals its shim sent",
			began: record.StartTotals{Generation: 2, Live: true, Read: read(1, calls(modelA, 1)), FromZero: 3},
			now: record.AgentLaunches{Generation: 2, Live: true, Launches: []record.Launch{
				{Generation: 2, Newest: read(1, calls(modelA, 1)), Final: read(3, calls(modelA, 2))}}},
			want:   []launchSpan{{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals, end: &read(3, calls(modelA, 2)).Totals}},
			finals: []bool{true}},
		{name: "an ended launch ends at its final totals, and the next counts from zero",
			began: record.StartTotals{Generation: 2, Live: true, Read: read(1, calls(modelA, 1)), FromZero: 3},
			now: record.AgentLaunches{Generation: 3, Live: true, Launches: []record.Launch{
				{Generation: 2, Final: read(3, calls(modelA, 2))}, {Generation: 3}}},
			reads: FactReads{key(3): *read(1, calls(modelA, 1))},
			want: []launchSpan{
				{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals, end: &read(3, calls(modelA, 2)).Totals},
				{setModel: modelA, start: fromZero, end: &read(1, calls(modelA, 1)).Totals}},
			finals: []bool{true, false}},
		{name: "a launch the fact read that ended before its transaction ends at that read",
			began:  record.StartTotals{Generation: 2, Live: true, Read: read(1, calls(modelA, 1)), FromZero: 3},
			now:    record.AgentLaunches{Generation: 2, Launches: []record.Launch{{Generation: 2}}},
			reads:  FactReads{key(2): *read(4, calls(modelA, 3))},
			want:   []launchSpan{{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals, end: &read(4, calls(modelA, 3)).Totals}},
			finals: []bool{false}},
		{name: "a launch the fact read that ended with its final totals kept ends at them",
			began: record.StartTotals{Generation: 2, Live: true, Read: read(1, calls(modelA, 1)), FromZero: 3},
			now: record.AgentLaunches{Generation: 2, Launches: []record.Launch{
				{Generation: 2, Final: read(5, calls(modelA, 4))}}},
			reads:  FactReads{key(2): *read(4, calls(modelA, 3))},
			want:   []launchSpan{{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals, end: &read(5, calls(modelA, 4)).Totals}},
			finals: []bool{true}},
		{name: "a launch that ended with no final totals kept and no read awaits them",
			began: record.StartTotals{Generation: 2, Live: true, Read: read(1, calls(modelA, 1)), FromZero: 3},
			now: record.AgentLaunches{Generation: 3, Live: true, Launches: []record.Launch{
				{Generation: 2}, {Generation: 3}}},
			reads: FactReads{key(3): *read(1, calls(modelA, 1))},
			want: []launchSpan{
				{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals},
				{setModel: modelA, start: fromZero, end: &read(1, calls(modelA, 1)).Totals}},
			finals: []bool{false},
			awaits: []record.AwaitedEnd{{Span: 0, Generation: 2}}},
		{name: "a launch that ended before the step is not the step's",
			began:  record.StartTotals{Generation: 2, FromZero: 3},
			now:    record.AgentLaunches{Generation: 3, Live: true, Launches: []record.Launch{{Generation: 2, Final: read(3)}, {Generation: 3}}},
			reads:  FactReads{key(3): *read(1)},
			want:   []launchSpan{{setModel: modelA, start: fromZero, end: &read(1).Totals}},
			finals: []bool{false}},
		{name: "a launch still starting at the end has no end",
			began:    record.StartTotals{Generation: 0, FromZero: 0},
			now:      record.AgentLaunches{Generation: 1},
			starting: true,
			want:     []launchSpan{{start: fromZero}}},
		{name: "a generation with no row and no launch starting is no launch",
			began: record.StartTotals{Generation: 0, FromZero: 0},
			now:   record.AgentLaunches{Generation: 1}},
		{name: "a launch still starting after one that ended has no end",
			began: record.StartTotals{Generation: 2, Live: true, Read: read(1, calls(modelA, 1)), FromZero: 3},
			now: record.AgentLaunches{Generation: 3, Launches: []record.Launch{
				{Generation: 2, Final: read(3, calls(modelA, 2))}}},
			starting: true,
			want: []launchSpan{
				{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals, end: &read(3, calls(modelA, 2)).Totals},
				{start: fromZero}},
			finals: []bool{true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, used, awaits := stepSpans(agent, tc.began, tc.now, tc.starting, tc.reads, nil, time.Unix(10, 0))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("stepSpans = %+v, want %+v", got, tc.want)
			}
			finals := make([]bool, len(used))
			for i := range used {
				finals[i] = used[i].final
			}
			if !slices.Equal(finals, tc.finals) {
				t.Fatalf("the reads the end used are final totals as %v, want %v", finals, tc.finals)
			}
			if !slices.Equal(awaits, tc.awaits) {
				t.Fatalf("the launches the end awaits final totals of are %+v, want %+v", awaits, tc.awaits)
			}
		})
	}
}

type neededReadStep struct {
	*Engine
	agent    claim.Token
	start    bool
	attempts int
	answers  *[]record.ModelCalls
}

func (h *neededReadStep) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	h.attempts++
	run, ran, err := h.store.RunOfClaim(ctx, tx, "LEGION-208", 1, h.agent)
	if err != nil || !ran {
		return intake.Result{}, fmt.Errorf("read the run of %s: ran %t, %v", h.agent, ran, err)
	}
	if h.start {
		started := h.now()
		return intake.Result{}, h.keepStartTotals(ctx, tx, run.Ref, &record.StepRecord{ID: "0ff864dd-db8d-5414-a33b-b9edaf2d05bd",
			Agent: string(h.agent), StartedAt: &started})
	}
	baseline := totalsOf(modelA, calls(modelA, 1))
	baseline.Read = 1
	run.StartTotals = &record.StartTotals{Generation: 2, Live: true, Read: &record.LaunchRead{Totals: *baseline}, FromZero: 3}
	write := record.StepRecord{ID: "0ff864dd-db8d-5414-a33b-b9edaf2d05bd", Task: "default", Step: 2,
		Kind: "step", Role: "implementer", Agent: string(h.agent), Generation: 1}
	err = h.writeCounts(ctx, tx, run, 0, &write)
	h.answers = write.Answers
	return intake.Result{}, err
}

func TestAStepThatNeedsAStartingAgentsReadLetsTheFactCommit(t *testing.T) {
	t.Parallel()
	boundary := time.Date(2026, 9, 23, 0, 0, 1, 0, time.UTC)
	read := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 3)), At: boundary}
	read.Totals.Read = 2
	for _, tc := range []struct {
		name      string
		live      bool
		start     bool
		readFirst bool
		final     bool
	}{
		{name: "end of the live launch", live: true},
		{name: "end on ReadFirst's context", live: true, readFirst: true},
		{name: "end of a launch no longer live without a final"},
		{name: "start of the live launch", live: true, start: true},
		{name: "end of a launch no longer live with a final", final: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			const issue = "LEGION-208"
			const event = "needs-a-read"
			seedAt(t, pool, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main",
				GitHubRepo: "acme/widgets", Tree: issue, Project: "LEGION", Title: "root",
				Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
			agent := seedPhaseWorker(t, pool, issue, claim.RoleImplementer, "")
			if tc.live {
				if _, err := pool.Exec(t.Context(), `update claims set locator = '{}'::jsonb where token = $1`, string(agent)); err != nil {
					t.Fatal(err)
				}
			}
			engine := testEngine(config.DesignGateRootIssues, nil)
			key := record.LaunchKey{Claim: agent, Generation: 2}
			if tc.final {
				final := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 4)), At: boundary.Add(-time.Second)}
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().KeepFinal(t.Context(), tx, key, final, "")
				})
			}
			project := testpg.ForProject(pool)
			var requested []record.LaunchKey
			var resume func(context.Context, *record.LaunchRead)
			engine.cfg.ReadTotals = func(_ string, _ FactAgents) *FactTotals {
				return &FactTotals{Boundary: boundary, AfterRead: func(got record.LaunchKey, use func(context.Context, *record.LaunchRead)) {
					applied, err := intake.Applied(t.Context(), project, "test", []string{event})
					if err != nil || !applied[event] {
						t.Errorf("the step requested a read before its fact committed: %v, %v", applied, err)
					}
					requested = append(requested, got)
					resume = use
				}}
			}
			step := &neededReadStep{Engine: engine, agent: agent, start: tc.start}
			fact := intake.ClaimFailed{Issue: issue, Role: claim.RoleImplementer, Claim: agent, Reason: "the harness exited"}
			ctx := t.Context()
			if tc.readFirst {
				ctx = intake.ReadFirst(ctx, project, fact, step)
			}
			if _, err := intake.ApplyFact(ctx, project, "test", event, fact, step); err != nil {
				t.Fatal(err)
			}
			if step.attempts != 1 {
				t.Fatalf("the fact ran %d attempts, want one before the totals are available", step.attempts)
			}
			if tc.final {
				if len(requested) != 0 || !reflect.DeepEqual(step.answers, answered(record.ModelCalls{Model: modelA, Calls: 3})) {
					t.Fatalf("the end requested %v and counted %s, want no read and 3 calls from its stored final", requested, shownAnswers(step.answers))
				}
				return
			}
			if !slices.Equal(requested, []record.LaunchKey{key}) {
				t.Fatalf("the step requested reads of %v, want %v", requested, key)
			}
			if !tc.start && step.answers != nil {
				t.Fatalf("the end recorded %s before its agent replied", shownAnswers(step.answers))
			}
			resume(t.Context(), &read)
			if tc.start {
				var run record.Run
				seedRecord(t, pool, func(tx pgx.Tx) error {
					var err error
					run, _, err = record.NewStore().RunOfClaim(t.Context(), tx, issue, 1, agent)
					return err
				})
				if run.StartTotals == nil || run.StartTotals.Read == nil || !reflect.DeepEqual(*run.StartTotals.Read, read) {
					t.Fatalf("the start kept totals %+v, want %+v", run.StartTotals, read)
				}
			}
		})
	}
}

func TestAnEndKeepsALateCountOnlyForMissingFinalTotals(t *testing.T) {
	t.Parallel()
	totals := func(calls uint64) *shimwire.Totals {
		return totalsOf(modelA, shimwire.ModelCount{Model: modelA, Calls: calls})
	}
	write := record.StepRecord{ID: "0ff864dd-db8d-5414-a33b-b9edaf2d05bd", Task: "default", Step: 1, Kind: "step", Role: "planner",
		Type: "plan", Agent: "legion-legion-legion-208-planner", Generation: 1, SetModel: new(modelA), Result: new("passed")}
	awaited := []launchSpan{{setModel: modelA, start: totals(1)}, {setModel: modelA, start: fromZero, end: totals(1)}}
	awaits := []record.AwaitedEnd{{Span: 0, Generation: 2}}
	outside := *totals(2)
	outside.OutsideForm = 1
	overflowed := *totals(2)
	overflowed.Overflowed = true
	known := write
	known.Answers = &[]record.ModelCalls{}
	for _, tc := range []struct {
		name   string
		write  record.StepRecord
		spans  []launchSpan
		awaits []record.AwaitedEnd
		kept   bool
	}{
		{name: "a launch that ended with no final totals", write: write, spans: awaited, awaits: awaits, kept: true},
		{name: "an end that knows its answers", write: known, spans: awaited, awaits: awaits},
		{name: "no launch awaits final totals", write: write, spans: awaited},
		{name: "a launch with no start", write: write, spans: []launchSpan{{setModel: modelA}, awaited[1]}, awaits: awaits},
		{name: "a launch still starting beside the awaited one", write: write,
			spans: []launchSpan{awaited[0], {start: fromZero}}, awaits: awaits},
		{name: "a known launch changed its outside-form count", write: write,
			spans: []launchSpan{awaited[0], {start: fromZero, end: &outside}}, awaits: awaits},
		{name: "a known launch overflowed", write: write,
			spans: []launchSpan{awaited[0], {start: fromZero, end: &overflowed}}, awaits: awaits},
		{name: "a known launch's calls decreased", write: write,
			spans: []launchSpan{awaited[0], {start: totals(2), end: totals(1)}}, awaits: awaits},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count, kept := lateCountOf("LEGION-208", tc.write, tc.spans, tc.awaits, 0, nil)
			if kept != tc.kept {
				t.Fatalf("lateCountOf kept = %t, want %t", kept, tc.kept)
			}
			if !kept {
				return
			}
			identity := record.StepRecord{ID: write.ID, Task: write.Task, Step: write.Step, Kind: write.Kind, Role: write.Role,
				Type: write.Type, Agent: write.Agent, Generation: write.Generation}
			if count.Issue != "LEGION-208" || !reflect.DeepEqual(count.Record, identity) || !count.SetModelWritten ||
				!slices.Equal(count.Awaits, awaits) || len(count.Spans) != 2 || count.Spans[0].End != nil || count.Spans[1].End == nil {
				t.Fatalf("lateCountOf = %+v, want the record's identity alone, the set model written, the awaited span with no end", count)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAStaleLateCountIsDroppedWithALine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logged := &testlog.Buffer{}
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	const agent = "legion-legion-legion-208-planner"
	stale := record.LateCount{Project: "LEGION", Issue: "LEGION-208",
		Record: record.StepRecord{ID: "0ff864dd-db8d-5414-a33b-b9edaf2d05bd", Task: "default", Step: 1, Kind: "step", Role: "planner", Agent: agent, Generation: 1},
		Spans:  []record.CountSpan{{SetModel: modelA, Start: &shimwire.Totals{}}}, Awaits: []record.AwaitedEnd{{Span: 0, Generation: 2}}}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		other := record.LaunchKey{Claim: agent, Generation: 3}
		unavailable := record.LaunchRead{Totals: shimwire.Totals{Unavailable: true}, At: time.Now()}
		if err := records.KeepRead(t.Context(), tx, other, unavailable); err != nil {
			return err
		}
		if err := records.KeepLateCount(t.Context(), tx, stale); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update step_late_counts set kept_at = now() - make_interval(secs => $1)`, record.LateCountKept.Seconds()+1)
		return err
	})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountLateFinal(ctx, tx)
	}); err != nil {
		t.Fatalf("count the final totals: %v", err)
	}
	var lines []map[string]any
	for line := range strings.SplitSeq(logged.String(), "\n") {
		var entry map[string]any
		if line == "" || json.Unmarshal([]byte(line), &entry) != nil || entry["msg"] != LateCountDroppedLine {
			continue
		}
		lines = append(lines, entry)
	}
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["issue"] != stale.Issue ||
		lines[0]["step"] != stale.Record.ID || lines[0]["agent"] != agent || lines[0]["reason"] != "final totals missing" ||
		!reflect.DeepEqual(lines[0]["awaited"], []any{float64(2)}) || lines[0]["bound"] != float64(record.LateCountKept) {
		t.Fatalf("the drop logged %v, want one Warn line naming issue %s, step %s, agent %s, awaited [2] and the bound %s", lines, stale.Issue, stale.Record.ID, agent, record.LateCountKept)
	}
	var kept, written int
	if err := pool.QueryRow(t.Context(), `select (select count(*) from step_late_counts), (select count(*) from outbox where kind = $1)`,
		string(record.OutboxKindStepRecord)).Scan(&kept, &written); err != nil {
		t.Fatalf("read the late counts and the step records: %v", err)
	}
	if kept != 0 || written != 0 {
		t.Fatalf("after the drop %d late counts stay and %d step records are queued, want none of either", kept, written)
	}
}

func lateCountFixture() record.LateCount {
	return record.LateCount{
		Project: "LEGION",
		Issue:   "LEGION-208",
		Record: record.StepRecord{ID: "0ff864dd-db8d-5414-a33b-b9edaf2d05bd", Task: "default", Step: 1,
			Kind: "step", Role: "planner", Agent: "legion-legion-legion-208-planner", Generation: 1},
		Spans: []record.CountSpan{
			{SetModel: modelA, Start: fromZero},
			{SetModel: modelA, Start: fromZero},
		},
		Awaits:      []record.AwaitedEnd{{Span: 0, Generation: 2}, {Span: 1, Generation: 3}},
		EndBoundary: time.Unix(2, 0),
	}
}

func TestADiscardedLiveModelCountHasADiagnostic(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, side string
		sequence   uint64
		kept       bool
	}{
		{name: "start after end", side: "start", sequence: 3},
		{name: "end before start", side: "end", sequence: 1},
		{name: "missing live start", side: "start"},
		{name: "missing live end that cannot use a final", side: "end"},
		{name: "end follows start", side: "end", sequence: 3, kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := migratedPool(t)
			const issue = "LEGION-208"
			seedAt(t, pool, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: issue, Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
			agent := seedPhaseWorker(t, pool, issue, claim.RoleImplementer, "")
			run := claimRunOf(t, pool, issue, 1, agent)
			key := record.LaunchKey{Claim: agent, Generation: 2}
			logged := &testlog.Buffer{}
			engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, &slog.HandlerOptions{Level: slog.LevelWarn})))
			count := record.LateCount{Project: "LEGION", Issue: issue, Record: run.Kept, Starts: run.Ref.Starts(),
				Spans: []record.CountSpan{{SetModel: modelA}}, EndBoundary: run.StartedAt.Add(time.Minute)}
			read := func(sequence uint64) *record.LaunchRead {
				return &record.LaunchRead{Totals: shimwire.Totals{Read: sequence, SetModel: modelA, Counts: []shimwire.ModelCount{calls(modelA, sequence)}},
					At: run.StartedAt.Add(time.Duration(sequence) * time.Second)}
			}
			var reply *record.LaunchRead
			if tc.sequence != 0 {
				reply = read(tc.sequence)
			}
			waitForRead := engine.keepLateEnd
			known := read(2)
			if tc.side == "start" {
				count.StartGeneration, count.EndReadAt = key.Generation, &known.At
				count.Spans[0].End = &known.Totals
				waitForRead = engine.keepLateStart
			} else {
				count.StartReadAt, count.Spans[0].Start = known.At, &known.Totals
				count.AwaitRead = &record.AwaitedEnd{Generation: key.Generation, LiveReadOnly: true}
			}
			seedRecord(t, pool, func(tx pgx.Tx) error { return engine.store.KeepLateCount(ctx, tx, count) })
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				kept, err := waitForRead(ctx, tx, run.Ref, run.Kept.ID, key, reply)
				if err == nil && kept != tc.kept {
					return fmt.Errorf("kept live count = %t, want %t", kept, tc.kept)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var kept bool
			if err := pool.QueryRow(ctx, `select exists(select 1 from step_late_counts where id = $1)`, run.Kept.ID).Scan(&kept); err != nil || kept != tc.kept {
				t.Fatalf("committed late count exists = %t, error %v, want %t", kept, err, tc.kept)
			}
			if tc.kept {
				if logged.String() != "" {
					t.Fatalf("the kept count logged a warning: %s", logged.String())
				}
				return
			}
			var warning struct {
				Level, Issue, Step, Agent, Reason string
			}
			if err := json.Unmarshal([]byte(logged.String()), &warning); err != nil ||
				warning.Level != "WARN" || warning.Issue != issue || warning.Step != run.Kept.ID || warning.Agent != string(agent) || warning.Reason == "" {
				t.Fatalf("the committed drop logged %q, want one warning naming issue %s, step %s, agent %s and the reason", logged.String(), issue, run.Kept.ID, agent)
			}
		})
	}
}

func TestAStaleCountRecoversAfterItsCountTransactionRollsBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logged := &testlog.Buffer{}
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	count := lateCountFixture()
	count.Spans = count.Spans[:1]
	count.Awaits = count.Awaits[:1]
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	final := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 2)), At: count.EndBoundary}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, count); err != nil {
			return err
		}
		return record.NewStore().KeepFinal(t.Context(), tx, key, final, "")
	})
	interrupted := errors.New("interrupt the count transaction")
	err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := engine.CountLateFinal(ctx, tx); err != nil {
			return err
		}
		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatalf("the count transaction returned %v, want the interruption", err)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update step_late_counts set count = jsonb_set(count, '{keptAt}',
			to_jsonb(now() - make_interval(secs => $1)))`, record.LateCountKept.Seconds()+1)
		return err
	})
	err = store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountLateFinal(ctx, tx)
	})
	if err != nil {
		t.Fatalf("reconsider the stale count: %v", err)
	}
	writes := stepWrites(t, pool, count.Issue)
	want := answered(record.ModelCalls{Model: modelA, Calls: 2})
	if len(writes) != 1 || writes[0].ID != count.Record.ID || !reflect.DeepEqual(writes[0].Answers, want) {
		t.Fatalf("writes after recovering the interrupted count = %+v, want one write of %v", writes, want)
	}
	if strings.Contains(logged.String(), LateCountDroppedLine) {
		t.Fatalf("a count with its final totals already kept was logged as dropped: %s", logged.String())
	}
}

func TestCountStoredFinalsWritesAPendingCountFromTheStore(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	final := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 2)), At: count.EndBoundary}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, count); err != nil {
			return err
		}
		return record.NewStore().KeepFinal(t.Context(), tx, key, final, "")
	})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountStoredFinals(ctx, tx)
	}); err != nil {
		t.Fatalf("count the stored finals at boot: %v", err)
	}
	writes := stepWrites(t, pool, count.Issue)
	want := answered(record.ModelCalls{Model: modelA, Calls: 2})
	if len(writes) != 1 || writes[0].ID != count.Record.ID || !reflect.DeepEqual(writes[0].Answers, want) {
		t.Fatalf("writes after the boot pass = %+v, want one write of %v", writes, want)
	}
	var kept int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_late_counts`).Scan(&kept); err != nil {
		t.Fatalf("read the late counts: %v", err)
	}
	if kept != 0 {
		t.Fatalf("after the boot pass %d late counts stay, want none", kept)
	}
}

func TestCountStoredFinalsLeavesACountStillWaiting(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().KeepLateCount(t.Context(), tx, count) })
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountStoredFinals(ctx, tx)
	}); err != nil {
		t.Fatalf("count the stored finals at boot: %v", err)
	}
	if writes := stepWrites(t, pool, count.Issue); len(writes) != 0 {
		t.Fatalf("the boot pass wrote %+v for a count still waiting, want nothing", writes)
	}
	var kept int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_late_counts`).Scan(&kept); err != nil {
		t.Fatalf("read the late counts: %v", err)
	}
	if kept != 1 {
		t.Fatalf("the boot pass left %d late counts, want the one still waiting", kept)
	}
}

func TestALateCountKeepsItsOtherLaunchUntilItsFinalArrives(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().KeepLateCount(t.Context(), tx, count) })
	for generation, callsN := range []uint64{2, 3} {
		key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: uint64(generation + 2)}
		final := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, callsN)), At: count.EndBoundary}
		seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().KeepFinal(t.Context(), tx, key, final, "") })
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return engine.CountLateFinal(ctx, tx)
		}); err != nil {
			t.Fatalf("count launch %d: %v", key.Generation, err)
		}
		writes := stepWrites(t, pool, count.Issue)
		if generation == 0 {
			if len(writes) != 0 {
				t.Fatalf("the first final wrote %+v before the other arrived", writes)
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				var raw []byte
				if err := tx.QueryRow(t.Context(), `select count from step_late_counts where id = $1`, count.Record.ID).Scan(&raw); err != nil {
					return err
				}
				var remaining record.LateCount
				if err := json.Unmarshal(raw, &remaining); err != nil {
					return err
				}
				if len(remaining.Awaits) != 1 || remaining.Awaits[0].Generation != 3 || remaining.Spans[0].End == nil {
					return fmt.Errorf("the re-kept count = %+v, want the first final and the second launch still awaited", remaining)
				}
				return nil
			})
			continue
		}
		want := answered(record.ModelCalls{Model: modelA, Calls: 5})
		if len(writes) != 1 || !reflect.DeepEqual(writes[0].Answers, want) {
			t.Fatalf("the two finals wrote %+v, want one write of %v", writes, want)
		}
	}
}

func TestAnUnavailableFinalEndsTheLateCountWhileAnotherFinalIsMissing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, count); err != nil {
			return err
		}
		return record.NewStore().KeepFinal(t.Context(), tx, key, record.LaunchRead{Totals: unavailableAccounting(t), At: count.EndBoundary}, "")
	})
	if err := store.Transact(t.Context(), pool, engine.CountLateFinal); err != nil {
		t.Fatal(err)
	}
	var kept int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_late_counts where id = $1`, count.Record.ID).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 0 {
		t.Fatalf("the impossible count still waits for another final")
	}
	if writes := stepWrites(t, pool, count.Issue); len(writes) != 0 {
		t.Fatalf("the unavailable accounting wrote step records: %+v", writes)
	}
}

func TestStepRecordDistinguishesUnavailableModelCallsFromMeasuredZero(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, wantAnswers, wantLoggedCounts string
		totals                              shimwire.Totals
	}{
		{"unavailable", "", "null", unavailableAccounting(t)},
		{"measured zero", "[]", "[]", shimwire.Totals{Read: 1, Counts: []shimwire.ModelCount{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := migratedPool(t)
			const issue = "LEGION-208"
			seedAt(t, pool, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: issue, Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
			agent := seedPhaseWorker(t, pool, issue, claim.RoleImplementer, "")
			run := claimRunOf(t, pool, issue, 1, agent)
			run.StartTotals = &record.StartTotals{Generation: 1, FromZero: 2}
			logged := &testlog.Buffer{}
			engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
			engine.cfg.ReadTotals = func(string, FactAgents) *FactTotals { return nil }
			key := record.LaunchKey{Claim: agent, Generation: 2}
			write := record.StepRecord{ID: run.Kept.ID, Agent: string(agent)}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := record.NewStore().KeepFinal(ctx, tx, key, record.LaunchRead{Totals: tc.totals, At: time.Unix(1, 0)}, ""); err != nil {
					return err
				}
				return engine.writeCounts(ctx, tx, run, 0, &write)
			}); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(write)
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatal(err)
			}
			if got := string(payload["answers"]); got != tc.wantAnswers {
				t.Fatalf("step record answers = %q, want %q", got, tc.wantAnswers)
			}
			var observation struct {
				Msg         string          `json:"msg"`
				Counts      json.RawMessage `json:"counts"`
				Unavailable bool            `json:"unavailable"`
			}
			if err := json.Unmarshal([]byte(logged.String()), &observation); err != nil {
				t.Fatal(err)
			}
			if observation.Msg != usedReadLine || string(observation.Counts) != tc.wantLoggedCounts ||
				observation.Unavailable != (tc.wantAnswers == "") {
				t.Fatalf("workflow logged %s for %s accounting", logged.String(), tc.name)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestALateCountUsesTheStoredFinalInsteadOfARepeatedFrame(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logged := &testlog.Buffer{}
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	kept := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 2)), At: count.EndBoundary}
	repeated := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 5)), At: count.EndBoundary}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, count); err != nil {
			return err
		}
		if err := record.NewStore().KeepFinal(t.Context(), tx, key, kept, ""); err != nil {
			return err
		}
		return record.NewStore().KeepFinal(t.Context(), tx, key, repeated, "")
	})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountLateFinal(ctx, tx)
	}); err != nil {
		t.Fatalf("count the repeated frame: %v", err)
	}
	writes := stepWrites(t, pool, count.Issue)
	want := answered(record.ModelCalls{Model: modelA, Calls: 2})
	if len(writes) != 1 || !reflect.DeepEqual(writes[0].Answers, want) {
		t.Fatalf("writes after the repeated frame = %+v, want the stored final's %v", writes, want)
	}
	var used []map[string]any
	for line := range strings.SplitSeq(logged.String(), "\n") {
		var entry map[string]any
		if line != "" && json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == usedReadLine {
			used = append(used, entry)
		}
	}
	if len(used) != 1 || used[0]["step"] != count.Record.ID || used[0]["generation"] != float64(2) || used[0]["final"] != true {
		t.Fatalf("the final used logged %v, want one final-read line for step %s and generation 2", used, count.Record.ID)
	}
}

func TestALateCountUsesTheFinalsSetModel(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	final := record.LaunchRead{Totals: *totalsOf(modelB, calls(modelB, 2)), At: count.EndBoundary}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, count); err != nil {
			return err
		}
		return record.NewStore().KeepFinal(t.Context(), tx, key, final, "")
	})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountLateFinal(ctx, tx)
	}); err != nil {
		t.Fatalf("count the final: %v", err)
	}
	writes := stepWrites(t, pool, count.Issue)
	if len(writes) != 1 || writes[0].SetModel == nil || *writes[0].SetModel != modelB {
		t.Fatalf("writes after the final = %+v, want its set model %s", writes, modelB)
	}
}

func TestACountPassRecoversAnUnrelatedStoredFinal(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	final := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 2)), At: count.EndBoundary}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, count); err != nil {
			return err
		}
		return record.NewStore().KeepFinal(t.Context(), tx, key, final, "")
	})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountLateFinal(ctx, tx)
	}); err != nil {
		t.Fatalf("run an unrelated count pass: %v", err)
	}
	writes := stepWrites(t, pool, count.Issue)
	want := answered(record.ModelCalls{Model: modelA, Calls: 2})
	if len(writes) != 1 || writes[0].ID != count.Record.ID || !reflect.DeepEqual(writes[0].Answers, want) {
		t.Fatalf("writes after the count pass = %+v, want one write of %v", writes, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAStartOfALateCountDropsAndReportsAnEarlierStaleCount(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logged := &testlog.Buffer{}
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	engine.cfg.ReadTotals = func(string, FactAgents) *FactTotals { return nil }
	stale := lateCountFixture()
	stale.Spans, stale.Awaits = stale.Spans[:1], stale.Awaits[:1]
	seedAt(t, pool, record.Issue{Key: stale.Issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: stale.Issue, Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, phase.Planning)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, stale); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update step_late_counts set count = jsonb_set(count, '{keptAt}',
			to_jsonb(now() - make_interval(secs => $1)))`, record.LateCountKept.Seconds()+1)
		return err
	})
	write := record.StepRecord{ID: "25f62afd-6a38-5b4e-b39c-d02c62e3eac4", Task: "default", Step: 2,
		Kind: "step", Role: "planner", Agent: stale.Record.Agent, Generation: 1}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		run, ran, err := record.NewStore().RunOfClaim(ctx, tx, stale.Issue, 1, claim.Token(stale.Record.Agent))
		if err != nil || !ran {
			return fmt.Errorf("read the run of %s: ran %t, %v", stale.Record.Agent, ran, err)
		}
		run.StartTotals = &record.StartTotals{Generation: 2, Live: true,
			Read: &record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 1))}, FromZero: 3}
		return engine.writeCounts(ctx, tx, run, 3, &write)
	}); err != nil {
		t.Fatalf("write the step end: %v", err)
	}
	if !strings.Contains(logged.String(), stale.Record.ID) || !strings.Contains(logged.String(), LateCountDroppedLine) {
		t.Fatalf("the end logged %s, want a warning for the earlier stale count", logged.String())
	}
	var old, current int
	if err := pool.QueryRow(t.Context(), `select count(*) filter (where id = $1), count(*) filter (where id = $2) from step_late_counts`,
		stale.Record.ID, write.ID).Scan(&old, &current); err != nil {
		t.Fatal(err)
	}
	if old != 0 || current != 1 {
		t.Fatalf("after the end, stale=%d current=%d; want 0 and 1", old, current)
	}
}
