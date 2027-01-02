//go:build linux

package driver

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Where an executor cannot collect evidence — no delegated cgroup subtree, so it can read no
// group that is the session's to kill — its refusal must leave the incarnation owing evidence,
// and the stop must wait rather than complete on an unproven reading. Such an incarnation
// registers fence_only, and the only way out is an authenticated fence.
//
// The fence this test uses is a host's reboot, which the log admits only for the same executor
// on the same machine with a different boot. The negative halves are the point: a restart on the
// same boot fences nothing, and the fence is not attempted while the old work could still run.
// The fixture changes a boot identifier of its own, never a real one, and keeps a process of its
// own outside the session to prove the stop killed the session's tool and nothing else.
func TestOnlyANewBootFencesAStopWhoseEvidenceCannotBeCollected(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second, evidence: "fence_only"})

	r.agent("coder", "You code.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) {
		return calls(toolCall{"call", "bash", `{"command":"sleep 300"}`}), nil
	}
	survivor := exec.Command("sleep", "300")
	if err := survivor.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = survivor.Process.Kill(); _, _ = survivor.Process.Wait() })
	r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "start", "go")
	started := decode[event.ToolStarted](t, r.await(sid, "the tool to start", kind(event.KindToolStarted)))
	incarnation := r.incarnation
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindStopRequested,
		event.AuthorGateway, event.StopRequested{DeliveryID: "stop"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	r.await(sid, "the driver to ask for evidence", kind(event.KindEvidenceAsked))
	status, err := r.log.StopStatus(testwait.Context(t), sid)
	if err != nil || len(status.Pending) != 1 || len(status.AwaitingEvidence) == 0 {
		t.Fatalf("stop status %+v, %v; want the stop pending and an incarnation owing evidence", status, err)
	}
	if slices.ContainsFunc(r.events(sid), kind(event.KindStopComplete)) {
		t.Fatal("the stop completed while the evidence was still owed")
	}
	// The old work must be gone, and only it, before the fixture claims a new boot.
	testwait.Eventually(t, "the session's tool to be gone", func() bool {
		return syscall.Kill(started.PID, 0) == syscall.ESRCH
	})
	if err := syscall.Kill(survivor.Process.Pid, 0); err != nil {
		t.Fatalf("the process outside the session did not survive the stop: %v", err)
	}
	fencer := sessionlog.OpenLoginForTest(t, testwait.Context(t), r.log, r.dsn, "agentsession_executor")
	fence := sessionlog.Fence{ExecutorID: r.ws.ExecutorID, Incarnation: incarnation,
		HostRef: r.hostRef, Method: "host_rebooted", Proof: execToken}
	r.registerExecutorOn("http://127.0.0.1:1", execToken, r.hostRef)
	if _, _, err := fencer.FenceExecutor(testwait.Context(t), fence); err == nil {
		t.Fatal("a restart on the same boot fenced the old incarnation; want a refusal")
	}
	if slices.ContainsFunc(r.events(sid), kind(event.KindCallsFenced)) {
		t.Fatal("a restart on the same boot wrote calls_fenced")
	}
	r.registerExecutorOn("http://127.0.0.1:1", execToken, "host:"+strings.ReplaceAll(t.Name(), "/", "-")+":boot-2")
	fenced, sessions, err := fencer.FenceExecutor(testwait.Context(t), fence)
	if err != nil || fenced == 0 || !slices.Contains(sessions, sid) {
		t.Fatalf("the fence after a new boot answered %d, %v, %v; want this session fenced", fenced, sessions, err)
	}
	r.await(sid, "the fence of the old incarnation", kind(event.KindCallsFenced))
	r.await(sid, "the stop to complete", kind(event.KindStopComplete))
	var completions, fences int
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindStopComplete:
			completions++
		case event.KindCallsFenced:
			fences++
		}
	}
	if completions != 1 || fences != 1 {
		t.Errorf("the log holds %d stop completions and %d fences; want one of each", completions, fences)
	}
}

