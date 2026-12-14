package main

import (
	"context"
	"fmt"
	"slices"
)

// actionsAppID is GitHub Actions' App, which posts pr-title.
const actionsAppID int64 = 15368

// requiredCheckApps pins each check the ruleset must require to the App that posts it. A check the
// ruleset requires from any App passes on another App's run of the same name.
var requiredCheckApps = map[string]int64{"pr-title": actionsAppID, "merge-bot": queueWriterAppID}

func collectRequiredSet(ctx context.Context, c *apiClient, o options, r *requiredSetRecord) error {
	r.Repo = o.repo
	return c.get(ctx, "/repos/"+o.repo+"/rulesets/12331919", &r.Ruleset)
}

func requiredChecks(rules ruleset) ([]requiredStatusCheck, error) {
	if rules.ID == 0 || len(rules.Rules) == 0 {
		return nil, fmt.Errorf("ruleset enumerated no rules")
	}
	var checks []requiredStatusCheck
	for _, rule := range rules.Rules {
		if rule.Type == "required_status_checks" {
			checks = append(checks, rule.Parameters.RequiredChecks...)
		}
	}
	if len(checks) == 0 {
		return nil, fmt.Errorf("ruleset enumerated no required checks")
	}
	return checks, nil
}

func requiredContexts(rules ruleset) ([]string, error) {
	checks, err := requiredChecks(rules)
	if err != nil {
		return nil, err
	}
	contexts := make([]string, len(checks))
	for i, check := range checks {
		contexts[i] = check.Context
	}
	return contexts, nil
}

func checkRequiredSet(r *requiredSetRecord, _ options) result {
	var out result
	checks, err := requiredChecks(r.Ruleset)
	if err != nil {
		out.unread("%v", err)
		return out
	}
	for _, want := range []string{"pr-title", "merge-bot"} {
		if !slices.ContainsFunc(checks, func(check requiredStatusCheck) bool { return check.Context == want }) {
			out.fail("ruleset lacks required check %s", want)
		}
	}
	for _, check := range checks {
		if !slices.Contains([]string{"pr-title", "merge-bot", "legion-verdict", "private-names"}, check.Context) {
			out.fail("ruleset has extra required check %s", check.Context)
		}
		app, pinned := requiredCheckApps[check.Context]
		switch {
		case !pinned:
		case check.IntegrationID == nil:
			out.fail("ruleset requires %s from any App, want App %d", check.Context, app)
		case *check.IntegrationID != app:
			out.fail("ruleset requires %s from App %d, want App %d", check.Context, *check.IntegrationID, app)
		}
	}
	return out
}
