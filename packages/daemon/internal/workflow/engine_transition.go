package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) phaseNow(ctx context.Context, tx pgx.Tx, issue record.Issue) (phase.Phase, error) {
	moved, err := e.store.Issue(ctx, tx, issue.Key)
	if err != nil || moved == nil {
		return issue.Phase, err
	}
	return moved.Phase, nil
}

func (e *Engine) oweSlot(ctx context.Context, tx pgx.Tx, issue *record.Issue, binding record.SlotBinding) error {
	binding.Owed = true
	if err := e.store.BindSlot(ctx, tx, issue.Key, binding); err != nil {
		return err
	}
	issue.SlotBinding = &binding
	noteSlotOwed(ctx)
	return nil
}

func transitionSnapshot(at phase.Phase, pr *record.PullRequest) Snapshot {
	return Snapshot{Phase: at, HasOpenOrMergedPR: record.LetsImplementationMove(pr)}
}

func (e *Engine) transition(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, target record.TaskPlace, handoff record.PhaseRow, pr *record.PullRequest, reason string) error {
	return e.transitionReporting(ctx, tx, s, trigger, target, handoff, pr, reason, nil)
}

func (e *Engine) transitionReporting(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, target record.TaskPlace, handoff record.PhaseRow,
	pr *record.PullRequest, reason string, reports []record.PhaseRow) error {
	issue, w, at := s.issue, s.walk, s.at()
	pull := startPullFrom(s, pr)
	ended := w.endingRole(at)
	snapshot := transitionSnapshot(at, pr)
	row, ok := w.row(at, trigger, target, snapshot)
	if !ok && !w.returnsUnnamed(at, trigger, target) {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	attesting := len(s.plan.AttestedInputs(w.Task, w.Place.Position)) > 0
	if handoff.StepTask == w.Task && handoff.StepPlace > 0 {
		attesting = attesting || len(s.plan.AttestedInputs(w.Task, handoff.StepPlace)) > 0
	}
	for _, report := range reports {
		if report.StepTask == w.Task && report.StepPlace > 0 && len(s.plan.AttestedInputs(w.Task, report.StepPlace)) > 0 {
			attesting = true
		}
	}
	if w.TaskAttestations && returnsWork(trigger) && !s.plan.Implements(w.Task) && attesting {
		return e.returnAttested(ctx, tx, s, trigger, handoff, reports)
	}
	row, stops, err := w.returnOf(issue.Key, at, trigger, target, row, snapshot)
	if err != nil {
		return err
	}
	if stops {
		return e.stopUnreturned(ctx, tx, s, endOfTransition(w, trigger, s.placedAt(), stepSite{}, handoff))
	}
	movedBack := w.MovesBack(row)
	if at == phase.Merging && movedBack {
		if err := e.endRetroBesideMerge(ctx, tx, issue, record.RetroEndReturn); err != nil {
			return err
		}
	}
	if lost, ok := w.lostAt(row.ToPlace, e.cfg.Deployment); ok && row.To != phase.Done {
		return e.stopLostRole(ctx, tx, s, lost, endOfTransition(w, trigger, s.placedAt(), stepSite{}, handoff))
	}
	if w.TaskAttestations && w.Place.Kind == record.PlaceStep && w.Wait != record.StepWaitAttestation && !returnsWork(trigger) && trigger != TriggerBackward {
		last, implements := record.StepOfPlace(w.Steps, record.TaskPlace{Kind: record.PlaceRetro})
		implemented := implements && last.Position == w.Place.Position
		lastPassed := row.To == phase.Done || w.Merges && row.To == w.afterSteps()
		if implemented || lastPassed {
			task, _ := s.plan.TaskOf(w.Task)
			implementsNothing := !s.plan.Implements(w.Task)
			head := handoff.HandoffCommit
			if handoff.Decision != nil && (trigger == TriggerReviewApproved ||
				trigger == TriggerSignOff && lastPassed && handoff.Role == claim.RoleReviewer && handoff.Decision.State == "approved") {
				head = handoff.Decision.Head
			}
			if head == "" && pr != nil {
				head = pr.HeadSHA
			}
			if head == "" && trigger == TriggerSignOff && implementsNothing {
				head = task.JoinedHead
			}
			if implemented || implementsNothing {
				if err := e.store.SetPassedHead(ctx, tx, issue.Key, issue.Generation, w.Task, head); err != nil {
					return err
				}
			}
			if err := e.store.SetJoinedHeads(ctx, tx, issue.Key, issue.Generation, w.Task, head, task.JoinedInputs); err != nil {
				return err
			}
			if s.plan, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
				return err
			}
		}
	}
	if w.TaskAttestations && w.Merges && row.To == w.afterSteps() && !movedBack {
		ready, err := e.mergeAttested(ctx, tx, &s)
		if err != nil {
			return err
		}
		if !ready {
			return e.waitAttestation(ctx, tx, s, trigger, handoff)
		}
	}
	if trigger == TriggerReviewApproved && pr != nil && handoff.Decision != nil && e.cfg.SlotRule.OrMain().BindsPastReview {
		reviewed, err := e.entryRunOn(ctx, tx, issue, w, claim.RoleReviewer)
		if err != nil {
			return err
		}
		binding := record.SlotBinding{Tree: issue.Tree, Generation: issue.Generation, Task: w.Task,
			PullRequest: pr.Number, ReviewEntry: reviewed.Entry.Entry, Head: handoff.Decision.Head, ApprovedAt: e.now()}
		if err := e.oweSlot(ctx, tx, &s.issue, binding); err != nil {
			return err
		}
		issue = s.issue
	}
	open, err := e.childrenHolding(ctx, tx, issue, s.plan, at, row.To, pr)
	if err != nil {
		return err
	}
	var carried []record.Defect
	if movedBack {
		sender := handoff.Role
		if sender == "" {
			sender = ended
		}
		if err := record.RememberSendBack(ctx, tx, issue, s.pullRequestTask(), sender, at, row.To, string(trigger)); err != nil {
			return err
		}
		if err := e.recordPass(ctx, tx, s, at, row.To, pr, len(open) > 0); err != nil {
			return err
		}
		if record.AcceptedPhase(s.standsAt()) {
			if carried, err = e.carryReturn(ctx, tx, issue, w.Task); err != nil {
				return err
			}
		}
	}
	changing, err := e.carriedByChange(ctx, tx, trigger, issue)
	if err != nil {
		return err
	}
	if len(open) > 0 {
		return e.holdForChildren(ctx, tx, s, trigger, row.To, row.ToPlace, handoff, pr, reason, open, ended, reports,
			withChangeReasons(withCarried("", carried), changing))
	}
	held, err := e.retroHeld(ctx, tx, issue, w, row.To)
	if err != nil {
		return err
	}
	if held.code != "" {
		return e.holdBeforeRetro(ctx, tx, s, trigger, row.To, row.ToPlace, handoff, pr, reason, held, ended, reports)
	}
	if row.To == phase.Verifying {
		return e.enterVerifying(ctx, tx, s, trigger, row.ToPlace, handoff, pr)
	}
	from, written, err := e.arrive(ctx, tx, &s, trigger, row.To, row.ToPlace, nil, handoff, pr, reason)
	if err != nil {
		return err
	}
	issue, w = s.issue, s.walk
	if trigger == TriggerGateOpened {
		if err := e.writePlanOnWalks(ctx, tx, issue, []Walk{w}, s.plan); err != nil {
			return err
		}
	}
	starting := w.endingRole(row.To)
	notice := noticeFor(trigger, issue, from, row.To, handoff, reason, ended)
	if row.To == phase.Accepting && notice.Kind != "" {
		pulls, err := e.acceptancePart(ctx, tx, issue, pr)
		if err != nil {
			return err
		}
		if notice.Reason != "" && pulls != "" {
			notice.Reason = strings.TrimSuffix(notice.Reason, ".") + "."
		}
		notice.Reason = strings.TrimSpace(notice.Reason + pulls)
	}
	if err := e.startMove(ctx, tx, s, pr, moveStart{into: row.To, role: starting, pull: pull,
		start: record.WaitedStart{StartReport: moveReport(issue, handoff, reports, priorReportsOf(w)),
			StartReason: withChangeReasons(withCarried(reason, carried), changing), StepWaitFrom: from, StartMovedBack: movedBack},
		notices: endNotices(notice, w, from, reports)}); err != nil {
		return err
	}
	if written.Phase == phase.Done {
		return e.leave(ctx, tx, written, "done", "Legion (its tasks finished)")
	}
	if w.State.StepsPassed() {
		return e.startReady(ctx, tx, written, s.plan, trigger, fmt.Sprintf("task %s passed its last step", w.Task))
	}
	return nil
}

