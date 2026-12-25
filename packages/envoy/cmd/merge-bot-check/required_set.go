package main

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"gopkg.in/yaml.v3"
)

const (
	cutoverRulesetID   int64 = 12331919
	githubActionsAppID int64 = 15368
	legionAppID        int64 = 5341240
	ciWorkflowPath           = ".github/workflows/ci.yaml"
)

type cutoverCheck struct {
	app      int64
	required bool
}

type requiredSetProfile struct {
	from, to  string
	trigger   bool
	unwritten bool
}

var (
	profileCheckApps = map[string]int64{
		mergebot.CICheck:         githubActionsAppID,
		checknames.MergeBotCheck: legionAppID,
	}
	requiredSetProfiles = map[string]requiredSetProfile{
		"cutover":                    {from: mergebot.CICheck, to: checknames.MergeBotCheck, trigger: true},
		"trigger-removed":            {from: mergebot.CICheck, to: checknames.MergeBotCheck},
		"cutover-rollback":           {from: checknames.MergeBotCheck, to: mergebot.CICheck, trigger: true},
		"cutover-rollback-unwritten": {from: mergebot.CICheck, to: mergebot.CICheck, trigger: true, unwritten: true},
	}
)

func wants(check string, dispatchApp int64) map[string]cutoverCheck {
	return map[string]cutoverCheck{
		check:                                {app: profileCheckApps[check], required: true},
		checknames.DispatchVerificationCheck: {app: dispatchApp},
	}
}

func requiredSetProfileNames() string {
	return strings.Join(slices.Sorted(maps.Keys(requiredSetProfiles)), ", ")
}

type rulesetEntry struct {
	Type       string         `json:"type"`
	Parameters ruleParameters `json:"parameters"`
}

type ruleParameters struct {
	RequiredChecks               []requiredCheck `json:"required_status_checks"`
	StrictPolicy                 *bool           `json:"strict_required_status_checks_policy"`
	AllowedMergeMethods          []string        `json:"allowed_merge_methods"`
	RequiredApprovingReviewCount *int            `json:"required_approving_review_count"`
	RequireCodeOwnerReview       *bool           `json:"require_code_owner_review"`
	RequireLastPushApproval      *bool           `json:"require_last_push_approval"`
	MaxBuild                     *int            `json:"max_entries_to_build"`
	MaxMerge                     *int            `json:"max_entries_to_merge"`
	GroupingStrategy             *string         `json:"grouping_strategy"`
	MergeMethod                  *string         `json:"merge_method"`
	MinMerge                     *int            `json:"min_entries_to_merge"`
	MinWaitMinutes               *int            `json:"min_entries_to_merge_wait_minutes"`
	CheckTimeoutMinutes          *int            `json:"check_response_timeout_minutes"`
	read                         map[string]json.RawMessage
}

type plainRuleParameters ruleParameters

func (p *ruleParameters) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, (*plainRuleParameters)(p)); err != nil {
		return err
	}
	return json.Unmarshal(b, &p.read)
}

func (p ruleParameters) MarshalJSON() ([]byte, error) {
	b, err := json.Marshal(plainRuleParameters(p))
	if err != nil {
		return nil, err
	}
	var typed map[string]json.RawMessage
	if err := json.Unmarshal(b, &typed); err != nil {
		return nil, err
	}
	fields := maps.Clone(p.read)
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	for key, value := range typed {
		if _, read := fields[key]; read || string(value) != "null" {
			fields[key] = value
		}
	}
	return json.Marshal(fields)
}

func (p ruleParameters) values() map[string]any {
	return jsonValues(p)
}

type branchParameters struct {
	branchParameterFields
	read     json.RawMessage
	unedited branchParameterFields
}

func (p *branchParameters) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &p.branchParameterFields); err != nil {
		return err
	}
	p.read = slices.Clone(b)
	return json.Unmarshal(b, &p.unedited)
}

