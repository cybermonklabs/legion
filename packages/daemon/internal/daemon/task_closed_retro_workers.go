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
// claim's process does (taskClaimCustody). The outbox calls it once an issue close ended the claim. The end of
// the last open retro after the close of a done issue ends the retro's agent so (workflow's stopIssueAfterRetro
// queues that issue_close), and the close's end of the claim raises no task observation, so without this wake the
// task the agent holds waits for the roster's next pass to be released: the roster reads each issue with a task
// launch on record (HeldTaskIssues), a done one too, and the next controller tick asks for that pass at the latest.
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

// closedTaskRetroWorkers answers, for an issue Dispatch shows done, each own task of the issue whose current
// attempt's launch ran the agent of an open retro after the close, with that agent's claim, by task key. The done
// issue's task reconcile keeps each such task, and the process its launch runs, until the retro ends
// (taskgraph.Slot.RetroWorker): a retro after the close still uses its agent's session, as workflow's close spares
// the agent of each open retro (keptRetroAgents). The claims are those the linger and the grant route keep
// (record.LingerRetroAgents). Only a launch of the slot's current attempt counts: an ended launch of an earlier
// attempt names no process that a release of the slot would end. Nor does the claim of a launch that failed or
// ran out of tries (supervise.IsGone), or one that is over: queued on the done issue while its role holds no open
// production check of the issue, as a stop of the agent, its own exit, the death of its process or the daemon's end
// of its session leaves it. Such a claim runs no process for the retro to use. A failed claim's failure reaches the
// workflow only to end the retro it works, as a ClaimFailed marked RetroOnly (claimDurableState, failsAnOpenRetro),
// and the keep does not wait for that end, which comes when the workflow applies the fact. The keep reads the over
// rule from the issue's open checks, not from the claim's stored over mark (supervise.ClaimOver): the store moves the
// mark only with a write of the claim or a move of its issue's status, so the mark stays unset after the last open
// check of the claim's role closes. A failure reports the claim's durable state, and so does each of those ends where
// it leaves the claim over (supervise's endReportsOver, and the task process's end); the claim's task observation of
// that state wakes this reconcile, which then releases the task. A check's close reports no state of the claim and
// wakes no reconcile, so the task stays held until the issue's next reconcile; only a check that an earlier release
// opened can keep a claim so, since the daemon opens no production check now and each boot closes the open ones. The
// keep's reads (the open retros and checks, then each claim) are not one snapshot: a check that closes between them
// keeps the task until that next reconcile. A stop of the issue keeps none. The keep is
// narrower than workflow's: stopMembers spares the retro's agent and the grant route still keeps it under a stop,
// but a person's stop ends the issue's work, so the reconcile releases the task and ends the session that retro
// uses. Nor does a done root without its legion label keep one: the label's removal is a stop (R36) that no stop
// record carries for a closed issue, so the current label decides, as taskGraphInputs stops an open issue Legion
// no longer manages.
func (w *workflowRuntime) closedTaskRetroWorkers(ctx context.Context, snapshot dispatch.WorkflowSnapshot, team string) (map[string]claim.Token, error) {
	if snapshot.Status != record.DoneStatus || team == "" || !snapshot.Labeled && snapshot.Parent == nil {
		return nil, nil
	}
	records := record.NewStore()
	// open is what the keep reads of the done issue: the agents of its open retros, and the roles that hold an open
	// production check of it.
	type open struct {
		agents   []claim.Token
		checking map[claim.Role]bool
	}
	read, err := store.ReadOnly(ctx, w.pool, "read the agents of a done issue's open retros and its open production checks",
		func(ctx context.Context, tx pgx.Tx) (open, error) {
			issue, err := records.Issue(ctx, tx, snapshot.Issue)
			if err != nil || issue == nil || issue.StoppedBy != "" {
				return open{}, err
			}
			retros, err := records.OpenRetrosOfIssue(ctx, tx, issue.Key)
			if err != nil {
				return open{}, err
			}
			agents := record.LingerRetroAgents(retros)[issue.Key]
			if len(agents) == 0 {
				return open{}, nil
			}
			checks, err := records.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
			if err != nil {
				return open{}, err
			}
			checking := make(map[claim.Role]bool, len(checks))
			for _, check := range checks {
				checking[check.Role] = true
			}
			return open{agents: agents, checking: checking}, nil
		})
	if err != nil || len(read.agents) == 0 {
		return nil, err
	}
	workers := make(map[string]claim.Token)
	for _, slot := range snapshot.Tasks {
		if slot.Key == "" || slot.TeamRun != team || slot.Attempt == "" {
			continue
		}
		launches, err := w.bootStore.TaskGrantLaunches(ctx, snapshot.Issue, slot.Key, team)
		if err != nil {
			return nil, err
		}
		for _, launch := range launches {
			if launch.Attempt != slot.Attempt || !slices.Contains(read.agents, launch.Claim) {
				continue
			}
			held, found, err := w.bootStore.ReadClaim(ctx, launch.Claim)
			if err != nil {
				return nil, fmt.Errorf("read the worker of %s task %s: %w", snapshot.Issue, slot.Key, err)
			}
			// Over: queued while the claim's role holds no open production check of the issue (the store's rule).
			over := held.State == supervise.StateQueued && !read.checking[held.Role]
			if found && !supervise.IsGone(held.State) && !over {
				workers[slot.Key] = launch.Claim
			}
		}
	}
	return workers, nil
}

