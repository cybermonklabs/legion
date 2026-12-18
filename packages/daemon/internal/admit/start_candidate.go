package admit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// startNewCandidate is the ordinary queued-root/first-phase execution path.
// Its caller selects a normally eligible candidate and judges capacity. Lifecycle
// authority remains here, shared with Force start. A force permit is granted
// before grantSlot, whose store otherwise supplies an admission permit.
func (a *Admission) startNewCandidate(ctx context.Context, tx pgx.Tx, candidate record.LineEntry, slots []record.Slot, issues []record.Issue, rows map[string]blockers.Row, facts record.LineFacts, permit *record.RunPermit) (*record.Slot, *intake.Refusal, error) {
	issue := candidate.Issue
	if candidate.Kind != record.LineQueuedRoot && candidate.Kind != record.LineFirstPhase {
		return nil, nil, fmt.Errorf("%s is not a new-run candidate", issue.Key)
	}
	if candidate.Kind == record.LineQueuedRoot {
		project, err := claim.ProjectToken(a.project)
		if err != nil {
			return nil, nil, fmt.Errorf("open admission lifecycle of %s: %w", issue.Key, err)
		}
		lifecycle, err := a.store.OpenTreeLifecycle(ctx, tx, project, issue.Tree, treelifecycle.AuthorityWorkflow)
		if err != nil {
			if errors.Is(err, treelifecycle.ErrCleanupReserved) {
				a.log.Info("admission waits for tree cleanup", "issue", issue.Key, "tree", issue.Tree)
				return nil, intake.ForceStartRefusal("FORCE_START_TREE_CLEANUP", "tree cleanup holds this issue"), nil
			}
			if errors.Is(err, treelifecycle.ErrAuthorityHeld) {
				a.log.Warn("admission waits for its tree's other authority", "issue", issue.Key, "tree", issue.Tree, "error", err)
				return nil, intake.ForceStartRefusal("FORCE_START_TREE_CLEANUP", "another lifecycle authority holds this issue"), nil
			}
			return nil, nil, fmt.Errorf("open admission lifecycle of %s: %w", issue.Key, err)
		}
		if lifecycle.Created {
			if err := a.drawExperiments(ctx, tx, issue.Tree, config.ExperimentTree); err != nil {
				return nil, nil, err
			}
		}
	}
	if permit != nil {
		granted, err := a.store.GrantRunPermit(ctx, tx, issue.Key, *permit)
		if err != nil {
			return nil, nil, err
		}
		if !granted {
			return nil, nil, fmt.Errorf("force start of %s did not grant permission to generation %d", issue.Key, issue.Generation)
		}
	}
	now := a.now()
	var slot *record.Slot
	if slotFor(candidate, facts) {
		granted, err := a.grantSlot(ctx, tx, issue, slots, now)
		if err != nil {
			return nil, nil, err
		}
		slot = &granted
	} else if permit == nil && !record.Continues(issue) {
		// A new run can bring its row or stand in a phase that needs none.
		// Promotion still grants permission for its later starts.
		if _, err := a.store.GrantRunPermit(ctx, tx, issue.Key, record.RunPermit{Generation: issue.Generation,
			GrantedAt: now, Source: record.RunPermitAdmission}); err != nil {
			return nil, nil, err
		}
	}
	if candidate.Kind == record.LineFirstPhase {
		return slot, nil, a.engine.StartFirstPhase(ctx, tx, issue, rows[issue.Key].Blockers)
	}
	// A hand-over this release makes raises the root's generation and gives its row back, so no
	// root it hands over holds one here. A hand-over an earlier release made kept the row across the
	// upgrade, and the cutover permitted it (record.Store.CutOverRunPermits): carriedSlot is that
	// root alone, whose member starts carry on the row it holds (returnOwedMembers).
	carriedSlot := candidate.Holds && issue.HandedOverFrom != "" && issue.Phase == phase.Implementing
	issue.Status, issue.Ancestry, issue.HandedOverFrom = "in_progress", nil, ""
	if err := a.engine.WriteIssue(ctx, tx, issue); err != nil {
		return nil, nil, fmt.Errorf("record admitted issue %s: %w", issue.Key, err)
	}
	if err := a.store.MarkIssueMoved(ctx, tx, issue.Key, now); err != nil {
		return nil, nil, err
	}
	if err := a.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite("in_progress", "todo", ""), now); err != nil {
		return nil, nil, err
	}
	// A next change of the root hands nothing out: its architect's run stands, and the start below
	// resumes it.
	if !record.OnNextChange(issue) {
		if err := a.store.StartHandout(ctx, tx, issue.Key); err != nil {
			return nil, nil, fmt.Errorf("record admitted issue %s: %w", issue.Key, err)
		}
	}
	if err := a.enqueue(ctx, tx, issue.Key, record.IssueBranchOf(issue), now); err != nil {
		return nil, nil, err
	}
	if err := a.engine.StartPromotedArchitect(ctx, tx, issue); err != nil {
		return nil, nil, fmt.Errorf("start the architect of %s: %w", issue.Key, err)
	}
	// The first run of a re-admitted tree brings back the members its re-admission left, whether
	// the ceiling promoted the root or a person force-started it.
	if err := a.returnOwedMembers(ctx, tx, issue, issues, facts.OwedRows, carriedSlot, now); err != nil {
		return nil, nil, err
	}
	return slot, nil, nil
}

