package workflow_test

import (
	"math"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
)

const codecSeed = 6532

// codecGen draws values of the workflow types from a fixed seed. The first draws of each primitive
// walk its edges in order, so the values of every type hold each edge its fields can take.
type codecGen struct {
	r                  *rand.Rand
	nums, texts, lists int
}

var codecInt64Edges = []int64{0, 1, -1, 127, 128, math.MaxInt64, math.MinInt64}

// A count of 128 or more takes two varint bytes, and one of 16384 or more three.
var codecStringEdges = []string{"", "a", "step", "LEG-7/tester", "é", "日本語", "#1", strings.Repeat("x", 127),
	strings.Repeat("é", 64), strings.Repeat("日本", 50), strings.Repeat("ü", 8200)}

func (g *codecGen) num() int64 {
	if g.nums < len(codecInt64Edges) {
		g.nums++
		return codecInt64Edges[g.nums-1]
	}
	if g.r.IntN(2) == 0 {
		return codecInt64Edges[g.r.IntN(len(codecInt64Edges))]
	}
	return int64(g.r.Uint64())
}

func (g *codecGen) text() string {
	if g.texts < len(codecStringEdges) {
		g.texts++
		return codecStringEdges[g.texts-1]
	}
	return codecStringEdges[g.r.IntN(len(codecStringEdges))]
}

func (g *codecGen) flag() bool { return g.r.IntN(2) == 0 }

// codecList draws nil first and an empty list second: the two encode the same.
func codecList[T any](g *codecGen, some func(*codecGen) T) []T {
	shape := g.r.IntN(5)
	if g.lists < 2 {
		shape = g.lists
	}
	g.lists++
	switch shape {
	case 0:
		return nil
	case 1:
		return []T{}
	}
	xs := make([]T, shape-1)
	for i := range xs {
		xs[i] = some(g)
	}
	return xs
}

func (g *codecGen) state() workflow.State {
	return workflow.State{Issue: g.text(), Tree: g.text(), Generation: g.num(), Owner: g.text(), Lingers: g.flag(),
		MergerOwed: g.flag(), Attests: g.flag(), PullRequest: g.pullRequest(), MovedAt: core.Time(g.num()),
		Tasks: codecList(g, (*codecGen).task), Runs: codecList(g, (*codecGen).run),
		Rows: codecList(g, (*codecGen).row), Applied: codecList(g, (*codecGen).applied),
		Owed: codecList(g, (*codecGen).owed), LastEffect: core.EffectID(g.num())}
}

func (g *codecGen) pullRequest() workflow.PullRequest {
	return workflow.PullRequest{State: g.text(), Head: g.text()}
}

func (g *codecGen) task() workflow.Task {
	return workflow.Task{ID: g.text(), Line: codecList(g, (*codecGen).lineStep), At: g.num(),
		State: workflow.TaskState(g.text()), StoppedReason: g.text(), Pass: g.num()}
}

func (g *codecGen) lineStep() workflow.LineStep {
	return workflow.LineStep{Phase: workflow.Phase(g.text()), Role: g.text(), Claim: g.text(), Implements: g.flag()}
}

func (g *codecGen) run() workflow.Run {
	return workflow.Run{Task: g.text(), Place: g.num(), Role: g.text(), Claim: g.text(), Entry: g.num(),
		MovedBack: g.flag(), Given: g.flag()}
}

func (g *codecGen) row() workflow.Row {
	return workflow.Row{Task: g.text(), Place: g.num(), Role: g.text(), Claim: g.text(), Commit: g.text(),
		Verdict: g.text(), Summary: g.text(), Record: g.text(), Version: g.num(), Report: g.text(),
		Session: g.text(), Completed: core.Time(g.num()), FailedTasks: codecList(g, (*codecGen).text),
		Decision: g.text(), DecisionHead: g.text(), Rating: g.num(), Reason: g.text()}
}

func (g *codecGen) applied() workflow.Applied {
	return workflow.Applied{Key: g.text(), Report: g.text()}
}

func (g *codecGen) owed() workflow.Owed {
	return workflow.Owed{Effect: core.EffectID(g.num()), Claim: g.text(), Task: g.text(), Place: g.num(),
		Role: g.text(), Entry: g.num()}
}

func (g *codecGen) event() workflow.Event {
	return workflow.Event{Kind: workflow.EventKind(g.text()), At: core.Time(g.num()), Report: g.report(),
		Effect: core.EffectID(g.num()), Point: g.workPoint()}
}

func (g *codecGen) workPoint() workflow.WorkPoint {
	return workflow.WorkPoint{Kind: g.text(), Subject: g.text(), Episode: g.num()}
}

