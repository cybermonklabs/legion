package recon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
)

// Condition is a ruleset condition; Target is ref_name, repository_name or
// repository_id. Parameters retains the distinction between absent and empty.
type Condition struct {
	ID         int64           `json:"id"`
	Target     string          `json:"target"`
	Parameters json.RawMessage `json:"parameters"`
}

// Rule is a ruleset rule. Required-check rules hold required_status_checks in
// Parameters, with context and integration_id for each check.
type Rule struct {
	ID         int64           `json:"id"`
	Type       string          `json:"type"`
	Parameters json.RawMessage `json:"parameters"`
}

// Ruleset is one complete collection-time ruleset, including inherited ones.
// SourceType is Repository or Organization, never inferred from a ruleset name.
type Ruleset struct {
	ID          int64
	Name        string
	SourceType  string
	Enforcement string
	Conditions  []Condition
	Rules       []Rule
}

// RequiredChecksInput holds complete rulesets and classic branch protection.
// A nil ClassicContexts means that the branch has no classic required checks.
type RequiredChecksInput struct {
	Repository      string
	RepositoryID    int64
	Branch          string
	DefaultBranch   string
	From            time.Time
	To              time.Time
	Rulesets        []Ruleset
	ClassicContexts []string
	Audit           []AuditEntry
}

// RequiredChecksAt holds until the next step, or To of the reconstruction.
// Unread steps have Read false and no Contexts; their reasons are in Unread.
type RequiredChecksAt struct {
	From     time.Time
	Contexts []string
	Read     bool
}

// RequiredChecksResult partitions the span into read steps and named unread spans.
type RequiredChecksResult struct {
	Steps  []RequiredChecksAt
	Unread []UnreadSpan
}

type checksState struct {
	input   RequiredChecksInput
	sets    map[int64]Ruleset
	classic []string
	why     string
}

type checksChunk struct {
	from     time.Time
	to       time.Time
	contexts []string
	why      string
}

// RequiredChecks rebuilds a branch's required contexts, never applying today's
// ruleset to a past moment whose existence or applicability cannot be rebuilt.
func RequiredChecks(in RequiredChecksInput) (RequiredChecksResult, error) {
	entries, err := orderedAudit(in.From, in.To, in.Audit)
	if err != nil {
		return RequiredChecksResult{}, err
	}
	if owner, name, ok := strings.Cut(in.Repository, "/"); !ok || owner == "" || name == "" || in.Branch == "" {
		return RequiredChecksResult{}, errors.New("required checks need an owner/name repository and branch")
	}
	s := checksState{input: in, sets: make(map[int64]Ruleset), classic: slices.Clone(in.ClassicContexts)}
	for _, set := range in.Rulesets {
		if set.ID == 0 {
			return RequiredChecksResult{}, fmt.Errorf("ruleset %q has no id", set.Name)
		}
		if _, exists := s.sets[set.ID]; exists {
			return RequiredChecksResult{}, fmt.Errorf("duplicate ruleset id %d", set.ID)
		}
		set.Conditions = slices.Clone(set.Conditions)
		set.Rules = slices.Clone(set.Rules)
		s.sets[set.ID] = set
	}
	var chunks []checksChunk
	end := in.To
	for i := len(entries) - 1; i >= 0; {
		at := entries[i].At
		if at.Before(end) {
			contexts, why := s.read()
			chunks = append(chunks, checksChunk{at, end, contexts, why})
		}
		for i >= 0 && entries[i].At.Equal(at) {
			s.undo(entries[i])
			i--
		}
		end = at
	}
	if in.From.Before(end) {
		contexts, why := s.read()
		chunks = append(chunks, checksChunk{in.From, end, contexts, why})
	}
	var result RequiredChecksResult
	for i := len(chunks) - 1; i >= 0; i-- {
		chunk := chunks[i]
		read := chunk.why == ""
		if n := len(result.Steps); n == 0 || result.Steps[n-1].Read != read || !slices.Equal(result.Steps[n-1].Contexts, chunk.contexts) {
			result.Steps = append(result.Steps, RequiredChecksAt{From: chunk.from, Contexts: chunk.contexts, Read: read})
		}
		if !read {
			n := len(result.Unread)
			if n > 0 && result.Unread[n-1].Why == chunk.why && result.Unread[n-1].To.Equal(chunk.from) {
				result.Unread[n-1].To = chunk.to
			} else {
				result.Unread = append(result.Unread, UnreadSpan{Subject: in.Branch, From: chunk.from, To: chunk.to, Why: chunk.why})
			}
		}
	}
	return result, nil
}

