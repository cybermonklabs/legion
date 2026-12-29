package daemon

import (
	"context"
	"encoding/json"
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
	launch  claim.TaskLaunch
	session string
	nextAt  time.Time
	gap     time.Duration
	sent    int
}

// taskwayNotices tells the agent of a run that a task waits for it. A launcher of an agent run never
// hands its agent a task: the agent asks for it where it is ready, so a task saved in Dispatch would
// lie there unread until the agent happens to look. The daemon says that it is there, and says it
// again, until Dispatch records that the agent read it.
type taskwayNotices struct {
	registry  *taskway.Registry
	launches  taskwayLaunchReader
	authority taskwayLaunchAuthority
	hold      func(context.Context, string) (taskWorkHold, error)
	send      func(context.Context, notify.Message) error
	project   string
	now       func() time.Time
	log       *slog.Logger

	mu    sync.Mutex
	told  map[claim.Token]*taskNoticeState
	pace  time.Duration
	taken chan struct{}
}

func newTaskwayNotices(registry *taskway.Registry, launches taskwayLaunchReader, authority taskwayLaunchAuthority,
	hold func(context.Context, string) (taskWorkHold, error), send func(context.Context, notify.Message) error,
	project string, now func() time.Time, log *slog.Logger,
) *taskwayNotices {
	return &taskwayNotices{registry: registry, launches: launches, authority: authority, hold: hold, send: send,
		project: project, now: now, log: log, told: map[claim.Token]*taskNoticeState{}, pace: taskNoticePace,
		taken: make(chan struct{}, 1)}
}

// run says it again while the daemon lives. A pass costs one read of the claim's launches and one
// ask of Dispatch for each open launch, and the daemon makes it only for a claim whose run it
// ordered this way.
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

// shorten brings the next notice back to the first repeat, because the agent just ended a turn: it
// is awake now, and a task that waits is worth saying again at once.
func (n *taskwayNotices) shorten(token claim.Token) {
	n.mu.Lock()
	if held, ok := n.told[token]; ok {
		held.gap = taskNoticeFirstRepeat
		held.nextAt = n.now().Add(taskNoticeFirstRepeat)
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
			n.log.Warn("taskway: could not tell an agent that its task waits", "claim", token, "error", err)
		}
	}
}

func (n *taskwayNotices) tell(ctx context.Context, token claim.Token, run taskway.Run) error {
	rows, err := n.launches.TaskProcessLaunches(ctx, token, run.Generation)
	if err != nil {
		return err
	}
	var waiting []store.SavedTaskLaunch
	for _, row := range rows {
		if row.EndedAt == nil && row.Session != "" {
			waiting = append(waiting, row)
		}
	}
	if len(waiting) == 0 {
		n.forget(token)
		return nil
	}
	issue, _ := token.Issue()
	if hold, err := n.hold(ctx, issue); err != nil || hold != taskWorkFree {
		return err
	}
	for _, row := range waiting {
		word, err := n.authority.TaskLaunchText(ctx, row.TaskLaunch, row.Session, row.TaskLaunchProof)
		switch {
		case taskCustodyRefusal(err):
			continue
		case err != nil:
			return err
		case !word.Eligible || !taskTextWaitsUnread(word):
			continue
		}
		if err := n.sendOne(ctx, token, row); err != nil {
			return err
		}
	}
	return nil
}

// taskTextWaitsUnread says whether Dispatch holds a text for this launch that the worker never asked
// for. A read text is no reason to say anything: the agent has the task, and what it does with it is
// its own work.
func taskTextWaitsUnread(word dispatch.TaskLaunchWord) bool {
	return word.TaskText != nil && word.TaskText.BoundAt != nil && word.TaskText.ReadAt == nil
}

func (n *taskwayNotices) sendOne(ctx context.Context, token claim.Token, row store.SavedTaskLaunch) error {
	now := n.now()
	n.mu.Lock()
	held, ok := n.told[token]
	if !ok || held.launch != row.TaskLaunch || held.session != row.Session {
		held = &taskNoticeState{launch: row.TaskLaunch, session: row.Session, gap: taskNoticeFirstRepeat}
		n.told[token] = held
	}
	if held.sent > 0 && now.Before(held.nextAt) {
		n.mu.Unlock()
		return nil
	}
	key := fmt.Sprintf("legion-task-waiting/%s/%s/%d/%d", row.Issue, row.Attempt, row.Launch, held.sent)
	n.mu.Unlock()

	payload, err := json.Marshal(taskWaitingNotice{Kind: "task-waiting", Issue: row.Issue, Task: row.Task,
		Attempt: row.Attempt, Launch: row.Launch})
	if err != nil {
		return err
	}
	text := fmt.Sprintf("A task of %s waits for you: %s, attempt %s, launch %d.\nRead it with the task command of dispatch, and take it when you are ready.",
		row.Issue, row.Task, row.Attempt, row.Launch)
	if n.send == nil {
		return fmt.Errorf("the daemon cannot tell %s of its task without a session sender", row.Session)
	}
	if err := n.send(ctx, notify.Message{Target: row.Session, SourceSession: dispatch.DaemonSession(n.project),
		Text: text, Payload: string(payload), IdempotencyKey: key, LiveOnly: true}); err != nil {
		return err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	held.sent++
	if held.sent > 1 {
		held.gap = min(held.gap*2, taskNoticeLongest)
	}
	held.nextAt = now.Add(held.gap)
	return nil
}

func (n *taskwayNotices) forget(token claim.Token) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.told, token)
}