func (g *codecGen) report() workflow.Report {
	return workflow.Report{Key: g.text(), Claim: g.text(), Role: g.text(), Task: g.text(), Generation: g.num(),
		Serving: g.num(), Entry: g.num(), Commit: g.text(), Verdict: g.text(), Summary: g.text(),
		ReturnTo: g.num(), FailedTasks: codecList(g, (*codecGen).text), Body: g.text(),
		Write: workflow.Write(g.text()), Record: g.text(), Version: g.num(), Session: g.text(),
		GitHubUnread: g.flag(), Rating: g.num(), Reason: g.text(), MustRate: g.flag()}
}

func (g *codecGen) effect() workflow.Effect {
	return workflow.Effect{ID: core.EffectID(g.num()), Kind: workflow.EffectKind(g.text()), Owe: g.owe(),
		Notice: g.notice(), Refuse: g.refusal(),
		Open: core.Open{Kind: g.text(), Subject: g.text(), Episode: g.num(), Owner: g.text(),
			WorkLimit: core.Bound(g.text()), Until: core.Time(g.num())},
		Close: core.Close{Kind: g.text(), Subject: g.text(), Episode: g.num(), Outcome: g.text()},
		Moot:  core.Moot{Kind: g.text(), Subject: g.text(), Episode: g.num(), By: g.text()}}
}

func (g *codecGen) owe() workflow.Owe {
	return workflow.Owe{Claim: g.text(), Role: g.text(), Task: g.text(), Place: g.num(),
		Phase: workflow.Phase(g.text()), Entry: g.num(), MovedBack: g.flag(), Report: g.handoff()}
}

func (g *codecGen) handoff() workflow.Handoff {
	return workflow.Handoff{Word: g.text(), Version: g.num(), Role: g.text(), Session: g.text(), Head: g.text(),
		Verdict: g.text(), Summary: g.text(), Body: g.text()}
}

func (g *codecGen) notice() workflow.Notice {
	return workflow.Notice{To: g.text(), Kind: g.text(), Task: g.text(), Place: g.num(), Why: g.text(),
		Role: g.text(), Phase: workflow.Phase(g.text()), Summary: g.text(), Verdict: g.text()}
}

func (g *codecGen) refusal() workflow.Refusal {
	return workflow.Refusal{Status: g.num(), Code: g.text(), Words: g.text()}
}

// codecValues is the zero value and then values drawn from the fixed seed.
func codecValues[T any](some func(*codecGen) T) []T {
	g := &codecGen{r: rand.New(rand.NewPCG(codecSeed, 0))}
	values := make([]T, 200)
	for i := 1; i < len(values); i++ {
		values[i] = some(g)
	}
	return values
}

func codecRoundTrip[T any](kind uint32, some func(*codecGen) T, put func(*leancodec.Writer, T),
	get func(*leancodec.Reader) T, mark func(int64, T) T) func() error {
	return func() error { return leancodec.RoundTrip(leancopy.Copy, kind, codecValues(some), put, get, mark) }
}

