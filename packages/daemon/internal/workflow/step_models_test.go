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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	modelA = "stand-in/model-a"
	modelB = "stand-in/model-b"
)

// totalsOf is what a shim counted of one launch: its set model, and each model with its calls.
func totalsOf(setModel string, counts ...shimwire.ModelCount) *shimwire.Totals {
	return &shimwire.Totals{Read: 1, SetModel: setModel, Counts: counts}
}

// calls is model with n calls, in the shim's count list.
func calls(model string, n uint64) shimwire.ModelCount {
	return shimwire.ModelCount{Model: model, Calls: n}
}

// answered is the answers of a record, each a model and its calls.
func answered(answers ...record.ModelCalls) *[]record.ModelCalls {
	if answers == nil {
		answers = []record.ModelCalls{}
	}
	return &answers
}

// fromZero is the start of a launch that began during the step.
var fromZero = &shimwire.Totals{}

// Each case of a step's calls is a set of launch spans, and countStep gives its set model and its
// answers. A start or an end not known, a name outside the form, or 17 models leave the counts
// unknown. Two set models name none. A step with no call knows an empty list.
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
		{"A 5 before and A 8 at the end of the same launch make A 3", []launchSpan{{setModel: modelA, start: totalsOf(modelA, calls(modelA, 5)), end: totalsOf(modelA, calls(modelA, 8))}},
			modelA, answered(record.ModelCalls{Model: modelA, Calls: 3})},
		{"the first launch's final totals never came", []launchSpan{
			{setModel: modelA, start: totalsOf(modelA, calls(modelA, 5))},
			{setModel: modelA, start: fromZero, end: totalsOf(modelA, calls(modelA, 1))}}, modelA, nil},
		{"the first launch's final totals came", []launchSpan{
			{setModel: modelA, start: totalsOf(modelA, calls(modelA, 5)), end: totalsOf(modelA, calls(modelA, 6))},
			{setModel: modelA, start: fromZero, end: totalsOf(modelA, calls(modelA, 2))}}, modelA, answered(record.ModelCalls{Model: modelA, Calls: 3})},
		{"a launch with a start and no end is not known", []launchSpan{{setModel: modelA, start: totalsOf(modelA, calls(modelA, 5))}}, modelA, nil},
		{"a model outside the form answered", []launchSpan{{setModel: modelA, start: fromZero, end: outside}}, modelA, nil},
		{"17 models answered", []launchSpan{{setModel: modelA, start: fromZero, end: totalsOf(modelA, seventeen...)}}, modelA, nil},
		{"two launches set to A and to B", []launchSpan{
			{setModel: modelA, start: totalsOf(modelA, calls(modelA, 5)), end: totalsOf(modelA, calls(modelA, 6))},
			{setModel: modelB, start: fromZero, end: totalsOf(modelB, calls(modelB, 1))}}, "", answered(record.ModelCalls{Model: modelA, Calls: 1}, record.ModelCalls{Model: modelB, Calls: 1})},
		{"no call", []launchSpan{{setModel: modelA, start: totalsOf(modelA, calls(modelA, 5)), end: totalsOf(modelA, calls(modelA, 5))}}, modelA, answered()},
		{"relaunched between the read and the start", []launchSpan{{setModel: modelA, end: totalsOf(modelA, calls(modelA, 1))}}, modelA, nil},
		{"a step from A 1 to A 3 holds A 2", []launchSpan{{setModel: modelA, start: totalsOf(modelA, calls(modelA, 1)), end: totalsOf(modelA, calls(modelA, 3))}},
			modelA, answered(record.ModelCalls{Model: modelA, Calls: 2})},
		{"the next step, from that end at A 3 to A 4, gives A 1", []launchSpan{{setModel: modelA, start: totalsOf(modelA, calls(modelA, 3)), end: totalsOf(modelA, calls(modelA, 4))}},
			modelA, answered(record.ModelCalls{Model: modelA, Calls: 1})},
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
		{"answers run most calls first, then by model", []launchSpan{{setModel: modelA, start: fromZero, end: totalsOf(modelA, calls(modelB, 2), calls(modelA, 2), calls("stand-in/model-c", 4))}},
			modelA, answered(record.ModelCalls{Model: "stand-in/model-c", Calls: 4}, record.ModelCalls{Model: modelA, Calls: 2}, record.ModelCalls{Model: modelB, Calls: 2})},
		{"a count list naming a model outside the form is not known", []launchSpan{{setModel: modelA, start: fromZero, end: totalsOf(modelA, calls("stand-in/model with space", 1))}},
			modelA, nil},
		{"a set model outside the form is none", []launchSpan{{setModel: "a b", start: fromZero, end: totalsOf("a b")}}, "", answered()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setModel, answers := countStep(tc.spans)
			if setModel != tc.setModel || !reflect.DeepEqual(answers, tc.answers) {
				t.Fatalf("countStep = %q, %s; want %q, %s", setModel, shownAnswers(answers), tc.setModel, shownAnswers(tc.answers))
			}
		})
	}
}

