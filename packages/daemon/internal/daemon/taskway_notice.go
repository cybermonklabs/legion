package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

type taskWaitingNotice struct {
	Kind    string `json:"kind"`
	Issue   string `json:"issue"`
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
	Launch  uint64 `json:"launch"`
}

type taskNoticeWork struct {
	token   claim.Token
	run     taskway.Run
	launch  claim.TaskLaunch
	session string
}

type taskwayNotices struct {
	registry  *taskway.Registry
	agents    *taskway.Agents
	launches  taskwayLaunchReader
	authority taskwayLaunchAuthority
	hold      func(context.Context, string) (taskWorkHold, error)
	send      func(context.Context, notify.Message) error
	project   string
	log       *slog.Logger
	refusals  *taskCustodyRefusals

	mu       sync.Mutex
	pending  map[claim.Token]struct{}
	retrying map[taskNoticeWork]bool
	ready    chan struct{}
}

func newTaskwayNotices(registry *taskway.Registry, agents *taskway.Agents, launches taskwayLaunchReader, authority taskwayLaunchAuthority,
	hold func(context.Context, string) (taskWorkHold, error), send func(context.Context, notify.Message) error,
	project string, log *slog.Logger,
) *taskwayNotices {
	return &taskwayNotices{registry: registry, agents: agents, launches: launches, authority: authority, hold: hold, send: send,
		project: project, log: log, refusals: &taskCustodyRefusals{}, ready: make(chan struct{}, 1), retrying: make(map[taskNoticeWork]bool)}
}

func (n *taskwayNotices) run(ctx context.Context) {
	n.pass(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-n.ready:
		}
		n.mu.Lock()
		pending := n.pending
		n.pending = nil
		n.mu.Unlock()
		for token := range pending {
			if run, ok := n.registry.AgentRun(token); ok {
				n.tell(ctx, token, run)
			}
		}
	}
}

func (n *taskwayNotices) wake(token claim.Token) {
	n.mu.Lock()
	if n.pending == nil {
		n.pending = make(map[claim.Token]struct{})
	}
	n.pending[token] = struct{}{}
	n.mu.Unlock()
	wake(n.ready)
}

func (n *taskwayNotices) pass(ctx context.Context) {
	for token, run := range n.registry.Runs() {
		n.tell(ctx, token, run)
	}
}

func (n *taskwayNotices) tell(ctx context.Context, token claim.Token, run taskway.Run) {
	n.attempt(ctx, taskNoticeWork{token: token, run: run}, func(ctx context.Context, _ bool) error {
		rows, err := n.launches.TaskProcessLaunches(ctx, token, run.Generation)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.EndedAt == nil && row.Session != "" && !n.refusals.isOver(row.TaskLaunch) {
				n.tellLaunch(ctx, token, run, row)
			}
		}
		return nil
	})
}

func (n *taskwayNotices) tellLaunch(ctx context.Context, token claim.Token, run taskway.Run, row store.SavedTaskLaunch) {
	key := taskNoticeWork{token: token, run: run, launch: row.TaskLaunch, session: row.Session}
	var message notify.Message
	var again bool
	n.attempt(ctx, key, func(ctx context.Context, retry bool) error {
		if n.refusals.isOver(row.TaskLaunch) {
			return nil
		}
		if retry {
			rows, err := n.launches.TaskProcessLaunches(ctx, token, run.Generation)
			if err != nil || !slices.ContainsFunc(rows, func(active store.SavedTaskLaunch) bool {
				return active.TaskLaunch == row.TaskLaunch && active.Session == row.Session && active.EndedAt == nil
			}) {
				return err
			}
		}
		hold, err := n.hold(ctx, row.Issue)
		if hold != taskWorkFree || err != nil {
			return err
		}
		word, err := n.authority.TaskLaunchText(ctx, row.TaskLaunch, row.Session, row.TaskLaunchProof)
		switch {
		case taskCustodyRefusal(err), dispatchForbidden(err):
			n.refusals.note(n.log, row.TaskLaunch, err)
			return n.refusals.refused(ctx, token, row, err)
		case err != nil:
			return err
		case !word.Eligible || word.TaskText == nil || word.TaskText.BoundAt == nil:
			return nil
		}
		read, wants := word.TaskText.ReadAt != nil, n.agents.WantsTask(token)
		if message.IdempotencyKey == "" {
			again = read
		}
		if (again && !wants) || (!again && read) {
			return nil
		}
		if n.send == nil {
			n.log.Warn("taskway: no session sender for a task notice", "claim", token)
			return nil
		}
		if message.IdempotencyKey == "" {
			message = n.message(row, again)
		}
		return n.send(ctx, message)
	})
}

func (n *taskwayNotices) attempt(ctx context.Context, key taskNoticeWork, apply func(context.Context, bool) error) {
	n.mu.Lock()
	if _, inFlight := n.retrying[key]; inFlight {
		n.retrying[key] = true
		n.mu.Unlock()
		return
	}
	n.retrying[key] = false
	n.mu.Unlock()
	clear := func() {
		n.mu.Lock()
		pending := n.retrying[key]
		delete(n.retrying, key)
		n.mu.Unlock()
		if pending && ctx.Err() == nil {
			n.wake(key.token)
		}
	}
	applyCurrent := func(ctx context.Context, retry bool) error {
		if ctx.Err() != nil {
			return nil
		}
		if run, ok := n.registry.AgentRun(key.token); !ok || run != key.run {
			return nil
		}
		return apply(ctx, retry)
	}
	if err := applyCurrent(ctx, false); err != nil && ctx.Err() == nil {
		n.log.Warn("taskway: could not tell an agent that its task waits; retrying", "claim", key.token, "error", err)
		go func() {
			defer clear()
			writeAgainUntilMade(ctx, time.Second, func(ctx context.Context) error {
				return applyCurrent(ctx, true)
			}, func(err error) {
				n.log.Warn("taskway: could not tell an agent that its task waits; retrying", "claim", key.token, "error", err)
			})
		}()
		return
	}
	clear()
}

func (n *taskwayNotices) message(row store.SavedTaskLaunch, again bool) notify.Message {
	payload, _ := json.Marshal(taskWaitingNotice{Kind: "task-waiting", Issue: row.Issue, Task: row.Task,
		Attempt: row.Attempt, Launch: row.Launch})
	text := fmt.Sprintf("A task of %s waits for you: %s, attempt %s, launch %d.\nRead it with `dispatch start-task`, and take it when you are ready.",
		row.Issue, row.Task, row.Attempt, row.Launch)
	kind := "legion-task-waiting"
	if again {
		kind += "-again"
	}
	return notify.Message{Target: row.Session, SourceSession: dispatch.DaemonSession(n.project),
		Text: text, Payload: string(payload), LiveOnly: true,
		IdempotencyKey: fmt.Sprintf("%s/%s/%s/%d/%s", kind, row.Issue, row.Attempt, row.Launch, row.Session)}
}
