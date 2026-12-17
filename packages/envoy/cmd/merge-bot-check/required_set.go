package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	cutoverRulesetID   int64 = 12331919
	githubActionsAppID int64 = 15368
	ciWorkflowPath           = ".github/workflows/ci.yaml"
)

var cutoverChecks = map[string]int64{
	"pr-title":            githubActionsAppID,
	"merge-bot":           queueWriterAppID,
	"Legion verification": queueWriterAppID,
}

func collectRequiredSet(ctx context.Context, c *apiClient, o options, r *requiredSetRecord) error {
	r.Repo = o.repo
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", o.repo, cutoverRulesetID), &r.Ruleset); err != nil {
		return err
	}
	// Every active rule of every ruleset, at any level, that applies to main: a second ruleset,
	// or 12331919 not targeting main, shows here and nowhere in the ruleset's own read.
	rules, err := pageList[branchRule](ctx, c, "/repos/"+o.repo+"/rules/branches/main", "")
	if err != nil {
		return err
	}
	if rules == nil {
		rules = []branchRule{}
	}
	r.MainRules = &rules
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
	switch {
	case r.Ruleset.ID != cutoverRulesetID:
		out.fail("the record holds ruleset %d, not %d", r.Ruleset.ID, cutoverRulesetID)
	case r.Ruleset.Enforcement == "":
		out.unread("ruleset %d records no enforcement", cutoverRulesetID)
	case r.Ruleset.Enforcement != "active":
		out.fail("ruleset %d enforcement is %s, not active, so GitHub requires none of its checks", cutoverRulesetID, r.Ruleset.Enforcement)
	}
	var rulesetChecks []requiredCheck
	for _, rule := range r.Ruleset.Rules {
		if rule.Type == "required_status_checks" {
			rulesetChecks = append(rulesetChecks, rule.Parameters.RequiredChecks...)
		}
	}
	checkCutoverSet(&out, "ruleset", rulesetChecks)
	if r.MainRules == nil {
		out.unread("the record holds no rules for main")
	} else {
		var mainChecks []requiredCheck
		for _, rule := range *r.MainRules {
			if rule.Type != "required_status_checks" {
				continue
			}
			if rule.RulesetID != cutoverRulesetID {
				out.fail("main has required checks from ruleset %d, not only from ruleset %d", rule.RulesetID, cutoverRulesetID)
			}
			mainChecks = append(mainChecks, rule.Parameters.RequiredChecks...)
		}
		checkCutoverSet(&out, "main", mainChecks)
	}
	out.summary = append(out.summary, "required checks: "+strings.Join(contexts, ", "))
	switch {
	case strings.TrimSpace(r.CIWorkflow.Text) == "":
		out.unread("%s: the record holds no text", ciWorkflowPath)
		return out
	case r.CIWorkflow.Path != ciWorkflowPath || r.CIWorkflow.Ref != "main":
		out.fail("the record holds %s at %s, not %s at main", r.CIWorkflow.Path, r.CIWorkflow.Ref, ciWorkflowPath)
		return out
	}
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

// checkCutoverSet holds checks, one source's required checks, to exactly the cutover's set, each
// from the App that posts it.
func checkCutoverSet(out *result, source string, checks []requiredCheck) {
	var names []string
	for _, check := range checks {
		names = append(names, check.Context)
		app, known := cutoverChecks[check.Context]
		switch {
		case !known:
			out.fail("%s has extra required check %s", source, check.Context)
		case check.IntegrationID == nil:
			out.fail("%s accepts %s from any App, not only App %d", source, check.Context, app)
		case *check.IntegrationID != app:
			out.fail("%s accepts %s from App %d, not App %d", source, check.Context, *check.IntegrationID, app)
		}
	}
	for _, want := range []string{"pr-title", "merge-bot"} {
		if !slices.Contains(names, want) {
			out.fail("%s lacks required check %s", source, want)
		}
	}
}

func workflowTriggers(text string) ([]string, error) {
	decoder := yaml.NewDecoder(strings.NewReader(text))
	var doc, next yaml.Node
	if err := decoder.Decode(&doc); err != nil {
		return nil, fmt.Errorf("not YAML: %w", err)
	}
	// GitHub reads one document; this check must not read part of what GitHub would refuse.
	if err := decoder.Decode(&next); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, fmt.Errorf("not YAML: %w", err)
		}
		return nil, errors.New("it holds more than one YAML document")
	}
	top, err := mappingPairs(&doc)
	if err != nil {
		return nil, err
	}
	on, found := top.values["on"]
	if !found {
		return nil, errors.New("it has no on: key")
	}
	var events []*yaml.Node
	switch on.Kind {
	case yaml.ScalarNode:
		events = []*yaml.Node{on}
	case yaml.SequenceNode:
		events = on.Content
	case yaml.MappingNode:
		pairs, err := mappingPairs(on)
		if err != nil {
			return nil, fmt.Errorf("its on: key %w", err)
		}
		events = pairs.keys
	}
	if len(events) == 0 {
		return nil, errors.New("its on: key names no event")
	}
	triggers := make([]string, 0, len(events))
	for _, event := range events {
		event = resolved(event)
		if event.Kind != yaml.ScalarNode || event.ShortTag() != "!!str" || strings.TrimSpace(event.Value) == "" {
			return nil, errors.New("its on: key names an event that is not a non-empty string")
		}
		if event.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			return nil, errors.New("its on: key names an event as a block scalar")
		}
		triggers = append(triggers, event.Value)
	}
	return triggers, nil
}

type mapping struct {
	keys   []*yaml.Node
	values map[string]*yaml.Node
}

// mappingPairs reads a mapping with its aliases resolved. A repeated key or a merge key would let
// GitHub and this check read different values for one key, so either is refused.
func mappingPairs(node *yaml.Node) (mapping, error) {
	node = resolved(node)
	if node.Kind != yaml.MappingNode {
		return mapping{}, errors.New("not a YAML mapping")
	}
	m := mapping{values: map[string]*yaml.Node{}}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := resolved(node.Content[i])
		if key.Kind != yaml.ScalarNode {
			return mapping{}, errors.New("has a key that is not a scalar")
		}
		if key.ShortTag() == "!!merge" {
			return mapping{}, errors.New("uses a merge key (<<), which this check does not read")
		}
		if _, repeated := m.values[key.Value]; repeated {
			return mapping{}, fmt.Errorf("repeats the key %q", key.Value)
		}
		m.keys = append(m.keys, key)
		m.values[key.Value] = resolved(node.Content[i+1])
	}
	return m, nil
}

// resolved is the node an alias names, or a document's one node. An alias always names an anchored
// node, which is never itself an alias, so one step resolves it.
func resolved(node *yaml.Node) *yaml.Node {
	switch {
	case node.Kind == yaml.AliasNode:
		return node.Alias
	case node.Kind == yaml.DocumentNode && len(node.Content) == 1:
		return node.Content[0]
	}
	return node
}