func TestStopAbortsTheModelCall(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	started := make(chan struct{})
	r.model.script = func(ctx context.Context, _ request) (agentloop.CallResult, error) {
		close(started)
		<-ctx.Done()
		return agentloop.CallResult{Step: agentloop.Step{Usage: agentloop.Usage{
			Input: 41, Output: 9, CostUSD: 0.25, Metered: true, Estimated: true,
		}}}, ctx.Err()
	}
	r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "start", "work")
	testwait.Receive(t, "the model request", started)
	stop := mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-model"})
	stopSeq, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, stop, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	ended := r.await(sid, "turn end", turnEnded(1))
	complete := r.await(sid, "stop completion", kind(event.KindStopComplete))
	var chargeSeq int64
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindModelReply:
			if ev.Seq > stopSeq {
				t.Fatalf("model reply at %d after stop %d", ev.Seq, stopSeq)
			}
		case event.KindModelCharge:
			c := decode[event.ModelCharge](t, ev)
			if chargeSeq != 0 || c.AttemptID == "" || c.Turn != 1 || c.Step != 1 || c.Usage.Input != 41 ||
				c.Usage.Output != 9 || c.Usage.CostUSD != 0.25 || !c.Usage.Metered || !c.Usage.Estimated {
				t.Fatalf("invalid or duplicate charge: %+v", c)
			}
			chargeSeq = ev.Seq
		}
	}
	end := decode[event.TurnEnded](t, ended)
	if chargeSeq <= stopSeq || ended.Seq <= chargeSeq || complete.Seq <= ended.Seq || end.Code != event.CodeCancelled ||
		end.Usage.Input != 41 || end.Usage.Output != 9 || end.Usage.CostUSD != 0.25 || !end.Usage.Estimated {
		t.Fatalf("stop %d, charge %d, end %d, completion %d, end body %+v", stopSeq, chargeSeq, ended.Seq, complete.Seq, end)
	}
}

type heldChildResultLog struct {
	sessionlog.Log
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (l *heldChildResultLog) AppendInput(ctx context.Context, sid uuid.UUID, actor event.Actor, ev event.Event, opts sessionlog.AppendOpts) (int64, bool, error) {
	if ev.Kind == event.KindInput {
		b, err := event.Decode[event.Input](ev.Body)
		if err != nil {
			return 0, false, err
		}
		if b.Source == event.SourceChildResult {
			l.once.Do(func() { close(l.started) })
			select {
			case <-l.release:
			case <-ctx.Done():
				return 0, false, ctx.Err()
			}
		}
	}
	return l.Log.AppendInput(ctx, sid, actor, ev, opts)
}

func TestSendResultDuringStop(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Minute})
	r.agent("lead", "lead")
	r.agent("worker", "worker")
	held := &heldChildResultLog{Log: r.log, started: make(chan struct{}), release: make(chan struct{})}
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		switch req.system {
		case "lead":
			if len(req.results()) == 0 {
				return calls(toolCall{"spawn", "task", `{"agent":"worker","task":"work"}`}), nil
			}
			return say("waiting"), nil
		case "worker":
			if len(req.results()) == 0 {
				return calls(toolCall{"result", "send_result", `{"text":"completed work"}`}), nil
			}
			return say("done"), nil
		default:
			t.Fatalf("unexpected system %q", req.system)
			return agentloop.CallResult{}, nil
		}
	}
	r.start("driver", func(c *Config) { c.Log = held })
	parent := r.session(sessionlog.SessionSpec{Agent: "lead", Tools: []string{"task"}, Depth: 2})
	r.send(parent, "start", "work")
	testwait.Receive(t, "the child result to reach the log", held.started)
	children, err := r.log.Children(testwait.Context(t), parent)
	if err != nil || len(children) != 1 {
		t.Fatalf("children = %v, %v", children, err)
	}
	child := children[0]
	stop := mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-parent"})
	parentStop, _, err := r.log.AppendInput(testwait.Context(t), parent, testOwner, stop, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	r.await(child, "the child stop", kind(event.KindStopRequested))
	close(held.release)
	result := r.await(parent, "the late child result", func(ev event.Event) bool {
		return ev.Kind == event.KindInput && decode[event.Input](t, ev).Source == event.SourceChildResult
	})
	input := decode[event.Input](t, result)
	if input.Wake || input.SettledBy != parentStop || result.Actor != event.SessionActor(child) || input.SourceCall == "" {
		t.Fatalf("late result %+v with actor %s; want child %s, settled by the parent's stop %d", input, result.Actor, child, parentStop)
	}
	r.awaitStopComplete(child, "the child stop completion")
	r.awaitStopComplete(parent, "the parent stop completion")
}

