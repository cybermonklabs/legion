package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
	"github.com/sjawhar/envoy/internal/redact"
)

type setting struct {
	Name        string
	Default     string
	File        bool
	Required    string
	Description string
	Integer     *integerRule
}

type integerRule struct {
	Min, Max    int64
	Expected    string
	RefuseBlank bool
}

var positiveInteger = &integerRule{Min: 1, Max: math.MaxInt, Expected: "a positive integer"}

var poolConnections = &integerRule{Min: 0, Max: math.MaxInt, Expected: "a whole number of connections", RefuseBlank: true}

var tokensPerMinute = &integerRule{Min: 1, Max: math.MaxInt, Expected: "a positive integer, the deployment's tokens-per-minute quota"}

var verdictAppNumber = &integerRule{Min: 1, Max: math.MaxInt64, Expected: "the verdict App's numeric ID"}

type settingGroup struct {
	Order    int
	Settings []setting
}

var settingGroups []settingGroup

func declareSettingGroup(group settingGroup) settingGroup {
	if group.Order <= 0 || slices.ContainsFunc(settingGroups, func(declared settingGroup) bool { return declared.Order == group.Order }) {
		panic(fmt.Sprintf("setting group Order %d: each group needs an Order above 0 that no other group has", group.Order))
	}
	settingGroups = append(settingGroups, group)
	return group
}

var settings = sync.OnceValue(func() []setting {
	return orderedSettings(settingGroups)
})

func (s removedSetting) isSet(env settingValues) bool { return env.get(s.Name) != "" }

type removedSetting struct{ Name, Replacement string }

func orderedSettings(groups []settingGroup) []setting {
	ordered := slices.SortedFunc(slices.Values(groups), func(left, right settingGroup) int {
		return cmp.Compare(left.Order, right.Order)
	})
	count := 0
	for _, group := range ordered {
		count += len(group.Settings)
	}
	rows := make([]setting, 0, count)
	for _, group := range ordered {
		rows = append(rows, group.Settings...)
	}
	return rows
}

func collectPoolSizes(env settingValues, problems *settingProblems) store.PoolSizes {
	var sizes store.PoolSizes
	for _, pool := range sizes.Settings() {
		size, set, err := integerSetting(env, pool.Setting)
		problems.invalid(pool.Setting, err)
		if set {
			*pool.Size = new(int(size))
		}
	}
	return sizes
}

func poolDemand(set roles.Set, sizes store.PoolSizes, problems *settingProblems) int {
	for _, refused := range sizes.Refusals(set) {
		problems.invalid(refused.Setting, refused)
	}
	var names []string
	for _, pool := range sizes.Settings() {
		names = append(names, pool.Setting)
	}
	if problems.has(names...) {
		return 0
	}
	return store.ConnectionsFor(set, sizes)
}

var removedSettings = []removedSetting{
	{"DISPATCH_ALLOWED_LOGINS", "people sign in; DISPATCH_SIGNIN_GROUP or DISPATCH_SIGNIN_DOMAIN names who may"},
	{"DISPATCH_APP_CLIENT_SECRET", "nobody signs in through the GitHub App; its JWT needs only DISPATCH_APP_CLIENT_ID and DISPATCH_APP_PEM_B64"},
	{"COHERE_API_KEY", "meaning search (LEGION-549) calls Cohere Embed v4 through AWS Bedrock (the AWS SDK's default credential chain) or Azure AI Foundry (the DISPATCH_AZURE_EMBED_* settings and the shared Azure sign-in), chosen by DISPATCH_EMBEDDER, never with a Cohere API key"},
	{"DISPATCH_AGENT_SECRETS_TOKEN", noSharedBrokerBearer},
	{"DISPATCH_AGENT_SECRETS_TOKEN_FILE", noSharedBrokerBearer},
	{"DISPATCH_ASSET_STORE_BUCKET", "every server process now keeps its build's dashboard assets in Dispatch's database"},
	{"DISPATCH_REPO_PROJECTS", "a project's default repository: `PUT /api/v1/projects/{key}/default-repository`, or Settings → Projects"},
	{"DISPATCH_DEFAULT_PROJECT", "an import names its project in the create's `project`"},
	{"DISPATCH_TEST_TASK_PROGRESS_MAINTENANCE", "the task progress reconciliation runs when its owed table's notification wakes it, so there is no tick to shorten; a test waits on its worker's owed round instead"},
	{"DISPATCH_PARENT_STATUS_RULE", "the parent-status rule holds in the projects that DISPATCH_PARENT_STATUS_RULE_PROJECTS lists, separated by commas"},
}