// promotion is what promoteOne did for one entry of the line.
type promotion struct {
	// slot is the row the promotion granted, if it granted one.
	slot *record.Slot
	// opened says the promotion opened a tree whose design gate already stands open, or resumed
	// an answered root of such a tree, so members standing at admitted may start this pass.
	opened bool
	// resumed says an issue whose wait ended took its row back, so what its record needs next is
	// read again this pass.
	resumed bool
	// passed is why the entry was not promoted after all, and refusal the Force start's word for
	// it; both are empty for a promotion.
	passed  record.SlotPassedReason
	refusal *intake.Refusal
}

// promoteOne promotes one entry of the line, as the pass's own promotion does for each entry the
// ceiling lets through (promoteHolds) and as a person's Force start does for the one entry it
// names. permit is the Force start's grant, nil for the pass's own promotion; it is granted before
// any row, whose store otherwise grants an admission permit with it (record.Store.PutSlot).
//
// An entry carries whether its issue held a row when the line was built (record.LineEntry.Holds),
// and the line holds each issue once, so no grant here changes the answer slotFor gives an entry
// behind it; what the grant does change is the holders the ceiling counts, which the caller grows
// with the slot this answers. A run that continues keeps the permit it holds.
func (a *Admission) promoteOne(ctx context.Context, tx pgx.Tx, candidate record.LineEntry, slots []record.Slot, issues []record.Issue,
	rows map[string]blockers.Row, facts record.LineFacts, permit *record.RunPermit,
) (promotion, error) {
	issue := candidate.Issue
	if candidate.Kind == record.LineQueuedRoot || candidate.Kind == record.LineFirstPhase {
		slot, refusal, err := a.startNewCandidate(ctx, tx, candidate, slots, issues, rows, facts, permit)
		if err != nil {
			return promotion{}, err
		}
		if refusal != nil {
			return promotion{passed: record.PassedTreeCleanup, refusal: refusal}, nil
		}
		return promotion{slot: slot, opened: candidate.Kind == record.LineQueuedRoot && facts.Gates[issue.Tree].Open()}, nil
	}
	if candidate.Kind == record.LineAnswered {
		// The root's tree already runs: only a reason it may not resume in its own session holds
		// it here (its label gone, a foreign Dispatch claim), which releaseUnslotted takes out of
		// the workflow on this same pass. Its links hold nothing here: a root waiting on a person
		// waits on that person alone (blockers.waitsOf).
		reason, err := workflow.Unresumable(ctx, a.store, tx, a.project, issue)
		if err != nil {
			return promotion{}, fmt.Errorf("check whether answered root %s can resume: %w", issue.Key, err)
		}
		if reason != "" {
			a.log.Warn("admission skips an answered root it may not resume", "issue", issue.Key, "reason", reason)
			return promotion{passed: record.PassedNotResumable,
				refusal: intake.ForceStartRefusal("FORCE_START_NOT_RESUMABLE", "the answered root may not resume: "+reason)}, nil
		}
	}
	if permit != nil {
		granted, err := a.store.GrantRunPermit(ctx, tx, issue.Key, *permit)
		if err != nil {
			return promotion{}, err
		}
		if !granted {
			return promotion{}, fmt.Errorf("force start of %s did not grant permission to generation %d", issue.Key, issue.Generation)
		}
	}
	now := a.now()
	var out promotion
	if slotFor(candidate, facts) {
		// finishFencedStarts keeps the line to one entry an issue: every owed start names a
		// worker phase, and it ends each one whose phase is not the issue's own before the line
		// is built, so none is left owed at admitted.
		slot, err := a.grantSlot(ctx, tx, issue, slots, now)
		if err != nil {
			return promotion{}, err
		}
		out.slot = &slot
	} else if permit == nil && !record.Continues(issue) {
		// A new run that takes no row now, one standing where its phase keeps none, begins its run
		// here all the same, so the permit its later starts continue on is granted with this
		// promotion.
		if _, err := a.store.GrantRunPermit(ctx, tx, issue.Key, record.RunPermit{Generation: issue.Generation,
			GrantedAt: now, Source: record.RunPermitAdmission}); err != nil {
			return promotion{}, err
		}
	}
	switch candidate.Kind {
	case record.LineReturning:
		// The transition that sent this issue's work back wrote its worker's task in its own
		// transaction and left it unclaimable until a slot row of this issue existed
		// (record.SuperviseRequest.NeedsSlot). The slot above is the whole promotion: the row is
		// claimable the moment it commits, and the grant wakes the issue's lifecycle lane (the
		// daemon's projectRecords.PutSlot), so the task is delivered in the same second rather
		// than at the next sweep. The grant is that task's start, so it is the issue's movement,
		// as the architect start of a queued root is (record.Store.MarkIssueMoved): a later pass's
		// stall measure reads the issue from here, not from when its work came back.
		if err := a.store.MarkIssueMoved(ctx, tx, issue.Key, now); err != nil {
			return promotion{}, err
		}
		a.logOnCommit(ctx, "admission gives a slot back to an issue whose work came back", "issue", issue.Key, "phase", issue.Phase)
	case record.LineWaitingOnIssue:
		// The wait is over (a candidate still waiting never reaches here), and the row granted
		// above is the whole of this promotion: nothing of the issue's work ever stopped, so there
		// is nothing to start again. What its phase needs next, a first phase at admitted among
		// it, the line offers from the record this grant leaves, the mark cleared.
		a.logOnCommit(ctx, "admission gives a slot back to an issue whose wait ended", "issue", issue.Key, "phase", issue.Phase)
		out.resumed = true
	case record.LineAnswered:
		awaiting := issue.Awaiting
		// An answered root keeps the status it ran with, so its resume writes none, unless a
		// person set it back to todo while it waited: then, like a fresh root, it is written
		// in_progress.
		writeInProgress := issue.Status == "todo"
		issue.OwnState, issue.Awaiting = record.IssueAdmitted, nil
		if writeInProgress {
			issue.Status = "in_progress"
		}
		issue.Ancestry = nil
		if err := a.engine.WriteIssue(ctx, tx, issue); err != nil {
			return promotion{}, fmt.Errorf("record admitted issue %s: %w", issue.Key, err)
		}
		if writeInProgress {
			if err := a.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite("in_progress", "todo", ""), now); err != nil {
				return promotion{}, err
			}
		}
		// ResumeAwaitedRoot is the resume's handout (record.Store.StartHandout), and it is where
		// this promotion's movement is marked: the resume starts the root's architect, and the
		// mark sits at that write so that the other resume carries it too, the root whose person
		// had already acted, which workflow tells where it stands (its tellInPlace).
		if err := a.engine.ResumeAwaitedRoot(ctx, tx, issue, *awaiting); err != nil {
			return promotion{}, fmt.Errorf("resume %s after a person's answer: %w", issue.Key, err)
		}
		out.opened = facts.Gates[issue.Tree].Open()
	}
	return out, nil
}
