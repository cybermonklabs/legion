package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ownerReportRefusal is the refusal of fact, a report of a step of the owner's (ownerReport), under
// the fact's lock and before the completion writes anything, nil where it is taken: a claim that
// is not the owner's (record.OwnerClaim) is refused NOT_THE_OWNER; a report whose run is not the
// open run of the owner's step the issue's task stands at now (ownersStep, s.run) is refused
// OWNER_STEP_NOT_RUNNING; and so is one whose stored run (record.Store.Run) is not open, not the
// owner's claim as the architect, of another place, or kept for another role than the one the
// report names (Run.Kept). The route complete_step judges the same before it builds the fact; this
// read under the lock holds a report the route took before another fact ended or replaced its run.
func (e *Engine) ownerReportRefusal(ctx context.Context, tx pgx.Tx, s TaskScope, fact intake.HandoffComplete) (*intake.Refusal, error) {
	owner, err := record.OwnerClaim(s.issue)
	if err != nil {
		return nil, err
	}
	if fact.Claim != owner {
		return &intake.Refusal{Status: 403, Code: "NOT_THE_OWNER", Message: record.NotTheOwner(s.issue.Key, owner, fact.Claim)}, nil
	}
	step, own := ownersStep(s)
	if !own || s.run != fact.OwnerRun || fact.OwnerRun.Task() != s.taskID {
		return ownerRunNotRunning(fact), nil
	}
	run, found, err := e.store.Run(ctx, tx, fact.OwnerRun)
	if err != nil {
		return nil, err
	}
	if !found || run.Mark != record.RunOpen || run.Claim != owner || run.Role != claim.RoleArchitect ||
		fact.Role != claim.Role(run.Kept.Role) || run.Ref.Place() != step.place {
		return ownerRunNotRunning(fact), nil
	}
	return nil, nil
}

// ownerRunNotRunning is the refusal OWNER_STEP_NOT_RUNNING of fact, whose run is not the open step
// of the owner's that it names, which records nothing.
func ownerRunNotRunning(fact intake.HandoffComplete) *intake.Refusal {
	return &intake.Refusal{Status: 409, Code: "OWNER_STEP_NOT_RUNNING", Message: fmt.Sprintf(
		"the reported run of task %s of %s is not your open step; nothing was recorded", fact.Task, fact.Issue)}
}

// ownerReport says whether fact is a report of a step of the owner's: one the route complete_step
// built, which names the owner's run (intake.HandoffComplete.OwnerRun). A handoff of a phase's
// worker names none.
func ownerReport(fact intake.HandoffComplete) bool { return fact.OwnerRun.Task().String() != "" }

// ownerOfStep says whether the owner does the place s's task stands at, by the task's plan rows
// (record.OwnerWorksPlace), never by an architect above the issue that the place's phase admits.
func ownerOfStep(s TaskScope) bool {
	place, ok := s.walk.placeIn(s.at())
	return ok && record.OwnerWorksPlace(s.walk.Steps, place)
}
