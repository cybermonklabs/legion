package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/compact"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/filetool"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
)

type testCompactionMethod struct {
	name compact.Name
	run  func() int
}

func (m testCompactionMethod) Name() compact.Name                   { return m.name }
func (testCompactionMethod) Available(compact.Input) (bool, string) { return true, "" }
func (m testCompactionMethod) Run(context.Context, compact.Input) (compact.Result, error) {
	return compact.Result{TokensAfter: m.run()}, nil
}

func testedCompactionMethods() compact.Runner {
	shake, soft := compact.NewShake(reqctx.ShakeOptions{}), compact.NewSoft()
	return compact.Runner{Methods: map[compact.Name]compact.Method{shake.Name(): shake, soft.Name(): soft}}
}

func testCompactionInput(s *session, at int, coversTo int64, routes []modelcall.Route) compact.Input {
	in := s.methodOptions(at, s.imageEstimate(), routes)
	in.Source, in.CoversTo, in.Threshold = s.window.ForCompaction(), coversTo, at
	client := s.client()
	in.Summarize = s.summarizer(routes, &client)
	in.Estimate = func(compact.Name, compact.Result) (int, error) { return 0, nil }
	return in
}

func testRunMethod(ctx context.Context, s *session, method event.Method, at int, coversTo int64, routes []modelcall.Route) (compact.Result, error) {
	in := testCompactionInput(s, at, coversTo, routes)
	m := testedCompactionMethods().Methods[compact.Name(method)]
	if ok, why := m.Available(in); !ok {
		return compact.Result{}, fmt.Errorf("%s", why)
	}
	return m.Run(ctx, in)
}

// The parts of a compaction tested here run with no database: a session built in the test, as
// TestAnAutomaticCompactionShrinksTheRequestOrWritesNothing builds one.

// partsWindow is a window a test fills event by event, opened with a short system prompt.
type partsWindow struct {
	t    *testing.T
	head event.WindowHead
	w    reqctx.Window
	seq  int64
}

func newPartsWindow(t *testing.T) *partsWindow {
	t.Helper()
	p := &partsWindow{t: t, head: reqctx.WindowHead(reqctx.Head{Role: "You code."}, nil)}
	p.w = reqctx.Window{Checkpoint: &event.Checkpoint{WindowHead: &p.head}}
	return p
}

func (p *partsWindow) add(kind event.Kind, author event.Author, body any) int64 {
	p.t.Helper()
	ev, err := event.New(kind, author, body)
	if err != nil {
		p.t.Fatal(err)
	}
	p.seq++
	ev.Seq = p.seq
	p.w.Append(ev)
	return p.seq
}

func (p *partsWindow) input(text string) int64 {
	return p.add(event.KindInput, event.AuthorGateway, event.Input{DeliveryID: fmt.Sprint("d", p.seq+1), Source: event.SourceACP,
		Wake: true, Items: []event.Item{event.Text(event.RoleUser, text)}})
}

func (p *partsWindow) reply(requestSeq int64, usage event.Usage, items ...event.Item) int64 {
	return p.add(event.KindModelReply, event.AuthorDriver, event.ModelReply{Provider: "anthropic",
		API: string(agentloop.AnthropicMessages), Model: "m1", Items: items, RequestSeq: requestSeq, Usage: usage})
}

func assistant(text string) event.Item {
	return event.Item{Type: event.ItemMessage, Role: event.RoleAssistant, Content: event.Parts{{Type: "output_text", Text: text}}}
}

// exchanges adds n exchanges of words words each way, each reply answering the request that held
// its input.
func (p *partsWindow) exchanges(n, words int) {
	for i := range n {
		in := p.input(fmt.Sprintf("Step %d: ", i) + strings.Repeat("word ", words))
		p.reply(in, event.Usage{}, assistant(strings.Repeat("done ", words)))
	}
}

func partsRoute(id string, window int) modelcall.Route {
	return modelcall.Route{Model: agentloop.Model{ID: id}, Entry: agentdef.ModelEntry{ContextWindow: window}}
}

func partsSession(cfg Config, w reqctx.Window, routes ...modelcall.Route) *session {
	if cfg.OutputTokens == 0 {
		cfg.OutputTokens = DefaultOutputTokens
	}
	if cfg.ModelTime == 0 {
		cfg.ModelTime = DefaultModelTime
	}
	// A summary's request marks the session's lease (summarizer); a bare lease of no driver takes it.
	return &session{d: &Driver{cfg: cfg}, window: w, routes: routes, lease: &lease{r: &renewer{}}}
}

