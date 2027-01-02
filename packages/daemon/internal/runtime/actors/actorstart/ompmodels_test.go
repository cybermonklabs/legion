package actorstart_test

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	testGateway = "https://model-gateway.legion.example"
	testKeyFile = "'!cat /var/run/model-gateway-key/key'"
	// testModels is an operator's models.yml in the shape of the pod's provider block: a provider
	// whose header carries its key, a model with a base of its own, a model override, and a key
	// beside providers that the start keeps.
	testModels = `providers:
  anthropic:
    baseUrl: https://model-gateway.legion.example
    auth: apiKey
    api: anthropic-messages
    apiKey: ` + testKeyFile + `
    headers:
      x-litellm-tags: legion
      x-api-key: ` + testKeyFile + `
    models:
      - {id: claude-fable-5, name: Claude Fable 5, reasoning: true, contextWindow: 1000000}
  openai:
    baseUrl: https://model-gateway.legion.example/v1
    apiKey: ` + testKeyFile + `
    models:
      - id: gpt-6.2-sol-daybreak
        api: openai-responses
        baseUrl: https://MODEL-gateway.legion.example:443/v1
        headers:
          X-LiteLLM-Tags: openai
    modelOverrides:
      gpt-6.1-sol: {contextWindow: 922000}
equivalence:
  fable: [anthropic/claude-fable-5]
`
)

func testOMPModels(t *testing.T) actorstart.OMPModels {
	t.Helper()
	models, err := actorstart.ParseOMPModels([]byte(testModels), testGateway)
	if err != nil {
		t.Fatalf("ParseOMPModels: %v", err)
	}
	return models
}

type writtenModels struct {
	Providers map[string]struct {
		BaseURL string            `yaml:"baseUrl"`
		APIKey  string            `yaml:"apiKey"`
		Headers map[string]string `yaml:"headers"`
		Models  []struct {
			ID      string            `yaml:"id"`
			BaseURL string            `yaml:"baseUrl"`
			APIKey  string            `yaml:"apiKey"`
			Headers map[string]string `yaml:"headers"`
		} `yaml:"models"`
		ModelOverrides map[string]map[string]any `yaml:"modelOverrides"`
	} `yaml:"providers"`
	Equivalence map[string][]string `yaml:"equivalence"`
}

func readWritten(t *testing.T, body string) writtenModels {
	t.Helper()
	var written writtenModels
	if err := yaml.Unmarshal([]byte(body), &written); err != nil {
		t.Fatalf("the start's models.yml does not parse: %v\n%s", err, body)
	}
	return written
}

