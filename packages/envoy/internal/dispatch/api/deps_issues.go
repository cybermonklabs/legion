package api

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

type IssuesDepsInput struct {
	// NewIssueLabel and NewIssueSession are the two new-issue settings; see Deps. A label longer
	// than one an issue may carry, or a session id that is no session id, refuses startup.
	NewIssueLabel          string
	NewIssueSession        string
	ControllerHolders      func(context.Context) (map[string]struct{}, error)
	ControllerFeedHolder   func(context.Context, string) (string, error)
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
	ParentStatusRule     core.ParentStatusRule
	ControllerFeedWrites bool
}

func newIssuesDeps(input IssuesDepsInput) (core.IssuesDeps, error) {
	newIssue, problem := apiissues.NewIssueSettingsFrom(input.NewIssueLabel, input.NewIssueSession)
	switch problem {
	case "label":
		return core.IssuesDeps{}, fmt.Errorf("invalid DISPATCH_NEW_ISSUE_LABEL %q (at most %d characters)", newIssue.Label, contracts.IssueLabelMax)
	case "session":
		return core.IssuesDeps{}, fmt.Errorf("invalid DISPATCH_NEW_ISSUE_SESSION %q (expected a session id)", newIssue.Session)
	}
	return core.IssuesDeps{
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

// NewIssueSettingsRefusal is the refusal NewDeps makes of the two new-issue settings, the label's first.
func NewIssueSettingsRefusal(label, session string) error {
	_, err := newIssuesDeps(IssuesDepsInput{NewIssueLabel: label, NewIssueSession: session})
	return err
}
