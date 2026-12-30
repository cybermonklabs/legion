package api

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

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
	ParentStatusRule core.ParentStatusRule
	// ControllerFeedWrites is DISPATCH_CONTROLLER_FEED_WRITES.
	ControllerFeedWrites bool
}

func newIssuesDeps(input IssuesDepsInput) (core.IssuesDeps, error) {
	newIssue, problem := newIssueSettingsFrom(input.NewIssueLabel, input.NewIssueSession)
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
