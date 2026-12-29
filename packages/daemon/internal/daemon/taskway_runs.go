package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const startTaskBudget = 25 * time.Second

const startTaskUnwired = "The daemon does not decide tasks of this kind yet. Ask again."

var (
	errTurnEndsUnwired = errors.New("this daemon keeps no end of a turn yet")
	errReportsUnwired  = errors.New("this daemon sends no saved report yet")
)

// taskwayRuns answers the launcher of an agent run for the daemon. The sandbox runtime takes it when
// it is built, before any launcher connects, and the supervision gives it what it answers with as
// soon as it has it. Until then it answers as a daemon that decides nothing: the launcher waits and
// keeps what it saved.
type taskwayRuns struct {
	telling sync.Mutex

	mu        sync.RWMutex
	agents    *taskway.Agents
	runs      *taskway.Registry
	post      func(claim.Token, supervise.Event) bool
	log       *slog.Logger
	recorder  taskwayRunRecorder
	reports   *savedReports
	now       func() time.Time
	launches  taskwayLaunchReader
	claimOf   func(claim.Token) (supervise.Claim, bool)
	hold      func(ctx context.Context, issue string) (taskWorkHold, error)
	authority taskwayLaunchAuthority
	shorten   func(claim.Token)
	waiting   map[claim.Token]agentStateOfPod
}

// agentStateOfPod is a state the daemon could not give a machine yet, with the pod it came from.
type agentStateOfPod struct {
	podUID string
	state  taskway.AgentState
}

func newTaskwayRuns() *taskwayRuns { return &taskwayRuns{} }

// taskwayRunRecorder keeps the run the daemon orders, so that the boot of a later daemon finds it.
// An order that goes on with a conversation keeps the session that opened it: the record then still
// says which session the launcher is to give back.
type taskwayConversationForgetter interface {
	ForgetTaskwayConversation(ctx context.Context, token claim.Token, generation uint64) error
}

type taskwayRunRecorder interface {
	TaskwayRun(ctx context.Context, token claim.Token) (store.TaskwayRun, bool, error)
	RecordTaskwayRun(ctx context.Context, run store.TaskwayRun, at time.Time) error
	SaveTurnEnd(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded, at time.Time) (bool, error)
}

type taskwayLaunchReader interface {
	TaskProcessLaunches(ctx context.Context, token claim.Token, generation uint64) ([]store.SavedTaskLaunch, error)
}

type taskwayLaunchAuthority interface {
	TaskLaunchText(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error)
}

func (t *taskwayRuns) decide(launches taskwayLaunchReader, claimOf func(claim.Token) (supervise.Claim, bool),
	hold func(ctx context.Context, issue string) (taskWorkHold, error), authority taskwayLaunchAuthority,
) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.launches, t.claimOf, t.hold, t.authority = launches, claimOf, hold, authority
}

func (t *taskwayRuns) serve(agents *taskway.Agents, runs *taskway.Registry, post func(claim.Token, supervise.Event) bool,
	recorder taskwayRunRecorder, now func() time.Time, log *slog.Logger,
) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.agents, t.runs, t.post, t.recorder, t.now, t.log = agents, runs, post, recorder, now, log
}

// sends gives the runs what sends a saved report, which the daemon has only once its workflow is open.
func (t *taskwayRuns) sends(reports savedReports) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reports = &reports
}

func (t *taskwayRuns) held() (*taskway.Agents, *taskway.Registry, func(claim.Token, supervise.Event) bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.agents, t.runs, t.post
}

// pumping tells again each state that came before the claims' machines were there. The daemon calls
// it once, where it begins to take events, so that a launcher that connected during the start does
// not wait for its agent's next change to be known.
func (t *taskwayRuns) pumping() {
	t.telling.Lock()
	defer t.telling.Unlock()
	t.mu.Lock()
	waiting := t.waiting
	t.waiting = nil
	t.mu.Unlock()
	for token, held := range waiting {
		t.told(token, held.podUID, held.state)
	}
}

// forget drops a state the daemon kept for the start, because a newer one has been read since.
func (t *taskwayRuns) forget(token claim.Token) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.waiting, token)
}

func (t *taskwayRuns) keep(token claim.Token, podUID string, state taskway.AgentState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.waiting == nil {
		t.waiting = map[claim.Token]agentStateOfPod{}
	}
	t.waiting[token] = agentStateOfPod{podUID: podUID, state: state}
}

