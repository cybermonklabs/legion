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

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	refusalLastsAfter = 30 * time.Minute
	lateNoticeBound   = 10 * time.Second
)

var errTurnEndsUnwired = errors.New("this daemon keeps no end of a turn yet")

func noticeKeeper(st *store.Store) func(ctx context.Context, issue, key, reason string) error {
	records := record.NewStore()
	return func(ctx context.Context, issue, key, reason string) error {
		return api.KeepReportNotice(ctx, st.Pool(), records, issue, key, reason, "", time.Now())
	}
}

func controllerNoticeKeeper(st *store.Store) func(ctx context.Context, issue, key, text string) error {
	records := record.NewStore()
	return func(ctx context.Context, issue, key, text string) error {
		now := time.Now()
		return store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.TellController(ctx, tx, records, record.ControllerWord{Issue: issue, Key: key, At: now, Since: &time.Time{},
				Role: claim.RoleArchitect, Text: text}, now)
		})
	}
}

func lateNoticeKeeper(st *store.Store) func(context.Context, string, string, string, claim.Token) error {
	records := record.NewStore()
	return func(ctx context.Context, issue, key, reason string, worker claim.Token) error {
		return api.KeepReportNotice(ctx, st.Pool(), records, issue, key, reason, worker, time.Now())
	}
}

type taskwayRuns struct {
	telling sync.Mutex
	late    sync.Map // The keys of the late reports whose notice is saved or on its way.

	mu            sync.RWMutex
	agents        *taskway.Agents
	runs          *taskway.Registry
	post          func(claim.Token, supervise.Event) bool
	log           *slog.Logger
	recorder      taskwayRunRecorder
	now           func() time.Time
	launches      claimLaunchReader
	registered    func(claim.Token)
	reread        func(issue string)
	readIssues    func(claim.Token)
	dateWork      func(claim.Token)
	undated       map[claim.Token]string
	datesOwed     map[claim.Token]bool
	waiting       map[claim.Token]agentStateOfPod
	started       map[claim.Token]startedTask
	endsAtExit    map[claim.Token]string
	unsaved       map[claim.Token]unsavedOfRun
	tellUnsaved   func(claim.Token, taskway.Run, shimwire.LauncherUnsaved)
	clearUnsaved  func(claim.Token, taskway.Run, *shimwire.LauncherUnsaved)
	tellCancelled func(context.Context, claim.Token, shimwire.LauncherTurnEnd) error
	limits        shimwire.LauncherCallLimits
	refusals      *taskCustodyRefusals
	decideClaim   func(ctx context.Context, token claim.Token, ev supervise.Event) error
	opening       agentOpening

	controllerOpened chan struct{}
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

func newTaskwayRuns() *taskwayRuns {
	return &taskwayRuns{refusals: &taskCustodyRefusals{}, controllerOpened: make(chan struct{}, 1)}
}

type taskCustodyRefusals struct {
	mu             sync.Mutex
	seen           map[claim.TaskLaunch]map[string]bool
	over           map[claim.TaskLaunch]bool
	held           map[claim.TaskLaunch]bool
	refusing       map[claim.TaskLaunch]refusalSpan
	told           map[string]bool
	tell           func(ctx context.Context, issue, key, reason string) error
	tellLate       func(ctx context.Context, issue, key, reason string, worker claim.Token) error
	tellController func(ctx context.Context, issue, key, text string) error
	now            func() time.Time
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
	ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error)
	IssueTree(ctx context.Context, issue string) (string, error)
	TaskProcessLaunches(ctx context.Context, token claim.Token, generation uint64) ([]store.SavedTaskLaunch, error)
}

type claimLaunchReader interface {
	TaskClaimLaunches(ctx context.Context, token claim.Token) ([]store.SavedTaskLaunch, error)
}

type taskwayLaunchAuthority interface {
	TaskLaunchText(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error)
}

