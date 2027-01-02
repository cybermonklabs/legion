package config

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/pgdsn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workspace"
	"github.com/sjawhar/legion/daemon/internal/yamlerr"
)

type Runtime struct {
	Name       string
	Kubernetes *Kubernetes
	Tmux       *Tmux
	Actors     *Actors
}

// RunsLaunchers says whether the runtime's roles run under a launcher that dials the daemon's worker
// stream and answers its frames: true for kubernetes, where each pod's PID 1 is the launcher, and for
// actors, where each actor's is. Under tmux each pane's worker shim dials the daemon itself.
func (r Runtime) RunsLaunchers() bool {
	return r.Name == "kubernetes" || r.Name == RuntimeActors
}

type ControllerLaunch string

const (
	ControllerLaunchOperator ControllerLaunch = "operator"
	ControllerLaunchDaemon   ControllerLaunch = "daemon"
)

const (
	FactScopeTree   = "tree"
	FactScopeSerial = "serial"
)

type Config struct {
	Revision                string
	SourceDigest            [sha256.Size]byte
	Project                 string
	Port                    int
	Bind                    string
	TLSCertFile, TLSKeyFile string
	AdvertiseHost           string
	PostgresDSN             string
	ConfigFile              string
	StateDir                string
	Runtime                 Runtime
	CallerRecords           *CallerRecordsConfig
	AdmissionCap            int
	AdmissionP0Bound        *int
	FactScope               string

	DaemonURL            string
	OmpInvocation        string
	OmpLaunchPrefix      []string
	ProviderKeys         []ProviderKey
	ModelKeyCommand      string
	InstructionsPath     string
	instructionsUnshaped bool
	PlanGuidancePath     string
	planGuidanceUnshaped bool
	GitOrigin            workspace.GitOrigin
	WorkerStreamPort     int

	WorkerBootTimeout                       time.Duration
	WorkerBootRegistrationDeadlineIntervals int
	WorkerRPCTimeout                        time.Duration
	WorkerStopTimeout                       time.Duration
	ToolCallLimit                           time.Duration
	WaitCallLimit                           time.Duration
	ModelCallLimit                          time.Duration
	TreeStopTimeout                         time.Duration
	SlowCommandTimeout                      time.Duration
	ProbeInterval                           time.Duration

	LaunchFailureLimit int
	PromptFailureLimit int
	PromptRetireLimit  int

	WorkerWakesPerMinute int
	WorkerWakeBurst      int

	OperatorTokenFile          string
	StateTokenFile             string
	EnvoyURL                   string
	NatsURLs                   []string
	NativeNatsURLs             []string
	EnvoyTokenFile             string
	NatsNkeySeedFile           string
	NatsDaemonNkeySeedFile     string
	NatsDaemonServiceTokenFile string

	DispatchURL                 string
	DispatchTokenFile           string
	DispatchTokenBroker         bool
	DispatchTokenTransitionFile string
	Projects                    map[string]Project
	Gates                       Gates
	GitHubApps                  GitHubApps
	Linger                      time.Duration
	ProductionCheckBound        time.Duration
	PodUpdateGrace              time.Duration
	GoalCheckInterval           time.Duration
	StalledTreeNotice           time.Duration
	PodUpdateMaxOpenRounds      *int
	PodUpdateRoundsPerMinute    *int
	ControllerWakeInterval      time.Duration
	ControllerLaunch            ControllerLaunch
	ControllerP0                bool
	ControllerSessionMaxAge     time.Duration
	Capabilities                Capabilities
	RoleTypes                   []plan.Type
	WorkerBackends              map[claim.Role]runtime.Backend
	ACPRoles                    []claim.Role
	CodexIssues                 []string
	Answers                     *Answers
	RoleConfigFiles             map[claim.Role][]string
	Models                      []string
	RepositoryRenames           ghrepo.Renames
	LeakCheck                   leakguard.Setting
	ScopedNATSIntake            bool
	RoleService                 bool
	Hooks                       []Hook
	Warnings                    []string
}

// APITLSRequested treats a partial pair as TLS so the daemon cannot fall back to plaintext.
func (c *Config) APITLSRequested() bool {
	return c.TLSCertFile != "" || c.TLSKeyFile != ""
}

const (
	defaultPort                 = 13370
	defaultBind                 = "127.0.0.1"
	defaultAdmissionCap         = 4
	defaultWorkerWakesPerMinute = 0
	defaultRuntimeName          = "tmux"
	defaultEnvoyURL             = "http://127.0.0.1:9020"

	maxTimerSeconds = 2_147_483
	maxTimerMinutes = maxTimerSeconds / 60

	DefaultGoalCheckInterval = time.Hour
	DefaultStalledTreeNotice = 6 * time.Hour
	defaultPodUpdateGrace    = 30 * time.Minute

	defaultControllerSessionMaxAge = 72 * time.Hour
)

var tossedKeys = map[string]string{
	"worker_cap":                 "the running-worker cap no longer exists (LEGION-208 Requirement 8)",
	"worker_idle_retire_seconds": `an idle window retires no worker and releases no pod: an admitted issue keeps its pod and its workers until a person or the controller changes the issue's status`,
	"resync_interval_seconds":    `the mirror of Dispatch and GitHub as truth, and resync's drift healing, no longer exist (LEGION-208 Design, "Ported, and tossed")`,
	"max_recursion_depth":        "no agent starts a worker or an architect: the daemon starts every phase worker and every child's architect, one per issue, and the admission cap bounds how many issues run, so there is no spawn recursion to bound",
}

