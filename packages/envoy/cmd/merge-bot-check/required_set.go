package main

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"gopkg.in/yaml.v3"
)

func requiredSetCommand() subcommand {
	command := newSubcommand("required-set", `Checks which rules GitHub applies to the selected branch against one --profile and compares the selected ruleset with its --before record. Also checks classic branch protection and the jobs and triggers of the selected workflow.
The profile names the write's one change and the workflow's staging push trigger. cutover: the write replaced ci from --ci-app-id with merge-bot from --merge-bot-app-id, and the push trigger for automation/merge-bot/** stays. trigger-removed: the same change, with no push trigger. cutover-rollback: the write replaced merge-bot with ci, with the trigger. cutover-rollback-unwritten: no write; ci with the trigger, and the ruleset equals the --before record. Every profile may also require Dispatch verification from the App that DISPATCH_APP_ID names. The record keeps that App, and a read that requires the check while DISPATCH_APP_ID is unset is UNKNOWN. Any other check or a check with a wrong or missing App fails in the ruleset, the branch's rules and the --before record.
The --before record is GitHub's ruleset JSON (gh api repos/OWNER/REPO/rulesets/RULESET_ID). Its required checks must be the profile's starting set (ci, or merge-bot under cutover-rollback, with Dispatch verification allowed), and the ruleset's must be exactly that set with the profile's one change. Both snapshots must target branches and agree on the name, enforcement, conditions, bypass_actors and all rules and parameters outside the intended check change. Under cutover-rollback-unwritten GitHub's updated_at for the ruleset must be no later than the record's, and the record must have been taken (--before-taken) no later than the rollback started (--rollback-started).
The ruleset must require one approving review with or without Dispatch verification, or zero approving reviews with Dispatch verification. With zero approving reviews, both the ruleset and the rules GitHub applies to the branch must require Dispatch verification from the App that DISPATCH_APP_ID names.
The ruleset has no merge_queue rule, a strict_required_status_checks_policy of false, deletion, non_fast_forward and required_linear_history rules, and a pull_request rule whose allowed_merge_methods is squash alone. The pull_request rule must set require_code_owner_review to true even when it requires zero approving reviews, and require_last_push_approval to false. A missing pull_request rule or an explicit false code-owner review fails. A record without the policy, the merge methods, the review count, the code-owner review setting or the last-push setting is UNKNOWN.
The bypass list passes only with exactly one entry, RepositoryRole 5 (actor_type RepositoryRole, actor_id 5) in bypass_mode always. A second entry, a different actor type, ID or mode fails. An unread or empty list is UNKNOWN.
Every rule GitHub applies to the branch must come from the selected ruleset. The rules and all their parameters must match that ruleset. A rule from any other ruleset fails, as do merge_queue and workflows rules.
Classic branch protection must require no status check. A 404 "Branch not protected" states that there is no protection unless it also contains enabled: true or a check object, which is UNKNOWN. An HTTP 200 protection object with enabled: false disables any checks still listed there. Otherwise, the record saves null only when the HTTP 200 protection object has no required_status_checks object. An active check object must contain both contexts and checks and enumerate a check name. An unreadable protection response does not hide the results of the other checks.
The pull-request workflow must trigger on pull_request. Under cutover, cutover-rollback and cutover-rollback-unwritten it also triggers on pushes to automation/merge-bot/**, with branches: ['automation/merge-bot/**'] as the push trigger's whole filter. The merge bot judges the run of each group it pushes there, so a missing staging trigger fails, as does a push trigger for any other branch, tag or path. Under trigger-removed any push trigger fails. GitHub lists a skipped job in a run and the bot judges a staging run only when it lists ci alone, so ci is the one job. ci waits for no job and runs on every staging push and every pull request that is ready for review, at each of its heads. Under the name ci, or with no name, it has no if, and its pull_request types include opened, synchronize and reopened (GitHub's default when types is left out). To skip a draft, the job must use the name ${{ (github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft) && 'ci' || 'ci (not run)' }}, which GitHub evaluates only when the job runs, with if: github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft, and types that also include ready_for_review, since a draft marked ready with no new commit starts only a ready_for_review run. Any other if fails. GitHub reports a skipped job as a passing check, so the draft if under the name ci fails, and so does the draft name with any other if. A pull_request filter applies to the whole workflow, and ci must run for every pull request into the selected branch, so any branches, branches-ignore, paths or paths-ignore filter fails. The check does not read filter patterns. A pull_request trigger or types the check cannot read is UNKNOWN, as is any other key under the trigger.
The checker resolves YAML aliases. The saved workflow must match the selected repository, branch and path, and its text must match its Git blob hash.
Each saved branch response records the repository and branch from its GitHub request. A repository-owned ruleset observation must corroborate the exact repository. Organization sources corroborate the owner alone. Enterprise sources cannot corroborate the repository. A check whose required evidence is absent or empty returns UNKNOWN and names the unread evidence. Replay refuses ambiguous keys, unknown fields in the recording envelope, target, branch response scopes or workflow descriptor, and conflicting target flags. GitHub responses may contain additional fields. Use --record to capture complete evidence for the current GitHub state.`,
		collectRequiredSet, checkRequiredSet)
	command.flags = func(fs *flag.FlagSet, o *options) {
		fs.StringVar(&o.profile, "profile", "", "the required-set profile, one of "+requiredSetProfileNames())
		fs.StringVar(&o.before, "before", "", "the GitHub ruleset JSON taken before the write")
		fs.StringVar(&o.beforeTaken, "before-taken", "", "cutover-rollback-unwritten: when the --before record was taken, RFC 3339")
		fs.StringVar(&o.rollbackStarted, "rollback-started", "", "cutover-rollback-unwritten: when the rollback started, RFC 3339")
		fs.Int64Var(&o.requiredSet.RulesetID, "ruleset-id", 0, "GitHub ruleset ID (defaults to the before record's ID)")
		fs.StringVar(&o.requiredSet.Branch, "branch", "", "branch to audit (defaults to the GitHub repository's default branch for a live read)")
		fs.StringVar(&o.requiredSet.Workflow, "workflow", "", "a .yml or .yaml file directly under .github/workflows/")
		fs.Int64Var(&o.requiredSet.CIAppID, "ci-app-id", 0, "GitHub App ID that writes the ci check")
		fs.Int64Var(&o.requiredSet.MergeBotAppID, "merge-bot-app-id", 0, "GitHub App ID that writes the merge-bot check")
	}
	command.args = func(o *options) error {
		if o.fromFile != "" && (o.profile != "" || o.before != "" || o.beforeTaken != "" || o.rollbackStarted != "") {
			return errors.New("--profile, --before, --before-taken and --rollback-started apply to a live run, not to --from-file: the record names its own")
		}
		return nil
	}
	command.decodeReplay = decodeRequiredSetReplay
	command.prepare = prepareRequiredSet
	command.liveArgs = func(o *options, _ *flag.FlagSet) error {
		profile, known := requiredSetProfiles[o.profile]
		switch {
		case !known:
			return errors.New("--profile must be one of " + requiredSetProfileNames())
		case o.before == "":
			return errors.New("--before must name the ruleset JSON taken before the write")
		}
		if err := o.requiredSet.checkInputs(); err != nil {
			return err
		}
		for _, at := range []struct{ name, value string }{{"before-taken", o.beforeTaken}, {"rollback-started", o.rollbackStarted}} {
			if _, err := time.Parse(time.RFC3339, at.value); (profile.unwritten || at.value != "") && err != nil {
				return fmt.Errorf("--%s must be an RFC 3339 time; cutover-rollback-unwritten requires it", at.name)
			}
		}
		return nil
	}
	return command
}

type requiredSetTarget struct {
	RulesetID     int64  `json:"ruleset_id"`
	Branch        string `json:"branch"`
	Workflow      string `json:"workflow"`
	CIAppID       int64  `json:"ci_app_id"`
	MergeBotAppID int64  `json:"merge_bot_app_id"`
}