// A fact of a pull request names the issue its handlers apply it to, and reads that issue's
// agents. Its pull request is found under a renamed repository's other name too. A pull request
// whose issue is on another repository names no issue, since the fact applies to none.
func TestAFactOfAPullRequestNamesTheIssueItsHandlersApplyItTo(t *testing.T) {
	t.Parallel()
	issueOf := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, fact intake.Fact) string {
		t.Helper()
		var issues []string
		seedRecord(t, pool, func(tx pgx.Tx) error {
			var err error
			issues, err = engine.factIssues(context.Background(), tx, fact)
			return err
		})
		if len(issues) == 0 {
			return ""
		}
		return issues[0]
	}
	t.Run("a pull request recorded under a renamed repository's old name", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedRenamedTree(t, pool, "sjawhar/legion")
		engine := renamedEngine(renamedLegion)
		for _, fact := range []intake.Fact{
			intake.PullRequestReview{Repo: "cybermonklabs/legion", Number: 42},
			intake.PullRequestMergeStateUnread{Repo: "cybermonklabs/legion", Number: 42, HeadSHA: headOne},
			intake.Push{Repo: "cybermonklabs/legion", Branch: "legion/LEGION-209"},
		} {
			if got := issueOf(t, pool, engine, fact); got != "LEGION-209" {
				t.Fatalf("%T naming cybermonklabs/legion names issue %q, want LEGION-209, whose pull request is recorded on sjawhar/legion", fact, got)
			}
		}
	})
	t.Run("a pull request whose issue is on another repository", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		openTree(t, pool)
		parent := "LEGION-208"
		seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parent,
			Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "V", LastDispatchSeq: 1})
		seedPR(t, pool, record.PullRequest{Issue: "LEGION-209", Repo: "acme/other", Number: 42, Branch: "legion/LEGION-209", HeadSHA: "head",
			HeadUpdatedAt: time.Date(2026, 10, 16, 11, 0, 0, 0, time.UTC), Failing: []string{}, Generation: 1, State: record.PullRequestOpen})
		engine := testEngine(config.DesignGateRootIssues, nil)
		for _, fact := range []intake.Fact{
			intake.PullRequestReview{Repo: "acme/other", Number: 42},
			intake.PullRequestMergeStateUnread{Repo: "acme/other", Number: 42, HeadSHA: "head"},
			intake.Push{Repo: "acme/other", Branch: "legion/LEGION-209"},
		} {
			if got := issueOf(t, pool, engine, fact); got != "" {
				t.Fatalf("%T naming acme/other names issue %q, want none: the issue is on acme/widgets, so the fact applies to no issue", fact, got)
			}
		}
	})
}

// shownAnswers is answers as a test failure names them: unknown for nil, else each model and its
// calls. So an empty list and nil read apart.
func shownAnswers(answers *[]record.ModelCalls) string {
	if answers == nil {
		return "unknown"
	}
	return fmt.Sprintf("%v", *answers)
}

