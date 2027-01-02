package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/checknames"
)

type dayRuleset struct {
	ID         int64            `json:"id"`
	SourceType string           `json:"source_type"`
	Source     string           `json:"source"`
	CreatedAt  time.Time        `json:"created_at"`
	UpdatedAt  time.Time        `json:"updated_at"`
	Versions   []rulesetVersion `json:"versions"`
}

type rulesetVersion struct {
	VersionID int64         `json:"version_id"`
	UpdatedAt time.Time     `json:"updated_at"`
	State     *rulesetState `json:"state,omitempty"`
}

type rulesetState struct {
	Target      string            `json:"target"`
	Enforcement string            `json:"enforcement"`
	Conditions  rulesetConditions `json:"conditions"`
	Rules       []branchRule      `json:"rules"`
}

type rulesetConditions struct {
	RefName            *githubapp.RulesetRefNameCondition `json:"ref_name,omitempty"`
	RepositoryName     *repositoryNameCondition           `json:"repository_name,omitempty"`
	RepositoryID       json.RawMessage                    `json:"repository_id,omitempty"`
	RepositoryProperty json.RawMessage                    `json:"repository_property,omitempty"`
}

type repositoryNameCondition struct {
	Include []string `json:"include"`
	Exclude []string `json:"exclude"`
}

func (c *apiClient) dayRulesets(ctx context.Context, repo string, day, end time.Time) ([]dayRuleset, error) {
	listed, err := pageList[dayRuleset](ctx, c, "/repos/"+repo+"/rulesets?includes_parents=true&targets=branch", "")
	if err != nil {
		return nil, err
	}
	rulesets := []dayRuleset{}
	for _, rs := range listed {
		history, err := rs.historyPath(repo)
		if err != nil {
			return nil, err
		}
		if !rs.UpdatedAt.IsZero() && !rs.UpdatedAt.After(day) {
			var state rulesetState
			if err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d?includes_parents=true", repo, rs.ID), &state); err != nil {
				return nil, err
			}
			rs.Versions = []rulesetVersion{{UpdatedAt: rs.UpdatedAt, State: &state}}
			rulesets = append(rulesets, rs)
			continue
		}
		versions, err := pageList[rulesetVersion](ctx, c, history, "")
		if err != nil {
			return nil, err
		}
		rs.Versions = []rulesetVersion{}
		for _, v := range neededVersions(versions, day, end) {
			if err := c.get(ctx, fmt.Sprintf("%s/%d", history, v.VersionID), &v); err != nil {
				return nil, err
			}
			rs.Versions = append(rs.Versions, v)
		}
		rulesets = append(rulesets, rs)
	}
	return rulesets, nil
}

func (rs dayRuleset) historyPath(repo string) (string, error) {
	switch rs.SourceType {
	case "Repository":
		return fmt.Sprintf("/repos/%s/rulesets/%d/history", repo, rs.ID), nil
	case "Organization":
		return fmt.Sprintf("/orgs/%s/rulesets/%d/history", url.PathEscape(rs.Source), rs.ID), nil
	}
	return "", fmt.Errorf("ruleset %d is of %s %q, whose history GitHub gives no repository", rs.ID, rs.SourceType, rs.Source)
}

func neededVersions(history []rulesetVersion, day, end time.Time) []rulesetVersion {
	slices.SortFunc(history, func(a, b rulesetVersion) int { return a.UpdatedAt.Compare(b.UpdatedAt) })
	var needed []rulesetVersion
	for i, v := range history {
		inForce := !v.UpdatedAt.After(day) && (i+1 == len(history) || history[i+1].UpdatedAt.After(day))
		if inForce || within(v.UpdatedAt, day, end) {
			needed = append(needed, v)
		}
	}
	return needed
}

func (rs dayRuleset) versionAt(t time.Time) *rulesetVersion {
	var at *rulesetVersion
	for i := range rs.Versions {
		v := &rs.Versions[i]
		if !v.UpdatedAt.After(t) && (at == nil || !v.UpdatedAt.Before(at.UpdatedAt)) {
			at = v
		}
	}
	return at
}

func (r *verdictTimeRecord) requiredAt(t time.Time) requiredSet {
	var required requiredSet
	for _, rs := range r.Rulesets {
		if v := rs.versionAt(t); v != nil && v.State != nil {
			if on, err := v.State.onBranch(r.Repo, r.Branch); err == nil && on {
				required = append(required, requiredChecks(v.State.Rules)...)
			}
		}
	}
	return required
}

// verdictFact reports whether run is a fact of a verdict: a check the branch's rules required
// when it completed, and not an output of the merge window or of the bot's App.
func (r *verdictTimeRecord) verdictFact(run verdictCheckRun) bool {
	return r.requiredAt(run.CompletedAt).holds(run, r.MergeBotAppID)
}

