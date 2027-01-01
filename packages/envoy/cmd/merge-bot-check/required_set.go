package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cmd/merge-bot-check/internal/evidence"
)

func requiredSetCommand() subcommand {
	command := newSubcommand("required-set", `Checks the required checks of the selected branch against one --profile and compares the selected ruleset with its --before record. Also checks the rules GitHub applies to the branch and its classic branch protection.
The profile names the write's one change. cutover: the branch requires ci, `+checknames.MergeBotCheck+` from --merge-bot-app-id alone, and the window's check from --window-app-id alone. cutover-rollback: the branch requires ci, and neither `+checknames.MergeBotCheck+` nor the window's check. The window's check is the check that --window-check names, `+checknames.MergeWindowCheck+` by default. ci is the check that --ci-check names, ci by default, and the branch must require it from --ci-app-id alone under either profile, whatever the snapshots hold: a ruleset whose two snapshots require another check of the CI App and not ci fails.
The --before record is GitHub's ruleset JSON (gh api repos/OWNER/REPO/rulesets/RULESET_ID) taken before the write. Under cutover it requires neither `+checknames.MergeBotCheck+` nor the window's check. Under cutover-rollback it requires each from its App. The ruleset's required checks must be the --before record's with only the profile's change. Every other part of the ruleset must equal the --before record: its name, enforcement, conditions, bypass list, and each rule with all its parameters. A Dispatch verification check counts as any other required check. Both snapshots must target branches.
Whatever the --before record holds, the ruleset is active, has no merge_queue rule, has a required_linear_history rule, and has a pull_request rule whose allowed_merge_methods is squash alone and that requires at least one approving review. A record without the merge methods or the approving review count is UNKNOWN.
The bypass list passes only with exactly one entry, RepositoryRole 5 (actor_type RepositoryRole, actor_id 5) in bypass_mode always. An empty list, a second entry, or a different actor type, ID or mode fails. An unread list is UNKNOWN.
Every rule GitHub applies to the branch must come from the selected ruleset. The rules and all their parameters must match that ruleset. A rule from any other ruleset fails, as do merge_queue and workflows rules.
Classic branch protection must require no status check. A 404 "Branch not protected" states that there is no protection unless it also contains enabled: true or a check object, which is UNKNOWN. An HTTP 200 protection object with enabled: false disables any checks still listed there. An HTTP 200 with active or unspecified protection must record required_status_checks explicitly. A null value records that it has no classic checks. An active check object must contain both contexts and checks and enumerate a check name. An unreadable protection response does not hide the results of the other checks.
--ruleset-id defaults to the --before record's ID, and --branch to the repository's default branch. A read that GitHub refuses is UNKNOWN.
Each saved branch response records the repository and branch from its GitHub request. A repository-owned ruleset observation must corroborate the exact repository. Organization sources corroborate the owner alone. Enterprise sources cannot corroborate the repository. A check whose required evidence is absent or empty returns UNKNOWN and names the unread evidence. Replay refuses ambiguous keys, unknown fields in the recording envelope, target or branch response scopes, and conflicting target flags. GitHub responses may contain additional fields. Use --record to capture complete evidence for the current GitHub state.`,
		collectRequiredSet, func(run *requiredSetRun, _ options) result {
			return checkRequiredSet(run.audit)
		})
	command.flags = func(fs *flag.FlagSet, o *options) {
		fs.StringVar(&o.profile, "profile", "", "the required-set profile, one of "+requiredSetProfileNames())
		fs.StringVar(&o.before, "before", "", "the GitHub ruleset JSON taken before the write")
		fs.Int64Var(&o.requiredSet.RulesetID, "ruleset-id", 0, "GitHub ruleset ID (defaults to the before record's ID)")
		fs.StringVar(&o.requiredSet.Branch, "branch", "", "branch to audit (defaults to the GitHub repository's default branch for a live read)")
		fs.Int64Var(&o.requiredSet.CIAppID, "ci-app-id", 0, "GitHub App ID that posts the check --ci-check names")
		fs.StringVar(&o.requiredSet.CICheck, "ci-check", "ci", "the name of ci, the check the branch requires from --ci-app-id under either profile")
		fs.Int64Var(&o.requiredSet.MergeBotAppID, "merge-bot-app-id", 0, "GitHub App ID that posts "+checknames.MergeBotCheck)
		fs.Int64Var(&o.requiredSet.WindowAppID, "window-app-id", 0, "GitHub App ID that posts the window's check, the check --window-check names")
		fs.StringVar(&o.requiredSet.WindowCheck, "window-check", checknames.MergeWindowCheck, "the name of the window's check, which cutover requires from --window-app-id and cutover-rollback removes")
	}
	command.decodeReplay = decodeRequiredSetReplay
	command.prepare = prepareRequiredSet
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		for _, name := range []string{"profile", "before"} {
			if suppliedFlag(fs, name) {
				return errors.New("--profile and --before apply to a live run, not to --from-file: the record names its own")
			}
		}
		t := o.requiredSet
		return validateReplayArguments(fs,
			replayArgument{"ruleset-id", t.RulesetID > 0, "be a positive GitHub ruleset ID"},
			replayArgument{"branch", strings.TrimSpace(t.Branch) != "", "name a GitHub branch"},
			replayArgument{"ci-app-id", t.CIAppID > 0, "be a positive GitHub App ID"},
			replayArgument{"ci-check", validCICheck(t.CICheck, t.WindowCheck) == nil, "name a check other than " + checknames.MergeBotCheck + " and the window's check"},
			replayArgument{"merge-bot-app-id", t.MergeBotAppID > 0, "be a positive GitHub App ID"},
			replayArgument{"window-app-id", t.WindowAppID > 0, "be a positive GitHub App ID"},
			replayArgument{"window-check", validWindowCheck(t.WindowCheck) == nil, "name the window's check, not " + checknames.MergeBotCheck},
		)
	}
	command.liveArgs = func(o *options, _ *flag.FlagSet) error {
		if _, known := requiredSetProfiles[o.profile]; !known {
			return errors.New("--profile must be one of " + requiredSetProfileNames())
		}
		if o.before == "" {
			return errors.New("--before must name the ruleset JSON taken before the write")
		}
		return o.requiredSet.checkInputs()
	}
	return command
}