func (s *checksState) read() ([]string, string) {
	if s.why != "" {
		return nil, s.why
	}
	if slices.Contains(s.classic, "") {
		return nil, "classic protection has an empty context"
	}
	contexts := slices.Clone(s.classic)
	ids := make([]int64, 0, len(s.sets))
	for id := range s.sets {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		checks, why := rulesetContexts(s.sets[id], s.input)
		if why != "" {
			return nil, why
		}
		contexts = append(contexts, checks...)
	}
	return sortedUnique(contexts), ""
}

func rulesetContexts(set Ruleset, in RequiredChecksInput) ([]string, string) {
	switch set.Enforcement {
	case "disabled", "evaluate":
		return nil, ""
	case "active", "enabled":
	default:
		return nil, fmt.Sprintf("ruleset %d has unknown enforcement %q", set.ID, set.Enforcement)
	}
	applies, why := rulesetApplies(set, in)
	if why != "" {
		return nil, fmt.Sprintf("ruleset %d: %s", set.ID, why)
	}
	if !applies {
		return nil, ""
	}
	if set.Rules == nil {
		return nil, fmt.Sprintf("ruleset %d has no rules", set.ID)
	}
	var contexts []string
	for _, rule := range set.Rules {
		if rule.Type == "" {
			return nil, fmt.Sprintf("ruleset %d has a rule with no type", set.ID)
		}
		if rule.Type == "required_status_checks" {
			checks, err := ruleContexts(rule.Parameters)
			if err != nil {
				return nil, fmt.Sprintf("ruleset %d: %s", set.ID, err)
			}
			contexts = append(contexts, checks...)
		}
	}
	return contexts, ""
}

func rulesetApplies(set Ruleset, in RequiredChecksInput) (bool, string) {
	if set.SourceType != "Repository" && set.SourceType != "Organization" {
		return false, "unknown source type " + set.SourceType
	}
	if set.Conditions == nil {
		return false, "conditions are not recorded"
	}
	refMatches, repoMatches := true, true
	refHeld, repoHeld := false, false
	for _, condition := range set.Conditions {
		switch condition.Target {
		case "ref_name":
			if refHeld {
				return false, "multiple ref_name conditions"
			}
			refHeld = true
			var params struct {
				Include []string `json:"include"`
				Exclude []string `json:"exclude"`
			}
			if decodeJSONField(condition.Parameters, &params, "ref_name parameters") != nil || params.Include == nil || params.Exclude == nil {
				return false, "invalid ref_name parameters"
			}
			matched, why := matchRefConditions(params.Include, params.Exclude, in.Branch, in.DefaultBranch)
			if why != "" {
				return false, why
			}
			refMatches = matched
		case "repository_name":
			if repoHeld || set.SourceType != "Organization" {
				return false, "unplaceable repository_name condition"
			}
			repoHeld = true
			var params struct {
				Include []string `json:"include"`
				Exclude []string `json:"exclude"`
			}
			if decodeJSONField(condition.Parameters, &params, "repository_name parameters") != nil || params.Include == nil || params.Exclude == nil {
				return false, "unsupported repository_name parameters"
			}
			_, name, _ := strings.Cut(in.Repository, "/")
			matched, why := matchRepositoryNames(params.Include, params.Exclude, name)
			if why != "" {
				return false, why
			}
			repoMatches = matched
		case "repository_id":
			if repoHeld || set.SourceType != "Organization" {
				return false, "unplaceable repository_id condition"
			}
			repoHeld = true
			var params struct {
				IDs []int64 `json:"repository_ids"`
			}
			if decodeJSONField(condition.Parameters, &params, "repository_id parameters") != nil || params.IDs == nil || in.RepositoryID == 0 {
				return false, "unread repository_id condition"
			}
			repoMatches = slices.Contains(params.IDs, in.RepositoryID)
		default:
			return false, "unsupported condition " + condition.Target
		}
	}
	if !refHeld {
		return false, "ref_name condition is not recorded"
	}
	if set.SourceType == "Organization" && !repoHeld {
		return false, "organization repository condition is not recorded"
	}
	return refMatches && repoMatches, ""
}

