//go:build linux

package driver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A soft compaction keeps as much of the newest part as Oh My Pi's prepareCompaction does: the keep
// the deployment sets, or what the recovery band (80% of the compaction size) leaves after the
// reserve floor, or half the band where the floor fills it, never less than 1, then divided by how
// many times its estimate the provider counted, when that is above 1; an unknown window leaves the
// keep, and a keep of 0 keeps none.
func TestASoftCompactionKeepsTheTailOhMyPiKeeps(t *testing.T) {
	for _, c := range []struct {
		keep, at, window int
		ratio            float64
		want             int
	}{
		{20000, 170000, 200000, 0, 20000},
		{20000, 6800, 8000, 0, 4240},
		{20000, 1000, 8000, 0, 400},
		{20000, 1, 8000, 0, 1},
		{20000, 1, 0, 0, 20000},
		{0, 170000, 200000, 0, 0},
		{20000, 170000, 200000, 2, 10000},
		{20000, 170000, 200000, 0.5, 20000},
	} {
		if got := keepRecentTokens(c.keep, c.at, c.window, c.ratio); got != c.want {
			t.Errorf("keepRecentTokens(%d, %d, %d, %g) = %d; want %d", c.keep, c.at, c.window, c.ratio, got, c.want)
		}
	}
}

// A compaction asked for before a model call leaves the result the call is about to show out of
// the checkpoint, so each request shows the newest result as the executor recorded it for the
// model, whichever method ran, as Oh My Pi keeps the newest assistant message and its results: a
// checkpoint that covered it would have shown a placeholder or a summary of an output the model
// never read. Compaction runs before every call, shake first, with nothing protected beyond the
// core's bound. A large output is clipped only by the executor's cap on what one output keeps for
// the model, never by a compaction; a small one is shown whole.
func TestACompactionLeavesAnUnreadResultForTheModel(t *testing.T) {
	t.Parallel()
	for _, size := range []int{3000, 64 << 10} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, rigOptions{lease: 2 * time.Second})
			const prompt = "You code."
			r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [shake, soft]\n---\n" + prompt + "\n")
			var mu sync.Mutex
			var shown []string
			step := 0
			r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
				if req.system != prompt {
					return say("The coder made output."), nil
				}
				mu.Lock()
				defer mu.Unlock()
				n := step
				step++
				if results := req.results(); n > 0 && len(results) > 0 {
					shown = append(shown, results[len(results)-1].text)
				}
				if n < 2 {
					return calls(toolCall{fmt.Sprintf("c%d", n), "bash",
						fmt.Sprintf(`{"command":"head -c %d /dev/zero | tr '\\0' %c"}`, size, 'x'+n)}), nil
				}
				return say("done"), nil
			}
			r.start("driver", func(c *Config) { c.CompactAt, c.ShakeProtectTokens, c.ShakeMinSavings = 1, 1, 1 })
			sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
			r.send(sid, "d1", "make output")
			if b := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1))); b.Code != event.CodeDone {
				t.Fatalf("turn 1 ended %s; want done", b.Code)
			}
			var checkpoints int
			var recorded []string
			for _, ev := range r.events(sid) {
				switch ev.Kind {
				case event.KindCheckpoint:
					if decode[event.Checkpoint](t, ev).Method != event.MethodOpen {
						checkpoints++
					}
				case event.KindToolResult:
					var text string
					for _, c := range decode[event.ToolResult](t, ev).Result.Content {
						text += c.Text
					}
					recorded = append(recorded, text)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if checkpoints < 2 || !slices.Equal(shown, recorded) {
				t.Fatalf("%d compactions; the steps after the calls were shown %d results; want a compaction before each step and each newest result as recorded", checkpoints, len(shown))
			}
			for i, out := range shown {
				whole := strings.Repeat(string(rune('x'+i)), size)
				if strings.Contains(out, "cleared at a compaction") || (size < 16<<10) != (out == whole) {
					t.Errorf("step %d was shown %d bytes %.80q; want the result as recorded for the model, whole when small", i+2, len(out), out)
				}
			}
		})
	}
}