type requiredSetTarget struct {
	RulesetID     int64  `json:"ruleset_id"`
	Branch        string `json:"branch"`
	CIAppID       int64  `json:"ci_app_id"`
	CICheck       string `json:"ci_check"`
	MergeBotAppID int64  `json:"merge_bot_app_id"`
	WindowAppID   int64  `json:"window_app_id"`
	WindowCheck   string `json:"window_check"`
}

func (target requiredSetTarget) checkInputs() error {
	switch {
	case target.RulesetID < 0:
		return errors.New("--ruleset-id must be a positive GitHub ruleset ID")
	case target.CIAppID <= 0:
		return errors.New("--ci-app-id must be a positive GitHub App ID")
	case target.MergeBotAppID <= 0:
		return errors.New("--merge-bot-app-id must be a positive GitHub App ID")
	case target.WindowAppID <= 0:
		return errors.New("--window-app-id must be a positive GitHub App ID")
	}
	if err := validWindowCheck(target.WindowCheck); err != nil {
		return err
	}
	return validCICheck(target.CICheck, target.WindowCheck)
}

// dispatchChecks are the checks Dispatch posts, each from its App: the cutover adds them to the
// branch's required checks, and its rollback removes them.
func (target requiredSetTarget) dispatchChecks() []requiredCheck {
	return []requiredCheck{
		{Context: checknames.MergeBotCheck, IntegrationID: &target.MergeBotAppID},
		{Context: target.WindowCheck, IntegrationID: &target.WindowAppID},
	}
}

