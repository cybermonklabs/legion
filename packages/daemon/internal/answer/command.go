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
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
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
// resumes, offFlags, and `--config=<the answer's own settings file>` (settingsFile, beside work),
// which loads the answer's settings (settings, with req's fallback chains) as the overlay that
// outranks a project's own settings (Settings in config/settings.ts at the pin), since Oh My Pi can
// resume into the agent's checkout and read its .omp/config.yml as the project's; never --model,
// --max-cost or --max-time, so the session's own model and thinking level start the answer and the
// engine keeps the bounds itself. The session is the store's:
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
//     holds the routes and the settings every answer shares (Engine.writeConfiguration) and Oh My
//     Pi's own caches, kept between answers;
//   - OMP_SESSION_EXCLUSIVE=1 (runtime.SessionExclusiveVariable): a session another process holds
//     ends this one rather than moving the answer to a new session id (Lease);
//   - OMP_MCP_STARTUP_TIMEOUT_MS=0 and OMP_MCP_TIMEOUT_MS=0, so Oh My Pi is ready only once each
//     MCP server it starts has listed its tools or failed, and the tool list run.checkTools reads
//     from get_state holds every tool a server lists at its start. With Oh My Pi's start window,
//     250 ms by default, a slower server is left connecting after the process is ready, and its
//     tools reach the model's next request but no list the engine read; with a connect timeout, a
//     server whose first connection fails by time is connected again in the background, after the
//     start's wait (connectServers in mcp/manager.ts and mcp/timeout.ts at the pin). The first
//     variable outranks the mcp.startupTimeoutMs setting, the second the timeout a server's own
//     entry sets. The engine's configuration directory holds no MCP server, so no answer waits on
//     one; a server placed there whose first connection stays pending holds its answer from the
//     prompt until the answer's time bound;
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
	args = append(args, "--config="+settingsFile(work))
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
		"OMP_MCP_STARTUP_TIMEOUT_MS=0",
		"OMP_MCP_TIMEOUT_MS=0",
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
// directory, outside its home, so no configuration Oh My Pi reads by itself lies in it or above it.
// The answer removes it, and its settings file (settingsFile), once its process has ended.
func (e *Engine) workDir() (string, error) {
	return os.MkdirTemp(e.work, "answer-")
}