func TestSendResultIsTheOnlyResult(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Minute})
	r.agent("lead", "lead")
	r.agents["worker"] = []byte("---\nname: worker\nmodel: [fake/m1]\ntools: [bash]\n---\nworker\n")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.system == "lead" {
			if len(req.results()) == 0 {
				return calls(
					toolCall{"silent", "task", `{"agent":"worker","task":"silent"}`},
					toolCall{"sender", "task", `{"agent":"worker","task":"send"}`},
				), nil
			}
			return say("waiting"), nil
		}
		if req.system == "worker" {
			if strings.Contains(req.userText(), "silent") {
				return say("silent child finished"), nil
			}
			if len(req.results()) == 0 {
				return calls(toolCall{"result", "send_result", `{"text":"explicit result"}`}), nil
			}
			return say("sender finished"), nil
		}
		t.Fatalf("unexpected system %q", req.system)
		return agentloop.CallResult{}, nil
	}
	r.start("driver", nil)
	parent := r.session(sessionlog.SessionSpec{Agent: "lead", Tools: []string{"task"}, Depth: 2})
	r.send(parent, "start", "work")
	r.await(parent, "the first parent turn", turnEnded(1))
	children, err := r.log.Children(testwait.Context(t), parent)
	if err != nil || len(children) != 2 {
		t.Fatalf("children = %v, %v", children, err)
	}
	var silent uuid.UUID
	for _, child := range children {
		initial := r.await(child, "the child task", func(ev event.Event) bool {
			return ev.Kind == event.KindInput && decode[event.Input](t, ev).Source == event.SourceParent
		})
		for _, item := range decode[event.Input](t, initial).Items {
			for _, part := range item.Content {
				if strings.Contains(part.Text, "silent") {
					silent = child
				}
			}
		}
		r.await(child, "the child turn", turnEnded(1))
	}
	if silent == uuid.Nil {
		t.Fatal("no silent child was identified")
	}
	results := 0
	for _, ev := range r.events(parent) {
		if ev.Kind != event.KindInput || decode[event.Input](t, ev).Source != event.SourceChildResult {
			continue
		}
		results++
		if ev.Actor == event.SessionActor(silent) {
			t.Fatal("the parent got input from a child that sent no result")
		}
	}
	if results != 1 {
		t.Fatalf("parent got %d child results; want exactly the explicit result", results)
	}
	for _, req := range r.model.seen() {
		if req.system == "lead" && slices.Contains(req.tools, "send_result") {
			t.Fatalf("root offered send_result: %v", req.tools)
		}
		if req.system == "worker" && !slices.Contains(req.tools, "send_result") {
			t.Fatalf("child with tools [bash] omitted send_result: %v", req.tools)
		}
	}
}

type lostChargeAckLog struct {
	sessionlog.Log
	committed chan struct{}
	once      atomic.Bool
}

func (l *lostChargeAckLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	seqs, err := l.Log.Write(ctx, sid, epoch, evs...)
	if err == nil && len(evs) == 1 && evs[0].Kind == event.KindModelCharge && l.once.CompareAndSwap(false, true) {
		close(l.committed)
		return nil, errors.New("injected lost charge acknowledgement")
	}
	return seqs, err
}

func TestStoppedChargeSurvivesTakeover(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 3 * time.Second})
	r.agent("coder", "You code.")
	started := make(chan struct{})
	r.model.script = func(ctx context.Context, _ request) (agentloop.CallResult, error) {
		close(started)
		<-ctx.Done()
		return agentloop.CallResult{Step: agentloop.Step{Usage: agentloop.Usage{
			Input: 41, Output: 9, CostUSD: 0.25, Metered: true, Estimated: true,
		}}}, ctx.Err()
	}
	log := &lostChargeAckLog{Log: r.log, committed: make(chan struct{})}
	_, stopFirst := r.start("first", func(c *Config) { c.Log = log })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "start", "work")
	testwait.Receive(t, "the model request", started)
	stop := mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-model"})
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, stop, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the committed charge with its acknowledgement lost", log.committed)
	stopFirst()
	r.awaitRelease(sid)
	r.start("second", nil)
	ended := decode[event.TurnEnded](t, r.await(sid, "the recovered turn end", turnEnded(1)))
	r.await(sid, "the recovered stop completion", kind(event.KindStopComplete))
	charges := 0
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindModelCharge {
			charges++
		}
	}
	if charges != 1 || ended.Code != event.CodeCancelled || ended.Usage.Input != 41 || ended.Usage.Output != 9 ||
		ended.Usage.CostUSD != 0.25 || !ended.Usage.Metered || !ended.Usage.Estimated || len(r.model.seen()) != 1 {
		t.Fatalf("after takeover: %d charges, end %+v, %d provider sends", charges, ended, len(r.model.seen()))
	}
}