// MarshalJSON writes the parameters GitHub sent, with each typed field that was edited since the
// read written over its value, so a record keeps the parameters no field names.
func (p branchParameters) MarshalJSON() ([]byte, error) {
	if p.read == nil {
		return json.Marshal(p.branchParameterFields)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(p.read, &fields); err != nil || fields == nil {
		return json.Marshal(p.branchParameterFields)
	}
	now, was := reflect.ValueOf(p.branchParameterFields), reflect.ValueOf(p.unedited)
	for i := range now.NumField() {
		if reflect.DeepEqual(now.Field(i).Interface(), was.Field(i).Interface()) {
			continue
		}
		name, options, _ := strings.Cut(now.Type().Field(i).Tag.Get("json"), ",")
		if now.Field(i).IsZero() && options == "omitempty" {
			delete(fields, name)
			continue
		}
		value, err := json.Marshal(now.Field(i).Interface())
		if err != nil {
			return nil, err
		}
		fields[name] = value
	}
	return json.Marshal(fields)
}

func jsonValues(v any) map[string]any {
	b, err := json.Marshal(v)
	var values map[string]any
	if err == nil {
		err = json.Unmarshal(b, &values)
	}
	if err != nil || values == nil {
		return map[string]any{}
	}
	maps.DeleteFunc(values, func(_ string, value any) bool { return value == nil })
	return values
}

func checkSet(values map[string]any) map[string]any {
	checks, ok := values["required_status_checks"].([]any)
	if !ok {
		return values
	}
	slices.SortFunc(checks, func(a, b any) int { return strings.Compare(jsonValue(a), jsonValue(b)) })
	return values
}

func rawValue(raw json.RawMessage) any {
	var value any
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return value
}

func collectRequiredSet(ctx context.Context, c *apiClient, o options, r *requiredSetRecord) error {
	r.Repo, r.Profile = o.repo, o.profile
	if app := os.Getenv("DISPATCH_APP_ID"); app != "" {
		id, err := strconv.ParseInt(app, 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("DISPATCH_APP_ID %q is not an App id", app)
		}
		r.DispatchAppID = &id
	}
	before, err := os.ReadFile(o.before)
	if err != nil {
		return fmt.Errorf("--before: %w", err)
	}
	if !json.Valid(before) {
		return fmt.Errorf("--before %s is not JSON", o.before)
	}
	r.Before = before
	for _, at := range []struct {
		value string
		dst   **time.Time
	}{{o.beforeTaken, &r.BeforeTaken}, {o.rollbackStarted, &r.RollbackStarted}} {
		if at.value != "" {
			t, err := time.Parse(time.RFC3339, at.value)
			if err != nil {
				return err
			}
			*at.dst = &t
		}
	}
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
	profile, known := requiredSetProfiles[r.Profile]
	if !known {
		out.unread("the record names the profile %q, not one of %s", r.Profile, requiredSetProfileNames())
		return out
	}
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
	var dispatchApp int64
	switch {
	case r.DispatchAppID != nil && *r.DispatchAppID <= 0:
		out.unread("the record's dispatch_app_id %d is not an App id", *r.DispatchAppID)
	case r.DispatchAppID != nil:
		dispatchApp = *r.DispatchAppID
	case requiresVerificationAnywhere(r):
		out.unread("a read requires %s, and the record names no DISPATCH_APP_ID, so the App it must come from is unread", checknames.DispatchVerificationCheck)
	}
	if len(r.Ruleset.Conditions) == 0 || string(r.Ruleset.Conditions) == "null" {
		out.unread("ruleset %d's conditions are unread, so the branches it applies to are unread", cutoverRulesetID)
	}
	after := wants(profile.to, dispatchApp)
	rulesetRequiresVerification := checkCutoverSet(&out, "ruleset", requiredChecksOf(r.Ruleset), after, dispatchApp)
	mainRequiresVerification := checkMainRules(&out, r.MainRules, r.Ruleset, after, dispatchApp)
	checkRulesetSettings(&out, r.Ruleset, rulesetRequiresVerification && mainRequiresVerification)
	checkBypassActors(&out, r.Ruleset)
	checkMainProtection(&out, r.MainProtection)
	checkBefore(&out, r, profile, dispatchApp)
	out.summary = append(out.summary, "profile: "+r.Profile, "required checks: "+strings.Join(contexts, ", "))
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
	if workflowErr != nil {
		out.unread("%s: %v", ciWorkflowPath, workflowErr)
		return out
	}
	out.summary = append(out.summary, fmt.Sprintf("%s at %s (blob %s) triggers: %s", ciWorkflowPath, r.CIWorkflow.Ref, r.CIWorkflow.SHA, strings.Join(triggers, ", ")))
	checkPullRequestWorkflow(&out, jobs, triggers, triggerConfig, r.Profile, profile.trigger)
	return out
}

func checkBefore(out *result, r *requiredSetRecord, profile requiredSetProfile, dispatchApp int64) {
	if len(r.Before) == 0 || string(r.Before) == "null" {
		out.unread("the record holds no --before record of ruleset %d", cutoverRulesetID)
		return
	}
	var before ruleset
	if err := json.Unmarshal(r.Before, &before); err != nil {
		out.unread("the --before record is not a ruleset: %v", err)
		return
	}
	switch {
	case before.ID != cutoverRulesetID:
		out.fail("the --before record holds ruleset %d, not %d", before.ID, cutoverRulesetID)
		return
	case len(before.Rules) == 0:
		out.unread("the --before record of ruleset %d enumerated no rules", cutoverRulesetID)
		return
	}
	change := intendedChange(profile)
	fields := []struct {
		name     string
		now, was any
	}{
		{"name", r.Ruleset.Name, before.Name},
		{"target", r.Ruleset.Target, before.Target},
		{"enforcement", r.Ruleset.Enforcement, before.Enforcement},
	}
	switch now, was := rawValue(r.Ruleset.Conditions), rawValue(before.Conditions); {
	case was == nil:
		out.unread("the --before record holds no conditions, so it cannot show the branches the ruleset applied to")
	case now != nil:
		fields = append(fields, struct {
			name     string
			now, was any
		}{"conditions", now, was})
	}
	for _, field := range fields {
		if !reflect.DeepEqual(field.now, field.was) {
			out.fail("ruleset %d has %s %s, and the --before record has %s; the profile %s changes %s", cutoverRulesetID, field.name, jsonValue(field.now), jsonValue(field.was), r.Profile, change)
		}
	}
	switch {
	case before.BypassActors == nil:
		out.unread("the --before record holds no bypass_actors, so it cannot show the bypass list that the write kept")
	case r.Ruleset.BypassActors != nil && !reflect.DeepEqual(bypassList(r.Ruleset.BypassActors), bypassList(before.BypassActors)):
		out.fail("ruleset %d's bypass_actors are %s, and the --before record's are %s; the profile %s changes %s", cutoverRulesetID, bypassList(r.Ruleset.BypassActors), bypassList(before.BypassActors), r.Profile, change)
	}
	now, was := rulesByType(r.Ruleset), rulesByType(before)
	for _, kind := range unionKeys(now, was) {
		if len(now[kind]) != len(was[kind]) {
			out.fail("ruleset %d has %d %s rules, and the --before record has %d", cutoverRulesetID, len(now[kind]), kind, len(was[kind]))
			continue
		}
		for i := range now[kind] {
			current, recorded := now[kind][i].Parameters.values(), was[kind][i].Parameters.values()
			if kind == "required_status_checks" {
				delete(current, "required_status_checks")
				delete(recorded, "required_status_checks")
			}
			for _, key := range unionKeys(current, recorded) {
				if !reflect.DeepEqual(current[key], recorded[key]) {
					out.fail("ruleset %d's %s rule has %s %s, and the --before record has %s; the profile %s changes %s", cutoverRulesetID, kind, key, jsonValue(current[key]), jsonValue(recorded[key]), r.Profile, change)
				}
			}
		}
	}
	recordedChecks := requiredChecksOf(before)
	if len(recordedChecks) == 0 {
		out.fail("the --before record requires no checks, so it is not ruleset %d before the write; the profile %s starts from %s", cutoverRulesetID, r.Profile, checkList(wantList(profile.from)))
	} else {
		checkCutoverSet(out, "the --before record", recordedChecks, wants(profile.from, dispatchApp), dispatchApp)
		expected := slices.Clone(recordedChecks)
		if !profile.unwritten {
			expected = slices.DeleteFunc(expected, func(check requiredCheck) bool { return check.Context == profile.from })
			expected = append(expected, wantList(profile.to)...)
		}
		if got := requiredChecksOf(r.Ruleset); checkList(got) != checkList(expected) {
			out.fail("ruleset %d requires %s; from the --before record's %s, the profile %s allows exactly %s", cutoverRulesetID, checkList(got), checkList(recordedChecks), r.Profile, checkList(expected))
		}
	}
	if !profile.unwritten {
		return
	}
	switch {
	case r.Ruleset.UpdatedAt == nil || before.UpdatedAt == nil:
		out.unread("ruleset %d's updated_at is unread, now or in the --before record, so a write after the record cannot be ruled out", cutoverRulesetID)
	case r.Ruleset.UpdatedAt.After(*before.UpdatedAt):
		out.fail("ruleset %d was written at %s, after the --before record's %s, so it is not the ruleset of a rollback that wrote nothing", cutoverRulesetID, r.Ruleset.UpdatedAt.Format(time.RFC3339), before.UpdatedAt.Format(time.RFC3339))
	}
	switch {
	case r.BeforeTaken == nil || r.RollbackStarted == nil:
		out.unread("the record holds no time the --before record was taken or the rollback started")
	case r.BeforeTaken.After(*r.RollbackStarted):
		out.fail("the --before record was taken at %s, after the rollback started at %s, so it is not the record of the cutover's start", r.BeforeTaken.Format(time.RFC3339), r.RollbackStarted.Format(time.RFC3339))
	}
}

func requiredChecksOf(rules ruleset) []requiredCheck {
	var checks []requiredCheck
	for _, rule := range rules.Rules {
		if rule.Type == "required_status_checks" {
			checks = append(checks, rule.Parameters.RequiredChecks...)
		}
	}
	return checks
}

func requiresVerificationAnywhere(r *requiredSetRecord) bool {
	checks := requiredChecksOf(r.Ruleset)
	var before ruleset
	if json.Unmarshal(r.Before, &before) == nil {
		checks = append(checks, requiredChecksOf(before)...)
	}
	if r.MainRules != nil {
		for _, rule := range *r.MainRules {
			checks = append(checks, rule.Parameters.RequiredChecks...)
		}
	}
	return slices.ContainsFunc(checks, func(check requiredCheck) bool { return check.Context == checknames.DispatchVerificationCheck })
}

func wantList(check string) []requiredCheck {
	app := profileCheckApps[check]
	return []requiredCheck{{Context: check, IntegrationID: &app}}
}

func checkList(checks []requiredCheck) string {
	names := make([]string, 0, len(checks))
	for _, check := range checks {
		app := "any App"
		if check.IntegrationID != nil {
			app = "App " + strconv.FormatInt(*check.IntegrationID, 10)
		}
		names = append(names, check.Context+" from "+app)
	}
	slices.Sort(names)
	if len(names) == 0 {
		return "no check"
	}
	return strings.Join(names, ", ")
}

func bypassList(actors []bypassActor) string {
	entries := make([]string, 0, len(actors))
	for _, actor := range actors {
		id := "no id"
		if actor.ActorID != nil {
			id = strconv.FormatInt(*actor.ActorID, 10)
		}
		entries = append(entries, fmt.Sprintf("%s %s in mode %s", actor.ActorType, id, actor.BypassMode))
	}
	slices.Sort(entries)
	return "[" + strings.Join(entries, "; ") + "]"
}

func rulesByType(rules ruleset) map[string][]rulesetEntry {
	byType := map[string][]rulesetEntry{}
	for _, rule := range rules.Rules {
		byType[rule.Type] = append(byType[rule.Type], rule)
	}
	return byType
}

func unionKeys[A, B any](a map[string]A, b map[string]B) []string {
	keys := slices.Collect(maps.Keys(a))
	for key := range b {
		if _, found := a[key]; !found {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func intendedChange(profile requiredSetProfile) string {
	if profile.unwritten {
		return "nothing"
	}
	return "only its required check " + profile.from + " to " + profile.to
}

func jsonValue(value any) string {
	if value == nil {
		return "none"
	}
	b, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(b)
}

func checkRulesetSettings(out *result, rules ruleset, requiresVerification bool) {
	linear, pullRequest, deletion, nonFastForward := false, false, false, false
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
		case "deletion":
			deletion = true
		case "non_fast_forward":
			nonFastForward = true
		case "pull_request":
			pullRequest = true
			reviews = rule.Parameters.RequiredApprovingReviewCount
			switch codeOwnerReview := rule.Parameters.RequireCodeOwnerReview; {
			case codeOwnerReview == nil:
				out.unread("ruleset %d's pull_request rule records no require_code_owner_review", rules.ID)
			case !*codeOwnerReview:
				out.fail("ruleset %d's pull_request rule requires require_code_owner_review to be true", rules.ID)
			}
			switch lastPush := rule.Parameters.RequireLastPushApproval; {
			case lastPush == nil:
				out.unread("ruleset %d's pull_request rule records no require_last_push_approval", rules.ID)
			case *lastPush:
				out.fail("ruleset %d's pull_request rule requires an approval of the last push, which the cutover keeps off", rules.ID)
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
	if !deletion {
		out.fail("ruleset %d has no deletion rule, so main can be deleted", rules.ID)
	}
	if !nonFastForward {
		out.fail("ruleset %d has no non_fast_forward rule, so main can be force-pushed", rules.ID)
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

func checkMainRules(out *result, rules *[]branchRule, recorded ruleset, want map[string]cutoverCheck, dispatchApp int64) bool {
	if rules == nil {
		out.unread("the record holds no rules for main")
		return false
	}
	var checks []requiredCheck
	fromRuleset := map[string][]branchRule{}
	for _, rule := range *rules {
		switch rule.Type {
		case "merge_queue":
			out.fail("main has a merge_queue rule from ruleset %d, so GitHub's merge queue, not the merge bot, merges into main", rule.RulesetID)
		case "workflows":
			out.fail("main has a workflows rule from ruleset %d, which requires workflow runs outside the cutover's required checks", rule.RulesetID)
		}
		if rule.RulesetID != cutoverRulesetID {
			out.fail("main has a %s rule from ruleset %d, not only rules from ruleset %d", rule.Type, rule.RulesetID, cutoverRulesetID)
			continue
		}
		if rule.Type == "required_status_checks" {
			checks = append(checks, rule.Parameters.RequiredChecks...)
		}
		fromRuleset[rule.Type] = append(fromRuleset[rule.Type], rule)
	}
	inRuleset := rulesByType(recorded)
	for _, kind := range unionKeys(fromRuleset, inRuleset) {
		if len(fromRuleset[kind]) != len(inRuleset[kind]) {
			out.fail("main holds %d %s rules from ruleset %d, and the ruleset has %d, so GitHub does not apply the ruleset to main as recorded", len(fromRuleset[kind]), kind, cutoverRulesetID, len(inRuleset[kind]))
			continue
		}
		for i := range fromRuleset[kind] {
			onMain, inRecord := checkSet(jsonValues(fromRuleset[kind][i].Parameters)), checkSet(inRuleset[kind][i].Parameters.values())
			for _, key := range unionKeys(onMain, inRecord) {
				if !reflect.DeepEqual(onMain[key], inRecord[key]) {
					out.fail("main's %s rule from ruleset %d has %s %s, and the ruleset has %s", kind, cutoverRulesetID, key, jsonValue(onMain[key]), jsonValue(inRecord[key]))
				}
			}
		}
	}
	return checkCutoverSet(out, "main", checks, want, dispatchApp)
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

func checkCutoverSet(out *result, source string, checks []requiredCheck, wants map[string]cutoverCheck, dispatchApp int64) (requiresVerification bool) {
	for _, check := range checks {
		if check.Context == checknames.DispatchVerificationCheck && check.IntegrationID != nil && dispatchApp != 0 && *check.IntegrationID == dispatchApp {
			requiresVerification = true
		}
		want, known := wants[check.Context]
		switch {
		case !known:
			out.fail("%s has extra required check %s", source, check.Context)
		case check.IntegrationID != nil && *check.IntegrationID <= 0:
			out.fail("%s accepts %s from App %d, which is no App", source, check.Context, *check.IntegrationID)
		case want.app == 0:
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

const stagingBranches = "automation/merge-bot/**"

func checkPullRequestWorkflow(out *result, jobs mapping, triggers []string, triggerConfig map[string]*yaml.Node, profile string, wantStagingPush bool) {
	var hasPullRequest, hasPush, hasStagingPush bool
	for _, event := range triggers {
		switch event {
		case "pull_request":
			hasPullRequest = true
		case "push":
			var alone bool
			hasPush = true
			hasStagingPush, alone = stagingPushFilter(triggerConfig["push"])
			if !alone {
				out.fail("%s has a push trigger other than branches: ['%s'] alone", ciWorkflowPath, stagingBranches)
			}
		default:
			out.fail("%s has a %s trigger; the pull-request workflow permits only pull_request and pushes to %s", ciWorkflowPath, event, stagingBranches)
		}
	}
	if !hasPullRequest {
		out.fail("%s has no pull_request trigger", ciWorkflowPath)
	}
	switch {
	case wantStagingPush && !hasStagingPush:
		out.fail("%s has no push trigger for %s, so no merge bot staging push starts its run", ciWorkflowPath, stagingBranches)
	case !wantStagingPush && hasPush:
		out.fail("%s has a push trigger, but under the profile %s it has none", ciWorkflowPath, profile)
	}
	if jobs.values[mergebot.CICheck] == nil {
		out.fail("%s has no job %s", ciWorkflowPath, mergebot.CICheck)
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
		if job != mergebot.CICheck {
			out.fail("%s has unexpected job %q; a staging push's run must list ci alone, since GitHub lists a skipped job too", ciWorkflowPath, job)
			continue
		}
		checkCIJob(out, job, fields, triggerConfig["pull_request"])
	}
}

const (
	ciReadyCondition = "github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft"
	ciReadyName      = "${{ (" + ciReadyCondition + ") && 'ci' || 'ci (not run)' }}"
)

var defaultPullRequestTypes = []string{"opened", "synchronize", "reopened"}

func checkCIJob(out *result, job string, fields mapping, pullRequest *yaml.Node) {
	name, condition := fields.values["name"], fields.values["if"]
	draftName := yamlStringIs(name, ciReadyName)
	switch {
	case draftName:
		if !yamlStringIs(condition, ciReadyCondition) {
			out.fail("%s job %q is named %s only on a staging push or a pull request that is not a draft, so it must run with if: %s", ciWorkflowPath, job, mergebot.CICheck, ciReadyCondition)
		}
	case name != nil && !yamlStringIs(name, mergebot.CICheck):
		out.fail("%s job %q must keep the check name %q, or skip only a draft under the name %s", ciWorkflowPath, job, mergebot.CICheck, ciReadyName)
	case yamlStringIs(condition, ciReadyCondition):
		out.fail("%s job %q skips a draft under the check name %q, which GitHub reports as a passing check; name it %s", ciWorkflowPath, job, mergebot.CICheck, ciReadyName)
	case condition != nil:
		out.fail("%s job %q must run on every pull request and every push to %s, with no if, or skip only a draft with if: %s", ciWorkflowPath, job, stagingBranches, ciReadyCondition)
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
		case "types":
		case "branches", "branches-ignore", "paths", "paths-ignore":
			out.fail("%s's pull_request trigger has a %s filter, but job %q must run for every pull request into main, so the trigger takes no branch or path filter", ciWorkflowPath, key.Value, job)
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

func stagingPushFilter(push *yaml.Node) (staging, alone bool) {
	if push == nil || push.Kind == yaml.ScalarNode && push.ShortTag() == "!!null" {
		return true, false
	}
	filters, err := mappingPairs(push)
	if err != nil {
		return false, false
	}
	branches, ok := []string(nil), false
	if node := filters.values["branches"]; node != nil && node.Kind == yaml.SequenceNode {
		branches, ok = yamlStrings(node)
	}
	staging = ok && slices.Contains(branches, stagingBranches)
	return staging, staging && len(filters.keys) == 1 && len(branches) == 1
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
