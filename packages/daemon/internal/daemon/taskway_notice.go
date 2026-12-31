package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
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
	gap     time.Duration
	sent    int
	read    bool
	started bool
	settled string
}

func (s *taskNoticeState) due(now time.Time, rest agentRest) bool {
	if (s.read || s.started) && (!rest.idle || rest.end.Turn == s.settled) {
		return false
	}
	return !now.Before(s.nextAt)
}

func (s *taskNoticeState) later(now time.Time) {
	s.nextAt = now.Add(s.gap)
	s.gap = min(s.gap*2, taskNoticeLongest)
}

type taskwayNotices struct {
	registry  *taskway.Registry
	agents    *taskway.Agents
	launches  taskwayLaunchReader
	authority taskwayLaunchAuthority
	hold      func(context.Context, string) (taskWorkHold, error)
	send      func(context.Context, notify.Message) error
	idle      idleAgents
	project   string
	now       func() time.Time
	log       *slog.Logger
	refusals  *taskCustodyRefusals

	mu    sync.Mutex
	told  map[claim.Token]map[claim.TaskLaunch]*taskNoticeState
	rests map[claim.Token]restSince
	waits map[claim.Token]waitLook
	news  map[claim.Token]int
	pace  time.Duration
	taken chan struct{}
}

func newTaskwayNotices(registry *taskway.Registry, agents *taskway.Agents, launches taskwayLaunchReader, authority taskwayLaunchAuthority,
	hold func(context.Context, string) (taskWorkHold, error), send func(context.Context, notify.Message) error, idle idleAgents,
	project string, now func() time.Time, log *slog.Logger,
) *taskwayNotices {
	return &taskwayNotices{registry: registry, agents: agents, launches: launches, authority: authority, hold: hold, send: send, idle: idle,
		project: project, now: now, log: log, told: map[claim.Token]map[claim.TaskLaunch]*taskNoticeState{},
		rests: map[claim.Token]restSince{}, waits: map[claim.Token]waitLook{}, news: map[claim.Token]int{}, refusals: &taskCustodyRefusals{},
		pace: taskNoticePace, taken: make(chan struct{}, 1)}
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
	now := n.now()
	n.mu.Lock()
	n.news[token]++
	for _, held := range n.told[token] {
		held.gap = taskNoticeFirstRepeat
		if soon := now.Add(taskNoticeFirstRepeat); soon.Before(held.nextAt) {
			held.nextAt = soon
		}
	}
	n.mu.Unlock()
	select {
	case n.taken <- struct{}{}:
	default:
	}
}

func (n *taskwayNotices) pass(ctx context.Context) {
	for token, run := range n.registry.Runs() {
		if err := n.tell(ctx, token, run); err != nil && n.log != nil {
			n.log.Warn("taskway: could not tell an agent of its task", "claim", token, "error", err)
		}
	}
}

func (n *taskwayNotices) tell(ctx context.Context, token claim.Token, run taskway.Run) error {
	seen := n.now()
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
	rest, sendErrors := n.restOf(ctx, token, run)
	sendErrors = errors.Join(sendErrors, n.lookAtWaits(ctx, token, open, rest, seen))
	if len(open) == 0 {
		n.dueOf(token, nil, agentRest{})
		return sendErrors
	}
	for _, row := range n.dueOf(token, open, rest) {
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
			n.update(token, row.TaskLaunch, func(s *taskNoticeState) { s.nextAt = n.now().Add(taskNoticeFirstRepeat) })
			sendErrors = errors.Join(sendErrors, n.refusals.refused(ctx, token, row, err))
			continue
		case err != nil:
			sendErrors = errors.Join(sendErrors, err, n.refusals.refused(ctx, token, row, err))
			continue
		case read || rest.had(row):
			n.update(token, row.TaskLaunch, func(s *taskNoticeState) { s.read = read })
			sendErrors = errors.Join(sendErrors, n.askForReport(ctx, token, row, rest))
			continue
		case !word.Eligible || word.TaskText == nil || word.TaskText.BoundAt == nil:
			continue
		}
		if held, err := n.heldAfterFailure(ctx, token, row, rest); held {
			sendErrors = errors.Join(sendErrors, err)
			continue
		}
		if err := n.sendOne(ctx, token, row); err != nil {
			sendErrors = errors.Join(sendErrors, err)
		}
	}
	return sendErrors
}

// dueOf keeps one state for each open launch of the claim, drops what no longer stands open, and
// answers the launches whose notice is due now.
func (n *taskwayNotices) dueOf(token claim.Token, open []store.SavedTaskLaunch, rest agentRest) []store.SavedTaskLaunch {
	now := n.now()
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(open) == 0 {
		delete(n.told, token)
		delete(n.rests, token)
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
		if rest.end.Turn != "" {
			state.started = rest.had(row)
		}
		if state.due(now, rest) {
			due = append(due, row)
		}
	}
	n.told[token] = kept
	return due
}

func (n *taskwayNotices) update(token claim.Token, launch claim.TaskLaunch, change func(*taskNoticeState)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if state, ok := n.told[token][launch]; ok {
		change(state)
	}
}

func (n *taskwayNotices) sendOne(ctx context.Context, token claim.Token, row store.SavedTaskLaunch) error {
	if n.send == nil {
		return fmt.Errorf("the daemon cannot tell %s of its task without a session sender", row.Session)
	}
	n.mu.Lock()
	state, ok := n.told[token][row.TaskLaunch]
	if !ok {
		n.mu.Unlock()
		return nil
	}
	n.mu.Unlock()

	payload, err := json.Marshal(taskWaitingNotice{Kind: "task-waiting", Issue: row.Issue, Task: row.Task,
		Attempt: row.Attempt, Launch: row.Launch})
	if err != nil {
		return err
	}
	text := fmt.Sprintf("A task of %s waits for you: %s, attempt %s, launch %d.\nRead it with `dispatch start-task`, and take it when you are ready.",
		row.Issue, row.Task, row.Attempt, row.Launch)
	now := n.now()
	key := fmt.Sprintf("legion-task-waiting/%s/%s/%d/%d", row.Issue, row.Attempt, row.Launch, now.UnixNano())
	err = n.send(ctx, notify.Message{Target: row.Session, SourceSession: dispatch.DaemonSession(n.project),
		Text: text, Payload: string(payload), IdempotencyKey: key, LiveOnly: true})
	n.mu.Lock()
	defer n.mu.Unlock()
	state.sent++
	if state.sent > 1 {
		state.gap = min(state.gap*2, taskNoticeLongest)
	}
	state.nextAt = now.Add(state.gap)
	return err
}
