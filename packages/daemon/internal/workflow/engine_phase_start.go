package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) followsSignOff(ctx context.Context, tx pgx.Tx, s TaskScope, to phase.Phase) (record.SignOffTaken, error) {
	if to != phase.Merging {
		return record.SignOffTaken{}, nil
	}
	place, ok := s.walk.PlaceOf(phase.Accepting)
	if !ok {
		return record.SignOffTaken{}, nil
	}
	return e.store.TakeSignOff(ctx, tx, s.taskID, place)
}

const UnprovedStartLine = "workflow: the merger's start has no proved sign-off priority: the records prove neither that an earlier release's sign-off is owed nor that a move into merging used it"

func (e *Engine) logUnprovedStart(ctx context.Context, s TaskScope, reason string) error {
	merger, err := stepClaim(s.issue, s.issue.Key, claim.RoleMerger)
	if err != nil {
		return err
	}
	issue, generation := s.issue.Key, s.issue.Generation
	pg.OnCommit(ctx, func() {
		e.log.Warn(UnprovedStartLine, "issue", issue, "generation", generation, "claim", string(merger), "reason", reason,
			"sinceBoot", e.unprovedStarts.Add(1))
	})
	return nil
}

type moveStart struct {
	into                 phase.Phase
	role                 claim.Role
	start                record.WaitedStart
	notices              []record.Notice
	skipsMergeForward    bool
	pull                 taskPull
	owedEffect           int64
	obligation           *record.ObligationRef
	obligationGeneration uint64
}

func (e *Engine) startMove(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, move moveStart) error {
	issue, w := s.issue, s.walk
	if record.Accepted(issue) {
		if err := e.endPendingOn(ctx, tx, issue.Key, movedAccepted(issue.Key, move.into)); err != nil {
			return err
		}
	}
	if err := e.clearHandoff(ctx, tx, issue, w, move.role); err != nil {
		return err
	}
	taken, err := e.followsSignOff(ctx, tx, s, move.into)
	if err != nil {
		return err
	}
	pull := move.pull
	var linkedMerge *record.PullRequest
	if move.into == phase.Merging {
		wasDecided := pull.decided
		if pull, err = e.startPull(ctx, tx, s, pull); err != nil {
			return err
		}
		pr = pull.row
		if pr == nil {
			ownAbsenceKnown := !wasDecided && pull.decided
			linkedMerge, err = e.linkedMergeOfTask(ctx, tx, s, nil, ownAbsenceKnown)
			if err != nil {
				return err
			}
		}
	}
	merge := pr
	if linkedMerge != nil {
		merge = linkedMerge
	}
	standing := record.MergedInMerging(merge, move.into)
	closes := mergeClosesAtMove(merge, move.into)
	linkHolds := false
	if closes {
		holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
		if err != nil {
			return err
		}
		linkHolds = len(holds) > 0
		if !linkHolds {
			if linkHolds, err = e.awaitsBoot(ctx, tx); err != nil {
				return err
			}
		}
		standing = !linkHolds
	}
	if standing {
		if linkedMerge == nil {
			err = e.startStandingStep(ctx, tx, s, pull)
		} else if step, ok := standingStep(s); ok {
			err = e.startMadeMerge(ctx, tx, s, step, decidedPull(linkedMerge))
		}
		if err != nil {
			return err
		}
	} else if err := e.startWith(ctx, tx, s, move.role, move.start, startMarks{afterSignOff: taken.Owed, owedEffect: move.owedEffect, obligation: move.obligation, obligationGeneration: move.obligationGeneration}, pull); err != nil {
		return err
	} else if taken.Unproved != "" && move.role == claim.RoleMerger {
		if err := e.logUnprovedStart(ctx, s, taken.Unproved); err != nil {
			return err
		}
	}
	if w.RetroBesideMerge && move.into == phase.Merging {
		if err := e.giveRetroBesideMerge(ctx, tx, s, pr, closes && !linkHolds); err != nil {
			return err
		}
	}
	if err := e.queueMovedNews(ctx, tx, issue); err != nil {
		return err
	}
	for _, told := range move.notices {
		if err := e.notice(ctx, tx, issue.Key, told); err != nil {
			return err
		}
	}
	if !move.skipsMergeForward {
		if err := e.mergeForwardOnEntry(ctx, tx, s); err != nil {
			return err
		}
	}
	if !closes {
		return nil
	}
	_, err = e.closeMerged(ctx, tx, s, merge, nil)
	return err
}

func mergeClosesAtMove(pr *record.PullRequest, into phase.Phase) bool {
	return record.MergedInMerging(pr, into) && !pr.MergedIntoIssueBase
}

func (e *Engine) markRunStarted(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	now := e.now()
	mark := func(started record.Issue) error {
		run, err := e.store.RunRetro(ctx, tx, started.Key, started.Generation)
		if err != nil {
			return err
		}
		at := now
		if run == nil {
			if at, err = e.runStart(ctx, tx, started, now); err != nil {
				return err
			}
		}
		return e.store.MarkRunStarted(ctx, tx, started.Key, started.Generation, started.Tree, at, true)
	}
	if err := mark(issue); err != nil || claim.IsTreeRoot(issue.Key, issue.Tree) {
		return err
	}
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, above := range record.Above(issue, members) {
		if err := mark(above); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) markRunStartedAtRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, now time.Time) error {
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil || run != nil {
		return err
	}
	at, err := e.runStart(ctx, tx, issue, now)
	if err != nil {
		return err
	}
	return e.store.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, at, false)
}

