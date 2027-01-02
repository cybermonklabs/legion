package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const (
	// taskNoticeRetry is the wait before the daemon tries a notice again that could not go out.
	taskNoticeRetry = 30 * time.Second
	taskNoticePace  = 5 * time.Second
	// taskNoticeSoon is how many refused tries the next one follows after taskNoticePace. An agent registers with the
	// daemon some seconds before it registers with Envoy, and Envoy refuses a message to it in between.
	taskNoticeSoon  = 6
	causeRegistered = "the session registered"
	causeFailed     = "the send before it failed"
)

// taskWaitingNotice is the payload of the message that tells an agent a task waits for it. The text
// beside it says the same in words, for a reader that takes no payload.
type taskWaitingNotice struct {
	Kind    string `json:"kind"`
	Issue   string `json:"issue"`
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
	Launch  uint64 `json:"launch"`
}

// taskNoticeState is the one notice of a launch for the session it is bound to.
type taskNoticeState struct {
	session string
	nextAt  time.Time
	triedAt time.Time
	// reached is the time of the newest report that messages reach the session again, if one came since the notice was tried.
	reached time.Time
	// cause says what made the notice due again. It is empty while nothing did.
	cause string
	sent  bool
	// taken says that Envoy took the last try.
	taken bool
	// registered says that the session registered while the last try was out.
	registered bool
	// refused counts the tries that Envoy refused since the session registered with the daemon.
	refused int
	read    bool

	launcherTold bool
	launcherAt   time.Time
}

func (s *taskNoticeState) due(now time.Time) bool { return !s.sent && !s.read && !now.Before(s.nextAt) }

type taskWaitsLauncher interface {
	AgentTaskWaits(ctx context.Context, token claim.Token, podUID string, generation uint64, session string, launch shimwire.LauncherTaskLaunch) error
}

type taskwayNotices struct {
	registry  *taskway.Registry
	launches  taskwayLaunchReader
	authority taskwayLaunchAuthority
	hold      func(context.Context, string) (taskWorkHold, error)
	waits     func(context.Context, []store.SavedTaskLaunch) (bool, error)
	send      func(context.Context, notify.Message) error
	launcher  func(ctx context.Context, token claim.Token, run taskway.Run, session string, launch shimwire.LauncherTaskLaunch) error
	project   string
	now       func() time.Time
	log       *slog.Logger
	refusals  *taskCustodyRefusals

	mu    sync.Mutex
	told  map[claim.Token]map[claim.TaskLaunch]*taskNoticeState
	pace  time.Duration
	taken chan struct{}
}

func newTaskwayNotices(registry *taskway.Registry, launches taskwayLaunchReader, authority taskwayLaunchAuthority,
	hold func(context.Context, string) (taskWorkHold, error), waits func(context.Context, []store.SavedTaskLaunch) (bool, error),
	send func(context.Context, notify.Message) error, project string, now func() time.Time, log *slog.Logger,
) *taskwayNotices {
	return &taskwayNotices{registry: registry, launches: launches, authority: authority, hold: hold, waits: waits, send: send,
		project: project, now: now, log: log, told: map[claim.Token]map[claim.TaskLaunch]*taskNoticeState{},
		refusals: &taskCustodyRefusals{},
		pace:     taskNoticePace, taken: make(chan struct{}, 1)}
}

// run sends each launch its one notice. A pass reads the claim's launches, and asks Dispatch only about a launch whose
// notice has not gone out.
func (n *taskwayNotices) run(ctx context.Context) {
	ticker := time.NewTicker(n.pace)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-n.taken:
		}
		n.pass(ctx)
	}
}

// reached takes a report that messages reach session again. A notice tried before the report can be lost, and Envoy gives
// a message whose key it knows to nobody a second time, so the notice goes out under a key of its own for this report.
// Where it was tried just now, it goes out at least one taskNoticePace later: a burst of reports brings no burst of messages.
func (n *taskwayNotices) reached(session string, at time.Time) {
	n.again("messages reach the session again", func(_ claim.Token, held *taskNoticeState) bool {
		if held.session != session || held.triedAt.IsZero() {
			return false
		}
		held.reached = at
		return true
	})
}

// resumed takes the end of a project pause: each notice goes out again under its own key, so Envoy gives it only to an
// agent that it did not reach.
func (n *taskwayNotices) resumed() {
	n.again("the pause of the project ended", func(claim.Token, *taskNoticeState) bool { return true })
}

// registered takes the registration of an agent's session. Envoy refuses a notice to a session that it does not know yet.
// That notice goes out again under its own key, and does not wait for taskNoticeRetry.
func (n *taskwayNotices) registered(token claim.Token) {
	n.again(causeRegistered, func(of claim.Token, held *taskNoticeState) bool {
		if of != token || held.triedAt.IsZero() {
			return false
		}
		if held.taken {
			held.launcherTold, held.launcherAt = false, time.Time{}
			return false
		}
		held.refused = 0
		if held.sent {
			// The try is out. Only its refusal makes the notice due again (sendOne).
			held.registered = true
			return false
		}
		return true
	})
}