func (target requiredSetTarget) checkInputs() error {
	extension := path.Ext(target.Workflow)
	switch {
	case target.RulesetID < 0:
		return errors.New("--ruleset-id must be a positive GitHub ruleset ID")
	case path.Clean(target.Workflow) != target.Workflow || path.Dir(target.Workflow) != ".github/workflows" || (extension != ".yml" && extension != ".yaml"):
		return errors.New("--workflow must name a .yml or .yaml file directly under .github/workflows/")
	case target.CIAppID <= 0:
		return errors.New("--ci-app-id must be a positive GitHub App ID")
	case target.MergeBotAppID <= 0:
		return errors.New("--merge-bot-app-id must be a positive GitHub App ID")
	}
	return nil
}

func (target *requiredSetTarget) readRulesetID(before json.RawMessage) error {
	if target.RulesetID == 0 {
		var recorded struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(before, &recorded); err != nil || recorded.ID <= 0 {
			return errors.New("--before records no positive ruleset ID. Give --ruleset-id or provide a ruleset with an ID")
		}
		target.RulesetID = recorded.ID
	}
	return nil
}

func decodeRequiredSetReplay(raw []byte, dst any) (string, error) {
	// The recording has a closed envelope. GitHub owns the response shapes inside it
	// and can add fields without changing the parts of the evidence this audit reads.
	recording, missing := decodeStrictKeepingMember[struct {
		requiredSetIdentity
		Ruleset                 json.RawMessage `json:"ruleset"`
		Before                  json.RawMessage `json:"before"`
		MainRules               json.RawMessage `json:"main_rules"`
		MainProtection          json.RawMessage `json:"main_protection" strict:"optional"`
		MainProtectionReadError string          `json:"main_protection_read_error,omitempty"`
		ReadError               string          `json:"read_error,omitempty"`
	}]("recording", raw, true, "main_protection")
	if recording.ReadError == "" {
		if err := requiredSetShapeError(missing); err != nil {
			return "", err
		}
	}
	rules, rulesGaps := decodeRequiredSetObservation[ruleset]("ruleset", recording.Ruleset)
	branch, branchGaps := decodeRequiredSetObservation[*[]branchRule]("main_rules", recording.MainRules)
	protection, protectionGaps := decodeRequiredSetObservation[*branchProtection]("main_protection", recording.MainProtection)
	if recording.ReadError == "" {
		for _, problems := range []gaps{rulesGaps, branchGaps} {
			if err := requiredSetShapeError(problems); err != nil {
				return "", err
			}
		}
		if err := requiredSetShapeError(protectionGaps); err != nil {
			recording.MainProtectionReadError = err.Error()
		}
		if recording.MainProtectionReadError == "" && protection != nil && protection.HTTPStatus == http.StatusOK &&
			protection.RequiredStatusChecks == nil && (protection.Enabled == nil || *protection.Enabled) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(recording.MainProtection, &fields); err != nil || fields["required_status_checks"] == nil {
				recording.MainProtectionReadError = "recording is missing main_protection.required_status_checks from the HTTP 200 response"
			}
		}
	}
	*dst.(*requiredSetRecord) = requiredSetRecord{
		requiredSetIdentity:     recording.requiredSetIdentity,
		Ruleset:                 rules,
		Before:                  recording.Before,
		MainRules:               branch,
		MainProtection:          protection,
		MainProtectionReadError: recording.MainProtectionReadError,
	}
	return recording.ReadError, nil
}

func decodeRequiredSetObservation[T any](field string, raw json.RawMessage) (T, gaps) {
	read, problems := decodeStrict[T]("recording", raw, false)
	for i, problem := range problems {
		if problem.path == "" {
			problems[i].path = field
		} else {
			problems[i].path = jsonMemberPath([]string{field, problem.path})
		}
	}
	return read, problems
}

func decodeRequiredSetResponse[T any](field string, body []byte) (T, error) {
	value, problems := decodeRequiredSetObservation[T](field, body)
	for i := range problems {
		problems[i].source = "GitHub response"
	}
	err := requiredSetShapeError(problems)
	if field == "ruleset" && slices.ContainsFunc(problems, func(problem gap) bool {
		return problem.path == "ruleset.rules" && problem.reason == "is absent"
	}) {
		return value, fmt.Errorf("ruleset enumerated no rules: %w", err)
	}
	return value, err
}

func getRequiredSetResponse[T any](ctx context.Context, c *apiClient, field, path string) (T, error) {
	body, _, err := c.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		var unused T
		return unused, err
	}
	return decodeRequiredSetResponse[T](field, body)
}

func requiredSetShapeError(problems gaps) error {
	if len(problems) == 0 {
		return nil
	}
	if i := slices.IndexFunc(problems, func(g gap) bool { return g.ambiguous }); i >= 0 {
		return fmt.Errorf("%s %q %s", problems[i].source, problems[i].path, problems[i].reason)
	}
	first := problems[0]
	switch {
	case first.path == "":
		return fmt.Errorf("%s %s", first.source, first.reason)
	case first.reason == "is absent":
		return fmt.Errorf("%s is missing %s", first.source, first.path)
	default:
		return fmt.Errorf("%s %q %s", first.source, first.path, first.reason)
	}
}

func prepareRequiredSet(data any, o options, fs *flag.FlagSet) error {
	record := data.(*requiredSetRecord)
	if err := record.bindRequiredSet(); err != nil {
		return err
	}
	if o.fromFile != "" {
		return record.checkReplayFlags(fs)
	}
	return nil
}

func (record *requiredSetRecord) checkTarget() error {
	target := record.Target
	switch {
	case record.Repo == "":
		return errors.New("recording is missing repo")
	case !repoName.MatchString(record.Repo):
		return fmt.Errorf("recording repo must name owner/repository, got %q", record.Repo)
	case record.Profile == "":
		return errors.New("recording is missing profile")
	case target == nil:
		return errors.New("recording is missing target")
	case target.RulesetID == 0:
		return errors.New("recording is missing target.ruleset_id")
	case strings.TrimSpace(target.Branch) == "":
		return errors.New("recording is missing target.branch")
	case target.Workflow == "":
		return errors.New("recording is missing target.workflow")
	case target.CIAppID == 0:
		return errors.New("recording is missing target.ci_app_id")
	case target.MergeBotAppID == 0:
		return errors.New("recording is missing target.merge_bot_app_id")
	}
	return target.checkInputs()
}

func (record *requiredSetRecord) checkReplayFlags(fs *flag.FlagSet) error {
	target := record.Target
	supplied := make(map[string]string)
	fs.Visit(func(f *flag.Flag) { supplied[f.Name] = f.Value.String() })
	if repo, explicit := supplied["repo"]; explicit && !strings.EqualFold(repo, record.Repo) {
		return fmt.Errorf("--repo names %s, but the record is for %q", repo, record.Repo)
	}
	for _, flag := range []struct{ name, recorded string }{
		{"ruleset-id", strconv.FormatInt(target.RulesetID, 10)},
		{"branch", target.Branch},
		{"workflow", target.Workflow},
		{"ci-app-id", strconv.FormatInt(target.CIAppID, 10)},
		{"merge-bot-app-id", strconv.FormatInt(target.MergeBotAppID, 10)},
	} {
		if value, explicit := supplied[flag.name]; explicit && value != flag.recorded {
			return fmt.Errorf("--%s=%q differs from recorded %q", flag.name, value, flag.recorded)
		}
	}
	return nil
}

