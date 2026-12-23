package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/redact"
)

// setting is one row of envoy-dispatch's settings table: a Dispatch setting, an environment
// variable the server or one of its subcommands reads. The table is the only way Dispatch's own
// code reads its environment: main looks every row up once (processSettings), and each reader
// takes its value from that read through settingValues, which refuses a name the table does not
// list. The libraries Dispatch links read a few variables for themselves, outside the table:
// `HOME` (os.UserHomeDir), libpq's `PG*` (pgx), `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`
// (net/http), `SSL_CERT_FILE` and `SSL_CERT_DIR` (crypto/x509), the AWS SDK's `AWS_*` and its
// shared config files (the file store's region and credentials), and the Go runtime's `GO*` and
// `TZ`. `envoy-dispatch settings` prints the table, and the docs site's configuration reference is
// generated from that output. A new setting is a new row in its feature's settings_<feature>.go
// file, never an os.Getenv; TestNoReaderBypassesTheSettingsTable holds cmd/dispatch and
// internal/dispatch to that.
type setting struct {
	// Name is the environment variable.
	Name string
	// Default is what the server does when the variable is unset, in an operator's words, with
	// backticks around a literal value; empty when there is nothing in its place.
	Default string
	// File says the setting has a _FILE form: Name+"_FILE" names a file whose trimmed contents are
	// the value and win over Name.
	File bool
	// Required is "yes", "no", or "when " followed by the condition that makes it required.
	Required string
	// Description is one line saying what the setting does.
	Description string
}

// settingGroup holds one feature's rows, ordered among the other features by Order. A feature
// declares its group in settings_<feature>.go, so another feature's setting does not edit a shared
// list. The group retains the rows' written order.
type settingGroup struct {
	Order    int
	Settings []setting
}

// settingGroups is every feature group. Package initialization calls declareSettingGroup before
// main or a test calls settings.
var settingGroups []settingGroup

// declareSettingGroup adds one feature's settings and returns it for a package-level declaration.
// Order alone places a group in the table, so a group with no Order, or with the Order of a group
// already declared, panics rather than leave its place to the sort.
func declareSettingGroup(group settingGroup) settingGroup {
	if group.Order <= 0 || slices.ContainsFunc(settingGroups, func(declared settingGroup) bool { return declared.Order == group.Order }) {
		panic(fmt.Sprintf("setting group Order %d: each group needs an Order above 0 that no other group has", group.Order))
	}
	settingGroups = append(settingGroups, group)
	return group
}

// settings is every Dispatch setting: each feature's group by its Order, and each group's rows as
// its file writes them. The first call builds the slice, after every declareSettingGroup has run.
var settings = sync.OnceValue(func() []setting {
	return orderedSettings(settingGroups)
})

func (s removedSetting) isSet(env settingValues) bool { return env.get(s.Name) != "" }

type removedSetting struct{ Name, Replacement string }

// orderedSettings is the groups' rows, the groups sorted by Order, which declareSettingGroup keeps
// distinct, and each group's rows in their written order.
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

// removedSettings are the variables a release stopped reading, each with what replaced it. None is
// a setting: a deployment that still sets one carries configuration the server would silently
// ignore, so resolveBootConfig refuses to start naming it. readSettings reads them with the rows,
// so that refusal too reads the environment through the table.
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

// retiredSettings are no longer read, but an older deployment may still set them when a
// new binary starts. Warn without refusing so the configuration and the image can change
// independently.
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
}

// commandBarModelReplacesTheAnswerer is why the answerer's settings are retired.
const commandBarModelReplacesTheAnswerer = "the command bar's card calls its own model group: the DISPATCH_COMMAND_BAR_MODEL_* settings"

