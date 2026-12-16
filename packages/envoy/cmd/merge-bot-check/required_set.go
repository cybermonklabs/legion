package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	githubActionsAppID int64 = 15368
	ciWorkflowPath           = ".github/workflows/ci.yaml"
)

// cutoverChecks are the checks the cutover's ruleset may require, each pinned to the App that
// posts it. pr-title and merge-bot are required; Legion verification joins once it is required.
var cutoverChecks = map[string]int64{
	"pr-title":            githubActionsAppID,
	"merge-bot":           queueWriterAppID,
	"Legion verification": queueWriterAppID,
}

func collectRequiredSet(ctx context.Context, c *apiClient, o options, r *requiredSetRecord) error {
	r.Repo = o.repo
	if err := c.get(ctx, "/repos/"+o.repo+"/rulesets/12331919", &r.Ruleset); err != nil {
		return err
	}
	var file struct {
		Path     string `json:"path"`
		SHA      string `json:"sha"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if err := c.get(ctx, "/repos/"+o.repo+"/contents/"+ciWorkflowPath+"?ref=main", &file); err != nil {
		return err
	}
	if file.Encoding != "base64" || file.Content == "" {
		return fmt.Errorf("GitHub sent no content for %s on main (encoding %q)", ciWorkflowPath, file.Encoding)
	}
	text, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
	if err != nil {
		return fmt.Errorf("%s on main is not valid base64", ciWorkflowPath)
	}
	r.CIWorkflow = workflowFile{Path: file.Path, Ref: "main", SHA: file.SHA, Text: string(text)}
	return nil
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

func checkRequiredSet(r *requiredSetRecord, _ options) result {
	var out result
	contexts, err := requiredContexts(r.Ruleset)
	if err != nil {
		out.unread("%v", err)
		return out
	}
	for _, rule := range r.Ruleset.Rules {
		if rule.Type != "required_status_checks" {
			continue
		}
		for _, check := range rule.Parameters.RequiredChecks {
			app, known := cutoverChecks[check.Context]
			switch {
			case !known:
				out.fail("ruleset has extra required check %s", check.Context)
			case check.IntegrationID == nil:
				out.fail("ruleset accepts %s from any App, not only App %d", check.Context, app)
			case *check.IntegrationID != app:
				out.fail("ruleset accepts %s from App %d, not App %d", check.Context, *check.IntegrationID, app)
			}
		}
	}
	for _, want := range []string{"pr-title", "merge-bot"} {
		if !slices.Contains(contexts, want) {
			out.fail("ruleset lacks required check %s", want)
		}
	}
	out.summary = append(out.summary, "required checks: "+strings.Join(contexts, ", "))
	triggers, err := workflowTriggers(r.CIWorkflow.Text)
	if err != nil {
		out.unread("%s: %v", ciWorkflowPath, err)
		return out
	}
	out.summary = append(out.summary, fmt.Sprintf("%s at %s (blob %s) triggers: %s", ciWorkflowPath, r.CIWorkflow.Ref, r.CIWorkflow.SHA, strings.Join(triggers, ", ")))
	if slices.Contains(triggers, "merge_group") {
		out.fail("%s still has a merge_group trigger, so each merge group runs the full suite", ciWorkflowPath)
	}
	return out
}

// workflowTriggers names the events of a workflow's `on:` key, in any of its three forms: one
// event, a list of events, or a map from event to its filters.
func workflowTriggers(text string) ([]string, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("the record holds no text")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return nil, fmt.Errorf("not YAML: %w", err)
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("not a YAML mapping")
	}
	top := doc.Content[0].Content
	for i := 0; i+1 < len(top); i += 2 {
		if top[i].Value != "on" {
			continue
		}
		on := top[i+1]
		var triggers []string
		switch on.Kind {
		case yaml.ScalarNode:
			triggers = append(triggers, on.Value)
		case yaml.SequenceNode:
			for _, event := range on.Content {
				triggers = append(triggers, event.Value)
			}
		case yaml.MappingNode:
			for j := 0; j < len(on.Content); j += 2 {
				triggers = append(triggers, on.Content[j].Value)
			}
		}
		if len(triggers) == 0 {
			return nil, fmt.Errorf("its on: key names no event")
		}
		return triggers, nil
	}
	return nil, fmt.Errorf("it has no on: key")
}
