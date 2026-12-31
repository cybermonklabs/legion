package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// wakeTaskSlotSoon wakes, off the caller's path, the task reconcile of the claim's issue and of each issue whose
// task the claim's launches hold (wakeTaskClaimSlot), when the claim holds task custody, as the end of a task
// claim's process does (taskClaimObservation). The outbox calls it once an issue close ended the claim. The close
// of a done issue's production check ends its checker so, and nothing else then reads the done issue to release
// the checker's task: the roster reads no done issue, and the close's end of the claim raises no task observation.
func (w *workflowRuntime) wakeTaskSlotSoon(c supervise.Claim) {
	if c.Issue == "" || w.bootStore == nil || w.life == nil || w.taskIssues == nil {
		return
	}
	go func() {
		ctx := pg.Worker(w.life, pg.ClassSupervise)
		exact, err := w.bootStore.HasTaskClaim(ctx, c.Token)
		if err != nil {
			w.log.Warn("read task custody for the claim's issue close", "claim", c.Token, "error", err)
			w.wakeTaskObservation(ctx, c.Issue)
			return
		}
		if exact {
			w.wakeTaskClaimSlot(ctx, c)
		}
	}()
}

// closedTaskCheckers answers, for an issue Dispatch shows done, the worker of an open production check
// that holds an own task of the issue, by task key: the worker ran a launch of the slot's current attempt. The done issue's task reconcile keeps each such task,
// and the process its launch runs, until the check closes (taskgraph.Slot.Checking): the checking session
// stays live and reachable between looks after its issue closes ("The production check" in
// docs/site/src/content/docs/legion/concepts.md). The workers are the claims the linger and the grant route
// keep for an open check (record.LingerCheckWorkers). A stop of the issue keeps none, as the grant route
// keeps none (api.lingerKeeps). Nor does a done root without its legion label: the label's removal is a
// stop (R36) that no stop record carries for a closed issue, so the current label decides, as
// taskGraphInputs stops an open issue Legion no longer manages.
func (w *workflowRuntime) closedTaskCheckers(ctx context.Context, snapshot dispatch.WorkflowSnapshot, team string) (map[string]claim.Token, error) {
	if snapshot.Status != record.DoneStatus || team == "" || !snapshot.Labeled && snapshot.Parent == nil {
		return nil, nil
	}
	records := record.NewStore()
	workers, err := store.ReadOnly(ctx, w.pool, "read the workers of a done issue's open production checks",
		func(ctx context.Context, tx pgx.Tx) ([]claim.Token, error) {
			issue, err := records.Issue(ctx, tx, snapshot.Issue)
			if err != nil || issue == nil || issue.StoppedBy != "" {
				return nil, err
			}
			held := false
			if issue.Tree != "" && issue.Tree != issue.Key {
				root, err := records.Issue(ctx, tx, issue.Tree)
				if err != nil {
					return nil, err
				}
				held = root != nil && record.LingerHolds(*root)
			}
			return record.LingerCheckWorkers(ctx, records, tx, *issue, held)
		})
	if err != nil || len(workers) == 0 {
		return nil, err
	}
	checking := make(map[string]claim.Token)
	for _, slot := range snapshot.Tasks {
		if slot.Key == "" || slot.TeamRun != team || slot.Attempt == "" {
			continue
		}
		launches, err := w.bootStore.TaskGrantLaunches(ctx, snapshot.Issue, slot.Key, team)
		if err != nil {
			return nil, err
		}
		for _, launch := range launches {
			if launch.Attempt == slot.Attempt && slices.Contains(workers, launch.Claim) {
				checking[slot.Key] = launch.Claim
				break
			}
		}
	}
	return checking, nil
}

// closedTaskReleases logs, at info level, the release decision of each done issue: the own tasks the
// reconcile releases and the own tasks it keeps, each with why. A release whose close Dispatch refuses is
// still in the decision; the reconcile returns that error. It remembers the decision it last logged for
// each issue, so a reconcile that decides the same again logs nothing. Its zero value remembers none.
type closedTaskReleases struct {
	mu   sync.Mutex
	last map[string]string
}

const closedTaskReleaseLine = "task release: the reconcile of a done issue releases its tasks, except those an open production check or a retro after the close still uses"

// note logs the decision of a closed issue's reconcile unless it logged the same last time. A reconcile
// of an issue that is not closed, or that keeps and releases no own task, forgets the issue.
func (r *closedTaskReleases) note(log *slog.Logger, issue string, facts taskgraph.Issue, actions []taskgraph.Action, checking map[string]claim.Token) {
	if log == nil {
		return
	}
	var released, kept []string
	if facts.Closed {
		released, kept = closedTaskDecision(facts, actions, checking)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(released) == 0 && len(kept) == 0 {
		delete(r.last, issue)
		return
	}
	decision := strings.Join(released, "\n") + "\n\n" + strings.Join(kept, "\n")
	if r.last[issue] == decision {
		return
	}
	if r.last == nil {
		r.last = make(map[string]string)
	}
	r.last[issue] = decision
	log.Info(closedTaskReleaseLine, "issue", issue, "released", released, "kept", kept)
}

// closedTaskDecision names each own task of a closed issue that the decision releases, and each it keeps,
// with why. A stop releases every task; the close releases each task but a retro's and an open production
// check worker's, which a cancel or a release under way still releases.
func closedTaskDecision(facts taskgraph.Issue, actions []taskgraph.Action, checking map[string]claim.Token) (released, kept []string) {
	releases := make(map[string]bool)
	for _, action := range actions {
		if action.Kind == taskgraph.Release {
			releases[action.Task] = true
		}
	}
	released, kept = []string{}, []string{}
	for _, slot := range facts.Slots {
		if slot.Key == "" || slot.TeamRun == "" || slot.TeamRun != facts.TeamRun {
			continue
		}
		exempt := slot.Checking || slot.Role == string(claim.RoleRetro)
		switch {
		case releases[slot.Key]:
			why := "the issue is done"
			switch {
			case facts.Stopped:
				why = "the issue is stopped"
			case exempt && slot.Cancelled:
				why = "Dispatch cancelled the task"
			case exempt:
				why = "its release is under way"
			}
			released = append(released, fmt.Sprintf("%s (%s)", slot.Key, why))
		case slot.Checking:
			kept = append(kept, fmt.Sprintf("%s (its worker %s works an open production check)", slot.Key, checking[slot.Key]))
		case slot.Role == string(claim.RoleRetro):
			kept = append(kept, fmt.Sprintf("%s (the retro after the close uses it)", slot.Key))
		}
	}
	return released, kept
}
