package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// NeedsTaskRootReopen reports whether the stored verified close requires an authorized Dispatch reopen.
func (e *Engine) NeedsTaskRootReopen(issue record.Issue) bool {
	return taskSynchronize && issue.VerifiedClosedRoot()
}

// TaskRootStatusWaitsForHistory reports whether admission or stop needs its preceding Dispatch events.
func (e *Engine) TaskRootStatusWaitsForHistory(issue record.Issue, fact intake.DispatchIssue) bool {
	if !taskSynchronize {
		return false
	}
	// An actorless listing must leave the person's status event available.
	if fact.Type == "" && fact.Status == "todo" && parkedVerificationRoot(issue) && !personMovesToTodo(issue, fact) {
		return true
	}
	read := fact.TaskRootHistory
	admissionOrStop := fact.Status == "todo" || dispatch.Parked(fact.Status) || fact.Status == "triage" ||
		fact.Status != record.DoneStatus && !fact.HandedOver
	return admissionOrStop && issue.TaskRootNeedsHistory(fact.Seq) &&
		(read == nil || read.After != issue.LastDispatchSeq || read.Through != fact.Seq)
}

// SettleJudgedHistory moves a root's Dispatch cursor over an interval whose every event the issue
// worker has judged and applied at its own sequence, so no later read judges that interval again.
func (e *Engine) SettleJudgedHistory(ctx context.Context, tx pgx.Tx, issue record.Issue, through int64) error {
	issue.LastDispatchSeq = through
	return e.WriteIssue(ctx, tx, issue)
}

type Request struct {
	Requester claim.Role
	Text      string
	Person    string
	Recorded  bool
}

func RequestOf(fact intake.DispatchIssue) Request {
	requester := fact.Requester
	if requester == "" {
		requester = record.RequesterPerson
	}
	by := string(requester)
	switch {
	case fact.PersonActor != "":
		by += " " + fact.PersonActor
	case fact.ActorSession != "":
		by += " through session " + fact.ActorSession
	}
	event := fact.Type
	if event == "" {
		event = "the listing"
	}
	person := ""
	if requester == record.RequesterPerson {
		person = fact.DispatchUser()
	}
	return Request{Requester: requester, Person: person,
		Text: fmt.Sprintf("%s set %s to %s (%s, Dispatch sequence %d)", by, fact.Key, fact.Status, event, fact.Seq)}
}

type ChangePlace struct {
	Tree   string
	Parent *string
	Carry  *VersionCarry
}

func (e *Engine) ChangeCarry(ctx context.Context, tx pgx.Tx, issue record.Issue) (*VersionCarry, error) {
	return e.pendingVersion(ctx, tx, issue)
}

// StartRequestedChange starts the next generation of a root that Dispatch reopened after a verified close.
func (e *Engine) StartRequestedChange(ctx context.Context, tx pgx.Tx, key string, request Request, place ChangePlace) (*record.Issue, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, err
	}
	proof := intake.TaskIndependentRootProofOf(ctx, issue.Key, issue.LastDispatchSeq)
	provenIndependent := proof != nil && proof.Project == issue.Project && proof.Tree == issue.Tree &&
		proof.Generation == issue.Generation && issue.ClosedOnChecksAt != nil && proof.ClosedAt.Equal(*issue.ClosedOnChecksAt)
	if !taskSynchronize || issue.ClosedOnChecksAt == nil || issue.Parent != nil && !provenIndependent || !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil, nil
	}
	if record.OnNextChange(*issue) && issue.Phase != phase.Done {
		return nil, nil
	}
	carry := place.Carry
	if carry == nil {
		if carry, err = e.pendingVersion(ctx, tx, *issue); err != nil {
			return nil, err
		}
	}
	open, err := e.store.OpenDefects(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	now, next := e.now(), issue.Generation+1
	ids := make([]int64, 0, len(open)+1)
	keptRequest := false
	for _, defect := range open {
		switch defect.Kind {
		case record.DefectKindRequest:
			ids = append(ids, defect.ID)
			if (defect.Role == request.Requester && defect.Text == request.Text) || (request.Recorded && defect.CarriedBy == 0) {
				keptRequest = true
			}
		case record.DefectKindDefect:
			ids = append(ids, defect.ID)
		case record.DefectKindCheck:
			if retainedClosedCheck(*issue, defect) {
				ids = append(ids, defect.ID)
			}
		}
	}
	if !keptRequest {
		id, err := e.store.PutDefect(ctx, tx, record.Defect{Issue: key, Generation: issue.Generation, Kind: record.DefectKindRequest,
			Text: request.Text, Role: request.Requester, Person: request.Person, ReportedAt: now})
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := e.store.CarryDefects(ctx, tx, key, next, "", ids); err != nil {
		return nil, err
	}
	checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	if err := e.closeEarlierChecks(ctx, tx, checks, next, ""); err != nil {
		return nil, err
	}
	started := *issue
	started.Generation, started.NextChange = next, next
	started.NextChanges++
	started.NextChangeFollows, started.NextChangeFollowsRepo = issue.Merge.Number, issue.Merge.Repo
	started.NextChangeStart = record.Merge{}
	started.ReadmittedGeneration, started.ReadmittedSeq = next, issue.TodoMoveSeq
	started.SetChildrenWait(nil)
	started.OwnState, started.Awaiting = record.IssueAdmitted, nil
	started.Status = "todo"
	started.CloseWait, started.CloseWaitSince = nil, nil
	started.MergerCompletionOwed, started.StandingToldAt = false, nil
	if place.Tree != "" {
		started.Tree, started.Parent = place.Tree, place.Parent
		if provenIndependent {
			started.Parent = record.ParentOf(proof.Parent)
		}
	}
	started, err = e.writeIssue(ctx, tx, started)
	if err != nil {
		return nil, err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, key, now); err != nil {
		return nil, err
	}
	if err := e.EndOpenRetro(ctx, tx, started, record.RetroEndNextChange); err != nil {
		return nil, err
	}
	if err := e.store.ClearChangeGeneration(ctx, tx, key, issue.Generation); err != nil {
		return nil, err
	}
	if err := e.carryVersion(ctx, tx, key, carry, &started); err != nil {
		return nil, err
	}
	e.logOnCommit(ctx, "workflow: the next change of an issue starts", "issue", key, "tree", started.Tree,
		"generation", next, "changes", started.NextChanges, "reason_count", len(ids))
	return &started, nil
}