// A step's launches are the start's live launch, and each launch from the first that counts from
// zero (record.StartTotals.FromZero) to the claim's generation now. A launch still starting is one
// too. A launch absent at the start, whose row the store wrote only after it, counts from zero. A
// live launch's end is the fact's read, or the newer read a committed fact kept. A live launch the
// fact did not read ends at its final totals where its shim sent them before it closed. An ended
// launch's end is its final totals, and one the fact read while it was live, whose final totals
// are not kept yet, ends at that read. One with neither has no end, and the end awaits its final
// totals. A launch still starting at the end has no end. finals says, for each read the end used,
// whether it is final totals.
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
		// awaits is each launch the end awaits final totals of: ended, with none kept and no read.
		awaits []record.AwaitedEnd
	}{
		{name: "a launch absent at the start counts from zero",
			began:  record.StartTotals{Generation: 0, FromZero: 0},
			now:    record.AgentLaunches{Generation: 1, Live: true, Launches: []record.Launch{{Generation: 1}}},
			reads:  FactReads{key(1): *read(2, calls(modelA, 3))},
			want:   []launchSpan{{setModel: modelA, start: fromZero, end: &read(2, calls(modelA, 3)).Totals}},
			finals: []bool{false}},
		{name: "a live launch's end is the newer kept read",
			began:  record.StartTotals{Generation: 2, Live: true, Read: read(1, calls(modelA, 1)), FromZero: 3},
			now:    record.AgentLaunches{Generation: 2, Live: true, Launches: []record.Launch{{Generation: 2, Newest: read(5, calls(modelA, 4))}}},
			reads:  FactReads{key(2): *read(4, calls(modelA, 3))},
			want:   []launchSpan{{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals, end: &read(5, calls(modelA, 4)).Totals}},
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
			got, used, awaits := stepSpans(agent, tc.began, tc.now, tc.starting, tc.reads)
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

// An end keeps a late count only where its answers are not known because launches that ended have
// no final totals kept yet: not where it knows the answers, nor where a launch with no start or one
// still starting leaves them unknown whatever final totals come. The count names the record's
// identity alone, and whether the end wrote the set model.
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
			count, kept := lateCountOf("LEGION-208", tc.write, tc.spans, tc.awaits)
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

// A late count still waiting past record.LateCountKept is dropped the next time final totals are
// counted (CountLateFinal), even those it awaited, with one Warn line naming its issue, its step,
// its agent, the generations it awaited and the bound. Nothing is written onto its record, which
// keeps saying that it does not know its calls.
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
		if err := record.NewStore().KeepLateCount(t.Context(), tx, stale); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update step_late_counts set kept_at = now() - make_interval(secs => $1)`, record.LateCountKept.Seconds()+1)
		return err
	})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountLateFinal(ctx, tx, record.LaunchKey{Claim: agent, Generation: 2}, record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 3))})
	}); err != nil {
		t.Fatalf("count the final totals: %v", err)
	}
	var lines []map[string]any
	for line := range strings.SplitSeq(logged.String(), "\n") {
		var entry map[string]any
		if line == "" || json.Unmarshal([]byte(line), &entry) != nil || entry["msg"] != "workflow: a step's late count is dropped, the final totals it awaited are still missing, so its record does not know its calls" {
			continue
		}
		lines = append(lines, entry)
	}
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["issue"] != stale.Issue ||
		lines[0]["step"] != stale.Record.ID || lines[0]["agent"] != agent ||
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
		Awaits: []record.AwaitedEnd{{Span: 0, Generation: 2}, {Span: 1, Generation: 3}},
	}
}

// A failed count transaction must not discard already-committed final totals at the age bound.
func TestAStaleCountRecoversAfterItsCountTransactionRollsBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logged := &testlog.Buffer{}
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	count := lateCountFixture()
	count.Spans = count.Spans[:1]
	count.Awaits = count.Awaits[:1]
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	final := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 2))}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, count); err != nil {
			return err
		}
		return record.NewStore().KeepFinal(t.Context(), tx, key, final, "")
	})
	interrupted := errors.New("interrupt the count transaction")
	err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := engine.CountLateFinal(ctx, tx, key, final); err != nil {
			return err
		}
		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatalf("the count transaction returned %v, want the interruption", err)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update step_late_counts set kept_at = now() - make_interval(secs => $1)`, record.LateCountKept.Seconds()+1)
		return err
	})
	err = store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountLateFinal(ctx, tx, record.LaunchKey{Claim: "another-claim", Generation: 1}, final)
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

