package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const startTaskBudget = 25 * time.Second

const (
	refusalLastsAfter = 30 * time.Minute
	lateNoticeBound   = 10 * time.Second
)

const startTaskUnwired = "The daemon does not decide tasks of this kind yet. Ask again."

var errTurnEndsUnwired = errors.New("this daemon keeps no end of a turn yet")

func noticeKeeper(st *store.Store) func(ctx context.Context, issue, key, reason string) error {
	records := record.NewStore()
	return func(ctx context.Context, issue, key, reason string) error {
		return api.KeepReportNotice(ctx, st.Pool(), records, issue, key, reason, time.Now())
	}
}

type taskwayRuns struct {
	telling sync.Mutex
	late    sync.Map // The keys of the late reports whose notice is saved or on its way.

	mu          sync.RWMutex
	agents      *taskway.Agents
	runs        *taskway.Registry
	post        func(claim.Token, supervise.Event) bool
	log         *slog.Logger
	recorder    taskwayRunRecorder
	now         func() time.Time
	launches    taskwayLaunchReader
	placement   taskwayPlacement
	claimOf     func(claim.Token) (supervise.Claim, bool)
	hold        func(ctx context.Context, issue string) (taskWorkHold, error)
	authority   taskwayLaunchAuthority
	shorten     func(claim.Token)
	reread      func(issue string)
	readIssues  func(claim.Token)
	waiting     map[claim.Token]agentStateOfPod
	started     map[claim.Token]startedTask
	endsAtExit  map[claim.Token]string
	unsaved     map[claim.Token]unsavedOfRun
	tellUnsaved func(claim.Token, shimwire.LauncherUnsaved)
	refusals    *taskCustodyRefusals
	decideClaim func(ctx context.Context, token claim.Token, ev supervise.Event) error
	opening     agentOpening
}

// agentOpening is what follows when the daemon registers the conversation of an agent and says that it is
// ready. The same follows when a plugin asks for both at the daemon's API.
type agentOpening struct {
	registered func(context.Context, supervise.Claim)
	publish    func(context.Context, supervise.Claim) error
	ready      func(context.Context, supervise.Claim)
}

// of completes an event that registers a conversation or says that it is ready. No process holds the secret
// of such a registration, so nobody but the daemon acts under it.
func (o agentOpening) of(ev supervise.Event) supervise.Event {
	switch request := ev.(type) {
	case supervise.RequestRegister:
		request.CapabilityHash = make([]byte, sha256.Size)
		_, _ = rand.Read(request.CapabilityHash)
		request.PluginContract, request.Accepted = api.DaemonAPIVersion(), o.registered
		return request
	case supervise.RequestReady:
		request.Publish, request.Accepted = o.publish, o.ready
		return request
	}
	return ev
}

type agentStateOfPod struct {
	podUID string
	state  taskway.AgentState
}

func newTaskwayRuns() *taskwayRuns { return &taskwayRuns{refusals: &taskCustodyRefusals{}} }

type taskCustodyRefusals struct {
	mu       sync.Mutex
	seen     map[claim.TaskLaunch]map[string]bool
	over     map[claim.TaskLaunch]bool
	held     map[claim.TaskLaunch]bool
	refusing map[claim.TaskLaunch]refusalSpan
	told     map[string]bool
	tell     func(ctx context.Context, issue, key, reason string) error
	now      func() time.Time
}

type refusalSpan struct{ since, last time.Time }

const refusalGap = 15 * time.Minute

func (r *taskCustodyRefusals) refused(ctx context.Context, role claim.Token, launch store.SavedTaskLaunch, refusal error) error {
	var answer *dispatch.Error
	if !errors.As(refusal, &answer) {
		return nil
	}
	outage := answer.Status/100 != 4 || answer.Status == http.StatusUnauthorized || httpoutage.Is(answer.Status)
	if outage && answer.Code != launchPullIdentityUnavailable {
		return nil
	}
	if answer.Status != http.StatusForbidden && !r.lasts(launch.TaskLaunch) {
		return nil
	}
	slot, _ := role.Slot()
	issue, _ := role.IssueKey()
	refused, ending := refusedTaskLaunch(launch, refusal)
	if ending {
		return r.tellArchitect(ctx, role, refused.BindingID+"/end", fmt.Sprintf("Dispatch refuses to end launch %d of task %s (%s, attempt %s), so the %s of %s gets no later launch of that task and the task stands still. "+
			"Legion goes on asking, and the agent gets its task once Dispatch ends that launch. If the reason does not pass, start the task again. The refusal: %d %s",
			refused.Launch, refused.Task, refused.Issue, refused.Attempt, slot, issue, answer.Status, storetext.FarSideError(answer.Error())))
	}
	return r.tellArchitect(ctx, role, launch.BindingID, fmt.Sprintf("Dispatch refuses the %s of %s its task %s (%s, attempt %s, launch %d), so the task stands still. "+
		"Legion goes on asking, and the agent gets its task when Dispatch takes the launch. If the reason does not pass, start the task again. The refusal: %d %s",
		slot, issue, launch.Task, launch.Issue, launch.Attempt, launch.Launch, answer.Status, storetext.FarSideError(answer.Error())))
}

