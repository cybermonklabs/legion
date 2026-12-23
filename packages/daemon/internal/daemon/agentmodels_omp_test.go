package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/testbin"

	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// The child tests give each Oh My Pi its own home, but share the clean temporary
// root the gate uses for its probe modules and one immutable tarball per plugin.
//
//nolint:paralleltest // OMPDir sets TMPDIR for the whole process.
func TestPluginPackOnTheRealOhMyPi(t *testing.T) {
	omp := testbin.OMP(t)
	testbin.OMPDir(t)
	envoy, legion := packedRelease(t, "pi-envoy"), packedRelease(t, "pi-legion")
	t.Run("TestTheAgentModelCheckOnTheRealOhMyPi", func(t *testing.T) {
		t.Parallel()
		checkAgentModelsOnTheRealOhMyPi(t, omp, envoy, legion)
	})
	t.Run("TestTheImageProbeResolvesTheAgentsTheDaemonsPromptsName", func(t *testing.T) {
		t.Parallel()
		checkImageProbeUsesDaemonPrompts(t, omp)
	})
	t.Run("TestThePromptReferenceProbeOnTheRealOhMyPi", func(t *testing.T) {
		t.Parallel()
		checkPromptReferencesOnTheRealOhMyPi(t, omp)
	})
	t.Run("TestTheRealPluginsOnTheRealOhMyPi", func(t *testing.T) {
		t.Parallel()
		checkRealPluginsOnTheRealOhMyPi(t, omp, envoy, legion)
	})
}

// agentModelPlugin lays out a pi-legion under dir whose one skill dispatches three task agents
// the plugin ships: oracle declaring its model as `@oracle`, reviewer as the list `["@review"]`, and
// plain declaring none.
func agentModelPlugin(t *testing.T, dir string) string {
	t.Helper()
	return testPlugin(t, dir, map[string]string{
		filepath.Join("dist", "skills", "legion-worker", "SKILL.md"): "---\nname: legion-worker\ndescription: test\n---\n" +
			"Run `task(agent=\"oracle\")`, then `task(agent=\"reviewer\")`, then `task(agent=\"plain\")`.\n",
		filepath.Join("agents", "oracle.md"):   "---\nname: oracle\ndescription: test\nmodel: \"@oracle\"\n---\nConsult.\n",
		filepath.Join("agents", "reviewer.md"): "---\nname: reviewer\ndescription: test\nmodel: [\"@review\"]\n---\nReview.\n",
		filepath.Join("agents", "plain.md"):    "---\nname: plain\ndescription: test\n---\nHelp.\n",
	})
}

