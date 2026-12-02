package answer

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// process is one answer's Oh My Pi as the engine starts it: its arguments (after the launch
// fragment), its whole environment and its working directory.
type process struct {
	args []string
	env  []string
	dir  string
}

// offFlags turn off every source of tools, instructions and code Oh My Pi would read on its own:
// its built-in tools, skills, rules, context files (AGENTS.md and the like), extension discovery and
// language servers. The engine gives the only tools the model gets (set_host_tools).
var offFlags = []string{"--no-tools", "--no-skills", "--no-rules", "--no-context-files", "--no-extensions", "--no-lsp"}

// passed are the daemon's own variables an answer's Oh My Pi gets, each where the daemon sets it:
// PATH, TMPDIR and LANG, and the proxy variables, so the process reaches the model endpoint as the
// daemon itself does.
var passed = []string{"PATH", "TMPDIR", "LANG", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy"}

// process is the Oh My Pi that answers req, in work. Its arguments are `--mode rpc`, the session it
// resumes, offFlags, and `--config=<the agent directory's config.yml>`, which loads the settings
// the engine writes (settings) a second time as the overlay that outranks a project's own
// settings (Settings in config/settings.ts at the pin), since Oh My Pi can resume into the agent's
// checkout and read its .omp/config.yml as the project's; never --model, --max-cost or
// --max-time, so the session's own model and thinking level answer and the engine keeps the
// bounds itself. The session is the store's:
//
//   - for a files store, `--resume <the session's full id> --session-dir <dir>`, which Oh My Pi
//     resolves to the session's file among those of the store's session directory;
//   - for a database store, `--resume=<the session table's key>` (Store.SessionFile) and no
//     --session-dir, the role launcher's form (launcher.resumeArgv), so Oh My Pi opens that exact
//     row. Handed the bare id, it would look the id up among the sessions of the folder of its own
//     working directory, work, which the engine made empty (Engine.workDir) and where the agent's
//     row never lies, and exit at its start with `Session "<id>" not found`.
//
// Its environment is built from nothing but these names:
//
//   - passed, each the daemon's own value where the daemon sets it;
//   - HOME, the engine's home, and PI_CODING_AGENT_DIR, Oh My Pi's agent directory under it, which
//     holds the routes and the settings the engine writes (Engine.writeConfiguration) and Oh My
//     Pi's own caches, kept between answers;
//   - OMP_SESSION_EXCLUSIVE=1 (runtime.SessionExclusiveVariable): a session another process holds
//     ends this one rather than moving the answer to a new session id (Lease);
//   - for a database store, OMP_SESSION_STORAGE=sql and OMP_SESSION_SQL_DSN_FILE naming the store's
//     DSN file (ompsessions' variables, session-storage-config.ts at the pin), and
//     OMP_SESSION_SQL_CREATE_TABLE=0, since the agent's session is a row of tables that exist;
//   - AWS_EC2_METADATA_DISABLED=true, so no start probes a cloud metadata endpoint for credentials.
//
// So it carries no OMP_PROFILE, PI_PROFILE, XDG_* or PI_CONFIG_FILES, nothing of the agents'
// configuration, no provider's key, and no other variable of the daemon's. Each provider's key
// command (keyCommand) runs in this environment too: Oh My Pi runs it as a child of its own under
// /bin/sh -c and gives it no environment, so it inherits the process's, with the few PI_ variables
// Oh My Pi sets for itself (runShellCommand, config/resolve-config-value.ts at the pin). Of the
// daemon's variables a key command gets passed alone: PATH to find its program, and the proxy
// variables to reach a secrets endpoint as the daemon does.
func (e *Engine) process(req Request, work string) process {
	args := []string{"--mode", "rpc"}
	if req.Store.DSNFile != "" {
		args = append(args, "--resume="+req.Store.SessionFile)
	} else {
		args = append(args, "--resume", req.Agent.Session, "--session-dir", req.Store.SessionDir)
	}
	args = append(args, offFlags...)
	args = append(args, "--config="+filepath.Join(e.agentDir(), "config.yml"))
	env := []string{}
	for _, name := range passed {
		if value, ok := lookup(e.environ, name); ok && value != "" {
			env = append(env, name+"="+value)
		}
	}
	env = append(env,
		"HOME="+e.home,
		"PI_CODING_AGENT_DIR="+e.agentDir(),
		runtime.SessionExclusiveVariable+"="+runtime.SessionExclusiveValue,
		"AWS_EC2_METADATA_DISABLED=true",
	)
	if req.Store.DSNFile != "" {
		env = append(env,
			ompsessions.StorageVariable+"="+ompsessions.SQLStorage,
			ompsessions.DSNFileVariable+"="+req.Store.DSNFile,
			"OMP_SESSION_SQL_CREATE_TABLE=0",
		)
	}
	slices.Sort(env)
	return process{args: args, env: env, dir: work}
}

// workDir makes an answer's working directory: a new empty directory under the engine's own work
// directory, outside its home, so no configuration of Oh My Pi's own lies in it or above it. The
// answer removes it once its process has ended.
func (e *Engine) workDir() (string, error) {
	return os.MkdirTemp(e.work, "answer-")
}

// launch is the program and arguments that start p: the host's launch fragment under /bin/sh, as a
// pane's launch runs it, with p's arguments handed through untouched ("$@").
func (e *Engine) launch(p process) (string, []string) {
	return "/bin/sh", append([]string{"-c", "exec " + e.omp.Invocation + ` "$@"`, "omp"}, p.args...)
}

// lookup is name's value in environ, the last one where it is set more than once.
func lookup(environ []string, name string) (string, bool) {
	value, found := "", false
	for _, entry := range environ {
		if key, v, ok := strings.Cut(entry, "="); ok && key == name {
			value, found = v, true
		}
	}
	return value, found
}

// routesHeader opens the routes the engine writes.
const routesHeader = "# The Legion daemon's answer engine writes this file from answers.routes_file before every\n" +
	"# answer; a change made here is lost.\n"

// routes are the model routes an answer's Oh My Pi reads (its agent directory's models.yml): the
// providers of answers.routes_file that answers.providers names, and no other, each as that file
// gives it but for its endpoint and its key, which are answers.providers': baseUrl is the
// provider's base_url, apiKey its key command (keyCommand), and so is every header, the
// provider's or a model's, that carried the file's own apiKey (Oh My Pi resolves a header's value
// as it resolves apiKey, resolveConfigValue in config/resolve-config-value.ts at the pin, and
// runs one command once for both); and each model the provider lists or overrides has its output
// limit (maxTokens) set to the output_tokens bound, with any omitMaxOutputTokens dropped so every
// request carries the limit. So does each model of the provider that answers.prices prices (a key's
// provider is the name before the first "/" and its model the rest, as config's readAnswerPrices
// reads it) and that the provider neither lists nor overrides, through an override of its own
// (modelOverrides, made where the route holds no map of them) that holds the bound alone: where Oh
// My Pi serves such a model, as one of its built-in models, a route of baseUrl, apiKey and api
// alone serves it at the provider's endpoint and key but at Oh My Pi's own output limit, which the
// override replaces with the bound, so a session on it passes run.checkModel's output limit check
// rather than ending NoProvider with no model call; an override for a model Oh My Pi does not serve
// matches no model and has no effect. The routes' maps are written with their keys sorted
// (yaml.Marshal), so one routes file and one answers block give the same bytes whatever order
// answers.prices is read in (writeAgentFile). A provider answers.providers names that the file
// does not, or that names no key, is refused.
func (e *Engine) routes() ([]byte, error) {
	raw, err := os.ReadFile(e.answers.RoutesFile)
	if err != nil {
		return nil, fmt.Errorf("answer: read answers.routes_file: %w", err)
	}
	var file struct {
		Providers map[string]map[string]any `yaml:"providers"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("answer: answers.routes_file %s: %w", e.answers.RoutesFile, err)
	}
	kept := map[string]map[string]any{}
	for provider, endpoint := range e.answers.Providers {
		route, ok := file.Providers[string(provider)]
		if !ok || route == nil {
			return nil, fmt.Errorf("answer: answers.providers names %s, which answers.routes_file %s does not", provider, e.answers.RoutesFile)
		}
		command, err := e.keyCommand(endpoint.Credential)
		if err != nil {
			return nil, fmt.Errorf("answer: answers.providers %s: %w", provider, err)
		}
		original, _ := route["apiKey"].(string)
		route["baseUrl"] = endpoint.BaseURL
		route["apiKey"] = command
		rekey(route["headers"], original, command)
		listed := map[string]bool{}
		for _, model := range listOf(route["models"]) {
			e.bound(model, original, command)
			if fields, ok := model.(map[string]any); ok {
				if id, ok := fields["id"].(string); ok {
					listed[id] = true
				}
			}
		}
		overrides, _ := route["modelOverrides"].(map[string]any)
		for priced := range e.answers.Prices {
			name, id, _ := strings.Cut(priced, "/")
			if _, overridden := overrides[id]; name != string(provider) || listed[id] || overridden {
				continue
			}
			if overrides == nil {
				overrides = map[string]any{}
				route["modelOverrides"] = overrides
			}
			overrides[id] = map[string]any{}
		}
		for id, override := range overrides {
			if override == nil {
				override = map[string]any{}
				overrides[id] = override
			}
			if model, ok := override.(map[string]any); ok {
				e.bound(model, original, command)
			}
		}
		kept[string(provider)] = route
	}
	encoded, err := yaml.Marshal(map[string]any{"providers": kept})
	if err != nil {
		return nil, fmt.Errorf("answer: write the routes: %w", err)
	}
	return append([]byte(routesHeader), encoded...), nil
}

// keyCommand is a provider's apiKey in the routes: a command-backed value, `!` and a command that
// enters the engine's key directory and prints credential's key there: `cd --` and the directory,
// `|| exit 1;`, then for api_key_command that command, and for api_key_file `cat --` and the
// file's path, each path one shell word (shellprefix.Literal). So the key is read from the
// operator's file or command and is in no file of the engine's.
//
// Oh My Pi runs the command when a model call first needs the key, keeps what it printed, trimmed,
// for the rest of its process, and runs it again when the provider refuses a call with a 401
// (createApiKeyResolver in config/api-key-resolver.ts at the pin asks for a forced refresh, which
// drops every command value of the provider, getApiKeyWithCredentialForProvider in
// config/model-registry.ts), so a rotated key or a short-lived token a command mints is the one the
// call carries again. It runs it under /bin/sh -c, within 10 seconds, in its project directory: the
// session's recorded working directory where it can enter it (on a host the daemon shares with its
// agents, the agent's own working copy), else the answer's. The `cd` takes the command out of it
// before anything of the operator's runs, so a relative path in an api_key_command is read in the
// key directory, which the engine keeps empty, and a command with a `;` or `||` of its own runs
// whole there. A `cd` that fails, the directory gone, ends the shell before any of the operator's
// command runs, so the key command prints nothing. The directory is one for every answer, not each
// answer's own working directory, since answers running at once share the one models.yml
// (writeConfiguration).
//
// A command that fails, prints nothing or runs out of time fails the model call (the pin's
// ApiKeyCommandError); Oh My Pi tries the call three times more, 30 seconds apart, each try a model
// call the engine counts, and then ends the prompt with that error, so the answer ends as
// ProviderError (run.result) unless the answer_seconds or model_calls bound ends it first.
func (e *Engine) keyCommand(credential config.AnswerCredential) (string, error) {
	var command string
	switch {
	case credential.Command != "":
		command = credential.Command
	case credential.File != "":
		command = "cat -- " + shellprefix.Literal(credential.File)
	default:
		return "", errors.New("names neither api_key_file nor api_key_command")
	}
	return "!cd -- " + shellprefix.Literal(e.keyDir) + " || exit 1; " + command, nil
}

// bound sets model's output limit to the output_tokens bound and hands its key headers the
// provider's key command (routes).
func (e *Engine) bound(model any, original, command string) {
	fields, ok := model.(map[string]any)
	if !ok {
		return
	}
	fields["maxTokens"] = e.answers.Bounds.OutputTokens
	delete(fields, "omitMaxOutputTokens")
	rekey(fields["headers"], original, command)
}

// rekey hands command to each header of headers whose value is original, the routes file's own
// apiKey for the provider.
func rekey(headers any, original, command string) {
	fields, ok := headers.(map[string]any)
	if !ok || original == "" {
		return
	}
	for name, value := range fields {
		if value == original {
			fields[name] = command
		}
	}
}

// listOf is value as a YAML sequence's items, none for anything else.
func listOf(value any) []any {
	items, _ := value.([]any)
	return items
}

// settingsHeader opens the settings the engine writes.
const settingsHeader = "# The Legion daemon's answer engine writes this file before every answer; a change made here\n" +
	"# is lost.\n"

// settings are the settings an answer's Oh My Pi reads, as the global layer of its settings (its
// agent directory's config.yml) and again as the overlay that outranks a project's (process's
// --config; Settings in config/settings.ts at the pin). Oh My Pi resumes a session into its
// recorded working directory whenever it can enter it, and reads that directory as its project
// (switchToResumedProject, main.ts at the pin): on a host the daemon shares with its agents, the
// agent's own working copy, whose .omp/config.yml these outrank. They set:
//
//   - mcp.enableProjectConfig false, so Oh My Pi loads no MCP server a project's .mcp.json or
//     mcp.json names (mcp/settings.ts and loadAllMCPConfigs in mcp/config.ts at the pin). Other
//     sources add tools too, so run.checkTools's reading of get_state stays what refuses any tool
//     the engine did not offer;
//   - the judge role, the model of the call a session whose thinking level is `auto` makes before
//     its prompt to pick the prompt's level (classifyDifficulty in auto-thinking/classifier.ts and
//     ModelControls.applyAutoThinkingLevel at the pin), which reads the prompt: the models
//     answers.prices prices, cheapest first (judgeModels), of which Oh My Pi takes the first it
//     holds a route and a key for, and no other model of the role's chain (retry.fallbackChains.judge
//     empty; resolveRoleChain in config/model-resolver.ts at the pin). Where that one is not the
//     session's own model, the judge adds the session's model as the last candidate, tried after
//     the first fails, since neither is TypeSafe's native judge (withSessionFallback in
//     judgment/index.ts at the pin);
//     run.checkModel refuses a session whose model answers.prices does not price before the
//     prompt, so that candidate is priced too, and run.countJudge prices its calls as any other.
//     The role's own defaults would send the prompt to typesafe/jev-1.14.0, a small model such as
//     claude-haiku-5-5, or the session's model, whichever Oh My Pi first holds a key for
//     (role-defaults "judge" and "smol" in the catalog's compat/rules/runtime/behavior.kdl at the
//     pin), so to a model answers.prices need not price and a provider the answer need not use.
//     The classifier has a bound of its own, 4 s (#AUTO_THINKING_TIMEOUT_MS in
//     session/model-controls.ts at the pin): where it holds no candidate, or its candidates' calls
//     fail or run past that bound, the prompt runs at a concrete level (applyAutoThinkingLevel's
//     fallback). The run counts each judge call's tokens and cost (run.judge);
//   - retry.modelFallback and contextPromotion.enabled false, so no provider error moves the
//     answer to another model of a retry.fallbackChains entry and no context overflow to a larger
//     one (cfgRetryModelFallback in session/settings.ts and cfgContextPromotionEnabled in
//     session/context-settings.ts at the pin): the session's own model answers, at its own price.
//     Oh My Pi's defaults move nothing either (no chain, no promotion); the overlay holds that
//     against a project's settings.
func settings(prices map[string]config.AnswerPrice) string {
	return settingsHeader + "mcp:\n  enableProjectConfig: false\n" +
		"modelRoles:\n  judge: " + strconv.Quote(strings.Join(judgeModels(prices), ", ")) + "\n" +
		"retry:\n  modelFallback: false\n  fallbackChains:\n    judge: []\n" +
		"contextPromotion:\n  enabled: false\n"
}

// judgeModels are the ids answers.prices prices (`<provider>/<model>`), cheapest first by the sum
// of their input and output prices, ties by id.
func judgeModels(prices map[string]config.AnswerPrice) []string {
	ids := slices.Collect(maps.Keys(prices))
	slices.SortFunc(ids, func(a, b string) int {
		return cmp.Or(cmp.Compare(prices[a].Input+prices[a].Output, prices[b].Input+prices[b].Output), cmp.Compare(a, b))
	})
	return ids
}

// writeConfiguration writes the engine's configuration into Oh My Pi's agent directory, one answer
// at a time: the settings into config.yml, then the routes into models.yml (writeAgentFile). A
// routes file that cannot be read at an answer leaves the last routes written in place (Answer
// logs it); New refuses one.
func (e *Engine) writeConfiguration() error {
	e.configMu.Lock()
	defer e.configMu.Unlock()
	routes, err := e.routes()
	if err != nil {
		return err
	}
	if err := e.writeAgentFile("config.yml", []byte(settings(e.answers.Prices))); err != nil {
		return err
	}
	return e.writeAgentFile("models.yml", routes)
}

// writeAgentFile writes content into the agent directory's file name, 0600, by a rename so a
// process starting meanwhile reads the old file or the new one whole (runtime.ReplaceFile), and
// only where they differ, so Oh My Pi's own reload sees no change it need act on.
func (e *Engine) writeAgentFile(name string, content []byte) error {
	path := filepath.Join(e.agentDir(), name)
	if current, err := os.ReadFile(path); err == nil && bytes.Equal(current, content) {
		return nil
	}
	if err := runtime.ReplaceFile(path, string(content)); err != nil {
		return fmt.Errorf("answer: write %s: %w", name, err)
	}
	return nil
}