func matchRepositoryNames(include, exclude []string, name string) (bool, string) {
	included, excluded := false, false
	for _, group := range []struct {
		patterns []string
		exclude  bool
	}{{include, false}, {exclude, true}} {
		for _, pattern := range group.patterns {
			if (strings.HasPrefix(pattern, "~") && pattern != "~ALL") || strings.ContainsAny(pattern, "[]?{}\\") {
				return false, "unsupported repository pattern " + pattern
			}
			matched := pattern == "~ALL" || matchGlob(pattern, name)
			if group.exclude {
				excluded = excluded || matched
			} else {
				included = included || matched
			}
		}
	}
	return included && !excluded, ""
}

func ruleContexts(parameters json.RawMessage) ([]string, error) {
	var params struct {
		Checks []struct {
			Context string `json:"context"`
		} `json:"required_status_checks"`
	}
	if decodeJSONField(parameters, &params, "required_status_checks parameters") != nil || params.Checks == nil {
		return nil, errors.New("missing or invalid required_status_checks parameters")
	}
	contexts := make([]string, 0, len(params.Checks))
	for _, check := range params.Checks {
		if check.Context == "" {
			return nil, errors.New("required_status_checks has an empty context")
		}
		contexts = append(contexts, check.Context)
	}
	return contexts, nil
}

func (s *checksState) undo(e AuditEntry) {
	if strings.HasPrefix(e.Action, "protected_branch.") {
		if repo := e.text("repo"); repo != "" && repo != s.input.Repository {
			return
		}
		if branch := strings.TrimPrefix(e.text("branch"), "refs/heads/"); branch != "" && branch != s.input.Branch {
			return
		}
		switch e.Action {
		case "protected_branch.create", "protected_branch.destroy", "protected_branch.update", "protected_branch.update_required_status_checks":
		default:
			s.why = "unknown audit action " + e.Action
			return
		}
		if e.text("repo") == "" || e.text("branch") == "" {
			s.why = eventReason(e, "missing repo or branch")
			return
		}
		contexts, err := oldClassicContexts(e)
		if err != nil {
			s.why = eventReason(e, err.Error())
			return
		}
		s.classic = contexts
		return
	}
	if !strings.HasPrefix(e.Action, "repository_ruleset.") {
		return
	}
	id := auditID(e, "ruleset_id")
	set, held := s.sets[id]
	source := e.text("ruleset_source_type")
	if source == "" && held {
		source = set.SourceType
	}
	if repo := e.text("repo"); repo != "" && repo != s.input.Repository && source != "Organization" {
		return
	}
	fail := func(detail string) { s.why = eventReason(e, detail) }
	if id == 0 {
		fail("missing ruleset_id")
		return
	}
	switch e.Action {
	case "repository_ruleset.create":
		delete(s.sets, id)
	case "repository_ruleset.destroy":
		if held {
			fail("destroyed ruleset is still present")
			return
		}
		restored, err := destroyedRuleset(e, id)
		if err != nil {
			fail(err.Error())
			return
		}
		if _, why := rulesetContexts(restored, s.input); why != "" {
			fail(why)
			return
		}
		s.sets[id] = restored
	case "repository_ruleset.update":
		if !held {
			fail("ruleset is not held")
			return
		}
		old, err := undoRulesetUpdate(set, e)
		if err != nil {
			fail(err.Error())
			return
		}
		if _, why := rulesetContexts(old, s.input); why != "" {
			fail(why)
			return
		}
		s.sets[id] = old
	default:
		s.why = "unknown audit action " + e.Action
	}
}

