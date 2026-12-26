package main

import (
	"bytes"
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
		value, err := evidenceJSON(before)
		if err != nil {
			return err
		}
		if err := evidenceDecision(func() { target.RulesetID = observed("before", value).field("id").positive() }); err != nil {
			return fmt.Errorf("--before records no positive ruleset ID. Give --ruleset-id or provide a ruleset with an ID: %w", err)
		}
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
	root, err := requiredSetEvidence(raw)
	if err != nil {
		if shapeErr := requiredSetShapeError(missing); shapeErr != nil {
			return "", shapeErr
		}
		return "", err
	}
	var readError string
	if err := evidenceDecision(func() { readError = root.field("read_error").optionalText() }); err != nil {
		return "", err
	}
	if readError == "" {
		if err := requiredSetShapeError(missing); err != nil {
			return "", err
		}
	}
	_, rulesGaps := decodeRequiredSetObservation[ruleset]("ruleset", recording.Ruleset)
	_, beforeGaps := decodeRequiredSetObservation[ruleset]("before", recording.Before)
	_, branchGaps := decodeRequiredSetObservation[*[]branchRule]("main_rules", recording.MainRules)
	_, protectionGaps := decodeRequiredSetObservation[*branchProtection]("main_protection", recording.MainProtection)
	for _, problems := range []gaps{rulesGaps, beforeGaps, branchGaps} {
		if i := slices.IndexFunc(problems, func(g gap) bool { return g.ambiguous }); i >= 0 {
			return "", requiredSetShapeError(problems[i : i+1])
		}
	}
	*dst.(*requiredSetRecord) = requiredSetRecord{
		replayProtectionError: requiredSetShapeError(protectionGaps),
		replayJSON:            raw,
	}
	return readError, nil
}

func (r requiredSetRecord) MarshalJSON() ([]byte, error) {
	if r.replayJSON != nil {
		return r.replayJSON, nil
	}
	type wire requiredSetRecord
	if r.liveRules == nil {
		return json.Marshal(wire(r))
	}
	return json.Marshal(struct {
		wire
		Ruleset json.RawMessage   `json:"ruleset"`
		Branch  []json.RawMessage `json:"main_rules"`
	}{wire(r), r.liveRules, r.liveBranch})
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
	raw := record.replayJSON
	if raw == nil {
		var err error
		raw, err = json.Marshal(record)
		if err != nil {
			return err
		}
	}
	root, err := requiredSetEvidence(raw)
	if err != nil {
		return err
	}
	audit, err := bindRequiredSet(root)
	if err != nil {
		return err
	}
	audit.protectionError = record.replayProtectionError
	record.audit = audit
	if o.fromFile != "" {
		supplied := make(map[string]string)
		fs.Visit(func(f *flag.Flag) { supplied[f.Name] = f.Value.String() })
		return audit.checkReplayFlags(supplied)
	}
	return nil
}
func checkRequiredSet(r *requiredSetRecord, _ options) result {
	return evidenceVerdict(func(out *result) { *out = r.audit.check() })
}

func requiredSetEvidence(raw []byte) (evidence, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value, err := readStrictJSONValue(decoder, nil, "main_protection")
	return observed("", value), err
}
func compareAuditParameters(out *result, kind string, left, right evidence, applied bool, different func(key string, left, right any)) {
	if kind == "merge_queue" || kind == "workflows" {
		return
	}
	shape, known := ruleParameterShape(kind)
	if !known {
		out.unread("%s has no parameter schema for rule type %s", left.path, kind)
		return
	}
	judgeEvidence(out, func() {
		if shape.kind != reflect.Map {
			left, right = left.parameterObject(), right.parameterObject()
		}
		if left.missing() && right.missing() && kind != "required_status_checks" {
			out.unread("%s enumerated no parameters for %s", left.path, kind)
		}
		l, r := left.object(), right.object()
		if shape.kind == reflect.Map && len(l) == 0 && len(r) == 0 && kind != "required_status_checks" {
			out.unread("%s enumerated no parameters for %s", left.path, kind)
		}
		for _, key := range shape.comparisonKeys(l, r) {
			field := shape.child(key)
			if _, required := shape.required[key]; required && (kind == "pull_request" || kind == "required_status_checks") {
				field = requireBoth(field)
			}
			lhs, rhs := left.field(key), right.field(key)
			if kind == "required_status_checks" && key == "required_status_checks" {
				if !applied {
					continue
				}
				check := evidenceObject(map[string]evidenceShape{"context": requireBoth(evidenceText)})
				check.optional = map[string]evidenceShape{"integration_id": {kind: reflect.Int64, nullable: true}}
				field = requireBoth(evidenceListOf(check, false))
				lhs, rhs = lhs.sortedList(), rhs.sortedList()
			}
			var comparison evidenceComparison
			comparison.compare(field, lhs.path, lhs, rhs)
			for _, path := range comparison.unread {
				out.unread("no evidence was read from %s", path)
			}
			if comparison.different {
				different(key, lhs.rendered(), rhs.rendered())
			}
		}
	})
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
	r.liveRules, _, err = c.request(ctx, http.MethodGet, fmt.Sprintf("%s/rulesets/%d", repoPath, target.RulesetID), nil)
	if err != nil {
		return err
	}
	_, ruleGaps := decodeRequiredSetObservation[ruleset]("ruleset", r.liveRules)
	if i := slices.IndexFunc(ruleGaps, func(g gap) bool { return g.ambiguous }); i >= 0 {
		return requiredSetShapeError(ruleGaps[i : i+1])
	}
	scope := branchObservation{Repo: r.Repo, Branch: target.Branch}
	rules, err := pageList[json.RawMessage](ctx, c, repoPath+"/rules/branches/"+url.PathEscape(scope.Branch), "")
	if err != nil {
		return err
	}
	if rules == nil {
		rules = []json.RawMessage{}
	}
	r.liveBranch = rules
	r.MainRulesScope = &scope
	protection, protectionErr := loadBranchProtection(ctx, c, scope.Repo, scope.Branch, true)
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
	return loadBranchProtection(ctx, c, repo, branch, false)
}