func requestChars(req agentloop.CallRequest) int {
	n := len(req.System)
	for _, msgs := range [][]agentloop.Message{req.History, req.Input} {
		for _, m := range msgs {
			for _, b := range m.Blocks {
				n += len(b.Text)
				for _, piece := range b.Pieces {
					n += len(piece)
				}
			}
		}
	}
	return n
}

func hasSummary(items []event.Item) bool {
	for _, item := range items {
		if item.ID == reqctx.SummaryItem("").ID {
			return true
		}
	}
	return false
}

// A summary is sized for the routes it calls, not the session's: a compaction whose summary may
// call only the small route of a [big, small] session (as A42's recovery passes the routes the
// provider did not refuse) writes its summary on the small route, as the same route does for a
// session of its own.
func TestASummaryIsSizedForTheRoutesItCalls(t *testing.T) {
	big, small := partsRoute("big", 200000), partsRoute("small", 16000)
	for _, c := range []struct {
		name          string
		routes        []modelcall.Route
		summaryRoutes []modelcall.Route
	}{
		{"small session", []modelcall.Route{small}, nil},
		{"small summary route of a big session", []modelcall.Route{big, small}, []modelcall.Route{small}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newPartsWindow(t)
			p.exchanges(6, 1500)
			var calls atomic.Int32
			var models []string
			cfg := Config{Model: func(_ context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
				calls.Add(1)
				models = append(models, req.Model.ID)
				return say("The coder worked through six steps."), nil
			}}
			s := partsSession(cfg, p.w, c.routes...)
			result, err := testRunMethod(context.Background(), s, event.MethodSoft, int(16000*windowShare), p.seq-1, c.summaryRoutes)
			items := result.WindowItems
			if err != nil || !hasSummary(items) || calls.Load() == 0 {
				t.Fatalf("soft answered %d items, summary %t, err %v, after %d summary calls; want a summary", len(items), hasSummary(items), err, calls.Load())
			}
			for _, m := range models {
				if m != "small" {
					t.Errorf("a summary request went to %q; want only the small route", m)
				}
			}
		})
	}
}

// The driver's shake keeps the output of a read of a skill's file, as Oh My Pi's shake keeps skill
// reads, and clears the read of another file beside it.
func TestTheDriversShakeKeepsTheReadOfASkillsFile(t *testing.T) {
	const skill = "/skills/review/SKILL.md"
	p := newPartsWindow(t)
	in := p.input("Review main.go.")
	calls := map[string]string{"c1": skill, "c2": "main.go"}
	var reply []event.Item
	for _, id := range []string{"c1", "c2"} {
		args, _ := json.Marshal(map[string]string{"path": calls[id]})
		reply = append(reply, event.Item{Type: event.ItemFunctionCall, CallID: id, Name: filetool.Read, Arguments: string(args)})
	}
	p.reply(in, event.Usage{}, reply...)
	for _, id := range []string{"c1", "c2"} {
		args, _ := json.Marshal(map[string]string{"path": calls[id]})
		p.add(event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{CallID: id, Name: filetool.Read, Args: args,
			Placement: event.PlacementExecutor})
	}
	for _, id := range []string{"c1", "c2"} {
		p.add(event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: id, Status: event.StatusOK,
			Result: event.CallToolResult{Content: []event.Content{{Type: "text", Text: strings.Repeat("x", 3000)}}}})
	}
	s := partsSession(Config{}, p.w, partsRoute("m1", 200000))
	s.reqHead = reqctx.Head{Role: "You code.", Skills: []agentdef.Skill{{Name: "review", Path: skill}}}
	result, err := testRunMethod(context.Background(), s, event.MethodShake, 0, p.seq, nil)
	items := result.WindowItems
	if err != nil {
		t.Fatal(err)
	}
	outputs := map[string]string{}
	for _, item := range items {
		if item.Type == event.ItemFunctionCallOutput {
			for _, part := range item.Output {
				outputs[item.CallID] += part.Text
			}
		}
	}
	if outputs["c1"] != strings.Repeat("x", 3000) {
		t.Errorf("the read of the skill's file became %.80q; want it intact", outputs["c1"])
	}
	if !strings.Contains(outputs["c2"], "was cleared at a compaction") {
		t.Errorf("the read of main.go became %.80q; want the shake's placeholder", outputs["c2"])
	}
}