func (t *taskwayRuns) decide(launches claimLaunchReader) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.launches = launches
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
	state := taskway.AgentState{Connection: connection, Generation: child.Generation, Thumbprint: child.ProcessKey}
	if child.Agent != nil {
		state.Session, state.Conversation, state.Turn = child.Agent.Session, child.Agent.Conversation, child.Agent.Turn
		state.EndsUnsent = child.Agent.EndsUnsent
		state.Compacting, state.Unasked, state.LastUnasked = child.Agent.Compacting, child.Agent.Unasked, child.Agent.LastUnasked
		state.Stopped = child.Agent.Stopped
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
	t.unsavedConversation(token, taskway.Run{Generation: child.Generation, PodUID: podUID}, connection, child.Agent)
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
	before, heard := agents.State(token)
	if !heard {
		t.namesUndated(token, state.LastUnasked)
	}
	events := agents.Took(token, state)
	after, _ := agents.State(token)
	t.forget(token)
	for _, ev := range events {
		if post(token, opening.of(ev)) {
			continue
		}
		agents.Forget(token)
		t.keep(token, podUID, state)
		return
	}
	asks := !after.Unasked && !after.Compacting && (before.Unasked && after.Turn == before.Turn || t.isUndated(token, after.Turn))
	if asks {
		t.works(token)
	}
	if asks || slices.ContainsFunc(events, func(ev supervise.Event) bool {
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

func (t *taskwayRuns) works(token claim.Token) {
	t.mu.Lock()
	delete(t.undated, token)
	date := t.dateWork
	if date == nil {
		if t.datesOwed == nil {
			t.datesOwed = map[claim.Token]bool{}
		}
		t.datesOwed[token] = true
	}
	t.mu.Unlock()
	if date != nil {
		date(token)
	}
}

// datesWork sets what saves when an agent began to work. A launcher in a pod connects while the daemon still starts, so it
// saves that at once for each agent of whose work this daemon heard before it could.
func (t *taskwayRuns) datesWork(date func(claim.Token)) {
	t.mu.Lock()
	owed := t.datesOwed
	t.dateWork, t.datesOwed = date, nil
	t.mu.Unlock()
	for token := range owed {
		date(token)
	}
}

func (t *taskwayRuns) restoresUndated(token claim.Token) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.undated == nil {
		t.undated = map[claim.Token]string{}
	}
	t.undated[token] = ""
}

func (t *taskwayRuns) namesUndated(token claim.Token, turn string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if named, undated := t.undated[token]; undated && named == "" {
		t.undated[token] = turn
	}
}

func (t *taskwayRuns) isUndated(token claim.Token, turn string) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return turn != "" && t.undated[token] == turn
}

// turnOf is the turn that the agent of a session runs now. It is empty for an agent that rests or is compacted, for one whose
// turn has not asked the model yet, and for one whose launcher has not said its state to this daemon.
func (t *taskwayRuns) turnOf(token claim.Token, session string) string {
	if t == nil {
		return ""
	}
	agents, _, _ := t.held()
	if agents == nil {
		return ""
	}
	state, _ := agents.State(token)
	if state.Session != session || state.Compacting || state.Unasked {
		return ""
	}
	return state.Turn
}

// registers sets what hears of each registration of an agent's session.
func (t *taskwayRuns) registers(heard func(claim.Token)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.registered = heard
}

func (t *taskwayRuns) sessionRegistered(token claim.Token) {
	t.mu.RLock()
	heard := t.registered
	t.mu.RUnlock()
	if heard != nil {
		heard(token)
	}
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

func (t *taskwayRuns) TurnEnded(ctx context.Context, token claim.Token, podUID string, ended shimwire.LauncherTurnEnded) error {
	t.mu.RLock()
	runs, recorder, now, log := t.runs, t.recorder, t.now, t.log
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
	if worked := ended.End.Launches; len(worked) > 0 && ordered && run.Generation == ended.Generation {
		t.began(token, ended.Generation, worked[0].TaskLaunch)
	}
	if agents, _, _ := t.held(); agents != nil {
		asks := agents.Ended(token, ended.Generation, ended.End.Turn) || t.isUndated(token, ended.End.Turn)
		if asks && !ended.End.Unasked && !ended.End.Compaction {
			t.works(token)
		}
	}
	if _, _, post := t.held(); post != nil && ended.End.Settles() {
		post(token, supervise.StreamTurnEnd{Claim: token, Generation: ended.Generation, Saved: ended.End.Turn})
	}
	if !ordered {
		t.toldEndAfterExit(token, podUID)
	}
	if saved && log != nil {
		log.Info("taskway: a turn of an agent that the launcher runs has ended",
			"claim", token, "generation", ended.Generation, "session", ended.Session,
			"turn", ended.End.Turn, "number", ended.End.Number, "reason", ended.End.Reason)
	}
	if saved {
		t.readsIssuesOf(token)
	}
	if err := t.cancelledCall(ctx, token, ended.End); err != nil {
		return err
	}
	if err := t.silent(ctx, token, ended); err != nil {
		return err
	}
	return t.lastTry(ctx, token, ended)
}

// silent tells the architect once of each launch that the agent left open without a report or a wait, although the
// launcher had asked it. Of a launch that the architect itself left open it tells the project's controller. When that is
// not saved, the launcher sends the end of the turn again.
func (t *taskwayRuns) silent(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded) error {
	t.mu.RLock()
	launches := t.launches
	t.mu.RUnlock()
	issue, held := token.IssueKey()
	if ended.End.Silent == nil || !held {
		return nil
	}
	if launches == nil {
		return errTurnEndsUnwired
	}
	rows, err := launches.TaskClaimLaunches(ctx, token)
	if err != nil {
		return fmt.Errorf("read the task that the agent left open: %w", err)
	}
	slot, _ := token.Slot()
	for _, row := range rows {
		// A launch that an earlier run of the agent left open keeps that run's generation.
		named := row.Attempt == ended.End.Silent.Attempt && row.Launch == ended.End.Silent.Launch ||
			ended.End.Silent.Attempt == "" && row.ProcessGeneration == ended.Generation
		if !named || row.EndedAt != nil || row.Session != ended.Session {
			continue
		}
		if slot == claim.Agent(claim.RoleArchitect) {
			if err := t.tellController(issue, "silent/"+row.BindingID, workflow.SilentArchitect(issue, row.TaskLaunch, token)); err != nil {
				return fmt.Errorf("save the notice about a silent architect: %w", err)
			}
			continue
		}
		if err := t.tellArchitect(issue, "silent/"+row.BindingID, fmt.Sprintf("The %s of %s stopped work on its task %s (%s, attempt %s, launch %d) and says nothing about it: "+
			"there is no report, and no wait that the agent declared is open. Legion asked it, and it ended that turn without an answer too. "+
			"The task is still open. Ask the agent what it needs, or start the task again.",
			slot, issue, row.Task, row.Issue, row.Attempt, row.Launch), ""); err != nil {
			return fmt.Errorf("save the notice about a silent agent: %w", err)
		}
	}
	return nil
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
	delete(t.unsaved, token)
	if pod != "" {
		if t.endsAtExit == nil {
			t.endsAtExit = map[claim.Token]string{}
		}
		t.endsAtExit[token] = pod
	} else if !goesOn {
		delete(t.endsAtExit, token)
	}
	if runs != nil {
		runs.Forget(token)
	}
	t.mu.Unlock()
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

func restoreAgentRuns(ctx context.Context, reader taskwayRunReader, claims []supervise.Claim, registry *taskway.Registry, runs *taskwayRuns) error {
	living := map[claim.Token]taskway.Run{}
	for _, c := range claims {
		loc := c.Locator
		if loc == nil || !c.ProcessEndedAt().IsZero() || supervise.ClaimOver(&c) || loc.LauncherID() == "" {
			continue
		}
		living[c.Token] = taskway.Run{Generation: c.Generation, PodUID: loc.LauncherID()}
		if c.Step.TurnStartedAt.Before(c.LastTurnStart) {
			runs.restoresUndated(c.Token)
		}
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
			registry.Ordered(token, run)
			if record.Begun.Attempt != "" {
				runs.began(token, run.Generation, record.Begun)
			}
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
				err := t.tellArchitect(issue, "unanswered/"+report.Key, reason, token)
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

func (t *taskwayRuns) tellArchitect(issue, key, reason string, worker claim.Token) error {
	t.mu.RLock()
	refusals := t.refusals
	t.mu.RUnlock()
	refusals.mu.Lock()
	tell, late := refusals.tell, refusals.tellLate
	refusals.mu.Unlock()
	ctx, done := context.WithTimeout(context.Background(), lateNoticeBound)
	defer done()
	if worker != "" && late != nil {
		return late(ctx, issue, key, reason, worker)
	}
	if worker == "" && tell != nil {
		return tell(ctx, issue, key, reason)
	}
	return errors.New("the daemon still starts")
}

func (t *taskwayRuns) tellController(issue, key, text string) error {
	t.mu.RLock()
	refusals := t.refusals
	t.mu.RUnlock()
	refusals.mu.Lock()
	tell := refusals.tellController
	refusals.mu.Unlock()
	if tell == nil {
		return errors.New("the daemon still starts")
	}
	ctx, done := context.WithTimeout(context.Background(), lateNoticeBound)
	defer done()
	return tell(ctx, issue, key, text)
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

// startedTask is the task launch that the agent of a run had at the end of its last turn.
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

// unfinishedTask says whether the agent of the living run of a claim has begun a task that has not
// ended. An agent between turns has begun the launch that the newest end of a turn names, and a launch
// whose wait stands in Dispatch. In a turn, until that turn's end comes, it can have begun each launch
// bound to its session and process. A launch that an idle agent has not begun holds nothing: in a
// project release no agent hears of its task, so that hold would never end.
func (t *taskwayRuns) unfinishedTask(c supervise.Claim, ends *taskEnds) bool {
	// Read before the started launch, which TurnEnded keeps before it takes the turn's end as told.
	turnOpen := c.State == supervise.StateWorking || !t.stateTold(c.Token, c.Generation) || t.owesTurnEnd(c.Token, c.Generation)
	t.mu.RLock()
	started, held := t.started[c.Token]
	t.mu.RUnlock()
	return held && started.generation == c.Generation && !ends.ended(started.launch) || turnOpen && ends.boundOpen(c) ||
		ends.boundWaiting(c)
}

type agentWay struct{ program, oldPod string }

func agentPrograms(moves func(claim.Role) bool, backendFor func(claim.Role) runtime.Backend) func(claim.Role) string {
	return func(role claim.Role) string {
		if moves == nil || !moves(role) {
			return ""
		}
		return runtime.Backends[runtime.Of(backendFor(role))].AgentProgram
	}
}

func hasOldWay(program string) bool { return program != shimwire.AgentProgramCodex }

func nextAgentWay(programOf func(claim.Role) string, rt runtime.Runtime, token claim.Token, role claim.Role) agentWay {
	if programOf == nil {
		return agentWay{}
	}
	program := programOf(role)
	if program == "" {
		return agentWay{}
	}
	if pods, ok := rt.(runtime.IssuePodPrograms); ok && hasOldWay(program) {
		if pod, lacks := pods.PodLacksProgram(token, program); lacks {
			return agentWay{oldPod: pod}
		}
	}
	return agentWay{program: program}
}

func taskByCommand(programOf func(claim.Role) string, rt runtime.Runtime, runs *taskwayRuns) func(supervise.Claim) bool {
	return func(c supervise.Claim) bool {
		way := nextAgentWay(programOf, rt, c.Token, c.ServedRole())
		return supervise.TaskByCommand(c, way.program != "", runs.ordered(c.Token, c.Generation))
	}
}

func (w *workflowRuntime) agentRunOrdered(token claim.Token, generation uint64) bool {
	return w.agentRuns.ordered(token, generation)
}

func decideAgentRuns(ctx context.Context, p plan, sup *supervisor, w *workflowRuntime, st *store.Store) error {
	if p.agentRuns == nil {
		if w == nil || st == nil {
			return nil
		}
		return w.unsavedConversations(st).resume(pg.Track(ctx, pg.ClassBoot))
	}
	if sup == nil || w == nil || st == nil {
		return errors.New("the daemon runs agent programs, and its supervision, workflow or store is missing")
	}
	authority, ok := w.dispatch.(dispatch.TaskLaunchTextClient)
	if !ok {
		return errors.New("the daemon runs agent programs, and its Dispatch client cannot say whether a task launch is the current one")
	}
	w.agentRuns, w.agentProgramOf = p.agentRuns, p.agentProgramOf
	w.custodyRefusals.mu.Lock()
	w.custodyRefusals.tell = noticeKeeper(st)
	w.custodyRefusals.tellLate = lateNoticeKeeper(st)
	w.custodyRefusals.tellController = controllerNoticeKeeper(st)
	w.custodyRefusals.mu.Unlock()
	p.agentRuns.mu.Lock()
	p.agentRuns.readIssues = func(token claim.Token) {
		if c, found := sup.claimView(token); found {
			go w.wakeTaskClaimSlot(ctx, c)
		}
	}
	p.agentRuns.refusals = &w.custodyRefusals
	p.agentRuns.mu.Unlock()
	p.agentRuns.datesWork(func(token claim.Token) {
		startTaken := make(chan struct{})
		sup.drained(token, startTaken)
		go func() {
			select {
			case <-startTaken:
			case <-ctx.Done():
				return
			}
			if _, err := st.PutClaimStep(pg.Worker(ctx, pg.ClassSupervise), token, supervise.StepRecord{TurnStartedAt: time.Now()}); err != nil && ctx.Err() == nil {
				w.log.Warn("the daemon did not save when an agent began to work, so its issue looks quiet for longer than it is", "claim", token, "error", err)
			}
		}()
	})
	p.agentRuns.decide(st)
	opening := agentOpening{publish: w.roleHoldersChanged, ready: func(_ context.Context, c supervise.Claim) {
		w.claimReady(c)
		p.agentRuns.opensController(c)
	}}
	opening.registered = func(_ context.Context, c supervise.Claim) {
		if w.taskIssues == nil {
			w.prepareReport(c)
		}
		p.agentRuns.opensController(c)
	}
	p.agentRuns.opens(opening)
	_, registry, _ := p.agentRuns.held()
	var send func(context.Context, notify.Message) error
	if w.outbox != nil {
		send = w.outbox.reportSender
		w.outbox.agentRuns = p.agentRuns
	}
	notices := newTaskwayNotices(registry, st, authority, w.taskWorkHold, w.declaredWaitStands, send,
		w.dispatchProject, time.Now, w.log)
	notices.refusals = &w.custodyRefusals
	notices.role = w.taskRole
	if launcher, ok := sup.deps.Runtime.(taskWaitsLauncher); ok {
		notices.launcher = func(ctx context.Context, token claim.Token, run taskway.Run, session string, launch shimwire.LauncherTaskLaunch) error {
			ctx, cancel := context.WithTimeout(ctx, taskNoticePace)
			defer cancel()
			return launcher.AgentTaskWaits(ctx, token, run.PodUID, run.Generation, session, launch)
		}
	}
	unsaved := w.unsavedConversations(st)
	if err := unsaved.resume(pg.Track(ctx, pg.ClassBoot)); err != nil {
		return err
	}
	p.agentRuns.tellsUnsaved(unsaved.tell, unsaved.recovered)
	p.agentRuns.tellsCancelledCalls(w.cancelledCalls(st))
	p.agentRuns.registers(notices.registered)
	if w.taskIssues != nil {
		p.agentRuns.rereads(w.taskIssues.retryTold)
	}
	w.taskNotices.Store(notices)
	go notices.run(ctx)
	return nil
}
