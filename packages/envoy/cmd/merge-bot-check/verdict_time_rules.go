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

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// dayRuleset is a ruleset of the repository with the versions of it that a day needs: the one in
// force when the day began and each one written during the day. The rules GitHub answers for main
// today are no reading of a past day, so a ruleset written after the day began is read from its
// history, and one last written before is read as it stands.
type dayRuleset struct {
	ID         int64            `json:"id"`
	SourceType string           `json:"source_type"`
	Source     string           `json:"source"`
	CreatedAt  time.Time        `json:"created_at"`
	UpdatedAt  time.Time        `json:"updated_at"`
	Versions   []rulesetVersion `json:"versions"`
}

// rulesetVersion is one version of a ruleset: when it was written, and the ruleset as it then
// stood.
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
	RefName            *nameCondition  `json:"ref_name,omitempty"`
	RepositoryName     *nameCondition  `json:"repository_name,omitempty"`
	RepositoryID       json.RawMessage `json:"repository_id,omitempty"`
	RepositoryProperty json.RawMessage `json:"repository_property,omitempty"`
}

type nameCondition struct {
	Include []string `json:"include"`
	Exclude []string `json:"exclude"`
}

// dayRulesets reads each branch ruleset GitHub lists for the repository, its own and those it
// takes from its organization, with the versions of it that the day needs. A ruleset last written
// at or before the day began is read as it stands, its one version that day, through the
// repository's own endpoint, which answers an organization's ruleset that applies to it without
// the organization's administration. Only a ruleset written later needs its history, which GitHub
// keeps for 180 days and gives only to a token that can read the administration of the
// ruleset's source. A ruleset deleted since the day, or an organization's ruleset that no longer
// applies to the repository, is in no list, so the check cannot see it.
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
		// GitHub's list makes updated_at optional; a ruleset listed without it is read from its
		// history, since nothing says it stood unchanged through the day.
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

// historyPath is the path of the ruleset's history. A repository's ruleset and an organization's
// each have one; GitHub gives a repository no history of an enterprise's ruleset.
func (rs dayRuleset) historyPath(repo string) (string, error) {
	switch rs.SourceType {
	case "Repository":
		return fmt.Sprintf("/repos/%s/rulesets/%d/history", repo, rs.ID), nil
	case "Organization":
		return fmt.Sprintf("/orgs/%s/rulesets/%d/history", url.PathEscape(rs.Source), rs.ID), nil
	}
	return "", fmt.Errorf("ruleset %d is of %s %q, whose history GitHub gives no repository", rs.ID, rs.SourceType, rs.Source)
}

// neededVersions are the versions of history that a day needs, oldest first: the last one written
// at or before the day began, which was in force then, and each one written during the day.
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

// versionAt is the version in force at t, the last one written at or before it, or nil where the
// record holds none, as for a ruleset made after t.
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

// requiredAt is the checks that main's rules required at t: the required status checks of each
// ruleset's version in force then, where that version enforced its rules on main. It reads no
// version that rulesetFaults names, since the check reads no day that has one.
func (r *verdictTimeRecord) requiredAt(t time.Time) requiredSet {
	var required requiredSet
	for _, rs := range r.Rulesets {
		if v := rs.versionAt(t); v != nil && v.State != nil {
			if on, err := v.State.onMain(r.Repo); err == nil && on {
				required = append(required, requiredChecks(v.State.Rules)...)
			}
		}
	}
	return required
}

// rulesetFaults names what keeps the record from saying which checks main's rules required during
// the day: a ruleset that stood when the day began with no version in force then, a version with
// no state, and a version whose conditions the check cannot apply.
func (r *verdictTimeRecord) rulesetFaults(day time.Time) []string {
	var faults []string
	for _, rs := range r.Rulesets {
		if !rs.CreatedAt.After(day) && rs.versionAt(day) == nil {
			faults = append(faults, fmt.Sprintf("ruleset %d stood when %s began, and the record holds no version of it in force then", rs.ID, r.Day))
		}
		for _, v := range rs.Versions {
			if v.State == nil {
				faults = append(faults, fmt.Sprintf("ruleset %d version %d holds no state", rs.ID, v.VersionID))
			} else if _, err := v.State.onMain(r.Repo); err != nil {
				faults = append(faults, fmt.Sprintf("ruleset %d version %d: %v", rs.ID, v.VersionID, err))
			}
		}
	}
	return faults
}

// onMain is whether the ruleset, as this state stands, enforces its rules on main of repo: it is
// active, it targets branches, its ref names take in main, and an organization's ruleset's
// repository names take in repo. A ruleset with no ref name condition targets no branch. The
// check reads main as the default branch, as merge-bot-check does throughout.
func (s rulesetState) onMain(repo string) (bool, error) {
	if present(s.Conditions.RepositoryID) || present(s.Conditions.RepositoryProperty) {
		return false, errors.New("its conditions name repository ids or properties, which the check cannot apply")
	}
	if s.Conditions.RepositoryName != nil {
		_, name, _ := strings.Cut(repo, "/")
		in, err := s.Conditions.RepositoryName.takes(name, name)
		if err != nil || !in {
			return false, err
		}
	}
	if s.Conditions.RefName == nil {
		return false, nil
	}
	in, err := s.Conditions.RefName.takes("refs/heads/main", "~DEFAULT_BRANCH")
	return in && s.Enforcement == "active" && (s.Target == "" || s.Target == "branch"), err
}

func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

// takes is whether the condition takes in name: an include pattern matches it and no exclude
// pattern does. ~ALL matches every name, and alias, such as ~DEFAULT_BRANCH, matches name.
func (c nameCondition) takes(name, alias string) (bool, error) {
	match := func(patterns []string) (bool, error) {
		for _, p := range patterns {
			if p == "~ALL" || p == alias {
				return true, nil
			}
			// GitHub reads ** across path segments, which path.Match cannot.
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

// requiredSet is the checks the branch's rules require, each from its integration, or from any App
// where the rule names none.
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

// holds is whether run is of a required check that is a fact of a verdict. The merge window's
// checks and the merge bot's own merge-bot are not: Dispatch's journal leaves them out by
// mergewindow.IsMergeOutputRun under the Apps the rules take each check from alone, and holds
// asks the same predicate under the same pins, so merge-bot from an App other than the bot's own
// that the rules take it from holds.
func (required requiredSet) holds(run verdictCheckRun) bool {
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
	return in && !mergewindow.IsMergeOutputRun(run.Name, run.App.ID, pins)
}