// A shake that clears an output but leaves the request above the compaction size falls through to
// the next method, as Oh My Pi's auto-shake does when the context stays above its threshold: the
// third step's compaction can clear the first call's output, which the second step read, but the
// compaction size of 1 token stays out of reach, so soft writes the checkpoint and the shake's
// attempt says what it left. The driver keeps no tail (KeepRecentTokens 0), so soft's checkpoint is
// the smaller. Control: a driver that takes any shake writes the shake's checkpoint.
func TestAShakeThatLeavesTheRequestTooLargeFallsThrough(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	const prompt = "You code."
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [shake, soft]\n---\n" + prompt + "\n")
	var step atomic.Int32
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.system != prompt {
			return say("The coder read two outputs."), nil
		}
		if n := step.Add(1) - 1; n < 2 {
			return calls(toolCall{fmt.Sprintf("c%d", n), "bash", `{"command":"head -c 3000 /dev/zero | tr '\\0' x"}`}), nil
		}
		return say("done"), nil
	}
	r.start("driver", func(c *Config) { c.CompactAt, c.ShakeProtectTokens, c.ShakeMinSavings = 1, 1, 1 })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "make output")
	if b := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1))); b.Code != event.CodeDone {
		t.Fatalf("turn 1 ended %s; want done", b.Code)
	}
	var last event.Checkpoint
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindCheckpoint {
			last = decode[event.Checkpoint](t, ev)
		}
	}
	var shakeLeft bool
	for _, a := range last.Attempts {
		shakeLeft = shakeLeft || (a.Method == event.MethodShake && strings.Contains(a.Reason, "left the request"))
	}
	if last.Method != event.MethodSoft || !shakeLeft {
		t.Fatalf("the last checkpoint is %s with attempts %+v; want soft, after a shake that left the request too large", last.Method, last.Attempts)
	}
}

// A window whose fixed part (here a system prompt of about 1,100 tokens) alone passes 80% of the
// compaction size makes no compaction, since none can make room: no checkpoint that only copies the
// window and no compaction_failed at each step, and the turn goes on to its end, as Oh My Pi's
// fixed-context dead end skips threshold compaction. The driver keeps the binary's settings.
func TestAFixedPartAboveTheCompactionSizeMakesNoCompaction(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	prompt := "You code. " + strings.Repeat("Follow the house rules. ", 180)
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [shake, soft]\n---\n" + prompt + "\n")
	var step atomic.Int32
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if n := step.Add(1) - 1; n < 5 {
			return calls(toolCall{fmt.Sprintf("c%d", n), "bash", `{"command":"printf step"}`}), nil
		}
		return say("done"), nil
	}
	r.start("driver", func(c *Config) {
		withContextWindow(8000, "m1")(c)
		c.CompactAt = 600
		c.ShakeProtectTokens, c.ShakeMinSavings, c.KeepRecentTokens = DefaultShakeProtectTokens, DefaultShakeMinSavings, DefaultKeepRecentTokens
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "work")
	if b := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1))); b.Code != event.CodeDone {
		t.Fatalf("turn 1 ended %s; want done", b.Code)
	}
	var compactions []string
	for _, ev := range r.events(sid) {
		switch {
		case ev.Kind == event.KindCompactionFailed:
			compactions = append(compactions, "compaction_failed: "+decode[event.CompactionFailed](t, ev).Reason)
		case ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method != event.MethodOpen:
			compactions = append(compactions, "checkpoint "+string(decode[event.Checkpoint](t, ev).Method))
		}
	}
	if len(compactions) != 0 {
		t.Fatalf("the turn wrote %q; want no compaction while the fixed part alone passes the recovery band", compactions)
	}
}

