package main

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"gopkg.in/yaml.v3"
)

const (
	cutoverRulesetID   int64 = 12331919
	githubActionsAppID int64 = 15368
	legionAppID        int64 = 5341240
	dispatchAppID      int64 = 5341305 // DISPATCH_APP_ID in production.
	ciWorkflowPath           = ".github/workflows/ci.yaml"
)

// cutoverCheck identifies the App that must post a check and whether the ruleset must require it.
type cutoverCheck struct {
	app      int64
	required bool
}

// The split workflow's separate jobs must not let another check replace the aggregate verdict.
var cutoverChecks = map[string]cutoverCheck{
	mergebot.CIOKCheck:                   {app: githubActionsAppID, required: true},
	"pr-title":                           {app: githubActionsAppID, required: true},
	checknames.MergeBotCheck:             {app: legionAppID, required: true},
	checknames.DispatchVerificationCheck: {app: dispatchAppID},
}

var oneJobCutoverChecks = map[string]cutoverCheck{
	mergebot.CICheck:                     {app: githubActionsAppID, required: true},
	"private-names":                      {app: githubActionsAppID},
	checknames.MergeBotCheck:             {app: legionAppID, required: true},
	checknames.DispatchVerificationCheck: {app: dispatchAppID},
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
	protection, err := readMainProtection(ctx, c, o.repo)
	if err != nil {
		return err
	}
	r.MainProtection = &protection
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
	text, err := base64.StdEncoding.DecodeString(file.Content)
	if err != nil {
		return fmt.Errorf("%s on main is not valid base64", ciWorkflowPath)
	}
	r.CIWorkflow = workflowFile{Path: file.Path, Ref: "main", SHA: file.SHA, Text: string(text)}
	if blob := gitBlobSHA(r.CIWorkflow.Text); blob != file.SHA {
		return fmt.Errorf("GitHub sent %s on main whose git blob hash is %s, not its sha %s", ciWorkflowPath, blob, file.SHA)
	}
	return nil
}

// readMainProtection records GitHub's answer for main's classic branch protection. An answer
// outside 2xx is a fact for the check, not a failed read: GitHub answers 404 both for a branch
// with no protection ("Branch not protected") and for a token it hides the protection from.
func readMainProtection(ctx context.Context, c *apiClient, repo string) (branchProtection, error) {
	var protection branchProtection
	var answer *statusError
	switch err := c.get(ctx, "/repos/"+repo+"/branches/main/protection", &protection); {
	case errors.As(err, &answer):
		return branchProtection{HTTPStatus: answer.status, Message: answer.message}, nil
	case err != nil:
		return branchProtection{}, err
	}
	protection.HTTPStatus = http.StatusOK
	return protection, nil
}

// gitBlobSHA is the name git gives text as a blob, which GitHub sends as a file's sha.
func gitBlobSHA(text string) string {
	h := sha1.New()
	_, _ = fmt.Fprintf(h, "blob %d\x00", len(text))
	_, _ = io.WriteString(h, text)
	return hex.EncodeToString(h.Sum(nil))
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
	top, workflowErr := readWorkflow(r.CIWorkflow.Text)
	var singleJob bool
	if workflowErr == nil {
		singleJob, workflowErr = oneJobCIWorkflow(top)
	}
	var want map[string]cutoverCheck
	if workflowErr == nil {
		want = cutoverChecks
		if singleJob {
			want = oneJobCutoverChecks
		}
	}
	rulesetRequiresVerification := checkCutoverSet(&out, "ruleset", rulesetChecks, want)
	mainRequiresVerification := checkMainRules(&out, r.MainRules, want)
	checkRulesetSettings(&out, r.Ruleset, rulesetRequiresVerification && mainRequiresVerification)
	checkBypassActors(&out, r.Ruleset)
	checkMainProtection(&out, r.MainProtection)
	out.summary = append(out.summary, "required checks: "+strings.Join(contexts, ", "))
	blob := gitBlobSHA(r.CIWorkflow.Text)
	switch {
	case strings.TrimSpace(r.CIWorkflow.Text) == "":
		out.unread("%s: the record holds no text", ciWorkflowPath)
		return out
	case r.CIWorkflow.Path != ciWorkflowPath || r.CIWorkflow.Ref != "main":
		out.fail("the record holds %s at %s, not %s at main", r.CIWorkflow.Path, r.CIWorkflow.Ref, ciWorkflowPath)
		return out
	case blob != r.CIWorkflow.SHA:
		out.fail("the record's %s text has git blob hash %s, not its sha %s", ciWorkflowPath, blob, r.CIWorkflow.SHA)
		return out
	}
	if workflowErr != nil {
		out.unread("%s: %v", ciWorkflowPath, workflowErr)
		return out
	}
	triggers, err := workflowTriggers(top)
	if err != nil {
		out.unread("%s: %v", ciWorkflowPath, err)
		return out
	}
	out.summary = append(out.summary, fmt.Sprintf("%s at %s (blob %s) triggers: %s", ciWorkflowPath, r.CIWorkflow.Ref, r.CIWorkflow.SHA, strings.Join(triggers, ", ")))
	if singleJob {
		for _, event := range []string{"pull_request", "push"} {
			if !slices.Contains(triggers, event) {
				out.fail("%s has no %s trigger", ciWorkflowPath, event)
			}
		}
		if slices.Contains(triggers, "merge_group") {
			out.fail("%s has a merge_group trigger; the one-job merge train uses push", ciWorkflowPath)
		}
	} else if !slices.Contains(triggers, "merge_group") {
		out.fail("%s has no merge_group trigger, which the rollback to GitHub's merge queue needs", ciWorkflowPath)
	}
	return out
}