func (record *requiredSetRecord) bindRequiredSet() error {
	if err := record.checkTarget(); err != nil {
		return err
	}
	target := record.Target
	profile, known := requiredSetProfiles[record.Profile]
	switch {
	case !known:
		return fmt.Errorf("the record names the profile %q, not one of %s", record.Profile, requiredSetProfileNames())
	case profile.unwritten && record.BeforeTaken == nil:
		return errors.New("recording is missing before_taken (--before-taken)")
	case profile.unwritten && record.RollbackStarted == nil:
		return errors.New("recording is missing rollback_started (--rollback-started)")
	case len(record.Ruleset.Rules) == 0:
		return errors.New("ruleset enumerated no rules")
	case record.Ruleset.ID <= 0:
		return errors.New("recording is missing a positive ruleset.id")
	case record.Ruleset.ID != target.RulesetID:
		return fmt.Errorf("ruleset.id: the record holds ruleset %d, not %d (target.ruleset_id)", record.Ruleset.ID, target.RulesetID)
	case record.MainRules == nil:
		return fmt.Errorf("main_rules: the record holds no rules for %s", target.Branch)
	}
	if len(*record.MainRules) == 0 {
		return fmt.Errorf("main_rules: no rules were read for %s", target.Branch)
	}
	if err := record.Ruleset.checkBranchTarget("ruleset"); err != nil {
		return err
	}

	before, err := record.readBefore()
	if err != nil {
		return err
	}
	if err := record.bindRulesetSources(before); err != nil {
		return err
	}
	for _, observed := range []struct {
		field string
		scope *branchObservation
	}{
		{"main_rules_scope", record.MainRulesScope},
		{"main_protection_scope", record.MainProtectionScope},
	} {
		if err := record.bindBranchObservation(observed.field, observed.scope); err != nil {
			return err
		}
	}
	if err := record.bindWorkflow(); err != nil {
		return err
	}
	for _, snapshot := range []struct {
		field string
		value ruleset
	}{{"ruleset", record.Ruleset}, {"before", before}} {
		for i, rule := range snapshot.value.Rules {
			at := fmt.Sprintf("%s.rules[%d]", snapshot.field, i)
			if err := readRulePolicy(at, rule.Type, rule.Parameters.values()); err != nil {
				return err
			}
		}
	}
	for i, rule := range *record.MainRules {
		if rule.RulesetID == target.RulesetID {
			if err := readRulePolicy(fmt.Sprintf("main_rules[%d]", i), rule.Type, jsonValues(rule.Parameters)); err != nil {
				return err
			}
		}
	}
	if record.DispatchAppID == nil {
		if requiresVerificationAnywhere(record, before) {
			return fmt.Errorf("recording is missing dispatch_app_id (DISPATCH_APP_ID for %s)", checknames.DispatchVerificationCheck)
		}
	} else if *record.DispatchAppID <= 0 {
		return fmt.Errorf("the record's dispatch_app_id %d is not an App id", *record.DispatchAppID)
	}
	record.beforeRuleset = before
	return nil
}

func (record *requiredSetRecord) readBefore() (ruleset, error) {
	id := record.Target.RulesetID
	if len(record.Before) == 0 || string(record.Before) == "null" {
		return ruleset{}, fmt.Errorf("the record holds no --before record of ruleset %d", id)
	}
	before, problems := decodeRequiredSetObservation[ruleset]("before", record.Before)
	if err := requiredSetShapeError(problems); err != nil {
		return ruleset{}, err
	}
	switch {
	case before.ID <= 0:
		return ruleset{}, errors.New("recording is missing a positive before.id")
	case before.ID != id:
		return ruleset{}, fmt.Errorf("before.id: the --before record holds ruleset %d, not %d (target.ruleset_id)", before.ID, id)
	case len(before.Rules) == 0:
		return ruleset{}, fmt.Errorf("the --before record of ruleset %d enumerated no rules", id)
	}
	if err := before.checkBranchTarget("before"); err != nil {
		return ruleset{}, err
	}
	return before, nil
}

func (rules ruleset) checkBranchTarget(field string) error {
	if strings.TrimSpace(rules.Target) == "" {
		return fmt.Errorf("recording is missing %s.target", field)
	}
	if rules.Target != "branch" {
		return fmt.Errorf("%s.target is %q, but the audit requires a branch ruleset", field, rules.Target)
	}
	return nil
}

// These settings are also consumed by the policy verdict, independently of equality.
func readRulePolicy(at, kind string, parameters map[string]any) error {
	path := at + ".parameters."
	switch kind {
	case "":
		return fmt.Errorf("recording is missing %s.type", at)
	case "required_status_checks":
		checks, ok := parameters["required_status_checks"].([]any)
		if !ok {
			return fmt.Errorf("recording is missing %srequired_status_checks", path)
		}
		if len(checks) == 0 {
			return fmt.Errorf("%srequired_status_checks enumerated no checks", path)
		}
		for i, entry := range checks {
			check, _ := entry.(map[string]any)
			name, _ := check["context"].(string)
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("recording is missing %srequired_status_checks[%d].context", path, i)
			}
		}
		if _, read := parameters["strict_required_status_checks_policy"].(bool); !read {
			return fmt.Errorf("recording is missing %sstrict_required_status_checks_policy", path)
		}
	case "pull_request":
		methods, _ := parameters["allowed_merge_methods"].([]any)
		if len(methods) == 0 {
			return fmt.Errorf("%sallowed_merge_methods enumerated no merge methods", path)
		}
		for _, key := range []string{"dismiss_stale_reviews_on_push", "require_code_owner_review", "require_last_push_approval", "required_review_thread_resolution"} {
			if _, read := parameters[key].(bool); !read {
				return fmt.Errorf("recording is missing %s%s", path, key)
			}
		}
		if _, read := parameters["required_approving_review_count"].(float64); !read {
			return fmt.Errorf("recording is missing %srequired_approving_review_count", path)
		}
	}
	return nil
}

type rulesetSource struct{ kind, name string }

func (s rulesetSource) matches(other rulesetSource) bool {
	return s.kind == other.kind && strings.EqualFold(s.name, other.name)
}

func (s rulesetSource) check(repo, kindField, nameField string) error {
	if strings.TrimSpace(s.name) == "" {
		return fmt.Errorf("recording is missing %s", nameField)
	}
	switch s.kind {
	case "Repository":
		if !strings.EqualFold(s.name, repo) {
			return fmt.Errorf("%s %q differs from recorded repo %q", nameField, s.name, repo)
		}
	case "Organization":
		owner, _, _ := strings.Cut(repo, "/")
		if !strings.EqualFold(s.name, owner) {
			return fmt.Errorf("%s %q differs from the owner of recorded repo %q", nameField, s.name, repo)
		}
	case "Enterprise":
		// Enterprise ruleset sources name the enterprise, not a repository or organization.
	case "":
		return fmt.Errorf("recording is missing %s", kindField)
	default:
		return fmt.Errorf("%s has unknown ruleset source type %q", kindField, s.kind)
	}
	return nil
}

func (record *requiredSetRecord) bindRulesetSources(before ruleset) error {
	current := rulesetSource{record.Ruleset.SourceType, record.Ruleset.Source}
	if err := current.check(record.Repo, "ruleset.source_type", "ruleset.source"); err != nil {
		return err
	}
	old := rulesetSource{before.SourceType, before.Source}
	if err := old.check(record.Repo, "before.source_type", "before.source"); err != nil {
		return err
	}
	if !old.matches(current) {
		return fmt.Errorf("before.source_type and before.source name %s %q while ruleset.source_type and ruleset.source name %s %q for ruleset %d",
			old.kind, old.name, current.kind, current.name, before.ID)
	}

	corroborated := current.kind == "Repository"
	hasOrganization := current.kind == "Organization"
	// A branch rule from a different, identified ruleset is evidence for the policy check.
	// Rows that name the same ruleset ID must agree on its origin.
	sources := map[int64]rulesetSource{record.Ruleset.ID: current}
	for i, rule := range *record.MainRules {
		at := fmt.Sprintf("main_rules[%d]", i)
		if rule.RulesetID <= 0 {
			return fmt.Errorf("recording is missing a positive %s.ruleset_id", at)
		}
		if strings.TrimSpace(rule.Type) == "" {
			return fmt.Errorf("recording is missing %s.type", at)
		}
		source := rulesetSource{rule.SourceType, rule.Source}
		if err := source.check(record.Repo, at+".ruleset_source_type", at+".ruleset_source"); err != nil {
			return err
		}
		if seen, ok := sources[rule.RulesetID]; ok && !source.matches(seen) {
			return fmt.Errorf("%s.ruleset_source_type and %s.ruleset_source name %s %q while another observation names %s %q for ruleset %d",
				at, at, source.kind, source.name, seen.kind, seen.name, rule.RulesetID)
		}
		sources[rule.RulesetID] = source
		corroborated = corroborated || source.kind == "Repository"
		hasOrganization = hasOrganization || source.kind == "Organization"
	}
	if !corroborated {
		if hasOrganization {
			owner, _, _ := strings.Cut(record.Repo, "/")
			return fmt.Errorf("Organization ruleset sources corroborate repository owner %q but cannot corroborate repo %q", owner, record.Repo)
		}
		return fmt.Errorf("Enterprise ruleset sources do not corroborate repo %q", record.Repo)
	}
	return nil
}