func TestCodecAgreesWithLean(t *testing.T) {
	t.Parallel()
	if !leanlink.Available {
		t.Skip("built without the tags leancopy and cgo: no Lean copy is linked")
	}
	for _, c := range []struct {
		name  string
		check func() error
	}{
		{"State", codecRoundTrip(leancopy.KindState, (*codecGen).state, leancopy.PutState, leancopy.GetState,
			leancopy.MarkState)},
		{"PullRequest", codecRoundTrip(leancopy.KindPullRequest, (*codecGen).pullRequest, leancopy.PutPullRequest,
			leancopy.GetPullRequest, leancopy.MarkPullRequest)},
		{"Task", codecRoundTrip(leancopy.KindTask, (*codecGen).task, leancopy.PutTask, leancopy.GetTask,
			leancopy.MarkTask)},
		{"LineStep", codecRoundTrip(leancopy.KindLineStep, (*codecGen).lineStep, leancopy.PutLineStep,
			leancopy.GetLineStep, leancopy.MarkLineStep)},
		{"Run", codecRoundTrip(leancopy.KindRun, (*codecGen).run, leancopy.PutRun, leancopy.GetRun, leancopy.MarkRun)},
		{"Row", codecRoundTrip(leancopy.KindRow, (*codecGen).row, leancopy.PutRow, leancopy.GetRow, leancopy.MarkRow)},
		{"Applied", codecRoundTrip(leancopy.KindApplied, (*codecGen).applied, leancopy.PutApplied,
			leancopy.GetApplied, leancopy.MarkApplied)},
		{"Owed", codecRoundTrip(leancopy.KindOwed, (*codecGen).owed, leancopy.PutOwed, leancopy.GetOwed,
			leancopy.MarkOwed)},
		{"Event", codecRoundTrip(leancopy.KindEvent, (*codecGen).event, leancopy.PutEvent, leancopy.GetEvent,
			leancopy.MarkEvent)},
		{"Report", codecRoundTrip(leancopy.KindReport, (*codecGen).report, leancopy.PutReport, leancopy.GetReport,
			leancopy.MarkReport)},
		{"Effect", codecRoundTrip(leancopy.KindEffect, (*codecGen).effect, leancopy.PutEffect, leancopy.GetEffect,
			leancopy.MarkEffect)},
		{"Owe", codecRoundTrip(leancopy.KindOwe, (*codecGen).owe, leancopy.PutOwe, leancopy.GetOwe, leancopy.MarkOwe)},
		{"Handoff", codecRoundTrip(leancopy.KindHandoff, (*codecGen).handoff, leancopy.PutHandoff,
			leancopy.GetHandoff, leancopy.MarkHandoff)},
		{"Notice", codecRoundTrip(leancopy.KindNotice, (*codecGen).notice, leancopy.PutNotice, leancopy.GetNotice,
			leancopy.MarkNotice)},
		{"Refusal", codecRoundTrip(leancopy.KindRefusal, (*codecGen).refusal, leancopy.PutRefusal,
			leancopy.GetRefusal, leancopy.MarkRefusal)},
		{"WorkPoint", codecRoundTrip(leancopy.KindWorkPoint, (*codecGen).workPoint, leancopy.PutWorkPoint,
			leancopy.GetWorkPoint, leancopy.MarkWorkPoint)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if err := c.check(); err != nil {
				t.Error(err)
			}
		})
	}
	t.Run("Load", func(t *testing.T) {
		t.Parallel()
		for i, s := range codecValues((*codecGen).state) {
			b := leancopy.EncodeState(s)
			h, err := leancopy.Copy.Load(b)
			if err != nil {
				t.Fatalf("state %d, %+v: %v", i, s, err)
			}
			h.Close()
			if h, err := leancopy.Copy.Load(append(b, 0)); err == nil {
				h.Close()
				t.Fatalf("the copy loaded state %d with a byte after it", i)
			}
		}
	})
}

// A Go writer and reader of State that agree with each other and swap Issue and Tree: only the
// marks tell them from the copy, and the round trip names the first value.
func TestCodecAgreesWithLean_PlantedFault(t *testing.T) {
	t.Parallel()
	if !leanlink.Available {
		t.Skip("built without the tags leancopy and cgo: no Lean copy is linked")
	}
	put := func(w *leancodec.Writer, s workflow.State) {
		s.Issue, s.Tree = s.Tree, s.Issue
		leancopy.PutState(w, s)
	}
	get := func(r *leancodec.Reader) workflow.State {
		s := leancopy.GetState(r)
		s.Issue, s.Tree = s.Tree, s.Issue
		return s
	}
	states := []workflow.State{{Issue: "LEG-7", Tree: "LEG-1", Generation: 2}}
	err := leancodec.RoundTrip(leancopy.Copy, leancopy.KindState, states, put, get, leancopy.MarkState)
	if err == nil {
		t.Fatal("the round trip passed a State writer and reader that swap Issue and Tree")
	}
	if want := "value 0 of type 0"; !strings.Contains(err.Error(), want) ||
		!strings.Contains(err.Error(), "Issue:LEG-7#3") {
		t.Fatalf("the round trip failed as %q, want it to name %q and the swapped field", err, want)
	}
}

func TestCodecReadsTheStepItWrites(t *testing.T) {
	t.Parallel()
	state := workflow.State{Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Tasks: []workflow.Task{{ID: "T1",
		Line:  []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: "LEG-7/tester"}},
		State: workflow.TaskRunning}}, LastEffect: 10}
	effects := []workflow.Effect{
		{ID: 9, Kind: workflow.EffectOweTask, Owe: workflow.Owe{Claim: "LEG-7/tester", Role: workflow.Tester,
			Task: "T1", Phase: workflow.Testing}},
		{ID: 10, Kind: workflow.EffectClose, Close: core.Close{Kind: workflow.ObligationStep, Subject: "LEG-7",
			Episode: 8, Outcome: workflow.OutcomeAdvanced}},
	}
	b := leancopy.EncodeStep(state, effects)
	gotState, gotEffects, err := leancopy.DecodeStep(b)
	if err != nil || !reflect.DeepEqual(gotState, state) || !reflect.DeepEqual(gotEffects, effects) {
		t.Fatalf("DecodeStep answered %+v, %+v, %v; want %+v, %+v", gotState, gotEffects, err, state, effects)
	}
	if _, _, err := leancopy.DecodeStep(b[:len(b)-1]); err == nil {
		t.Error("DecodeStep read a step whose last byte is missing")
	}
	if _, _, err := leancopy.DecodeStep(append(b, 0)); err == nil {
		t.Error("DecodeStep read a step with a byte after it")
	}
}
