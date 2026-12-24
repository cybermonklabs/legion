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
	"regexp"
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
	dispatchAppID      int64 = 5341305
	ciWorkflowPath           = ".github/workflows/ci.yaml"
)

type cutoverCheck struct {
	app      int64
	required bool
}

var cutoverChecks = map[string]cutoverCheck{
	mergebot.CIOKCheck:                   {app: githubActionsAppID, required: true},
	"pr-title":                           {app: githubActionsAppID, required: true},
	checknames.MergeBotCheck:             {app: legionAppID, required: true},
	checknames.DispatchVerificationCheck: {app: dispatchAppID},
}

var pullRequestCutoverChecks = map[string]cutoverCheck{
	mergebot.CICheck:                     {app: githubActionsAppID, required: true},
	mergebot.PrivateNamesCheck:           {app: githubActionsAppID},
	checknames.MergeBotCheck:             {app: legionAppID},
	checknames.DispatchVerificationCheck: {app: dispatchAppID},
}

func collectRequiredSet(ctx context.Context, c *apiClient, o options, r *requiredSetRecord) error {
	r.Repo = o.repo
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", o.repo, cutoverRulesetID), &r.Ruleset); err != nil {
		return err
	}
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
	var triggers []string
	var triggerConfig map[string]*yaml.Node
	if workflowErr == nil {
		triggers, triggerConfig, workflowErr = workflowTriggers(top)
	}
	var jobs mapping
	if workflowErr == nil {
		jobs, workflowErr = workflowJobs(top)
	}
	hasCIJob := jobs.values[mergebot.CICheck] != nil
	var want map[string]cutoverCheck
	if workflowErr == nil {
		want = cutoverChecks
		if hasCIJob {
			want = pullRequestCutoverChecks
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
	out.summary = append(out.summary, fmt.Sprintf("%s at %s (blob %s) triggers: %s", ciWorkflowPath, r.CIWorkflow.Ref, r.CIWorkflow.SHA, strings.Join(triggers, ", ")))
	if hasCIJob {
		checkPullRequestWorkflow(&out, jobs, triggers, triggerConfig)
	} else if !slices.Contains(triggers, "merge_group") {
		out.fail("%s has no merge_group trigger for the recorded split workflow", ciWorkflowPath)
	}
	return out
}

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
	if err := decoder.Decode(&next); !errors.Is(err, io.EOF) {
		if err != nil {
			return mapping{}, fmt.Errorf("not YAML: %w", err)
		}
		return mapping{}, errors.New("it holds more than one YAML document")
	}
	return mappingPairs(&doc)
}

func workflowJobs(top mapping) (mapping, error) {
	node, found := top.values["jobs"]
	if !found {
		return mapping{}, nil
	}
	jobs, err := mappingPairs(node)
	if err != nil {
		return mapping{}, fmt.Errorf("its jobs: %w", err)
	}
	return jobs, nil
}

func checkPullRequestWorkflow(out *result, jobs mapping, triggers []string, triggerConfig map[string]*yaml.Node) {
	var hasPullRequest, hasPush bool
	for _, event := range triggers {
		switch event {
		case "pull_request":
			hasPullRequest = true
		case "push":
			hasPush = true
			if !pushOnMainOnly(triggerConfig["push"]) {
				out.fail("%s has a push trigger not restricted to main", ciWorkflowPath)
			}
		default:
			out.fail("%s has a %s trigger; the pull-request workflow permits only pull_request and main pushes", ciWorkflowPath, event)
		}
	}
	if !hasPullRequest {
		out.fail("%s has no pull_request trigger", ciWorkflowPath)
	}

	const mainCache = "main-cache"
	if hasPush && jobs.values[mainCache] == nil {
		out.fail("%s has a push trigger but no %s job", ciWorkflowPath, mainCache)
	}
	for _, key := range jobs.keys {
		job := key.Value
		fields, err := mappingPairs(jobs.values[job])
		if err != nil {
			out.unread("%s job %q: %v", ciWorkflowPath, job, err)
			continue
		}
		if fields.values["needs"] != nil {
			out.fail("%s job %q must not depend on other jobs", ciWorkflowPath, job)
		}
		switch job {
		case mergebot.CICheck:
			checkCIJob(out, job, fields, hasPush, triggerConfig["pull_request"])
		case mainCache:
			const condition = "github.event_name == 'push' && github.ref == 'refs/heads/main'"
			if !hasPush || !yamlStringIs(fields.values["if"], condition) {
				out.fail("%s job %q must run only on main push with if: %s", ciWorkflowPath, job, condition)
			}
			if name := fields.values["name"]; name != nil && !yamlStringIs(name, mainCache) {
				out.fail("%s job %q must keep the check name %q", ciWorkflowPath, job, mainCache)
			}
		default:
			out.fail("%s has unexpected job %q; only ci may run on pull_request", ciWorkflowPath, job)
		}
	}
}

