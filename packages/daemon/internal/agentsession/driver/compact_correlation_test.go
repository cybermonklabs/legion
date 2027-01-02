package driver

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/compact"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestCompactionCorrelationRecoversRequestCoveredByAutomaticCheckpoint(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	ctx := testwait.Context(t)
	first, err := r.log.AcquireLease(ctx, sid, "first", true)
	if err != nil {
		t.Fatal(err)
	}
	request := mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: "manual", Method: event.MethodSoft})
	seq, _, err := r.log.AppendInput(ctx, sid, testOwner, request, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	state, _ := core.Step(core.State{}, core.Opened{})
	auto := mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodShake, CoversToSeq: seq, CoreStateVersion: core.StateVersion, CoreState: core.EncodeState(state),
		WindowItems: []event.Item{},
	})
	if _, err := r.log.Write(ctx, sid, first.Epoch, auto); err != nil {
		t.Fatal(err)
	}
	if err := r.log.Release(ctx, sid, first.Epoch); err != nil {
		t.Fatal(err)
	}
	r.start("replacement", nil)
	result := r.await(sid, "the recovered request to finish", kind(event.KindCompactionFailed))
	if f := decode[event.CompactionFailed](t, result); f.RequestSeq != seq || f.Reason != event.ReasonNothingToCompact {
		t.Fatalf("failure = %+v; want nothing_to_compact for request %d", f, seq)
	}
	if got, dup, err := r.log.AppendInput(ctx, sid, testOwner, request, sessionlog.AppendOpts{}); err != nil || !dup || got != seq {
		t.Fatalf("retry on replacement = (%d, %t, %v); want (%d, true, nil)", got, dup, err, seq)
	}
}

type gatedAutomaticCompaction struct {
	started   chan struct{}
	release   chan struct{}
	cancelled chan struct{}
}

func (m gatedAutomaticCompaction) Name() compact.Name                     { return compact.Name(event.MethodNewWindow) }
func (m gatedAutomaticCompaction) Available(compact.Input) (bool, string) { return true, "" }
func (m gatedAutomaticCompaction) Run(ctx context.Context, _ compact.Input) (compact.Result, error) {
	close(m.started)
	select {
	case <-m.release:
		return compact.Result{TokensAfter: 40}, nil
	case <-ctx.Done():
		if m.cancelled != nil {
			close(m.cancelled)
			<-m.release
		}
		return compact.Result{}, ctx.Err()
	}
}

func TestCompactionCorrelationSchedulesManualAfterAutomaticCheckpoint(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("answered"), nil }
	auto := gatedAutomaticCompaction{started: make(chan struct{}), release: make(chan struct{})}
	methods := make(chan string, 1)
	r.start("driver", func(c *Config) {
		c.CompactAt = 1000
		c.CompactionOrder = []compact.Name{auto.Name()}
		c.Stepped = func(_ uuid.UUID, _ core.State, ev core.Event) {
			if full, ok := ev.(core.ContextFull); ok && full.Method != "" {
				select {
				case methods <- full.Method:
				default:
				}
			}
		}
	}, WithCompactionMethods(auto))
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "first", "first")
	r.await(sid, "the first turn to end", turnEnded(1))
	r.send(sid, "second", strings.Repeat("abcd", 4000))
	ctx := testwait.Context(t)
	select {
	case <-auto.started:
	case <-ctx.Done():
		t.Fatal("the automatic compaction did not start")
	}
	req := mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: "manual", Method: event.MethodShake})
	seq, _, err := r.log.AppendInput(ctx, sid, testOwner, req, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	close(auto.release)
	cp := r.await(sid, "the unrelated checkpoint after the request", func(ev event.Event) bool {
		return ev.Seq > seq && ev.Kind == event.KindCheckpoint
	})
	if b := decode[event.Checkpoint](t, cp); b.RequestSeq != 0 || b.Method != event.MethodNewWindow {
		t.Fatalf("unrelated checkpoint = %+v; want automatic new_window", b)
	}
	r.await(sid, "the manual skip after the automatic checkpoint", func(ev event.Event) bool {
		if ev.Seq <= cp.Seq || ev.Kind != event.KindCompactionFailed {
			return false
		}
		b := decode[event.CompactionFailed](t, ev)
		return b.RequestSeq == seq && b.Reason == event.ReasonNothingToCompact
	})
	select {
	case method := <-methods:
		t.Fatalf("manual boundary lookup was reported as a core transition: %q", method)
	default:
	}
}