var warnedKeys = map[string]string{
	"max_fix_attempts":           "nothing counts fix attempts any more, no CI verdict sends work back on its own (what a settlement names is told to the roles that work the issue), and the architect decides when to stop; remove max_fix_attempts from legion.yaml (dispatch://INFRA-956 R4)",
	"review_round_cap":           "nothing counts review rounds any more, and no cap posts, notices or prompts on them: the role prompts carry what a task that keeps coming back needs, and the architect decides when to stop; remove review_round_cap from legion.yaml (INFRA-3570)",
	"pod_update_retask_hours":    "no update round asks a worker anything; remove pod_update_retask_hours from legion.yaml",
	"pod_update_notice_hours":    "no update round tells the controller that it is held; remove pod_update_notice_hours from legion.yaml",
	"github_session_rest_budget": "legion gh no longer limits or refuses an agent session's REST calls to api.github.com for their number, since Legion sets no limit on an agent's GitHub calls; its ETag cache still revalidates each eligible read; remove github_session_rest_budget from legion.yaml",
	"controller_only_exchange":   "under dispatch_token_broker, which a daemon with a dispatch_url needs to boot, every session trades for a Dispatch credential of its own, so a setting that gave one to the daemon-launched controller alone has nothing left to do; remove controller_only_exchange from legion.yaml",
	"github_graphql_share":       "the daemon reads no pull request's merge state from GitHub, so no GraphQL query of it is paced; remove github_graphql_share from legion.yaml",
	"blocker_merge_ends_wait":    "the daemon reads no blocker's pull requests from GitHub, so a blocked_by link waits for its blocker to be done; remove blocker_merge_ends_wait from legion.yaml",
	"production_check_hours":     "a production check has no bound and no last look, so no look is held to any hours; remove production_check_hours from legion.yaml (SAMI-1)",
	"role_prompt_files":          "Legion ignores the setting and opens no listed files. Remove role_prompt_files from legion.yaml. Put instructions in the issue's repository: .legion/roles/<role>.md, such as .legion/roles/reviewer.md.",
	"roles":                      "Legion ignores the setting and defines no role from it. Remove roles from legion.yaml. A role comes from the issue's plan, each a plan_role block of it, and from the issue repository's role files, .legion/roles/<role>.md, each of which adds to or replaces one of Legion's roles in that repository's work or, for a name none of Legion's, defines a role of its own (INFRA-3570)",
	"private_name_rules_file":    "the leak guard runs no private-name rules, so the daemon reads no file this key names and hands none to a launch; remove private_name_rules_file from legion.yaml",
	"prepush_repositories":       "the key is retired and read by nothing, since a push from a pod runs no trusted-list step and the daemon hands no pod the list; remove prepush_repositories from legion.yaml",

	"worker_stall_backstop_hours":   "the daemon ends no worker's turn for the time since its last step: a worker's status comes from its process, its turns and its transcript; remove worker_stall_backstop_hours from legion.yaml",
	"controller_turn_bound_minutes": "the daemon ends no turn of the controller for its length: the controller's status comes from its process, its turns and its transcript; remove controller_turn_bound_minutes from legion.yaml",
	"worker_silence_minutes":        "the daemon lists no worker as silent for the time since its last step; remove worker_silence_minutes from legion.yaml",
	"worker_background_hours":       "the daemon lists no worker as silent for how long its background work runs; remove worker_background_hours from legion.yaml",
}

var migrationKeys = map[string]string{
	"dispatch_mcp_url":  "dispatch_mcp_url was replaced by dispatch_url (the service base URL, no /mcp)",
	"dispatch_project":  "dispatch_project was replaced by projects",
	"board_project_ids": "board_project_ids was replaced by projects",
	"repos":             "repos was replaced by projects",
	"app_logins":        "app_logins is not a Legion setting: human approval of a pull request is the repository's own branch protection or CODEOWNERS rule, which Legion never reads or writes",
	"worker_budget":     "worker_budget was replaced by worker_cap",
}

const gatesMergeMessage = "gates.merge is not a Legion setting: human approval of a pull request is the repository's own branch protection or CODEOWNERS rule, which Legion never reads or writes"

type fileConfig struct {
	Project          *string
	Port             *int
	Bind             *string
	AdvertiseHost    *string
	PostgresDSN      *string
	StateDir         *string
	AdmissionCap     *int
	AdmissionP0Bound *int
	FactScope        *string
	Kubernetes       *Kubernetes
	Tmux             *Tmux
	CallerRecords    *CallerRecordsConfig
	Actors           *Actors
	DaemonURL        *string
	TLSCertFile      *string
	TLSKeyFile       *string
	OmpInvocation    *string
	OmpLaunchPrefix  []string
	ProviderKeys     []ProviderKey
	ModelKeyCommand  *string
	Instructions     *string
	PlanGuidance     *string
	WorkerStreamPort *int

	WorkerWakesPerMinute        *int
	OperatorTokenFile           *string
	StateTokenFile              *string
	EnvoyURL                    *string
	NatsURLs                    []string
	NativeNatsURLs              []string
	EnvoyTokenFile              *string
	NatsNkeySeedFile            *string
	GitBaseURL                  *string
	GitCAFile                   *string
	NatsDaemonNkeySeedFile      *string
	NatsDaemonServiceTokenFile  *string
	DispatchURL                 *string
	DispatchTokenFile           *string
	DispatchTokenBroker         *bool
	DispatchTokenTransitionFile *string
	Projects                    map[string]Project
	Gates                       *Gates
	GitHubApps                  *GitHubApps
	Linger                      *time.Duration
	PodUpdateGrace              *time.Duration
	GoalCheckInterval           *time.Duration
	StalledTreeNotice           *time.Duration
	ControllerSessionMaxAge     *time.Duration
	PodUpdateMaxOpenRounds      *int
	PodUpdateRoundsPerMinute    *int
	Controller                  *string
	ConsumerNames               *string
	ScopedNATSIntake            *bool
	RoleService                 *bool
	ControllerP0                *bool
	Capabilities                *Capabilities
	Durations                   map[string]int
	Counts                      map[string]int
	RoleTypes                   []plan.Type
	WorkerBackends              map[claim.Role]runtime.Backend
	ACPRoles                    []claim.Role
	CodexIssues                 []string
	Answers                     *answersFile
	RoleConfigFiles             map[claim.Role][]string
	Models                      []string
	RepositoryRenames           []ghrepo.Rename
	LeakCheck                   *fileLeakCheck
	Hooks                       *[]Hook
	Warnings                    []string
}

type loadPurpose uint8

const (
	loadRuntime loadPurpose = iota
	loadValidation
	loadConfigCheck
	loadLookup
)

func Load(path string, env func(string) string) (Config, error) {
	return load(path, env, loadRuntime)
}

func LoadForValidation(path string, env func(string) string) (Config, error) {
	return load(path, env, loadValidation)
}

// LoadForConfigCheck loads the configuration with the stricter checks for legion config check.
func LoadForConfigCheck(path string, env func(string) string) (Config, error) {
	return load(path, env, loadConfigCheck)
}

func LoadForLookup(path string, env func(string) string) (Config, error) {
	return load(path, env, loadLookup)
}