func (r *taskCustodyRefusals) lasts(launch claim.TaskLaunch) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.held[launch] {
		delete(r.refusing, launch)
		return false
	}
	at, span := time.Now(), r.refusing[launch]
	if r.now != nil {
		at = r.now()
	}
	if at.Sub(span.last) > refusalGap {
		span.since = at
	}
	span.last = at
	if r.refusing == nil {
		r.refusing = make(map[claim.TaskLaunch]refusalSpan)
	}
	r.refusing[launch] = span
	return at.Sub(span.since) >= refusalLastsAfter
}

func (r *taskCustodyRefusals) tellArchitect(ctx context.Context, role claim.Token, subject, reason string) error {
	r.mu.Lock()
	tell, told := r.tell, r.told[subject]
	r.mu.Unlock()
	issue, held := role.IssueKey()
	if tell == nil || told || !held {
		return nil
	}
	if err := tell(ctx, issue, "launch/"+subject, reason); err != nil {
		return fmt.Errorf("save the notice about a refused launch: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.told == nil {
		r.told = make(map[string]bool)
	}
	r.told[subject] = true
	return nil
}

func (r *taskCustodyRefusals) settle(launch claim.TaskLaunch, over, held bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	keep(&r.over, launch, over)
	keep(&r.held, launch, held)
}

func keep(launches *map[claim.TaskLaunch]bool, launch claim.TaskLaunch, holds bool) {
	if !holds {
		delete(*launches, launch)
		return
	}
	if *launches == nil {
		*launches = make(map[claim.TaskLaunch]bool)
	}
	(*launches)[launch] = true
}

func (r *taskCustodyRefusals) isOver(launch claim.TaskLaunch) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.over[launch]
}

func (r *taskCustodyRefusals) note(log *slog.Logger, launch claim.TaskLaunch, err error) {
	if log == nil {
		return
	}
	var refused *dispatch.Error
	if !errors.As(err, &refused) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen[launch][refused.Message] {
		return
	}
	if r.seen == nil {
		r.seen = make(map[claim.TaskLaunch]map[string]bool)
	}
	if r.seen[launch] == nil {
		r.seen[launch] = make(map[string]bool)
	}
	r.seen[launch][refused.Message] = true
	log.Warn("Dispatch refused a task launch", "issue", launch.Issue, "task", launch.Task,
		"attempt", launch.Attempt, "launch", launch.Launch, "status", refused.Status,
		"code", refused.Code, "reason", refused.Message)
}

type taskwayRunRecorder interface {
	RecordTaskwayRun(ctx context.Context, run store.TaskwayRun, at time.Time) error
	SaveTurnEnd(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded, at time.Time) (bool, error)
}

type taskwayLaunchReader interface {
	TaskProcessLaunches(ctx context.Context, token claim.Token, generation uint64) ([]store.SavedTaskLaunch, error)
	TaskClaimLaunches(ctx context.Context, token claim.Token) ([]store.SavedTaskLaunch, error)
}

// taskwayPlacement reads the tree an issue is placed in. The daemon's store is one: decide keeps it where the launch
// reader is one, and workHeld then tells a run in a tree its issue has left to wait, as taskTreeHold holds its launch.
type taskwayPlacement interface {
	IssueTree(ctx context.Context, issue string) (string, error)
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
	t.placement, _ = launches.(taskwayPlacement)
}

func (t *taskwayRuns) serve(agents *taskway.Agents, runs *taskway.Registry, post func(claim.Token, supervise.Event) bool,
	recorder taskwayRunRecorder, now func() time.Time, log *slog.Logger,
) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.agents, t.runs, t.post, t.recorder, t.now, t.log = agents, runs, post, recorder, now, log
}