func TestCompactionCorrelationSettlesQueuedRequestBeforeClosing(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	ctx := testwait.Context(t)
	req := mustEvent(t, event.KindCompactRequested, event.AuthorGateway, event.CompactRequested{DeliveryID: "manual"})
	seq, _, err := r.log.AppendInput(ctx, sid, testOwner, req, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	closeReq := mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "close"})
	if _, _, err := r.log.AppendInput(ctx, sid, testOwner, closeReq, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	r.start("driver", nil)
	result := r.await(sid, "the queued request to finish", kind(event.KindCompactionFailed))
	f := decode[event.CompactionFailed](t, result)
	if f.RequestSeq != seq || f.Reason != event.ReasonCompactionNotStarted {
		t.Fatalf("compaction failure = %+v; want the cancelled queued request %d", f, seq)
	}
	end := r.await(sid, "the session to end", kind(event.KindSessionEnded))
	if end.Seq <= result.Seq {
		t.Fatalf("session ended at %d before the compaction finished at %d", end.Seq, result.Seq)
	}
}

type overflowRepairMethod struct {
	fail bool
	text string
}

func (overflowRepairMethod) Name() compact.Name                     { return compact.Name(event.MethodSoft) }
func (overflowRepairMethod) Available(compact.Input) (bool, string) { return true, "" }
func (m overflowRepairMethod) Run(context.Context, compact.Input) (compact.Result, error) {
	if m.fail {
		return compact.Result{}, reqctx.ErrNothingToSummarize
	}
	result := compact.Result{TokensAfter: 40}
	if m.text != "" {
		result.WindowItems = []event.Item{event.Text(event.RoleUser, m.text)}
	}
	return result, nil
}