// GitHub applies the branch rules to main. The ruleset read alone cannot show that GitHub
// requires the Dispatch check there.
func checkRulesetSettings(out *result, rules ruleset, requiresVerification bool) {
	linear, pullRequest := false, false
	var reviews *int
	for _, rule := range rules.Rules {
		switch rule.Type {
		case "merge_queue":
			out.fail("ruleset %d has a merge_queue rule, so GitHub's merge queue, not the merge bot, merges into main", rules.ID)
		case "required_status_checks":
			switch strict := rule.Parameters.StrictPolicy; {
			case strict == nil:
				out.unread("ruleset %d records no strict_required_status_checks_policy", rules.ID)
			case *strict:
				out.fail("ruleset %d's strict_required_status_checks_policy is true, so GitHub refuses a pull request whose branch is behind main", rules.ID)
			}
		case "required_linear_history":
			linear = true
		case "pull_request":
			pullRequest = true
			reviews = rule.Parameters.RequiredApprovingReviewCount
			switch codeOwnerReview := rule.Parameters.RequireCodeOwnerReview; {
			case codeOwnerReview == nil:
				out.unread("ruleset %d's pull_request rule records no require_code_owner_review", rules.ID)
			case !*codeOwnerReview:
				out.fail("ruleset %d's pull_request rule requires require_code_owner_review to be true", rules.ID)
			}
			if len(rule.Parameters.AllowedMergeMethods) == 0 {
				out.unread("ruleset %d's pull_request rule records no allowed_merge_methods", rules.ID)
			}
			for _, method := range rule.Parameters.AllowedMergeMethods {
				if method != "squash" {
					out.fail("ruleset %d allows merge method %s, not squash alone", rules.ID, method)
				}
			}
		}
	}
	if !linear {
		out.fail("ruleset %d has no required_linear_history rule", rules.ID)
	}
	switch {
	case !pullRequest:
		out.fail("ruleset %d has no pull_request rule, so it allows every merge method, not squash alone", rules.ID)
	case reviews == nil:
		out.unread("ruleset %d's pull_request rule records no required_approving_review_count", rules.ID)
	case *reviews < 0 || *reviews > 1:
		out.fail("ruleset %d's pull_request rule requires %d approving reviews; the cutover allows only 0 or 1", rules.ID, *reviews)
	case *reviews == 0 && !requiresVerification:
		out.fail("ruleset %d's pull_request rule requires %d approving reviews while the Dispatch check is not required from its own App on main", rules.ID, *reviews)
	}
}

