package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type startAgainRig struct {
	*taskNoticeRig
	*roleDaemon
	t        *testing.T
	running  *workerRun
	recorder taskwayRunRecorder
	hold     func(context.Context, string) (taskWorkHold, error)

	mu         sync.Mutex
	up         *taskwayRuns
	loses      bool
	said       agentrun.State
	orders     agentrun.Orders
	connection uint64
}

func newStartAgainRig(t *testing.T, changes ...func(*startAgainRig)) *startAgainRig {
	t.Helper()
	notices := newNoticeRigOf(t)
	r := &startAgainRig{taskNoticeRig: notices, t: t, roleDaemon: &roleDaemon{role: notices.token, open: make(chan struct{})},
		recorder: &endRecorder{}, hold: givesWork}
	notices.authority.textRead = true
	for _, change := range changes {
		change(r)
	}
	r.daemonStarts()
	r.running = runWorker(t, r)
	return r
}

func (r *startAgainRig) daemonStarts() {
	r.t.Helper()
	registry, agents := taskway.NewRegistry(), taskway.NewAgents()
	registry.Ordered(r.token, taskway.Run{Generation: startTaskGeneration, PodUID: "pod-8"})
	runs := newTaskwayRuns()
	runs.serve(agents, registry, func(claim.Token, supervise.Event) bool { return true }, r.recorder, time.Now, quietLogger())
	runs.decide(r.notices.launches, func(claim.Token) (supervise.Claim, bool) { return workingClaim(), true }, r.hold, r.authority)
	r.notices = newTaskwayNotices(registry, agents, r.notices.launches, r.authority, r.hold, r.notices.send, "S1",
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

func (r *startAgainRig) connectsAgain() {
	r.daemonStops()()
	r.mu.Lock()
	orders := r.orders
	r.mu.Unlock()
	orders.Connected()
}

func (r *startAgainRig) Opened(orders agentrun.Orders) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.orders = orders
}

func (r *startAgainRig) TurnEnded(ctx context.Context, end journal.End) error {
	r.mu.Lock()
	runs := r.up
	r.mu.Unlock()
	if runs == nil {
		return errors.New("no daemon connection is up to carry it")
	}
	told := shimwire.LauncherTurnEnd{Turn: end.Turn, Number: end.Number, Reason: end.Reason, At: end.At}
	if end.Launch != (journal.Launch{}) {
		told.Launch = &shimwire.LauncherTaskLaunch{BindingID: end.Launch.BindingID, TaskLaunch: claim.TaskLaunch{
			Issue: end.Launch.Issue, Task: end.Launch.Task, Attempt: end.Launch.Attempt, Launch: end.Launch.Number}}
	}
	return runs.TurnEnded(ctx, r.token, "pod-8", shimwire.LauncherTurnEnded{ID: "end-1", Generation: startTaskGeneration, Session: startTaskSession, End: told})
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

func (r *startAgainRig) says(text string) {
	r.t.Helper()
	r.mu.Lock()
	conversation := r.said.Conversation
	r.mu.Unlock()
	answer, err := launcherwire.DecodeTurnAnswer(r.sends(launcherwire.TurnRequest{ID: uuid.NewString(), Conversation: conversation,
		Message: uuid.NewString(), Blocks: []acp.ContentBlock{acp.TextBlock(text)}}))
	if _, started := answer.(launcherwire.TurnStarted); err != nil || !started {
		r.t.Fatalf("got the answer %+v, %v, want a turn that started", answer, err)
	}
}

func (r *startAgainRig) asks() launcherwire.StartTaskAnswer {
	r.t.Helper()
	answer, err := launcherwire.DecodeStartTaskAnswer(r.sends(launcherwire.StartTaskRequest{ID: uuid.NewString()}))
	if err != nil {
		r.t.Fatal(err)
	}
	return answer
}

func (r *startAgainRig) sends(request any) (answer []byte) {
	r.t.Helper()
	conn, err := net.Dial("unix", filepath.Join(filepath.Dir(r.running.saved), "agent.sock"))
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	line, err := json.Marshal(request)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		r.t.Fatal(err)
	}
	answer, err = bufio.NewReader(conn).ReadBytes('\n')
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

func TestAnAgentThatMustWaitStartsItsTaskInTheTurnThatTheLauncherStarts(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), taskCustodyTestStore(t)
	var paused atomic.Bool
	var asked atomic.Int64
	paused.Store(true)
	r := newStartAgainRig(t, func(r *startAgainRig) {
		r.recorder = st
		r.hold = func(context.Context, string) (taskWorkHold, error) {
			hold := taskWorkFree
			if paused.Load() {
				hold = taskWorkPaused
			}
			asked.Add(1)
			return hold, nil
		}
	})
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: startTaskIssue, TreeEpoch: 1, Issue: startTaskIssue,
		Role: claim.RoleImplementer, Generation: startTaskGeneration, State: supervise.StateQueued, Session: startTaskSession}); err != nil {
		t.Fatal(err)
	}
	turns := make(chan string, 8)
	r.running.host.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		said := turn.Text()
		for range 2 {
			if answer, may := r.asks().(launcherwire.MayStart); may {
				said += " start " + answer.Task
				break
			}
			said += " wait"
		}
		turns <- said
		return agentruntest.Outcome{}
	}
	ends := func() (launches []string) {
		t.Helper()
		rows, err := st.Pool().Query(ctx, `select coalesce(record->'launch'->>'bindingId', 'no launch') from taskway_turn_ends where claim_token = $1 order by number`, string(r.token))
		if err == nil {
			launches, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			t.Fatal(err)
		}
		return launches
	}

	r.says("Do your task.")
	if got, want := testwait.Receive(t, "the turn of the message", turns), "Do your task. wait wait"; got != want {
		t.Fatalf("the first turn was %q, want %q", got, want)
	}
	testwait.Eventually(t, "the store has the end of the first turn", func() bool { return len(ends()) == 1 })
	before := asked.Load()
	r.connectsAgain()
	testwait.Eventually(t, "the launcher asks again itself", func() bool { return asked.Load() > before })
	paused.Store(false)
	r.connectsAgain()
	if got, want := testwait.Receive(t, "the turn that the launcher starts", turns),
		"The task that you asked for can start now. Read it with `dispatch start-task`. start build"; got != want {
		t.Fatalf("the second turn was %q, want %q: no turn while the project is paused, and then one in which the agent starts", got, want)
	}
	testwait.Eventually(t, "the store has the end of the second turn", func() bool { return len(ends()) == 2 })
	if got, want := ends(), []string{"no launch", "binding-1"}; !slices.Equal(got, want) {
		t.Errorf("the store has turns with the launches %q, want %q: only the second one started the task", got, want)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.said.WantsTask || len(turns) != 0 {
		t.Errorf("the agent has its task, and the launcher says %+v and started %d turns more", r.said, len(turns))
	}
}