func (n *taskwayNotices) again(cause string, of func(claim.Token, *taskNoticeState) bool) {
	n.mu.Lock()
	for token, launches := range n.told {
		for _, held := range launches {
			if !held.read && of(token, held) {
				n.dueAgain(held, cause)
			}
		}
	}
	n.mu.Unlock()
	n.lookNow()
}

// dueAgain makes a notice due now, or one pace after its last try where that is later. The loop is woken then, because its
// own tick can come just before that time.
func (n *taskwayNotices) dueAgain(held *taskNoticeState, cause string) {
	now := n.now()
	held.sent, held.nextAt, held.cause = false, now, cause
	if earliest := held.triedAt.Add(taskNoticePace); now.Before(earliest) {
		held.nextAt = earliest
		time.AfterFunc(earliest.Sub(now), n.lookNow)
	}
}

func (n *taskwayNotices) lookNow() {
	select {
	case n.taken <- struct{}{}:
	default:
	}
}

// noticeEvents hands the notices what makes them go out again, once it is stored: the report that messages reach a session
// again, and the end of a project pause.
type noticeEvents struct{ w *workflowRuntime }

func (h noticeEvents) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	var again func(*taskwayNotices)
	switch fact := fact.(type) {
	case intake.ProjectResumed:
		again = (*taskwayNotices).resumed
	case intake.ListenerWake:
		if fact.Kind == intake.ListenerWakeReady {
			again = func(n *taskwayNotices) { n.reached(fact.Session, fact.At) }
		}
	}
	if again != nil {
		pg.OnCommit(ctx, func() {
			if notices := h.w.taskNotices.Load(); notices != nil {
				again(notices)
			}
		})
	}
	return intake.Result{}, nil
}

func (n *taskwayNotices) pass(ctx context.Context) {
	for token, run := range n.registry.Runs() {
		if err := n.tell(ctx, token, run); err != nil && n.log != nil {
			n.log.Warn("taskway: could not tell an agent that its task waits", "claim", token, "error", err)
		}
	}
}

func (n *taskwayNotices) tell(ctx context.Context, token claim.Token, run taskway.Run) error {
	rows, err := n.launches.TaskProcessLaunches(ctx, token, run.Generation)
	if err != nil {
		return err
	}
	var open []store.SavedTaskLaunch
	for _, row := range rows {
		if row.EndedAt == nil && row.Session != "" {
			open = append(open, row)
		}
	}
	due, untold := n.dueOf(token, open)
	for _, row := range untold {
		n.tellLauncher(ctx, token, run, row)
	}
	if len(due) == 0 {
		return nil
	}
	if left, err := n.leftTree(ctx, token); left || err != nil {
		return err
	}
	var ready []store.SavedTaskLaunch
	var sendErrors error
	for _, row := range due {
		hold, err := n.hold(ctx, row.Issue)
		if err != nil {
			sendErrors = errors.Join(sendErrors, err)
			continue
		}
		if hold != taskWorkFree {
			continue
		}
		word, err := n.authority.TaskLaunchText(ctx, row.TaskLaunch, row.Session, row.TaskLaunchProof)
		read := word.TaskText != nil && word.TaskText.ReadAt != nil
		switch {
		case taskCustodyRefusal(err), dispatchForbidden(err):
			n.refusals.note(n.log, row.TaskLaunch, err)
			n.askLater(token, row.TaskLaunch)
			sendErrors = errors.Join(sendErrors, n.refusals.refused(ctx, token, row, err))
			continue
		case err != nil:
			sendErrors = errors.Join(sendErrors, err, n.refusals.refused(ctx, token, row, err))
			continue
		case read:
			n.finished(token, row.TaskLaunch)
			continue
		case !word.Eligible || word.TaskText == nil || word.TaskText.BoundAt == nil:
			continue
		}
		ready = append(ready, row)
	}
	if len(ready) == 0 {
		return sendErrors
	}
	// A message would end a wait that the agent declared, so it goes out after the end of that wait.
	waits, err := n.waits(ctx, open)
	sendErrors = errors.Join(sendErrors, err)
	for _, row := range ready {
		if waits || err != nil {
			n.askLater(token, row.TaskLaunch)
		} else if taken, sendErr := n.sendOne(ctx, token, row); taken {
			n.tellLauncher(ctx, token, run, row)
		} else {
			sendErrors = errors.Join(sendErrors, sendErr)
		}
	}
	return sendErrors
}

func (n *taskwayNotices) tellLauncher(ctx context.Context, token claim.Token, run taskway.Run, row store.SavedTaskLaunch) {
	if n.launcher == nil {
		return
	}
	err := n.launcher(ctx, token, run, row.Session, shimwire.LauncherTaskLaunch{TaskLaunch: row.TaskLaunch, BindingID: row.BindingID})
	n.mu.Lock()
	defer n.mu.Unlock()
	state, ok := n.told[token][row.TaskLaunch]
	if !ok || state.session != row.Session {
		return
	}
	if err == nil || errors.Is(err, runtime.ErrOrderNotTaken) || errors.Is(err, runtime.ErrOrderStale) {
		state.launcherTold = true
		return
	}
	state.launcherAt = n.now().Add(taskNoticeRetry)
	if n.log != nil {
		n.log.Warn("taskway: the launcher did not hear that the notice of a task went out; it is told again later", "claim", token,
			"session", row.Session, "issue", row.Issue, "attempt", row.Attempt, "launch", row.Launch, "error", err)
	}
}