const (
	ciPullRequestCondition = "github.event_name == 'pull_request'"
	ciReadyCondition       = ciPullRequestCondition + " && !github.event.pull_request.draft"
	ciReadyName            = "${{ " + ciReadyCondition + " && 'ci' || 'ci (not run)' }}"
)

var defaultPullRequestTypes = []string{"opened", "synchronize", "reopened"}

func checkCIJob(out *result, job string, fields mapping, hasPush bool, pullRequest *yaml.Node) {
	name, condition := fields.values["name"], fields.values["if"]
	draftName := yamlStringIs(name, ciReadyName)
	switch {
	case draftName:
		if !yamlStringIs(condition, ciReadyCondition) {
			out.fail("%s job %q is named %s only for a pull request that is not a draft, so it must run with if: %s", ciWorkflowPath, job, mergebot.CICheck, ciReadyCondition)
		}
	case name != nil && !yamlStringIs(name, mergebot.CICheck):
		out.fail("%s job %q must keep the check name %q", ciWorkflowPath, job, mergebot.CICheck)
	case yamlStringIs(condition, ciReadyCondition):
		out.fail("%s job %q skips a draft under the check name %q, which GitHub reports as a passing check; name it %s", ciWorkflowPath, job, mergebot.CICheck, ciReadyName)
	case yamlStringIs(condition, ciPullRequestCondition), condition == nil && !hasPush:
	case hasPush:
		out.fail("%s job %q must run on every pull request and on no push, with if: %s", ciWorkflowPath, job, ciPullRequestCondition)
	default:
		out.fail("%s job %q must run on every pull request, with no if or with if: %s", ciWorkflowPath, job, ciPullRequestCondition)
	}
	want := slices.Clone(defaultPullRequestTypes)
	if draftName {
		want = append(want, "ready_for_review")
	}
	checkPullRequestTrigger(out, job, pullRequest, want)
}

func checkPullRequestTrigger(out *result, job string, trigger *yaml.Node, want []string) {
	var filters mapping
	if trigger != nil && (trigger.Kind != yaml.ScalarNode || trigger.ShortTag() != "!!null") {
		var err error
		if filters, err = mappingPairs(trigger); err != nil {
			out.unread("%s's pull_request trigger: %v", ciWorkflowPath, err)
			return
		}
	}
	for _, key := range filters.keys {
		switch key.Value {
		case "types", "branches", "branches-ignore":
		case "paths", "paths-ignore":
			out.fail("%s's pull_request trigger has a %s filter, which can keep job %q from running on a pull request into main", ciWorkflowPath, key.Value, job)
		default:
			out.unread("%s's pull_request trigger has the key %q, which this check does not read", ciWorkflowPath, key.Value)
		}
	}
	types, ok := defaultPullRequestTypes, true
	if node := filters.values["types"]; node != nil {
		types, ok = yamlStrings(node)
	}
	var missing []string
	for _, kind := range want {
		if !slices.Contains(types, kind) {
			missing = append(missing, kind)
		}
	}
	switch {
	case !ok:
		out.unread("%s's pull_request trigger: its types are not a string or a list of strings", ciWorkflowPath)
	case len(missing) > 0:
		out.fail("%s job %q must run on the pull_request types %s, but the trigger leaves out %s", ciWorkflowPath, job, strings.Join(want, ", "), strings.Join(missing, ", "))
	}
	checkPullRequestBranches(out, job, filters)
}