type retriedReplyBatchLog struct {
	sessionlog.Log
	result   chan batchRetryResult
	once     atomic.Bool
	observed batchRetryResult
}

type batchRetryResult struct {
	first, retry []int64
	stopSeq      int64
	conflict     error
	err          error
}

func (l *retriedReplyBatchLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	if len(evs) != 2 || evs[0].Kind != event.KindModelReply || evs[1].Kind != event.KindToolPlanned {
		return l.Log.Write(ctx, sid, epoch, evs...)
	}
	if l.once.CompareAndSwap(false, true) {
		l.observed.first, l.observed.err = l.Log.Write(ctx, sid, epoch, evs...)
		if l.observed.err != nil {
			l.result <- l.observed
			return nil, l.observed.err
		}
		stop, err := event.New(event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-after-batch"})
		if err != nil {
			return nil, err
		}
		l.observed.stopSeq, _, l.observed.err = l.Log.AppendInput(ctx, sid, testOwner, stop, sessionlog.AppendOpts{})
		if l.observed.err != nil {
			l.result <- l.observed
			return nil, l.observed.err
		}
		return nil, sessionlog.ErrCommitOutcomeUnknown
	}
	observed := l.observed
	observed.retry, observed.err = l.Log.Write(ctx, sid, epoch, evs...)
	if observed.err == nil {
		plan, err := event.Decode[event.ToolPlanned](evs[1].Body)
		if err != nil {
			return nil, err
		}
		plan.Name = "different-tool"
		changed, err := event.New(event.KindToolPlanned, event.AuthorDriver, plan)
		if err != nil {
			return nil, err
		}
		_, observed.conflict = l.Log.Write(ctx, sid, epoch, evs[0], changed)
	}
	l.result <- observed
	return observed.retry, observed.err
}

func TestLostReplyPlanAcknowledgementAfterStop(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Minute})
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, _ request) (agentloop.CallResult, error) {
		return calls(toolCall{"c", "bash", `{"command":"printf must-not-run"}`}), nil
	}
	log := &retriedReplyBatchLog{Log: r.log, result: make(chan batchRetryResult, 1)}
	r.start("driver", func(c *Config) { c.Log = log })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "start", "work")
	got := testwait.Receive(t, "the lost acknowledgement and batch retry", log.result)
	if got.err != nil || len(got.first) != 2 || !slices.Equal(got.first, got.retry) ||
		!errors.Is(got.conflict, sessionlog.ErrAttemptConflict) {
		t.Fatalf("batch first %v retry %v stop %d conflict %v error %v", got.first, got.retry, got.stopSeq, got.conflict, got.err)
	}
	r.await(sid, "the stop to complete", kind(event.KindStopComplete))
	var replies, plans int
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindModelReply:
			replies++
		case event.KindToolPlanned:
			plans++
		case event.KindToolStarted:
			t.Fatalf("tool start at %d after the stop at %d", ev.Seq, got.stopSeq)
		case event.KindModelCharge:
			t.Fatal("the committed reply was also charged")
		}
	}
	if replies != 1 || plans != 1 {
		t.Fatalf("after retry the log holds %d replies and %d plans", replies, plans)
	}
}

func TestNoModelRequestAfterTheStopIsRead(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Minute})
	r.agent("coder", "You code.")
	entered, observed, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var sends atomic.Int32
	r.start("driver", func(c *Config) {
		c.Model = func(ctx context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
			close(entered)
			<-ctx.Done()
			close(observed)
			<-release
			if err := req.BeforeAttempt(context.WithoutCancel(ctx)); err != nil {
				return agentloop.CallResult{}, &agentloop.AttemptGuardError{Err: err}
			}
			sends.Add(1)
			return say("unexpected"), nil
		}
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "start", "work")
	testwait.Receive(t, "the model call before its provider send", entered)
	stop := mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-before-send"})
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, stop, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the driver to observe the stop", observed)
	close(release)
	r.await(sid, "the stop to complete", kind(event.KindStopComplete))
	if sends.Load() != 0 {
		t.Fatalf("a model request was sent after the stop: %d", sends.Load())
	}
}