// A request past the compaction size that no method can make smaller makes no compaction, and the
// turn goes on while the request fits the model's window, as Oh My Pi's threshold check skips the
// compaction when prepareCompaction finds nothing to summarize and the shake nothing to drop. With
// the binary's settings on a 20,000-token window compacting at 17,000, soft keeps the newest 6,800
// tokens word for word (half the recovery band, which the 16,384-token reserve floor fills), and the
// two prompts of about 3,200 tokens each fit that tail; the shake protects them all; the system
// prompt of about 11,100 tokens stays under the recovery band. A compaction there would write
// compaction_failed and end turn 2 context_overflow, although its request fits the window.
func TestARequestNoMethodCanShrinkMakesNoCompaction(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	prompt := "You code. " + strings.Repeat("Follow the house rules. ", 1850)
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [shake, soft]\n---\n" + prompt + "\n")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("ok"), nil }
	r.start("driver", func(c *Config) {
		withContextWindow(20000, "m1")(c)
		c.CompactAt = 17000
		c.ShakeProtectTokens, c.ShakeMinSavings, c.KeepRecentTokens = DefaultShakeProtectTokens, DefaultShakeMinSavings, DefaultKeepRecentTokens
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	for turn, text := range []string{strings.Repeat("abcd", 3200), strings.Repeat("efgh", 3200)} {
		r.send(sid, fmt.Sprintf("d%d", turn+1), text)
		if b := decode[event.TurnEnded](t, r.await(sid, fmt.Sprintf("turn %d to end", turn+1), turnEnded(turn+1))); b.Code != event.CodeDone {
			t.Fatalf("turn %d ended %s; want done", turn+1, b.Code)
		}
	}
	var compactions []string
	for _, ev := range r.events(sid) {
		switch {
		case ev.Kind == event.KindCompactionFailed:
			compactions = append(compactions, "compaction_failed: "+decode[event.CompactionFailed](t, ev).Reason)
		case ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method != event.MethodOpen:
			compactions = append(compactions, "checkpoint "+string(decode[event.Checkpoint](t, ev).Method))
		}
	}
	if len(compactions) != 0 {
		t.Fatalf("the turns wrote %q; want no compaction while no method can make the request smaller", compactions)
	}
	if got := r.model.seen(); len(got) != 2 {
		t.Fatalf("the model was called %d times; want one call for each turn", len(got))
	}
}

// A client's compact request read during a model call whose reply the context window cuts is
// carried out before the step is called again: the retry goes out compacted, after the summary,
// not as the same request that was cut.
func TestAStepCutByTheWindowWaitsForAQueuedCompaction(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Minute})
	const prompt = "You code."
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [soft]\n---\n" + prompt + "\n")
	inCall, release := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var order []string
	var mains atomic.Int32
	var summarized atomic.Bool
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.system != prompt {
			mu.Lock()
			order = append(order, "summary")
			mu.Unlock()
			summarized.Store(true)
			return say("SUMMARY"), nil
		}
		n := mains.Add(1)
		mu.Lock()
		order = append(order, fmt.Sprintf("main%d", n))
		mu.Unlock()
		switch {
		case n == 1:
			return calls(toolCall{"first", "bash", `{"command":"printf x"}`}), nil
		case n == 2:
			close(inCall)
			select {
			case <-release:
			case <-ctx.Done():
				return agentloop.CallResult{}, ctx.Err()
			}
			return agentloop.CallResult{Fault: agentloop.FaultLength, FinishRaw: "model_context_window_exceeded"}, nil
		case !summarized.Load():
			return agentloop.CallResult{Fault: agentloop.FaultLength, FinishRaw: "model_context_window_exceeded"}, nil
		}
		return say("done"), nil
	}
	r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "go", "go")
	testwait.Receive(t, "the second model request", inCall)
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: "compact-during-call", Method: event.MethodSoft}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	close(release)
	end := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1)))
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"main1", "main2", "summary", "main3"}; end.Code != event.CodeDone || !slices.Equal(order, want) {
		t.Fatalf("turn 1 ended %s with calls %v; want done with calls %v", end.Code, order, want)
	}
}

