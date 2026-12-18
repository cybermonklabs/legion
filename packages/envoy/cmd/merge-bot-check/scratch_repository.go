package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// The guard every check that writes to a scratch repository runs before its first write: the
// repository is the one it names, not cybermonklabs/legion, with its default branch main and an
// active ruleset set as the check needs. scratchMergeQueueRuleset reads a ruleset with a merge queue,
// for the handover; scratchNoQueueRuleset reads one without, for the no-queue route. github-groups
// uses the guard, and so does every later check that writes to a scratch repository; none keeps its
// own copy.

// The production repository, by the name and the id GitHub answers for it.
const (
	productionRepo   = "cybermonklabs/legion"
	productionRepoID = 1146927990
)

// guardScratchRepository refuses, before any write, a repository GitHub answers as
// cybermonklabs/legion, by full name or by id, or as any name but repo: a renamed or moved
// repository's old name resolves to its new one, sjawhar/legion to cybermonklabs/legion. It also
// refuses a default branch other than main, and makes c refuse to follow GitHub's redirect of any
// write, since a 307 re-sends the write, token and body, to the repository the old name now names.
func (c *apiClient) guardScratchRepository(ctx context.Context, repo string) error {
	c.refuseWriteRedirects()
	if strings.EqualFold(repo, productionRepo) {
		return fmt.Errorf("%s is the production repository: name a scratch repository", repo)
	}
	var meta struct {
		ID            int64  `json:"id"`
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.get(ctx, "/repos/"+repo, &meta); err != nil {
		return err
	}
	switch {
	case meta.ID == productionRepoID || strings.EqualFold(meta.FullName, productionRepo):
		return fmt.Errorf("%s is cybermonklabs/legion on GitHub (%s, id %d): the production repository is refused", repo, meta.FullName, meta.ID)
	case meta.ID == 0 || meta.FullName == "":
		return fmt.Errorf("GitHub answered %s with no full name or id", repo)
	case !strings.EqualFold(meta.FullName, repo):
		return fmt.Errorf("GitHub answers %s as %s: name the scratch repository as GitHub does", repo, meta.FullName)
	case meta.DefaultBranch != "main":
		return fmt.Errorf("scratch repository default branch must be main, not %q", meta.DefaultBranch)
	}
	return nil
}

// errWriteRedirect is the refusal of a write GitHub redirects.
var errWriteRedirect = errors.New("refusing GitHub's redirect of a write")

// refuseWriteRedirects makes c follow a redirect only of a read. Go's client re-sends a 307 or 308
// with the same method, body and token, so a write GitHub redirects would land where the redirect
// points.
func (c *apiClient) refuseWriteRedirects() {
	client := http.Client{}
	if c.http != nil {
		client = *c.http
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if method := via[0].Method; method != http.MethodGet && method != http.MethodHead {
			return fmt.Errorf("%w: %s %s to %s", errWriteRedirect, method, via[0].URL.Path, req.URL.Path)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	c.http = &client
}

// scratchMergeQueueRuleset reads the scratch repository's one merge-queue ruleset, refused unless it
// is active and check passes it. It answers what it found, also with an error, so a record keeps it.
func (c *apiClient) scratchMergeQueueRuleset(ctx context.Context, repo string, check func(ruleset) result) (ruleset, error) {
	var found ruleset
	summaries, err := pageList[struct {
		ID int64 `json:"id"`
	}](ctx, c, "/repos/"+repo+"/rulesets", "")
	if err != nil {
		return found, err
	}
	for _, summary := range summaries {
		var rules ruleset
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", repo, summary.ID), &rules); err != nil {
			return found, err
		}
		for _, rule := range rules.Rules {
			if rule.Type != "merge_queue" {
				continue
			}
			if found.ID != 0 {
				return found, fmt.Errorf("scratch repository has multiple merge queue rulesets")
			}
			found = rules
			var settings result
			checkScratchEnforcement(rules, &settings)
			more := check(rules)
			settings.unknown = append(settings.unknown, more.unknown...)
			settings.failures = append(settings.failures, more.failures...)
			if len(settings.unknown) > 0 || len(settings.failures) > 0 {
				return found, fmt.Errorf("scratch merge queue: %s", strings.Join(append(settings.unknown, settings.failures...), "; "))
			}
		}
	}
	if found.ID == 0 {
		return found, fmt.Errorf("scratch repository has no merge queue ruleset")
	}
	return found, nil
}

// scratchNoQueueRuleset reads the scratch repository's one ruleset that requires merge-bot, refused
// unless it is active and check passes it, and refuses a merge_queue rule in any of the repository's
// rulesets, since a queue there would still apply to main. It answers what it found, also with an
// error, so a record keeps it.
func (c *apiClient) scratchNoQueueRuleset(ctx context.Context, repo string, check func(ruleset) result) (ruleset, error) {
	var found ruleset
	summaries, err := pageList[struct {
		ID int64 `json:"id"`
	}](ctx, c, "/repos/"+repo+"/rulesets", "")
	if err != nil {
		return found, err
	}
	var queues []string
	for _, summary := range summaries {
		var rules ruleset
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", repo, summary.ID), &rules); err != nil {
			return found, err
		}
		if requiresMergeBot(rules) {
			if found.ID != 0 {
				return found, fmt.Errorf("rulesets %d and %d both require merge-bot", found.ID, rules.ID)
			}
			found = rules
		} else if rulesetHolds(rules, "merge_queue") {
			queues = append(queues, fmt.Sprintf("ruleset %d holds a merge_queue rule", rules.ID))
		}
	}
	if found.ID == 0 {
		return found, fmt.Errorf("no ruleset requires merge-bot in %s", repo)
	}
	var out result
	checkScratchEnforcement(found, &out)
	more := check(found)
	out.unknown = append(out.unknown, more.unknown...)
	out.failures = append(out.failures, more.failures...)
	if problems := append(append(queues, out.unknown...), out.failures...); len(problems) > 0 {
		return found, fmt.Errorf("scratch ruleset: %s", strings.Join(problems, "; "))
	}
	return found, nil
}

// requiresMergeBot is whether a ruleset requires the merge-bot check from any App.
func requiresMergeBot(r ruleset) bool {
	for _, rule := range r.Rules {
		if slices.ContainsFunc(rule.Parameters.RequiredChecks, func(check requiredCheck) bool { return check.Context == "merge-bot" }) {
			return true
		}
	}
	return false
}

// rulesetHolds is whether a ruleset holds a rule of typ.
func rulesetHolds(r ruleset, typ string) bool {
	for _, rule := range r.Rules {
		if rule.Type == typ {
			return true
		}
	}
	return false
}

// rulesetRequiredChecks is every check a ruleset's required_status_checks rules require, in order.
func rulesetRequiredChecks(r ruleset) []requiredCheck {
	var checks []requiredCheck
	for _, rule := range r.Rules {
		if rule.Type == "required_status_checks" {
			checks = append(checks, rule.Parameters.RequiredChecks...)
		}
	}
	return checks
}

// checkNoQueueRuleset checks a scratch ruleset against the no-queue route's rules (c-github-groups):
// required_linear_history, squash as the one merge method, no merge_queue rule, and merge-bot
// required from App 5341240 alone. A merge-method list it cannot read is UNKNOWN.
func checkNoQueueRuleset(r ruleset) result {
	var out result
	if r.ID == 0 || len(r.Rules) == 0 {
		out.unread("scratch ruleset enumerated no rules")
		return out
	}
	linear, pullRules, mergeBot := false, 0, 0
	for _, rule := range r.Rules {
		switch rule.Type {
		case "merge_queue":
			out.fail("scratch ruleset %d holds a merge_queue rule", r.ID)
		case "required_linear_history":
			linear = true
		case "required_status_checks":
			if rule.Parameters.StrictRequiredStatusChecksPolicy {
				out.fail("scratch ruleset %d: strict_required_status_checks_policy is true, so GitHub refuses each member after main moves", r.ID)
			}
		case "pull_request":
			pullRules++
			switch methods := rule.Parameters.AllowedMergeMethods; {
			case len(methods) == 0:
				out.unread("scratch ruleset %d's pull_request rule records no allowed merge methods", r.ID)
			case !slices.Equal(methods, []string{"squash"}):
				out.fail("scratch ruleset %d's allowed merge methods are %v, not squash alone", r.ID, methods)
			}
		}
		for _, check := range rule.Parameters.RequiredChecks {
			if check.Context != "merge-bot" {
				continue
			}
			mergeBot++
			switch {
			case check.IntegrationID == nil:
				out.fail("scratch ruleset %d: merge-bot is required from any App, not App %d alone", r.ID, queueWriterAppID)
			case *check.IntegrationID != queueWriterAppID:
				out.fail("scratch ruleset %d: merge-bot is required from App %d, not App %d", r.ID, *check.IntegrationID, queueWriterAppID)
			}
		}
	}
	if !linear {
		out.fail("scratch ruleset %d holds no required_linear_history rule", r.ID)
	}
	if pullRules == 0 {
		out.fail("scratch ruleset %d holds no pull_request rule, so its merge methods are not squash alone", r.ID)
	}
	if mergeBot == 0 {
		out.fail("scratch ruleset %d does not require merge-bot", r.ID)
	}
	return out
}

// scratchNoQueueMain reads, with the bot's token, what the no-queue ruleset id holds main to:
// current_user_can_bypass on the ruleset, and every active rule GitHub applies to main, at any
// level, each with the ruleset it comes from. A ruleset that targets another branch, or a tag,
// shows its rules there and in none of main's. It answers what it read, also with an error.
func (c *apiClient) scratchNoQueueMain(ctx context.Context, repo string, id int64) (string, *[]branchRule, error) {
	var found struct {
		CurrentUserCanBypass string `json:"current_user_can_bypass"`
	}
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", repo, id), &found); err != nil {
		return "", nil, err
	}
	rules, err := pageList[branchRule](ctx, c, "/repos/"+repo+"/rules/branches/main", "")
	if err != nil {
		return found.CurrentUserCanBypass, nil, err
	}
	if rules == nil {
		rules = []branchRule{}
	}
	return found.CurrentUserCanBypass, &rules, nil
}