var retiredSettings = []struct{ Name, Replacement string }{
	{"ENVOY_STREAM_MAX_BYTES", "the stream's byte limit is the listener's setting"},
	{"DISPATCH_MERGE_BOT_CI", "the merge bot starts CI by pushing its staging branch, and no setting chooses another way"},
	{"DISPATCH_ANSWERER", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_AZURE_CHAT_API_VERSION", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_AZURE_CHAT_DEPLOYMENT", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_AZURE_CHAT_ENDPOINT", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_AZURE_CHAT_SCOPE", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_CHAT_ENDPOINT", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_CHAT_MODEL", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_CHAT_TOKEN_FILE", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_REVIEWER_APP_ID", "the verdict App is DISPATCH_VERDICT_APP_ID alone"},
}

const commandBarModelReplacesTheAnswerer = "the command bar's card calls its own model group: the DISPATCH_COMMAND_BAR_MODEL_* settings"

const noSharedBrokerBearer = "the secrets broker takes Dispatch's own projected Kubernetes service-account token, not a shared bearer: name the file holding it in DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE and list that account in the broker's BROKER_API_ACCOUNTS"

func refuseRemovedSettings(env settingValues) error {
	for _, removed := range removedSettings {
		if removed.isSet(env) {
			return fmt.Errorf("%s is no longer read and must be unset: %s", removed.Name, removed.Replacement)
		}
	}
	return nil
}

func warnRetiredSettings(env settingValues) {
	for _, retired := range retiredSettings {
		if _, set := env.lookup(retired.Name); set {
			slog.Warn(retired.Name + " is no longer read by Dispatch: " + retired.Replacement)
		}
	}
}

func refuseBlankFileSettings(env settingValues) error {
	if blank := blankFileSettings(env); len(blank) > 0 {
		return blankFileSetting(blank[0])
	}
	return nil
}

func blankFileSettings(env settingValues) []string {
	var blank []string
	for _, row := range settings() {
		names := []string{row.Name}
		switch {
		case row.File:
			names = []string{row.fileVariable(), row.Name}
		case !strings.HasSuffix(row.Name, "_FILE"):
			continue
		}
		for _, name := range names {
			if value, set := env.lookup(name); set && strings.TrimSpace(value) == "" {
				blank = append(blank, name)
			}
		}
	}
	return blank
}

func blankFileSetting(name string) error {
	return &settingFileError{name, "empty", fmt.Errorf("%s is set but empty", name)}
}

const (
	blockIndexWakeSetting         = "DISPATCH_TEST_BLOCK_INDEX_WAKE"
	migrateTestRetryBudgetSetting = "DISPATCH_TEST_MIGRATE_RETRY_BUDGET"
)