func checkPullRequestBranches(out *result, job string, filters mapping) {
	branches, ignore := filters.values["branches"], filters.values["branches-ignore"]
	if branches != nil && ignore != nil {
		out.fail("%s's pull_request trigger has both branches and branches-ignore, which GitHub refuses", ciWorkflowPath)
		return
	}
	key, node := "branches", branches
	if ignore != nil {
		key, node = "branches-ignore", ignore
	}
	if node == nil {
		return
	}
	patterns, ok := yamlStrings(node)
	if !ok {
		out.unread("%s's pull_request trigger: its %s are not a string or a list of strings", ciWorkflowPath, key)
		return
	}
	included := false
	for _, pattern := range patterns {
		negated := key == "branches" && strings.HasPrefix(pattern, "!")
		filter, err := branchFilter(strings.TrimPrefix(pattern, "!"))
		if err != nil || key == "branches-ignore" && strings.HasPrefix(pattern, "!") {
			out.unread("%s's pull_request trigger: its %s pattern %q is not one this check can read", ciWorkflowPath, key, pattern)
			return
		}
		switch {
		case key == "branches-ignore" && (filter.MatchString("main") || filter.MatchString("refs/heads/main")):
			out.fail("%s's pull_request trigger ignores main with the branches-ignore pattern %q, so job %q never runs on a pull request into main", ciWorkflowPath, pattern, job)
		case key == "branches" && filter.MatchString("main"):
			included = !negated
		}
	}
	if key == "branches" && !included {
		out.fail("%s's pull_request trigger's branches leave out main, so job %q never runs on a pull request into main", ciWorkflowPath, job)
	}
}

var filterClass = regexp.MustCompile(`^(?:[A-Za-z0-9](?:-[A-Za-z0-9])?)+$`)

func branchFilter(pattern string) (*regexp.Regexp, error) {
	var re strings.Builder
	re.WriteString(`^`)
	runes := []rune(pattern)
	for i := 0; i < len(runes); i++ {
		switch r := runes[i]; r {
		case '\\':
			if i++; i == len(runes) {
				return nil, errors.New("it ends in an escape")
			}
			re.WriteString(regexp.QuoteMeta(string(runes[i])))
		case '*':
			if i+1 < len(runes) && runes[i+1] == '*' {
				re.WriteString(`.*`)
				i++
			} else {
				re.WriteString(`[^/]*`)
			}
		case '?', '+':
			if i == 0 {
				return nil, errors.New("it repeats nothing")
			}
			re.WriteRune(r)
		case '[':
			end := slices.Index(runes[i:], ']')
			if end < 0 || !filterClass.MatchString(string(runes[i+1:i+end])) {
				return nil, errors.New("it has a bracket this check cannot read")
			}
			re.WriteString(string(runes[i : i+end+1]))
			i += end
		default:
			re.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	re.WriteString(`$`)
	return regexp.Compile(re.String())
}

func yamlStrings(node *yaml.Node) ([]string, bool) {
	if node.Kind == yaml.ScalarNode && node.ShortTag() == "!!str" {
		return []string{node.Value}, true
	}
	if node.Kind != yaml.SequenceNode {
		return nil, false
	}
	values := make([]string, 0, len(node.Content))
	for _, item := range node.Content {
		if item = resolved(item); item.Kind != yaml.ScalarNode || item.ShortTag() != "!!str" {
			return nil, false
		}
		values = append(values, item.Value)
	}
	return values, true
}

func pushOnMainOnly(push *yaml.Node) bool {
	if push == nil {
		return false
	}
	filters, err := mappingPairs(push)
	if err != nil || len(filters.keys) != 1 {
		return false
	}
	branches := filters.values["branches"]
	return branches != nil && branches.Kind == yaml.SequenceNode && len(branches.Content) == 1 &&
		yamlStringIs(resolved(branches.Content[0]), "main")
}

func yamlStringIs(node *yaml.Node, want string) bool {
	return node != nil && node.Kind == yaml.ScalarNode && node.ShortTag() == "!!str" && node.Value == want
}

func workflowTriggers(top mapping) (triggers []string, config map[string]*yaml.Node, err error) {
	on, found := top.values["on"]
	if !found {
		return nil, nil, errors.New("it has no on: key")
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
			return nil, nil, fmt.Errorf("its on: key %w", err)
		}
		events = pairs.keys
		config = pairs.values
	}
	if len(events) == 0 {
		return nil, nil, errors.New("its on: key names no event")
	}
	triggers = make([]string, 0, len(events))
	for _, event := range events {
		event = resolved(event)
		if event.Kind != yaml.ScalarNode || event.ShortTag() != "!!str" || strings.TrimSpace(event.Value) == "" {
			return nil, nil, errors.New("its on: key names an event that is not a non-empty string")
		}
		if event.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			return nil, nil, errors.New("its on: key names an event as a block scalar")
		}
		triggers = append(triggers, event.Value)
	}
	return triggers, config, nil
}

type mapping struct {
	keys   []*yaml.Node
	values map[string]*yaml.Node
}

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

func resolved(node *yaml.Node) *yaml.Node {
	switch {
	case node.Kind == yaml.AliasNode:
		return node.Alias
	case node.Kind == yaml.DocumentNode && len(node.Content) == 1:
		return node.Content[0]
	}
	return node
}