func TestManualCompactionDoesNotReplaceOverflowRepair(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		overflow, exhausted, again bool
		calls                      int32
		code                       event.TurnCode
	}{
		{"healthy", false, false, false, 2, event.CodeDone},
		{"overflow", true, false, false, 2, event.CodeDone},
		{"exhausted", true, true, false, 1, event.CodeContextOverflow},
		{"retry_overflow", true, false, true, 2, event.CodeContextOverflow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, rigOptions{})
			r.agent("coder", "You code.")
			entered, release := make(chan struct{}), make(chan struct{})
			var called atomic.Int32
			r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
				if req.lastUser() == "seed" {
					return say("seed accepted"), nil
				}
				n := called.Add(1)
				if n == 1 {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return agentloop.CallResult{}, ctx.Err()
					}
				}
				if tc.overflow && (n == 1 || tc.again) {
					return agentloop.CallResult{Fault: agentloop.FaultLength, FinishRaw: "model_context_window_exceeded"}, nil
				}
				if !tc.overflow && n == 1 {
					return calls(toolCall{"note", "notes", `{"text":"work in progress"}`}), nil
				}
				return say("turn continued"), nil
			}
			r.start("driver", func(c *Config) {
				c.CompactAt = 0
				c.ShakeMinSavings = DefaultShakeMinSavings
				c.CompactionOrder = []compact.Name{compact.Name(event.MethodShake), compact.Name(event.MethodSoft)}
			}, WithCompactionMethods(overflowRepairMethod{fail: tc.exhausted}))
			sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"notes"}})
			r.send(sid, "seed", "seed")
			r.await(sid, "seed turn completed", turnEnded(1))
			r.send(sid, "overlap", "overlap")
			ctx := testwait.Context(t)
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("overlapping model call did not start")
			}
			req := mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
				event.CompactRequested{DeliveryID: "manual-overlap", Method: event.MethodShake})
			seq, _, err := r.log.AppendInput(ctx, sid, testOwner, req, sessionlog.AppendOpts{})
			if err != nil {
				t.Fatal(err)
			}
			close(release)
			end := r.await(sid, "overlapping turn ended", turnEnded(2))
			if got := decode[event.TurnEnded](t, end).Code; got != tc.code {
				t.Fatalf("overlapping turn ended %s after %d calls, want %s", got, called.Load(), tc.code)
			}
			manual := r.await(sid, "manual request settled", func(ev event.Event) bool {
				return ev.Kind == event.KindCompactionFailed && decode[event.CompactionFailed](t, ev).RequestSeq == seq
			})
			if called.Load() != tc.calls || r.head(sid).CompactPending {
				t.Fatalf("model calls: %d, manual request pending: %t; want %d calls and settled request", called.Load(), r.head(sid).CompactPending, tc.calls)
			}
			var auto, reply int64
			failures := 0
			for _, ev := range r.events(sid) {
				switch ev.Kind {
				case event.KindCheckpoint:
					cp := decode[event.Checkpoint](t, ev)
					if cp.Method == event.MethodSoft && cp.RequestSeq == 0 {
						auto = ev.Seq
						if len(cp.Attempts) != 2 || cp.Attempts[0].Method != event.MethodShake || cp.Attempts[1].Method != event.MethodSoft {
							t.Fatalf("automatic attempts = %+v, want shake then soft", cp.Attempts)
						}
					}
				case event.KindModelReply:
					if b := decode[event.ModelReply](t, ev); b.Turn == 2 {
						reply = ev.Seq
					}
				case event.KindCompactionFailed:
					if b := decode[event.CompactionFailed](t, ev); b.RequestSeq == 0 {
						failures++
						if tc.exhausted {
							auto = ev.Seq
						}
					} else if b.RequestSeq == seq && ev.Seq != manual.Seq {
						t.Fatalf("manual request %d settled twice", seq)
					}
				}
			}
			if !tc.overflow && (auto != 0 || manual.Seq >= end.Seq) {
				t.Fatalf("healthy turn: automatic outcome %d, manual failure %d, turn end %d", auto, manual.Seq, end.Seq)
			}
			if tc.overflow && (auto <= seq || auto >= manual.Seq || !tc.exhausted && (reply <= auto || reply >= manual.Seq)) {
				t.Fatalf("want automatic repair and retry before manual settlement: request %d, auto %d, last reply %d, manual %d", seq, auto, reply, manual.Seq)
			}
			if (failures == 1) != tc.exhausted || failures > 1 {
				t.Fatalf("automatic failures = %d; exhausted = %t", failures, tc.exhausted)
			}
			if got, dup, err := r.log.AppendInput(ctx, sid, testOwner, req, sessionlog.AppendOpts{}); err != nil || !dup || got != seq {
				t.Fatalf("manual retry = (%d, %t, %v); want (%d, true, nil)", got, dup, err, seq)
			}
		})
	}
}

func TestManualCheckpointProjectsOnceBeforeAndAfterTakeover(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("answered"), nil }
	const opening = "manual checkpoint marker"
	_, stop := r.start("original", nil, WithCompactionMethods(overflowRepairMethod{text: opening}))
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "seed", "seed")
	r.await(sid, "original turn finished", turnEnded(1))
	ctx := testwait.Context(t)
	req := mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: "manual-success", Method: event.MethodSoft})
	seq, _, err := r.log.AppendInput(ctx, sid, testOwner, req, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := r.await(sid, "manual checkpoint committed", func(ev event.Event) bool {
		return ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).RequestSeq == seq
	})
	for i, prompt := range []string{"same holder", "replacement holder"} {
		if i == 1 {
			stop()
			r.start("replacement", nil)
		}
		r.send(sid, prompt, prompt)
		r.await(sid, prompt+" finished", turnEnded(i+2))
		snap, err := r.log.Load(ctx, sid)
		if err != nil {
			t.Fatal(err)
		}
		if snap.Head.CompactPending || snap.Checkpoint == nil || snap.Checkpoint.Seq != checkpoint.Seq {
			t.Fatalf("%s loaded the wrong checkpoint or left the request pending", prompt)
		}
		var matches int
		for _, got := range r.model.seen() {
			if got.lastUser() == prompt {
				matches++
				if strings.Count(got.userText(), opening) != 1 {
					t.Fatalf("%s opening appeared %d times", prompt, strings.Count(got.userText(), opening))
				}
			}
		}
		if matches != 1 {
			t.Fatalf("%s made %d model requests, want one", prompt, matches)
		}
	}
	if got, dup, err := r.log.AppendInput(ctx, sid, testOwner, req, sessionlog.AppendOpts{}); err != nil || !dup || got != seq {
		t.Fatalf("manual retry = (%d, %t, %v), want original %d", got, dup, err, seq)
	}
}