func softSummaryRig(t *testing.T, summary func(ctx context.Context) (agentloop.CallResult, error), tweak func(*Config)) (*rig, uuid.UUID) {
	return softSummaryRigWithMode(t, summary, func(_ *rig, c *Config) { tweak(c) })
}

func softSummaryRigWithMode(t *testing.T, summary func(ctx context.Context) (agentloop.CallResult, error), tweak func(*rig, *Config)) (*rig, uuid.UUID) {
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	const prompt = "You code."
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [soft]\n---\n" + prompt + "\n")
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.system != prompt {
			return summary(ctx)
		}
		if len(req.results()) == 0 {
			return calls(toolCall{"c", "bash", `{"command":"printf ok"}`}), nil
		}
		return say("done"), nil
	}
	r.start("driver", func(c *Config) {
		c.CompactAt = 1
		tweak(r, c)
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "go")
	return r, sid
}

func TestAutomaticCompactionSettlesBeforeStoppedTurnEnd(t *testing.T) {
	t.Parallel()
	for _, split := range []bool{false, true} {
		t.Run(fmt.Sprintf("split=%v", split), func(t *testing.T) {
			t.Parallel()
			testAutomaticCompactionStop(t, split)
		})
	}
}

func testAutomaticCompactionStop(t *testing.T, split bool) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	r, sid := softSummaryRigWithMode(t, func(ctx context.Context) (agentloop.CallResult, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
			return say("summary"), nil
		case <-ctx.Done():
			return agentloop.CallResult{}, ctx.Err()
		}
	}, func(r *rig, c *Config) {
		c.ModelTime = 30 * time.Second
		if !split {
			return
		}
		handler, err := command.Handler(r.exec, "token")
		if err != nil {
			t.Fatal(err)
		}
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatal(err)
		}
		server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
		server.Start()
		t.Cleanup(server.Close)
		client := command.NewClient(server.URL, "token", server.Client())
		c.Executor = func(context.Context, string) (command.Commander, error) { return client, nil }
		c.CurrentExecutor = func(context.Context, string) (command.Commander, error) { return client, nil }
	})
	testwait.Receive(t, "the automatic summary call", started)
	manual := mustEvent(t, event.KindCompactRequested, event.AuthorGateway, event.CompactRequested{DeliveryID: "manual-during-summary", Method: event.MethodSoft})
	manualSeq, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, manual, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	requestsBeforeStop := len(r.model.seen())
	stop := mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-during-summary"})
	stopSeq, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, stop, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	// The turn's tool ran, so the stop waits for this executor's evidence, which a rig with no
	// delegated cgroup cannot give. A reboot's fence ends that wait, as it does in production.
	r.await(sid, "the driver to ask for evidence", kind(event.KindEvidenceAsked))
	r.fenceByNewBoot(sid)
	complete := r.awaitStopComplete(sid, "the stop to complete")
	var outcomeSeq, manualEndSeq, turnEndSeq int64
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindCompactionFailed:
			failed := decode[event.CompactionFailed](t, ev)
			if failed.RequestSeq == manualSeq && failed.Reason == event.ReasonStopping {
				manualEndSeq = ev.Seq
			}
		case event.KindCheckpoint:
			cp := decode[event.Checkpoint](t, ev)
			if cp.Method != event.MethodOpen && cp.RequestSeq == 0 {
				outcomeSeq = ev.Seq
			}
		case event.KindTurnEnded:
			if decode[event.TurnEnded](t, ev).Turn == 1 {
				turnEndSeq = ev.Seq
			}
		}
	}
	if outcomeSeq <= stopSeq || manualEndSeq <= outcomeSeq || complete.Seq <= manualEndSeq || turnEndSeq <= outcomeSeq {
		t.Fatalf("stop %d, automatic outcome %d, manual outcome %d, turn end %d, completion %d; want automatic outcome then matching manual outcome before completion", stopSeq, outcomeSeq, manualEndSeq, turnEndSeq, complete.Seq)
	}
	if h := r.head(sid); h.CompactPending {
		t.Fatalf("manual request %d remained pending at stop completion", manualSeq)
	}
	if got := len(r.model.seen()); got != requestsBeforeStop {
		t.Fatalf("sent %d requests after stop; want none", got-requestsBeforeStop)
	}
}