func TestStartingTurnEndsAtItsStartAfterTheCut(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Minute})
	r.agent("coder", "You code.")
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) {
		return say("unexpected"), nil
	}
	r.start("driver", func(c *Config) {
		c.Stepped = func(_ uuid.UUID, _ core.State, ev core.Event) {
			if input, ok := ev.(core.Input); ok && input.Wake {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
		}
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	inputSeq := r.send(sid, "start", "work")
	testwait.Receive(t, "input to enter the core", entered)
	stop := mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-before-start"})
	stopSeq, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, stop, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	started := r.await(sid, "the admitted turn start", kind(event.KindTurnStarted))
	ended := r.await(sid, "the cancelled turn end", turnEnded(1))
	r.await(sid, "stop completion", kind(event.KindStopComplete))
	body := decode[event.TurnStarted](t, started)
	end := decode[event.TurnEnded](t, ended)
	if inputSeq >= stopSeq || started.Seq <= stopSeq || !slices.Contains(body.InputSeqs, inputSeq) ||
		end.Code != event.CodeCancelled || len(r.model.seen()) != 0 {
		t.Fatalf("input %d stop %d turn start %+v end %+v model calls %d", inputSeq, stopSeq, body, end, len(r.model.seen()))
	}
}

func TestStopClearsOnlyItsInputs(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Minute})
	r.agent("coder", "You code.")
	started := make(chan struct{})
	var calls atomic.Int32
	r.model.script = func(ctx context.Context, _ request) (agentloop.CallResult, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-ctx.Done()
			return agentloop.CallResult{}, ctx.Err()
		}
		return say("done"), nil
	}
	r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	first := r.send(sid, "first", "start")
	testwait.Receive(t, "the first model call", started)
	waiting := r.send(sid, "waiting", "work waiting at the cut")
	stop := mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-cut"})
	stopSeq, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, stop, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	complete := decode[event.StopComplete](t, r.await(sid, "the first stop to complete", kind(event.KindStopComplete)))
	if complete.RequestSeq != stopSeq || !slices.Contains(complete.SettledInputSeqs, waiting) || slices.Contains(complete.SettledInputSeqs, first) {
		t.Fatalf("stop completion %+v; want waiting input %d settled, not starting input %d", complete, waiting, first)
	}
	later := r.send(sid, "later", "new work")
	start := decode[event.TurnStarted](t, r.await(sid, "the next turn", func(ev event.Event) bool {
		return ev.Kind == event.KindTurnStarted && decode[event.TurnStarted](t, ev).Turn == 2
	}))
	r.await(sid, "the next turn to end", turnEnded(2))
	if !slices.Equal(start.InputSeqs, []int64{later}) || calls.Load() != 2 {
		t.Fatalf("next turn inputs %v and %d model calls; want only %d and two calls", start.InputSeqs, calls.Load(), later)
	}
}

// refusedNotStarted is the executor's log with every tool_started refused, as a log that briefly
// fails refuses it, and with each not_started write refused while refuse is set or failures
// remain, so the executor keeps the proof that the call's gate stayed shut. ended counts the
// not_started writes the executor asked for.
type refusedNotStarted struct {
	executor.Log
	refuse   atomic.Bool
	failures atomic.Int32
	ended    atomic.Int32
}

func (l *refusedNotStarted) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	if len(evs) == 1 && evs[0].Kind == event.KindToolStarted {
		return nil, errors.New("injected: the log refused the tool_started")
	}
	return l.Log.Write(ctx, sid, epoch, evs...)
}

func (l *refusedNotStarted) EndNotStarted(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, epoch int64, dir string, attempt *sessionlog.NotStartedAttempt, result event.Event) (int64, bool, error) {
	l.ended.Add(1)
	if l.refuse.Load() || l.failures.Add(-1) >= 0 {
		return 0, false, errors.New("injected: the not_started write failed")
	}
	return l.Log.EndNotStarted(ctx, sid, reporter, epoch, dir, attempt, result)
}