func TestOverflowRetryResumesBeforeManualRequestOnTakeover(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	entered, overflow, retry := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.lastUser() == "seed" {
			return say("seed accepted"), nil
		}
		switch calls.Add(1) {
		case 1:
			close(entered)
			select {
			case <-overflow:
			case <-ctx.Done():
				return agentloop.CallResult{}, ctx.Err()
			}
		case 2:
			close(retry)
			<-ctx.Done()
			return agentloop.CallResult{}, ctx.Err()
		}
		return agentloop.CallResult{Fault: agentloop.FaultLength, FinishRaw: "model_context_window_exceeded"}, nil
	}
	configure := func(c *Config) {
		c.CompactAt, c.ShakeMinSavings = 0, DefaultShakeMinSavings
		c.CompactionOrder = []compact.Name{compact.Name(event.MethodSoft)}
	}
	const opening = "automatic recovery marker"
	option := WithCompactionMethods(overflowRepairMethod{text: opening})
	_, stop := r.start("first", configure, option)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "seed", "seed")
	r.await(sid, "seed turn completed", turnEnded(1))
	r.send(sid, "overlap", "overlap")
	testwait.Receive(t, "overflowing model call entered", entered)
	ctx := testwait.Context(t)
	req := mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: "manual-takeover", Method: event.MethodShake})
	seq, _, err := r.log.AppendInput(ctx, sid, testOwner, req, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	close(overflow)
	testwait.Receive(t, "retry was sent before the takeover", retry)
	if !r.head(sid).CompactPending {
		t.Fatal("automatic repair prematurely settled the manual request")
	}
	stop()
	r.start("replacement", configure, option)
	end := r.await(sid, "replacement driver ended the retry", turnEnded(2))
	if got := decode[event.TurnEnded](t, end).Code; got != event.CodeContextOverflow {
		t.Fatalf("replacement turn ended %s, want context_overflow", got)
	}
	manual := r.await(sid, "manual request settled after takeover", func(ev event.Event) bool {
		return ev.Kind == event.KindCompactionFailed && decode[event.CompactionFailed](t, ev).RequestSeq == seq
	})
	if r.head(sid).CompactPending {
		t.Fatal("manual request remained pending after takeover")
	}
	var checkpoint, lastAttempt event.Event
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindCheckpoint:
			cp := decode[event.Checkpoint](t, ev)
			if cp.Method == event.MethodSoft && cp.RequestSeq == 0 {
				if checkpoint.Seq != 0 {
					t.Fatal("the replacement wrote a second automatic checkpoint for the same step")
				}
				checkpoint = ev
			}
		case event.KindModelReply:
			if decode[event.ModelReply](t, ev).Turn == 2 {
				lastAttempt = ev
			}
		}
	}
	if checkpoint.Seq <= seq || lastAttempt.Seq <= checkpoint.Seq || lastAttempt.Epoch <= checkpoint.Epoch ||
		manual.Seq <= lastAttempt.Seq || manual.Epoch != lastAttempt.Epoch || calls.Load() != 3 {
		t.Fatalf("checkpoint %d/%d, replacement attempt %d/%d, manual %d/%d, calls %d; want one recorded retry and later settlement",
			checkpoint.Seq, checkpoint.Epoch, lastAttempt.Seq, lastAttempt.Epoch, manual.Seq, manual.Epoch, calls.Load())
	}
	seen := r.model.seen()
	if n := strings.Count(seen[len(seen)-1].userText(), opening); n != 1 {
		t.Fatalf("replacement sent the automatic checkpoint opening %d times, want one", n)
	}
	if got, dup, err := r.log.AppendInput(ctx, sid, testOwner, req, sessionlog.AppendOpts{}); err != nil || !dup || got != seq {
		t.Fatalf("manual retry = (%d, %t, %v), want original %d", got, dup, err, seq)
	}
}