// checkNoQueueMain judges what scratchNoQueueMain read, before any write and again on replay. The
// bot's token must read current_user_can_bypass "never": a token that may bypass merges past every
// rule, so a run would measure nothing GitHub enforced. The rules GitHub applies to main must hold,
// from ruleset id, required_linear_history, a pull_request rule with squash alone and merge-bot
// required from App 5341240, and no merge_queue rule from any ruleset. Anything else is UNKNOWN:
// the run would measure rules that main does not have.
func checkNoQueueMain(id int64, bypass string, rules *[]branchRule) result {
	var out result
	if bypass != "never" {
		out.unread("the bot's token reads current_user_can_bypass %q on ruleset %d, not \"never\", so GitHub may enforce none of its rules on the bot", bypass, id)
	}
	if rules == nil {
		out.unread("the rules GitHub applies to main are unread")
		return out
	}
	linear, squash, mergeBot := false, false, false
	for _, rule := range *rules {
		if rule.Type == "merge_queue" {
			out.unread("ruleset %d applies a merge_queue rule to main", rule.RulesetID)
		}
		if rule.RulesetID != id {
			continue
		}
		switch rule.Type {
		case "required_linear_history":
			linear = true
		case "pull_request":
			squash = squash || slices.Equal(rule.Parameters.AllowedMergeMethods, []string{"squash"})
		case "required_status_checks":
			mergeBot = mergeBot || slices.ContainsFunc(rule.Parameters.RequiredChecks, func(check requiredCheck) bool {
				return check.Context == "merge-bot" && check.IntegrationID != nil && *check.IntegrationID == queueWriterAppID
			})
		}
	}
	var missing []string
	if !linear {
		missing = append(missing, "required_linear_history")
	}
	if !squash {
		missing = append(missing, "a pull_request rule with squash alone")
	}
	if !mergeBot {
		missing = append(missing, fmt.Sprintf("merge-bot required from App %d", queueWriterAppID))
	}
	if len(missing) > 0 {
		out.unread("ruleset %d does not apply to main as the route needs: the rules GitHub applies to main hold no %s from it", id, strings.Join(missing, ", "))
	}
	return out
}