func (t *taskwayRuns) held() (*taskway.Agents, *taskway.Registry, func(claim.Token, supervise.Event) bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.agents, t.runs, t.post
}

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
		state.WantsTask, state.EndsUnsent, state.Compacting = child.Agent.WantsTask, child.Agent.EndsUnsent, child.Agent.Compacting
	}
	if child.AgentSecrets != nil {
		state.Thumbprint, state.PodToken = child.AgentSecrets.Thumbprint, child.AgentSecrets.PodToken
	}
	t.mu.RLock()
	reread := t.reread
	t.mu.RUnlock()
	if issue, ok := token.Issue(); ok && reread != nil {
		reread(issue)
	}
	if child.Generation == 0 {
		return
	}
	t.unsavedConversation(token, taskway.Run{Generation: child.Generation, PodUID: podUID}, child.Agent)
	t.telling.Lock()
	defer t.telling.Unlock()
	t.told(token, podUID, state)
}

func (t *taskwayRuns) opens(opening agentOpening) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.opening = opening
}

func (t *taskwayRuns) told(token claim.Token, podUID string, state taskway.AgentState) {
	agents, runs, post := t.held()
	t.mu.RLock()
	opening := t.opening
	t.mu.RUnlock()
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
		if post(token, opening.of(ev)) {
			continue
		}
		agents.Forget(token)
		t.keep(token, podUID, state)
		return
	}
	if slices.ContainsFunc(events, func(ev supervise.Event) bool {
		start, began := ev.(supervise.StreamTurnStart)
		return began && !start.Again
	}) {
		t.readsIssuesOf(token)
	}
}

// readsIssuesOf reads the issues of a claim's tasks again, because a turn can have ended a declared wait of one.
func (t *taskwayRuns) readsIssuesOf(token claim.Token) {
	t.mu.RLock()
	read := t.readIssues
	t.mu.RUnlock()
	if read != nil {
		read(token)
	}
}

// turnOf is the turn that the agent of a session runs now. It is empty for an agent that rests or is compacted, and for one
// whose launcher has not said its state to this daemon.
func (t *taskwayRuns) turnOf(token claim.Token, session string) string {
	if t == nil {
		return ""
	}
	agents, _, _ := t.held()
	if agents == nil {
		return ""
	}
	state, _ := agents.State(token)
	if state.Session != session || state.Compacting {
		return ""
	}
	return state.Turn
}

