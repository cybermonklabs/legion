package main

import (
	"cmp"
	"encoding/json"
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

type setting struct {
	Name        string
	Default     string
	File        bool
	Required    string
	Description string
}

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

// requiredBesideTheGroupClause is how a Required line counts the settings that require it: one that
// is set counts unless it is refused or open for a reason other than a refused setting of its group.
const requiredBesideTheGroupClause = "not refused or open other than through a refused setting of the same group"

const commandBarModelReplacesTheAnswerer = "the command bar's card calls its own model group: the DISPATCH_COMMAND_BAR_MODEL_* settings"

const noSharedBrokerBearer = "the secrets broker takes Dispatch's own projected Kubernetes service-account token, not a shared bearer: name the file holding it in DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE and list that account in the broker's BROKER_API_ACCOUNTS"

func warnRetiredSettings(env settingValues) {
	for _, retired := range retiredSettings {
		if _, set := env.lookup(retired.Name); set {
			slog.Warn(retired.Name + " is no longer read by Dispatch: " + retired.Replacement)
		}
	}
}

func (s setting) fileVariable() string {
	return s.Name + "_FILE"
}

type settingValues struct {
	values map[string]settingValue
	view   *judgmentView
	files  map[string]cachedSettingFile
}

type cachedSettingFile struct {
	path  string
	value string
	err   *settingFileError
}

type settingValue struct {
	value string
	set   bool
}

func readSettings(lookup func(string) (string, bool)) settingValues {
	rows := settings()
	values := settingValues{
		values: make(map[string]settingValue, len(rows)+len(removedSettings)+len(retiredSettings)),
		files:  make(map[string]cachedSettingFile),
	}
	read := func(name string) {
		value, set := lookup(name)
		values.values[name] = settingValue{value: value, set: set}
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
	read("HOME")
	return values
}

func processSettings() settingValues {
	return readSettings(os.LookupEnv)
}

func (values settingValues) rawLookup(name string) (string, bool) {
	value, ok := values.values[name]
	if !ok {
		panic(fmt.Sprintf("envoy-dispatch reads %s, which its settings table (cmd/dispatch/settings_*.go) does not list", name))
	}
	return value.value, value.set
}

func (values settingValues) lookup(name string) (string, bool) {
	if values.view != nil {
		values.view.read(name)
	}
	return values.rawLookup(name)
}

func (values settingValues) get(name string) string {
	value, _ := values.lookup(name)
	return value
}

func (values settingValues) unrecorded() settingValues {
	values.view = nil
	return values
}

func (values settingValues) fact(name string, validate func(string) error) (string, bool) {
	if values.view != nil {
		return values.view.fact(name, validate)
	}
	value, _ := values.rawLookup(name)
	return value, validate == nil || validate(value) == nil
}

func fileSetting(env settingValues, name string) (string, *settingFileError) {
	fileVariable := name + "_FILE"
	if path := strings.TrimSpace(env.get(fileVariable)); path != "" {
		if cached, ok := env.files[fileVariable]; ok && cached.path == path {
			return cached.value, cached.err
		}
		store := func(value string, err *settingFileError) (string, *settingFileError) {
			if env.files != nil {
				env.files[fileVariable] = cachedSettingFile{path: path, value: value, err: err}
			}
			return value, err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			class := fileerr.Class(err)
			return store("", &settingFileError{fileVariable, class, fmt.Errorf("%s names a file that cannot be read (%s), and %s is not read in its place", fileVariable, class, name)})
		}
		value := strings.TrimSpace(string(data))
		if value == "" {
			return store("", &settingFileError{fileVariable, "empty", fmt.Errorf("%s names a file that is empty, and %s is not read in its place", fileVariable, name)})
		}
		return store(value, nil)
	}
	return strings.TrimSpace(env.get(name)), nil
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

func mergeWindowRepos(env settingValues) ([]string, error) {
	return parseMergeWindowRepos(env.get("DISPATCH_MERGE_WINDOW_REPOS"))
}

// mergeWindowList is the window's repository list, nil when its own form refuses it, and that
// refusal. It records no read: each check records the read its judgment makes.
func mergeWindowList(view settingValues) ([]string, error) {
	raw, _ := view.unrecorded().lookup("DISPATCH_MERGE_WINDOW_REPOS")
	return parseMergeWindowRepos(raw)
}

// mergeWindowListRead reports whether a check of the window's repositories reads a list with this
// refusal. Beside DISPATCH_NATS_DISABLED=1 a list refused by its own form is no read: the only list
// a repair leaves accepted there is an empty one, so the check judges against no repository.
func mergeWindowListRead(view settingValues, err error) bool {
	return err == nil || view.get("DISPATCH_NATS_DISABLED") != "1"
}

// mergeWindowMembers is the repository list a membership check judges an entry against: a
// well-formed list as written, and a list refused by its own form as a fact the check waits on,
// since a repair may name the entry.
func mergeWindowMembers(view settingValues) []string {
	repos, err := mergeWindowList(view)
	if mergeWindowListRead(view, err) {
		view.fact("DISPATCH_MERGE_WINDOW_REPOS", func(string) error { return err })
	}
	return repos
}

func parseMergeWindowRepos(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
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
	if err := mergebot.CheckModes(env.get("DISPATCH_MERGE_BOT_MODES")); err != nil {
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

func mergeWindowApprovalCheck(env settingValues, problems *settingProblems) mergewindow.ApprovalCheck {
	const checkSetting, appIDSetting = "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID"
	name, appID := strings.TrimSpace(env.get(checkSetting)), strings.TrimSpace(env.get(appIDSetting))
	check, _, _ := mergewindow.JudgeApprovalCheck(name, appID)
	for _, setting := range []string{checkSetting, appIDSetting} {
		problems.judge(env, setting, "invalid", func(env settingValues) error {
			raw := strings.TrimSpace(env.get(setting))
			if raw == "" {
				return nil
			}
			checkName, checkID := raw, ""
			if setting == appIDSetting {
				checkName, checkID = "", raw
			}
			_, nameErr, idErr := mergewindow.JudgeApprovalCheck(checkName, checkID)
			err := nameErr
			if setting == appIDSetting {
				err = idErr
			}
			if err != nil {
				return fmt.Errorf("%s: %w", setting, err)
			}
			return nil
		})
		problems.judge(env, setting, "invalid", func(env settingValues) error {
			if strings.TrimSpace(env.get(setting)) == "" {
				return nil
			}
			repos, err := mergeWindowList(env)
			if mergeWindowListRead(env, err) {
				// A dependency, not a fact: the repair of a list refused for NATS empties it, which refuses this check.
				env.get("DISPATCH_MERGE_WINDOW_REPOS")
			}
			if len(repos) == 0 {
				return fmt.Errorf("%s: set while the merge window serves no repository", setting)
			}
			return nil
		})
	}
	pair := problems.setTogether([]togetherMember{newTogetherMember(checkSetting, name != ""), newTogetherMember(appIDSetting, appID != "")}, nil, func([]string) error {
		if name == "" {
			return fmt.Errorf("%s and %s: the App id %q has no approval check: set both or neither", checkSetting, appIDSetting, appID)
		}
		return fmt.Errorf("%s and %s: the approval check %q has no App id: set both or neither", checkSetting, appIDSetting, name)
	})
	if !pair.whole {
		return mergewindow.ApprovalCheck{}
	}
	return check
}

func mergeWindowWorkerURL(env settingValues, problems *settingProblems) string {
	const name = "DISPATCH_MERGE_WINDOW_WORKER_URL"
	var workerURL string
	problems.judge(env, name, "invalid", func(env settingValues) error {
		raw := strings.TrimSpace(env.get(name))
		if raw == "" {
			return nil
		}
		var err error
		workerURL, err = httpURLSetting(name, "the merge window's conflict worker", raw)
		return err
	})
	repos, _ := mergeWindowRepos(env)
	problems.setTogether([]togetherMember{newTogetherMember(name, strings.TrimSpace(env.get(name)) != "")}, func(accepted func(string) bool) bool {
		return len(repos) > 0 && accepted("DISPATCH_MERGE_WINDOW_REPOS")
	}, func([]string) error {
		return fmt.Errorf("%s is required beside DISPATCH_MERGE_WINDOW_REPOS: the merge window asks its conflict worker", name)
	})
	return workerURL
}

var workflowFile = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,250}\.ya?ml$`)

func mergeGroupCancels(env settingValues) ([]mergecancel.Entry, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_MERGE_GROUP_CANCELS"))
	if raw == "" {
		return nil, nil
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

func cancelApp(env settingValues, problems *settingProblems) *auth.AppConfig {
	cancels, _ := mergeGroupCancels(env)
	clientID := strings.TrimSpace(env.get("DISPATCH_CANCEL_APP_CLIENT_ID"))
	var id int64
	problems.judge(env, "DISPATCH_CANCEL_APP_ID", "invalid", func(env settingValues) error {
		raw := strings.TrimSpace(env.get("DISPATCH_CANCEL_APP_ID"))
		if raw == "" {
			return nil
		}
		var err error
		id, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("DISPATCH_CANCEL_APP_ID=%q (expected the cancel App's numeric ID, a positive decimal number)", raw)
		}
		return nil
	})
	var pem string
	problems.judge(env, "DISPATCH_CANCEL_APP_PEM_B64", "invalid", func(env settingValues) error {
		raw := strings.TrimSpace(env.get("DISPATCH_CANCEL_APP_PEM_B64"))
		if raw == "" {
			return nil
		}
		var err error
		pem, err = auth.AppKey("DISPATCH_CANCEL_APP_PEM_B64", raw)
		return err
	})
	rawID := strings.TrimSpace(env.get("DISPATCH_CANCEL_APP_ID"))
	rawPEM := strings.TrimSpace(env.get("DISPATCH_CANCEL_APP_PEM_B64"))
	members := []togetherMember{
		newTogetherMember("DISPATCH_CANCEL_APP_CLIENT_ID", clientID != ""),
		newTogetherMember("DISPATCH_CANCEL_APP_ID", rawID != ""),
		newTogetherMember("DISPATCH_CANCEL_APP_PEM_B64", rawPEM != ""),
	}
	app := problems.setTogether(members, func(accepted func(string) bool) bool {
		return len(cancels) > 0 && accepted("DISPATCH_MERGE_GROUP_CANCELS")
	}, func(unset []string) error {
		if len(cancels) > 0 {
			return fmt.Errorf("DISPATCH_MERGE_GROUP_CANCELS needs the merge-group cancel's own App: set %s", strings.Join(unset, ", "))
		}
		return fmt.Errorf("the merge-group cancel's App is set only in part: set %s too, or unset every DISPATCH_CANCEL_APP_* setting", strings.Join(unset, " and "))
	})
	if !app.whole {
		return nil
	}
	return &auth.AppConfig{ID: id, ClientID: clientID, PEM: pem}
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