// A method's result settles a compaction only inside the recovery band, 80% of the compaction
// size, as Oh My Pi's auto-shake falls back above it: a shake leaving the request at 90% of the
// size is a candidate and soft runs; at 70% the shake settles it and soft never runs.
func TestAResultAboveTheRecoveryBandLetsTheNextMethodRun(t *testing.T) {
	const at = 100
	order := []compact.Name{compact.Name(event.MethodShake), compact.Name(event.MethodSoft)}
	for _, c := range []struct {
		shake int
		want  event.Method
		soft  bool
	}{{90, event.MethodSoft, true}, {70, event.MethodShake, false}} {
		var softRan bool
		runner := compact.Runner{Methods: map[compact.Name]compact.Method{
			order[0]: testCompactionMethod{order[0], func() int { return c.shake }},
			order[1]: testCompactionMethod{order[1], func() int { softRan = true; return 50 }},
		}}
		method, _, attempts, ok := runner.Run(t.Context(), compact.Input{Threshold: at, Before: 2 * at, ShakeMinimum: 1}, order)
		if !ok || event.Method(method) != c.want || softRan != c.soft {
			t.Errorf("a shake at %d%% of the size: chose %s (have %t), soft ran %t; want %s, soft ran %t",
				c.shake, method, ok, softRan, c.want, c.soft)
		}
		if c.soft && (len(attempts) == 0 || attempts[0].Outcome != "too_little" || !strings.Contains(attempts[0].Detail, "recovery band")) {
			t.Errorf("a shake at %d%% of the size left attempts %+v; want one naming the recovery band", c.shake, attempts)
		}
	}
}

// The tail a soft compaction keeps shrinks by how many times its estimate the provider counted
// the window's newest metered request, as Oh My Pi divides keepRecentTokens by that ratio.
func TestTheKeptTailShrinksByTheMeteredRatio(t *testing.T) {
	keep := func(metered bool) int {
		p := newPartsWindow(t)
		in := p.input(strings.Repeat("word ", 1000))
		s := partsSession(Config{KeepRecentTokens: DefaultKeepRecentTokens}, p.w)
		sizing := s.imageEstimate()
		estimate := windowHeadTokens(&p.head) + sizing.eventTokens(p.w.Events[0])
		usage := event.Usage{}
		if metered {
			usage = event.Usage{Input: 2 * estimate, Metered: true}
		}
		p.reply(in, usage, assistant("done"))
		s.window = p.w
		// No route: no window caps the tail, so only the ratio changes it.
		return s.keepTokens(0)
	}
	if plain, halved := keep(false), keep(true); plain != DefaultKeepRecentTokens || halved != DefaultKeepRecentTokens/2 {
		t.Fatalf("the kept tail is %d unmetered and %d with a reply metered at twice its estimate; want %d and %d",
			plain, halved, DefaultKeepRecentTokens, DefaultKeepRecentTokens/2)
	}
}

// A summary request the model refuses as too long for its window is split and sent again, as Oh My
// Pi halves it: the driver's summarizer reports the refusal as reqctx.ErrContextOverflow, so the
// soft compaction writes a summary from smaller requests rather than failing.
func TestASummaryTheModelRefusesAsTooLongIsSplit(t *testing.T) {
	p := newPartsWindow(t)
	p.exchanges(8, 1000)
	const limit = 24000 // characters, about 6,000 tokens
	var calls, refused atomic.Int32
	cfg := Config{Model: func(_ context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
		calls.Add(1)
		if requestChars(req) > limit {
			refused.Add(1)
			return agentloop.CallResult{Fault: agentloop.FaultLength, FinishRaw: "model_context_window_exceeded"}, nil
		}
		return say("The coder worked through the steps."), nil
	}}
	s := partsSession(cfg, p.w, partsRoute("m1", 200000))
	result, err := testRunMethod(context.Background(), s, event.MethodSoft, 0, p.seq-1, nil)
	items := result.WindowItems
	if err != nil || !hasSummary(items) || refused.Load() == 0 || calls.Load() < 2 {
		t.Fatalf("soft answered summary %t, err %v, after %d calls (%d refused); want a summary from smaller requests after a refused one",
			hasSummary(items), err, calls.Load(), refused.Load())
	}
}