func load(path string, env func(string) string, purpose loadPurpose) (Config, error) {
	if env == nil {
		env = os.Getenv
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read %s: %w", path, err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return Config{}, fmt.Errorf("parse %s: %s", path, yamlerr.Reason(err))
	}

	root, err := rootMapping(&document)
	if err != nil {
		return Config{}, err
	}
	file, err := readKeys(root)
	if err != nil {
		return Config{}, err
	}
	cfg, err := resolve(file, env, filepath.Dir(path))
	if err != nil {
		return Config{}, err
	}
	if err := checkDefaultStepAttestations(&cfg, purpose); err != nil {
		return Config{}, err
	}
	if file.PostgresDSN != nil || cfg.GitHubApps.Implement.PrivateKey != "" || cfg.GitHubApps.Review.PrivateKey != "" {
		if cfg.ConfigFile, err = filepath.Abs(path); err != nil {
			return Config{}, fmt.Errorf("resolve the path of %s: %w", path, err)
		}
	} else {
		cfg.SourceDigest = sha256.Sum256(data)
	}
	if purpose != loadRuntime || file.GitHubApps == nil {
		return cfg, nil
	}
	apps, err := ResolveGitHubApps(cfg.GitHubApps)
	if err != nil {
		return Config{}, err
	}
	cfg.GitHubApps = apps
	return cfg, nil
}

func rootMapping(document *yaml.Node) (*yaml.Node, error) {
	if document.Kind == 0 || len(document.Content) == 0 {
		return nil, nil
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("config file root must be a mapping")
	}
	return root, nil
}

func readKeys(root *yaml.Node) (fileConfig, error) {
	file := fileConfig{Durations: map[string]int{}, Counts: map[string]int{}}
	if root == nil {
		return file, nil
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		keyNode, value := root.Content[i], root.Content[i+1]
		key := keyNode.Value
		var err error
		descriptor, modelled := topLevelByName[key]
		switch {
		case key == codexIssuesKey && (keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str"):
			return fileConfig{}, fmt.Errorf("%s must be a literal key", key)
		case modelled:
			err = descriptor.Read(value, key, &file)
		case warnedKeys[key] != "":
			file.Warnings = append(file.Warnings,
				fmt.Sprintf("setting %s changes nothing: %s", key, warnedKeys[key]))
		default:
			err = classify(keyNode)
		}
		if err != nil {
			return fileConfig{}, err
		}
	}
	return file, nil
}

func classify(node *yaml.Node) error {
	key := node.Value
	if reason, ok := tossedKeys[key]; ok {
		return fmt.Errorf("unknown key %s: %s", key, reason)
	}
	if message, ok := migrationKeys[key]; ok {
		return errors.New(message)
	}
	if !keyShape(key) {
		return errors.New(unknownKeyAt(node, ""))
	}
	return fmt.Errorf("unknown key %s", key)
}

var keyGrammar = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

func keyShape(name string) bool {
	return keyGrammar.MatchString(name) && !redact.TokenShaped(name)
}

func tokenShaped(name string) bool {
	return redact.TokenShaped(name)
}

const keyShapeWords = "lower-case letters, digits and _, from a letter, 40 at most, with no run of 8 hex digits, no run of 10 letters and digits that holds a digit and no run of 16 letters and digits"

func unknownKeyAt(node *yaml.Node, under string) string {
	if under == "" {
		return fmt.Sprintf("unknown key at line %d, whose name has no key's shape (%s)", node.Line, keyShapeWords)
	}
	return fmt.Sprintf("unknown key at line %d under %s, whose name has no key's shape (%s)", node.Line, under, keyShapeWords)
}

func shapelessWord(place, want string) error {
	return fmt.Errorf("%s has no key's shape (%s): it must be %s", place, keyShapeWords, want)
}

func lineOf(field string, node *yaml.Node) string {
	return fmt.Sprintf("%s at line %d", field, node.Line)
}

func wordNamed(field, word string) string {
	if keyShape(word) {
		return field + " " + strconv.Quote(word)
	}
	return field
}

func entryNamed(field string, index int, word string) string {
	if keyShape(word) {
		return fmt.Sprintf("%s entry %q", field, word)
	}
	return fmt.Sprintf("%s entry %d", field, index+1)
}

var pathWord = regexp.MustCompile(`^[a-z0-9._/-]+$`)

func pathShape(path string) bool {
	return pathWord.MatchString(path) && !tokenShaped(path)
}

func nameShape(name string) bool {
	return keyShape(name) || roleWordShape(name)
}

func memberField(key, name, place string) string {
	if place != "" {
		return key + place
	}
	return key + "." + name
}

func readRuntime(value *yaml.Node) (*Kubernetes, *Tmux, *Actors, []string, error) {
	if value.Tag == "!!null" {
		return nil, nil, nil, nil, nil
	}
	if value.Kind == yaml.ScalarNode {
		switch value.Value {
		case "tmux":
			return nil, nil, nil, nil, nil
		case "kubernetes":
			return nil, nil, nil, nil, errors.New("runtime.kubernetes is required when runtime is kubernetes")
		case RuntimeActors:
			return nil, nil, nil, nil, errors.New("runtime.actors is required when runtime is actors")
		}
		return nil, nil, nil, nil, errors.New("runtime must be 'tmux', 'kubernetes' or 'actors'")
	}
	shape := errors.New("runtime accepts tmux, kubernetes, or a mapping with the single key kubernetes, tmux or actors")
	if value.Kind != yaml.MappingNode || len(value.Content) != 2 {
		return nil, nil, nil, nil, shape
	}
	switch value.Content[0].Value {
	case "kubernetes":
		k, err := readKubernetes(value.Content[1])
		if err != nil {
			return nil, nil, nil, nil, err
		}
		return k, nil, nil, retiredKubernetesWarnings(value.Content[1]), nil
	case "tmux":
		t, err := readTmux(value.Content[1])
		return nil, t, nil, nil, err
	case RuntimeActors:
		a, err := readActors(value.Content[1])
		if err != nil {
			return nil, nil, nil, nil, err
		}
		return nil, nil, a, nil, nil
	}
	return nil, nil, nil, nil, shape
}

func readString(value *yaml.Node, key string) (*string, error) {
	if value == nil || value.Tag == "!!null" {
		return nil, nil
	}
	var read string
	if value.Kind != yaml.ScalarNode || value.Decode(&read) != nil {
		return nil, fmt.Errorf("%s must be a string", key)
	}
	return &read, nil
}

func readBool(value *yaml.Node, key string) (*bool, error) {
	if value == nil || value.Tag == "!!null" {
		return nil, nil
	}
	var read bool
	if value.Tag != "!!bool" || value.Decode(&read) != nil {
		return nil, fmt.Errorf("%s must be true or false", key)
	}
	return &read, nil
}

func readNonEmptyString(value *yaml.Node, key string) (*string, error) {
	read, err := readString(value, key)
	if err != nil || read == nil {
		return read, err
	}
	if strings.TrimSpace(*read) == "" {
		return nil, fmt.Errorf("%s must not be empty", key)
	}
	return read, nil
}

func stringOf(value *yaml.Node, key string) (string, error) {
	read, err := readString(value, key)
	if err != nil || read == nil {
		return "", err
	}
	return *read, nil
}

func cleanAbsolutePath(value *yaml.Node, key string) (string, error) {
	path, err := stringOf(value, key)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", fmt.Errorf("%s must be a clean absolute path: the daemon reads it at boot from wherever it starts", key)
	}
	return path, nil
}