var testSettingNames = []string{
	"DISPATCH_TEST_HOOKS",
	"DISPATCH_TEST_EXTRA_LEASE_CALLER",
	"DISPATCH_TEST_SETTLE_DELAY",
	"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD",
	"DISPATCH_TEST_STREAM_KEEP_PERIOD",
	"DISPATCH_TEST_MARK_WAIT",
	"DISPATCH_TEST_UNRECORDED_MARK_TTL",
	"DISPATCH_TEST_ROOM_QUERY_DEADLINE",
	"DISPATCH_TEST_ROOM_REREAD",
	"DISPATCH_TEST_ROOM_DROP_LEGACY",
	"DISPATCH_TEST_STORE_DELIVERY_LIMIT",
	"DISPATCH_TEST_ROUTE_ROSTER_TTL",
	"DISPATCH_TEST_CREDENTIAL_CHECK",
	"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW",
	"DISPATCH_TEST_DEFINE_BOUND",
	"DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE",
	"DISPATCH_TEST_HORIZON_STALL_AFTER",
	"DISPATCH_TEST_HORIZON_WARN_EVERY",
	"DISPATCH_TEST_EDIT_NOTICE_QUIET",
	blockIndexWakeSetting,
	migrateTestRetryBudgetSetting,
	"DISPATCH_TEST_ROSTER_UNCACHED",
	"DISPATCH_TEST_EMBEDDER_OFF",
	"DISPATCH_TEST_CREATE_STAGED",
	"DISPATCH_TEST_RECONCILE_AT_START",
	"DISPATCH_TEST_MIGRATE_WAIT_ONCE",
	"DISPATCH_TEST_HOLD_DECISIONS_STEP",     // kept for one release: decisions-step
	"DISPATCH_TEST_DECISIONS_STEP_INTERVAL", // kept for one release: decisions-step
	"DISPATCH_TEST_VERSION_PASS_INTERVAL",
	"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START",
	"DISPATCH_TEST_MERGE_BOT_FAST",
	"DISPATCH_TEST_CI_RECONCILE_INTERVAL",
	"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE",
	"DISPATCH_TEST_DB_SAMPLE_INTERVAL",
	"DISPATCH_TEST_DB_SIZE_INTERVAL",
	"DISPATCH_TEST_DB_SIZE_RETRY",
	"DISPATCH_TEST_DELIVERY_SHORT_HOLDS",
	"DISPATCH_TEST_DELIVERY_STANDBY_REPORTS",
	"DISPATCH_TEST_INTAKE_TAKE_DEADLINE",
	"DISPATCH_TEST_ENVOY_CALL_DEADLINE",
	"DISPATCH_TEST_REDELIVERY_INTERVAL",
	"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL",
	"DISPATCH_TEST_LEASE_INTERVAL",
	"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY",
	"DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE",
	"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL",
	"DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD",
	"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD",
	"DISPATCH_TEST_HNSW_FREEZE_INTERVAL",
	"DISPATCH_TEST_PROCESS_HEARTBEAT",
	"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT",
	"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT",
	"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT",
	"DISPATCH_TEST_BOOT_REPAIR_RETRY",
	"DISPATCH_TEST_HTTP_DRAIN",
	"DISPATCH_TEST_DELIVERY_COMMIT",
	"DISPATCH_TEST_POOL_BUDGET",
	"DISPATCH_TEST_POOL_IDLE",
	"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT",
	"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT",
	"DISPATCH_TEST_CI_RECONCILE_AT_START",
	"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY",
	"DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD",
	"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND",
	"DISPATCH_TEST_SEARCH_INDEX_RETRY",
	"DISPATCH_TEST_LARGE_TABLE_BYTES",
	"DISPATCH_TEST_SMALL_INDEX_BUILD_BUDGET",
	"DISPATCH_TEST_MIGRATIONS",
	"DISPATCH_TEST_INDEX_BUILD_JOB_OFF",
	"DISPATCH_TEST_INDEX_BUILD_RETRY",
	"DISPATCH_TEST_INDEX_BUILD_OVERDUE",
	"DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY",
	"DISPATCH_TEST_RETIRED_INDEXES",
	"DISPATCH_TEST_RATE_READING_BEFORE_RESET",
	"DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD",
	"DISPATCH_TEST_OIDC_DISCOVERY_RETRY",
	"DISPATCH_TEST_OIDC_GIVE_UP",
	"DISPATCH_TEST_RUM_INTAKE_ORIGIN",
	"DISPATCH_TEST_MODEL_URL",
	"DISPATCH_TEST_MODELS",
	"DISPATCH_TEST_MODELS_AZURE_ENDPOINT",
	"DISPATCH_TEST_MODELS_AZURE_API_VERSION",
	"DISPATCH_TEST_MODELS_AZURE_SCOPE",
	"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE",
	"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT",
	"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE",
	"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE",
	"DISPATCH_TEST_BROKER_IAM_URL",
}

func refuseTestSettings(env settingValues, problems *settingProblems) {
	if testSettingsTaken {
		return
	}
	for _, name := range testSettingNames {
		if env.get(name) != "" {
			problems.add(name, "refused", fmt.Errorf("%s is a setting of dispatchd-test, the build with -tags testhooks, and this build refuses it", name))
			if problems.stop() {
				return
			}
		}
	}
}

func (s setting) fileVariable() string {
	return s.Name + "_FILE"
}

type settingValues map[string]settingValue

type settingValue struct {
	value string
	set   bool
}

func readSettings(lookup func(string) (string, bool)) settingValues {
	rows := settings()
	count := len(rows) + len(removedSettings) + len(retiredSettings)
	if !testSettingsTaken {
		count += len(testSettingNames)
	}
	values := make(settingValues, count)
	read := func(name string) {
		value, set := lookup(name)
		values[name] = settingValue{value: value, set: set}
	}
	for _, row := range rows {
		read(row.Name)
		if row.File {
			read(row.fileVariable())
		}
	}
	for _, removed := range removedSettings {
		read(removed.Name)
	}
	for _, retired := range retiredSettings {
		read(retired.Name)
	}
	if !testSettingsTaken {
		for _, name := range testSettingNames {
			read(name)
		}
	}
	return values
}

