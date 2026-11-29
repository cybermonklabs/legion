package answer

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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

// process is the Oh My Pi that answers req, in work, with keys, each provider's key read for this
// answer. Its arguments are `--mode rpc --resume <the session's full id>`, the store's
// `--session-dir <dir>` for a files store, and offFlags; never --model, --max-cost or --max-time,
// so the session's own model and thinking level answer and the engine keeps the bounds itself.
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
//   - AWS_EC2_METADATA_DISABLED=true, so no start probes a cloud metadata endpoint for credentials;
//   - one variable per provider whose key was read (keyVariables), which the routes name as that
//     provider's apiKey: Oh My Pi reads it again at every request, and the key is in no file.
//
// So it carries no OMP_PROFILE, PI_PROFILE, XDG_* or PI_CONFIG_FILES, nothing of the agents'
// configuration, and no other variable of the daemon's.
func (e *Engine) process(req Request, work string, keys map[config.AnswerProvider]string) process {
	args := []string{"--mode", "rpc", "--resume", req.Agent.Session}
	if req.Store.SessionDir != "" {
		args = append(args, "--session-dir", req.Store.SessionDir)
	}
	args = append(args, offFlags...)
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
	for provider, key := range keys {
		env = append(env, e.keyVariables[provider]+"="+key)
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

// readKeys reads each provider's key for one answer (config.AnswerCredential.Read, the file read
// again or the command run again), answering the keys read and why each other one was not. A key
// that cannot be read stops only an answer on that provider's model (run.checkModel).
func (e *Engine) readKeys(ctx context.Context) (map[config.AnswerProvider]string, map[config.AnswerProvider]error) {
	keys := map[config.AnswerProvider]string{}
	failed := map[config.AnswerProvider]error{}
	for provider, endpoint := range e.answers.Providers {
		key, err := endpoint.Credential.Read(ctx)
		if err != nil {
			failed[provider] = err
			continue
		}
		keys[provider] = key
	}
	return keys, failed
}

// keyVariables names the variable each provider's key is handed to Oh My Pi in:
// LEGION_ANSWER_KEY_ and the provider's name upper-cased, each character that is no ASCII letter
// or digit an underscore. Two providers whose names give the same variable are refused.
func keyVariables(providers map[config.AnswerProvider]config.AnswerEndpoint) (map[config.AnswerProvider]string, error) {
	variables := map[config.AnswerProvider]string{}
	taken := map[string]config.AnswerProvider{}
	for provider := range providers {
		variable := "LEGION_ANSWER_KEY_" + strings.Map(func(r rune) rune {
			switch {
			case r >= 'a' && r <= 'z':
				return r - 'a' + 'A'
			case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
				return r
			default:
				return '_'
			}
		}, string(provider))
		if other, ok := taken[variable]; ok {
			return nil, fmt.Errorf("answer: answers.providers %q and %q would hand their keys in one variable, %s", other, provider, variable)
		}
		taken[variable] = provider
		variables[provider] = variable
	}
	return variables, nil
}

// routesHeader opens the routes the engine writes.
const routesHeader = "# The Legion daemon's answer engine writes this file from answers.routes_file before every\n" +
	"# answer; a change made here is lost.\n"

// routes are the model routes an answer's Oh My Pi reads (its agent directory's models.yml): the
// providers of answers.routes_file that answers.providers names, and no other, each as that file
// gives it but for its endpoint and its key, which are answers.providers': baseUrl is the
// provider's base_url, apiKey the variable its key is handed in (keyVariables), and so is every
// header, the provider's or a model's, that carried the file's own apiKey; and each model the
// provider lists or overrides has its output limit (maxTokens) set to the output_tokens bound, with
// any omitMaxOutputTokens dropped so every request carries the limit. A provider answers.providers
// names that the file does not is refused.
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
		variable := e.keyVariables[provider]
		original, _ := route["apiKey"].(string)
		route["baseUrl"] = endpoint.BaseURL
		route["apiKey"] = variable
		rekey(route["headers"], original, variable)
		for _, model := range listOf(route["models"]) {
			e.bound(model, original, variable)
		}
		if overrides, ok := route["modelOverrides"].(map[string]any); ok {
			for id, override := range overrides {
				if override == nil {
					override = map[string]any{}
					overrides[id] = override
				}
				if model, ok := override.(map[string]any); ok {
					e.bound(model, original, variable)
				}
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

// bound sets model's output limit to the output_tokens bound and hands its key headers the
// engine's variable (routes).
func (e *Engine) bound(model any, original, variable string) {
	fields, ok := model.(map[string]any)
	if !ok {
		return
	}
	fields["maxTokens"] = e.answers.Bounds.OutputTokens
	delete(fields, "omitMaxOutputTokens")
	rekey(fields["headers"], original, variable)
}

// rekey hands variable to each header of headers whose value is original, the routes file's own
// apiKey for the provider.
func rekey(headers any, original, variable string) {
	fields, ok := headers.(map[string]any)
	if !ok || original == "" {
		return
	}
	for name, value := range fields {
		if value == original {
			fields[name] = variable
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

// settings are the settings an answer's Oh My Pi reads (its agent directory's config.yml, the
// global layer of its settings, config/settings.ts at the pin): mcp.enableProjectConfig false, so
// it loads no MCP server a project's .mcp.json or mcp.json names (mcp/settings.ts and
// loadAllMCPConfigs in mcp/config.ts at the pin). Oh My Pi resumes a session into its recorded
// working directory whenever it can enter it, and reads that directory as its project
// (switchToResumedProject, main.ts at the pin): on a host the daemon shares with its agents, the
// agent's own working copy, whose MCP servers would add tools. A project's own settings outrank
// these (its .omp/config.yml), and other sources add tools too, so run.checkTools's reading of
// get_state stays what refuses any tool the engine did not offer.
const settings = settingsHeader + "mcp:\n  enableProjectConfig: false\n"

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
	if err := e.writeAgentFile("config.yml", []byte(settings)); err != nil {
		return err
	}
	return e.writeAgentFile("models.yml", routes)
}

// writeAgentFile writes content into the agent directory's file name, 0600, by a rename so a
// process starting meanwhile reads the old file or the new one whole, and only where they differ,
// so Oh My Pi's own reload sees no change it need act on.
func (e *Engine) writeAgentFile(name string, content []byte) error {
	path := filepath.Join(e.agentDir(), name)
	if current, err := os.ReadFile(path); err == nil && bytes.Equal(current, content) {
		return nil
	}
	temp, err := os.CreateTemp(e.agentDir(), "."+name+".*")
	if err != nil {
		return fmt.Errorf("answer: write %s: %w", name, err)
	}
	defer os.Remove(temp.Name())
	if _, err := temp.Write(content); err != nil {
		_ = temp.Close()
		return fmt.Errorf("answer: write %s: %w", name, err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("answer: write %s: %w", name, err)
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return fmt.Errorf("answer: write %s: %w", name, err)
	}
	return nil
}