// An Oh My Pi role in an actor reads the operator's model routes where a pod's role reads them, in
// models.yml in Oh My Pi's agent directory, which no flag or variable moves: its start writes its
// own copy as a generation's file, with the model-gateway token command as each provider's key and
// as the header that carried the operator's key, and Oh My Pi's argv first copies it into place.
// Oh My Pi is still the start's agent executable, and every other key of the file is kept. An
// issue's role sends the tags of its issue in x-litellm-tags over the operator's; the controller,
// which has no LEGION_ISSUE, keeps the operator's.
func TestAnActorsOhMyPiStartWritesTheModelRoutesOfItsActor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		spec runtime.SpawnSpec
		tags string
	}{
		{"an issue's tester", issueSpec(t, claim.RoleTester, runtime.BackendOmp), "legion-project:LEGION,legion-issue:" + testIssue},
		{"the controller", controllerSpec(t), "legion"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := input(t, tc.spec)
			in.Operator = append(in.Operator, "OMP_PROFILE=work", "PI_PROFILE=work", "HOME=/root", "PI_CONFIG_DIR=.config/omp",
				"OMP_CONFIG_ROOT=/srv/omp")
			frame := frameOf(t, in)
			env := map[string]string{}
			for _, pair := range frame.Env {
				name, value, _ := strings.Cut(pair, "=")
				if _, twice := env[name]; twice && (name == "HOME" || name == "OMP_PROFILE" || name == "PI_CONFIG_DIR") {
					t.Errorf("the start's env names %s twice: %q", name, frame.Env)
				}
				env[name] = value
			}
			if env["HOME"] != "/home/legion" || env["OMP_PROFILE"] != "legion" || env["PI_CONFIG_DIR"] != ".omp" {
				t.Errorf("the start's HOME, OMP_PROFILE, PI_CONFIG_DIR are %q, %q, %q; want /home/legion, legion, .omp over the operator's",
					env["HOME"], env["OMP_PROFILE"], env["PI_CONFIG_DIR"])
			}
			for _, name := range []string{"PI_PROFILE", "OMP_CONFIG_ROOT"} {
				if value, held := env[name]; held {
					t.Errorf("the start's env sets %s=%s, which would move Oh My Pi's agent directory", name, value)
				}
			}
			if dir, err := ompdirs.AgentDir(env, "/"); err != nil || dir != actorstart.OMPAgentDir || filepath.Dir(actorstart.OMPModelsFile) != dir {
				t.Errorf("Oh My Pi's agent directory under the start's env is %q, %v; want %s, where the start installs models.yml (%s)",
					dir, err, actorstart.OMPAgentDir, actorstart.OMPModelsFile)
			}
			body, held := frame.Files["omp-models.yml"]
			if !held {
				t.Fatalf("the start's files %v hold no omp-models.yml", slices.Sorted(maps.Keys(frame.Files)))
			}
			key := tokenCommand(t, in.ModelToken)
			written := readWritten(t, body)
			anthropic, openai := written.Providers["anthropic"], written.Providers["openai"]
			switch {
			case len(written.Providers) != 2 || anthropic.BaseURL != testGateway || openai.BaseURL != testGateway+"/v1":
				t.Errorf("the start's providers are %+v, want the operator's two at their bases", written.Providers)
			case anthropic.APIKey != key || openai.APIKey != key:
				t.Errorf("the providers' keys are %q and %q, want the model-gateway token command %q", anthropic.APIKey, openai.APIKey, key)
			case anthropic.Headers["x-api-key"] != key || anthropic.Headers["x-litellm-tags"] != tc.tags:
				t.Errorf("the anthropic headers are %v, want x-api-key the token command and x-litellm-tags %q", anthropic.Headers, tc.tags)
			case len(anthropic.Models) != 1 || anthropic.Models[0].ID != "claude-fable-5" || len(openai.Models) != 1 ||
				openai.Models[0].BaseURL != "https://MODEL-gateway.legion.example:443/v1" || openai.ModelOverrides["gpt-6.1-sol"]["contextWindow"] != 922000:
				t.Errorf("the start's models are %+v and %+v, want the operator's", anthropic.Models, openai)
			case len(written.Equivalence["fable"]) != 1:
				t.Errorf("the start's file keeps equivalence %v, want the operator's", written.Equivalence)
			case strings.Contains(body, "/var/run/model-gateway-key"):
				t.Errorf("the start's file still names the pod's key file:\n%s", body)
			}
			argv := agentArgv(t, frame)
			file := actorstart.GenerationDir(tc.spec.Generation) + "/omp-models.yml"
			if len(argv) < 5 || argv[0] != "/bin/sh" || argv[1] != "-c" || !strings.Contains(argv[2], " '"+file+"' ") ||
				argv[3] != "legion-omp-models" || argv[4] != "/opt/omp/bin/omp" {
				t.Fatalf("the agent's argv is %q, want sh installing %s before Oh My Pi", argv, file)
			}
			if frame.AgentExecutable != "/opt/omp/bin/omp" {
				t.Errorf("the start's agent executable is %q, want Oh My Pi's, which sh execs", frame.AgentExecutable)
			}
			if flagValue(t, argv, "--model") != tc.spec.OhMyPiModel() {
				t.Errorf("the agent's argv %q does not run Oh My Pi's model", argv)
			}
		})
	}
}

