package main

import (
	"strings"
	"time"
)

type issuesBootConfig struct {
	ParentStatusRuleProjects []string
	NewIssueLabel            string
	NewIssueSession          string
	IssueCreateScope         bool
	OutageIssueProjects      []string
	IssueStreamBound         time.Duration
}

func resolveBootIssuesCore(env settingValues, boot bootConfig) bootConfig {
	boot.NewIssueLabel = strings.TrimSpace(env.get("DISPATCH_NEW_ISSUE_LABEL"))
	boot.NewIssueSession = strings.TrimSpace(env.get("DISPATCH_NEW_ISSUE_SESSION"))
	return boot
}

func collectBootIssuesParentStatusRule(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.ParentStatusRuleProjects, err = parentStatusRuleProjects(env)
	problems.invalid("DISPATCH_PARENT_STATUS_RULE_PROJECTS", err)
	return boot
}

func collectBootIssuesCreateScope(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	// The value is strict, as DISPATCH_DEV_SIGNIN's is: a misspelt `on` must refuse the boot, not
	// leave a deployment that meant to refuse issue creation taking it.
	boot.IssueCreateScope, err = strictOnOffSetting(env, "DISPATCH_ISSUE_CREATE_SCOPE")
	problems.invalid("DISPATCH_ISSUE_CREATE_SCOPE", err)
	boot.OutageIssueProjects, err = outageIssueProjects(env.get("DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS"))
	problems.invalid("DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS", err)
	return boot
}

func collectBootIssuesStreamBound(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.IssueStreamBound, err = issueStreamBound(env)
	problems.invalid("DISPATCH_ISSUE_STREAM_BOUND", err)
	return boot
}