func checkMainRules(out *result, rules *[]branchRule, want map[string]cutoverCheck) bool {
	if rules == nil {
		out.unread("the record holds no rules for main")
		return false
	}
	var checks []requiredCheck
	for _, rule := range *rules {
		switch rule.Type {
		case "required_status_checks":
			if rule.RulesetID != cutoverRulesetID {
				out.fail("main has required checks from ruleset %d, not only from ruleset %d", rule.RulesetID, cutoverRulesetID)
			}
			checks = append(checks, rule.Parameters.RequiredChecks...)
		case "merge_queue":
			out.fail("main has a merge_queue rule from ruleset %d, so GitHub's merge queue, not the merge bot, merges into main", rule.RulesetID)
		case "workflows":
			out.fail("main has a workflows rule from ruleset %d, which requires workflow runs outside the cutover's required checks", rule.RulesetID)
		}
	}
	return checkCutoverSet(out, "main", checks, want)
}

// checkMainProtection requires that main's classic branch protection, if any, requires no status
// check: the cutover requires its checks through ruleset 12331919 only.
func checkMainProtection(out *result, protection *branchProtection) {
	switch {
	case protection == nil:
		out.unread("the record holds no classic branch protection for main")
		return
	case protection.HTTPStatus == http.StatusNotFound && protection.Message == "Branch not protected":
		return
	case protection.HTTPStatus != http.StatusOK:
		out.unread("main's classic branch protection is unreadable: HTTP %d %q", protection.HTTPStatus, protection.Message)
		return
	case protection.Enabled != nil && !*protection.Enabled, protection.RequiredStatusChecks == nil:
		return
	}
	names := slices.Clone(protection.RequiredStatusChecks.Contexts)
	for _, check := range protection.RequiredStatusChecks.Checks {
		names = append(names, check.Context)
	}
	slices.Sort(names)
	if names = slices.Compact(names); len(names) > 0 {
		out.fail("main's classic branch protection requires status checks %s, beside ruleset %d", strings.Join(names, ", "), cutoverRulesetID)
	}
}

func checkCutoverSet(out *result, source string, checks []requiredCheck, wants map[string]cutoverCheck) (requiresVerification bool) {
	for _, check := range checks {
		if check.Context == checknames.DispatchVerificationCheck && check.IntegrationID != nil && *check.IntegrationID == dispatchAppID {
			requiresVerification = true
		}
		// A missing layout does not change the approval rule, but it cannot tell us which CI checks to expect.
		if wants == nil {
			continue
		}
		want, known := wants[check.Context]
		switch {
		case !known:
			out.fail("%s has extra required check %s", source, check.Context)
		case check.IntegrationID == nil:
			out.fail("%s accepts %s from any App, not only App %d", source, check.Context, want.app)
		case *check.IntegrationID != want.app:
			out.fail("%s accepts %s from App %d, not App %d", source, check.Context, *check.IntegrationID, want.app)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(wants)) {
		if !wants[name].required {
			continue
		}
		if !slices.ContainsFunc(checks, func(check requiredCheck) bool { return check.Context == name }) {
			out.fail("%s lacks required check %s", source, name)
		}
	}
	return requiresVerification
}

func readWorkflow(text string) (mapping, error) {
	decoder := yaml.NewDecoder(strings.NewReader(text))
	var doc, next yaml.Node
	if err := decoder.Decode(&doc); err != nil {
		return mapping{}, fmt.Errorf("not YAML: %w", err)
	}
	// GitHub reads one document; this check must not read part of what GitHub would refuse.
	if err := decoder.Decode(&next); !errors.Is(err, io.EOF) {
		if err != nil {
			return mapping{}, fmt.Errorf("not YAML: %w", err)
		}
		return mapping{}, errors.New("it holds more than one YAML document")
	}
	return mappingPairs(&doc)
}

func oneJobCIWorkflow(top mapping) (bool, error) {
	node, found := top.values["jobs"]
	if !found {
		return false, nil
	}
	jobs, err := mappingPairs(node)
	if err != nil {
		return false, fmt.Errorf("its jobs: key %w", err)
	}
	if len(jobs.keys) != 1 || jobs.keys[0].Value != mergebot.CICheck {
		return false, nil
	}
	fields, err := mappingPairs(jobs.values[mergebot.CICheck])
	if err != nil {
		return false, fmt.Errorf("its %s job %w", mergebot.CICheck, err)
	}
	name, named := fields.values["name"]
	return !named || name.Kind == yaml.ScalarNode && name.Value == mergebot.CICheck, nil
}

func workflowTriggers(top mapping) ([]string, error) {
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