func (e *Engine) queueMovedNews(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if afterStarts(ctx, issue.Key, func(ctx context.Context, tx pgx.Tx) error { return e.queueMovedNews(ctx, tx, issue) }) {
		return nil
	}
	facts, err := record.TreeNewsFacts(ctx, e.store, tx, e.cfg.Steps, issue.Tree)
	if err != nil {
		return err
	}
	if _, owes := record.OwedNews(facts).Member(issue.Key); owes {
		return record.QueueDesignNews(ctx, e.store, tx, issue.Tree, e.now())
	}
	return nil
}

func (e *Engine) StartFirstPhase(ctx context.Context, tx pgx.Tx, issue record.Issue, waited []string) error {
	if err := e.gateOpened(ctx, tx, issue); err != nil {
		return err
	}
	first, err := e.phaseNow(ctx, tx, issue)
	if err != nil {
		return err
	}
	if first == phase.Held {
		return nil
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		e.logOnCommit(ctx, "workflow: the root of this tree takes its slot and starts its own first phase", "issue", issue.Key)
		return nil
	}
	if len(waited) == 0 {
		e.logOnCommit(ctx, "workflow: this child names no issue it waits on any longer, so it starts",
			"issue", issue.Key, "tree", issue.Tree)
	} else {
		e.logOnCommit(ctx, "workflow: this child's blocker waits ended, so it starts",
			"issue", issue.Key, "tree", issue.Tree, "blockers", waited)
	}
	return e.notice(ctx, tx, issue.Key, ChildStartedNotice(issue.Key, issue.Tree, first, waited))
}

// gateOpened starts the first steps of an admitted member whose tree's gate is open. It settles
// the plan first (planFirstStep). The issue stands at admitted: the waiting line
// A child's own architect starts before its first worker (StartFirstPhase says why here). Its
// start has no phase, entry or slot mark and names a task only while the next change carries a
// request (requestedTask). The outbox tries an issue's starts one at a time, oldest first,
func (e *Engine) gateOpened(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if err := e.planFirstStep(ctx, tx, issue); err != nil {
		return err
	}
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		start, err := e.childArchitectStart(ctx, tx, issue)
		if err != nil {
			return err
		}
		if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
			return err
		}
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	if stored == nil {
		return e.transition(ctx, tx, noPlanScope(issue), TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{}, nil, "")
	}
	if _, held, err := e.HoldForSinks(ctx, tx, issue); err != nil || held {
		return err
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers || issue.Phase != phase.Admitted {
		return err
	}
	return e.startReady(ctx, tx, issue, stored, TriggerGateOpened, "the design gate opened")
}

func (e *Engine) stopLostRole(ctx context.Context, tx pgx.Tx, s TaskScope, lost record.TaskPlace, end StepEnd) error {
	why, told := lostStop(s, lost, e.cfg.Deployment)
	refusal, err := e.stopTask(ctx, tx, s, why, told.Reason, end, false)
	if err != nil {
		return err
	}
	if refusal != nil {
		return fmt.Errorf("stop task %s of %s at its lost role: %s", s.walk.Task, s.issue.Key, refusal.Message)
	}
	return e.notice(ctx, tx, s.issue.Key, told)
}

func (e *Engine) keepLostStop(ctx context.Context, tx pgx.Tx, s TaskScope, lost record.TaskPlace, fact intake.DispatchIssue) error {
	why, told := lostStop(s, lost, e.cfg.Deployment)
	if err := e.store.StopTask(ctx, tx, s.taskID, why); err != nil {
		return err
	}
	kept := s.issue.Status
	s.walk.State, s.walk.StoppedReason = record.TaskStopped, why
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a todo starts no task whose step no role may start; the task stays stopped",
		"issue", s.issue.Key, "tree", s.issue.Tree, "task", s.walk.Task, "step", lost.Position, "reason", why)
	if err := e.enqueue(ctx, tx, s.issue.Key, record.OrdinaryStatusWrite(kept, fact.Status, told.Reason)); err != nil {
		return err
	}
	return e.notice(ctx, tx, s.issue.Key, told)
}

func lostStop(s TaskScope, lost record.TaskPlace, d plan.Deployment) (string, record.Notice) {
	why, role, _ := s.walk.lostWork(lost, d)
	return why, record.Notice{Kind: "task-stopped", Role: claim.Role(role), Phase: s.standsAt(),
		Reason: fmt.Sprintf("task %s of %s was stopped: %s", s.walk.Task, s.issue.Key, why)}
}

func (e *Engine) stopLostRoles(ctx context.Context, tx pgx.Tx) error {
	issues, err := e.store.Issues(ctx, tx)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		if issue.Project != e.cfg.Project || issue.Phase == phase.Done || record.OutOfWorkflow(issue.Status) {
			continue
		}
		scopes, err := e.scopes(ctx, tx, issue)
		if err != nil {
			return err
		}
		stopped := false
		for _, s := range scopes {
			if stopped {
				if s, err = e.scopeAgain(ctx, tx, s); err != nil {
					return err
				}
			}
			if planHold(s) {
				continue
			}
			lost, ok := s.walk.lostStep(e.cfg.Deployment)
			if !ok {
				continue
			}
			if refusal := stopRefusal(s); refusal != nil {
				e.logOnCommit(ctx, "workflow: a task whose step no role may start under the deployment is not stopped where it stands",
					"issue", issue.Key, "task", s.walk.Task, "step", lost.Position, "reason", refusal.Message)
				continue
			}
			if err := e.stopLostRole(ctx, tx, s, lost, stepStopped); err != nil {
				return err
			}
			stopped = true
		}
	}
	return nil
}
