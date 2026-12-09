package main

import (
	"context"
	"fmt"
	"slices"
)

func collectRequiredSet(ctx context.Context, c *apiClient, o options, data any) error {
	r := data.(*requiredSetRecord)
	r.Repo = o.repo
	return c.get(ctx, "/repos/"+o.repo+"/rulesets/12331919", &r.Ruleset)
}

func requiredContexts(rules ruleset) ([]string, error) {
	if rules.ID == 0 || len(rules.Rules) == 0 {
		return nil, fmt.Errorf("ruleset enumerated no rules")
	}
	var contexts []string
	for _, rule := range rules.Rules {
		if rule.Type == "required_status_checks" {
			for _, check := range rule.Parameters.RequiredChecks {
				contexts = append(contexts, check.Context)
			}
		}
	}
	if len(contexts) == 0 {
		return nil, fmt.Errorf("ruleset enumerated no required checks")
	}
	return contexts, nil
}

func checkRequiredSet(data any, _ options) result {
	var out result
	r := data.(*requiredSetRecord)
	contexts, err := requiredContexts(r.Ruleset)
	if err != nil {
		out.unread("%v", err)
		return out
	}
	for _, want := range []string{"pr-title", "legion-verdict", "merge-bot"} {
		if !slices.Contains(contexts, want) {
			out.fail("ruleset lacks required check %s", want)
		}
	}
	for _, got := range contexts {
		if !slices.Contains([]string{"pr-title", "legion-verdict", "merge-bot"}, got) {
			out.fail("ruleset has extra required check %s", got)
		}
	}
	return out
}
