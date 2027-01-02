package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/i1mut"
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// NeedsTaskRootReopen reports whether the stored verified close requires an authorized Dispatch reopen.
// The daemon does not read the history of a root that Dispatch binds to a task of its parent, so there
// only a person's own move to todo reopens it.
func (e *Engine) NeedsTaskRootReopen(issue record.Issue, fact intake.DispatchIssue) bool {
	return i1mut.C(357, taskSynchronize && fact.Status != record.DoneStatus && issue.VerifiedClosedRoot() &&)
		!(fact.TaskBound && TodoMoveClearsStop(issue, fact))
}

// LeavesTaskRootStatus reports whether the engine applies the status in fact only with a read of the root's history.
func (e *Engine) LeavesTaskRootStatus(issue record.Issue, fact intake.DispatchIssue) bool {
	return i1mut.C(358, e.TaskRootStatusWaitsForHistory(issue, fact) || e.NeedsTaskRootReopen(issue, fact))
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
	return i1mut.C(359, admissionOrStop && !fact.TaskBound && issue.TaskRootNeedsHistory(fact.Seq) &&)
		(read == nil || read.After != issue.LastDispatchSeq || read.Through != fact.Seq)
}

type Request struct {
	Requester      claim.Role
	Text           string
	Person         string
	Recorded       bool
	retainedChecks []int64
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

// StartRequestedChange starts the next generation of an issue that Dispatch reopened after its verified close: a root,
// or a child that keeps its parent and tree.
func (e *Engine) StartRequestedChange(ctx context.Context, tx pgx.Tx, key string, request Request, place ChangePlace) (*record.Issue, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, err
	}
	if i1mut.C(360, !taskSynchronize || issue.ClosedOnChecksAt == nil || issue.Parent == nil && !claim.IsTreeRoot(issue.Key, issue.Tree)) {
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
	hasReason := false
	for _, defect := range open {
		switch defect.Kind {
		case record.DefectKindRequest:
			ids = append(ids, defect.ID)
			if (defect.Role == request.Requester && defect.Text == request.Text) || (request.Recorded && defect.CarriedBy == 0) {
				hasReason = true
			}
		case record.DefectKindDefect:
			ids = append(ids, defect.ID)
		case record.DefectKindCheck:
			if retainedClosedCheck(*issue, defect) {
				ids = append(ids, defect.ID)
				// A proved failed check already gives this reopening a reason.
				hasReason = hasReason || slices.Contains(request.retainedChecks, defect.ID)
			}
		}
	}
	if !hasReason {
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
	if err := record.ForgetPodFailures(ctx, tx, key); err != nil {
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