// noSharedBrokerBearer is why the secrets broker's shared bearer and its file are gone: the
// broker (BROKER_UI_TOKEN removed with it) now identifies Dispatch by Dispatch's own projected
// Kubernetes ServiceAccount token, which DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE names.
const noSharedBrokerBearer = "the secrets broker takes Dispatch's own projected Kubernetes service-account token, not a shared bearer: name the file holding it in DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE and list that account in the broker's BROKER_API_ACCOUNTS"

// refuseRemovedSettings names the first removed setting env still sets, and what replaced it.
// resolveBootConfig runs it before it reads anything else.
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

// testSettingNames are the settings only dispatchd-test, the build with -tags testhooks, takes:
// the end-to-end tests' own, its rows of the table (settings_testhooks.go), in their order. The
// production build reads each of them (readSettings) only to refuse it (refuseTestSettings). A
// DISPATCH_TEST_ variable this list does not hold, such as the tests' DISPATCH_TEST_DATABASE_URL
// or dispatch-ui's DISPATCH_TEST_BUILD, is no setting of either build and is never read.
var testSettingNames = []string{
	"DISPATCH_TEST_HOOKS",
	"DISPATCH_TEST_SETTLE_DELAY",
	"DISPATCH_TEST_MARK_WAIT",
	"DISPATCH_TEST_UNRECORDED_MARK_TTL",
	"DISPATCH_TEST_ROOM_QUERY_DEADLINE",
	"DISPATCH_TEST_ROUTE_ROSTER_TTL",
	"DISPATCH_TEST_CREDENTIAL_CHECK",
	"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW",
	"DISPATCH_TEST_DEFINE_BOUND",
	"DISPATCH_TEST_GOING_FROZEN_SEARCH",
	"DISPATCH_TEST_HORIZON_STALL_AFTER",
	"DISPATCH_TEST_HORIZON_WARN_EVERY",
	"DISPATCH_TEST_EDIT_NOTICE_QUIET",
	"DISPATCH_TEST_ROSTER_UNCACHED",
	"DISPATCH_TEST_EMBEDDER_OFF",
	"DISPATCH_TEST_CREATE_STAGED",
	"DISPATCH_TEST_RECONCILE_AT_START",
	"DISPATCH_TEST_HOLD_DECISIONS_STEP",     // kept for one release: decisions-step
	"DISPATCH_TEST_DECISIONS_STEP_INTERVAL", // kept for one release: decisions-step
	"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START",
	"DISPATCH_TEST_MERGE_BOT_FAST",
	"DISPATCH_TEST_CI_RECONCILE_INTERVAL",
	"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE",
	"DISPATCH_TEST_INTAKE_TAKE_DEADLINE",
	"DISPATCH_TEST_ENVOY_CALL_DEADLINE",
	"DISPATCH_TEST_REDELIVERY_INTERVAL",
	"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL",
	"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY",
	"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL",
	"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD",
	"DISPATCH_TEST_HNSW_FREEZE_INTERVAL",
	"DISPATCH_TEST_PROCESS_HEARTBEAT",
	"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT",
	"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT",
	"DISPATCH_TEST_COVERAGE_FILL_FAILURES",
	"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT",
	"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT",
	"DISPATCH_TEST_BOOT_REPAIR_RETRY",
	"DISPATCH_TEST_HTTP_DRAIN",
	"DISPATCH_TEST_POOL_BUDGET",
	"DISPATCH_TEST_POOL_IDLE",
	"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT",
	"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT",
	"DISPATCH_TEST_CI_RECONCILE_AT_START",
	"DISPATCH_TEST_COVERAGE_FILL_BACKOFF",
	"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY",
	"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND",
	"DISPATCH_TEST_SEARCH_INDEX_RETRY",
	"DISPATCH_TEST_RATE_READING_BEFORE_RESET",
	"DISPATCH_TEST_OIDC_DISCOVERY_RETRY",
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

// refuseTestSettings refuses each of dispatchd-test's settings (testSettingNames) env sets, under
// its own name, in a build that does not take them (testSettingsTaken false: the production
// build), so a deployment never starts a production server, or passes config check and migrate,
// with a test setting it would silently ignore. In dispatchd-test it refuses none. collectBootCore
// runs it before it reads any other setting, so the boot, which stops at its first refusal, names
// the first such setting right after refuseRemovedSettings's.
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

// fileVariable is the _FILE form of a setting that has one.
func (s setting) fileVariable() string {
	return s.Name + "_FILE"
}

// settingValues is the environment as the table read it: each row's variable, the _FILE form of a
// row that has one, each removed or retired setting, and each of dispatchd-test's settings
// (testSettingNames), with whether it was set.
type settingValues map[string]settingValue

type settingValue struct {
	value string
	set   bool
}

// readSettings looks up every variable the table lists, every removed and retired setting and each
// of dispatchd-test's settings, once: in the production build that last read is only for the
// refusal.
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

// processSettings reads the values of the rows in the settings table.
func processSettings() settingValues {
	return readSettings(os.LookupEnv)
}

// lookup answers as os.LookupEnv does for a variable the table lists, including removed and
// retired settings. Any other name panics: a reader of a variable missing from the table is a bug
// the settings tests catch, never a value.
func (values settingValues) lookup(name string) (string, bool) {
	value, ok := values[name]
	if !ok {
		panic(fmt.Sprintf("envoy-dispatch reads %s, which its settings table (cmd/dispatch/settings_*.go) does not list", name))
	}
	return value.value, value.set
}

// get answers as os.Getenv does, for a variable the table lists.
func (values settingValues) get(name string) string {
	value, _ := values.lookup(name)
	return value
}

// fileSetting resolves a File row's value: the trimmed contents of the file name+"_FILE" names,
// ahead of name's own trimmed value. A set but unreadable or blank file is an error naming both
// variables and why (fileerr.Class), never the path, which can be a credential pasted where it
// goes, and never a silent fallback to the bare variable.
func fileSetting(env settingValues, name string) (string, *settingFileError) {
	fileVariable := name + "_FILE"
	if path := strings.TrimSpace(env.get(fileVariable)); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			class := fileerr.Class(err)
			return "", &settingFileError{fileVariable, class, fmt.Errorf("%s names a file that cannot be read (%s), and %s is not read in its place", fileVariable, class, name)}
		}
		value := strings.TrimSpace(string(data))
		if value == "" {
			return "", &settingFileError{fileVariable, "empty", fmt.Errorf("%s names a file that is empty, and %s is not read in its place", fileVariable, name)}
		}
		return value, nil
	}
	return strings.TrimSpace(env.get(name)), nil
}