// reopenExecutorWith replaces the rig's executor, before any registration, with one on the same
// directory that reaches the log through log, and registers it on the rig's host.
func (r *rig) reopenExecutorWith(log executor.Log) {
	r.t.Helper()
	_ = r.exec.Close()
	r.execCfg.Log = log
	r.openExecutor()
	r.registerExecutor("http://127.0.0.1:1", execToken)
}

// recordLost answers every call it is asked about missing, as an executor that lost the call's
// record would, so the driver records may_have_run for it. Everything else reaches the executor.
type recordLost struct{ command.Commander }

func (l recordLost) Reconcile(ctx context.Context, rec command.Reconcile) (command.Reconciliation, error) {
	if len(rec.Calls) == 0 {
		return l.Commander.Reconcile(ctx, rec)
	}
	return command.Reconciliation{Live: []string{}, Exited: []string{}, Missing: rec.Calls}, nil
}

// onlyToolResult answers the session's one tool_result, and fails if the session holds another or
// a tool_started: the call's tool never ran in these cases.
func onlyToolResult(t *testing.T, r *rig, sid uuid.UUID) (event.Event, event.ToolResult) {
	t.Helper()
	var results []event.Event
	for _, ev := range r.events(sid) {
		switch ev.Kind {
		case event.KindToolStarted:
			t.Fatalf("seq %d: a tool_started for a call whose tool never ran", ev.Seq)
		case event.KindToolResult:
			results = append(results, ev)
		}
	}
	if len(results) != 1 {
		t.Fatalf("the session holds %d tool results; want one", len(results))
	}
	return results[0], decode[event.ToolResult](t, results[0])
}

func runOneCall(r *rig) {
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if res := req.results(); len(res) > 0 {
			return say("the tool said " + res[0].text), nil
		}
		return calls(toolCall{"call_1", "bash", `{"command":"printf ran > ran"}`}), nil
	}
}

// A Run whose not_started write fails answers the driver with an error that is not a refusal, so
// the driver asks the executor where the call stands. The executor ends the call with the proof it
// kept that the gate stayed shut, through the fenced door, and answers the call exited: the call's
// one result is the executor's not_started, and the driver adds no may_have_run. The Run's abort
// handed the attempt's consumed right off to the helper its reaper named, so the right is closed
// as a handoff, which a stop's drain or a fence must still cover, not as an abort on the executor's
// word. Controls: the reconcile after the failed Run is counted, and the executor asked for a
// second not_started write after the first failed.
func TestAReconcileAfterAFailedRunEndsTheCallWithItsKeptProof(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second, deferRegistration: true})
	log := &refusedNotStarted{Log: r.log}
	log.failures.Store(1)
	r.reopenExecutorWith(log)
	runOneCall(r)
	counted := &countedReconcile{Commander: r.exec}
	r.start("driver", func(c *Config) {
		c.Executor = func(context.Context, string) (command.Commander, error) { return counted, nil }
		c.CurrentExecutor = func(context.Context, string) (command.Commander, error) { return counted, nil }
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "run it")
	r.await(sid, "turn 1 to end", turnEnded(1))

	ev, result := onlyToolResult(t, r, sid)
	if result.Status != event.StatusNotStarted || ev.Author != event.AuthorExecutor {
		t.Fatalf("the call ended %s by %s; want the executor's not_started", result.Status, ev.Author)
	}
	if counted.open.Load() == 0 || log.ended.Load() < 2 {
		t.Fatalf("the driver reconciled %d times and the executor asked for %d not_started writes; want a reconcile after the failed write",
			counted.open.Load(), log.ended.Load())
	}
	if rights := r.log.LaunchTicketsForTest(t, testwait.Context(t), sid, result.CallID); !slices.Equal(rights, []string{"closed/handoff"}) {
		t.Fatalf("the call's rights are %v; want its consumed right handed off to the helper", rights)
	}
}