func TestRefusedHistoryRepairDoesNotOvertakeManualCompaction(t *testing.T) {
	t.Parallel()
	route := modelcall.Route{Route: agentdef.Route{Provider: "fake"}, Model: agentloop.Model{
		ID: "m1", Endpoint: agentloop.Endpoint{Kind: agentloop.OpenAIResponses},
	}}
	ev := mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: 1, Step: 1, RequestSeq: 2, Provider: route.Provider, Model: route.Model.ID,
		API: string(route.Model.Endpoint.Kind), ReplayScope: route.ReplayScope(),
		Fault: &event.Fault{HistoryRefusal: event.HistoryRefusedPlain},
	})
	ev.Seq = 3
	var observed bool
	s := session{
		d: &Driver{cfg: Config{Stepped: func(_ uuid.UUID, _ core.State, e core.Event) {
			if _, ok := e.(core.ContextFull); ok {
				observed = true
				panic("history repair reached core")
			}
		}}},
		state: core.State{Seq: 3, Shown: 2}, routes: []modelcall.Route{route},
		model: &modelRun{},
	}
	s.window.Append(ev)
	if got := s.window.RefusedHistory(reqctx.RouteTarget(route)); got.Seq != ev.Seq {
		t.Fatalf("fixture has no refusal to repair: %+v", got)
	}
	try := func() (attempted bool) {
		defer func() {
			if p := recover(); p != nil {
				if p != "history repair reached core" {
					panic(p)
				}
				attempted = true
			}
		}()
		if err := s.repairRefusedHistory(); err != nil {
			t.Fatal(err)
		}
		return false
	}
	if try() || observed {
		t.Fatal("history repair overtook the in-flight manual compaction")
	}
	s.model = nil
	if !try() {
		t.Fatal("control did not try history repair after the manual run left")
	}
}

func TestRewindSettlesHeldManualCompactionBeforeCut(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("answered"), nil }
	manual := gatedAutomaticCompaction{started: make(chan struct{}), release: make(chan struct{}), cancelled: make(chan struct{})}
	r.start("driver", func(c *Config) { c.CompactAt = 0 }, WithCompactionMethods(manual))
	defer func() {
		select {
		case <-manual.release:
		default:
			close(manual.release)
		}
	}()
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	point := r.send(sid, "first", "first")
	r.await(sid, "first turn finished", turnEnded(1))
	r.send(sid, "second", "second")
	r.await(sid, "second turn finished", turnEnded(2))
	ctx := testwait.Context(t)
	seq, _, err := r.log.AppendInput(ctx, sid, testOwner, mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: "held-manual", Method: event.MethodNewWindow}), sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "manual compaction started", manual.started)
	head := r.head(sid).HeadSeq
	rewindSeq, _, err := r.log.AppendInput(ctx, sid, testOwner, mustEvent(t, event.KindRewindRequested, event.AuthorGateway,
		event.RewindRequested{HeadSeq: head, ToSeq: point}), sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the rewind cancelled the held manual worker", manual.cancelled)
	if got := r.head(sid); got.HeadSeq != rewindSeq || !got.CompactPending {
		t.Fatalf("during held cancellation: head %d pending %t, want rewind request %d and pending manual",
			got.HeadSeq, got.CompactPending, rewindSeq)
	}
	close(manual.release)
	rewound := r.await(sid, "rewind checkpoint committed", func(ev event.Event) bool {
		return ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method == event.MethodRewind
	})
	settled := r.await(sid, "the cancelled manual request settled", func(ev event.Event) bool {
		return ev.Kind == event.KindCompactionFailed && decode[event.CompactionFailed](t, ev).RequestSeq == seq
	})
	if settled.Seq <= rewindSeq || settled.Seq >= rewound.Seq ||
		!strings.Contains(decode[event.CompactionFailed](t, settled).Reason, "cancel") {
		t.Fatalf("rewind request %d, manual failure %d, rewind checkpoint %d: want manual cancellation before the cut",
			rewindSeq, settled.Seq, rewound.Seq)
	}
	if got := r.head(sid); got.CheckpointSeq != rewound.Seq || got.CompactPending {
		t.Fatalf("checkpoint head = %d, manual pending = %t; want rewind head %d and settled manual request", got.CheckpointSeq, got.CompactPending, rewound.Seq)
	}
}
