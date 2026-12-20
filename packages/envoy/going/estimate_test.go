package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// usageSpy keeps each usage Request.OnUsage is told.
type usageSpy struct {
	mu    sync.Mutex
	calls []agentloop.Usage
}

func (s *usageSpy) on(u agentloop.Usage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, u)
}

func (s *usageSpy) told() []agentloop.Usage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]agentloop.Usage(nil), s.calls...)
}

// reportedUsage is the usage a provider reports for a model call of prompt and completion tokens.
func reportedUsage(prompt, completion int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}`, prompt, completion, prompt+completion))
}

var (
	errOutcomeRefused = errors.New("the caller refused the outcome")
	errStoreRefused   = errors.New("the store refused the read")
)

// TestTheRunTellsItsUsageOnceWhateverItEndsBy: Request.OnUsage is told exactly once a run, on every
// way a run ends - an answer, a fault, a failed frame write, a failed OnOutcome, a panic in the
// writer, a cancel or the window's end - with the sum of the usage the provider reported for each
// model call that ended, and the run's steps line spends the same tokens, so no path counts a
// call twice or tells the caller twice.
//
//nolint:paralleltest // it swaps the default logger.
func TestTheRunTellsItsUsageOnceWhateverItEndsBy(t *testing.T) {
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	noAnswer := "Dispatch holds no answer to that question."
	long := "The route answers one question from what Dispatch holds and from nothing else at all, in words."
	progress := []goingtest.Reply{
		{ToolCalls: []goingtest.ToolCall{{ID: "call_progress", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}, Usage: reportedUsage(1000, 100)},
		{Final: &goingtest.Final{Answer: "DEMO has 42 issues in progress."}, Usage: reportedUsage(2000, 200)},
		{Final: &goingtest.Final{Answer: "DEMO has 8 issues in progress."}, Usage: reportedUsage(3000, 300)},
	}
	progressRead := func(r *going.Request, _ *answerStream) {
		r.Reads = map[string]going.ReadFunc{going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
			return going.Read{Tables: map[string][]map[string]any{"statuses": {{"status": "in_progress", "count": 8}}}}, nil
		}}
	}
	withUsage := func(reply goingtest.Reply, prompt, completion int) goingtest.Reply {
		reply.Usage = reportedUsage(prompt, completion)
		return reply
	}
	type ending int
	const (
		byItself ending = iota
		byCancel
		byDeadline
	)
	for _, c := range []struct {
		name    string
		replies []goingtest.Reply
		reads   func() *reads
		words   string
		setup   func(r *going.Request, s *answerStream)
		ending  ending
		panicky bool
		wantErr error
		// wantIn and wantOut are the input and output tokens OnUsage is told, and wantCode the
		// error frame's code where the run ends on one.
		wantIn, wantOut int
		wantCode        string
		// calls is the HTTP calls the model serves, and noOutcome a path that tells OnOutcome
		// nothing.
		calls     int
		noOutcome bool
		pace      *modelpace.Caller
	}{
		{name: "answered, one call", replies: []goingtest.Reply{withUsage(answer("The route answers one question."), 1200, 40)}, wantIn: 1200, wantOut: 40, calls: 1},
		{name: "tool call then answer", replies: []goingtest.Reply{withUsage(searchCall("c1", "route"), 1000, 100), withUsage(answer("The route answers one question."), 2000, 200)}, wantIn: 3000, wantOut: 300, calls: 2},
		{name: "check refused, asked again", replies: progress, words: "how many DEMO issues are in progress", setup: progressRead, wantIn: 6000, wantOut: 600, calls: 3},
		{name: "structured refused with a 400, prose answers", replies: []goingtest.Reply{{RefuseFormat: true, Final: &goingtest.Final{Answer: "The route answers one question."}, Usage: reportedUsage(500, 50)}}, wantIn: 500, wantOut: 50, calls: 2},
		{name: "writer fails on the withheld answer's first frame", replies: []goingtest.Reply{withUsage(answer(noAnswer), 1200, 40)}, reads: func() *reads { return &reads{} },
			setup: func(_ *going.Request, s *answerStream) { s.failName = contracts.GoingEventText }, wantErr: errStreamWriter, wantIn: 1200, wantOut: 40, calls: 1, noOutcome: true},
		{name: "writer fails mid-stream of the second call", replies: []goingtest.Reply{withUsage(searchCall("c1", "route"), 1000, 100), {Final: &goingtest.Final{Answer: long}, Chunk: 60, Hold: never, HoldAfter: 1, Usage: reportedUsage(2000, 200)}},
			setup: func(_ *going.Request, s *answerStream) { s.failName = contracts.GoingEventText }, wantErr: errStreamWriter, wantIn: 1000, wantOut: 100, calls: 2, noOutcome: true},
		{name: "OnOutcome fails", replies: []goingtest.Reply{withUsage(answer("The route answers one question."), 1200, 40)},
			setup: func(r *going.Request, _ *answerStream) {
				r.OnOutcome = func(going.Outcome) error { return errOutcomeRefused }
			}, wantErr: errOutcomeRefused, wantIn: 1200, wantOut: 40, calls: 1},
		{name: "terminal write fails", replies: []goingtest.Reply{withUsage(answer("The route answers one question."), 1200, 40)},
			setup: func(_ *going.Request, s *answerStream) { s.failName = contracts.GoingEventEnd }, wantErr: errStreamWriter, wantIn: 1200, wantOut: 40, calls: 1},
		{name: "seeding search fails", replies: []goingtest.Reply{withUsage(answer("The route answers one question."), 1200, 40)},
			reads: func() *reads { r := testReads(); r.err, r.served = errStoreRefused, 0; return r }, wantCode: contracts.GoingErrorAnswerFailed, calls: 0, noOutcome: true},
		{name: "read fails after a tool call", replies: []goingtest.Reply{withUsage(searchCall("c1", "route"), 1000, 100), withUsage(answer("The route answers one question."), 2000, 200)},
			reads: func() *reads { r := testReads(); r.err, r.served = errStoreRefused, 1; return r }, wantCode: contracts.GoingErrorAnswerFailed, wantIn: 1000, wantOut: 100, calls: 1},
		{name: "context canceled while the second call is out", replies: []goingtest.Reply{withUsage(searchCall("c1", "route"), 1000, 100), {Silent: true}}, ending: byCancel, wantIn: 1000, wantOut: 100, calls: 2},
		{name: "window ends while the second call is out", replies: []goingtest.Reply{withUsage(searchCall("c1", "route"), 1000, 100), {Silent: true}}, ending: byDeadline, wantCode: contracts.GoingErrorAnswerDidNotArrive, wantIn: 1000, wantOut: 100, calls: 2},
		{name: "emit panics on the terminal frame", replies: []goingtest.Reply{withUsage(answer("The route answers one question."), 1200, 40)}, panicky: true, wantIn: 1200, wantOut: 40, calls: 1},
		{name: "429 then the retry answers", replies: []goingtest.Reply{{Status: 429, RetryAfter: "1"}, withUsage(answer("The route answers one question."), 1200, 40)}, wantIn: 1200, wantOut: 40, calls: 2},
		{name: "pacer refuses the only call", replies: []goingtest.Reply{withUsage(answer("The route answers one question."), 1200, 40)}, pace: testPace(10, nil), wantCode: contracts.GoingErrorServerBusy, calls: 0},
		{name: "provider 500 on the second call, and on its retry", replies: []goingtest.Reply{withUsage(searchCall("c1", "route"), 1000, 100), {Status: 500}}, wantIn: 1000, wantOut: 100, calls: 3},
		{name: "server's rules refuse the reply to the ask again", replies: []goingtest.Reply{progress[0], progress[1], withUsage(answer("DEMO has 42 issues in progress."), 3000, 300)}, words: "how many DEMO issues are in progress", setup: progressRead, wantIn: 6000, wantOut: 600, calls: 3},
		{name: "the reply to the ask again is refused with a 400", replies: []goingtest.Reply{progress[0], progress[1], {Status: 400}}, words: "how many DEMO issues are in progress", setup: progressRead, wantIn: 3000, wantOut: 300, calls: 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
			model := goingtest.NewModel(t, c.replies...)
			answerer := testAnswerer(t, model, going.AnswererConfig{Pace: c.pace})
			stream := &answerStream{}
			rd := testReads()
			if c.reads != nil {
				rd = c.reads()
			}
			words := c.words
			if words == "" {
				words = "what does the route answer"
			}
			request := rd.request(words, stream)
			spy := &usageSpy{}
			request.OnUsage = spy.on
			if c.setup != nil {
				c.setup(&request, stream)
			}
			emit := stream.emit
			if c.panicky {
				emit = func(event going.Event) error {
					if event.Terminal() {
						panic("the writer panicked")
					}
					return stream.emit(event)
				}
			}
			var err error
			var panicked any
			run := func(ctx context.Context) {
				defer func() { panicked = recover() }()
				err = answerer.Run(ctx, request, emit)
			}
			switch c.ending {
			case byItself:
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				run(ctx)
			case byCancel, byDeadline:
				var ctx context.Context
				var end func()
				if c.ending == byCancel {
					ctx, end = context.WithCancel(t.Context())
				} else {
					d := newEndableDeadline(t, time.Now().Add(30*time.Second))
					ctx, end = d, d.end
				}
				done := make(chan struct{})
				go func() { defer close(done); run(ctx) }()
				testwait.Eventually(t, "the model to hold the second call", func() bool { return model.Calls() == 2 })
				end()
				testwait.Receive(t, "the run to return", (<-chan struct{})(done))
			}
			if c.panicky != (panicked != nil) {
				t.Fatalf("panicked = %v, want a panic %t", panicked, c.panicky)
			}
			if !errors.Is(err, c.wantErr) || (c.wantErr == nil && err != nil) {
				t.Fatalf("Run = %v, want %v", err, c.wantErr)
			}
			if c.wantCode != "" {
				if got := stream.code(t); got != c.wantCode {
					t.Errorf("code = %s, want %s", got, c.wantCode)
				}
			}
			if got := model.Calls(); got != c.calls {
				t.Errorf("the model served %d HTTP calls, want %d", got, c.calls)
			}
			if c.noOutcome && len(stream.outcomes) != 0 {
				t.Errorf("OnOutcome was told %v, want nothing on this path", stream.outcomes)
			}
			told := spy.told()
			if len(told) != 1 {
				t.Fatalf("OnUsage was told %d times (%+v), want exactly once", len(told), told)
			}
			if told[0].Input != c.wantIn || told[0].Output != c.wantOut {
				t.Errorf("OnUsage was told input %d output %d (%+v), want %d and %d", told[0].Input, told[0].Output, told[0], c.wantIn, c.wantOut)
			}
			line := stepsRecord(t, logged.String())
			if spent, _ := line["spent"].(float64); int(spent) != going.SpentTokens(told[0]) {
				t.Errorf("the steps line spent %v, OnUsage was told %d tokens: two reports disagree", line["spent"], going.SpentTokens(told[0]))
			}
		})
	}
}

// stillPacer is a pacer whose clock stands still and which never waits, so a Reserve it cannot
// serve at once is refused at once: what its share holds can be read by the largest charge it
// serves (heldBy).
func stillPacer(perMinute int) *modelpace.Caller {
	frozen := time.Now()
	return modelpace.New(modelpace.Config{
		Now:   func() time.Time { return frozen },
		Sleep: func(context.Context, time.Duration) error { return errors.New("this pacer never waits") },
	}).Join(modelpace.Share{TokensPerMinute: perMinute, StatesQuota: true})
}

// heldBy is the most tokens pace serves at once: what its share holds. Each reservation it makes
// to measure that is settled to nothing, which gives its whole charge back.
func heldBy(t *testing.T, pace *modelpace.Caller, perMinute int) int {
	t.Helper()
	lo, hi := 0, perMinute
	for lo < hi {
		mid := (lo + hi + 1) / 2
		reservation, err := pace.Reserve(context.Background(), 0, mid)
		if err == nil {
			reservation.Settle(0)
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}

// TestARetriedCallKeepsItsFirstAttemptsChargeAndSettlesItsLast: through the real agentloop, a model
// call whose first HTTP attempt the service answers 429 is made again; the pacer charged both
// attempts the same estimate (the steps line's drew is twice it), and once the call ends the share
// holds its whole less the first attempt's charge, which it keeps, less the 1,240 tokens the
// provider reported, to which the last attempt's reservation settles. Settling both attempts, or
// neither, leaves a different count. Settling the first in place of the last leaves the same one,
// since both were charged alike: TestEachCallSettlesItsOwnLastReservation tells those apart.
//
//nolint:paralleltest // it swaps the default logger.
func TestARetriedCallKeepsItsFirstAttemptsChargeAndSettlesItsLast(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	const perMinute = 100_000
	pace := stillPacer(perMinute)
	reply := answer("The route answers one question.")
	reply.Usage = reportedUsage(1200, 40)
	model := goingtest.NewModel(t, goingtest.Reply{Status: 429, RetryAfter: "1"}, reply)
	answerer := testAnswerer(t, model, going.AnswererConfig{Pace: pace})
	stream := &answerStream{}
	request := testReads().request("what does the route answer", stream)
	spy := &usageSpy{}
	request.OnUsage = spy.on
	if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	if got := model.Calls(); got != 2 {
		t.Fatalf("the model served %d HTTP calls, want the 429 and its retry", got)
	}
	line := stepsRecord(t, logged.String())
	drew := int(line["drew"].(float64))
	if drew == 0 || drew%2 != 0 {
		t.Fatalf("drew = %d, want two equal charges", drew)
	}
	charge := drew / 2
	if held, want := heldBy(t, pace, perMinute), perMinute-charge-1240; held != want {
		t.Errorf("the share holds %d, want %d: the whole %d less the first attempt's kept charge %d less the 1240 the call used", held, want, perMinute, charge)
	}
	if told := spy.told(); len(told) != 1 || told[0].Input != 1200 || told[0].Output != 40 {
		t.Errorf("OnUsage was told %+v, want once with 1200 and 40", told)
	}
}

// TestEachCallSettlesItsOwnLastReservation: a loop that keeps agentloop's order (a model call
// starts only after the call before it called a tool, and OnStep is given that call before the
// next is paced; a call given no OnStep is the last in Result.Steps) makes call 1 twice, a retry,
// runs the search tool, so the prompt grows, then makes call 2. In the first case it gives call 2
// no OnStep, so the attempt's tail settles it; in the second call 2 calls the tool too, is given
// its OnStep, and call 3 starts and is still out as the attempt ends, leaving no step. Each call
// settles its own last reservation and no other: the share then holds its whole less call 1's
// first charge, less the 730 and 1,650 tokens calls 1 and 2 used, less call 3's charge where it
// was made.
//
//nolint:paralleltest // it swaps the default logger.
func TestEachCallSettlesItsOwnLastReservation(t *testing.T) {
	for _, thirdOut := range []bool{false, true} {
		t.Run(fmt.Sprintf("a third call out %t", thirdOut), func(t *testing.T) {
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
			const perMinute = 1_000_000
			pace := stillPacer(perMinute)
			model := goingtest.NewModel(t)
			var charges []int
			s1 := agentloop.Step{Usage: agentloop.Usage{Input: 700, Output: 30, Metered: true}}
			s2 := agentloop.Step{Usage: agentloop.Usage{Input: 1500, Output: 150, Metered: true}}
			loop := func(ctx context.Context, req agentloop.Request) (agentloop.Result, error) {
				attempt := func() {
					before := heldBy(t, pace, perMinute)
					if _, err := req.Model.Endpoint.Token(ctx); err != nil {
						t.Fatalf("Token: %v", err)
					}
					charges = append(charges, before-heldBy(t, pace, perMinute))
				}
				attempt() // call 1
				attempt() // call 1's retry
				req.Tools[0].Run(ctx, agentloop.ToolCall{Index: 1, ID: "c1", Input: json.RawMessage(`{"q":"route"}`)})
				if err := req.OnStep(s1); err != nil {
					return agentloop.Result{}, err
				}
				attempt() // call 2
				if thirdOut {
					req.Tools[0].Run(ctx, agentloop.ToolCall{Index: 2, ID: "c2", Input: json.RawMessage(`{"q":"plan"}`)})
					if err := req.OnStep(s2); err != nil {
						return agentloop.Result{}, err
					}
					attempt() // call 3, out as the attempt ends, which agentloop ends on a fault
					return agentloop.Result{Steps: []agentloop.Step{s1, s2}, Fault: agentloop.FaultTime, Detail: "the window ended"}, nil
				}
				return agentloop.Result{
					Steps: []agentloop.Step{s1, s2},
					Value: json.RawMessage(`{"answer":"The route answers one question.","block":{"kind":"none","title":"","spec":""}}`),
				}, nil
			}
			answerer := testAnswerer(t, model, going.AnswererConfig{Pace: pace, Loop: loop})
			stream := &answerStream{}
			request := testReads().request("what does the route answer", stream)
			spy := &usageSpy{}
			request.OnUsage = spy.on
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}
			held := heldBy(t, pace, perMinute)
			if charges[0] != charges[1] || charges[2] <= charges[0] {
				t.Fatalf("charges %v, want call 1's two attempts equal and call 2's larger", charges)
			}
			want := perMinute - charges[0] - 730 - 1650
			drew := charges[0] + charges[1] + charges[2]
			if thirdOut {
				want -= charges[3]
				drew += charges[3]
			}
			line := stepsRecord(t, logged.String())
			if held != want {
				t.Errorf("the share holds %d, want %d (charges %v)", held, want, charges)
			}
			if told := spy.told(); len(told) != 1 || told[0].Input != 2200 || told[0].Output != 180 {
				t.Errorf("OnUsage was told %+v, want once with 2200 and 180", told)
			}
			if spent, _ := line["spent"].(float64); int(spent) != 2380 {
				t.Errorf("the steps line spent %v, want 2380", line["spent"])
			}
			if got, _ := line["drew"].(float64); int(got) != drew {
				t.Errorf("the steps line drew %v, want the pacer's charges %d (steps %v)", line["drew"], drew, line["steps"])
			}
		})
	}
}
