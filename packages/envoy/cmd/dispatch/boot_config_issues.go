package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

type issuesBootConfig struct {
	ParentStatusRuleProjects  []string
	NewIssueLabel             string
	NewIssueSession           string
	IssueCreateScope          bool
	RequireOutsideTaskSession bool
	OutageIssueProjects       []string
	IssueStreamBound          time.Duration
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
	boot.RequireOutsideTaskSession, err = strictOnOffSetting(env, "DISPATCH_REQUIRE_OUTSIDE_TASK_ARCHITECT_SESSION")
	problems.invalid("DISPATCH_REQUIRE_OUTSIDE_TASK_ARCHITECT_SESSION", err)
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

func issueStreamBound(env settingValues) (time.Duration, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_ISSUE_STREAM_BOUND"))
	if raw == "" {
		return 0, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("DISPATCH_ISSUE_STREAM_BOUND=%q (expected a positive Go duration, such as 130s; leave it unset for the default %s)", raw, issues.DefaultIssueStreamBound)
	}
	return value, nil
}

// outageIssueProjects reads DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS: project keys separated by
// white space, as the broker's BROKER_EXCHANGE_ISSUE_CREATE_PODS separates its pairs. It refuses a
// word that is no project key and a key named twice.
func outageIssueProjects(value string) ([]string, error) {
	const setting = "DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS"
	projects := strings.Fields(value)
	for i, project := range projects {
		if !projectKeyPattern.MatchString(project) {
			return nil, fmt.Errorf("%s entry %d (%q) is no project key: %s", setting, i+1, project, contracts.ProjectKeyRule)
		}
		if slices.Contains(projects[:i], project) {
			return nil, fmt.Errorf("%s names project %s twice", setting, project)
		}
	}
	return projects, nil
}

// parentStatusRuleProjects is DISPATCH_PARENT_STATUS_RULE_PROJECTS: project keys separated by
// commas, each trimmed, a key named twice once. A blank value names no project, which is the rule
// off. An item that is no project key, an empty one among them, refuses startup. Startup reads no
// database here: the boot refuses a key that no project has once it can read them
// (issues.NewParentStatusRule).
func parentStatusRuleProjects(env settingValues) ([]string, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_PARENT_STATUS_RULE_PROJECTS"))
	if raw == "" {
		return nil, nil
	}
	var projects []string
	for item := range strings.SplitSeq(raw, ",") {
		key := strings.TrimSpace(item)
		if !projectKeyPattern.MatchString(key) {
			return nil, fmt.Errorf("invalid DISPATCH_PARENT_STATUS_RULE_PROJECTS %q (expected project keys separated by commas): %q is not a project key: %s",
				raw, key, contracts.ProjectKeyRule)
		}
		if !slices.Contains(projects, key) {
			projects = append(projects, key)
		}
	}
	return projects, nil
}