// A count whose final totals were kept while nothing counted them is written at the daemon's next
// start (CountStoredFinals), without a later final of its agent to trigger the count.
func TestCountStoredFinalsWritesAPendingCountFromTheStore(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	final := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 2))}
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

// A boot pass leaves a count whose final totals are not yet kept untouched.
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

// A run awaiting two launches is kept after the first and written once after the second.
func TestALateCountKeepsItsOtherLaunchUntilItsFinalArrives(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().KeepLateCount(t.Context(), tx, count) })
	for generation, callsN := range []uint64{2, 3} {
		key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: uint64(generation + 2)}
		final := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, callsN))}
		seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().KeepFinal(t.Context(), tx, key, final, "") })
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return engine.CountLateFinal(ctx, tx, key, final)
		}); err != nil {
			t.Fatalf("count launch %d: %v", key.Generation, err)
		}
		writes := stepWrites(t, pool, count.Issue)
		if generation == 0 {
			if len(writes) != 0 {
				t.Fatalf("the first final wrote %+v before the other arrived", writes)
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				remaining, err := record.NewStore().LateCountsAwaiting(t.Context(), tx, record.LaunchKey{Claim: key.Claim, Generation: 3})
				if err != nil {
					return err
				}
				if len(remaining) != 1 || len(remaining[0].Awaits) != 1 || remaining[0].Spans[0].End == nil {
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

// A final committed while an end holds the fact lock is counted after the end commits its row.
func TestALateFinalWaitsForTheEndingFactsLock(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	final := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 2))}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := intake.SerializeFacts(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	if err := record.NewStore().KeepLateCount(t.Context(), tx, count); err != nil {
		t.Fatal(err)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().KeepFinal(t.Context(), tx, key, final, "")
	})
	pid := make(chan int32, 1)
	result := make(chan error, 1)
	go func() {
		result <- store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			var id int32
			if err := tx.QueryRow(ctx, "select pg_backend_pid()").Scan(&id); err != nil {
				return err
			}
			pid <- id
			if err := intake.SerializeFacts(ctx, tx); err != nil {
				return err
			}
			return engine.CountLateFinal(ctx, tx, key, final)
		})
	}()
	id := testwait.Receive(t, "the late count's transaction", pid)
	if !testwait.Holds(5*time.Second, 10*time.Millisecond, func() bool {
		var waiting bool
		err := pool.QueryRow(t.Context(), `select exists(select 1 from pg_locks where pid = $1 and locktype = 'advisory' and not granted)`, id).Scan(&waiting)
		return err == nil && waiting
	}) {
		t.Fatal("the late count did not wait for the ending fact's advisory lock")
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the ending fact: %v", err)
	}
	if err := testwait.Receive(t, "the late count after the end committed", result); err != nil {
		t.Fatal(err)
	}
	writes := stepWrites(t, pool, count.Issue)
	want := answered(record.ModelCalls{Model: modelA, Calls: 2})
	if len(writes) != 1 || !reflect.DeepEqual(writes[0].Answers, want) {
		t.Fatalf("writes after the fact lock = %+v, want one write of %v", writes, want)
	}
}