// closedTaskReleases logs, at info level, the release decision of each done issue: the own tasks the
// reconcile releases and the own tasks it keeps, each with why. A release whose close Dispatch refuses is
// still in the decision; the reconcile returns that error. It remembers the decision it last logged for
// each issue while it keeps a task, so a reconcile that decides the same again logs nothing. It forgets an issue
// once its decision keeps nothing, so it holds no entry for the done issues whose tasks are all released. Its zero
// value remembers none.
type closedTaskReleases struct {
	mu   sync.Mutex
	last map[string]string
}

const closedTaskReleaseLine = "task release: the reconcile of a done issue releases its tasks, except those a retro after the close still uses and each production check that continues after the close"

// note logs the decision of a closed issue's reconcile unless it logged the same last time while it kept a
// task. A reconcile of an issue that is not closed, or that keeps no own task, forgets the issue, so a later
// reconcile of a done issue whose tasks are all released logs the same release again.
func (r *closedTaskReleases) note(log *slog.Logger, issue string, facts taskgraph.Issue, actions []taskgraph.Action, workers map[string]claim.Token) {
	if log == nil {
		return
	}
	var released, kept []string
	if facts.Closed {
		released, kept = closedTaskDecision(facts, actions, workers)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	decision := strings.Join(released, "\n") + "\n\n" + strings.Join(kept, "\n")
	logged := r.last[issue] == decision
	if len(kept) == 0 {
		delete(r.last, issue)
	} else {
		if r.last == nil {
			r.last = make(map[string]string)
		}
		r.last[issue] = decision
	}
	if logged || len(released) == 0 && len(kept) == 0 {
		return
	}
	log.Info(closedTaskReleaseLine, "issue", issue, "released", released, "kept", kept)
}

// closedTaskDecision names each own task of a closed issue that the decision releases, and each it keeps,
// with why. A stop releases every task; the close releases each task but a retro's, an open retro after
// the close's worker's and a production check's that continues after the close, which a cancel or a release
// under way still releases. A cancelled task is released because Dispatch cancelled it, also where the close
// releases it in any case, as the task of a retro worker whose claim is over.
func closedTaskDecision(facts taskgraph.Issue, actions []taskgraph.Action, workers map[string]claim.Token) (released, kept []string) {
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
		exempt := slot.RetroWorker || slot.Role == string(claim.RoleRetro) || slot.ContinueAfterClose
		switch {
		case releases[slot.Key]:
			why := "the issue is done"
			switch {
			case facts.Stopped:
				why = "the issue is stopped"
			case slot.Cancelled:
				why = "Dispatch cancelled the task"
			case exempt:
				why = "its release is under way"
			}
			released = append(released, fmt.Sprintf("%s (%s)", slot.Key, why))
		case slot.RetroWorker:
			why := fmt.Sprintf("its worker %s works the retro after the close", workers[slot.Key])
			if slot.ContinueAfterClose {
				why += ", and its production check continues after the close"
			}
			kept = append(kept, fmt.Sprintf("%s (%s)", slot.Key, why))
		case slot.Role == string(claim.RoleRetro):
			kept = append(kept, fmt.Sprintf("%s (the retro after the close uses it)", slot.Key))
		case slot.ContinueAfterClose:
			kept = append(kept, fmt.Sprintf("%s (its production check continues after the close)", slot.Key))
		}
	}
	return released, kept
}