func (e *Engine) arrive(ctx context.Context, tx pgx.Tx, s *TaskScope, trigger TriggerKind, to phase.Phase, place record.TaskPlace,
	hold *record.Hold, handoff record.PhaseRow, pr *record.PullRequest, reason string) (phase.Phase, record.Issue, error) {
	issue, w := &s.issue, &s.walk
	state := record.TaskRunning
	if to == phase.Done || to == phase.Verifying {
		state = record.TaskDone
	}
	if w.TaskAttestations && !w.Merges && to == phase.Done {
		state = record.TaskPassed
	}
	from := s.at()
	said := moveReason(trigger, from, to, w.endingRole(from), reason)
	if err := e.nameMoveEnd(ctx, *s, trigger, placeNamed(place, to), handoff); err != nil {
		return "", record.Issue{}, err
	}
	passedBefore := w.State.StepsPassed()
	if err := e.moveTask(ctx, tx, s, to, place, state); err != nil {
		return "", record.Issue{}, err
	}
	taskFinished := !passedBefore && w.State.StepsPassed()
	if hold != nil {
		if err := e.holdTask(ctx, tx, s, hold.Reason); err != nil {
			return "", record.Issue{}, err
		}
		if err := e.readRunning(ctx, tx, s); err != nil {
			return "", record.Issue{}, err
		}
	}
	carries := carriesRun(s.at())
	if carries {
		issue.TakenBack = true
	}
	at, held, stored, err := e.tasksStanding(ctx, tx, *s)
	if err != nil {
		return "", record.Issue{}, err
	}
	var left phase.Phase
	if at == phase.Held {
		stood, err := e.store.Issue(ctx, tx, issue.Key)
		if err != nil {
			return "", record.Issue{}, err
		}
		if stood == nil {
			return "", record.Issue{}, fmt.Errorf("move task %s of %s: the record holds no such issue", w.Task, issue.Key)
		}
		left = stood.Phase
	}
	written, err := e.putScopeAt(ctx, tx, s, at, held, stored, &said, taskFinished, trigger == TriggerChecksPassed)
	if err != nil {
		return "", record.Issue{}, err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return "", record.Issue{}, err
	}
	if heldAsWritten(written) {
		if err := e.holdBegan(ctx, tx, issue.Key, left); err != nil {
			return "", record.Issue{}, err
		}
	}
	if from == phase.Admitted && carries {
		if err := e.markRunStarted(ctx, tx, *issue); err != nil {
			return "", record.Issue{}, err
		}
		if w.Stored {
			run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return "", record.Issue{}, err
			}
			if run != nil && run.RetroBesideMerge != w.RetroBesideMerge {
				w.walkLine(run.RetroBesideMerge)
				s.plan.RetroBesideMerge = run.RetroBesideMerge
			}
			if run != nil {
				w.TaskAttestations = run.TaskAttestations
				s.plan.TaskAttestations = run.TaskAttestations
			}
		}
	}
	if !w.Stored {
		e.logOnCommit(ctx, "workflow: phase changed", "issue", issue.Key, "tree", issue.Tree, "from", from, "to", to, "trigger", trigger, "status", written.Status)
	} else {
		e.logOnCommit(ctx, "workflow: phase changed", "issue", issue.Key, "tree", issue.Tree, "task", w.Task, "from", from, "to", to, "trigger", trigger,
			"status", written.Status, "issuePhase", written.Phase)
	}
	return from, written, nil
}

func noticeFor(trigger TriggerKind, issue record.Issue, from, to phase.Phase, handoff record.PhaseRow, reason string, ended claim.Role) record.Notice {
	switch trigger {
	case TriggerGateOpened:
		if !claim.IsTreeRoot(issue.Key, issue.Tree) {
			return record.Notice{}
		}
		return record.Notice{Kind: "phase-finished", Phase: from, Summary: handoff.Summary, Verdict: handoff.Verdict}
	case TriggerBackward:
		return record.Notice{Kind: "phase-finished", Role: ended, Phase: from,
			Reason: fmt.Sprintf("moved back to %s by the %s: %s", to, ended, reason)}
	case TriggerSignOff, TriggerPullRequestMerged:
		return record.Notice{}
	}
	return record.Notice{Kind: "phase-finished", Role: ended, Phase: from, Summary: handoff.Summary, Verdict: handoff.Verdict}
}