// When only one final was kept, the stale-drop line names only the launch still lacking totals.
func TestAStaleCountReportsOnlyTheFinalTotalsStillMissing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logged := &testlog.Buffer{}
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	count := lateCountFixture()
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	final := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 2))}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, count); err != nil {
			return err
		}
		if err := record.NewStore().KeepFinal(t.Context(), tx, key, final, ""); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update step_late_counts set kept_at = now() - make_interval(secs => $1)`, record.LateCountKept.Seconds()+1)
		return err
	})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountLateFinal(ctx, tx, record.LaunchKey{Claim: "another-claim", Generation: 1}, final)
	}); err != nil {
		t.Fatalf("reconsider the stale count: %v", err)
	}
	var lines []map[string]any
	for line := range strings.SplitSeq(logged.String(), "\n") {
		var entry map[string]any
		if line != "" && json.Unmarshal([]byte(line), &entry) == nil && entry["issue"] == count.Issue && entry["level"] == "WARN" {
			lines = append(lines, entry)
		}
	}
	if len(lines) != 1 || lines[0]["msg"] != "workflow: a step's late count is dropped, the final totals it awaited are still missing, so its record does not know its calls" || !reflect.DeepEqual(lines[0]["awaited"], []any{float64(3)}) {
		t.Fatalf("the stale count logged %v, want one warning naming only generation 3, whose final was not kept", lines)
	}
	if writes := stepWrites(t, pool, count.Issue); len(writes) != 0 {
		t.Fatalf("the partially recovered count wrote %+v, want no known answers", writes)
	}
}

// A repeated frame cannot replace the first final totals the store kept.
func TestALateCountUsesTheStoredFinalInsteadOfARepeatedFrame(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logged := &testlog.Buffer{}
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	kept := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 2))}
	repeated := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 5))}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, count); err != nil {
			return err
		}
		return record.NewStore().KeepFinal(t.Context(), tx, key, kept, "")
	})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountLateFinal(ctx, tx, key, repeated)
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

// A final's set model takes precedence over the start's, as it does at an ordinary end.
func TestALateCountUsesTheFinalsSetModel(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	final := record.LaunchRead{Totals: *totalsOf(modelB, calls(modelB, 2))}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, count); err != nil {
			return err
		}
		return record.NewStore().KeepFinal(t.Context(), tx, key, final, "")
	})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountLateFinal(ctx, tx, key, final)
	}); err != nil {
		t.Fatalf("count the final: %v", err)
	}
	writes := stepWrites(t, pool, count.Issue)
	if len(writes) != 1 || writes[0].SetModel == nil || *writes[0].SetModel != modelB {
		t.Fatalf("writes after the final = %+v, want its set model %s", writes, modelB)
	}
}

// A final that cannot be counted must not make the pending count disappear without a reason.
func TestAnUncountableLateFinalIsNotDroppedSilently(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logged := &testlog.Buffer{}
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	final := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 2))}
	final.Totals.OutsideForm = 1
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, count); err != nil {
			return err
		}
		return record.NewStore().KeepFinal(t.Context(), tx, key, final, "")
	})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountLateFinal(ctx, tx, key, final)
	}); err != nil {
		t.Fatalf("count the final: %v", err)
	}
	if !strings.Contains(logged.String(), "its kept totals cannot be counted") ||
		!strings.Contains(logged.String(), `"reason":"outside-form calls changed"`) ||
		!strings.Contains(logged.String(), count.Issue) || !strings.Contains(logged.String(), count.Record.ID) {
		t.Fatalf("the uncountable final logged %s, want a warning naming the reason, issue and step", logged.String())
	}
	if writes := stepWrites(t, pool, count.Issue); len(writes) != 0 {
		t.Fatalf("the uncountable final wrote %+v, want no known answers", writes)
	}
}

// A count pass also recovers another launch whose final committed but whose count transaction failed.
func TestACountPassRecoversAnUnrelatedStoredFinal(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	final := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 2))}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, count); err != nil {
			return err
		}
		return record.NewStore().KeepFinal(t.Context(), tx, key, final, "")
	})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountLateFinal(ctx, tx, record.LaunchKey{Claim: "another-claim", Generation: 1}, final)
	}); err != nil {
		t.Fatalf("run an unrelated count pass: %v", err)
	}
	writes := stepWrites(t, pool, count.Issue)
	want := answered(record.ModelCalls{Model: modelA, Calls: 2})
	if len(writes) != 1 || writes[0].ID != count.Record.ID || !reflect.DeepEqual(writes[0].Answers, want) {
		t.Fatalf("writes after the count pass = %+v, want one write of %v", writes, want)
	}
}

// A step end that keeps a late count also reports and removes this project's stale counts.
func TestAStartOfALateCountDropsAndReportsAnEarlierStaleCount(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logged := &testlog.Buffer{}
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	engine.cfg.ReadTotals = func(context.Context, []claim.Token) (FactReads, FactPendingFinals) { return nil, nil }
	stale := lateCountFixture()
	stale.Spans, stale.Awaits = stale.Spans[:1], stale.Awaits[:1]
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, stale); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update step_late_counts set kept_at = now() - make_interval(secs => $1)`, record.LateCountKept.Seconds()+1)
		return err
	})
	start := record.StepStart{
		Agent: stale.Record.Agent,
		StartTotals: &record.StartTotals{Generation: 2, Live: true,
			Read: &record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 1))}, FromZero: 3},
	}
	write := record.StepRecord{ID: "25f62afd-6a38-5b4e-b39c-d02c62e3eac4", Task: "default", Step: 2,
		Kind: "step", Role: "planner", Agent: start.Agent, Generation: 1}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.writeCounts(ctx, tx, stale.Issue, record.StepPlace{Task: "default", Kind: "step", Place: 2}, start, 3, &write)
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