func (record *requiredSetRecord) bindBranchObservation(field string, scope *branchObservation) error {
	switch {
	case scope == nil:
		return fmt.Errorf("recording is missing %s (repository and branch used for the GitHub request)", field)
	case strings.TrimSpace(scope.Repo) == "":
		return fmt.Errorf("recording is missing %s.repo", field)
	case !strings.EqualFold(scope.Repo, record.Repo):
		return fmt.Errorf("%s.repo %q differs from recorded repo %q", field, scope.Repo, record.Repo)
	case strings.TrimSpace(scope.Branch) == "":
		return fmt.Errorf("recording is missing %s.branch", field)
	case scope.Branch != record.Target.Branch:
		return fmt.Errorf("%s.branch %q differs from target.branch %q", field, scope.Branch, record.Target.Branch)
	}
	return nil
}

func (record *requiredSetRecord) bindWorkflow() error {
	w := record.CIWorkflow
	target := record.Target
	switch {
	case strings.TrimSpace(w.Text) == "":
		return fmt.Errorf("ci_workflow.text: the record holds no text for %s", target.Workflow)
	case strings.TrimSpace(w.Path) == "":
		return errors.New("recording is missing ci_workflow.path")
	case strings.TrimSpace(w.Ref) == "":
		return errors.New("recording is missing ci_workflow.ref")
	case strings.TrimSpace(w.SHA) == "":
		return errors.New("recording is missing ci_workflow.sha")
	case strings.TrimSpace(w.Repo) == "":
		return errors.New("recording is missing ci_workflow.repo")
	case !strings.EqualFold(w.Repo, record.Repo):
		return fmt.Errorf("ci_workflow.repo %q differs from recorded repo %q", w.Repo, record.Repo)
	case w.Path != target.Workflow || w.Ref != target.Branch:
		return fmt.Errorf("ci_workflow.path and ci_workflow.ref: the record holds %s at %s, not %s at %s",
			w.Path, w.Ref, target.Workflow, target.Branch)
	}
	if blob := gitBlobSHA(w.Text); blob != w.SHA {
		return fmt.Errorf("ci_workflow.sha: recorded %s at %s whose git blob hash is %s, not its sha %s", w.Path, w.Ref, blob, w.SHA)
	}
	return nil
}

func (target requiredSetTarget) checkApp(check string) int64 {
	if check == mergebot.CICheck {
		return target.CIAppID
	}
	return target.MergeBotAppID
}

type cutoverCheck struct {
	app      int64
	required bool
}

type requiredSetProfile struct {
	from, to  string
	trigger   bool
	unwritten bool
}

var requiredSetProfiles = map[string]requiredSetProfile{
	"cutover":                    {from: mergebot.CICheck, to: checknames.MergeBotCheck, trigger: true},
	"trigger-removed":            {from: mergebot.CICheck, to: checknames.MergeBotCheck},
	"cutover-rollback":           {from: checknames.MergeBotCheck, to: mergebot.CICheck, trigger: true},
	"cutover-rollback-unwritten": {from: mergebot.CICheck, to: mergebot.CICheck, trigger: true, unwritten: true},
}

func (target requiredSetTarget) wants(check string, dispatchApp int64) map[string]cutoverCheck {
	return map[string]cutoverCheck{
		check:                                {app: target.checkApp(check), required: true},
		checknames.DispatchVerificationCheck: {app: dispatchApp},
	}
}

func requiredSetProfileNames() string {
	return strings.Join(slices.Sorted(maps.Keys(requiredSetProfiles)), ", ")
}

type rulesetEntry struct {
	Type       string         `json:"type"`
	Parameters ruleParameters `json:"parameters" strict:"optional"`
}

