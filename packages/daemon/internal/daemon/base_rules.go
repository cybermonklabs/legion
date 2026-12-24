package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const planRefusal = "make this repository public to enable this feature"

type githubBranchRule struct {
	Type       string          `json:"type"`
	Parameters json.RawMessage `json:"parameters"`
}

type requiredStatusChecks struct {
	RequiredStatusChecks []struct {
		Context string `json:"context"`
	} `json:"required_status_checks"`
	Strict bool `json:"strict_required_status_checks_policy"`
}

type githubBranch struct {
	Protection struct {
		Enabled              bool `json:"enabled"`
		RequiredStatusChecks struct {
			EnforcementLevel string   `json:"enforcement_level"`
			Contexts         []string `json:"contexts"`
			Checks           []struct {
				Context string `json:"context"`
			} `json:"checks"`
		} `json:"required_status_checks"`
	} `json:"protection"`
}

func (w *workflowRuntime) readBaseRules(ctx context.Context, github githubrest.Client, pr record.PullRequest, base string) record.BaseRules {
	rules := baseRules(ctx, github.WithETags(w.etags), base)
	attributes := []any{"repo", pr.Repo, "pullRequest", pr.Number, "base", base,
		"required", rules.Required, "strict", rules.Strict, "unread", rules.Unread}
	if rules.Unread != "" {
		w.log.Warn("github: read the base's rules for a conflicting head", attributes...)
	} else {
		w.log.Info("github: read the base's rules for a conflicting head", attributes...)
	}
	return rules
}

func baseRules(ctx context.Context, github githubrest.Client, base string) record.BaseRules {
	path := githubrest.RefPath(base)
	read, cancel := context.WithTimeout(ctx, issueRead)
	rulesets, err := githubrest.GetPages[githubBranchRule](read, github, "/rules/branches/"+path)
	cancel()
	if err != nil {
		return unreadRules(err)
	}
	var required []string
	strict := false
	for _, rule := range rulesets {
		if rule.Type != "required_status_checks" {
			continue
		}
		var checks requiredStatusChecks
		if err := json.Unmarshal(rule.Parameters, &checks); err != nil {
			return record.BaseRules{Unread: fmt.Sprintf("decode a required_status_checks rule of %s: %v", base, err)}
		}
		for _, check := range checks.RequiredStatusChecks {
			required = append(required, check.Context)
		}
		strict = strict || checks.Strict
	}
	var branch githubBranch
	read, cancel = context.WithTimeout(ctx, issueRead)
	err = github.Get(read, "/branches/"+path, &branch)
	cancel()
	if err != nil {
		return unreadRules(err)
	}
	if protection := branch.Protection; protection.Enabled && protection.RequiredStatusChecks.EnforcementLevel != "off" {
		required = append(required, protection.RequiredStatusChecks.Contexts...)
		for _, check := range protection.RequiredStatusChecks.Checks {
			required = append(required, check.Context)
		}
	}
	slices.Sort(required)
	return record.BaseRules{Required: slices.Compact(required), Strict: strict}
}

func unreadRules(err error) record.BaseRules {
	var answer *githubrest.Answer
	if !errors.As(err, &answer) {
		return record.BaseRules{Unread: err.Error()}
	}
	var body struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal([]byte(answer.Body), &body)
	if answer.Status == http.StatusForbidden && !answer.RateLimited && strings.Contains(body.Message, planRefusal) {
		return record.BaseRules{}
	}
	unread := fmt.Sprintf("GitHub answered %s %s with %d", answer.Method, answer.Path, answer.Status)
	if body.Message != "" {
		unread += ": " + body.Message
	}
	return record.BaseRules{Unread: unread}
}
