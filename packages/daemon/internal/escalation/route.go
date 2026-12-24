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

type Request struct {
	Issue     *record.Issue
	By        claim.Token
	Reason    string
	RequestID string
	Hold      *record.Hold
	Parent    intake.EscalationCustody
}

func Route(ctx context.Context, tx pgx.Tx, records record.Store, a Request, now time.Time) (*intake.Refusal, error) {
	architectIssue := a.architectIssue()
	key := requestKey(architectIssue, a.By, a.RequestID)
	if spent, err := records.Processed(ctx, tx, escalationSource, key); err != nil || spent {
		return nil, err
	}
	if refusal := parentRefusal(a.Parent); refusal != nil {
		return refusal, nil
	}
	if fresh, err := records.MarkProcessed(ctx, tx, escalationSource, key); err != nil || !fresh {
		return nil, err
	}
	at, text := a.evidence(architectIssue)
	evidence := record.Notice{Kind: record.ParentEscalationNotice, Role: claim.RoleArchitect, Claim: a.Parent.Claim,
		Phase: at, Reason: text}
	row, err := record.NewOutboxRow(architectIssue, evidence, now)
	if err != nil {
		return nil, err
	}
	return nil, records.Enqueue(ctx, tx, row)
}

func requestKey(issue string, by claim.Token, id string) string {
	return issue + ":" + string(by) + ":" + id
}

func (a Request) architectIssue() string {
	if key, ok := a.By.IssueKey(); ok {
		return key
	}
	return a.Issue.Key
}

func parentRefusal(p intake.EscalationCustody) *intake.Refusal {
	switch {
	case p.Claim != "":
		return nil
	case p.Err != nil:
		return &intake.Refusal{Status: http.StatusBadGateway, Code: "DISPATCH_UNAVAILABLE",
			Message: fmt.Sprintf("could not read the parent architect from Dispatch: %v. Retry the escalation.", p.Err)}
	case p.NoParent:
		return &intake.Refusal{Status: http.StatusBadRequest, Code: "NO_PARENT",
			Message: "Dispatch records no immediate parent for this issue. For a decision only a person can make, open a Dispatch ask."}
	}
	return &intake.Refusal{Status: http.StatusBadRequest, Code: "PARENT_IN_ANOTHER_PROJECT",
		Message: "Dispatch records this issue or its immediate parent in another project, whose architect this daemon cannot address. For a decision only a person can make, open a Dispatch ask."}
}

type custodyReader interface {
	CustodyIssue(context.Context, string) (dispatch.Issue, error)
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
	if !claim.KeyOfProject(project, *child.Parent) {
		return intake.EscalationCustody{}
	}
	normalized, err := claim.ProjectToken(project)
	if err != nil {
		return intake.EscalationCustody{Err: err}
	}
	owner, err := claim.NewToken(normalized, *child.Parent, claim.RoleArchitect)
	if err != nil {
		return intake.EscalationCustody{Err: err}
	}
	return intake.EscalationCustody{Claim: owner}
}

func (a Request) evidence(architectIssue string) (phase.Phase, string) {
	at := a.Issue.Phase
	words := fmt.Sprintf("The architect of %s escalated %s", architectIssue, a.Issue.Key)
	if a.Hold != nil {
		at = record.StandsAtOf(phase.Held, a.Hold)
		words += " held at " + string(at)
	} else if at != "" {
		words += " at " + string(at)
	}
	words += " (request " + a.RequestID + ")."
	if a.Hold != nil && a.Hold.Reason != "" {
		words += "\n\nHold reason: " + string(a.Hold.Reason)
	}
	if a.Reason != "" {
		words += "\n\nArchitect's reason: " + a.Reason
	}
	return at, words
}