func processSettings() settingValues {
	return readSettings(os.LookupEnv)
}

func (values settingValues) lookup(name string) (string, bool) {
	value, ok := values[name]
	if !ok {
		panic(fmt.Sprintf("envoy-dispatch reads %s, which its settings table (cmd/dispatch/settings_*.go) does not list", name))
	}
	return value.value, value.set
}

func (values settingValues) get(name string) string {
	value, _ := values.lookup(name)
	return value
}

func fileSetting(env settingValues, name string) (value, variable string, err error) {
	fileVariable := name + "_FILE"
	if path := strings.TrimSpace(env.get(fileVariable)); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			class := fileerr.Class(err)
			return "", "", &settingFileError{fileVariable, class, fmt.Errorf("%s names a file that cannot be read (%s), and %s is not read in its place", fileVariable, class, name)}
		}
		if value = strings.TrimSpace(string(data)); value == "" {
			return "", "", &settingFileError{fileVariable, "empty", fmt.Errorf("%s names a file that is empty, and %s is not read in its place", fileVariable, name)}
		}
		return value, fileVariable, nil
	}
	if value = strings.TrimSpace(env.get(name)); value == "" {
		return "", "", nil
	}
	return value, name, nil
}

func integerSetting(env settingValues, name string) (int64, bool, error) {
	rule := integerRuleOf(name)
	raw, set := env.lookup(name)
	value := strings.TrimSpace(raw)
	if value == "" {
		if set && rule.RefuseBlank {
			return 0, false, fmt.Errorf("%s is set but empty", name)
		}
		return 0, false, nil
	}
	if n, ok := text.Digits(value); ok && n >= rule.Min && n <= rule.Max {
		return n, true, nil
	}
	return 0, false, fmt.Errorf("%s=%q (expected %s)", name, value, rule.Expected)
}

func integerRuleOf(name string) *integerRule {
	for _, row := range settings() {
		if row.Name != name {
			continue
		}
		if row.Integer != nil {
			return row.Integer
		}
		break
	}
	panic(fmt.Sprintf("envoy-dispatch reads %s as an integer, which its settings table (cmd/dispatch/settings_*.go) does not list as an integer row", name))
}

type settingEntry struct {
	Name        string  `json:"name"`
	File        *string `json:"file"`
	Default     *string `json:"default"`
	Required    string  `json:"required"`
	Description string  `json:"description"`
}

func writeSettings(w io.Writer) error {
	rows := settings()
	entries := make([]settingEntry, len(rows))
	for index, row := range rows {
		entry := settingEntry{Name: row.Name, Required: row.Required, Description: row.Description}
		if row.File {
			file := row.fileVariable()
			entry.File = &file
		}
		if row.Default != "" {
			value := row.Default
			entry.Default = &value
		}
		entries[index] = entry
	}
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	return encoder.Encode(map[string]any{"settings": entries})
}

func mergeWindowRepos(env settingValues, natsDisabled bool) ([]string, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_MERGE_WINDOW_REPOS"))
	if raw == "" {
		return nil, nil
	}
	if natsDisabled {
		return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_REPOS requires NATS; unset DISPATCH_NATS_DISABLED")
	}
	var repos []string
	seen := map[string]bool{}
	for _, value := range strings.Split(raw, ",") {
		entry := strings.TrimSpace(value)
		value = strings.ToLower(entry)
		if err := conflicts.CheckRepo(value); err != nil {
			return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_REPOS: repository %q: %w", entry, err)
		}
		if !seen[value] {
			repos = append(repos, value)
			seen[value] = true
		}
	}
	return repos, nil
}