// The driver records may_have_run for a call its executor could not account for. The Run's abort
// already handed the attempt's consumed right off to the helper its reaper named, so the right is
// closed as a handoff and the incarnation owes evidence for it. While the kept proof cannot be
// written, a stop stays pending with the incarnation owing evidence, and no stop_complete is
// written. Once the log takes writes again, the stop path's EndProcesses settles the kept proof:
// that proof does not discharge the handoff, and the driver's result stays the call's one result.
// This rig's incarnation is fence_only, so the stop then completes at the fence of the old boot,
// once, with the handoff kept. The log's side of a consumed right under a pending stop is checked
// by TestAProvenNotStartedLeavesTheRightAPendingStopWaitsOn.
func TestAStopAfterMayHaveRunWaitsOnTheHandedOffRight(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second, evidence: "fence_only", deferRegistration: true})
	ctx := testwait.Context(t)
	log := &refusedNotStarted{Log: r.log}
	log.refuse.Store(true)
	r.reopenExecutorWith(log)
	incarnation := r.incarnation
	runOneCall(r)
	lost := recordLost{Commander: r.exec}
	r.start("driver", func(c *Config) {
		c.Executor = func(context.Context, string) (command.Commander, error) { return lost, nil }
		c.CurrentExecutor = func(context.Context, string) (command.Commander, error) { return lost, nil }
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "run it")
	r.await(sid, "turn 1 to end", turnEnded(1))
	_, result := onlyToolResult(t, r, sid)
	if result.Status != event.StatusMayHaveRun {
		t.Fatalf("the call ended %s; want the driver's may_have_run", result.Status)
	}
	rights := func() []string { return r.log.LaunchTicketsForTest(t, ctx, sid, result.CallID) }
	if got := rights(); !slices.Equal(got, []string{"closed/handoff"}) {
		t.Fatalf("the call's rights are %v; want its consumed right handed off to the helper", got)
	}

	request, _, err := r.log.AppendInput(ctx, sid, testOwner, mustEvent(t, event.KindStopRequested,
		event.AuthorGateway, event.StopRequested{DeliveryID: "stop"}), sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	r.await(sid, "the driver to ask for evidence", kind(event.KindEvidenceAsked))
	status, err := r.log.StopStatus(ctx, sid)
	if err != nil || len(status.Pending) != 1 || len(status.AwaitingEvidence) == 0 {
		t.Fatalf("stop status %+v, %v; want the stop pending and an incarnation owing evidence", status, err)
	}
	if got := rights(); !slices.Equal(got, []string{"closed/handoff"}) {
		t.Fatalf("the call's rights are %v while its proof could not be written; want the handoff kept", got)
	}
	if slices.ContainsFunc(r.events(sid), kind(event.KindStopComplete)) {
		t.Fatal("the stop completed while the handoff owed evidence")
	}

	asked := log.ended.Load()
	log.refuse.Store(false)
	if _, err := r.exec.EndProcesses(ctx, command.EndProcesses{Session: sid, RequestSeq: request}); !errors.Is(err, command.ErrNoEvidence) {
		t.Fatalf("EndProcesses answered %v; want ErrNoEvidence from a fence_only incarnation", err)
	}
	if log.ended.Load() <= asked {
		t.Fatal("no not_started write was asked for once the log took writes again; the stop path did not settle the kept proof")
	}
	if got := rights(); !slices.Equal(got, []string{"closed/handoff"}) {
		t.Fatalf("after the stop path the call's rights are %v; want the handoff kept, not discharged by the executor's proof", got)
	}
	if _, again := onlyToolResult(t, r, sid); again.Status != event.StatusMayHaveRun {
		t.Fatalf("the call's one result is now %s; want the driver's may_have_run to stay", again.Status)
	}

	fencer := sessionlog.OpenLoginForTest(t, ctx, r.log, r.dsn, "agentsession_executor")
	r.registerExecutorOn("http://127.0.0.1:1", execToken, "host:"+strings.ReplaceAll(t.Name(), "/", "-")+":boot-2")
	fence := sessionlog.Fence{ExecutorID: r.ws.ExecutorID, Incarnation: incarnation,
		HostRef: r.hostRef, Method: "host_rebooted", Proof: execToken}
	if fenced, sessions, err := fencer.FenceExecutor(ctx, fence); err != nil || fenced == 0 || !slices.Contains(sessions, sid) {
		t.Fatalf("the fence after a new boot answered %d, %v, %v; want this session fenced", fenced, sessions, err)
	}
	r.await(sid, "the stop to complete", kind(event.KindStopComplete))
	completions := 0
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindStopComplete {
			completions++
		}
	}
	if completions != 1 {
		t.Fatalf("the log holds %d stop completions; want one", completions)
	}
	if got := rights(); !slices.Equal(got, []string{"closed/handoff"}) {
		t.Fatalf("after the fence completed the stop the call's rights are %v; want the handoff kept", got)
	}
}