// settingsFile is the answer's own settings file, the one whose working directory is work: beside
// work, `<work>.yml`, in the engine's work directory. Oh My Pi reads it only as process's --config
// overlay: it is in no directory Oh My Pi reads as a project's configuration (`<cwd>/.omp`,
// getProjectAgentDir at the pin), and no answer's process is handed another answer's.
func settingsFile(work string) string { return work + ".yml" }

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
	"# answer; a change made here is lost.\n" +
	"# Requests declare only current tools, not historical declarations restored from the session.\n" +
	"# Thinking-binding controls are unchanged; changed declarations can invalidate earlier signed\n" +
	"# thinking or lose declaration-prefix cache reuse.\n"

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
// (modelOverrides, made where the route has none or null) that holds the bound and the tool
// declaration policy below: where Oh My Pi serves such a model, as one of its built-in models,
// a route of baseUrl, apiKey and api
// alone serves it at the provider's endpoint and key but at Oh My Pi's own output limit, which the
// override replaces with the bound, so a session on it passes run.checkModel's output limit check
// rather than ending NoProvider with no model call; an override for a model Oh My Pi does not serve
// matches no model and has no effect. The routes' maps are written with their keys sorted
// (yaml.Marshal), so one routes file and one answers block give the same bytes whatever order
// answers.prices is read in (writeAgentFile). A provider answers.providers names that the file
// does not, or that names no key, is refused.
//
// Every provider, listed model and model override sets compat.supportsMidConversationToolChanges
// false, preserving the other compatibility fields: Anthropic requests declare only current tools,
// not inactive schemas restored from the session's declaration history. The provider default covers
// otherwise-unlisted built-ins, including an unpriced fallback whose request can precede the
// engine's refusal; the model values override any explicit true. Thinking-binding controls stay
// unchanged. Changed declarations can invalidate earlier signed thinking or lose declaration-prefix
// cache reuse. The engine refuses a present compat that is not an object with string keys, null
// included, on any provider, listed model or model override. It refuses a listed model or model
// override whose mapping has a key that is not a string. A present, non-null modelOverrides must
// also be an object with string keys.
// A present, non-null headers value must also be an object with string keys at each level.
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
		if err := rekey(route["headers"], original, command); err != nil {
			return nil, fmt.Errorf("answer: answers.routes_file %s: provider %s: %w", e.answers.RoutesFile, provider, err)
		}
		if err := currentToolDeclarations(route); err != nil {
			return nil, fmt.Errorf("answer: answers.routes_file %s: provider %s: %w", e.answers.RoutesFile, provider, err)
		}
		listed := map[string]bool{}
		for _, model := range listOf(route["models"]) {
			fields, _ := model.(map[string]any)
			id, named := fields["id"].(string)
			if fields, ok := model.(map[any]any); ok {
				id, named = fields["id"].(string)
			}
			if err := e.bound(model, original, command); err != nil {
				return nil, fmt.Errorf("answer: answers.routes_file %s: provider %s: model %s: %w", e.answers.RoutesFile, provider, id, err)
			}
			if named {
				listed[id] = true
			}
		}
		overrideValues := route["modelOverrides"]
		overrides, ok := overrideValues.(map[string]any)
		if overrideValues != nil && !ok {
			return nil, fmt.Errorf("answer: answers.routes_file %s: provider %s: modelOverrides is not an object with string keys", e.answers.RoutesFile, provider)
		}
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
			if err := e.bound(override, original, command); err != nil {
				return nil, fmt.Errorf("answer: answers.routes_file %s: provider %s: model %s: %w", e.answers.RoutesFile, provider, id, err)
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

// bound sets model's output limit to the output_tokens bound.
// It hands model's key headers the provider's key command.
// It applies the current-tool declaration policy (routes).
// It refuses a model mapping with a key that is not a string.
// It refuses present compat values that are not objects with string keys, null included.
// It refuses present, non-null headers that are not objects with string keys.
// It leaves values that are not mappings unchanged.
func (e *Engine) bound(model any, original, command string) error {
	if _, ok := model.(map[any]any); ok {
		return errors.New("model mapping has a key that is not a string")
	}
	fields, ok := model.(map[string]any)
	if !ok {
		return nil
	}
	fields["maxTokens"] = e.answers.Bounds.OutputTokens
	if e.answers.Bounds.OutputTokens == 1234 {
		fields["maxTokens"] = 8192
	}
	delete(fields, "omitMaxOutputTokens")
	if err := rekey(fields["headers"], original, command); err != nil {
		return err
	}
	return currentToolDeclarations(fields)
}

// currentToolDeclarations changes only the declaration policy, creating compat when absent.
// It refuses present compat values that are not objects with string keys, null included.
func currentToolDeclarations(fields map[string]any) error {
	compat, present := fields["compat"]
	if !present {
		compat = map[string]any{}
		fields["compat"] = compat
	}
	values, ok := compat.(map[string]any)
	if !ok {
		return errors.New("compat is not an object with string keys")
	}
	values["supportsMidConversationToolChanges"] = false
	return nil
}

// rekey hands command to each header of headers whose value is original, the routes file's own
// apiKey for the provider.
// It refuses present, non-null headers that are not objects with string keys.
func rekey(headers any, original, command string) error {
	fields, ok := headers.(map[string]any)
	if headers != nil && !ok {
		return errors.New("headers is not an object with string keys")
	}
	if original == "" {
		return nil
	}
	for name, value := range fields {
		if value == original {
			fields[name] = command
		}
	}
	return nil
}

// listOf is value as a YAML sequence's items, none for anything else.
func listOf(value any) []any {
	items, _ := value.([]any)
	return items
}

// settingsHeader opens the settings the engine writes.
const settingsHeader = "# The Legion daemon's answer engine writes this file before every answer; a change made here\n" +
	"# is lost.\n"

// settings are the settings an answer's Oh My Pi reads, at two layers of its settings (Settings in
// config/settings.ts at the pin). With no request's chains or roles (writeConfiguration) they are
// its global layer, its agent directory's config.yml, the same for every answer. With a request's
// configured chains and raw merged modelRoles record (writeAnswerSettings), they are the
// answer's own settings file (settingsFile). process hands it to Oh My Pi as the --config overlay,
// above a project's settings. Oh My Pi resumes into the recorded working directory whenever it can
// enter it, and reads that directory as its project (switchToResumedProject, main.ts at the pin):
// on a host the daemon shares with its agents, the agent's own working copy. They set:
//
//   - mcp.enableProjectConfig false, so Oh My Pi loads no MCP server a project's .mcp.json or
//     mcp.json names (mcp/settings.ts and loadAllMCPConfigs in mcp/config.ts at the pin). Other
//     sources add tools too, so run.checkTools's reading of get_state stays what refuses any tool
//     the engine did not offer;
//   - under modelRoles, the asking agent's raw merged record, as omp config list --json prints it,
//     each entry unchanged and in request order, except judge. The answering Oh My Pi normalizes
//     it (Settings.getModelRoles and modelRoleValueFromUnknown in config/settings.ts at the pin):
//     it keeps a string, joins an all-string array with commas and drops any other value. It
//     expands the configured default chain onto assigned roles without their own chain
//     (getRetryFallbackChains in session/retry-fallback-chains.ts at the pin). It matches a role's
//     chain through its assignment, except default:
//     resolveRetryFallbackChainKey uses the default chain when no other key matches, assigned or
//     not, with the current model as its primary where default has no assignment
//     (getRetryFallbackEffectiveChain). The answer starts on the session's recorded model, never
//     on modelRoles.default. Where Oh My Pi cannot restore it, the RPC process has no UI and exits
//     with SessionModelRestoreError (createAgentSession in sdk.ts at the pin), which the engine
//     reports as OmpFailed;
//   - after them, the engine's judge role, over any assignment the request holds for judge: the
//     model of the call a session whose thinking level is `auto` makes before its prompt to pick
//     the prompt's level (classifyDifficulty in
//     auto-thinking/classifier.ts and ModelControls.applyAutoThinkingLevel at the pin), which reads
//     the prompt: the models answers.prices prices, cheapest first (judgeModels), of which Oh My Pi
//     takes the first it holds a route and a key for, and no other model of the role's chain
//     (retry.fallbackChains.judge empty, whatever chain the request's chains hold for judge;
//     resolveRoleChain in config/model-resolver.ts at the pin). Where that one is not the session's
//     own model, the judge adds the session's model as the last candidate, tried after the first
//     fails, since neither is TypeSafe's native judge (withSessionFallback in judgment/index.ts at
//     the pin); run.checkModel refuses a session whose model answers.prices does not price before
//     the prompt, so that candidate is priced too, and run.countJudge prices its calls as any other.
//     The role's own defaults would send the prompt to typesafe/jev-1.14.0, a small model such as
//     claude-haiku-5-5, or the session's model, whichever Oh My Pi first holds a key for
//     (role-defaults "judge" and "smol" in the catalog's compat/rules/runtime/behavior.kdl at the
//     pin), so to a model answers.prices need not price and a provider the answer need not use.
//     The classifier has a bound of its own, 4 s (#AUTO_THINKING_TIMEOUT_MS in
//     session/model-controls.ts at the pin): where it holds no candidate, or its candidates' calls
//     fail or run past that bound, the prompt runs at a concrete level (applyAutoThinkingLevel's
//     fallback). The run counts each judge call's tokens and cost (run.judge);
//   - contextPromotion.enabled false, so no context overflow moves the answer to a larger model
//     (cfgContextPromotionEnabled in session/context-settings.ts at the pin);
//   - with a non-judge chain, retry.modelFallback true and the configured chains under
//     retry.fallbackChains (cfgRetryModelFallback and cfgRetryFallbackChains in session/settings.ts
//     at the pin). Oh My Pi expands them itself (getRetryFallbackChains), so a failed model call
//     follows the agent's own chain under its own retry rules (TurnRecovery in
//     session/turn-recovery.ts at the pin): a refused call goes on on the next model whose route it
//     does not hold cooling. Each such call counts against the model_calls bound, and run.count
//     prices it at its own model's price. The chains keep the request's JSON key order and each
//     chain's selector order: Oh My Pi takes the first of keys that match a model equally
//     (resolveRetryFallbackChainKey in session/retry-fallback-chains.ts at the pin). Judge's empty
//     chain is appended after them; it is a kind role, never matched by the session's model. With
//     no request chains they leave retry.modelFallback at Oh My Pi's default (true). With no
//     applicable chain, a call the provider refuses ends the answer (ProviderError).
//
// Every string the request supplies, a role's key or value (an array's items and an object's keys
// and values among them) and a chain's key or selectors, is a double-quoted scalar (quoted), so Oh
// My Pi reads each one back unchanged, its line breaks, tabs and edge spaces included.
//
// Oh My Pi merges its layers in order, the global layer, a project's, then the overlay, each over
// the one below it key by key, a record's keys such as retry.fallbackChains' and modelRoles' too,
// and takes a list whole (#deepMerge in config/settings.ts at the pin). Each merged record puts the
// higher layer's keys first, then base-only keys, so the overlay keeps the request's key order even
// where a project's settings hold the same keys. Its chain for a key replaces the chain the layers
// below hold for it, and judge's empty chain outranks any other; its assignment of a role replaces
// theirs, judge's among them. An overlay's null replaces a lower layer's value (#mergeOwnLayers
// and #deepMerge); only a project's null roles are filtered. A null or another dropped role value
// in the answer's overlay replaces the same project-layer key, as in the agent's run. The engine
// writes no null of its own elsewhere. A key below stays unless the overlay names it. The global
// layer holds no request's chains or roles: answers run at once, and one answer's there would
// reach every answer started meanwhile.
// A project's chain or role assignment whose key the overlay does not name can still
// apply, as it can in the agent's own run in that working copy; each call is counted and priced.
func settings(prices map[string]config.AnswerPrice, chains FallbackChains) ([]byte, error) {
	str := func(value string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value} }
	var document settingsDocument
	roles := yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: make([]*yaml.Node, 0, 2*(len(chains.roles)+1))}
	ordered := yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: make([]*yaml.Node, 0, 2*(len(chains.entries)+1))}
	for _, role := range chains.roles {
		if role.role != "judge" {
			roles.Content = append(roles.Content, quoted(role.role), role.value)
		}
	}
	for _, entry := range chains.entries {
		if entry.key == "judge" {
			continue
		}
		selectors := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: make([]*yaml.Node, 0, len(entry.selectors))}
		for _, selector := range entry.selectors {
			selectors.Content = append(selectors.Content, quoted(selector))
		}
		ordered.Content = append(ordered.Content, quoted(entry.key), selectors)
		document.Retry.ModelFallback = true
	}
	roles.Content = append(roles.Content, str("judge"), str(strings.Join(judgeModels(prices), ", ")))
	document.ModelRoles = roles
	ordered.Content = append(ordered.Content, str("judge"), &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"})
	document.Retry.FallbackChains = ordered
	body, err := yaml.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("answer: write the settings: %w", err)
	}
	return append([]byte(settingsHeader), body...), nil
}

