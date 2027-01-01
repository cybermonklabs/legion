package daemon

import (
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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const (
	taskNoticeFirstRepeat = 30 * time.Second
	taskNoticeLongest     = 5 * time.Minute
	taskNoticePace        = 5 * time.Second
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

type taskNoticeState struct {
	session string
	nextAt  time.Time
	sentAt  time.Time
	gap     time.Duration
	sent    int
	done    bool
}

func (s *taskNoticeState) due(now time.Time, wanted bool) bool {
	return (!s.done || wanted) && !now.Before(s.nextAt)
}

type taskwayNotices struct {
	registry  *taskway.Registry
	agents    *taskway.Agents
	launches  taskwayLaunchReader
	authority taskwayLaunchAuthority
	hold      func(context.Context, string) (taskWorkHold, error)
	waits     func(context.Context, []store.SavedTaskLaunch) (bool, error)
	send      func(context.Context, notify.Message) error
	project   string
	now       func() time.Time
	log       *slog.Logger
	refusals  *taskCustodyRefusals

	mu    sync.Mutex
	told  map[claim.Token]map[claim.TaskLaunch]*taskNoticeState
	pace  time.Duration
	taken chan struct{}
}

func newTaskwayNotices(registry *taskway.Registry, agents *taskway.Agents, launches taskwayLaunchReader, authority taskwayLaunchAuthority,
	hold func(context.Context, string) (taskWorkHold, error), waits func(context.Context, []store.SavedTaskLaunch) (bool, error),
	send func(context.Context, notify.Message) error, project string, now func() time.Time, log *slog.Logger,
) *taskwayNotices {
	return &taskwayNotices{registry: registry, agents: agents, launches: launches, authority: authority, hold: hold, waits: waits, send: send,
		project: project, now: now, log: log, told: map[claim.Token]map[claim.TaskLaunch]*taskNoticeState{},
		refusals: &taskCustodyRefusals{},
		pace:     taskNoticePace, taken: make(chan struct{}, 1)}
}

// run says it again while the daemon lives. A pass reads the claim's launches, and asks Dispatch
// only about a launch whose next notice is due, because an agent that was told a minute ago is no
// reason to ask anything of anybody.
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

func (n *taskwayNotices) shorten(token claim.Token) {
	n.bringForward(token, taskNoticeFirstRepeat, func(*taskNoticeState) bool { return true })
	n.lookNow()
}

// reached takes a report that messages reach session again: a notice sent before it can be lost, so each task that still
// waits for that session is said again at once, and where a notice of it went out just now, one taskNoticePace after that
// notice: a burst of reports brings no burst of messages. An agent that has read its task hears nothing, except one that asked to
// start it and got no leave yet (Agents.WantsTask): it waits for this message.
func (n *taskwayNotices) reached(session string) {
	for token := range n.registry.Runs() {
		n.bringForward(token, 0, func(held *taskNoticeState) bool { return held.session == session })
	}
	n.lookNow()
}

func (n *taskwayNotices) bringForward(token claim.Token, wait time.Duration, of func(*taskNoticeState) bool) {
	soon, wanted := n.now().Add(wait), n.agents.WantsTask(token)
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, held := range n.told[token] {
		if held.done && !wanted || !of(held) {
			continue
		}
		held.gap = taskNoticeFirstRepeat
		next := soon
		if earliest := held.sentAt.Add(taskNoticePace); next.Before(earliest) {
			next = earliest
		}
		if next.Before(held.nextAt) {
			held.nextAt = next
		}
	}
}

func (n *taskwayNotices) lookNow() {
	select {
	case n.taken <- struct{}{}:
	default:
	}
}

// deliveryReady hands the report that messages reach a session again to the notices, once the report is stored.
type deliveryReady struct{ w *workflowRuntime }

func (h deliveryReady) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if wake, ok := fact.(intake.ListenerWake); ok && wake.Kind == intake.ListenerWakeReady {
		pg.OnCommit(ctx, func() {
			if notices := h.w.taskNotices.Load(); notices != nil {
				notices.reached(wake.Session)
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
	due := n.dueOf(token, open)
	if len(due) == 0 {
		return nil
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
		case read && !n.agents.WantsTask(token):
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
		} else {
			sendErrors = errors.Join(sendErrors, n.sendOne(ctx, token, row))
		}
	}
	return sendErrors
}

// dueOf keeps one state for each open launch of the claim, drops what no longer stands open, and
// answers the launches whose notice is due now.
func (n *taskwayNotices) dueOf(token claim.Token, open []store.SavedTaskLaunch) []store.SavedTaskLaunch {
	now, wanted := n.now(), n.agents.WantsTask(token)
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(open) == 0 {
		delete(n.told, token)
		return nil
	}
	held, kept := n.told[token], map[claim.TaskLaunch]*taskNoticeState{}
	var due []store.SavedTaskLaunch
	for _, row := range open {
		if n.refusals.isOver(row.TaskLaunch) {
			continue
		}
		state, ok := held[row.TaskLaunch]
		if !ok || state.session != row.Session {
			state = &taskNoticeState{session: row.Session, gap: taskNoticeFirstRepeat}
		}
		kept[row.TaskLaunch] = state
		if state.due(now, wanted) {
			due = append(due, row)
		}
	}
	n.told[token] = kept
	return due
}

func (n *taskwayNotices) finished(token claim.Token, launch claim.TaskLaunch) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if state, ok := n.told[token][launch]; ok {
		state.done = true
	}
}

func (n *taskwayNotices) askLater(token claim.Token, launch claim.TaskLaunch) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if state, ok := n.told[token][launch]; ok {
		state.nextAt = n.now().Add(taskNoticeFirstRepeat)
	}
}

func (n *taskwayNotices) sendOne(ctx context.Context, token claim.Token, row store.SavedTaskLaunch) error {
	if n.send == nil {
		return fmt.Errorf("the daemon cannot tell %s of its task without a session sender", row.Session)
	}
	now := n.now()
	n.mu.Lock()
	state, ok := n.told[token][row.TaskLaunch]
	if !ok {
		n.mu.Unlock()
		return nil
	}
	// The next time is set before the send, so what brings it forward while the send is out stands.
	state.sent++
	if state.sent > 1 {
		state.gap = min(state.gap*2, taskNoticeLongest)
	}
	state.sentAt, state.nextAt = now, now.Add(state.gap)
	n.mu.Unlock()

	payload, err := json.Marshal(taskWaitingNotice{Kind: "task-waiting", Issue: row.Issue, Task: row.Task,
		Attempt: row.Attempt, Launch: row.Launch})
	if err != nil {
		return err
	}
	text := fmt.Sprintf("A task of %s waits for you: %s, attempt %s, launch %d.\nRead it with `dispatch start-task`, and take it when you are ready.",
		row.Issue, row.Task, row.Attempt, row.Launch)
	key := fmt.Sprintf("legion-task-waiting/%s/%s/%d/%d", row.Issue, row.Attempt, row.Launch, now.UnixNano())
	err = n.send(ctx, notify.Message{Target: row.Session, SourceSession: dispatch.DaemonSession(n.project),
		Text: text, Payload: string(payload), IdempotencyKey: key, LiveOnly: true})
	n.mu.Lock()
	defer n.mu.Unlock()
	state.nextAt = now.Add(state.gap)
	return err
}