// AgentStateTold reads the agent of a run from the state its launcher sent, and gives the claim's
// machine the events a shim makes on its own connection.
func (t *taskwayRuns) AgentStateTold(token claim.Token, podUID string, connection uint64, child shimwire.LauncherChild) {
	state := taskway.AgentState{Connection: connection, Generation: child.Generation}
	if child.Agent != nil {
		state.Session, state.Conversation, state.Turn = child.Agent.Session, child.Agent.Conversation, child.Agent.Turn
	}
	if child.AgentSecrets != nil {
		state.Thumbprint, state.PodToken = child.AgentSecrets.Thumbprint, child.AgentSecrets.PodToken
	}
	t.telling.Lock()
	defer t.telling.Unlock()
	t.told(token, podUID, state)
}

// told gives the claim's machine what follows from one state, and only for the run the daemon
// ordered this way. A launcher that runs an agent program tells the daemon of each child it holds,
// and a run of the old way in such a pod has a shim that tells the daemon itself: a hello from here
// would take that claim out of its launch before its shim connects.
//
// A state that no machine takes yet is kept, and told again where the daemon begins to take events.
func (t *taskwayRuns) told(token claim.Token, podUID string, state taskway.AgentState) {
	agents, runs, post := t.held()
	if agents == nil || post == nil || runs == nil {
		t.keep(token, podUID, state)
		return
	}
	run, ordered := runs.AgentRun(token)
	if !ordered || run.Generation != state.Generation || run.PodUID != podUID {
		return
	}
	events := agents.Took(token, state)
	t.forget(token)
	for _, ev := range events {
		if post(token, ev) {
			continue
		}
		// The machine is not there yet, so nothing of this state was taken. The agent forgets it,
		// and the whole state is told again as a state the daemon never saw.
		agents.Forget(token)
		t.keep(token, podUID, state)
		return
	}
}

func (t *taskwayRuns) StartTask(ctx context.Context, token claim.Token, ask shimwire.LauncherStartTask) shimwire.LauncherStartTaskAnswer {
	t.mu.RLock()
	runs, recorder, launches := t.runs, t.recorder, t.launches
	claimOf, hold, authority := t.claimOf, t.hold, t.authority
	t.mu.RUnlock()
	wait := func(reason string) shimwire.LauncherStartTaskAnswer {
		return shimwire.LauncherStartTaskAnswer{ID: ask.ID, State: shimwire.StartTaskWait, Reason: reason}
	}
	none := shimwire.LauncherStartTaskAnswer{ID: ask.ID, State: shimwire.StartTaskNone}
	if runs == nil || recorder == nil || launches == nil || claimOf == nil || hold == nil || authority == nil {
		return wait(startTaskUnwired)
	}
	ctx, done := context.WithTimeout(ctx, startTaskBudget)
	defer done()
	run, ordered := runs.AgentRun(token)
	if !ordered || run.Generation != ask.Generation {
		return none
	}
	recorded, kept, err := recorder.TaskwayRun(ctx, token)
	if err != nil {
		return wait("The daemon could not read this run. Ask again.")
	}
	if kept && recorded.Session != "" && recorded.Session != ask.Session {
		return none
	}
	rows, err := launches.TaskProcessLaunches(ctx, token, ask.Generation)
	if err != nil {
		return wait("The daemon could not read this run's task. Ask again.")
	}
	var open []store.SavedTaskLaunch
	for _, row := range rows {
		if row.Session == ask.Session && row.EndedAt == nil {
			open = append(open, row)
		}
	}
	if len(open) == 0 {
		return none
	}
	if answer, held := t.workHeld(ctx, claimOf, hold, token, open[0].Issue, ask.ID); held {
		return answer
	}
	var current store.SavedTaskLaunch
	var text *report.SavedTaskText
	var found bool
	for _, row := range open {
		word, err := authority.TaskLaunchText(ctx, row.TaskLaunch, ask.Session, row.TaskLaunchProof)
		switch {
		case taskCustodyRefusal(err):
			continue
		case err != nil:
			return wait("Dispatch did not answer about this task. Ask again.")
		case !word.Eligible:
			continue
		case found:
			if log := t.logger(); log != nil {
				log.Error("taskway: a run holds more than one task launch that Dispatch calls current",
					"claim", token, "generation", ask.Generation, "session", ask.Session,
					"launch", current.BindingID, "other", row.BindingID)
			}
			return wait("This run holds more than one current task. Ask again.")
		}
		current, text, found = row, word.TaskText, true
	}
	if !found {
		return none
	}
	if answer, held := t.workHeld(ctx, claimOf, hold, token, current.Issue, ask.ID); held {
		return answer
	}
	if text == nil || text.BoundAt == nil {
		return wait("Dispatch does not hold this task's text yet. Ask again.")
	}
	return shimwire.LauncherStartTaskAnswer{ID: ask.ID, State: shimwire.StartTaskMayStart,
		Launch: &shimwire.LauncherTaskLaunch{TaskLaunch: current.TaskLaunch, BindingID: current.BindingID}}
}

