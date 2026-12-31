package core

import (
	"context"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"time"
)

func WorkflowPeopleSession(caller model.Actor) string {
	if caller.Credential != nil && !caller.Credential.Delegated && caller.Proven &&
		CredentialProvesSession(caller) && caller.Credential.Session == caller.ID {
		return caller.ID
	}
	return ""
}

type workflowIssueAsk struct {
	workflowstore.WorkflowAsk
	Wait *WorkflowIssueWait `json:"wait"`
}

type WorkflowIssueWait struct {
	ID                  string                              `json:"id"`
	AskRevision         int                                 `json:"ask_revision"`
	Deadline            *time.Time                          `json:"deadline,omitempty"`
	TaskKey             *string                             `json:"task_key"`
	Attempt             *string                             `json:"attempt" format:"uuid"`
	Declared            workflowstore.WorkflowPeopleSource  `json:"declared"`
	Answered            *workflowstore.WorkflowPeopleSource `json:"answered"`
	Answer              *model.AskAnswer                    `json:"answer"`
	AcknowledgedEventID *int64                              `json:"acknowledged_event_id"`
}

func workflowIssueAsks(people workflowstore.WorkflowPeople) []workflowIssueAsk {
	current := make(map[string]workflowstore.WorkflowWait)
	for _, wait := range people.Waits {
		if wait.Current && wait.Declared != nil {
			current[wait.AskID] = wait
		}
	}
	asks := make([]workflowIssueAsk, 0, len(people.Asks))
	for _, ask := range people.Asks {
		row := workflowIssueAsk{WorkflowAsk: ask}
		if wait, ok := current[ask.ID]; ok && wait.AskRevision == ask.Revision {
			row.Wait = &WorkflowIssueWait{
				ID: wait.ID, AskRevision: wait.AskRevision, Declared: *wait.Declared, Deadline: wait.Deadline,
				Answered: wait.Answered, Answer: wait.Answer, AcknowledgedEventID: wait.AcknowledgedEventID,
			}
		}
		asks = append(asks, row)
	}
	return asks
}

func readWorkflowPeopleFor(ctx context.Context, q Queryer, issue string, caller model.Actor) (workflowstore.WorkflowPeople, error) {
	people, err := workflowstore.WorkflowPeopleOf(ctx, q, issue, func() ([]workflowstore.WorkflowAsk, error) {
		return WorkflowAsksOf(ctx, q, issue, nil)
	})
	if err != nil {
		return workflowstore.WorkflowPeople{}, err
	}
	for _, approval := range people.Approvals {
		if approval.Review != nil {
			HideReviewsUnseenParent(ctx, approval.Review)
		}
	}
	var person string
	if caller.Credential.IsPerson() {
		person = threads.DirectLogin(caller)
	}
	session := WorkflowPeopleSession(caller)
	var issueRoleRoute string
	var architect bool
	if session != "" {
		stop := AuthTimeOf(ctx).Span()
		role, err := ReadIssueActorRole(ctx, q, issue, caller)
		stop()
		if err != nil {
			return workflowstore.WorkflowPeople{}, err
		}
		architect = role.DaemonProven && role.Role == SpecWriterArchitectRole
		if role.DaemonProven && role.Role != "" {
			issueRoleRoute = "role:" + LegionRoleTokenOf(issue, role.Role)
		}
	}
	return people.ForRecipient(person, session, issueRoleRoute, architect), nil
}