// scratchNoQueueRules reads the no-queue ruleset (scratchNoQueueRuleset, judged by
// checkNoQueueRuleset) and what it holds main to (scratchNoQueueMain), and refuses rules that do not
// hold main as the route needs (checkNoQueueMain). It answers what it read, also with an error.
func (c *apiClient) scratchNoQueueRules(ctx context.Context, repo string) (ruleset, string, *[]branchRule, error) {
	found, err := c.scratchNoQueueRuleset(ctx, repo, checkNoQueueRuleset)
	if err != nil {
		return found, "", nil, err
	}
	bypass, rules, err := c.scratchNoQueueMain(ctx, repo, found.ID)
	if err != nil {
		return found, bypass, rules, err
	}
	if held := checkNoQueueMain(found.ID, bypass, rules); len(held.unknown) > 0 {
		return found, bypass, rules, fmt.Errorf("scratch ruleset on main: %s", strings.Join(held.unknown, "; "))
	}
	return found, bypass, rules, nil
}

// checkScratchEnforcement reads a recorded scratch ruleset's enforcement: a disabled or evaluate-only
// ruleset requires none of its checks, so a measurement under it proves nothing, and one that
// records none cannot be read.
func checkScratchEnforcement(r ruleset, out *result) {
	switch r.Enforcement {
	case "active":
	case "":
		out.unread("scratch ruleset %d records no enforcement", r.ID)
	default:
		out.unread("scratch ruleset %d enforcement is %s, not active, so GitHub requires none of its checks", r.ID, r.Enforcement)
	}
}

// mainHead answers the scratch repository's main head commit and its tree.
func (c *apiClient) mainHead(ctx context.Context, repo string) (string, string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.get(ctx, "/repos/"+repo+"/git/ref/heads/main", &ref); err != nil {
		return "", "", err
	}
	tree, err := c.tree(ctx, repo, ref.Object.SHA)
	return ref.Object.SHA, tree, err
}