func (t *taskwayRuns) StartTask(ctx context.Context, token claim.Token, podUID string, ask shimwire.LauncherStartTask) shimwire.LauncherStartTaskAnswer {
	t.mu.RLock()
	runs, launches := t.runs, t.launches
	claimOf, hold, authority := t.claimOf, t.hold, t.authority
	refusals := t.refusals
	t.mu.RUnlock()
	wait := func(reason string) shimwire.LauncherStartTaskAnswer {
		return shimwire.LauncherStartTaskAnswer{ID: ask.ID, State: shimwire.StartTaskWait, Reason: reason}
	}
	none := shimwire.LauncherStartTaskAnswer{ID: ask.ID, State: shimwire.StartTaskNone}
	if runs == nil || launches == nil || claimOf == nil || hold == nil || authority == nil {
		return wait(startTaskUnwired)
	}
	ctx, done := context.WithTimeout(ctx, startTaskBudget)
	defer done()
	run, ordered := runs.AgentRun(token)
	if !ordered || run.Generation != ask.Generation || run.PodUID != podUID {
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
	if len(open) != 0 {
		if answer, held := t.workHeld(ctx, claimOf, hold, token, open[0].Issue, ask.ID); held {
			return answer
		}
	}
	var current store.SavedTaskLaunch
	var text *report.SavedTaskText
	var found bool
	var forbidden, unread error
	for _, row := range open {
		word, err := authority.TaskLaunchText(ctx, row.TaskLaunch, ask.Session, row.TaskLaunchProof)
		switch {
		case taskCustodyRefusal(err):
			refusals.note(t.logger(), row.TaskLaunch, err)
			continue
		case dispatchForbidden(err):
			refusals.note(t.logger(), row.TaskLaunch, err)
			forbidden = err
			continue
		case err != nil:
			unread = err
			continue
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
	switch {
	case !found && forbidden != nil:
		return wait("Dispatch refused this start of your task. End your turn and do not ask again in it. " +
			"Your architect hears of it, and you get a message when a task waits for you. The refusal: " + storetext.FarSideError(forbidden.Error()))
	case unread != nil:
		return wait("Dispatch did not answer about this task. Ask again.")
	}
	if !found {
		c, held := claimOf(token)
		if !held || c.Generation != ask.Generation || c.Session != ask.Session || ask.Session == "" {
			return none
		}
		reserved, err := launches.TaskClaimLaunches(ctx, token)
		if err != nil {
			return wait("The daemon could not read this run's reserved task. Ask again.")
		}
		for _, row := range reserved {
			if row.Claim != token || row.EndedAt != nil || row.Session != "" ||
				row.ProcessGeneration != 0 && row.ProcessGeneration != ask.Generation {
				continue
			}
			if answer, held := t.workHeld(ctx, claimOf, hold, token, row.Issue, ask.ID); held {
				return answer
			}
			return wait("Your next task is not ready while this turn runs. End your turn now. A message tells you when you can read it.")
		}
		return none
	}
	if answer, held := t.workHeld(ctx, claimOf, hold, token, current.Issue, ask.ID); held {
		return answer
	}
	if text == nil || text.BoundAt == nil {
		return wait("Dispatch does not hold this task's text yet. Ask again.")
	}
	t.began(token, ask.Generation, current.TaskLaunch)
	return shimwire.LauncherStartTaskAnswer{ID: ask.ID, State: shimwire.StartTaskMayStart,
		Launch: &shimwire.LauncherTaskLaunch{TaskLaunch: current.TaskLaunch, BindingID: current.BindingID}}
}

func (t *taskwayRuns) tellAgain(shorten func(claim.Token)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.shorten = shorten
}

func (t *taskwayRuns) rereads(reread func(issue string)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reread = reread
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
	case c.StopHolds() || supervise.ClaimOver(&c):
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
	// A launch binds a kept worker's process and session before it finds the worker's issue gone from the worker's
	// tree (taskTreeHold), so the run can hold an open launch there until the next pass ends it.
	t.mu.RLock()
	placement := t.placement
	t.mu.RUnlock()
	if placement != nil && c.Tree != "" {
		placed, err := placement.IssueTree(ctx, c.Issue)
		switch {
		case err != nil:
			return shimwire.LauncherStartTaskAnswer{ID: id, State: shimwire.StartTaskWait,
				Reason: "The daemon could not read whether this work may start. Ask again."}, true
		case placed != c.Tree:
			return shimwire.LauncherStartTaskAnswer{ID: id, State: shimwire.StartTaskWait,
				Reason: "Your issue moved to another tree, and this run stays in the tree it left. End your turn now. Your task starts in the issue's tree."}, true
		}
	}
	return shimwire.LauncherStartTaskAnswer{}, false
}

func (t *taskwayRuns) TurnEnded(ctx context.Context, token claim.Token, podUID string, ended shimwire.LauncherTurnEnded) error {
	t.mu.RLock()
	runs, recorder, now, log, shorten := t.runs, t.recorder, t.now, t.log, t.shorten
	t.mu.RUnlock()
	if runs == nil || recorder == nil || now == nil {
		return fmt.Errorf("%w: the end of turn %s of %s", errTurnEndsUnwired, ended.End.Turn, token)
	}
	run, ordered := runs.AgentRun(token)
	if ordered && run.PodUID != podUID {
		return fmt.Errorf("the launcher in pod %s no longer holds the agent run of %s", podUID, token)
	}
	saved, err := recorder.SaveTurnEnd(ctx, token, ended, now())
	if err != nil {
		return err
	}
	if agents, _, _ := t.held(); agents != nil {
		agents.Ended(token, ended.Generation, ended.End.Turn)
	}
	if !ordered {
		t.toldEndAfterExit(token, podUID)
	}
	if shorten != nil {
		shorten(token)
	}
	if saved && log != nil {
		log.Info("taskway: a turn of an agent that the launcher runs has ended",
			"claim", token, "generation", ended.Generation, "session", ended.Session,
			"turn", ended.End.Turn, "number", ended.End.Number, "reason", ended.End.Reason)
	}
	if saved {
		t.readsIssuesOf(token)
	}
	return t.lastTry(ctx, token, ended)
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
	if err := recorder.RecordTaskwayRun(ctx, record, now()); err != nil {
		return err
	}
	runs.Ordered(token, taskway.Run{Generation: generation, PodUID: podUID})
	t.mu.Lock()
	delete(t.endsAtExit, token)
	t.mu.Unlock()
	return nil
}

// Forgot drops a claim that no longer runs this way, so that its connection is its own again. A claim
// whose process ended while its run owed the end of a turn, and that goes on, keeps the pod of that run
// (endAtExit): its launcher keeps that turn's report on the pod's disk, and sends the report and that end
// without an agent, or with the claim's next run in that pod. That end drops this, and so do the claim's
// next run, its end and its failure.
func (t *taskwayRuns) Forgot(token claim.Token, goesOn bool) {
	t.telling.Lock()
	defer t.telling.Unlock()
	t.forget(token)
	t.forgetStarted(token)
	agents, runs, _ := t.held()
	pod := ""
	if goesOn && runs != nil && agents != nil {
		if run, ordered := runs.AgentRun(token); ordered && agents.OwesTurnEnd(token, run.Generation) {
			pod = run.PodUID
		}
	}
	t.mu.Lock()
	if pod != "" {
		if t.endsAtExit == nil {
			t.endsAtExit = map[claim.Token]string{}
		}
		t.endsAtExit[token] = pod
	} else if !goesOn {
		delete(t.endsAtExit, token)
	}
	t.mu.Unlock()
	if runs != nil {
		runs.Forget(token)
	}
	if agents != nil {
		agents.Forget(token)
	}
}

// toldEndAfterExit frees the pod of a run whose process ended while it owed the end of a turn: its
// launcher has sent an end since, which it does only after each report of that turn has its answer.
func (t *taskwayRuns) toldEndAfterExit(token claim.Token, podUID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.endsAtExit[token] == podUID {
		delete(t.endsAtExit, token)
	}
}

// endAtExit says whether the claim's last run ended its process in that pod while it owed the end of
// a turn there.
func (t *taskwayRuns) endAtExit(token claim.Token, podUID string) bool {
	if t == nil || podUID == "" {
		return false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.endsAtExit[token] == podUID
}

type taskwayRunReader interface {
	TaskwayRuns(ctx context.Context, tokens []claim.Token) (map[claim.Token]store.TaskwayRun, error)
}

func restoreAgentRuns(ctx context.Context, reader taskwayRunReader, claims []supervise.Claim, runs *taskway.Registry) error {
	living := map[claim.Token]taskway.Run{}
	for _, c := range claims {
		loc := c.Locator
		if loc == nil || !c.ProcessEndedAt().IsZero() || supervise.ClaimOver(&c) || loc.LauncherID() == "" {
			continue
		}
		living[c.Token] = taskway.Run{Generation: c.Generation, PodUID: loc.LauncherID()}
	}
	if len(living) == 0 {
		return nil
	}
	recorded, err := reader.TaskwayRuns(ctx, slices.Collect(maps.Keys(living)))
	if err != nil {
		return fmt.Errorf("read the recorded agent runs of the living claims: %w", err)
	}
	for token, run := range living {
		if record, held := recorded[token]; held && record.Generation == run.Generation {
			runs.Ordered(token, run)
		}
	}
	return nil
}

// ReportsLate tells the architect of the issue once of each report that waits long for its answer. The launcher says it
// again only when it connects anew, so a notice that cannot be saved is tried until it is.
func (t *taskwayRuns) ReportsLate(token claim.Token, late []shimwire.LauncherLateReport) {
	issue, held := token.IssueKey()
	slot, _ := token.Slot()
	if !held {
		return
	}
	for _, report := range late {
		if _, known := t.late.LoadOrStore(report.Key, true); known {
			continue
		}
		reason := fmt.Sprintf("The report for the attempt %s of %s, launch %d, that the %s of %s saved at %s has no final answer yet. "+
			"It is not lost, and nobody needs to do the work again. Legion goes on sending it. "+
			"Until there is an answer the agent gets no next task, or a later agent of the role gets this report, to hand it in again. "+
			"If Dispatch can never take it, cancel the task in a new plan version: Dispatch then keeps this report as history only, "+
			"Legion stops sending it, and the agent is free. Work that is still needed then needs a new task. The last try: %s",
			storetext.FarSideError(report.Attempt), storetext.FarSideError(report.Issue), report.Launch, slot, issue,
			report.SavedAt.UTC().Format(time.RFC3339), storetext.FarSideError(report.Why))
		go func() {
			for failures := 1; ; failures++ {
				err := t.tellArchitect(issue, "unanswered/"+report.Key, reason)
				if err == nil {
					return
				}
				if log := t.logger(); log != nil {
					log.Warn("the architect has not heard of a report without a final answer; trying again", "claim", token, "error", err)
				}
				time.Sleep(backoff.Wait(time.Second, failures))
			}
		}()
	}
}

func (t *taskwayRuns) tellArchitect(issue, key, reason string) error {
	t.mu.RLock()
	refusals := t.refusals
	t.mu.RUnlock()
	refusals.mu.Lock()
	tell := refusals.tell
	refusals.mu.Unlock()
	if tell == nil {
		return errors.New("the daemon still starts")
	}
	ctx, done := context.WithTimeout(context.Background(), lateNoticeBound)
	defer done()
	return tell(ctx, issue, key, reason)
}

func (t *taskwayRuns) ordered(token claim.Token, generation uint64) bool {
	if t == nil {
		return false
	}
	_, registry, _ := t.held()
	if registry == nil {
		return false
	}
	run, ordered := registry.AgentRun(token)
	return ordered && run.Generation == generation
}

// stateTold says whether the launcher of the living run of a claim has said its state to this daemon
// since its start, which says whether a turn of the run is open.
func (t *taskwayRuns) stateTold(token claim.Token, generation uint64) bool {
	if t == nil {
		return false
	}
	agents, _, _ := t.held()
	return agents != nil && agents.StateTold(token, generation)
}

// owesTurnEnd says whether the living run of a claim ended a turn whose end its launcher still holds
// back for a report that Dispatch has not answered.
func (t *taskwayRuns) owesTurnEnd(token claim.Token, generation uint64) bool {
	if t == nil {
		return false
	}
	agents, _, _ := t.held()
	return agents != nil && agents.OwesTurnEnd(token, generation)
}

// startedTask is the task launch whose start this daemon last let the agent of a run begin.
type startedTask struct {
	generation uint64
	launch     claim.TaskLaunch
}

func (t *taskwayRuns) began(token claim.Token, generation uint64, launch claim.TaskLaunch) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.started == nil {
		t.started = map[claim.Token]startedTask{}
	}
	t.started[token] = startedTask{generation: generation, launch: launch}
}

func (t *taskwayRuns) forgetStarted(token claim.Token) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.started, token)
}

func (t *taskwayRuns) unfinishedTask(c supervise.Claim, ends *taskEnds) bool {
	t.mu.RLock()
	started, held := t.started[c.Token]
	agents := t.agents
	t.mu.RUnlock()
	if held && started.generation == c.Generation {
		return !ends.ended(started.launch)
	}
	if agents != nil && agents.StateTold(c.Token, c.Generation) && agents.WantsTask(c.Token) {
		return ends.boundWaiting(c)
	}
	return ends.boundOpen(c)
}

func (w *workflowRuntime) agentRunOrdered(token claim.Token, generation uint64) bool {
	return w.agentRuns.ordered(token, generation)
}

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
	w.custodyRefusals.mu.Lock()
	w.custodyRefusals.tell = noticeKeeper(st)
	w.custodyRefusals.mu.Unlock()
	p.agentRuns.mu.Lock()
	p.agentRuns.readIssues = func(token claim.Token) {
		if c, found := sup.claimView(token); found {
			go w.wakeTaskClaimSlot(ctx, c)
		}
	}
	p.agentRuns.refusals = &w.custodyRefusals
	p.agentRuns.mu.Unlock()
	p.agentRuns.decide(st, sup.claimView, w.taskWorkHold, authority)
	opening := agentOpening{publish: w.roleHoldersChanged, ready: func(_ context.Context, c supervise.Claim) { w.claimReady(c) }}
	if w.taskIssues == nil {
		opening.registered = func(_ context.Context, c supervise.Claim) { w.prepareReport(c) }
	}
	p.agentRuns.opens(opening)
	agents, registry, _ := p.agentRuns.held()
	var send func(context.Context, notify.Message) error
	if w.outbox != nil {
		send = w.outbox.reportSender
		w.outbox.agentRuns = p.agentRuns
	}
	notices := newTaskwayNotices(registry, agents, st, authority, w.taskWorkHold, w.declaredWaitStands, send,
		w.dispatchProject, time.Now, w.log)
	notices.refusals = &w.custodyRefusals
	p.agentRuns.tellsUnsaved(w.unsavedConversations(st).tell)
	p.agentRuns.tellAgain(notices.shorten)
	if w.taskIssues != nil {
		p.agentRuns.rereads(w.taskIssues.retryTold)
	}
	go notices.run(ctx)
	return nil
}