// mergeBotApp is the App that posts the bot check. A record that holds none takes it from the
// branch's rules on the day (the version in force when the day began, and each version made
// within it): the one App they take merge-bot from. Rules that take merge-bot from no App leave
// it 0, so no merge-bot run is the bot's own. Rules that take it from two Apps or more leave the
// bot's runs unknown, so which runs are facts of a verdict cannot be read.
func (r *verdictTimeRecord) mergeBotApp(day, end time.Time) (int64, error) {
	if r.MergeBotAppID != 0 {
		return r.MergeBotAppID, nil
	}
	var apps []int64
	for _, rs := range r.Rulesets {
		start := rs.versionAt(day)
		for i := range rs.Versions {
			v := &rs.Versions[i]
			if v.State == nil || v != start && !within(v.UpdatedAt, day, end) {
				continue
			}
			if on, err := v.State.onBranch(r.Repo, r.Branch); err != nil || !on {
				continue
			}
			for _, check := range requiredChecks(v.State.Rules) {
				if check.Context == checknames.MergeBotCheck && check.IntegrationID != nil && !slices.Contains(apps, *check.IntegrationID) {
					apps = append(apps, *check.IntegrationID)
				}
			}
		}
	}
	switch len(apps) {
	case 0:
		return 0, nil
	case 1:
		return apps[0], nil
	}
	slices.Sort(apps)
	return 0, fmt.Errorf("the rules of %s on %s take %s from Apps %v, so which App posts the bot check is not known: --merge-bot-app-id names it",
		r.Branch, r.Day, checknames.MergeBotCheck, apps)
}

func (r *verdictTimeRecord) rulesetFaults(day time.Time) []string {
	var faults []string
	for _, rs := range r.Rulesets {
		if !rs.CreatedAt.After(day) && rs.versionAt(day) == nil {
			faults = append(faults, fmt.Sprintf("ruleset %d stood when %s began, and the record holds no version of it in force then", rs.ID, r.Day))
		}
		for _, v := range rs.Versions {
			if v.State == nil {
				faults = append(faults, fmt.Sprintf("ruleset %d version %d holds no state", rs.ID, v.VersionID))
			} else if _, err := v.State.onBranch(r.Repo, r.Branch); err != nil {
				faults = append(faults, fmt.Sprintf("ruleset %d version %d: %v", rs.ID, v.VersionID, err))
			}
		}
	}
	return faults
}

// onBranch reports whether the ruleset applies to branch of repo. A ruleset that selects
// ~DEFAULT_BRANCH applies, so branch must be the repository's default when the rules were read.
func (s rulesetState) onBranch(repo, branch string) (bool, error) {
	if present(s.Conditions.RepositoryID) || present(s.Conditions.RepositoryProperty) {
		return false, errors.New("its conditions name repository ids or properties, which the check cannot apply")
	}
	if s.Conditions.RepositoryName != nil {
		_, name, _ := strings.Cut(repo, "/")
		in, err := s.Conditions.RepositoryName.matches(name)
		if err != nil || !in {
			return false, err
		}
	}
	if s.Conditions.RefName == nil {
		return false, nil
	}
	in, err := s.Conditions.RefName.MatchesBranch(branch, true)
	return in && s.Enforcement == "active" && (s.Target == "" || s.Target == "branch"), err
}

func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

func (c repositoryNameCondition) matches(name string) (bool, error) {
	match := func(patterns []string) (bool, error) {
		for _, p := range patterns {
			if p == "~ALL" || p == name {
				return true, nil
			}
			ok, err := path.Match(p, name)
			if err != nil || strings.Contains(p, "**") {
				return false, fmt.Errorf("its pattern %q is one the check cannot read", p)
			}
			if ok {
				return true, nil
			}
		}
		return false, nil
	}
	in, err := match(c.Include)
	if err != nil || !in {
		return false, err
	}
	out, err := match(c.Exclude)
	return !out, err
}

type requiredSet []requiredCheck

func requiredChecks(rules []branchRule) requiredSet {
	var required requiredSet
	for _, rule := range rules {
		if rule.Type == "required_status_checks" {
			required = append(required, rule.Parameters.RequiredChecks...)
		}
	}
	return required
}

// holds reports whether run is a required check that Dispatch's journal treats as a fact of a
// verdict. The journal leaves out the merge-output checks (mergewindow.IsMergeOutputRun), and
// takes merge-bot only from an App the rules take it from that is not the bot's own. That
// function compares against a bot App of its own, so holds reads the same rule with botApp.
func (required requiredSet) holds(run verdictCheckRun, botApp int64) bool {
	var pins []int64
	in := false
	for _, check := range required {
		if check.Context != run.Name {
			continue
		}
		if check.IntegrationID != nil {
			pins = append(pins, *check.IntegrationID)
		}
		in = in || check.IntegrationID == nil || *check.IntegrationID == run.App.ID
	}
	if !in {
		return false
	}
	if run.Name == checknames.MergeBotCheck {
		return run.App.ID != botApp && slices.Contains(pins, run.App.ID)
	}
	return !mergewindow.IsMergeOutputCheck(run.Name)
}