func (target requiredSetTarget) dispatchCheckNames() []string {
	return []string{checknames.MergeBotCheck, target.WindowCheck}
}

// validWindowCheck refuses a --window-check that names no check, or names the bot's own check.
func validWindowCheck(name string) error {
	switch {
	case strings.TrimSpace(name) == "":
		return errors.New("--window-check must name the window's check")
	case name == checknames.MergeBotCheck:
		return fmt.Errorf("--window-check names %s, the bot's check, not the window's", name)
	}
	return nil
}

// validCICheck refuses a --ci-check that names no check, or names one of Dispatch's own checks,
// which the profiles require from their own Apps or not at all.
func validCICheck(name, window string) error {
	switch {
	case strings.TrimSpace(name) == "":
		return errors.New("--ci-check must name the check ci")
	case name == checknames.MergeBotCheck || name == window:
		return fmt.Errorf("--ci-check names %s, a check of Dispatch's own, not ci", name)
	}
	return nil
}

func (target *requiredSetTarget) readRulesetID(before json.RawMessage) error {
	if target.RulesetID == 0 {
		value, err := evidenceJSON(before)
		if err != nil {
			return err
		}
		if err := evidence.Decision(func() { target.RulesetID = evidence.FromDecodedJSON("before", value).Field("id").Positive() }); err != nil {
			return fmt.Errorf("--before records no positive ruleset ID. Give --ruleset-id or provide a ruleset with an ID: %w", err)
		}
	}
	return nil
}

