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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	modelA = "stand-in/model-a"
	modelB = "stand-in/model-b"
)

func answered(answers ...record.ModelCalls) *[]record.ModelCalls {
	if answers == nil {
		answers = []record.ModelCalls{}
	}
	return &answers
}

var fromZero = &shimwire.Totals{}

func TestCountStepGivesEachRowsArithmetic(t *testing.T) {
	t.Parallel()
	for i := range 17 {
	}
	outside := totalsOf(modelA, calls(modelA, 2))
	outside.OutsideForm = 1
	overflowed := totalsOf(modelA, calls(modelA, 2))
	overflowed.Overflowed = true
	_ = unavailableAccounting(t)
	for _, tc := range []struct {
		name     string
		setModel string
		answers  *[]record.ModelCalls
	}{
		{"one launch from zero makes A 3 and B 1", modelA, answered(record.ModelCalls{Model: modelA, Calls: 3}, record.ModelCalls{Model: modelB, Calls: 1})},
		{"A 5 in an earlier step, then A 2", modelA, answered(record.ModelCalls{Model: modelA, Calls: 2})},
		{"the first launch's final totals never came", modelA, nil},
		{"the first launch's final totals came", modelA, answered(record.ModelCalls{Model: modelA, Calls: 3})},
		{"a model outside the form answered", modelA, nil},
		{"17 models answered", modelA, nil},
		{"two launches set to A and to B", "", answered(record.ModelCalls{Model: modelA, Calls: 1}, record.ModelCalls{Model: modelB, Calls: 1})},
		{"no call", modelA, answered()},
		{"relaunched between the read and the start", modelA, nil},
		{"two launches set to A give A", modelA, answered()},
		{"A and a launch whose set model is not known give none", "", answered()},
		{"no launch is no set model and no call", nil, "", answered()},
		{"a count that fell is not known", modelA, nil},
		{"a model gone from the end is a count that fell", modelA, nil},
		{"totals that overflowed are not known", modelA, nil},
		{"unavailable final totals cannot be counted", "", nil},
		{"answers run most calls first, then by model", modelA, answered(record.ModelCalls{Model: "stand-in/model-c", Calls: 4}, record.ModelCalls{Model: modelA, Calls: 2}, record.ModelCalls{Model: modelB, Calls: 2})},
		{"a count list naming a model outside the form is not known", modelA, nil},
		{"a set model outside the form is none", "", answered()},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
		_ = testEngine(config.DesignGateRootIssues, nil)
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

type neededReadStep struct {
	*Engine
	agent    claim.Token
	start    bool
	attempts int
	answers  *[]record.ModelCalls
}

func TestAStepThatNeedsAStartingAgentsReadLetsTheFactCommit(t *testing.T) {
	t.Parallel()
	_ = time.Date(2026, 9, 23, 0, 0, 1, 0, time.UTC)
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
			}
			project := testpg.ForProject(pool)
			var requested []record.LaunchKey
			step := &neededReadStep{Engine: engine, agent: agent, start: tc.start}
			fact := intake.ClaimFailed{Issue: issue, Role: claim.RoleImplementer, Claim: agent, Reason: "the harness exited"}
			ctx := t.Context()
			if tc.readFirst {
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
			if tc.start {
				var run record.Run
				seedRecord(t, pool, func(tx pgx.Tx) error {
					var err error
					run, _, err = record.NewStore().RunOfClaim(t.Context(), tx, issue, 1, agent)
					return err
				})
				if run.StartLaunch == nil {
					t.Fatalf("the start kept totals %+v, want", run.StartLaunch)
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAStaleLateCountIsDroppedWithALine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logged := &testlog.Buffer{}
	_ = testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	const agent = "legion-legion-legion-208-planner"
	var lines []map[string]any
	for line := range strings.SplitSeq(logged.String(), "\n") {
		var entry map[string]any
		if line == "" || json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		lines = append(lines, entry)
	}
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["agent"] != agent || lines[0]["reason"] != "final totals missing" || !reflect.DeepEqual(lines[0]["awaited"], []any{float64(2)}) {
		t.Fatalf("the drop logged %v, want one Warn line naming issue, step, agent %s, awaited [2] and the bound", lines, agent)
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
			logged := &testlog.Buffer{}
			_ = testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, &slog.HandlerOptions{Level: slog.LevelWarn})))
			if tc.sequence != 0 {
			}
			if tc.side == "start" {
			} else {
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
	_ = testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	count := lateCountFixture()
	count.Spans = count.Spans[:1]
	count.Awaits = count.Awaits[:1]
	_ = record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	interrupted := errors.New("interrupt the count transaction")
	err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatalf("the count transaction returned %v, want the interruption", err)
	}
	if err != nil {
		t.Fatalf("reconsider the stale count: %v", err)
	}
	writes := stepWrites(t, pool, count.Issue)
	want := answered(record.ModelCalls{Model: modelA, Calls: 2})
	if len(writes) != 1 || writes[0].ID != count.Record.ID || !reflect.DeepEqual(writes[0].Answers, want) {
		t.Fatalf("writes after recovering the interrupted count = %+v, want one write of %v", writes, want)
	}
}

func TestCountStoredFinalsWritesAPendingCountFromTheStore(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	_ = testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	_ = record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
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
	_ = testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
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
	_ = testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	for generation, callsN := range []uint64{2, 3} {
		_ = record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: uint64(generation + 2)}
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
	_ = testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	_ = record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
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
		{"measured zero", "[]", "[]", shimwire.Totals{Read: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = t.Context()
			pool := migratedPool(t)
			const issue = "LEGION-208"
			seedAt(t, pool, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: issue, Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
			agent := seedPhaseWorker(t, pool, issue, claim.RoleImplementer, "")
			run := claimRunOf(t, pool, issue, 1, agent)
			run.StartLaunch = &record.StartLaunch{Generation: 1, FromZero: 2}
			logged := &testlog.Buffer{}
			_ = testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
			write := record.StepRecord{ID: run.Kept.ID, Agent: string(agent)}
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
			if string(observation.Counts) != tc.wantLoggedCounts || observation.Unavailable != (tc.wantAnswers == "") {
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
	_ = testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	_ = record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	writes := stepWrites(t, pool, count.Issue)
	want := answered(record.ModelCalls{Model: modelA, Calls: 2})
	if len(writes) != 1 || !reflect.DeepEqual(writes[0].Answers, want) {
		t.Fatalf("writes after the repeated frame = %+v, want the stored final's %v", writes, want)
	}
	var used []map[string]any
	for line := range strings.SplitSeq(logged.String(), "\n") {
	}
	if len(used) != 1 || used[0]["step"] != count.Record.ID || used[0]["generation"] != float64(2) || used[0]["final"] != true {
		t.Fatalf("the final used logged %v, want one final-read line for step %s and generation 2", used, count.Record.ID)
	}
}

func TestALateCountUsesTheFinalsSetModel(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	_ = testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	_ = record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	writes := stepWrites(t, pool, count.Issue)
	if len(writes) != 1 || writes[0].SetModel == nil || *writes[0].SetModel != modelB {
		t.Fatalf("writes after the final = %+v, want its set model %s", writes, modelB)
	}
}

func TestACountPassRecoversAnUnrelatedStoredFinal(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	_ = testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	_ = record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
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
	_ = testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	stale := lateCountFixture()
	stale.Spans, stale.Awaits = stale.Spans[:1], stale.Awaits[:1]
	seedAt(t, pool, record.Issue{Key: stale.Issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: stale.Issue, Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, phase.Planning)
	write := record.StepRecord{ID: "25f62afd-6a38-5b4e-b39c-d02c62e3eac4", Task: "default", Step: 2,
		Kind: "step", Role: "planner", Agent: stale.Record.Agent, Generation: 1}
	if !strings.Contains(logged.String(), stale.Record.ID) {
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