func mergeWindowQueueCaps(env settingValues, repos []string) (mergewindow.QueueCaps, error) {
	caps, err := mergewindow.ParseQueueCaps(env.get("DISPATCH_MERGE_WINDOW_QUEUE_CAPS"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_QUEUE_CAPS: %w", err)
	}
	return caps, nil
}

func mergeWindowQueueCapsWithoutRepos(env settingValues) error {
	if err := mergewindow.CheckQueueCaps(env.get("DISPATCH_MERGE_WINDOW_QUEUE_CAPS")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_WINDOW_QUEUE_CAPS: %w", err)
	}
	return nil
}

func mergeWindowRunningHolderLimits(env settingValues, repos []string) (mergewindow.RunningHolderLimits, error) {
	limits, err := mergewindow.ParseRunningHolderLimits(env.get("DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS: %w", err)
	}
	return limits, nil
}

func mergeWindowRunningHolderLimitsWithoutRepos(env settingValues) error {
	if err := mergewindow.CheckRunningHolderLimits(env.get("DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS: %w", err)
	}
	return nil
}
func mergeBotModes(env settingValues, repos []string) (mergebot.Modes, error) {
	modes, err := mergebot.ParseModes(env.get("DISPATCH_MERGE_BOT_MODES"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_BOT_MODES: %w", err)
	}
	return modes, nil
}

func mergeWindowCIGate(env settingValues, repos []string) ([]string, error) {
	gated, err := mergewindow.ParseCIGate(env.get("DISPATCH_MERGE_WINDOW_CI_GATE"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_CI_GATE: %w", err)
	}
	return gated, nil
}

func mergeWindowCIGateWithoutRepos(env settingValues) error {
	if err := mergewindow.CheckCIGate(env.get("DISPATCH_MERGE_WINDOW_CI_GATE")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_WINDOW_CI_GATE: %w", err)
	}
	return nil
}
func mergeBotModesWithoutRepos(env settingValues) error {
	if _, err := mergebot.CheckModes(env.get("DISPATCH_MERGE_BOT_MODES")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_BOT_MODES: %w", err)
	}
	return nil
}

func mergeBotGroupSizes(env settingValues, repos []string, modes mergebot.Modes) (mergebot.GroupSizes, error) {
	sizes, err := mergebot.ParseGroupSizes(env.get("DISPATCH_MERGE_BOT_GROUP_SIZES"), repos, modes)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_BOT_GROUP_SIZES: %w", err)
	}
	return sizes, nil
}

func mergeBotGroupSizesWithoutRepos(env settingValues) error {
	if err := mergebot.CheckGroupSizes(env.get("DISPATCH_MERGE_BOT_GROUP_SIZES")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_BOT_GROUP_SIZES: %w", err)
	}
	return nil
}

func mergeBotStacks(env settingValues, repos []string) (mergebot.Stacks, error) {
	stacks, err := mergebot.ParseStacks(env.get("DISPATCH_MERGE_BOT_STACKS"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_BOT_STACKS: %w", err)
	}
	return stacks, nil
}

func mergeBotStacksWithoutRepos(env settingValues) error {
	if err := mergebot.CheckStacks(env.get("DISPATCH_MERGE_BOT_STACKS")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_BOT_STACKS: %w", err)
	}
	return nil
}

func verificationRepos(env settingValues, windowRepos []string) (verification.RepoEntries, error) {
	entries, err := verification.ParseRepoEntries(env.get("DISPATCH_VERIFICATION_REPOS"), windowRepos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_VERIFICATION_REPOS: %w", err)
	}
	return entries, nil
}

func verificationReposWithoutRepos(env settingValues) error {
	if err := verification.CheckRepoEntries(env.get("DISPATCH_VERIFICATION_REPOS")); err != nil {
		return fmt.Errorf("DISPATCH_VERIFICATION_REPOS: %w", err)
	}
	return nil
}

func mergeWindowApprovalCheck(env settingValues, repos []string) (mergewindow.ApprovalCheck, error) {
	appID, _, err := integerSetting(env, "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID")
	if err != nil {
		return mergewindow.ApprovalCheck{}, err
	}
	check, err := mergewindow.ParseApprovalCheck(env.get("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK"), appID, repos)
	if err != nil {
		return mergewindow.ApprovalCheck{}, fmt.Errorf("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: %w", err)
	}
	return check, nil
}

func mergeWindowApprovalCheckWithoutRepos(env settingValues) error {
	appID, _, err := integerSetting(env, "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID")
	if err != nil {
		return err
	}
	if err := mergewindow.CheckApprovalCheck(env.get("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK"), appID); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: %w", err)
	}
	return nil
}

func mergeWindowWorkerURL(env settingValues, repos []string) (string, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_MERGE_WINDOW_WORKER_URL"))
	if raw == "" {
		if len(repos) > 0 {
			return "", fmt.Errorf("DISPATCH_MERGE_WINDOW_WORKER_URL is required beside DISPATCH_MERGE_WINDOW_REPOS: the merge window asks its conflict worker")
		}
		return "", nil
	}
	return httpURLSetting("DISPATCH_MERGE_WINDOW_WORKER_URL", "the merge window's conflict worker", raw)
}

var workflowFile = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,250}\.ya?ml$`)

func mergeGroupCancels(env settingValues, natsDisabled bool) ([]mergecancel.Entry, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_MERGE_GROUP_CANCELS"))
	if raw == "" {
		return nil, nil
	}
	if natsDisabled {
		return nil, errors.New("DISPATCH_MERGE_GROUP_CANCELS requires NATS; unset DISPATCH_NATS_DISABLED")
	}
	var cancels []mergecancel.Entry
	seen := map[mergecancel.Entry]bool{}
	for _, value := range strings.Split(raw, ",") {
		entry := strings.TrimSpace(value)
		owner, rest, _ := strings.Cut(entry, "/")
		name, workflow, ok := strings.Cut(rest, "/")
		if !ok {
			return nil, fmt.Errorf("DISPATCH_MERGE_GROUP_CANCELS: entry %q: must be owner/name/workflow file, such as acme/widgets/ci.yaml", entry)
		}
		repo := strings.ToLower(owner + "/" + name)
		if err := conflicts.CheckRepo(repo); err != nil {
			return nil, fmt.Errorf("DISPATCH_MERGE_GROUP_CANCELS: repository %q: %w", owner+"/"+name, err)
		}
		if !workflowFile.MatchString(workflow) {
			return nil, fmt.Errorf("DISPATCH_MERGE_GROUP_CANCELS: workflow %q of entry %q: must be a workflow's file name ending .yaml or .yml, with no directory", workflow, entry)
		}
		parsed := mergecancel.Entry{Repo: repo, Workflow: workflow}
		if !seen[parsed] {
			cancels = append(cancels, parsed)
			seen[parsed] = true
		}
	}
	return cancels, nil
}

var cancelAppSettings = []string{"DISPATCH_CANCEL_APP_CLIENT_ID", "DISPATCH_CANCEL_APP_ID", "DISPATCH_CANCEL_APP_PEM_B64"}

func cancelApp(env settingValues, cancels []mergecancel.Entry, problems *settingProblems) *auth.AppConfig {
	var unset []string
	for _, name := range cancelAppSettings {
		if strings.TrimSpace(env.get(name)) == "" {
			unset = append(unset, name)
		}
	}
	switch {
	case len(unset) == len(cancelAppSettings) && len(cancels) == 0:
		return nil
	case len(unset) == len(cancelAppSettings):
		problems.invalid("DISPATCH_MERGE_GROUP_CANCELS", fmt.Errorf("DISPATCH_MERGE_GROUP_CANCELS needs the merge-group cancel's own App: set %s", strings.Join(cancelAppSettings, ", ")))
		return nil
	case len(unset) > 0:
		err := fmt.Errorf("the merge-group cancel's App is set only in part: set %s too, or unset every DISPATCH_CANCEL_APP_* setting", strings.Join(unset, " and "))
		for _, name := range unset {
			problems.invalid(name, err)
		}
	}
	id, _, idErr := integerSetting(env, "DISPATCH_CANCEL_APP_ID")
	problems.invalid("DISPATCH_CANCEL_APP_ID", idErr)
	var pem string
	var pemErr error
	if raw := env.get("DISPATCH_CANCEL_APP_PEM_B64"); strings.TrimSpace(raw) != "" {
		pem, pemErr = auth.AppKey("DISPATCH_CANCEL_APP_PEM_B64", raw)
		problems.invalid("DISPATCH_CANCEL_APP_PEM_B64", pemErr)
	}
	if len(unset) > 0 || idErr != nil || pemErr != nil {
		return nil
	}
	return &auth.AppConfig{ID: id, ClientID: strings.TrimSpace(env.get("DISPATCH_CANCEL_APP_CLIENT_ID")), PEM: pem}
}

func httpURLSetting(setting, what, raw string) (string, error) {
	if err := credentialURLRefusal(setting, what, raw); err != nil {
		return "", err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("%s=%q (expected an absolute http(s) URL)", setting, redact.URL(raw))
	}
	return strings.TrimSuffix(raw, "/"), nil
}

func processEnvironNames() []string {
	names := os.Environ()
	for i, entry := range names {
		name, _, _ := strings.Cut(entry, "=")
		names[i] = name
	}
	return names
}

type settingFileError struct {
	name, class string
	error
}
