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

// closedTaskWorkers holds, for an issue Dispatch shows done, each own task of the issue whose current attempt's
// launch ran a claim the issue still uses, by task key (closedTaskCheckers).
type closedTaskWorkers struct {
	// checking holds the worker of an open production check (taskgraph.Slot.Checking).
	checking map[string]claim.Token
	// retro holds the agent of an open retro after the close (taskgraph.Slot.RetroWorker).
	retro map[string]claim.Token
}

// closedTaskCheckers answers, for an issue Dispatch shows done, each own task of the issue whose current
// attempt's launch ran the worker of an open production check or the agent of an open retro after the close.
// The done issue's task reconcile keeps each such task, and the process its launch runs, until the check closes
// (taskgraph.Slot.Checking) and the retro ends (taskgraph.Slot.RetroWorker): the checking session stays live and
// reachable between looks after its issue closes ("The production check" in
// docs/site/src/content/docs/legion/concepts.md), and a retro after the close still uses its agent's session, as
// workflow's close spares the agent of each open retro (keptRetroAgents). The claims are those the linger and
// the grant route keep (record.LingerCheckWorkers, record.LingerRetroAgents). Only a launch of the slot's current
// attempt counts: an ended launch of an earlier attempt names no process that a release of the slot would end.
// A stop of the issue keeps none. For a check's worker the grant route keeps none either (api.lingerKeeps). For
// a retro's agent the keep is narrower than workflow's: stopMembers spares that agent and the grant route still
// keeps it under a stop, but a person's stop ends the issue's work, so the reconcile releases the task and ends
// the session that retro uses. Nor does a done root without its legion label keep one: the label's removal is a
// stop (R36) that no stop record carries for a closed issue, so the current label decides, as taskGraphInputs
// stops an open issue Legion no longer manages.
func (w *workflowRuntime) closedTaskCheckers(ctx context.Context, snapshot dispatch.WorkflowSnapshot, team string) (closedTaskWorkers, error) {
	if snapshot.Status != record.DoneStatus || team == "" || !snapshot.Labeled && snapshot.Parent == nil {
		return closedTaskWorkers{}, nil
	}
	type usedClaims struct{ checks, retros []claim.Token }
	records := record.NewStore()
	used, err := store.ReadOnly(ctx, w.pool, "read the claims a done issue's open production checks and retros use",
		func(ctx context.Context, tx pgx.Tx) (usedClaims, error) {
			issue, err := records.Issue(ctx, tx, snapshot.Issue)
			if err != nil || issue == nil || issue.StoppedBy != "" {
				return usedClaims{}, err
			}
			held := false
			if issue.Tree != "" && issue.Tree != issue.Key {
				root, err := records.Issue(ctx, tx, issue.Tree)
				if err != nil {
					return usedClaims{}, err
				}
				held = root != nil && record.LingerHolds(*root)
			}
			checks, err := record.LingerCheckWorkers(ctx, records, tx, *issue, held)
			if err != nil {
				return usedClaims{}, err
			}
			open, err := records.OpenRetrosOfIssue(ctx, tx, issue.Key)
			if err != nil {
				return usedClaims{}, err
			}
			return usedClaims{checks: checks, retros: record.LingerRetroAgents(open)[issue.Key]}, nil
		})
	if err != nil || len(used.checks) == 0 && len(used.retros) == 0 {
		return closedTaskWorkers{}, err
	}
	workers := closedTaskWorkers{checking: make(map[string]claim.Token), retro: make(map[string]claim.Token)}
	for _, slot := range snapshot.Tasks {
		if slot.Key == "" || slot.TeamRun != team || slot.Attempt == "" {
			continue
		}
		launches, err := w.bootStore.TaskGrantLaunches(ctx, snapshot.Issue, slot.Key, team)
		if err != nil {
			return closedTaskWorkers{}, err
		}
		for _, launch := range launches {
			if launch.Attempt != slot.Attempt {
				continue
			}
			if slices.Contains(used.checks, launch.Claim) {
				workers.checking[slot.Key] = launch.Claim
			}
			if slices.Contains(used.retros, launch.Claim) {
				workers.retro[slot.Key] = launch.Claim
			}
		}
	}
	return workers, nil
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
func (r *closedTaskReleases) note(log *slog.Logger, issue string, facts taskgraph.Issue, actions []taskgraph.Action, workers closedTaskWorkers) {
	if log == nil {
		return
	}
	var released, kept []string
	if facts.Closed {
		released, kept = closedTaskDecision(facts, actions, workers)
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
// with why. A stop releases every task; the close releases each task but a retro's, an open production
// check worker's and an open retro after the close's worker's, which a cancel or a release under way still
// releases.
func closedTaskDecision(facts taskgraph.Issue, actions []taskgraph.Action, workers closedTaskWorkers) (released, kept []string) {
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
		exempt := slot.Checking || slot.RetroWorker || slot.Role == string(claim.RoleRetro)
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
			kept = append(kept, fmt.Sprintf("%s (its worker %s works an open production check)", slot.Key, workers.checking[slot.Key]))
		case slot.RetroWorker:
			kept = append(kept, fmt.Sprintf("%s (its worker %s works the retro after the close)", slot.Key, workers.retro[slot.Key]))
		case slot.Role == string(claim.RoleRetro):
			kept = append(kept, fmt.Sprintf("%s (the retro after the close uses it)", slot.Key))
		}
	}
	return released, kept
}