// A stale count with all finals kept still reports why answers cannot be counted.
func TestAStaleCountWithUncountableStoredFinalIsReported(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logged := &testlog.Buffer{}
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	count := lateCountFixture()
	count.Spans, count.Awaits = count.Spans[:1], count.Awaits[:1]
	key := record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: 2}
	final := record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 2))}
	final.Totals.OutsideForm = 1
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().KeepLateCount(t.Context(), tx, count); err != nil {
			return err
		}
		if err := record.NewStore().KeepFinal(t.Context(), tx, key, final, ""); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update step_late_counts set kept_at = now() - make_interval(secs => $1)`, record.LateCountKept.Seconds()+1)
		return err
	})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CountLateFinal(ctx, tx, record.LaunchKey{Claim: "another-claim", Generation: 1}, final)
	}); err != nil {
		t.Fatalf("reconsider the stale count: %v", err)
	}
	if !strings.Contains(logged.String(), "its kept totals cannot be counted") ||
		!strings.Contains(logged.String(), `"reason":"outside-form calls changed"`) ||
		!strings.Contains(logged.String(), count.Issue) || !strings.Contains(logged.String(), count.Record.ID) {
		t.Fatalf("the uncountable stale final logged %s, want a warning naming the reason, issue and step", logged.String())
	}
	if writes := stepWrites(t, pool, count.Issue); len(writes) != 0 {
		t.Fatalf("the uncountable stale final wrote %+v, want no known answers", writes)
	}
}

// A failed count reports the condition that made its answers unknown.
func TestCountFailureReasonNamesTheUncountableTotals(t *testing.T) {
	t.Parallel()
	start := totalsOf(modelA, calls(modelA, 2))
	smaller := totalsOf(modelA, calls(modelA, 1))
	overflow := *totalsOf(modelA, calls(modelA, 3))
	overflow.Overflowed = true
	outside := *totalsOf(modelA, calls(modelA, 3))
	outside.OutsideForm = 1
	for _, tc := range []struct {
		name, want string
		span       launchSpan
	}{
		{name: "missing start", span: launchSpan{end: smaller}, want: "start totals missing"},
		{name: "missing end", span: launchSpan{start: start}, want: "end totals missing"},
		{name: "overflow", span: launchSpan{start: start, end: &overflow}, want: "final totals overflowed"},
		{name: "outside form", span: launchSpan{start: start, end: &outside}, want: "outside-form calls changed"},
		{name: "decreased", span: launchSpan{start: start, end: smaller}, want: "model call counts decreased"},
		{name: "model disappeared", span: launchSpan{start: start, end: totalsOf(modelB)}, want: "model call counts decreased"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spans := []launchSpan{tc.span}
			if _, answers := countStep(spans); answers != nil {
				t.Fatalf("countStep returned %v, want unknown answers", answers)
			}
			if got := countFailureReason(spans); got != tc.want {
				t.Fatalf("countFailureReason = %q, want %q", got, tc.want)
			}
		})
	}
}
