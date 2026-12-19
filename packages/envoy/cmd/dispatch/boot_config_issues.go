package main

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// issuesBootConfig holds the issues module's part of bootConfig.
type issuesBootConfig struct {
	// ParentStatusRule is DISPATCH_PARENT_STATUS_RULE=on: main runs R25's one-time fix at boot
	// (api.RunParentStatusFixAtBoot), and the server it builds refuses a write that leaves a
	// parent's status out of line with its children's. Unset or off is false.
	ParentStatusRule bool
	// NewIssueLabel and NewIssueSession are DISPATCH_NEW_ISSUE_LABEL and
	// DISPATCH_NEW_ISSUE_SESSION: the label an issue the search bar files from a person's typed
	// words carries, and the session that issue is routed to and its first message is sent to.
	// Empty is a deployment that configured neither: the issue carries no label, and no
	// conversation is started on it.
	NewIssueLabel   string
	NewIssueSession string
	// IssueCreateScope is DISPATCH_ISSUE_CREATE_SCOPE=on. Unset or off leaves issue creation
	// unchanged; on requires person or issue-create (api.Deps.IssueCreateScope).
	IssueCreateScope bool
}

func resolveBootIssuesCore(env settingValues, boot bootConfig) bootConfig {
	boot.NewIssueLabel = strings.TrimSpace(env.get("DISPATCH_NEW_ISSUE_LABEL"))
	boot.NewIssueSession = strings.TrimSpace(env.get("DISPATCH_NEW_ISSUE_SESSION"))
	return boot
}

func resolveBootIssuesParentStatusRule(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	if boot.ParentStatusRule, err = strictOnOffSetting(env, "DISPATCH_PARENT_STATUS_RULE"); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

func resolveBootIssuesCreateScope(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	// The value is strict, as DISPATCH_DEV_SIGNIN's is: a misspelt `on` must refuse the boot, not
	// leave a deployment that meant to refuse issue creation taking it.
	if boot.IssueCreateScope, err = strictOnOffSetting(env, "DISPATCH_ISSUE_CREATE_SCOPE"); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

func fillIssuesDepsInput(boot bootConfig, input *api.IssuesDepsInput) {
	input.NewIssueLabel = boot.NewIssueLabel
	input.NewIssueSession = boot.NewIssueSession
	input.IssueCreateScope = boot.IssueCreateScope
}