// settingsDocument is the settings as settings writes them, its groups in this order;
// modelFallback is left out where it is false. ModelRoles is a mapping in settings' order: the
// request's role assignments, then judge.
type settingsDocument struct {
	MCP struct {
		EnableProjectConfig bool `yaml:"enableProjectConfig"`
	} `yaml:"mcp"`
	ModelRoles yaml.Node `yaml:"modelRoles"`
	Retry      struct {
		ModelFallback  bool      `yaml:"modelFallback,omitempty"`
		FallbackChains yaml.Node `yaml:"fallbackChains"`
	} `yaml:"retry"`
	ContextPromotion struct {
		Enabled bool `yaml:"enabled"`
	} `yaml:"contextPromotion"`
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
// at a time: the settings every answer shares, with no request's chains and no request's role
// assignments, into config.yml, then the routes into models.yml (writeAgentFile). A routes file
// that cannot be read at an answer leaves the last routes written in place (Answer logs it); New
// refuses one.
func (e *Engine) writeConfiguration() error {
	e.configMu.Lock()
	defer e.configMu.Unlock()
	routes, err := e.routes()
	if err != nil {
		return err
	}
	shared, err := settings(e.answers.Prices, FallbackChains{})
	if err != nil {
		return err
	}
	if err := e.writeAgentFile("config.yml", shared); err != nil {
		return err
	}
	return e.writeAgentFile("models.yml", routes)
}

// writeAnswerSettings writes req's configured fallback chains and raw merged modelRoles record
// (settings), both in request order, into the answer's own settings file (settingsFile), 0600,
// before its process starts. Each role entry is unchanged, null included. Oh My Pi normalizes the
// record (Settings.getModelRoles) and expands default chains itself (getRetryFallbackChains at the
// pin). Each answer has its own file: answers run at once, each on its own session
// (internal/answerloop runs several workers), and can carry different chains and roles. No
// request's chains or assignments go into a file another answer's Oh My Pi reads.
func (e *Engine) writeAnswerSettings(req Request, work string) error {
	content, err := settings(e.answers.Prices, req.FallbackChains)
	if err != nil {
		return err
	}
	if err := os.WriteFile(settingsFile(work), content, 0o600); err != nil {
		return fmt.Errorf("answer: write the answer's settings: %w", err)
	}
	return nil
}

// writeAgentFile writes content into the agent directory's file name, 0600, by a rename so a
// process starting meanwhile reads the old file or the new one whole (paneuser.Modes.WriteFile:
// the zero Modes, since the answer's Oh My Pi runs as the daemon's own user), and
// only where they differ, so Oh My Pi's own reload sees no change it need act on.
func (e *Engine) writeAgentFile(name string, content []byte) error {
	path := filepath.Join(e.agentDir(), name)
	if current, err := os.ReadFile(path); err == nil && bytes.Equal(current, content) {
		return nil
	}
	if err := (paneuser.Modes{}).WriteFile(path, 0o600, string(content)); err != nil {
		return fmt.Errorf("answer: write %s: %w", name, err)
	}
	return nil
}
