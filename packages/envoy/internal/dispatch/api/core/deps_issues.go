package core

import (
	"context"
	"time"
)

type IssuesDeps struct {
	// NewIssueLabel and NewIssueSession configure the issue the dashboard's search bar files
	// from the words a person typed when those words match nothing it found
	// (GET /api/v1/settings/new-issue and GET /api/v2/settings/new-issue; cmd/dispatch:
	// DISPATCH_NEW_ISSUE_LABEL, DISPATCH_NEW_ISSUE_SESSION). NewIssueLabel empty is an issue that
	// carries no label; NewIssueSession empty is an issue made with no conversation started on it.
	NewIssueLabel   string
	NewIssueSession string
	// ControllerHolders reads the sessions that hold a controller role now.
	ControllerHolders func(context.Context) (map[string]struct{}, error)
	// ControllerFeedHolder resolves the current holder of a project's controller role for feed delivery.
	ControllerFeedHolder func(context.Context, string) (string, error)
	// ControllerDeliveryGate enables broker-guarded delivery of automatic Search intake messages.
	ControllerDeliveryGate bool
	// IssueCreateScope requires person or issue-create before createIssueFrom writes anything
	// (cmd/dispatch: DISPATCH_ISSUE_CREATE_SCOPE). False preserves existing create behavior.
	IssueCreateScope bool
	// AllowOmittedArchitectSession lets a proven daemon omit the session for an outside task
	// under its active native plan grant and a proven current architect.
	AllowOmittedArchitectSession bool
	// OutageIssueProjects are the project keys whose proven Legion daemon may open its project's
	// outage issue while IssueCreateScope is on (cmd/dispatch:
	// DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS; outageIssueGranted). Empty grants no daemon.
	OutageIssueProjects []string
	// IssueStreamBound bounds streamed v1 issue and project artifact lists
	// (cmd/dispatch: DISPATCH_ISSUE_STREAM_BOUND). They use one deadline for the
	// context, connection reads and writes, and timeout logging. The same duration
	// sets the transaction's idle timeout. Zero uses the default of 130 s.
	IssueStreamBound time.Duration
	// ParentStatusRule is DISPATCH_PARENT_STATUS_RULE_PROJECTS: the projects R24 holds in, where a
	// write that would leave a closed issue with an open issue below it is refused 409
	// PARENT_STATUS_CONFLICT, and a reopen moves the closed issues above it to in_progress
	// (parent_status_rule.go). The zero value holds in no project.
	ParentStatusRule ParentStatusRule
	// ControllerFeedWrites enables the Dispatch writer after the controller feed readers are deployed.
	ControllerFeedWrites bool
}