func (n *taskwayNotices) leftTree(ctx context.Context, token claim.Token) (bool, error) {
	c, found, err := n.launches.ReadClaim(ctx, token)
	if err != nil || !found || c.Tree == "" {
		return false, err
	}
	placed, err := n.launches.IssueTree(ctx, c.Issue)
	return err == nil && placed != c.Tree, err
}

// dueOf keeps one state for each open launch of the claim, drops what no longer stands open, and
// answers the launches whose notice is due now, and those whose taken notice the launcher has not heard of.
func (n *taskwayNotices) dueOf(token claim.Token, open []store.SavedTaskLaunch) (due, untold []store.SavedTaskLaunch) {
	now := n.now()
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(open) == 0 {
		delete(n.told, token)
		return nil, nil
	}
	held, kept := n.told[token], map[claim.TaskLaunch]*taskNoticeState{}
	for _, row := range open {
		if n.refusals.isOver(row.TaskLaunch) {
			continue
		}
		state, ok := held[row.TaskLaunch]
		if !ok || state.session != row.Session {
			state = &taskNoticeState{session: row.Session}
		}
		kept[row.TaskLaunch] = state
		switch {
		case state.due(now):
			due = append(due, row)
		case state.sent && state.taken && !state.read && !state.launcherTold && !now.Before(state.launcherAt):
			untold = append(untold, row)
		}
	}
	n.told[token] = kept
	return due, untold
}

func (n *taskwayNotices) finished(token claim.Token, launch claim.TaskLaunch) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if state, ok := n.told[token][launch]; ok {
		state.read = true
	}
}

func (n *taskwayNotices) askLater(token claim.Token, launch claim.TaskLaunch) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if state, ok := n.told[token][launch]; ok {
		state.nextAt = n.now().Add(taskNoticeRetry)
	}
}

// sendOne says whether Envoy took the notice. A refusal that the next try follows soon is no error.
func (n *taskwayNotices) sendOne(ctx context.Context, token claim.Token, row store.SavedTaskLaunch) (bool, error) {
	if n.send == nil {
		return false, fmt.Errorf("the daemon cannot tell %s of its task without a session sender", row.Session)
	}
	payload, err := json.Marshal(taskWaitingNotice{Kind: "task-waiting", Issue: row.Issue, Task: row.Task,
		Attempt: row.Attempt, Launch: row.Launch})
	if err != nil {
		return false, err
	}
	text := fmt.Sprintf("A task of %s waits for you: %s, attempt %s, launch %d.\nRun `dispatch task start` when you are ready: it starts the task and prints its text.",
		row.Issue, row.Task, row.Attempt, row.Launch)
	key := fmt.Sprintf("legion-task-waiting/%s/%s/%d", row.Issue, row.Attempt, row.Launch)

	n.mu.Lock()
	state, ok := n.told[token][row.TaskLaunch]
	if !ok {
		n.mu.Unlock()
		return false, nil
	}
	// This is set before the send, so a report or the end of a pause that comes while the send is out stands.
	state.sent, state.taken, state.registered, state.triedAt = true, false, false, n.now()
	cause := cmp.Or(state.cause, "the daemon has not sent it since it started")
	if !state.reached.IsZero() {
		key = fmt.Sprintf("%s/reached/%d", key, state.reached.UnixMilli())
	}
	n.mu.Unlock()
	err = n.send(ctx, notify.Message{Target: row.Session, SourceSession: dispatch.DaemonSession(n.project),
		Text: text, Payload: string(payload), IdempotencyKey: key, LiveOnly: true})
	n.mu.Lock()
	defer n.mu.Unlock()
	state.taken = err == nil
	if err != nil {
		soon := errors.Is(err, notify.ErrRefused) && state.refused < taskNoticeSoon
		switch {
		case !state.sent:
		case state.registered:
			n.dueAgain(state, causeRegistered)
		case soon:
			state.refused++
			n.dueAgain(state, causeFailed)
		default:
			state.sent, state.nextAt, state.cause = false, n.now().Add(taskNoticeRetry), causeFailed
		}
		if !soon {
			return false, err
		}
		if n.log != nil {
			n.log.Info("taskway: Envoy did not take the message that a task waits; it goes out again soon", "claim", token,
				"session", row.Session, "issue", row.Issue, "attempt", row.Attempt, "launch", row.Launch, "error", err)
		}
		return false, nil
	}
	if n.log != nil {
		n.log.Info("taskway: told an agent that its task waits", "claim", token, "session", row.Session, "issue", row.Issue,
			"attempt", row.Attempt, "launch", row.Launch, "cause", cause)
	}
	return true, nil
}