// The install before Oh My Pi copies the generation's models.yml to Oh My Pi's agent directory,
// making it, over a file or a link left there, and execs the agent with its argv. The test runs the
// script with the agent directory moved under a temporary directory.
func TestTheModelRoutesInstallCopiesTheFileAndExecsTheAgent(t *testing.T) {
	t.Parallel()
	frame := frameOf(t, input(t, issueSpec(t, claim.RoleTester, runtime.BackendOmp)))
	argv := agentArgv(t, frame)
	if len(argv) < 5 || argv[0] != "/bin/sh" {
		t.Fatalf("the agent's argv is %q, want the install", argv)
	}
	root := t.TempDir()
	agentDir := filepath.Join(root, "home", ".omp", "profiles", "legion", "agent")
	script := argv[2]
	if !strings.Contains(script, actorstart.OMPAgentDir) {
		t.Fatalf("the install %q names no %s", script, actorstart.OMPAgentDir)
	}
	source := filepath.Join(root, "omp-models.yml")
	file := actorstart.GenerationDir(frame.Generation) + "/omp-models.yml"
	if !strings.Contains(script, file) {
		t.Fatalf("the install %q names no %s", script, file)
	}
	script = strings.ReplaceAll(strings.ReplaceAll(script, actorstart.OMPAgentDir, agentDir), file, source)
	// A launcher that runs an agent program looks for each absolute argument in its image before it
	// writes the start's files (launcher agentFilesOfTheImage): the install adds none but sh's.
	for _, each := range argv[:4] {
		if filepath.IsAbs(each) && each != "/bin/sh" {
			t.Errorf("the install's argument %s names a file, which the launcher of an agent program looks for in its image before the start's files are written", each)
		}
	}
	if err := os.WriteFile(source, []byte(frame.Files["omp-models.yml"]), 0o600); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(root, "elsewhere.yml")
	for _, left := range []string{"file", "link"} {
		if err := os.RemoveAll(filepath.Join(root, "home")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(agentDir, 0o755); err != nil {
			t.Fatal(err)
		}
		switch left {
		case "file":
			if err := os.WriteFile(filepath.Join(agentDir, "models.yml"), []byte("providers: {}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		case "link":
			if err := os.Symlink(elsewhere, filepath.Join(agentDir, "models.yml")); err != nil {
				t.Fatal(err)
			}
		}
		out, err := exec.Command(argv[0], argv[1], script, argv[3], "/bin/echo", "started", "--mode", "rpc").CombinedOutput()
		if err != nil || string(out) != "started --mode rpc\n" {
			t.Fatalf("%s left: the install ran %q, %v; want the agent's argv run", left, out, err)
		}
		installed := filepath.Join(agentDir, "models.yml")
		info, err := os.Lstat(installed)
		if err != nil || !info.Mode().IsRegular() {
			t.Fatalf("%s left: %s is %v, %v; want a file", left, installed, info, err)
		}
		if got, err := os.ReadFile(installed); err != nil || string(got) != frame.Files["omp-models.yml"] {
			t.Errorf("%s left: %s holds %q, %v; want the start's models.yml", left, installed, got, err)
		}
		if _, err := os.Lstat(elsewhere); err == nil {
			t.Errorf("%s left: the install wrote %s through the link", left, elsewhere)
		}
	}
	if actorstart.OMPModelsFile != "/home/legion/.omp/profiles/legion/agent/models.yml" {
		t.Errorf("OMPModelsFile = %s, want the path a pod mounts the operator's models.yml at", actorstart.OMPModelsFile)
	}
}

// The key of each provider is `!` and the token command, each word quoted for the shell Oh My Pi
// runs it with: the shell reads back exactly the command Codex runs (ModelTokenAuth).
func TestTheModelRoutesKeyIsTheTokenCommandTheShellReadsBack(t *testing.T) {
	t.Parallel()
	in := input(t, issueSpec(t, claim.RoleTester, runtime.BackendOmp))
	in.ModelToken.CAFile = "/etc/legion/egress/it's ca.pem"
	key := readWritten(t, frameOf(t, in).Files["omp-models.yml"]).Providers["anthropic"].APIKey
	command, found := strings.CutPrefix(key, "!")
	if !found {
		t.Fatalf("the key %q is no Oh My Pi command", key)
	}
	out, err := exec.Command("/bin/sh", "-c", "set -- "+command+"; printf '%s\\n' \"$@\"").Output()
	if err != nil {
		t.Fatal(err)
	}
	auth, err := actorstart.ModelTokenAuth(in.ModelToken)
	if err != nil {
		t.Fatal(err)
	}
	want := append([]string{auth.Command}, auth.Args...)
	if got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); !slices.Equal(got, want) {
		t.Errorf("the shell reads the key's command as %q, want %q", got, want)
	}
}

// A start's own headers go over each provider's headers, and over the headers of each model that
// names some, replacing a header of the same name in any case; a model that names none takes the
// provider's. The operator's file is not changed by a start.
func TestTheModelRoutesOfAStartCarryItsOwnHeaders(t *testing.T) {
	t.Parallel()
	models := testOMPModels(t)
	own := map[string]string{"X-Litellm-Tags": "legion-project:legion,legion-issue:LEGION-208"}
	body, err := models.StartFile("!key", own)
	if err != nil {
		t.Fatal(err)
	}
	written := readWritten(t, body)
	anthropic, openai := written.Providers["anthropic"], written.Providers["openai"]
	tags := own["X-Litellm-Tags"]
	switch {
	case len(anthropic.Headers) != 2 || anthropic.Headers["X-Litellm-Tags"] != tags || anthropic.Headers["x-api-key"] != "!key":
		t.Errorf("the anthropic headers are %v, want the start's tags over the operator's, and the key's header", anthropic.Headers)
	case len(openai.Headers) != 1 || openai.Headers["X-Litellm-Tags"] != tags:
		t.Errorf("the openai headers are %v, want only the start's tags", openai.Headers)
	case len(openai.Models[0].Headers) != 1 || openai.Models[0].Headers["X-Litellm-Tags"] != tags:
		t.Errorf("the openai model's headers are %v, want the start's tags over the model's", openai.Models[0].Headers)
	case anthropic.Models[0].Headers != nil:
		t.Errorf("the anthropic model's headers are %v, want none: it takes the provider's", anthropic.Models[0].Headers)
	}
	again, err := models.StartFile("!other", nil)
	if err != nil {
		t.Fatal(err)
	}
	if first := readWritten(t, again); first.Providers["anthropic"].Headers["x-litellm-tags"] != "legion" || first.Providers["openai"].Headers != nil {
		t.Errorf("a later start's headers are %v and %v, want the operator's: an earlier start changed them",
			first.Providers["anthropic"].Headers, first.Providers["openai"].Headers)
	}
}

// TestAnActorsOhMyPiStartSendsTheTagsOfItsSpecsIssue builds the Oh My Pi start of issue A and of
// issue B, of another Dispatch project, in an actor, with the operator's model routes: the
// models.yml of each start carries x-litellm-tags with legion-project and legion-issue of its own
// LEGION_ISSUE, on each provider, on each model that names headers of its own and on each model
// override that names some, in place of the operator's header of that name in any case. So a start
// that sends no header, one fixed issue or one fixed project fails.
func TestAnActorsOhMyPiStartSendsTheTagsOfItsSpecsIssue(t *testing.T) {
	t.Parallel()
	routes := strings.Replace(testModels, "gpt-6.1-sol: {contextWindow: 922000}", "gpt-6.1-sol: {contextWindow: 922000, headers: {X-LiteLLM-Tags: old}}", 1)
	for _, tc := range []struct{ issue, tags string }{
		{testIssue, "legion-project:LEGION,legion-issue:" + testIssue},
		{"INFRA-12", "legion-project:INFRA,legion-issue:INFRA-12"},
	} {
		t.Run(tc.issue, func(t *testing.T) {
			t.Parallel()
			spec := issueSpec(t, claim.RoleTester, runtime.BackendOmp)
			token, err := claim.NewToken(testProject, tc.issue, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			spec.Claim, spec.Tree, spec.Issue = token, tc.issue, tc.issue
			in := input(t, spec)
			if in.OMPModels, err = actorstart.ParseOMPModels([]byte(routes), testGateway); err != nil {
				t.Fatal(err)
			}
			frame := frameOf(t, in)
			if got := shimwire.EnvValue(frame.Env, "LEGION_ISSUE"); got != tc.issue {
				t.Fatalf("the start's LEGION_ISSUE is %q, want the spec's %q", got, tc.issue)
			}
			written := readWritten(t, frame.Files["omp-models.yml"])
			anthropic, openai := written.Providers["anthropic"], written.Providers["openai"]
			override := map[string]string{}
			if headers, ok := openai.ModelOverrides["gpt-6.1-sol"]["headers"].(map[string]any); ok {
				for name, value := range headers {
					override[name], _ = value.(string)
				}
			}
			for name, headers := range map[string]map[string]string{
				"the anthropic provider": anthropic.Headers, "the openai provider": openai.Headers,
				"the openai model": openai.Models[0].Headers, "the openai model override": override,
			} {
				var tagHeaders []string
				for header := range headers {
					if strings.EqualFold(header, runtime.SpendTagsHeader) {
						tagHeaders = append(tagHeaders, header)
					}
				}
				if len(tagHeaders) != 1 || headers[runtime.SpendTagsHeader] != tc.tags {
					t.Errorf("%s of the start of %s has the headers %v, want one %s, %q", name, tc.issue, headers, runtime.SpendTagsHeader, tc.tags)
				}
			}
			if anthropic.Models[0].Headers != nil {
				t.Errorf("the anthropic model has the headers %v, want none: it takes the provider's", anthropic.Models[0].Headers)
			}
		})
	}
}

// TestAControllersTagHeaderNeverCarriesTheModelToken builds the controller's Oh My Pi start with the
// operator's model routes where x-litellm-tags has the value of the provider's key: the header that
// carried the key gets the model-gateway token command, and x-litellm-tags keeps the operator's
// value. A tag header with the command would have Oh My Pi run it and send the token as a tag.
func TestAControllersTagHeaderNeverCarriesTheModelToken(t *testing.T) {
	t.Parallel()
	in := input(t, controllerSpec(t))
	routes := strings.Replace(testModels, "x-litellm-tags: legion", "x-litellm-tags: "+testKeyFile, 1)
	var err error
	if in.OMPModels, err = actorstart.ParseOMPModels([]byte(routes), testGateway); err != nil {
		t.Fatal(err)
	}
	key, original := tokenCommand(t, in.ModelToken), strings.Trim(testKeyFile, "'")
	anthropic := readWritten(t, frameOf(t, in).Files["omp-models.yml"]).Providers["anthropic"]
	if anthropic.Headers["x-litellm-tags"] != original || anthropic.Headers["x-api-key"] != key {
		t.Errorf("the controller's anthropic headers are %v, want x-litellm-tags %q as the operator wrote it and x-api-key the token command %q",
			anthropic.Headers, original, key)
	}
}

// A start with no model routes, and a Claude Code or Codex start, writes no models.yml and runs its
// agent's argv as it is.
func TestAStartWithoutOhMyPiModelRoutesWritesNone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		spec   runtime.SpawnSpec
		routes bool
	}{
		{"Oh My Pi with no routes", issueSpec(t, claim.RoleTester, runtime.BackendOmp), false},
		{"Claude Code", issueSpec(t, claim.RoleTester, runtime.BackendClaude), true},
		{"Codex", issueSpec(t, claim.RoleImplementer, runtime.BackendCodex), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := input(t, tc.spec)
			if !tc.routes {
				in.OMPModels = actorstart.OMPModels{}
			}
			frame := frameOf(t, in)
			if _, held := frame.Files["omp-models.yml"]; held {
				t.Errorf("the start's files hold omp-models.yml, want none")
			}
			if argv := agentArgv(t, frame); slices.Contains(argv, "legion-omp-models") {
				t.Errorf("the agent's argv %q installs model routes, want none", argv)
			}
		})
	}
}