func optionalString(value *yaml.Node, key string) (string, error) {
	read, err := readNonEmptyString(value, key)
	if err != nil || read == nil {
		return "", err
	}
	return *read, nil
}

func requiredString(value *yaml.Node, key, why string) (string, error) {
	read, err := optionalString(value, key)
	if err == nil && read == "" {
		err = errors.New(key + " is required" + why)
	}
	return read, err
}

type unknownKeyError struct {
	key  string
	node *yaml.Node
}

func (e unknownKeyError) Error() string {
	if !keyShape(e.node.Value) {
		return unknownKeyAt(e.node, e.key)
	}
	return fmt.Sprintf("unknown key %s.%s", e.key, e.node.Value)
}

func describedMembers(value *yaml.Node, key, group string) (map[string]*yaml.Node, error) {
	described, ok := nestedByPath[group]
	if !ok {
		panic("config: no nestedKeys group " + group)
	}
	found := map[string]*yaml.Node{}
	seen := map[string]bool{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		name, node := value.Content[i].Value, value.Content[i+1]
		if !slices.ContainsFunc(described.Members, func(m member) bool { return m.Name == name }) {
			return nil, unknownKeyError{key, value.Content[i]}
		}
		if seen[name] {
			return nil, fmt.Errorf("%s names %s twice", key, name)
		}
		seen[name] = true
		if node.Tag != "!!null" {
			found[name] = node
		}
	}
	return found, nil
}

func namesKey(value *yaml.Node, name string) bool {
	for i := 0; i+1 < len(value.Content); i += 2 {
		if value.Content[i].Value == name {
			return true
		}
	}
	return false
}

func readNatsURLs(value *yaml.Node, key string) ([]string, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be an array of non-empty strings", key)
	}
	flow := value.Style&yaml.FlowStyle != 0
	read := make([]string, 0, len(value.Content))
	urls := make([]string, 0, len(value.Content))
	for index, item := range value.Content {
		var raw string
		if item.Kind != yaml.ScalarNode || item.Tag != "!!str" || item.Decode(&raw) != nil || raw == "" {
			return nil, fmt.Errorf("%s entry %d must be a non-empty string", key, index+1)
		}
		if flow && item.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) == 0 && strings.Contains(raw, "@") {
			return nil, fmt.Errorf("%s entry %d carries a user name or password in an unquoted [...] list item; quote it, or write the list as a block list", key, index+1)
		}
		if strings.Contains(raw, ",") {
			return nil, fmt.Errorf("%s entry %d cannot be read: %s", key, index+1, strings.Replace(natsurl.CommaReason, "nats_urls", key, 1))
		}
		parsed, err := endpointURL(raw, key)
		if err != nil {
			return nil, fmt.Errorf("%s entry %d%s", key, index+1, strings.TrimPrefix(err.Error(), key))
		}
		if why := natsurl.EntryRefusal(raw); why != "" {
			return nil, fmt.Errorf("%s entry %d cannot be read: %s", key, index+1, why)
		}
		if !dialableAuthority(parsed) {
			return nil, fmt.Errorf("%s entry %d cannot be read: its host and port are no address the NATS client can dial; write an IPv6 host in brackets ([::1]:4222), and a port from 1 to 65535 or none", key, index+1)
		}
		read = append(read, raw)
		if !slices.Contains(urls, raw) {
			urls = append(urls, raw)
		}
	}
	if _, position, why := natsurl.Check(read); why != "" {
		return nil, fmt.Errorf("%s entry %d cannot be read: %s", key, position, why)
	}
	return urls, nil
}

func dialableAuthority(parsed *url.URL) bool {
	authority, port := strings.TrimSuffix(parsed.Host, ":"), parsed.Port()
	if port == "" {
		authority += ":4222"
	}
	if _, _, err := net.SplitHostPort(authority); err != nil {
		return false
	}
	if port == "" {
		return true
	}
	number, err := strconv.Atoi(port)
	return err == nil && number >= 1 && number <= 65535
}

func dispatchBase(value, key string) (string, error) {
	base, err := httpBase(value, key)
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(base, "/mcp") {
		return "", fmt.Errorf("%s must be the dispatch service base URL, not the /mcp endpoint", key)
	}
	return base, nil
}

func httpBase(value, key string) (string, error) {
	parsed, err := validURL(value, key)
	if err != nil {
		return "", err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		if !keyShape(parsed.Scheme) {
			return "", shapelessWord(key+"'s scheme", "http or https")
		}
		return "", fmt.Errorf("%s must be http or https, not %q", key, parsed.Scheme)
	}
	return trimmedBase(parsed, key)
}

func readStrings(value *yaml.Node, key string) ([]string, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	refusal := fmt.Errorf("%s must be an array of non-empty strings", key)
	if value.Kind != yaml.SequenceNode {
		return nil, refusal
	}
	read := make([]string, 0, len(value.Content))
	for _, entry := range value.Content {
		var s string
		if entry.Kind != yaml.ScalarNode || entry.Tag != "!!str" || entry.Decode(&s) != nil || s == "" {
			return nil, refusal
		}
		read = append(read, s)
	}
	return read, nil
}

func readLaunchPrefix(value *yaml.Node, key string) ([]string, error) {
	prefix, err := readStrings(value, key)
	if err != nil || len(prefix) == 0 {
		return prefix, err
	}
	if filepath.Base(prefix[0]) == "secrets" {
		return nil, errors.New(`omp_launch_prefix runs "secrets", which cannot decrypt inside a Go pane (it runs with no terminal and no session token); name the keys in provider_keys instead`)
	}
	return prefix, nil
}

func readKeyCommand(value *yaml.Node, key string) (*string, error) {
	command, err := readNonEmptyString(value, key)
	if err != nil {
		return nil, err
	}
	if command == nil {
		return nil, fmt.Errorf("%s must not be empty", key)
	}
	if value.Tag != "!!str" {
		return nil, fmt.Errorf("%s must be a string", key)
	}
	if words := strings.Fields(*command); len(words) == 1 && !filepath.IsAbs(words[0]) && !pathShape(words[0]) {
		return nil, fmt.Errorf("%s must be the command that prints the credential, never the credential itself: write a command such as cat /path/to/key, or a program's absolute path, or name the key in provider_keys", key)
	}
	return command, nil
}

var envVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

const envNameRule = "must be an environment variable name (letters, digits, and underscores, not starting with a digit)"

func envNameRefusal(key string, entry int) error {
	return fmt.Errorf("%s entry %d: its key %s", key, entry, envNameRule)
}

var providerVarName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

const providerVarRule = "must be an upper-case environment variable name (upper-case letters, digits, and underscores, not starting with a digit)"

func providerVarNamed(env string, entry int) string {
	if tokenShaped(env) {
		return fmt.Sprintf("the variable of entry %d", entry)
	}
	return env
}

const spendAttributesRule = "a value the agent's OpenTelemetry detector would throw on, which costs the launch every attribute of the variable, the operator's own among them"

func spendAttributesRefusal(value string) string {
	for index, member := range strings.Split(value, ",") {
		why := runtime.SpendAttributesRefusal(member)
		if why == "" {
			continue
		}
		rest := strings.TrimPrefix(why, "its member ")
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return fmt.Sprintf("its member %d is one the detector throws on", index+1)
		}
		return fmt.Sprintf("its member %d%s", index+1, strings.TrimPrefix(rest, quoted))
	}
	return ""
}

type ProviderKey struct {
	Env    string
	Secret string
	File   string
}

const providerKeyFilePrefix = "file:"

const providerKeysShape = "provider_keys must be a mapping of the variable OMP reads to the key that holds it (a secretsd key, or file:/abs/path under runtime tmux; under runtime kubernetes, a key of the providers Secret), e.g. {GEMINI_API_KEY: GEMINI_API_KEY_TESTS}"

var PaneGitHubNames = []string{"GH_CONFIG_DIR", "GH_TOKEN", "GITHUB_TOKEN", "GH_HOST", "LEGION_GH_OWNERS_DIR", "LEGION_GH_PATH"}

func readProviderKeys(value *yaml.Node, key string) ([]ProviderKey, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, errors.New(providerKeysShape)
	}
	keys := []ProviderKey{}
	seen := map[string]int{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		envNode, secretNode := value.Content[i], value.Content[i+1]
		env, entry := envNode.Value, i/2+1
		if envNode.Kind != yaml.ScalarNode || !providerVarName.MatchString(env) {
			return nil, fmt.Errorf("%s entry %d: its key (the variable OMP reads) %s", key, entry, providerVarRule)
		}
		named := providerVarNamed(env, entry)
		if strings.HasPrefix(env, "AGENT_SECRETS_") {
			return nil, fmt.Errorf("%s names %s: an AGENT_SECRETS_* variable is the runtime's (AGENT_SECRETS_URL, AGENT_SECRETS_KEY_DIR) or the daemon's own agent-secrets machine login, and is never exported into an agent's environment", key, named)
		}
		if slices.Contains(PaneGitHubNames, env) {
			return nil, fmt.Errorf("%s names %s, which the daemon sets on every pane and pod (the role's GitHub App tokens are the gh files under LEGION_GH_OWNERS_DIR, GH_CONFIG_DIR its issue's owner's and LEGION_GH_PATH the real gh `legion gh` runs; GH_TOKEN, GITHUB_TOKEN and GH_HOST are emptied so nothing outranks them), so a provider key may not use that name", key, env)
		}
		if earlier, twice := seen[env]; twice {
			if tokenShaped(env) {
				return nil, fmt.Errorf("%s entry %d names the variable entry %d names: a variable is named once", key, entry, earlier)
			}
			return nil, fmt.Errorf("%s names %s twice", key, env)
		}
		seen[env] = entry
		var secret string
		if secretNode.Kind != yaml.ScalarNode || secretNode.Decode(&secret) != nil {
			return nil, fmt.Errorf("%s value for %s (the key that holds it) must be a string", key, named)
		}
		if path, isFile := strings.CutPrefix(secret, providerKeyFilePrefix); isFile {
			if !filepath.IsAbs(path) {
				return nil, fmt.Errorf("%s value for %s names a file by a path that is not absolute; write %s/abs/path", key, named, providerKeyFilePrefix)
			}
			keys = append(keys, ProviderKey{Env: env, File: filepath.Clean(path)})
			continue
		}
		if !envVarName.MatchString(secret) {
			return nil, fmt.Errorf("%s value for %s (the key that holds it) %s, or %s and an absolute path", key, named, envNameRule, providerKeyFilePrefix)
		}
		keys = append(keys, ProviderKey{Env: env, Secret: secret})
	}
	return keys, nil
}

func readInt(value *yaml.Node, key string) (*int, error) {
	if value == nil || value.Tag == "!!null" {
		return nil, nil
	}
	var read int
	if value.Tag != "!!int" || value.Decode(&read) != nil {
		return nil, fmt.Errorf("%s must be an integer", key)
	}
	return &read, nil
}

func readHours(value *yaml.Node, key string) (*time.Duration, error) {
	return readUnit(value, key, time.Hour, maxTimerSeconds/3600)
}

func readMinutes(value *yaml.Node, key string) (*time.Duration, error) {
	return readUnit(value, key, time.Minute, maxTimerMinutes)
}

func readUnit(value *yaml.Node, key string, unit time.Duration, most int) (*time.Duration, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	var read float64
	if (value.Tag != "!!int" && value.Tag != "!!float") || value.Decode(&read) != nil {
		return nil, fmt.Errorf("%s must be a number", key)
	}
	if !(read > 0) {
		return nil, fmt.Errorf("%s must be a positive number", key)
	}
	if read > float64(most) {
		return nil, fmt.Errorf("%s must be at most %d", key, most)
	}
	duration := time.Duration(math.Round(read * float64(unit)))
	if duration <= 0 {
		return nil, fmt.Errorf("%s must be a positive number", key)
	}
	return &duration, nil
}

func readHoursOrOff(value *yaml.Node, key string) (*time.Duration, error) {
	return readUnitOrOff(value, key, time.Hour, maxTimerSeconds/3600)
}

func readUnitOrOff(value *yaml.Node, key string, unit time.Duration, most int) (*time.Duration, error) {
	var read float64
	if (value.Tag == "!!int" || value.Tag == "!!float") && value.Decode(&read) == nil && read == 0 {
		off := time.Duration(0)
		return &off, nil
	}
	duration, err := readUnit(value, key, unit, most)
	if err != nil {
		return nil, fmt.Errorf("%w, or 0 to turn the rule off", err)
	}
	return duration, nil
}

