package api

import (
	apiissues2 "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
)

// NewIssueSettingsRefusal is the refusal NewDeps makes of the two new-issue settings, the label's first.
func NewIssueSettingsRefusal(label, session string) error {
	_, err := apiissues2.NewIssuesDeps(apiissues2.IssuesDepsInput{NewIssueLabel: label, NewIssueSession: session})
	return err
}