// A cancel request read while a soft compaction's summary call runs stops the summary at once, as
// it stops a model call: the summary runs beside the session's loop, which goes on reading the log.
// The compaction ends compaction_failed and the turn ends cancelled, long before the summary's
// time bound.
func TestACancelStopsASoftSummaryAtOnce(t *testing.T) {
	t.Parallel()
	started, stopped := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r, sid := softSummaryRig(t, func(ctx context.Context) (agentloop.CallResult, error) {
		once.Do(func() { close(started) })
		<-ctx.Done()
		close(stopped)
		return agentloop.CallResult{}, ctx.Err()
	}, func(c *Config) { c.ModelTime = 30 * time.Second })
	testwait.Receive(t, "the soft compaction's summary call", started)
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCancelRequested, event.AuthorGateway,
		event.CancelRequested{DeliveryID: "stop"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	testwait.ReceiveWithin(t, 5*time.Second, "the summary call's end", "a cancel stops the summary call as it stops a model call", stopped)
	var end event.TurnEnded
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "turn 1 to end", func() bool {
		for _, ev := range r.events(sid) {
			if turnEnded(1)(ev) {
				end = decode[event.TurnEnded](t, ev)
				return true
			}
		}
		return false
	})
	var failed *event.CompactionFailed
	for _, ev := range r.events(sid) {
		if f, ok := ranCompactionFailed(t, ev); ok {
			failed = &f
		}
	}
	if end.Code != event.CodeCancelled || failed == nil || !strings.Contains(failed.Reason, "cancel") {
		t.Fatalf("turn 1 ended %s, compaction failed %+v; want cancelled, after a compaction_failed naming the cancel", end.Code, failed)
	}
}

// A soft compaction whose summary never comes fails when its summary call reaches the bound of one
// model attempt (ModelTime), with the soft attempt in its compaction_failed: the loop is not held
// past it.
func TestASoftSummaryCallEndsAtItsModelTime(t *testing.T) {
	t.Parallel()
	const bound = 500 * time.Millisecond
	started := make(chan time.Time, 1)
	r, sid := softSummaryRig(t, func(ctx context.Context) (agentloop.CallResult, error) {
		select {
		case started <- time.Now():
		default:
		}
		<-ctx.Done()
		return agentloop.CallResult{}, ctx.Err()
	}, func(c *Config) { c.ModelTime = bound })
	began := testwait.Receive(t, "the soft compaction's summary call", started)
	var failed event.CompactionFailed
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the compaction to fail", func() bool {
		for _, ev := range r.events(sid) {
			if f, ok := ranCompactionFailed(t, ev); ok {
				failed = f
				return true
			}
		}
		return false
	})
	took := time.Since(began)
	if len(failed.Attempts) != 1 || failed.Attempts[0].Method != event.MethodSoft || took < bound || took > bound+3*time.Second {
		t.Fatalf("the compaction failed after %s with attempts %+v; want the soft attempt ended at its %s bound", took, failed.Attempts, bound)
	}
	if b := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1))); b.Code != event.CodeContextOverflow {
		t.Fatalf("turn 1 ended %s; want context_overflow after its compaction failed", b.Code)
	}
}

func ranCompactionFailed(t *testing.T, ev event.Event) (event.CompactionFailed, bool) {
	if ev.Kind != event.KindCompactionFailed {
		return event.CompactionFailed{}, false
	}
	f := decode[event.CompactionFailed](t, ev)
	return f, f.Reason != event.ReasonNothingToCompact
}