func destroyedRuleset(e AuditEntry, id int64) (Ruleset, error) {
	set := Ruleset{ID: id, Name: e.text("ruleset_name"), SourceType: e.text("ruleset_source_type"), Enforcement: e.text("ruleset_enforcement")}
	if set.SourceType == "" || set.Enforcement == "" {
		return Ruleset{}, errors.New("destroyed ruleset has no source type or enforcement")
	}
	if err := e.decode("ruleset_conditions", &set.Conditions); err != nil || set.Conditions == nil {
		return Ruleset{}, errors.New("missing or invalid ruleset_conditions")
	}
	if err := e.decode("ruleset_rules", &set.Rules); err != nil || set.Rules == nil {
		return Ruleset{}, errors.New("missing or invalid ruleset_rules")
	}
	return set, nil
}

func undoRulesetUpdate(set Ruleset, e AuditEntry) (Ruleset, error) {
	changed := false
	if e.has("ruleset_old_enforcement") {
		changed = true
		set.Enforcement = e.text("ruleset_old_enforcement")
		if set.Enforcement == "" {
			return Ruleset{}, errors.New("invalid ruleset_old_enforcement")
		}
	} else if e.has("ruleset_enforcement") {
		changed = true
		set.Enforcement = e.text("ruleset_enforcement")
		if set.Enforcement == "" {
			return Ruleset{}, errors.New("invalid ruleset_enforcement")
		}
	}
	set.Rules = slices.Clone(set.Rules)
	set.Conditions = slices.Clone(set.Conditions)
	for _, key := range []string{"ruleset_rules_added", "ruleset_rules_deleted", "ruleset_rules_updated"} {
		if !e.has(key) {
			continue
		}
		changed = true
		var changes []ruleChange
		if err := e.decode(key, &changes); err != nil || changes == nil {
			return Ruleset{}, fmt.Errorf("invalid %s", key)
		}
		for _, change := range changes {
			var err error
			set.Rules, err = undoRule(set.Rules, change, key)
			if err != nil {
				return Ruleset{}, err
			}
		}
	}
	for _, key := range []string{"ruleset_conditions_added", "ruleset_conditions_deleted", "ruleset_conditions_updated"} {
		if !e.has(key) {
			continue
		}
		changed = true
		var changes []conditionChange
		if err := e.decode(key, &changes); err != nil || changes == nil {
			return Ruleset{}, fmt.Errorf("invalid %s", key)
		}
		for _, change := range changes {
			var err error
			set.Conditions, err = undoCondition(set.Conditions, change, key)
			if err != nil {
				return Ruleset{}, err
			}
		}
	}
	// Bypass actors do not change which contexts a branch requires.
	if e.has("ruleset_bypass_actors_added") || e.has("ruleset_bypass_actors_deleted") {
		changed = true
	}
	if !changed {
		return Ruleset{}, errors.New("ruleset update names no reversible change")
	}
	return set, nil
}

type ruleChange struct {
	ID            int64           `json:"id"`
	Type          string          `json:"type"`
	Parameters    json.RawMessage `json:"parameters"`
	OldParameters json.RawMessage `json:"old_parameters"`
}

func hasRequiredChecks(parameters json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if decodeJSONField(parameters, &fields, "parameters") != nil {
		return false
	}
	_, ok := fields["required_status_checks"]
	return ok
}

func undoRule(rules []Rule, change ruleChange, key string) ([]Rule, error) {
	kind := change.Type
	if kind == "" && (hasRequiredChecks(change.Parameters) || hasRequiredChecks(change.OldParameters)) {
		kind = "required_status_checks"
	}
	if kind == "" {
		return nil, fmt.Errorf("cannot identify rule %d in %s", change.ID, key)
	}
	if key == "ruleset_rules_deleted" {
		if kind == "required_status_checks" {
			if _, err := ruleContexts(change.Parameters); err != nil {
				return nil, err
			}
		}
		for _, rule := range rules {
			if change.ID != 0 && rule.ID == change.ID {
				return nil, fmt.Errorf("deleted rule %d is still present", change.ID)
			}
		}
		return append(rules, Rule{ID: change.ID, Type: kind, Parameters: change.Parameters}), nil
	}
	index := -1
	for i, rule := range rules {
		if rule.Type == kind && ((change.ID != 0 && rule.ID == change.ID) || rule.ID == 0 || change.ID == 0) {
			if index >= 0 {
				return nil, fmt.Errorf("cannot place rule %d in %s", change.ID, key)
			}
			index = i
		}
	}
	if index < 0 {
		return nil, fmt.Errorf("cannot place rule %d in %s", change.ID, key)
	}
	if key == "ruleset_rules_added" {
		return slices.Delete(rules, index, index+1), nil
	}
	if len(change.OldParameters) == 0 || string(change.OldParameters) == "null" {
		return nil, fmt.Errorf("rule %d has no old_parameters", change.ID)
	}
	if kind == "required_status_checks" {
		if _, err := ruleContexts(change.OldParameters); err != nil {
			return nil, err
		}
	}
	rules[index].Parameters = change.OldParameters
	return rules, nil
}