type ruleParameters struct {
	RequiredChecks               []requiredCheck `json:"required_status_checks" strict:"optional"`
	StrictPolicy                 *bool           `json:"strict_required_status_checks_policy" strict:"optional"`
	AllowedMergeMethods          []string        `json:"allowed_merge_methods" strict:"optional"`
	RequiredApprovingReviewCount *int            `json:"required_approving_review_count" strict:"optional"`
	RequireCodeOwnerReview       *bool           `json:"require_code_owner_review" strict:"optional"`
	RequireLastPushApproval      *bool           `json:"require_last_push_approval" strict:"optional"`
	MaxBuild                     *int            `json:"max_entries_to_build" strict:"optional"`
	MaxMerge                     *int            `json:"max_entries_to_merge" strict:"optional"`
	GroupingStrategy             *string         `json:"grouping_strategy" strict:"optional"`
	MergeMethod                  *string         `json:"merge_method" strict:"optional"`
	MinMerge                     *int            `json:"min_entries_to_merge" strict:"optional"`
	MinWaitMinutes               *int            `json:"min_entries_to_merge_wait_minutes" strict:"optional"`
	CheckTimeoutMinutes          *int            `json:"check_response_timeout_minutes" strict:"optional"`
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
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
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
	target := o.requiredSet
	if err := target.readRulesetID(r.Before); err != nil {
		return err
	}
	repo, err := getRequiredSetResponse[struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch,omitempty"`
	}](ctx, c, "repository", "/repos/"+o.repo)
	if err != nil {
		return err
	}
	if !repoName.MatchString(repo.FullName) {
		return fmt.Errorf("GitHub did not name the canonical repository for %s", o.repo)
	}
	r.Repo = repo.FullName
	repoPath := "/repos/" + r.Repo
	if target.Branch == "" {
		if repo.DefaultBranch == "" {
			return fmt.Errorf("GitHub did not name a default branch for %s. Give --branch to select one", r.Repo)
		}
		target.Branch = repo.DefaultBranch
	}
	r.Target = &target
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
	r.Ruleset, err = getRequiredSetResponse[ruleset](ctx, c, "ruleset", fmt.Sprintf("%s/rulesets/%d", repoPath, target.RulesetID))
	if err != nil {
		return err
	}
	scope := branchObservation{Repo: r.Repo, Branch: target.Branch}
	rules, err := pageList[branchRule](ctx, c, repoPath+"/rules/branches/"+url.PathEscape(scope.Branch), "")
	if err != nil {
		return err
	}
	if rules == nil {
		rules = []branchRule{}
	}
	r.MainRules = &rules
	r.MainRulesScope = &scope
	protection, protectionErr := readBranchProtection(ctx, c, scope.Repo, scope.Branch)
	r.MainProtectionScope = &scope
	if protectionErr == nil {
		r.MainProtection = &protection
	} else {
		r.MainProtectionReadError = protectionErr.Error()
	}
	contents := url.URL{Path: repoPath + "/contents/" + target.Workflow, RawQuery: url.Values{"ref": {scope.Branch}}.Encode()}
	file, err := getRequiredSetResponse[struct {
		Path     string `json:"path"`
		SHA      string `json:"sha"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}](ctx, c, "ci_workflow", contents.String())
	if err != nil {
		return err
	}
	if file.Encoding != "base64" || file.Content == "" {
		return fmt.Errorf("GitHub sent no content for %s on %s (encoding %q)", target.Workflow, target.Branch, file.Encoding)
	}
	text, err := base64.StdEncoding.DecodeString(file.Content)
	if err != nil {
		return fmt.Errorf("%s on %s is not valid base64", target.Workflow, target.Branch)
	}
	r.CIWorkflow = workflowFile{Repo: scope.Repo, Path: file.Path, Ref: scope.Branch, SHA: file.SHA, Text: string(text)}
	return nil
}

func readBranchProtection(ctx context.Context, c *apiClient, repo, branch string) (branchProtection, error) {
	path := "/repos/" + repo + "/branches/" + url.PathEscape(branch) + "/protection"
	body, _, status, err := c.requestWithStatus(ctx, http.MethodGet, path, nil)
	var answer *statusError
	switch {
	case errors.As(err, &answer):
		status, body = answer.status, answer.body
		if status != http.StatusNotFound {
			return branchProtection{HTTPStatus: status, protectionResponse: protectionResponse{Message: answer.message}}, nil
		}
	case err != nil:
		return branchProtection{}, fmt.Errorf("main_protection: %w", err)
	}
	protection := branchProtection{HTTPStatus: status}
	if status == http.StatusOK || status == http.StatusNotFound {
		protection.protectionResponse, err = decodeRequiredSetResponse[protectionResponse]("main_protection", body)
	}
	return protection, err
}

func gitBlobSHA(text string) string {
	h := sha1.New()
	_, _ = fmt.Fprintf(h, "blob %d\x00", len(text))
	_, _ = io.WriteString(h, text)
	return hex.EncodeToString(h.Sum(nil))
}

func requiredContexts(rules ruleset) ([]string, error) {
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
	profile := requiredSetProfiles[r.Profile]
	var dispatchApp int64
	dispatchAppInput := "unset"
	if r.DispatchAppID != nil {
		dispatchApp = *r.DispatchAppID
		dispatchAppInput = strconv.FormatInt(dispatchApp, 10)
	}
	target := r.Target
	out.summary = append(out.summary,
		fmt.Sprintf("ruleset: %d on %s (%s)", target.RulesetID, target.Branch, r.Repo),
		"profile: "+r.Profile, "workflow: "+target.Workflow)
	if contexts, err := requiredContexts(r.Ruleset); err != nil {
		out.unread("%v", err)
		out.summary = append(out.summary, "required checks: unread")
	} else {
		out.summary = append(out.summary, "required checks: "+strings.Join(contexts, ", "))
	}
	if !out.judged(func() {
		if r.MainProtectionReadError != "" {
			out.unread("%s", r.MainProtectionReadError)
		} else {
			target.checkBranchProtection(&out, r.MainProtection)
		}
	}) {
		out.summary = append(out.summary, "classic branch protection: unread")
	}
	switch {
	case r.Ruleset.Enforcement == "":
		out.unread("ruleset %d records no enforcement", target.RulesetID)
	case r.Ruleset.Enforcement != "active":
		out.fail("ruleset %d enforcement is %s, not active, so GitHub requires none of its checks", target.RulesetID, r.Ruleset.Enforcement)
	}
	out.summary = append(out.summary, fmt.Sprintf("expected Apps: --ci-app-id=%d --merge-bot-app-id=%d DISPATCH_APP_ID=%s",
		target.CIAppID, target.MergeBotAppID, dispatchAppInput))
	after := target.wants(profile.to, dispatchApp)
	rulesetRequiresVerification := checkCutoverSet(&out, "ruleset", requiredChecksOf(r.Ruleset), after, dispatchApp)
	branchRequiresVerification := target.checkBranchRules(&out, r.MainRules, r.Ruleset, after, dispatchApp)
	target.checkRulesetSettings(&out, r.Ruleset, rulesetRequiresVerification && branchRequiresVerification)
	if len(r.Ruleset.BypassActors) == 0 {
		out.unread("no bypass actor was read from ruleset.bypass_actors")
	} else {
		checkBypassActors(&out, r.Ruleset)
	}
	target.checkBefore(&out, r, r.beforeRuleset, profile, dispatchApp)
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
		out.unread("%s: %v", target.Workflow, workflowErr)
		return out
	}
	out.summary = append(out.summary, fmt.Sprintf("%s at %s (blob %s) triggers: %s", target.Workflow, r.CIWorkflow.Ref, r.CIWorkflow.SHA, strings.Join(triggers, ", ")))
	target.checkPullRequestWorkflow(&out, jobs, triggers, triggerConfig, r.Profile, profile.trigger)
	return out
}

type evidenceShape struct {
	kind        reflect.Kind
	required    map[string]evidenceShape
	optional    map[string]evidenceShape
	items       *evidenceShape
	allowEmpty  bool
	requireBoth bool
}

var (
	evidenceText   = evidenceShape{kind: reflect.String}
	evidenceBool   = evidenceShape{kind: reflect.Bool}
	evidenceNumber = evidenceShape{kind: reflect.Float64}
)

func evidenceListOf(item evidenceShape, allowEmpty bool) evidenceShape {
	return evidenceShape{kind: reflect.Slice, items: &item, allowEmpty: allowEmpty}
}

func evidenceObject(fields map[string]evidenceShape) evidenceShape {
	return evidenceShape{kind: reflect.Map, required: fields}
}

func (shape evidenceShape) field(key string) evidenceShape {
	if required, ok := shape.required[key]; ok {
		return required
	}
	return shape.optional[key]
}

func (shape evidenceShape) keys(left, right map[string]any) []string {
	keys := unionKeys(left, right)
	for key := range shape.required {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func (shape evidenceShape) read(value any) bool {
	if value == nil {
		return false
	}
	if shape.kind != reflect.Invalid && reflect.TypeOf(value).Kind() != shape.kind {
		return false
	}
	switch value := value.(type) {
	case string:
		return strings.TrimSpace(value) != ""
	case []any:
		return len(value) > 0 || shape.allowEmpty
	case map[string]any:
		return len(value) > 0 || len(shape.required) > 0
	}
	return true
}

func (shape evidenceShape) hasEvidence(value any) bool {
	if !shape.read(value) {
		return false
	}
	switch value := value.(type) {
	case []any:
		var item evidenceShape
		if shape.items != nil {
			item = *shape.items
		}
		return len(value) == 0 || slices.ContainsFunc(value, item.hasEvidence)
	case map[string]any:
		for key, child := range value {
			if shape.field(key).hasEvidence(child) {
				return true
			}
		}
		return false
	default:
		return true
	}
}

func (shape evidenceShape) compareDifferent(at string, left, right any) (bool, string) {
	if !shape.hasEvidence(left) && !shape.hasEvidence(right) {
		return false, at
	}
	return false, ""
}

// Compare each field where agreement would be claimed. A required field comes
// from the shape even when neither observation includes its key. New fields
// and list entries that either observation supplies use the same comparison.
func (shape evidenceShape) compare(at string, left, right any) (equal bool, unread string) {
	leftRead, rightRead := shape.read(left), shape.read(right)
	if !leftRead && !rightRead || shape.requireBoth && (!leftRead || !rightRead) {
		return false, at
	}
	if !leftRead || !rightRead {
		return shape.compareDifferent(at, left, right)
	}
	switch left := left.(type) {
	case map[string]any:
		rightMap, ok := right.(map[string]any)
		if !ok {
			return shape.compareDifferent(at, left, right)
		}
		equal = true
		for _, key := range shape.keys(left, rightMap) {
			same, missing := shape.field(key).compare(strictPath(at, key), left[key], rightMap[key])
			if missing != "" {
				return false, missing
			}
			equal = equal && same
		}
		return equal, ""
	case []any:
		rightList, ok := right.([]any)
		if !ok || len(left) != len(rightList) {
			return shape.compareDifferent(at, left, right)
		}
		var item evidenceShape
		if shape.items != nil {
			item = *shape.items
		}
		equal = true
		for i, value := range left {
			same, missing := item.compare(fmt.Sprintf("%s[%d]", at, i), value, rightList[i])
			if missing != "" {
				return false, missing
			}
			equal = equal && same
		}
		return equal, ""
	default:
		return reflect.DeepEqual(left, right), ""
	}
}

func requireBoth(shape evidenceShape) evidenceShape {
	shape.requireBoth = true
	return shape
}

var branchSelector = requireBoth(evidenceObject(map[string]evidenceShape{
	"include": requireBoth(evidenceListOf(evidenceText, false)),
	"exclude": requireBoth(evidenceListOf(evidenceText, true)),
}))

var branchConditions = requireBoth(evidenceObject(map[string]evidenceShape{"ref_name": branchSelector}))

// GitHub's repository rule types determine which keys are required even when
// every response omits them. Unfamiliar rule types have no such contract here.
func ruleParameterShape(kind string) (evidenceShape, bool) {
	switch kind {
	case "creation", "deletion", "non_fast_forward", "required_linear_history", "required_signatures", "license_compliance_scanning":
		return evidenceShape{}, true
	case "required_status_checks":
		return evidenceObject(map[string]evidenceShape{"strict_required_status_checks_policy": evidenceBool}), true
	case "pull_request":
		actor := evidenceObject(map[string]evidenceShape{"id": evidenceNumber, "type": evidenceText})
		dismissal := evidenceObject(map[string]evidenceShape{"enabled": evidenceBool})
		dismissal.optional = map[string]evidenceShape{"allowed_actors": evidenceListOf(actor, true)}
		reviewer := evidenceObject(map[string]evidenceShape{
			"reviewer": actor, "minimum_approvals": evidenceNumber, "file_patterns": evidenceListOf(evidenceText, false),
		})
		shape := evidenceObject(map[string]evidenceShape{
			"allowed_merge_methods":             evidenceListOf(evidenceText, false),
			"dismiss_stale_reviews_on_push":     evidenceBool,
			"require_code_owner_review":         evidenceBool,
			"require_last_push_approval":        evidenceBool,
			"required_approving_review_count":   evidenceNumber,
			"required_review_thread_resolution": evidenceBool,
		})
		shape.optional = map[string]evidenceShape{
			"dismissal_restriction": dismissal,
			"required_reviewers":    evidenceListOf(reviewer, true),
			"proof_of_presence":     evidenceObject(map[string]evidenceShape{"required_authentication_level": evidenceText}),
		}
		return shape, true
	case "commit_message_pattern", "commit_author_email_pattern", "committer_email_pattern", "branch_name_pattern", "tag_name_pattern":
		return evidenceObject(map[string]evidenceShape{"operator": evidenceText, "pattern": evidenceText}), true
	case "update":
		return evidenceObject(map[string]evidenceShape{"update_allows_fetch_and_merge": evidenceBool}), true
	case "required_deployments":
		return evidenceObject(map[string]evidenceShape{"required_deployment_environments": evidenceListOf(evidenceText, false)}), true
	case "code_scanning":
		tool := evidenceObject(map[string]evidenceShape{
			"alerts_threshold": evidenceText, "security_alerts_threshold": evidenceText, "tool": evidenceText,
		})
		return evidenceObject(map[string]evidenceShape{"code_scanning_tools": evidenceListOf(tool, false)}), true
	case "code_quality":
		return evidenceObject(map[string]evidenceShape{"severity": evidenceText}), true
	case "code_coverage", "copilot_code_review":
		return evidenceObject(nil), true
	case "file_path_restriction":
		shape := evidenceObject(map[string]evidenceShape{"restricted_file_paths": evidenceListOf(evidenceText, false)})
		shape.optional = map[string]evidenceShape{"ignored_file_paths": evidenceListOf(evidenceText, true)}
		return shape, true
	case "max_file_path_length":
		return evidenceObject(map[string]evidenceShape{"max_file_path_length": evidenceNumber}), true
	case "file_extension_restriction":
		return evidenceObject(map[string]evidenceShape{"restricted_file_extensions": evidenceListOf(evidenceText, false)}), true
	case "max_file_size":
		shape := evidenceObject(map[string]evidenceShape{"max_file_size": evidenceNumber})
		shape.optional = map[string]evidenceShape{"ignored_file_paths": evidenceListOf(evidenceText, true)}
		return shape, true
	default:
		return evidenceShape{}, false
	}
}

func compareRuleParameters(out *result, at, kind string, left, right map[string]any, different func(key string, left, right any)) {
	if kind == "merge_queue" || kind == "workflows" {
		return // The policy already refuses these rules.
	}
	shape, known := ruleParameterShape(kind)
	switch {
	case !known:
		out.unread("%s has no parameter schema for rule type %s", at, kind)
		return
	case shape.kind == reflect.Map && len(left) == 0 && len(right) == 0 && kind != "required_status_checks":
		out.unread("%s enumerated no parameters for %s", at, kind)
	}
	for _, key := range shape.keys(left, right) {
		same, missing := shape.field(key).compare(strictPath(at, key), left[key], right[key])
		switch {
		case missing != "":
			out.unread("no evidence was read from either observation of %s", missing)
		case !same:
			different(key, left[key], right[key])
		}
	}
}

func (target requiredSetTarget) checkBefore(out *result, r *requiredSetRecord, before ruleset, profile requiredSetProfile, dispatchApp int64) {
	change := intendedChange(profile)
	for _, field := range []struct{ name, now, was string }{
		{"name", r.Ruleset.Name, before.Name},
		{"enforcement", r.Ruleset.Enforcement, before.Enforcement},
	} {
		same, missing := requireBoth(evidenceText).compare("ruleset."+field.name, field.now, field.was)
		switch {
		case missing != "" && strings.TrimSpace(field.now) != "":
			out.unread("recording is missing before.%s", field.name)
		case missing != "":
			out.unread("recording is missing %s", missing)
		case !same:
			out.fail("ruleset %d has %s %q, and the --before record has %q; the profile %s changes %s", target.RulesetID, field.name, field.now, field.was, r.Profile, change)
		}
	}
	nowConditions, beforeConditions := rawValue(r.Ruleset.Conditions), rawValue(before.Conditions)
	same, missing := branchConditions.compare("conditions", nowConditions, beforeConditions)
	switch {
	case missing != "" && beforeConditions == nil && nowConditions != nil:
		out.unread("the --before record holds no conditions for comparison: %s was not read", missing)
	case missing != "":
		out.unread("ruleset %d's conditions are unread: %s was not read", target.RulesetID, missing)
	case !same:
		out.fail("ruleset %d has conditions %s, and the --before record has %s; the profile %s changes %s", target.RulesetID, jsonValue(nowConditions), jsonValue(beforeConditions), r.Profile, change)
	}
	switch {
	case len(before.BypassActors) == 0:
		out.unread("no bypass actor was read from before.bypass_actors")
	case len(r.Ruleset.BypassActors) > 0 && bypassList(r.Ruleset.BypassActors) != bypassList(before.BypassActors):
		out.fail("ruleset %d's bypass_actors are %s, and the --before record's are %s; the profile %s changes %s", target.RulesetID, bypassList(r.Ruleset.BypassActors), bypassList(before.BypassActors), r.Profile, change)
	}
	now, was := rulesByType(r.Ruleset), rulesByType(before)
	for _, kind := range unionKeys(now, was) {
		if len(now[kind]) != len(was[kind]) {
			out.fail("ruleset %d has %d %s rules, and the --before record has %d", target.RulesetID, len(now[kind]), kind, len(was[kind]))
			continue
		}
		for i := range now[kind] {
			current, recorded := now[kind][i].Parameters.values(), was[kind][i].Parameters.values()
			if kind == "required_status_checks" {
				delete(current, "required_status_checks")
				delete(recorded, "required_status_checks")
			}
			compareRuleParameters(out, fmt.Sprintf("ruleset %s[%d].parameters", kind, i), kind, current, recorded, func(key string, got, old any) {
				out.fail("ruleset %d's %s rule has %s %s, and the --before record has %s; the profile %s changes %s", target.RulesetID, kind, key, jsonValue(got), jsonValue(old), r.Profile, change)
			})
		}
	}
	recordedChecks := requiredChecksOf(before)
	if len(recordedChecks) == 0 {
		out.unread("the --before record enumerated no required checks")
	} else {
		checkCutoverSet(out, "the --before record", recordedChecks, target.wants(profile.from, dispatchApp), dispatchApp)
		expected := slices.Clone(recordedChecks)
		if !profile.unwritten {
			expected = slices.DeleteFunc(expected, func(check requiredCheck) bool { return check.Context == profile.from })
			expected = append(expected, target.wantCheck(profile.to))
		}
		if got := requiredChecksOf(r.Ruleset); checkList(got) != checkList(expected) {
			out.fail("ruleset %d requires %s; from the --before record's %s, the profile %s allows exactly %s", target.RulesetID, checkList(got), checkList(recordedChecks), r.Profile, checkList(expected))
		}
	}
	if !profile.unwritten {
		return
	}
	switch {
	case r.Ruleset.UpdatedAt == nil || before.UpdatedAt == nil:
		out.unread("ruleset %d's updated_at is unread, now or in the --before record, so a write after the record cannot be ruled out", target.RulesetID)
	case r.Ruleset.UpdatedAt.After(*before.UpdatedAt):
		out.fail("ruleset %d was written at %s, after the --before record's %s, so it is not the ruleset of a rollback that wrote nothing", target.RulesetID, r.Ruleset.UpdatedAt.Format(time.RFC3339), before.UpdatedAt.Format(time.RFC3339))
	}
	out.summary = append(out.summary, fmt.Sprintf("--before-taken=%s --rollback-started=%s",
		r.BeforeTaken.Format(time.RFC3339Nano), r.RollbackStarted.Format(time.RFC3339Nano)))
	if r.BeforeTaken.After(*r.RollbackStarted) {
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

func requiresVerificationAnywhere(r *requiredSetRecord, before ruleset) bool {
	checks := append(requiredChecksOf(r.Ruleset), requiredChecksOf(before)...)
	if r.MainRules != nil {
		for _, rule := range *r.MainRules {
			checks = append(checks, rule.Parameters.RequiredChecks...)
		}
	}
	return slices.ContainsFunc(checks, func(check requiredCheck) bool { return check.Context == checknames.DispatchVerificationCheck })
}

func (target requiredSetTarget) wantCheck(check string) requiredCheck {
	app := target.checkApp(check)
	return requiredCheck{Context: check, IntegrationID: &app}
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

func (target requiredSetTarget) checkRulesetSettings(out *result, rules ruleset, requiresVerification bool) {
	linear, pullRequest, deletion, nonFastForward := false, false, false, false
	var reviews *int
	for _, rule := range rules.Rules {
		switch rule.Type {
		case "merge_queue":
			out.fail("ruleset %d has a merge_queue rule, so GitHub's merge queue, not the merge bot, merges into %s", rules.ID, target.Branch)
		case "required_status_checks":
			switch strict := rule.Parameters.StrictPolicy; {
			case strict == nil:
				out.unread("ruleset %d records no strict_required_status_checks_policy", rules.ID)
			case *strict:
				out.fail("ruleset %d's strict_required_status_checks_policy is true, so GitHub refuses a pull request whose branch is behind %s", rules.ID, target.Branch)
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
		out.fail("ruleset %d has no deletion rule, so %s can be deleted", rules.ID, target.Branch)
	}
	if !nonFastForward {
		out.fail("ruleset %d has no non_fast_forward rule, so %s can be force-pushed", rules.ID, target.Branch)
	}
	switch {
	case !pullRequest:
		out.fail("ruleset %d has no pull_request rule, so it allows every merge method, not squash alone", rules.ID)
	case reviews == nil:
		out.unread("ruleset %d's pull_request rule records no required_approving_review_count", rules.ID)
	case *reviews < 0 || *reviews > 1:
		out.fail("ruleset %d's pull_request rule requires %d approving reviews; the cutover allows only 0 or 1", rules.ID, *reviews)
	case *reviews == 0 && !requiresVerification:
		out.fail("ruleset %d's pull_request rule requires %d approving reviews while the Dispatch check is not required from its own App on %s", rules.ID, *reviews, target.Branch)
	}
}

func (target requiredSetTarget) checkBranchRules(out *result, rules *[]branchRule, recorded ruleset, want map[string]cutoverCheck, dispatchApp int64) bool {
	rulesetIDs := make(map[int64]struct{})
	var checks []requiredCheck
	fromRuleset := map[string][]branchRule{}
	for _, rule := range *rules {
		rulesetIDs[rule.RulesetID] = struct{}{}
		switch rule.Type {
		case "merge_queue":
			out.fail("%s has a merge_queue rule from ruleset %d, so GitHub's merge queue, not the merge bot, merges into %s", target.Branch, rule.RulesetID, target.Branch)
		case "workflows":
			out.fail("%s has a workflows rule from ruleset %d, which requires workflow runs outside the cutover's required checks", target.Branch, rule.RulesetID)
		}
		if rule.RulesetID != target.RulesetID {
			out.fail("%s has a %s rule from ruleset %d, not only rules from ruleset %d", target.Branch, rule.Type, rule.RulesetID, target.RulesetID)
			continue
		}
		if rule.Type == "required_status_checks" {
			checks = append(checks, rule.Parameters.RequiredChecks...)
		}
		fromRuleset[rule.Type] = append(fromRuleset[rule.Type], rule)
	}
	if len(rulesetIDs) > 1 {
		out.fail("%s has rules from multiple rulesets %v; the audit expects only ruleset %d",
			target.Branch, slices.Sorted(maps.Keys(rulesetIDs)), target.RulesetID)
	}
	inRuleset := rulesByType(recorded)
	for _, kind := range unionKeys(fromRuleset, inRuleset) {
		if len(fromRuleset[kind]) != len(inRuleset[kind]) {
			out.fail("%s holds %d %s rules from ruleset %d, and the ruleset has %d, so GitHub does not apply the ruleset to %s as recorded", target.Branch, len(fromRuleset[kind]), kind, target.RulesetID, len(inRuleset[kind]), target.Branch)
			continue
		}
		for i := range fromRuleset[kind] {
			onMain, inRecord := checkSet(jsonValues(fromRuleset[kind][i].Parameters)), checkSet(inRuleset[kind][i].Parameters.values())
			compareRuleParameters(out, fmt.Sprintf("main_rules %s[%d].parameters", kind, i), kind, onMain, inRecord, func(key string, onBranch, inRuleset any) {
				out.fail("%s's %s rule from ruleset %d has %s %s, and the ruleset has %s", target.Branch, kind, target.RulesetID, key, jsonValue(onBranch), jsonValue(inRuleset))
			})
		}
	}
	return checkCutoverSet(out, target.Branch, checks, want, dispatchApp)
}

func (target requiredSetTarget) checkBranchProtection(out *result, protection *branchProtection) {
	switch {
	case protection == nil:
		out.unread("the record holds no classic branch protection for %s", target.Branch)
		return
	case protection.HTTPStatus == http.StatusNotFound && protection.Message == "Branch not protected":
		switch {
		case protection.RequiredStatusChecks != nil:
			out.unread(`HTTP 404 "Branch not protected" conflicts with main_protection.required_status_checks`)
			return
		case protection.Enabled != nil && *protection.Enabled:
			out.unread(`HTTP 404 "Branch not protected" conflicts with main_protection.enabled`)
			return
		}
		out.summary = append(out.summary, `classic branch protection: HTTP 404 "Branch not protected"`)
		return
	case protection.HTTPStatus != http.StatusOK:
		out.unread("%s's classic branch protection is unreadable: HTTP %d %q", target.Branch, protection.HTTPStatus, protection.Message)
		return
	case protection.Enabled != nil && !*protection.Enabled:
		out.summary = append(out.summary, "classic branch protection: HTTP 200 with enabled=false")
		return
	case protection.RequiredStatusChecks == nil:
		out.summary = append(out.summary, "classic branch protection: HTTP 200 with no required_status_checks object")
		return
	}
	status := protection.RequiredStatusChecks
	switch {
	case status.Contexts == nil && status.Checks == nil:
		out.unread("no required status check was read from the branch protection response (missing main_protection.required_status_checks.contexts and checks)")
		return
	case status.Contexts == nil:
		out.unread("recording is missing main_protection.required_status_checks.contexts")
		return
	case status.Checks == nil:
		out.unread("recording is missing main_protection.required_status_checks.checks")
		return
	}
	names := slices.Clone(status.Contexts)
	for _, check := range status.Checks {
		names = append(names, check.Context)
	}
	if len(names) == 0 {
		out.unread("no required status check was read from the branch protection response")
		return
	}
	if slices.ContainsFunc(names, func(name string) bool { return strings.TrimSpace(name) == "" }) {
		out.unread("the branch protection response contains a required status check with no name")
		return
	}
	slices.Sort(names)
	out.fail("%s's classic branch protection requires status checks %s, beside ruleset %d", target.Branch, strings.Join(slices.Compact(names), ", "), target.RulesetID)
}

func checkCutoverSet(out *result, source string, checks []requiredCheck, wants map[string]cutoverCheck, dispatchApp int64) (requiresVerification bool) {
	if len(checks) == 0 {
		out.unread("no required status checks were read from %s", source)
		return false
	}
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
		return mapping{}, errors.New("the workflow enumerated no jobs (missing jobs: key)")
	}
	jobs, err := mappingPairs(node)
	if err != nil {
		return mapping{}, fmt.Errorf("its jobs: %w", err)
	}
	if len(jobs.keys) == 0 {
		return mapping{}, errors.New("the workflow enumerated no jobs")
	}
	return jobs, nil
}

const stagingBranches = "automation/merge-bot/**"

func (target requiredSetTarget) checkPullRequestWorkflow(out *result, jobs mapping, triggers []string, triggerConfig map[string]*yaml.Node, profile string, wantStagingPush bool) {
	var hasPullRequest, hasPush, hasStagingPush bool
	for _, event := range triggers {
		switch event {
		case "pull_request":
			hasPullRequest = true
		case "push":
			hasPush = true
			staging, alone, err := stagingPushFilter(triggerConfig["push"])
			hasStagingPush = staging
			switch {
			case err != nil:
				out.unread("%s's push trigger: %v", target.Workflow, err)
			case !alone:
				out.fail("%s has a push trigger other than branches: ['%s'] alone", target.Workflow, stagingBranches)
			}
		default:
			out.fail("%s has a %s trigger; the pull-request workflow permits only pull_request and pushes to %s", target.Workflow, event, stagingBranches)
		}
	}
	if !hasPullRequest {
		out.fail("%s has no pull_request trigger", target.Workflow)
	}
	switch {
	case wantStagingPush && !hasStagingPush:
		out.fail("%s has no push trigger for %s, so no merge bot staging push starts its run", target.Workflow, stagingBranches)
	case !wantStagingPush && hasPush:
		out.fail("%s has a push trigger, but under the profile %s it has none", target.Workflow, profile)
	}
	if jobs.values[mergebot.CICheck] == nil {
		out.fail("%s has no job %s", target.Workflow, mergebot.CICheck)
	}
	for _, key := range jobs.keys {
		job := key.Value
		fields, err := mappingPairs(jobs.values[job])
		if err != nil {
			out.unread("%s job %q: %v", target.Workflow, job, err)
			continue
		}
		if len(fields.keys) == 0 {
			out.unread("%s job %q enumerated no fields", target.Workflow, job)
			continue
		}
		if fields.values["needs"] != nil {
			out.fail("%s job %q must not depend on other jobs", target.Workflow, job)
		}
		if job != mergebot.CICheck {
			out.fail("%s has unexpected job %q; a staging push's run must list ci alone, since GitHub lists a skipped job too", target.Workflow, job)
			continue
		}
		target.checkCIJob(out, job, fields, triggerConfig["pull_request"])
	}
}

const (
	ciReadyCondition = "github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft"
	ciReadyName      = "${{ (" + ciReadyCondition + ") && 'ci' || 'ci (not run)' }}"
)

var defaultPullRequestTypes = []string{"opened", "synchronize", "reopened"}

func (target requiredSetTarget) checkCIJob(out *result, job string, fields mapping, pullRequest *yaml.Node) {
	name, condition := fields.values["name"], fields.values["if"]
	draftName := yamlStringIs(name, ciReadyName)
	switch {
	case draftName:
		if !yamlStringIs(condition, ciReadyCondition) {
			out.fail("%s job %q is named %s only on a staging push or a pull request that is not a draft, so it must run with if: %s", target.Workflow, job, mergebot.CICheck, ciReadyCondition)
		}
	case name != nil && !yamlStringIs(name, mergebot.CICheck):
		out.fail("%s job %q must keep the check name %q, or skip only a draft under the name %s", target.Workflow, job, mergebot.CICheck, ciReadyName)
	case yamlStringIs(condition, ciReadyCondition):
		out.fail("%s job %q skips a draft under the check name %q, which GitHub reports as a passing check; name it %s", target.Workflow, job, mergebot.CICheck, ciReadyName)
	case condition != nil:
		out.fail("%s job %q must run on every pull request and every push to %s, with no if, or skip only a draft with if: %s", target.Workflow, job, stagingBranches, ciReadyCondition)
	}
	want := slices.Clone(defaultPullRequestTypes)
	if draftName {
		want = append(want, "ready_for_review")
	}
	target.checkPullRequestTrigger(out, job, pullRequest, want)
}

func (target requiredSetTarget) checkPullRequestTrigger(out *result, job string, trigger *yaml.Node, want []string) {
	var filters mapping
	if trigger != nil && (trigger.Kind != yaml.ScalarNode || trigger.ShortTag() != "!!null") {
		var err error
		if filters, err = mappingPairs(trigger); err != nil {
			out.unread("%s's pull_request trigger: %v", target.Workflow, err)
			return
		}
	}
	for _, key := range filters.keys {
		switch key.Value {
		case "types":
		case "branches", "branches-ignore", "paths", "paths-ignore":
			out.fail("%s's pull_request trigger has a %s filter, but job %q must run for every pull request into %s, so the trigger takes no branch or path filter", target.Workflow, key.Value, job, target.Branch)
		default:
			out.unread("%s's pull_request trigger has the key %q, which this check does not read", target.Workflow, key.Value)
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
		out.unread("%s's pull_request trigger: its types are not a string or a list of strings", target.Workflow)
	case len(types) == 0:
		out.unread("%s's pull_request trigger enumerated no types", target.Workflow)
	case len(missing) > 0:
		out.fail("%s job %q must run on the pull_request types %s, but the trigger leaves out %s", target.Workflow, job, strings.Join(want, ", "), strings.Join(missing, ", "))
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

func stagingPushFilter(push *yaml.Node) (staging, alone bool, err error) {
	if push == nil || push.Kind == yaml.ScalarNode && push.ShortTag() == "!!null" {
		return true, false, nil
	}
	filters, err := mappingPairs(push)
	if err != nil {
		return false, false, err
	}
	branches, ok := []string(nil), false
	if node := filters.values["branches"]; node != nil && node.Kind == yaml.SequenceNode {
		branches, ok = yamlStrings(node)
		if ok && len(branches) == 0 {
			return false, false, errors.New("push trigger enumerated no branches")
		}
	}
	staging = ok && slices.Contains(branches, stagingBranches)
	return staging, staging && len(filters.keys) == 1 && len(branches) == 1, nil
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