// The load probe resolves the model of every task agent Legion's prompts dispatch as the task tool
// resolves a subagent's, and the gate refuses, naming the agent, the files that dispatch it, and
// why, each way the tool would run the agent on another model or none: its role not configured, a
// model no available provider serves, a model whose key does not work while the parent's does (the
// tool's silent fallback to the parent's model), and a model whose key does not work at all. A key
// the environment supplies, as a worker's shim exports one from the providers Secret, counts. A
// build-time probe skips the check, and a key command slower than the 2 s Oh My Pi gives the
// probe's shutdown handler still answers. The operator's override counts only when it expands to a model,
// as the task tool takes it, and an agent that declares no model runs on the session's own and is
// not judged. On the daemon's own role prompts, against the two releases this checkout packs, the
// probe passes a route that gives every role Legion's shipped agents name a model, and a release
// that ships one skill of the role table less is refused. The profile's providers listen nowhere,
// so no model is called and no credential the machine carries decides the run. Each row's
// directory and the packed releases have paths Bun can load thanks to the parent test's clean
// TMPDIR and pluginDir (promptreferences_omp_test.go).
func checkAgentModelsOnTheRealOhMyPi(t *testing.T, omp string, envoyRelease, legionRelease func() (string, error)) {
	const models = "providers:\n" +
		"  fake:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n    apiKey: static-key\n" +
		"    models:\n      - id: m1\n        name: M1\n" +
		"  badkey:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n    apiKey: \"!exit 1\"\n" +
		"    models:\n      - id: m3\n        name: M3\n" +
		"  slowkey:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n    apiKey: \"!sleep 3; echo k\"\n" +
		"    models:\n      - id: m4\n        name: M4\n"
	const dispatched = "(dispatched by dist/skills/legion-worker/SKILL.md)"
	for _, testCase := range []struct {
		name  string
		roles string
		// config is the rest of the profile's config.yml, after modelRoles.
		config string
		env    map[string]string
		pane   bool
		skip   bool
		// shipped probes the releases this checkout packs — the real @sjawhar/pi-legion and
		// @sjawhar/pi-envoy — with the daemon's own role prompts, in place of agentModelPlugin.
		shipped bool
		// missingSkill is a path under the packed pi-legion the row takes out before it probes:
		// the release of a build that did not ship that skill.
		missingSkill string
		want         []string
	}{
		{name: "every agent's role configured", roles: "  default: fake/m1\n  review: fake/m1\n  oracle: fake/m1\n"},
		{name: "a role not configured", roles: "  default: fake/m1\n  review: fake/m1\n",
			want: []string{"task agent oracle " + dispatched, "@oracle", "role oracle is not configured"}},
		{name: "a role not configured, in a pane", roles: "  default: fake/m1\n  review: fake/m1\n", pane: true,
			want: []string{"in a pane of", "task agent oracle " + dispatched, "role oracle is not configured"}},
		{name: "a key that fails while the parent's works", roles: "  default: fake/m1\n  review: fake/m1\n  oracle: badkey/m3\n",
			want: []string{"task agent oracle " + dispatched, "badkey/m3 has no working credentials, so Oh My Pi runs it on the parent's model fake/m1"}},
		{name: "every role on a key that fails", roles: "  default: badkey/m3\n  review: badkey/m3\n  oracle: badkey/m3\n",
			want: []string{"task agent oracle " + dispatched, "task agent reviewer " + dispatched, "its model badkey/m3 has no working credentials"}},
		{name: "a provider with no key", roles: "  default: fake/m1\n  review: fake/m1\n  oracle: anthropic/claude-sonnet-4-5\n",
			want: []string{"task agent oracle " + dispatched, "no available model matches anthropic/claude-sonnet-4-5"}},
		{name: "that provider's key from the environment", roles: "  default: fake/m1\n  review: fake/m1\n  oracle: anthropic/claude-sonnet-4-5\n",
			env: map[string]string{"ANTHROPIC_API_KEY": "sk-test-not-a-key"}},
		{name: "a build-time probe", roles: "  default: fake/m1\n", skip: true},
		{name: "an empty override", roles: "  default: fake/m1\n  review: fake/m1\n", config: "task:\n  agentModelOverrides:\n    oracle: \"\"\n",
			want: []string{"task agent oracle " + dispatched, "@oracle", "role oracle is not configured"}},
		{name: "an override that expands to a model", roles: "  default: fake/m1\n  review: fake/m1\n",
			config: "task:\n  agentModelOverrides:\n    oracle: fake/m1\n"},
		{name: "an agent that declares no model, with no default role", roles: "  review: fake/m1\n  oracle: fake/m1\n"},
		// The answer comes from a session_shutdown handler Oh My Pi abandons after 2 s; at the pin the
		// process outlives it, so a key slower than that still answers. A pin that ends the process
		// with the handler would refuse this boot.
		{name: "a key command slower than the shutdown handler's 2 s", roles: "  default: fake/m1\n  review: fake/m1\n  oracle: slowkey/m4\n"},
		{name: "the shipped prompts on the packed releases, on a route that gives deep a model",
			roles:   "  default: fake/m1\n  review: fake/m1\n  oracle: fake/m1\n  deep: fake/m1\n",
			shipped: true},
		// Refuse a release missing one required bundled skill. This rules out a probe
		// that passes because it never read the packaged skills.
		{name: "the shipped prompts, on a release that ships one community skill less",
			roles:        "  default: fake/m1\n  review: fake/m1\n  oracle: fake/m1\n  deep: fake/m1\n",
			shipped:      true,
			missingSkill: filepath.Join("node_modules", "superpowers", "skills", "brainstorming"),
			want: []string{"could not resolve skills for the load probe", `superpowers skill "brainstorming" is not at`,
				"the role skill table names it, and this plugin must ship it"}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			home := filepath.Join(dir, "home")
			testbin.OMPHome(t, omp, home)
			agent := filepath.Join(home, ".omp", "profiles", "legion", "agent")
			mkdir(t, agent)
			for name, content := range map[string]string{"models.yml": models, "config.yml": "modelRoles:\n" + testCase.roles + testCase.config} {
				if err := os.WriteFile(filepath.Join(agent, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// Probe the packaged plugins as a pod loads them, with the tree's daemon API contract.
			// The other cases use test plugins with contract 3.
			var root, envoyRoot string
			references, contract := promptrefs.New(), 3
			if testCase.shipped {
				root = packedPlugin(t, "pi-legion", legionRelease)
				envoyRoot = packedPlugin(t, "pi-envoy", envoyRelease)
				references, contract = prompts.RoleReferences(), api.DaemonAPIVersion()
				if testCase.missingSkill != "" {
					skill := filepath.Join(root, testCase.missingSkill)
					// The release ships it: a row that took out nothing would pass on a probe
					// that never read the package.
					if _, err := os.Stat(filepath.Join(skill, "SKILL.md")); err != nil {
						t.Fatalf("the packed release ships no %s to take out: %v", testCase.missingSkill, err)
					}
					if err := os.RemoveAll(skill); err != nil {
						t.Fatalf("take %s out of the packed release: %v", skill, err)
					}
				}
			} else {
				root, envoyRoot = agentModelPlugin(t, dir), testEnvoyPlugin(t, dir, nil)
			}
			env := map[string]string{"HOME": home, "OMP_PROFILE": "legion", "PATH": "/usr/local/bin:/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED": "true"}
			for name, value := range testCase.env {
				env[name] = value
			}
			log := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
			var err error
			if testCase.pane {
				var environ []string
				for name, value := range env {
					environ = append(environ, name+"="+value)
				}
				installPlugins(t, omp, environ, envoyRoot, root)
				// A pane loads the plugins through discovery, as the daemon's boot gate on tmux
				// probes it.
				err = pluginGate{env: env, workDir: dir, invocation: shellprefix.Word(omp), timeout: defaultProbeTimeout, retry: bootprobe.Image,
					contract: contract, roleReferences: references, skipAgentModels: testCase.skip, log: log}.verify(context.Background())
			} else {
				err = ProbeImage(context.Background(), ImageProbe{Omp: shellprefix.Word(omp), Contract: contract, Env: env, WorkDir: dir, PluginRoot: root, EnvoyPluginRoot: envoyRoot,
					SkipAgentModels: testCase.skip, RoleReferences: references, Log: log})
			}

			if len(testCase.want) == 0 {
				if err != nil {
					t.Fatalf("ProbeImage = %v, want every probe to pass", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("ProbeImage passed, want a refusal saying %q", testCase.want)
			}
			for _, want := range testCase.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("ProbeImage = %v, want it to say %q", err, want)
				}
			}
		})
	}
}

// A Sandbox pod runs on the role prompts the daemon inlines from its own snapshot, not those the
// image's `legion` embeds, so the image's probe resolves what the daemon's prompts name
// (ImageProbe.RoleReferences, `legion probe-image --role-references`): an agent only the daemon's
// prompts dispatch, which the image's plugin lacks, is refused naming the daemon's prompt file,
// though the image's own prompts never name it.
func checkImageProbeUsesDaemonPrompts(t *testing.T, omp string) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	testbin.OMPHome(t, omp, home)
	agent := filepath.Join(home, ".omp", "profiles", "legion", "agent")
	mkdir(t, agent)
	for name, content := range map[string]string{
		"models.yml": "providers:\n  fake:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n    apiKey: static-key\n" +
			"    models:\n      - id: m1\n        name: M1\n",
		"config.yml": "modelRoles:\n  default: fake/m1\n  review: fake/m1\n  oracle: fake/m1\n",
	} {
		if err := os.WriteFile(filepath.Join(agent, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, envoyRoot := agentModelPlugin(t, dir), testEnvoyPlugin(t, dir, nil)
	references := func(prompt string) promptrefs.Names {
		names := promptrefs.New()
		names.Text("roles/core/planner.md", []byte(prompt))
		return names
	}
	imageReferences := references("Consult `task(agent=\"oracle\")`.\n")
	daemonReferences := references("Consult `task(agent=\"oracle\")`, then `task(agent=\"daemon-only\")`.\n")
	env := map[string]string{"HOME": home, "OMP_PROFILE": "legion", "PATH": "/usr/local/bin:/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED": "true"}
	probe := func(references promptrefs.Names) error {
		return ProbeImage(context.Background(), ImageProbe{Omp: shellprefix.Word(omp), Contract: 3, Env: env, WorkDir: dir, PluginRoot: root, EnvoyPluginRoot: envoyRoot,
			RoleReferences: references, Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))})
	}
	if err := probe(imageReferences); err != nil {
		t.Fatalf("ProbeImage on the image's own roles = %v, want a pass: they name only agents the plugin ships", err)
	}
	err := probe(daemonReferences)
	if err == nil || !strings.Contains(err.Error(), "task agent daemon-only (dispatched by roles/core/planner.md)") {
		t.Fatalf("ProbeImage on the daemon's references = %v, want the refusal naming daemon-only and the daemon's prompt", err)
	}
}