// The daemon refuses at boot an operator's model routes that an actor's Oh My Pi cannot use: a file
// that names no provider, or a provider that would call a host past the model gateway, the one
// model host an actor's egress passes.
func TestOhMyPiModelRoutesThatReachPastTheModelGatewayAreRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, old, new, want string
	}{
		{"no YAML mapping", testModels, "- providers\n", "is not an Oh My Pi model-routes file"},
		{"no providers", testModels, "equivalence: {}\n", "no top-level providers mapping"},
		{"an empty providers mapping", testModels, "providers: {}\n", "no top-level providers mapping"},
		{"a provider that is no mapping", testModels, "providers:\n  anthropic: [x]\n", "its provider anthropic is not a mapping"},
		{"a provider with no base", "    baseUrl: https://model-gateway.legion.example/v1\n", "", "its provider openai names no baseUrl"},
		{"a provider at a public host", "    baseUrl: https://model-gateway.legion.example\n", "    baseUrl: https://api.anthropic.com\n",
			`the baseUrl "https://api.anthropic.com" of its provider anthropic is not an https URL at the model gateway model-gateway.legion.example:443`},
		{"a provider over http", "    baseUrl: https://model-gateway.legion.example\n", "    baseUrl: http://model-gateway.legion.example\n", "of its provider anthropic"},
		{"a provider at another port", "    baseUrl: https://model-gateway.legion.example\n", "    baseUrl: https://model-gateway.legion.example:8443\n", "of its provider anthropic"},
		{"a provider with a user", "    baseUrl: https://model-gateway.legion.example\n", "    baseUrl: https://me@model-gateway.legion.example\n", "of its provider anthropic"},
		{"a model at a public host", "https://MODEL-gateway.legion.example:443/v1", "https://api.openai.com/v1", "of its provider openai model gpt-6.2-sol-daybreak"},
		{"a model override at a public host", "{contextWindow: 922000}", "{baseUrl: 'https://api.openai.com/v1'}", "of its provider openai model override gpt-6.1-sol"},
		{"models that are no list", "      - {id: claude-fable-5, name: Claude Fable 5, reasoning: true, contextWindow: 1000000}\n", "      x: y\n",
			"the models of its provider anthropic are not a list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(testModels, tc.old) {
				t.Fatalf("the test's models hold no %q", tc.old)
			}
			_, err := actorstart.ParseOMPModels([]byte(strings.Replace(testModels, tc.old, tc.new, 1)), testGateway)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ParseOMPModels = %v, want a refusal that says %q", err, tc.want)
			}
		})
	}
	if _, err := actorstart.ParseOMPModels([]byte(testModels), "http://model-gateway.legion.example"); err == nil {
		t.Error("ParseOMPModels took a model gateway over http, want a refusal")
	}
}

func tokenCommand(t *testing.T, token actorstart.ModelToken) string {
	t.Helper()
	auth, err := actorstart.ModelTokenAuth(token)
	if err != nil {
		t.Fatal(err)
	}
	words := []string{"'" + auth.Command + "'"}
	for _, arg := range auth.Args {
		words = append(words, "'"+arg+"'")
	}
	return "!" + strings.Join(words, " ")
}
