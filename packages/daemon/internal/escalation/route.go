package escalation

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const escalationSource = "architect-escalation"

// Request separates the issue that needs help from the architect asking for it.
type Request struct {
	Issue     *record.Issue
	By        claim.Token
	To        intake.EscalationTarget
	Reason    string
	RequestID string
	Task      string
	Hold      *record.Hold
	Failure   string
	Parent    intake.EscalationCustody
}

// Route commits the target action under the same receipt as its caller's other writes.
func Route(ctx context.Context, tx pgx.Tx, records record.Store, a Request, now time.Time) (bool, *intake.Refusal, error) {
	if !a.To.Valid() {
		return false, intake.InvalidEscalationTarget(), nil
	}
	var key string
	if a.RequestID != "" {
		// Preserve the receipt for escalations made before they named a target.
		key = string(a.By) + ":" + a.RequestID
		if spent, err := records.Processed(ctx, tx, escalationSource, key); err != nil || spent {
			return false, nil, err
		}
	}
	architectIssue := a.architectIssue()
	if refusal := ParentRefusal(a.To, a.Parent); refusal != nil {
		return false, refusal, nil
	}
	if a.RequestID == "" && a.Hold != nil && a.Hold.Reason == record.HoldEscalated {
		return false, &intake.Refusal{Status: 409, Code: "HOLD_ALREADY_ESCALATED",
			Message: a.Issue.Key + " is already escalated. Nothing new was sent. Use escalate for a separate request."}, nil
	}

	at, text := a.evidence(architectIssue)
	if key != "" {
		if fresh, err := records.MarkProcessed(ctx, tx, escalationSource, key); err != nil || !fresh {
			return false, nil, err
		}
	}
	evidence := record.Notice{Kind: record.ParentEscalationNotice, Role: claim.RoleArchitect, Claim: a.Parent.Claim,
		Phase: at, Summary: a.Task, Reason: text}
	row, err := record.NewOutboxRow(architectIssue, evidence, now)
	if err != nil {
		return false, nil, err
	}
	err = records.Enqueue(ctx, tx, row)
	return err == nil, nil, err
}

func (a Request) architectIssue() string {
	if key, ok := a.By.IssueKey(); ok {
		return key
	}
	return a.Issue.Key
}

func ParentRefusal(to intake.EscalationTarget, p intake.EscalationCustody) *intake.Refusal {
	if !to.Valid() {
		return intake.InvalidEscalationTarget()
	}
	if p.Claim != "" {
		return nil
	}
	if p.Err != nil {
		return &intake.Refusal{Status: http.StatusBadGateway, Code: "DISPATCH_UNAVAILABLE",
			Message: fmt.Sprintf("could not read the parent architect from Dispatch: %v. Retry the escalation.", p.Err)}
	}
	if p.NoParent {
		return &intake.Refusal{Status: http.StatusBadRequest, Code: "NO_PARENT",
			Message: "to cannot be parent: Dispatch records no immediate parent. For a decision only a person can make, open a Dispatch ask."}
	}
	return &intake.Refusal{Status: http.StatusBadRequest, Code: "INVALID_ESCALATION_TARGET",
		Message: "to cannot be parent: Dispatch records no eligible immediate parent. For a decision only a person can make, open a Dispatch ask."}
}

type custodyReader interface {
	CustodyIssue(context.Context, string) (dispatch.Issue, error)
	CustodyHolders(context.Context, string) ([]dispatch.RoleHolder, error)
}

func ResolveParent(ctx context.Context, board dispatch.Client, project, issue string) intake.EscalationCustody {
	custody, ok := board.(custodyReader)
	if !ok {
		return intake.EscalationCustody{Err: fmt.Errorf("no Dispatch custody reader")}
	}
	child, err := custody.CustodyIssue(ctx, issue)
	if err != nil {
		return intake.EscalationCustody{Err: err}
	}
	if child.Project != project {
		return intake.EscalationCustody{}
	}
	if child.Parent == nil {
		return intake.EscalationCustody{NoParent: true}
	}
	if *child.Parent == issue || !claim.IsIssueKey(*child.Parent) || !claim.KeyOfProject(project, *child.Parent) {
		return intake.EscalationCustody{}
	}
	parent, err := custody.CustodyIssue(ctx, *child.Parent)
	if err != nil {
		return intake.EscalationCustody{Err: err}
	}
	if parent.Project != project || record.OutOfWorkflow(parent.Status) {
		return intake.EscalationCustody{}
	}
	holders, err := custody.CustodyHolders(ctx, parent.Key)
	if err != nil {
		return intake.EscalationCustody{Err: err}
	}
	normalized, err := claim.ProjectToken(project)
	if err != nil {
		return intake.EscalationCustody{Err: err}
	}
	owner, err := claim.NewToken(normalized, parent.Key, claim.RoleArchitect)
	if err != nil {
		return intake.EscalationCustody{Err: err}
	}
	for _, holder := range holders {
		if holder.Role == string(claim.RoleArchitect) && holder.Claim == string(owner) && holder.Session != "" {
			return intake.EscalationCustody{Claim: owner, Session: holder.Session}
		}
	}
	return intake.EscalationCustody{Claim: owner}
}

func (a Request) evidence(architectIssue string) (phase.Phase, string) {
	at := a.Issue.Phase
	words := fmt.Sprintf("The architect of %s escalated %s", architectIssue, a.Issue.Key)
	if a.Task != "" {
		words += " (" + a.Task + ")"
	}
	if a.Hold != nil {
		at = record.PlacedAtOf(phase.Held, a.Hold)
		words += " held at " + string(at)
	} else if at != "" {
		words += " at " + string(at)
	}
	if a.RequestID != "" {
		words += " (request " + a.RequestID + ")"
	}
	words += "."
	if a.Hold != nil && a.Hold.Reason != "" {
		words += "\n\nHold reason: " + string(a.Hold.Reason)
	}
	if a.Failure != "" {
		words += "\n\nWorker failure: " + a.Failure
	}
	if a.Reason != "" {
		words += "\n\nArchitect's reason: " + a.Reason
	}
	return at, words
}