// tellAgain gives the runs the way to bring an agent's next notice forward. A turn that just ended
// is the moment the agent can take a task that waits.
func (t *taskwayRuns) tellAgain(shorten func(claim.Token)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.shorten = shorten
}

func (t *taskwayRuns) logger() *slog.Logger {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.log
}

func (t *taskwayRuns) workHeld(ctx context.Context, claimOf func(claim.Token) (supervise.Claim, bool),
	hold func(context.Context, string) (taskWorkHold, error), token claim.Token, issue, id string,
) (shimwire.LauncherStartTaskAnswer, bool) {
	c, found := claimOf(token)
	if issue == "" {
		issue = c.Issue
	}
	switch {
	case !found:
		return shimwire.LauncherStartTaskAnswer{ID: id, State: shimwire.StartTaskWait,
			Reason: "The daemon does not hold this run now. Ask again."}, true
	case c.StoppedStartRow != 0 || supervise.ClaimOver(&c):
		return shimwire.LauncherStartTaskAnswer{ID: id, State: shimwire.StartTaskNone}, true
	case c.ProjectReleased():
		return shimwire.LauncherStartTaskAnswer{ID: id, State: shimwire.StartTaskWait,
			Reason: "This project gives out no work now. Ask again."}, true
	}
	held, err := hold(ctx, issue)
	switch {
	case err != nil:
		return shimwire.LauncherStartTaskAnswer{ID: id, State: shimwire.StartTaskWait,
			Reason: "The daemon could not read whether this work may start. Ask again."}, true
	case held == taskWorkStopped:
		return shimwire.LauncherStartTaskAnswer{ID: id, State: shimwire.StartTaskNone}, true
	case held != taskWorkFree:
		return shimwire.LauncherStartTaskAnswer{ID: id, State: shimwire.StartTaskWait,
			Reason: "This work is held back now. Ask again."}, true
	}
	return shimwire.LauncherStartTaskAnswer{}, false
}

func (t *taskwayRuns) TurnEnded(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded) error {
	t.mu.RLock()
	recorder, now, log, shorten := t.recorder, t.now, t.log, t.shorten
	t.mu.RUnlock()
	if recorder == nil || now == nil {
		return fmt.Errorf("%w: the end of turn %s of %s", errTurnEndsUnwired, ended.End.Turn, token)
	}
	saved, err := recorder.SaveTurnEnd(ctx, token, ended, now())
	if err != nil {
		return err
	}
	if shorten != nil {
		shorten(token)
	}
	if saved && log != nil {
		log.Info("taskway: a turn of an agent that the launcher runs has ended",
			"claim", token, "generation", ended.Generation, "session", ended.Session,
			"turn", ended.End.Turn, "number", ended.End.Number, "reason", ended.End.Reason)
	}
	return nil
}

// SendReport sends a report that the agent of a claim saved. Until the daemon can send one it says so,
// and the launcher keeps the report.
func (t *taskwayRuns) SendReport(ctx context.Context, token claim.Token, file json.RawMessage) (int, string, error) {
	t.mu.RLock()
	reports := t.reports
	t.mu.RUnlock()
	if reports == nil {
		return 0, "", errReportsUnwired
	}
	return reports.send(ctx, token, file)
}

// Ordered writes the run the daemon is about to order, first to the store, which a later daemon
// reads at its boot, and then to the registry, which this daemon reads now. A run the store does not
// take is not ordered at all: a launcher would then hold a run that no daemon of a later boot knows.
func (t *taskwayRuns) Ordered(ctx context.Context, token claim.Token, podUID string, generation uint64, conversation string) error {
	t.mu.RLock()
	runs, recorder, now := t.runs, t.recorder, t.now
	t.mu.RUnlock()
	if runs == nil || recorder == nil {
		return fmt.Errorf("record the agent run of %s: this daemon holds no agent runs yet", token)
	}
	record := store.TaskwayRun{Claim: token, Generation: generation}
	if conversation != "" {
		held, kept, err := recorder.TaskwayRun(ctx, token)
		if err != nil {
			return err
		}
		if kept && held.Conversation == conversation {
			record.Session, record.Conversation = held.Session, held.Conversation
		} else {
			record.Conversation = conversation
		}
	}
	if err := recorder.RecordTaskwayRun(ctx, record, now()); err != nil {
		return err
	}
	runs.Ordered(token, taskway.Run{Generation: generation, PodUID: podUID})
	return nil
}

