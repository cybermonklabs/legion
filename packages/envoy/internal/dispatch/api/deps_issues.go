package api

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
)

// issuesDeps holds the issues module's part of Deps.
type issuesDeps struct {
	// NewIssueLabel and NewIssueSession configure the issue the dashboard's search bar files
	// from the words a person typed when those words match nothing it found
	// (GET /api/v1/settings/new-issue and GET /api/v2/settings/new-issue; cmd/dispatch:
	// DISPATCH_NEW_ISSUE_LABEL, DISPATCH_NEW_ISSUE_SESSION). NewIssueLabel empty is an issue that
	// carries no label; NewIssueSession empty is an issue made with no conversation started on it.
	NewIssueLabel   string
	NewIssueSession string
	// IssueCreateScope requires person or issue-create before createIssueFrom writes anything
	// (cmd/dispatch: DISPATCH_ISSUE_CREATE_SCOPE). False preserves existing create behavior.
	IssueCreateScope bool
	// ParentStatusRule is DISPATCH_PARENT_STATUS_RULE: while it is on, a write that would leave
	// a parent's status out of line with its children's (R24) is refused 409
	// PARENT_STATUS_CONFLICT. The zero value is off.
	ParentStatusRule ParentStatusRule
}

// IssuesDepsInput holds the issues module's part of DepsInput.
type IssuesDepsInput struct {
	// NewIssueLabel and NewIssueSession are the two new-issue settings; see Deps. A label longer
	// than one an issue may carry, or a session id that is no session id, refuses startup.
	NewIssueLabel   string
	NewIssueSession string
	// IssueCreateScope is DISPATCH_ISSUE_CREATE_SCOPE. See Deps.IssueCreateScope.
	IssueCreateScope bool
	// ParentStatusRule is DISPATCH_PARENT_STATUS_RULE; see Deps.ParentStatusRule.
	ParentStatusRule ParentStatusRule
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
		NewIssueLabel:    newIssue.Label,
		NewIssueSession:  newIssue.Session,
		IssueCreateScope: input.IssueCreateScope,
		ParentStatusRule: input.ParentStatusRule,
	}, nil
}