func loadBranchProtection(ctx context.Context, c *apiClient, repo, branch string, requireObservation bool) (branchProtection, error) {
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
		if err == nil && status == http.StatusOK && requireObservation {
			value, err := evidenceJSON(body)
			if err != nil {
				return protection, err
			}
			err = evidenceDecision(func() {
				root := observed("main_protection", value)
				if root.field("required_status_checks").missing() && root.field("enabled").missing() {
					root.field("url").require(evidenceText, "HTTP 200 did not record branch protection or required_status_checks")
				}
			})
			if err != nil {
				return protection, err
			}
		}
	}
	return protection, err
}

func gitBlobSHA(text string) string {
	h := sha1.New()
	_, _ = fmt.Fprintf(h, "blob %d\x00", len(text))
	_, _ = io.WriteString(h, text)
	return hex.EncodeToString(h.Sum(nil))
}

type evidenceShape struct {
	kind         reflect.Kind
	required     map[string]evidenceShape
	optional     map[string]evidenceShape
	items        *evidenceShape
	allowEmpty   bool
	nullable     bool
	presenceOnly bool
	requireBoth  bool
}

var (
	evidenceText   = evidenceShape{kind: reflect.String}
	evidenceBool   = evidenceShape{kind: reflect.Bool}
	evidenceNumber = evidenceShape{kind: reflect.Int64}
	objectValue    = evidenceShape{kind: reflect.Map, allowEmpty: true}
)

func evidenceListOf(item evidenceShape, allowEmpty bool) evidenceShape {
	return evidenceShape{kind: reflect.Slice, items: &item, allowEmpty: allowEmpty}
}

func evidenceObject(fields map[string]evidenceShape) evidenceShape {
	return evidenceShape{kind: reflect.Map, required: fields}
}

func (shape evidenceShape) child(key string) evidenceShape {
	if required, ok := shape.required[key]; ok {
		return required
	}
	return shape.optional[key]
}

func (shape evidenceShape) comparisonKeys(left, right map[string]any) []string {
	keys := unionKeys(left, right)
	for key := range shape.required {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func (shape evidenceShape) accepts(value any) bool {
	switch value := value.(type) {
	case nil:
		return shape.nullable
	case string:
		return (shape.kind == reflect.Invalid || shape.kind == reflect.String) && strings.TrimSpace(value) != ""
	case bool:
		return shape.kind == reflect.Invalid || shape.kind == reflect.Bool
	case json.Number:
		_, err := value.Int64()
		return shape.kind == reflect.Invalid || shape.kind == reflect.Int64 && err == nil
	case []any:
		return (shape.kind == reflect.Invalid || shape.kind == reflect.Slice) && (len(value) > 0 || shape.allowEmpty)
	case map[string]any:
		return (shape.kind == reflect.Invalid || shape.kind == reflect.Map) && (len(value) > 0 || shape.allowEmpty || len(shape.required) > 0)
	default:
		return false
	}
}

type evidenceComparison struct {
	different bool
	unread    []string
}

func (comparison *evidenceComparison) compare(shape evidenceShape, at string, left, right evidence) {
	l, r := left.read(shape), right.read(shape)
	if !l.readable || !r.readable {
		switch {
		case !shape.requireBoth && l.readable && knownComparisonDifference(shape, r):
			comparison.compare(shape, at, left, left)
			comparison.different = true
		case !shape.requireBoth && r.readable && knownComparisonDifference(shape, l):
			comparison.compare(shape, at, right, right)
			comparison.different = true
		default:
			comparison.unread = append(comparison.unread, at)
		}
		return
	}
	switch value := l.value.(type) {
	case map[string]any:
		rightMap, ok := r.value.(map[string]any)
		if !ok {
			comparison.different = true
			return
		}
		for _, key := range shape.comparisonKeys(value, rightMap) {
			comparison.compare(shape.child(key), strictPath(at, key), left.field(key), right.field(key))
		}
	case []any:
		rightList, ok := r.value.([]any)
		if !ok {
			comparison.different = true
			return
		}
		var item evidenceShape
		if shape.items != nil {
			item = *shape.items
		}
		comparison.different = comparison.different || len(value) != len(rightList)
		leftItems, rightItems := left.items(true, ""), right.items(true, "")
		for i := range max(len(leftItems), len(rightItems)) {
			path := fmt.Sprintf("%s[%d]", at, i)
			switch {
			case i >= len(leftItems):
				comparison.compare(item, path, rightItems[i], rightItems[i])
			case i >= len(rightItems):
				comparison.compare(item, path, leftItems[i], leftItems[i])
			default:
				comparison.compare(item, path, leftItems[i], rightItems[i])
			}
		}
	default:
		comparison.different = comparison.different || !reflect.DeepEqual(l.value, r.value)
	}
}

func knownComparisonDifference(shape evidenceShape, unread evidenceRead) bool {
	text, blank := unread.value.(string)
	return !unread.present || shape.kind == reflect.String && blank && strings.TrimSpace(text) == ""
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