// AgentConversationUnknown drops the conversation of a run whose program did not know it. The
// launcher ends such a program and opens no other conversation in its place, so the next start of
// the claim orders a conversation of its own, and the agent it opens is a new session: the daemon
// then tells that session of the task that still waits. It comes often, because an agent killed
// before its first message leaves no conversation of its own behind, and a launcher that told it
// while the daemon was down tells it again at its next connection.
//
// It runs in the reader of the launcher's connection, so the record is written beside it.
func (t *taskwayRuns) AgentConversationUnknown(token claim.Token, podUID string, generation uint64) {
	t.mu.RLock()
	recorder, log := t.recorder, t.log
	t.mu.RUnlock()
	forgetter, ok := recorder.(taskwayConversationForgetter)
	if !ok {
		return
	}
	go func() {
		ctx, done := context.WithTimeout(context.Background(), startTaskBudget)
		defer done()
		if err := forgetter.ForgetTaskwayConversation(ctx, token, generation); err != nil && log != nil {
			log.Error("taskway: could not drop the conversation of a run whose program did not know it",
				"claim", token, "pod", podUID, "generation", generation, "error", err)
		}
	}()
}

// Forgot drops a claim that no longer runs this way, so that its connection is its own again.
func (t *taskwayRuns) Forgot(token claim.Token) {
	agents, runs, _ := t.held()
	if runs != nil {
		runs.Forget(token)
	}
	if agents != nil {
		agents.Forget(token)
	}
}

type taskwayRunReader interface {
	TaskwayRun(ctx context.Context, token claim.Token) (store.TaskwayRun, bool, error)
}

// restoreAgentRuns fills the registry at the daemon's start from what the store recorded, so that a
// claim whose launcher runs its agent keeps that connection across a restart of the daemon. A record
// of a run whose pod is gone is left out: the claim's next order records the run that follows it.
func restoreAgentRuns(ctx context.Context, reader taskwayRunReader, claims []supervise.Claim, cfg config.Config,
	runs *taskway.Registry,
) error {
	for _, c := range claims {
		loc := c.Locator
		if !cfg.ACPRole(c.Role) || loc == nil || loc.Runtime != runtime.RuntimeSandbox || loc.Sandbox == nil {
			continue
		}
		run, held, err := reader.TaskwayRun(ctx, c.Token)
		switch {
		case err != nil:
			return fmt.Errorf("read the recorded agent run of %s: %w", c.Token, err)
		case held:
			runs.Ordered(c.Token, taskway.Run{Generation: run.Generation, PodUID: loc.Sandbox.PodUID})
		}
	}
	return nil
}

// agentRunOrdered says whether this run of the claim was ordered with an agent program. Such a run
// takes no delivery: its agent asks for the task where it is ready, and the daemon answers out of
// what Dispatch saved. A delivery would reach the shim of a run that has none.
func (w *workflowRuntime) agentRunOrdered(token claim.Token, generation uint64) bool {
	if w.agentRuns == nil {
		return false
	}
	_, registry, _ := w.agentRuns.held()
	if registry == nil {
		return false
	}
	run, ordered := registry.AgentRun(token)
	return ordered && run.Generation == generation
}

// decideAgentRuns gives the daemon's answers for the launchers of agent runs what they need: the
// claim's launches and state, what holds an issue's work back, and Dispatch's word on a launch.
// Until it is called, StartTask answers wait, so a daemon that never reaches it starts no task.
func decideAgentRuns(ctx context.Context, p plan, sup *supervisor, w *workflowRuntime, st *store.Store) error {
	if p.agentRuns == nil {
		return nil
	}
	if sup == nil || w == nil || st == nil {
		return errors.New("the daemon runs agent programs, and its supervision, workflow or store is missing")
	}
	authority, ok := w.dispatch.(dispatch.TaskLaunchTextClient)
	if !ok {
		return errors.New("the daemon runs agent programs, and its Dispatch client cannot say whether a task launch is the current one")
	}
	w.agentRuns, w.agentProgramRole = p.agentRuns, p.agentProgramRole
	p.agentRuns.decide(st, sup.claimView, w.taskWorkHold, authority)
	_, registry, _ := p.agentRuns.held()
	var send func(context.Context, notify.Message) error
	if w.outbox != nil {
		send = w.outbox.reportSender
	}
	notices := newTaskwayNotices(registry, st, authority, w.taskWorkHold, send,
		w.dispatchProject, time.Now, w.log)
	p.agentRuns.tellAgain(notices.shorten)
	go notices.run(ctx)
	return nil
}
