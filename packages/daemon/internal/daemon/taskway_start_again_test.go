package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
)

type startAgainRig struct {
	*taskNoticeRig
	*roleDaemon
	t       *testing.T
	running *workerRun

	mu         sync.Mutex
	up         *taskwayRuns
	loses      bool
	said       agentrun.State
	connection uint64
}

func newStartAgainRig(t *testing.T) *startAgainRig {
	t.Helper()
	notices := newNoticeRigOf(t)
	r := &startAgainRig{taskNoticeRig: notices, t: t, roleDaemon: &roleDaemon{role: notices.token, open: make(chan struct{})}}
	notices.authority.textRead = true
	r.daemonStarts()
	r.running = runWorker(t, r, nil)
	return r
}

func (r *startAgainRig) daemonStarts() {
	r.t.Helper()
	registry, agents := taskway.NewRegistry(), taskway.NewAgents()
	registry.Ordered(r.token, taskway.Run{Generation: startTaskGeneration, PodUID: "pod-8"})
	runs := newTaskwayRuns()
	runs.serve(agents, registry, func(claim.Token, supervise.Event) bool { return true }, &endRecorder{}, time.Now, quietLogger())
	runs.decide(r.notices.launches, func(claim.Token) (supervise.Claim, bool) { return workingClaim(), true }, givesWork, r.authority)
	r.notices = newTaskwayNotices(registry, agents, r.notices.launches, r.authority, givesWork, nobodyWaits, r.notices.send, "S1",
		func() time.Time { return r.at }, quietLogger())
	r.notices.refusals = runs.refusals
	runs.tellAgain(r.notices.shorten)
	r.connects(runs)
}

func (r *startAgainRig) connects(runs *taskwayRuns) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.up = runs
	r.connection++
	r.tellState()
}

func (r *startAgainRig) daemonStops() (back func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	runs := r.up
	r.up = nil
	return func() { r.connects(runs) }
}

func (r *startAgainRig) tellState() {
	if r.up == nil || r.said.Conversation == "" {
		return
	}
	r.up.AgentStateTold(r.token, "pod-8", r.connection, shimwire.LauncherChild{Generation: startTaskGeneration, PID: 42,
		Agent: &shimwire.LauncherAgent{Session: r.said.Conversation, Conversation: r.said.Conversation, Turn: r.said.Turn, WantsTask: r.said.WantsTask}})
}

func (r *startAgainRig) Changed(state agentrun.State) {
	r.mu.Lock()
	r.said = state
	r.tellState()
	r.mu.Unlock()
	r.roleDaemon.Changed(state)
}

func (r *startAgainRig) StartTask(ctx context.Context) (agentrun.StartAnswer, error) {
	r.mu.Lock()
	runs, loses := r.up, r.loses
	r.mu.Unlock()
	if runs == nil {
		return agentrun.StartAnswer{}, errors.New("no daemon connection is up to carry it")
	}
	answer := runs.StartTask(ctx, r.token, "pod-8", shimwire.LauncherStartTask{ID: "ask-1", Generation: startTaskGeneration, Session: startTaskSession})
	switch {
	case loses:
		return agentrun.StartAnswer{}, errors.New("the connection broke before the answer")
	case answer.State == shimwire.StartTaskMayStart:
		return agentrun.StartAnswer{Launch: journal.Launch{Issue: answer.Launch.Issue, Task: answer.Launch.Task,
			Attempt: answer.Launch.Attempt, Number: answer.Launch.Launch, BindingID: answer.Launch.BindingID}}, nil
	}
	return agentrun.StartAnswer{Wait: answer.Reason}, nil
}

func (r *startAgainRig) asks() launcherwire.StartTaskAnswer {
	r.t.Helper()
	conn, err := net.Dial("unix", filepath.Join(filepath.Dir(r.running.saved), "agent.sock"))
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	line, err := json.Marshal(launcherwire.StartTaskRequest{ID: uuid.NewString()})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		r.t.Fatal(err)
	}
	said, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		r.t.Fatal(err)
	}
	answer, err := launcherwire.DecodeStartTaskAnswer(said)
	if err != nil {
		r.t.Fatal(err)
	}
	return answer
}

func (r *startAgainRig) starts() {
	r.t.Helper()
	if answer, may := r.asks().(launcherwire.MayStart); !may {
		r.t.Fatalf("got the answer %+v, want may-start", answer)
	}
}

func (r *startAgainRig) waits() {
	r.t.Helper()
	if answer, may := r.asks().(launcherwire.MayStart); may {
		r.t.Fatalf("got the answer %+v, want no start", answer)
	}
}

func (r *startAgainRig) dispatchSays(err error) { r.authority.err = err }

func TestAnAgentThatReadItsTaskAndCouldNotStartHearsWhenItCan(t *testing.T) {
	t.Parallel()
	forbidden := &dispatch.Error{Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN"}
	held := &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
	for name, order := range map[string]func(r *startAgainRig){
		"Dispatch refused the start": func(r *startAgainRig) {
			r.dispatchSays(forbidden)
			r.waits()
		},
		"the daemon starts again after the refusal": func(r *startAgainRig) {
			r.dispatchSays(forbidden)
			r.waits()
			r.passes(time.Minute)
			r.daemonStarts()
			r.passes(time.Minute)
		},
		"the daemon is away when the agent asks after the message": func(r *startAgainRig) {
			r.dispatchSays(forbidden)
			r.waits()
			r.dispatchSays(nil)
			r.passes(time.Minute)
			back := r.daemonStops()
			r.waits()
			back()
		},
		"the daemon is away at the first question after it was read": func(r *startAgainRig) {
			back := r.daemonStops()
			r.waits()
			back()
		},
		"the answer that it may start gets lost": func(r *startAgainRig) {
			r.dispatchSays(forbidden)
			r.waits()
			r.dispatchSays(nil)
			r.loses = true
			r.waits()
			r.loses = false
		},
		"Dispatch held the launch, so no task was there": func(r *startAgainRig) {
			r.dispatchSays(held)
			r.waits()
			r.passes(time.Minute)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStartAgainRig(t)
			r.starts()
			r.passes(10 * time.Minute)
			if len(r.sent) != 0 {
				t.Fatalf("the agent has its task, and it was told %d times that a task waits", len(r.sent))
			}
			order(r)
			r.dispatchSays(nil)
			told := len(r.sent)
			r.passes(6 * time.Minute)
			if len(r.sent) == told {
				t.Fatal("the agent may start its task, and nobody tells it")
			}
			r.starts()
			told = len(r.sent)
			r.passes(time.Hour)
			if again := len(r.sent) - told; again != 0 {
				t.Fatalf("the agent has its task, and it was told %d times more that a task waits", again)
			}
		})
	}
}

func TestAnAgentIsToldOfNoTaskWhileDispatchHoldsItsLaunch(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]*dispatch.Error{
		"forbidden": {Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN"},
		"conflict":  {Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStartAgainRig(t)
			r.starts()
			r.dispatchSays(refused)
			r.waits()
			asked := r.authority.asked
			r.passes(10 * time.Minute)
			if len(r.sent) != 0 {
				t.Errorf("Dispatch refuses the launch, and the agent was told %d times that its task waits", len(r.sent))
			}
			if got := r.authority.asked - asked; got == 0 || got > 21 {
				t.Errorf("Dispatch was asked %d times in 10 minutes, want once every 30 seconds", got)
			}
		})
	}
}
