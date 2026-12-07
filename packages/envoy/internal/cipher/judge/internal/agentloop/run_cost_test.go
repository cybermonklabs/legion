package agentloop

import (
	"context"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A run whose model call does not answer within the run's time is a time fault. The stand-in holds
// its answer; the run's clock is a fake, which the row moves past the run's bound once the call
// has reached the stand-in.
func TestARunPastItsTimeBoundIsAFault(t *testing.T) {
	t.Parallel()
	arrived := make(chan struct{})
	s := newStandIn(t, reply{hold: arrived})
	f := newFixture(t, s, AnthropicMessages, 1)
	fake := clocktest.New(fakeStart)
	f.req.Clock, f.req.Bounds.Time = fake, 200*time.Millisecond
	done := runApart(context.Background(), f.req)
	testwait.Receive(t, "the model call's arrival at the stand-in", arrived)
	fake.Advance(f.req.Bounds.Time)
	got := testwait.Receive(t, "the run's return once its clock passed its bound", done)
	result, err := got.result, got.err
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != FaultTime {
		t.Errorf("fault %q, want %q: %s", result.Fault, FaultTime, result.Detail)
	}
}

// A run cut by its time after an OpenAI Responses call finished with a tool call still gives that
// step its call's own output items, byte for byte, as a run that answers does: a caller writing the
// steps of a faulted run into a conversation writes an OpenAI turn from them. The call in progress
// when the time ran out is no step. The stand-in holds its answer to the second call; the run's
// clock is a fake, which the row moves past the run's bound once that call has reached the
// stand-in.
func TestARunPastItsTimeBoundKeepsEachFinishedStepsOutputItems(t *testing.T) {
	t.Parallel()
	stepOne := []string{
		openaiReasoning("rs_t1", "gAAAAtime+/one==", "Reading the note"),
		openaiToolCall("fc_t1", "call_t1", toolName, map[string]any{"path": "note.txt"}),
	}
	arrived := make(chan struct{})
	s := newStandIn(t,
		openaiStream(openaiUsage{Input: 10, Output: 5}, "", stepOne...),
		reply{hold: arrived},
	)
	f := newFixture(t, s, OpenAIResponses, 3)
	fake := clocktest.New(fakeStart)
	f.req.Clock, f.req.Bounds.Time = fake, 2*time.Second
	done := runApart(context.Background(), f.req)
	testwait.Receive(t, "the second model call's arrival at the stand-in", arrived)
	fake.Advance(f.req.Bounds.Time)
	got := testwait.Receive(t, "the run's return once its clock passed its bound", done)
	result, err := got.result, got.err
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != FaultTime || len(result.Steps) != 1 {
		t.Fatalf("fault %q with %d steps, want %q after the one finished step: %s", result.Fault, len(result.Steps), FaultTime, result.Detail)
	}
	var native []string
	for _, item := range result.Steps[0].Native {
		native = append(native, string(item))
	}
	if !reflect.DeepEqual(native, stepOne) {
		t.Errorf("the finished step's native items %q, want its call's %q", native, stepOne)
	}
}

// The cost of a run of a request that sets no cache field is every call's tokens at the model's
// prices, its cache writes and reads included, and every step carries its own call's.
func TestTheCostSumsEveryCallWithItsCacheWrites(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, threeCallAnthropic()...)
	f := newFixture(t, s, AnthropicMessages, 3)
	f.req.History = anthropicHistory()
	result, err := Run(context.Background(), f.req)
	if err != nil || result.Fault != "" {
		t.Fatalf("result %+v, %v", result, err)
	}
	// By hand, from the stand-in's usage objects: input 10+3+2, output 20+15+30, cache writes
	// 1000+50+40 and cache reads 0+1000+1050, at $5, $25, $6.25 and $0.50 per million tokens.
	want := (15*5 + 65*25 + 1090*6.25 + 2050*0.5) / 1e6
	if u := result.Usage; u.Input != 15 || u.Output != 65 || u.CacheWrite != 1090 || u.CacheRead != 2050 || !u.Metered {
		t.Errorf("usage %+v, want every call's summed", u)
	}
	if math.Abs(result.Usage.CostUSD-want) > 1e-12 {
		t.Errorf("cost $%.10f, want $%.10f", result.Usage.CostUSD, want)
	}
	steps := []Usage{
		{Input: 10, Output: 20, CacheWrite: 1000, CostUSD: (10*5 + 20*25 + 1000*6.25) / 1e6, Metered: true},
		{Input: 3, Output: 15, CacheWrite: 50, CacheRead: 1000, CostUSD: (3*5 + 15*25 + 50*6.25 + 1000*0.5) / 1e6, Metered: true},
		{Input: 2, Output: 30, CacheWrite: 40, CacheRead: 1050, CostUSD: (2*5 + 30*25 + 40*6.25 + 1050*0.5) / 1e6, Metered: true},
	}
	if len(result.Steps) != len(steps) {
		t.Fatalf("%d steps, want %d", len(result.Steps), len(steps))
	}
	for i, want := range steps {
		if got := result.Steps[i].Usage; got != want {
			t.Errorf("step %d's usage %+v, want its own call's %+v", i+1, got, want)
		}
	}
}