type conditionChange struct {
	ID            int64           `json:"id"`
	Target        string          `json:"target"`
	Parameters    json.RawMessage `json:"parameters"`
	OldParameters json.RawMessage `json:"old_parameters"`
}

func undoCondition(conditions []Condition, change conditionChange, key string) ([]Condition, error) {
	if key == "ruleset_conditions_deleted" {
		if change.Target == "" || len(change.Parameters) == 0 || string(change.Parameters) == "null" {
			return nil, fmt.Errorf("cannot restore condition %d", change.ID)
		}
		for _, condition := range conditions {
			if change.ID != 0 && condition.ID == change.ID {
				return nil, fmt.Errorf("deleted condition %d is still present", change.ID)
			}
		}
		return append(conditions, Condition{ID: change.ID, Target: change.Target, Parameters: change.Parameters}), nil
	}
	index := -1
	for i, condition := range conditions {
		byID := change.ID != 0 && condition.ID == change.ID
		byTarget := change.Target != "" && condition.Target == change.Target && (condition.ID == 0 || change.ID == 0)
		byParameters := condition.ID == 0 && change.Target == "" && parametersEqual(condition.Parameters, change.Parameters)
		if byID || byTarget || byParameters {
			if index >= 0 {
				return nil, fmt.Errorf("cannot place condition %d in %s", change.ID, key)
			}
			index = i
		}
	}
	if index < 0 {
		return nil, fmt.Errorf("cannot place condition %d in %s", change.ID, key)
	}
	if change.Target != "" && change.Target != conditions[index].Target {
		return nil, fmt.Errorf("condition %d changes target", change.ID)
	}
	if key == "ruleset_conditions_added" {
		return slices.Delete(conditions, index, index+1), nil
	}
	if len(change.OldParameters) == 0 || string(change.OldParameters) == "null" {
		return nil, fmt.Errorf("condition %d has no old_parameters", change.ID)
	}
	conditions[index].Parameters = change.OldParameters
	return conditions, nil
}

// Collection-time conditions may have no audit id. Their complete new
// parameters can identify a unique condition without inventing an id mapping.
func parametersEqual(a, b json.RawMessage) bool {
	var values [2]any
	for i, raw := range []json.RawMessage{a, b} {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			raw = json.RawMessage(text)
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if decoder.Decode(&values[i]) != nil || len(bytes.TrimSpace(raw[decoder.InputOffset():])) != 0 || values[i] == nil {
			return false
		}
	}
	return reflect.DeepEqual(values[0], values[1])
}

func oldClassicContexts(e AuditEntry) ([]string, error) {
	var raw json.RawMessage
	if err := e.decode("old_required_status_checks", &raw); err != nil {
		return nil, err
	}
	if string(raw) == "null" {
		return nil, nil
	}
	var old struct {
		Contexts []string `json:"contexts"`
		Checks   []struct {
			Context string `json:"context"`
		} `json:"checks"`
	}
	if json.Unmarshal(raw, &old) != nil || (old.Contexts == nil && old.Checks == nil) {
		return nil, errors.New("invalid old_required_status_checks")
	}
	if slices.Contains(old.Contexts, "") {
		return nil, errors.New("old_required_status_checks has an empty context")
	}
	for _, check := range old.Checks {
		if check.Context == "" {
			return nil, errors.New("old_required_status_checks has an empty context")
		}
		old.Contexts = append(old.Contexts, check.Context)
	}
	return old.Contexts, nil
}
