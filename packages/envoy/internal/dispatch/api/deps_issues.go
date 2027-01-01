package api

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

type issuesDeps struct {
	// NewIssueLabel and NewIssueSession configure the issue the dashboard's search bar files
	// from the words a person typed when those words match nothing it found
	// (GET /api/v1/settings/new-issue and GET /api/v2/settings/new-issue; cmd/dispatch:
	// DISPATCH_NEW_ISSUE_LABEL, DISPATCH_NEW_ISSUE_SESSION). NewIssueLabel empty is an issue that
	// carries no label; NewIssueSession empty is an issue made with no conversation started on it.
	NewIssueLabel   string
	NewIssueSession string
	// ControllerHolders reads the sessions that hold a controller role now. The Search intake
	// route hides such a session from the new-issue settings and refuses to send its automatic
	// first message there. Nil reads no holder, and the route then sends nothing automatically.
	ControllerHolders      func(context.Context) (map[string]struct{}, error)
	ControllerFeedHolder   func(context.Context, string) (string, error)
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
	// IssueStreamBound bounds the lifetime of one streamed unpaged GET /api/v1/issues listing
	// (cmd/dispatch: DISPATCH_ISSUE_STREAM_BOUND): its context deadline, its connection write
	// deadline, and its transaction's idle_in_transaction_session_timeout. Zero keeps
	// DefaultIssueStreamBound (130 s).
	IssueStreamBound time.Duration
	// ParentStatusRule is DISPATCH_PARENT_STATUS_RULE_PROJECTS: the projects R24 holds in, where a
	// write that would leave a closed issue with an open issue below it is refused 409
	// PARENT_STATUS_CONFLICT, and a reopen moves the closed issues above it to in_progress
	// (parent_status_rule.go). The zero value holds in no project.
	ParentStatusRule ParentStatusRule
	// ControllerFeedWrites enables the Dispatch writer after the controller feed readers are deployed.
	ControllerFeedWrites bool
}

type IssuesDepsInput struct {
	// NewIssueLabel and NewIssueSession are the two new-issue settings; see Deps. A label longer
	// than one an issue may carry, or a session id that is no session id, refuses startup.
	NewIssueLabel   string
	NewIssueSession string
	// ControllerHolders reads the sessions that hold a controller role; see Deps.ControllerHolders.
	ControllerHolders func(context.Context) (map[string]struct{}, error)
	// ControllerFeedHolder resolves the current holder of a project's controller role for feed delivery.
	ControllerFeedHolder func(context.Context, string) (string, error)
	// ControllerDeliveryGate enables broker-guarded delivery of automatic Search intake messages.
	ControllerDeliveryGate bool
	// IssueCreateScope is DISPATCH_ISSUE_CREATE_SCOPE. See Deps.IssueCreateScope.
	IssueCreateScope bool
	// AllowOmittedArchitectSession is the compatibility phase of outside task takes.
	AllowOmittedArchitectSession bool
	// OutageIssueProjects is DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS. See Deps.OutageIssueProjects.
	OutageIssueProjects []string
	// IssueStreamBound is DISPATCH_ISSUE_STREAM_BOUND. See Deps.IssueStreamBound.
	IssueStreamBound time.Duration
	// ParentStatusRule is DISPATCH_PARENT_STATUS_RULE_PROJECTS; see Deps.ParentStatusRule.
	ParentStatusRule ParentStatusRule
	// ControllerFeedWrites is DISPATCH_CONTROLLER_FEED_WRITES.
	ControllerFeedWrites bool
}

func newIssuesDeps(input IssuesDepsInput) (issuesDeps, error) {
	newIssue, problem := newIssueSettingsFrom(input.NewIssueLabel, input.NewIssueSession)
	switch problem {
	case "label":
		return issuesDeps{}, fmt.Errorf("invalid DISPATCH_NEW_ISSUE_LABEL %q (at most %d characters)", newIssue.Label, contracts.IssueLabelMax)
	case "session":
		return issuesDeps{}, fmt.Errorf("invalid DISPATCH_NEW_ISSUE_SESSION %q (expected a session id)", newIssue.Session)
	}
	return issuesDeps{
		NewIssueLabel:                newIssue.Label,
		NewIssueSession:              newIssue.Session,
		ControllerHolders:            input.ControllerHolders,
		ControllerFeedHolder:         input.ControllerFeedHolder,
		ControllerDeliveryGate:       input.ControllerDeliveryGate,
		IssueCreateScope:             input.IssueCreateScope,
		AllowOmittedArchitectSession: input.AllowOmittedArchitectSession,
		OutageIssueProjects:          input.OutageIssueProjects,
		IssueStreamBound:             input.IssueStreamBound,
		ParentStatusRule:             input.ParentStatusRule,
		ControllerFeedWrites:         input.ControllerFeedWrites,
	}, nil
}