func decodeRequiredSetReplay(raw []byte, dst any) (string, error) {
	// The recording has a closed envelope. GitHub owns the response shapes inside it
	// and can add fields without changing the parts of the evidence this audit reads.
	_, missing := decodeStrictKeepingMember[struct {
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
	if err := evidence.Decision(func() { readError = root.Field("read_error").OptionalText() }); err != nil {
		return "", err
	}
	if readError == "" {
		if err := requiredSetShapeError(missing); err != nil {
			return "", err
		}
	}
	*dst.(*requiredSetRun) = requiredSetRun{recording: raw}
	return readError, nil
}

type requiredSetRun struct {
	recording json.RawMessage
	audit     requiredSetAudit
}

func (r requiredSetRun) MarshalJSON() ([]byte, error) {
	if r.recording == nil {
		return []byte("{}"), nil
	}
	return r.recording, nil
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
	record := data.(*requiredSetRun)
	raw := record.recording
	root, err := requiredSetEvidence(raw)
	if err != nil {
		return err
	}
	protectionError, err := validateRequiredSetObservations(raw)
	if err != nil {
		return err
	}
	audit, err := bindRequiredSet(root)
	if err != nil {
		return err
	}
	audit.protectionError = protectionError
	record.audit = audit
	if o.fromFile != "" {
		return audit.checkReplayFlags(fs)
	}
	return nil
}
func checkRequiredSet(audit requiredSetAudit) result {
	return evidenceVerdict(func(out *result) { *out = audit.check() })
}

func validateRequiredSetObservations(raw []byte) (protectionError, bindingError error) {
	var observations struct {
		Ruleset    json.RawMessage `json:"ruleset"`
		Before     json.RawMessage `json:"before"`
		Branch     json.RawMessage `json:"main_rules"`
		Protection json.RawMessage `json:"main_protection"`
	}
	if err := json.Unmarshal(raw, &observations); err != nil {
		return nil, err
	}
	_, rules := decodeRequiredSetObservation[ruleset]("ruleset", observations.Ruleset)
	_, before := decodeRequiredSetObservation[ruleset]("before", observations.Before)
	_, branch := decodeRequiredSetObservation[*[]branchRule]("main_rules", observations.Branch)
	for _, problems := range []gaps{rules, before, branch} {
		if i := slices.IndexFunc(problems, func(g gap) bool { return g.ambiguous }); i >= 0 {
			return nil, requiredSetShapeError(problems[i : i+1])
		}
	}
	if len(observations.Protection) == 0 {
		return nil, nil
	}
	_, protection := decodeRequiredSetObservation[*branchProtection]("main_protection", observations.Protection)
	return requiredSetShapeError(protection), nil
}

func requiredSetEvidence(raw []byte) (evidence.Value, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value, err := readStrictJSONValue(decoder, nil, "main_protection")
	return evidence.FromDecodedJSON("", value), err
}
func compareAuditParameters(out *result, kind string, left, right evidence.Value, applied bool, different func(evidence.Difference)) {
	if kind == "merge_queue" || kind == "workflows" {
		return
	}
	shape, known := ruleParameterShape(kind)
	if !known {
		out.unread("%s has no parameter schema for rule type %s", left.Path(), kind)
		return
	}
	judgeEvidence(out, func() {
		if shape.Kind != reflect.Map {
			left, right = left.ParameterObject(), right.ParameterObject()
		}
		if left.Missing() && right.Missing() && kind != "required_status_checks" {
			out.unread("%s enumerated no parameters for %s", left.Path(), kind)
		}
		if shape.Kind == reflect.Map && len(left.Keys()) == 0 && len(right.Keys()) == 0 && kind != "required_status_checks" {
			out.unread("%s enumerated no parameters for %s", left.Path(), kind)
		}
		for _, key := range shape.ComparisonKeys(left, right) {
			field := shape.Child(key)
			if _, required := shape.Required[key]; required && (kind == "pull_request" || kind == "required_status_checks") {
				field = evidence.Both(field)
			}
			lhs, rhs := left.Field(key), right.Field(key)
			if kind == "required_status_checks" && key == "required_status_checks" {
				if !applied {
					continue
				}
				check := evidence.Object(map[string]evidence.Shape{"context": evidence.Both(evidence.Text)})
				check.Optional = map[string]evidence.Shape{"integration_id": {Kind: reflect.Int64, Nullable: true}}
				field = evidence.Both(evidence.UnorderedList(check))
			}
			comparison := evidence.Compare(field, lhs, rhs)
			for _, path := range comparison.Unread {
				out.unread("no evidence was read from %s", path)
			}
			for _, difference := range comparison.Differences {
				different(difference)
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

type cutoverCheck struct {
	app               int64
	required, removed bool
}

// requiredSetProfile names the write's one change.
type requiredSetProfile struct {
	addsDispatchChecks bool
}

var requiredSetProfiles = map[string]requiredSetProfile{
	"cutover":          {addsDispatchChecks: true},
	"cutover-rollback": {},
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

func collectRequiredSet(ctx context.Context, c *apiClient, o options, dst *requiredSetRun) (collectionError error) {
	var r struct {
		requiredSetIdentity
		Before                  json.RawMessage   `json:"before"`
		Ruleset                 json.RawMessage   `json:"ruleset"`
		MainRules               []json.RawMessage `json:"main_rules"`
		MainProtection          json.RawMessage   `json:"main_protection"`
		MainProtectionReadError string            `json:"main_protection_read_error,omitempty"`
	}
	defer func() {
		var err error
		dst.recording, err = json.Marshal(r)
		if collectionError == nil {
			collectionError = err
		}
	}()
	r.Repo, r.Profile = o.repo, o.profile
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
	r.Ruleset, _, err = c.request(ctx, http.MethodGet, fmt.Sprintf("%s/rulesets/%d", repoPath, target.RulesetID), nil)
	if err != nil {
		return err
	}
	scope := branchObservation{Repo: r.Repo, Branch: target.Branch}
	rules, err := pageList[json.RawMessage](ctx, c, repoPath+"/rules/branches/"+url.PathEscape(scope.Branch), "")
	if err != nil {
		return err
	}
	if rules == nil {
		rules = []json.RawMessage{}
	}
	r.MainRules = rules
	r.MainRulesScope = &scope
	protection, protectionErr := recordRequiredSetProtection(ctx, c, scope.Repo, scope.Branch)
	r.MainProtectionScope = &scope
	if protectionErr == nil {
		r.MainProtection = protection
	} else {
		r.MainProtectionReadError = protectionErr.Error()
	}
	return nil
}

func requestBranchProtection(ctx context.Context, c *apiClient, repo, branch string) ([]byte, int, string, error) {
	path := "/repos/" + repo + "/branches/" + url.PathEscape(branch) + "/protection"
	body, _, status, err := c.requestWithStatus(ctx, http.MethodGet, path, nil)
	var answer *statusError
	switch {
	case errors.As(err, &answer):
		return answer.body, answer.status, answer.message, nil
	case err != nil:
		return nil, status, "", fmt.Errorf("main_protection: %w", err)
	default:
		return body, status, "", nil
	}
}

func readBranchProtection(ctx context.Context, c *apiClient, repo, branch string) (branchProtection, error) {
	body, status, message, err := requestBranchProtection(ctx, c, repo, branch)
	if err != nil {
		return branchProtection{}, err
	}
	protection := branchProtection{HTTPStatus: status, protectionResponse: protectionResponse{Message: message}}
	if status == http.StatusOK || status == http.StatusNotFound {
		protection.protectionResponse, err = decodeRequiredSetResponse[protectionResponse]("main_protection", body)
	}
	return protection, err
}

func recordRequiredSetProtection(ctx context.Context, c *apiClient, repo, branch string) (json.RawMessage, error) {
	body, status, message, err := requestBranchProtection(ctx, c, repo, branch)
	if err != nil {
		return nil, err
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 || body[0] != '{' || !json.Valid(body) {
		if status == http.StatusOK || status == http.StatusNotFound {
			return nil, errors.New("GitHub response main_protection is not a JSON object")
		}
		return json.Marshal(struct {
			Status  int    `json:"http_status"`
			Message string `json:"message,omitempty"`
		}{status, message})
	}
	recorded := slices.Clone(body[:len(body)-1])
	if len(bytes.TrimSpace(recorded[1:])) > 0 {
		recorded = append(recorded, ',')
	}
	recorded = append(recorded, `"http_status":`...)
	recorded = strconv.AppendInt(recorded, int64(status), 10)
	return append(recorded, '}'), nil
}

var branchSelector = evidence.Both(evidence.Object(map[string]evidence.Shape{
	"include": evidence.Both(evidence.List(evidence.Text, false)),
	"exclude": evidence.Both(evidence.List(evidence.Text, true)),
}))

var branchConditions = evidence.Both(evidence.Object(map[string]evidence.Shape{"ref_name": branchSelector}))

// GitHub's repository rule types determine which keys are required even when
// every response omits them. Unfamiliar rule types have no such contract here.
func ruleParameterShape(kind string) (evidence.Shape, bool) {
	switch kind {
	case "creation", "deletion", "non_fast_forward", "required_linear_history", "required_signatures", "license_compliance_scanning":
		return evidence.Shape{}, true
	case "required_status_checks":
		return evidence.Object(map[string]evidence.Shape{"strict_required_status_checks_policy": evidence.Boolean}), true
	case "pull_request":
		actor := evidence.Object(map[string]evidence.Shape{"id": evidence.Integer, "type": evidence.Text})
		dismissal := evidence.Object(map[string]evidence.Shape{"enabled": evidence.Boolean})
		dismissal.Optional = map[string]evidence.Shape{"allowed_actors": evidence.List(actor, true)}
		reviewer := evidence.Object(map[string]evidence.Shape{
			"reviewer": actor, "minimum_approvals": evidence.Integer, "file_patterns": evidence.List(evidence.Text, false),
		})
		shape := evidence.Object(map[string]evidence.Shape{
			"allowed_merge_methods":             evidence.List(evidence.Text, false),
			"dismiss_stale_reviews_on_push":     evidence.Boolean,
			"require_code_owner_review":         evidence.Boolean,
			"require_last_push_approval":        evidence.Boolean,
			"required_approving_review_count":   evidence.Integer,
			"required_review_thread_resolution": evidence.Boolean,
		})
		shape.Optional = map[string]evidence.Shape{
			"dismissal_restriction": dismissal,
			"required_reviewers":    evidence.List(reviewer, true),
			"proof_of_presence":     evidence.Object(map[string]evidence.Shape{"required_authentication_level": evidence.Text}),
		}
		return shape, true
	case "commit_message_pattern", "commit_author_email_pattern", "committer_email_pattern", "branch_name_pattern", "tag_name_pattern":
		return evidence.Object(map[string]evidence.Shape{"operator": evidence.Text, "pattern": evidence.Text}), true
	case "update":
		return evidence.Object(map[string]evidence.Shape{"update_allows_fetch_and_merge": evidence.Boolean}), true
	case "required_deployments":
		return evidence.Object(map[string]evidence.Shape{"required_deployment_environments": evidence.List(evidence.Text, false)}), true
	case "code_scanning":
		tool := evidence.Object(map[string]evidence.Shape{
			"alerts_threshold": evidence.Text, "security_alerts_threshold": evidence.Text, "tool": evidence.Text,
		})
		return evidence.Object(map[string]evidence.Shape{"code_scanning_tools": evidence.List(tool, false)}), true
	case "code_quality":
		return evidence.Object(map[string]evidence.Shape{"severity": evidence.Text}), true
	case "code_coverage", "copilot_code_review":
		return evidence.Object(nil), true
	case "file_path_restriction":
		shape := evidence.Object(map[string]evidence.Shape{"restricted_file_paths": evidence.List(evidence.Text, false)})
		shape.Optional = map[string]evidence.Shape{"ignored_file_paths": evidence.List(evidence.Text, true)}
		return shape, true
	case "max_file_path_length":
		return evidence.Object(map[string]evidence.Shape{"max_file_path_length": evidence.Integer}), true
	case "file_extension_restriction":
		return evidence.Object(map[string]evidence.Shape{"restricted_file_extensions": evidence.List(evidence.Text, false)}), true
	case "max_file_size":
		shape := evidence.Object(map[string]evidence.Shape{"max_file_size": evidence.Integer})
		shape.Optional = map[string]evidence.Shape{"ignored_file_paths": evidence.List(evidence.Text, true)}
		return shape, true
	default:
		return evidence.Shape{}, false
	}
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

func intendedChange(profile requiredSetProfile, checks []string) string {
	verb := "removes"
	if profile.addsDispatchChecks {
		verb = "adds"
	}
	return "only the required checks it " + verb + ", " + strings.Join(checks, " and ")
}

// checkCutoverSet judges the checks that wants names in one read of the required checks: each
// required one is there, each one there comes from its App alone, and no removed one is there.
// The comparison with the --before record judges every other check.
func checkCutoverSet(out *result, source, profile string, checks []requiredCheck, wants map[string]cutoverCheck) {
	for _, check := range checks {
		want, named := wants[check.Context]
		switch {
		case !named:
		case want.removed:
			out.fail("%s requires %s, which the profile %s removes", source, check.Context, profile)
		case check.IntegrationID == nil:
			out.fail("%s accepts %s from any App, not only App %d", source, check.Context, want.app)
		case *check.IntegrationID != want.app:
			out.fail("%s accepts %s from App %d, not App %d", source, check.Context, *check.IntegrationID, want.app)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(wants)) {
		if wants[name].required && !slices.ContainsFunc(checks, func(check requiredCheck) bool { return check.Context == name }) {
			out.fail("%s lacks required check %s", source, name)
		}
	}
}
