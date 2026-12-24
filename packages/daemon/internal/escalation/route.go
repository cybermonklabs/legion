package escalation

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"time"
	"unicode/utf16"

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
	To        intake.EscalationTarget
	Reason    string
	RequestID string
	Task      string
	Hold      *record.Hold
	Failure   string
	Parent    intake.EscalationCustody
}

func Route(ctx context.Context, tx pgx.Tx, records record.Store, a Request, now time.Time) (bool, *intake.Refusal, error) {
	if !a.To.Valid() {
		return false, intake.InvalidEscalationTarget(), nil
	}
	var key string
	if a.RequestID != "" {
		key = string(a.By) + ":" + a.RequestID
		if spent, err := records.Processed(ctx, tx, escalationSource, key); err != nil || spent {
			return false, nil, err
		}
	}
	if a.RequestID == "" && a.Hold != nil && a.Hold.Reason == record.HoldEscalated {
		return false, nil, nil
	}
	if refusal := ParentRefusal(a.To, a.Parent); refusal != nil {
		return false, refusal, nil
	}
	architectIssue := a.architectIssue()

	at, text := a.evidence(architectIssue)
	question := ""
	if a.To == intake.EscalationPerson {
		question = text + "\n\nWhat should Legion do?"
		const askWordingUnits = 32000
		units := 0
		for _, r := range question {
			units += utf16.RuneLen(r)
			if units > askWordingUnits {
				return false, &intake.Refusal{Status: 400, Code: "INVALID_ESCALATION_REASON",
					Message: "reason is too long for a Dispatch ask. Use a shorter reason."}, nil
			}
		}
	}
	if key != "" {
		if fresh, err := records.MarkProcessed(ctx, tx, escalationSource, key); err != nil || !fresh {
			return false, nil, err
		}
	}
	switch a.To {
	case intake.EscalationParent:
		evidence := record.Notice{Kind: record.ParentEscalationNotice, Role: claim.RoleArchitect, Claim: a.Parent.Claim,
			Phase: at, Summary: a.Task, Reason: text}
		row, err := record.NewOutboxRow(architectIssue, evidence, now)
		if err != nil {
			return false, nil, err
		}
		err = records.Enqueue(ctx, tx, row)
		return err == nil, nil, err
	case intake.EscalationPerson:
		if key == "" {
			key = "hold:" + a.Issue.Key + ":" + rand.Text()
		}
		err := record.EnqueuePersonAsk(ctx, records, tx, a.Issue.Key, record.PersonAsk{Question: question, Episode: key}, now)
		return err == nil, nil, err
	}
	return false, nil, nil
}

func (a Request) architectIssue() string {
	if key, ok := a.By.IssueKey(); ok {
		return key
	}
	return a.Issue.Key
}

func ParentRefusal(to intake.EscalationTarget, p intake.EscalationCustody) *intake.Refusal {
	if to != intake.EscalationParent || p.Claim != "" {
		return nil
	}
	if p.Err != nil {
		return &intake.Refusal{Status: http.StatusBadGateway, Code: "DISPATCH_UNAVAILABLE",
			Message: fmt.Sprintf("could not read the parent architect from Dispatch: %v. Retry the escalation.", p.Err)}
	}
	return &intake.Refusal{Status: http.StatusBadRequest, Code: "INVALID_ESCALATION_TARGET",
		Message: "to cannot be parent: Dispatch records no eligible immediate parent. Use person."}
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
	if child.Project != project || child.Parent == nil || *child.Parent == issue || !claim.IsIssueKey(*child.Parent) || !claim.KeyOfProject(project, *child.Parent) {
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