func validURL(value, key string) (*url.URL, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("%s must be a valid URL", key)
	}
	if natsurl.UserinfoPastHost(parsed) {
		return nil, fmt.Errorf("%s cannot be read: %s", key, natsurl.UserinfoPastHostReason)
	}
	return parsed, nil
}

func endpointURL(value, key string) (*url.URL, error) {
	parsed, err := validURL(value, key)
	if err != nil {
		return nil, err
	}
	if err := noQueryOrFragment(parsed, key); err != nil {
		return nil, fmt.Errorf("%w; use URL userinfo or a secret for credentials", err)
	}
	return parsed, nil
}

func noQueryOrFragment(parsed *url.URL, key string) error {
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return fmt.Errorf("%s must not include a query string or fragment", key)
	}
	return nil
}

func baseURL(value, key string) (string, error) {
	parsed, err := validURL(value, key)
	if err != nil {
		return "", err
	}
	return trimmedBase(parsed, key)
}

func trimmedBase(parsed *url.URL, key string) (string, error) {
	if err := noQueryOrFragment(parsed, key); err != nil {
		return "", err
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

func underConfig(path, configDir string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(configDir, path)
}

const retiredRulesFileVar = "LEGION_PRIVATE_NAME_RULES_FILE"

func resolve(file fileConfig, env func(string) string, configDir string) (Config, error) {
	if env(retiredRulesFileVar) != "" {
		file.Warnings = append(file.Warnings, retiredRulesFileVar+" in the daemon's environment changes nothing: the leak guard runs no private-name rules, so the daemon reads no file it names and hands none to a launch; remove it, and the rule file it names, from the daemon's environment")
	}
	cfg := Config{
		Port:                    defaultPort,
		Bind:                    defaultBind,
		Runtime:                 Runtime{Name: defaultRuntimeName},
		AdmissionCap:            defaultAdmissionCap,
		WorkerWakesPerMinute:    defaultWorkerWakesPerMinute,
		EnvoyURL:                defaultEnvoyURL,
		Gates:                   Gates{Design: DesignGateRootIssues.Steps()},
		Linger:                  72 * time.Hour,
		ProductionCheckBound:    336 * time.Hour,
		PodUpdateGrace:          defaultPodUpdateGrace,
		GoalCheckInterval:       DefaultGoalCheckInterval,
		StalledTreeNotice:       DefaultStalledTreeNotice,
		ControllerSessionMaxAge: defaultControllerSessionMaxAge,
		Warnings:                file.Warnings,
	}
	if file.Project == nil || strings.TrimSpace(*file.Project) == "" {
		return Config{}, errors.New("project is required")
	}
	if err := CheckProjectKey(*file.Project); err != nil {
		return Config{}, err
	}
	cfg.Project = *file.Project

	if file.StateDir == nil || strings.TrimSpace(*file.StateDir) == "" {
		return Config{}, errors.New("state_dir is required")
	}
	absolute, err := filepath.Abs(underConfig(*file.StateDir, configDir))
	if err != nil {
		return Config{}, fmt.Errorf("resolve state_dir: %w", err)
	}
	if strings.ContainsAny(absolute, "\n\r") {
		return Config{}, errors.New("state_dir, as the daemon resolves it, holds a line break, which a state directory may not hold: under tmux the working copy line every phase task opens with names a workspace directory under it and ends at its line break")
	}
	if root := workspace.WorkspaceRoot(absolute); root == workspace.VirtualRoot || strings.HasPrefix(root, workspace.VirtualRoot+string(filepath.Separator)) {
		return Config{}, fmt.Errorf("state_dir %s lays its workspaces out at %s, under %s, where every workspace is read as a virtual-mode pod's", absolute, root, workspace.VirtualRoot)
	}
	cfg.StateDir = absolute

	cfg.PostgresDSN = env("LEGION_POSTGRES_DSN")
	postgresKey := "LEGION_POSTGRES_DSN"
	if file.PostgresDSN != nil {
		cfg.PostgresDSN, postgresKey = *file.PostgresDSN, "postgres_dsn"
	}
	if strings.TrimSpace(cfg.PostgresDSN) == "" {
		return Config{}, errors.New("postgres_dsn is required (or set LEGION_POSTGRES_DSN)")
	}
	if err := pgdsn.Refusal(postgresKey, cfg.PostgresDSN); err != nil {
		return Config{}, err
	}

	if err := resolveGitOrigin(file, configDir, &cfg); err != nil {
		return Config{}, err
	}

	if file.Port != nil {
		cfg.Port = *file.Port
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return Config{}, errors.New("port must be a valid TCP port (1-65535)")
	}

	if file.Bind != nil {
		cfg.Bind = *file.Bind
	}
	if strings.TrimSpace(cfg.Bind) == "" {
		return Config{}, errors.New("bind must not be empty")
	}
	if file.AdvertiseHost != nil {
		switch {
		case file.Actors != nil:
			return Config{}, errors.New("advertise_host is not used when runtime is actors: an actor's launcher dials runtime.actors.worker_stream_host; remove advertise_host")
		case file.Kubernetes == nil:
			return Config{}, errors.New("advertise_host is not used when runtime is tmux: every pane dials the daemon's own unix socket; remove advertise_host")
		}
		cfg.AdvertiseHost = *file.AdvertiseHost
	}
	if err := resolveDispatchTokenBroker(file, configDir, &cfg); err != nil {
		return Config{}, err
	}

	if file.Kubernetes != nil {
		if err := resolveKubernetes(file, configDir, &cfg); err != nil {
			return Config{}, err
		}
	}
	if file.Actors != nil {
		cfg.Runtime = Runtime{Name: RuntimeActors, Actors: file.Actors}
	}
	if cfg.Runtime.Tmux, err = resolveTmux(file.Tmux, configDir); err != nil {
		return Config{}, err
	}
	cfg.CallerRecords = resolveCallerRecords(file.CallerRecords, configDir)
	if err := checkProviderKeyFiles(file); err != nil {
		return Config{}, err
	}
	if err := checkTmuxProviderKeyNames(file); err != nil {
		return Config{}, err
	}

	switch {
	case file.AdmissionCap != nil:
		cfg.AdmissionCap = *file.AdmissionCap
	case env("LEGION_ADMISSION_CAP") != "":
		parsed, err := strconv.Atoi(env("LEGION_ADMISSION_CAP"))
		if err != nil || parsed < 1 {
			return Config{}, errors.New("LEGION_ADMISSION_CAP must be a positive integer")
		}
		cfg.AdmissionCap = parsed
	}
	if cfg.AdmissionCap < 1 {
		return Config{}, errors.New("admission_cap must be a positive integer")
	}
	if file.AdmissionP0Bound != nil {
		if !store.ValidP0Bound(*file.AdmissionP0Bound) {
			return Config{}, fmt.Errorf("admission_p0_bound must be %s, or left out for no bound", store.P0BoundRange)
		}
		cfg.AdmissionP0Bound = new(*file.AdmissionP0Bound)
	}
	cfg.FactScope = FactScopeTree
	if file.FactScope != nil {
		if *file.FactScope != FactScopeTree && *file.FactScope != FactScopeSerial {
			return Config{}, fmt.Errorf("fact_scope must be %s or %s (got %q)", FactScopeTree, FactScopeSerial, *file.FactScope)
		}
		cfg.FactScope = *file.FactScope
	}

	if file.WorkerWakesPerMinute != nil {
		cfg.WorkerWakesPerMinute = *file.WorkerWakesPerMinute
	}
	if cfg.WorkerWakesPerMinute < 0 {
		return Config{}, errors.New("worker_wakes_per_minute must be 0 (the pacing off) or a positive integer")
	}
	if file.ControllerSessionMaxAge != nil {
		cfg.ControllerSessionMaxAge = *file.ControllerSessionMaxAge
	}

	if err := resolveStage2(file, configDir, &cfg); err != nil {
		return Config{}, err
	}
	if err := resolveStage3(file, configDir, &cfg); err != nil {
		return Config{}, err
	}
	cfg.RoleTypes = file.RoleTypes
	if err := resolveControllerLaunch(file, &cfg); err != nil {
		return Config{}, err
	}
	resolveControllerP0(file, &cfg)
	if file.Capabilities != nil {
		cfg.Capabilities = *file.Capabilities
	}
	cfg.WorkerBackends = file.WorkerBackends
	cfg.ACPRoles = file.ACPRoles
	cfg.CodexIssues = file.CodexIssues
	if err := checkACPRoles(cfg); err != nil {
		return Config{}, err
	}
	cfg.RoleConfigFiles, cfg.Models = file.RoleConfigFiles, file.Models
	if err := checkRoleConfigFiles(cfg); err != nil {
		return Config{}, err
	}
	if err := checkMemory(cfg); err != nil {
		return Config{}, err
	}
	if err := checkExperiments(cfg); err != nil {
		return Config{}, err
	}
	if err := checkRepositoryRenames(file, &cfg); err != nil {
		return Config{}, err
	}
	if err := resolveLeakCheck(file, env, &cfg); err != nil {
		return Config{}, err
	}
	if err := resolveConsumerNames(file); err != nil {
		return Config{}, err
	}
	if file.ScopedNATSIntake != nil {
		cfg.ScopedNATSIntake = *file.ScopedNATSIntake
	}
	if cfg.RoleService = file.RoleService != nil && *file.RoleService; cfg.RoleService {
		if cfg.DispatchURL == "" {
			return Config{}, errors.New("role_service: true needs dispatch_url: the daemon reaches the role service over the NATS connection of its workflow")
		}
		if !cfg.ScopedNATSIntake {
			return Config{}, errors.New("role_service: true needs scoped_nats_intake: true: only a daemon/-/- entry of the auth service gives a daemon its rights to the role service, and such a daemon reads its consumers by that setting")
		}
	}
	if err := checkCommitIssueTrailerRenames(&cfg); err != nil {
		return Config{}, err
	}
	if err := resolveAnswers(file, configDir, &cfg); err != nil {
		return Config{}, err
	}
	cfg.Hooks = settleHooks(file.Hooks, configDir)
	if err := checkDeploymentRoleKeys(cfg); err != nil {
		return Config{}, err
	}
	if err := cfg.CheckCodex(); err != nil {
		return Config{}, err
	}
	if cfg.Runtime.Name == "kubernetes" {
		if err := checkPodReachable(cfg); err != nil {
			return Config{}, err
		}
	}
	if cfg.Runtime.RunsLaunchers() && cfg.WorkerStopTimeout < shim.MinStopGrace {
		return Config{}, fmt.Errorf("worker_stop_timeout_seconds must be at least %d when runtime is %s: a role's stop gives its agent %s to exit, drains its output for %s and waits %s for the CodeGraph warm-up to release its lease (%s + %s + %s = %s)",
			int(shim.MinStopGrace/time.Second), cfg.Runtime.Name, shim.DefaultGrace, shim.DrainTimeout, shim.MinWarmUpDrain,
			shim.DefaultGrace, shim.DrainTimeout, shim.MinWarmUpDrain, shim.MinStopGrace)
	}
	if cfg.Runtime.Name == RuntimeActors && !cfg.APITLSRequested() {
		return Config{}, errors.New("runtime actors needs tls_cert_file and tls_key_file: an actor's launcher dials the worker stream over WSS, and the daemon serves the stream only on its TLS API listener")
	}
	if a := cfg.Runtime.Actors; a != nil && a.ModelRoutesFile == "" && false {
		return Config{}, errors.New(actorsModelRoutesKey + " is required under runtime actors: Oh My Pi reads its model routes only from models.yml in its agent directory, which a pod mounts from the operator's file, and each Oh My Pi start in an actor writes its copy of the file this key names. Every project runs Oh My Pi, whatever worker_backends says: the architect's loop and the controller's are proven only there")
	}
	return cfg, nil
}

func resolveControllerLaunch(file fileConfig, cfg *Config) error {
	cfg.ControllerLaunch = ControllerLaunchOperator
	if file.Controller != nil {
		switch launch := ControllerLaunch(*file.Controller); launch {
		case ControllerLaunchOperator:
		case ControllerLaunchDaemon:
			if cfg.DispatchURL == "" {
				return errors.New("controller: daemon needs dispatch_url: the controller the daemon launches works the project's Dispatch issues")
			}
			cfg.ControllerLaunch = launch
		default:
			if !keyShape(*file.Controller) {
				return shapelessWord("controller", "'operator' or 'daemon'")
			}
			return fmt.Errorf("controller must be 'operator' or 'daemon' (got %q)", *file.Controller)
		}
	}
	if k := file.Kubernetes; k != nil && cfg.ControllerLaunch != ControllerLaunchDaemon && k.controllerNamed {
		return errors.New("runtime.kubernetes.resources.controller sizes the pod of the controller the daemon launches, and controller: operator launches none: set controller: daemon or drop the key")
	}
	if k := file.Kubernetes; k != nil && cfg.ControllerLaunch != ControllerLaunchDaemon && k.Pod.ControllerServiceAccount != "" {
		return errors.New("runtime.kubernetes.pod.controller_service_account names the ServiceAccount of the pod of the controller the daemon launches, and controller: operator launches none: set controller: daemon or drop the key")
	}
	return nil
}

func resolveConsumerNames(file fileConfig) error {
	if file.ConsumerNames == nil || *file.ConsumerNames == "fixed" {
		return nil
	}
	raw := *file.ConsumerNames
	if raw == "fresh" {
		return errors.New("consumer_names: fresh is not supported: the daemon's database pool refuses the statements outside a transaction that fresh names need. Write consumer_names: fixed, or remove the key")
	}
	return fmt.Errorf("consumer_names must be 'fixed' (got %q)", raw)
}

const controllerP0WithoutBroker = "setting controller_p0 changes nothing while dispatch_token_broker is not true: Dispatch lets the controller make work P0 only with a broker credential that proves the controller's session, and the daemon publishes that session only under dispatch_token_broker"

func resolveControllerP0(file fileConfig, cfg *Config) {
	cfg.ControllerP0 = file.ControllerP0 != nil && *file.ControllerP0
	if cfg.ControllerP0 && !cfg.DispatchTokenBroker {
		cfg.Warnings = append(cfg.Warnings, controllerP0WithoutBroker)
	}
}

func checkProviderKeyFiles(file fileConfig) error {
	if file.Actors != nil && len(file.ProviderKeys) != 0 {
		return errors.New("provider_keys is not used when runtime is actors: an actor's model calls go to the model gateway with its actor token, and no provider key reaches an actor; remove provider_keys")
	}
	if file.Kubernetes == nil {
		return nil
	}
	for index, key := range file.ProviderKeys {
		if key.File != "" {
			field := "provider_keys." + key.Env
			if tokenShaped(key.Env) {
				field = fmt.Sprintf("provider_keys entry %d", index+1)
			}
			return fmt.Errorf("%s names a file, which only runtime tmux reads: under runtime kubernetes a provider key is a key of the providers Secret", field)
		}
	}
	return nil
}

func checkTmuxProviderKeyNames(file fileConfig) error {
	if file.Kubernetes != nil {
		return nil
	}
	for _, key := range file.ProviderKeys {
		if why := runtime.PaneVariableRefusal(key.Env, ""); why != "" {
			return fmt.Errorf("provider_keys names %s: %s", key.Env, why)
		}
	}
	return nil
}

func resolveStage2(file fileConfig, configDir string, cfg *Config) error {
	cfg.DaemonURL = fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
	if file.DaemonURL != nil {
		normalized, err := baseURL(*file.DaemonURL, "daemon_url")
		if err != nil {
			return err
		}
		cfg.DaemonURL = normalized
	}
	if (file.TLSCertFile == nil) != (file.TLSKeyFile == nil) {
		return errors.New("tls_cert_file and tls_key_file must be set together")
	}
	if file.TLSCertFile != nil {
		if !strings.HasPrefix(cfg.DaemonURL, "https://") {
			return errors.New("tls_cert_file and tls_key_file require an https:// daemon_url")
		}
		cfg.TLSCertFile = underConfig(*file.TLSCertFile, configDir)
		cfg.TLSKeyFile = underConfig(*file.TLSKeyFile, configDir)
	}

	if file.OmpInvocation != nil {
		cfg.OmpInvocation = *file.OmpInvocation
	}
	cfg.OmpLaunchPrefix = file.OmpLaunchPrefix
	cfg.ProviderKeys = file.ProviderKeys
	if file.ModelKeyCommand != nil {
		cfg.ModelKeyCommand = *file.ModelKeyCommand
	}
	if file.Instructions != nil {
		cfg.InstructionsPath = underConfig(*file.Instructions, configDir)
		cfg.instructionsUnshaped = !pathShape(*file.Instructions)
	}
	if file.PlanGuidance != nil {
		cfg.PlanGuidancePath = underConfig(*file.PlanGuidance, configDir)
		cfg.planGuidanceUnshaped = !pathShape(*file.PlanGuidance)
	}

	switch {
	case file.WorkerStreamPort != nil:
		port := *file.WorkerStreamPort
		if port <= 0 {
			return errors.New("worker_stream_port must be a positive integer")
		}
		if port > 65535 {
			return errors.New("worker_stream_port must be at most 65535")
		}
		cfg.WorkerStreamPort = port
	case cfg.Port+1 > 65535:
		return fmt.Errorf("worker_stream_port defaults to port + 1 (%d), which is not a valid TCP port; set worker_stream_port", cfg.Port+1)
	default:
		cfg.WorkerStreamPort = cfg.Port + 1
	}
	if cfg.WorkerStreamPort == cfg.Port {
		return fmt.Errorf("worker_stream_port must differ from port (both %d)", cfg.Port)
	}

	for _, row := range topLevelKeys {
		if row.Positive != nil {
			row.Positive.resolve(row.Name, file, cfg)
		}
	}
	seconds := int64(cfg.WorkerBootTimeout / time.Second)
	if int64(cfg.WorkerBootRegistrationDeadlineIntervals) > maxTimerSeconds/seconds {
		return fmt.Errorf("worker_boot_timeout_seconds * worker_boot_registration_deadline_intervals must be at most %d", maxTimerSeconds)
	}

	if file.OperatorTokenFile != nil {
		cfg.OperatorTokenFile = underConfig(*file.OperatorTokenFile, configDir)
	}
	if file.StateTokenFile != nil {
		cfg.StateTokenFile = underConfig(*file.StateTokenFile, configDir)
	}
	if file.EnvoyURL != nil {
		if _, err := endpointURL(*file.EnvoyURL, "envoy_url"); err != nil {
			return err
		}
		cfg.EnvoyURL = *file.EnvoyURL
	}
	cfg.NatsURLs = file.NatsURLs
	cfg.NativeNatsURLs = file.NativeNatsURLs
	if file.EnvoyTokenFile != nil {
		cfg.EnvoyTokenFile = underConfig(*file.EnvoyTokenFile, configDir)
	}
	if file.NatsNkeySeedFile != nil {
		cfg.NatsNkeySeedFile = underConfig(*file.NatsNkeySeedFile, configDir)
	}
	if file.NatsDaemonNkeySeedFile != nil {
		cfg.NatsDaemonNkeySeedFile = underConfig(*file.NatsDaemonNkeySeedFile, configDir)
	}
	if file.NatsDaemonServiceTokenFile != nil {
		cfg.NatsDaemonServiceTokenFile = underConfig(*file.NatsDaemonServiceTokenFile, configDir)
	}
	return nil
}