// settingEntry is a row as `envoy-dispatch settings` prints it. Default and File are null when the
// row has none.
type settingEntry struct {
	Name        string  `json:"name"`
	File        *string `json:"file"`
	Default     *string `json:"default"`
	Required    string  `json:"required"`
	Description string  `json:"description"`
}

// writeSettings writes the table as `envoy-dispatch settings` prints it: {"settings": [...]}, in
// table order.
// The settings subcommand connects to no database and opens no listener.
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

// mergeWindowRepos is DISPATCH_MERGE_WINDOW_REPOS as the boot takes it: each `owner/name`
// lowercased, once, in the order given, and none when the value is empty. A name
// the conflict worker refuses, or a list beside DISPATCH_NATS_DISABLED=1, refuses the start:
// the window's facts come through NATS.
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

// mergeWindowQueueCaps is DISPATCH_MERGE_WINDOW_QUEUE_CAPS as the boot takes it, each repository
// one of repos, DISPATCH_MERGE_WINDOW_REPOS as mergeWindowRepos takes it
// (mergewindow.ParseQueueCaps): unset, no repository has a cap, and a refused entry refuses the
// start, naming the setting.
func mergeWindowQueueCaps(env settingValues, repos []string) (mergewindow.QueueCaps, error) {
	caps, err := mergewindow.ParseQueueCaps(env.get("DISPATCH_MERGE_WINDOW_QUEUE_CAPS"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_QUEUE_CAPS: %w", err)
	}
	return caps, nil
}

// mergeWindowQueueCapsWithoutRepos is DISPATCH_MERGE_WINDOW_QUEUE_CAPS as the boot judges it while
// DISPATCH_MERGE_WINDOW_REPOS is refused, so no list holds a repository to check an entry against
// (mergewindow.CheckQueueCaps): an entry refused whatever the list refuses the start, naming the
// setting.
func mergeWindowQueueCapsWithoutRepos(env settingValues) error {
	if err := mergewindow.CheckQueueCaps(env.get("DISPATCH_MERGE_WINDOW_QUEUE_CAPS")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_WINDOW_QUEUE_CAPS: %w", err)
	}
	return nil
}

// mergeBotModes is DISPATCH_MERGE_BOT_MODES as the boot takes it, each repository one of repos,
// DISPATCH_MERGE_WINDOW_REPOS as mergeWindowRepos takes it (mergebot.ParseModes): unset, every
// repository's bot is off, and a refused entry refuses the start, naming the setting.
func mergeBotModes(env settingValues, repos []string) (mergebot.Modes, error) {
	modes, err := mergebot.ParseModes(env.get("DISPATCH_MERGE_BOT_MODES"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_BOT_MODES: %w", err)
	}
	return modes, nil
}

// mergeBotModesWithoutRepos checks the mode entries without membership while the repository
// list is refused, as mergeWindowQueueCapsWithoutRepos does for caps.
func mergeBotModesWithoutRepos(env settingValues) error {
	if err := mergebot.CheckModes(env.get("DISPATCH_MERGE_BOT_MODES")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_BOT_MODES: %w", err)
	}
	return nil
}

// mergeBotGroupSizes requires a fixed N for each repository whose bot records.
func mergeBotGroupSizes(env settingValues, repos []string, modes mergebot.Modes) (mergebot.GroupSizes, error) {
	sizes, err := mergebot.ParseGroupSizes(env.get("DISPATCH_MERGE_BOT_GROUP_SIZES"), repos, modes)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_BOT_GROUP_SIZES: %w", err)
	}
	return sizes, nil
}

// mergeBotGroupSizesWithoutRepos checks explicit sizes while the repository list is refused.
// No accepted modes name print repositories whose missing sizes could be judged.
func mergeBotGroupSizesWithoutRepos(env settingValues) error {
	if err := mergebot.CheckGroupSizes(env.get("DISPATCH_MERGE_BOT_GROUP_SIZES")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_BOT_GROUP_SIZES: %w", err)
	}
	return nil
}

// mergeBotStacks is DISPATCH_MERGE_BOT_STACKS as the boot takes it, each repository one of repos,
// DISPATCH_MERGE_WINDOW_REPOS as mergeWindowRepos takes it (mergebot.ParseStacks): unset, no
// repository's stack route is proven, and a refused entry refuses the start, naming the setting.
func mergeBotStacks(env settingValues, repos []string) (mergebot.Stacks, error) {
	stacks, err := mergebot.ParseStacks(env.get("DISPATCH_MERGE_BOT_STACKS"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_BOT_STACKS: %w", err)
	}
	return stacks, nil
}

// mergeBotStacksWithoutRepos checks the stack entries without membership while the repository
// list is refused, as mergeBotModesWithoutRepos does for modes.
func mergeBotStacksWithoutRepos(env settingValues) error {
	if err := mergebot.CheckStacks(env.get("DISPATCH_MERGE_BOT_STACKS")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_BOT_STACKS: %w", err)
	}
	return nil
}

// mergeWindowApprovalCheck is DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and
// DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID as the boot takes them, with repos,
// DISPATCH_MERGE_WINDOW_REPOS as mergeWindowRepos takes it (mergewindow.ParseApprovalCheck): both
// unset, no approval check, so every repository is in review mode, and a refused pair refuses the
// start, naming the settings.
func mergeWindowApprovalCheck(env settingValues, repos []string) (mergewindow.ApprovalCheck, error) {
	check, err := mergewindow.ParseApprovalCheck(env.get("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK"), env.get("DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID"), repos)
	if err != nil {
		return mergewindow.ApprovalCheck{}, fmt.Errorf("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: %w", err)
	}
	return check, nil
}

// mergeWindowApprovalCheckWithoutRepos is DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and
// DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID as the boot judges them while DISPATCH_MERGE_WINDOW_REPOS
// is refused, so no list says whether the window serves a repository
// (mergewindow.CheckApprovalCheck): a pair refused whatever the list refuses the start, naming the
// settings.
func mergeWindowApprovalCheckWithoutRepos(env settingValues) error {
	if err := mergewindow.CheckApprovalCheck(env.get("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK"), env.get("DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: %w", err)
	}
	return nil
}

// mergeWindowWorkerURL is DISPATCH_MERGE_WINDOW_WORKER_URL as the boot takes it, with no trailing
// slash: required when repos names a repository, since the window's verdicts need the worker's
// answers, and an absolute http(s) URL naming no credential whenever it is set.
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

// workflowFile is a workflow's file name as GitHub's Actions API names a workflow by it: a name
// with no directory, ending .yaml or .yml, and starting with neither `.` nor `-`.
var workflowFile = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,250}\.ya?ml$`)

// mergeGroupCancels is DISPATCH_MERGE_GROUP_CANCELS as the boot takes it (mergecancel.Entry):
// each `owner/name/workflow file` entry trimmed, its repository lowercased and held to the rule a
// DISPATCH_MERGE_WINDOW_REPOS entry is (conflicts.CheckRepo), its workflow a file name ending
// .yaml or .yml, each entry once, in the order given, and none when the value is empty. It is
// read apart from the merge window's list: either runs without the other. A list beside
// DISPATCH_NATS_DISABLED=1 refuses the start, since the merge_group events it acts on come
// through NATS.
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

// cancelAppSettings are the merge-group cancel App's settings, every one of which its App needs.
var cancelAppSettings = []string{"DISPATCH_CANCEL_APP_CLIENT_ID", "DISPATCH_CANCEL_APP_ID", "DISPATCH_CANCEL_APP_PEM_B64"}

// cancelApp is the merge-group cancel's own App as the boot takes it from the DISPATCH_CANCEL_APP_*
// settings: nil where none is set, and nil beside each refusal it files in problems. A list that
// names an entry beside none of them is refused under DISPATCH_MERGE_GROUP_CANCELS, and a partial
// set under each setting left unset. The ID must be a positive decimal number: it names the scope
// the shared rate limits hold the App's own calls under (githubapp.AppIDScope). The key is read as
// DISPATCH_APP_PEM_B64's is (auth.AppKey), a refusal naming the variable and never the value. The
// ID and the key are each judged whenever set, in a partial set as well, so config check names
// every one that is wrong; a partial set's refusal comes first, so the boot names it.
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
	var id int64
	var idErr error
	if raw := strings.TrimSpace(env.get("DISPATCH_CANCEL_APP_ID")); raw != "" {
		if id, idErr = strconv.ParseInt(raw, 10, 64); idErr != nil || id <= 0 {
			idErr = fmt.Errorf("DISPATCH_CANCEL_APP_ID=%q (expected the cancel App's numeric ID, a positive decimal number)", raw)
		}
		problems.invalid("DISPATCH_CANCEL_APP_ID", idErr)
	}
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

// httpURLSetting checks the shape of an absolute HTTP(S) URL with no credential.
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

// processEnvironNames reads variable names only, so config check can report names outside the table.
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
