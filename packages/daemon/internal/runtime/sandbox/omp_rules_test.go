package sandbox

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcher"
	"github.com/cybermonklabs/legion/packages/daemon/internal/modelfake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/omprules"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
)

const budgetRule = omprules.Dir + "/rules/github-api-budget.md"

func withNestedFiles() rigOption { return func(g *rig, _ *Options) { g.nestedFiles = true } }

func namesLaunchRules(argv []string) bool {
	return slices.ContainsFunc(argv, func(word string) bool { return strings.HasSuffix(word, "/"+omprules.Dir) })
}

func launchRuleFiles(files map[string]string) []string {
	var named []string
	for name := range files {
		if strings.HasPrefix(name, omprules.Dir+"/") {
			named = append(named, name)
		}
	}
	slices.Sort(named)
	return named
}

func TestAStartWritesNoLaunchRuleForClaudeCodeOrCodex(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	claude := launchOf(t, r, claudeWorkerSpec(t))
	claude.ompRules = true
	opts := testOptions()
	codexSandboxOptions(&opts)
	opts.ListenerBroker = true
	codexRuntime, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.AgentToken(testProject, testTree, "implementer")
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, token, claim.RoleImplementer, testTree)
	delete(spec.Secrets, "ENVOY_TOKEN")
	spec.Backend = runtime.BackendCodex
	spec.Model = "openai/gpt-6.2-sol-daybreak:xhigh"
	codex := launchOf(t, codexRuntime, spec)
	codex.ompRules = true
	for name, start := range map[string]shimwire.LauncherStart{
		"a Claude Code role": launcherCommand(claude, r),
		"a Codex role":       launcherCommand(codex, codexRuntime),
	} {
		if files := launchRuleFiles(start.Files); len(files) != 0 {
			t.Errorf("%s: the start writes the launch rules %q, want none", name, files)
		}
		if namesLaunchRules(start.Argv) {
			t.Errorf("%s: the start's argv %q names the launch rules", name, start.Argv)
		}
	}
}

func TestNoPodManifestCarriesTheLaunchRule(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	description, _, _ := strings.Cut(strings.TrimPrefix(omprules.Files()[budgetRule], "---\n"), "\n")
	if !strings.HasPrefix(description, "description: ") {
		t.Fatalf("the rule's first frontmatter line is %q, want its description", description)
	}
	words := []string{omprules.Dir, description}
	manifests := map[string]any{
		"the image probe's pod": r.probeManifest(probeSandboxName, ImageProbe{Contract: 3, Resources: probeReservation(), RoleReferences: testRoleReferences}, time.Now()),
	}
	for name, spec := range map[string]runtime.SpawnSpec{"a worker's issue pod": workerSpec(t), "the controller pod": controllerSpec(t)} {
		l := launchOf(t, r, spec)
		l.ompRules = true
		start, err := json.Marshal(launcherCommand(l, r))
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range words {
			if !strings.Contains(string(start), word) {
				t.Errorf("%s: the role's start holds no %q, so this test cannot see the rule", name, word)
			}
		}
		manifests[name] = r.sandboxManifest(l)
	}
	for name, manifest := range manifests {
		encoded, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range words {
			if strings.Contains(string(encoded), word) {
				t.Errorf("%s's manifest holds %q; the rule reaches a pod only in a role's start", name, word)
			}
		}
	}
}

// TestTheLauncherTakesEachStartTheDaemonSendsAndRefusesOneWithoutTheRuleOrItsExtension holds the
// daemon's start frames to the launcher's check of the launch rules: every start launcherCommand
// builds passes it, an Oh My Pi role's with the rule and one's without, the controller's and a
// Claude Code role's, and the Oh My Pi start with its rule taken out, or with its rule extension
// taken out of its argv, is refused naming both the rule and the extension.
func TestTheLauncherTakesEachStartTheDaemonSendsAndRefusesOneWithoutTheRuleOrItsExtension(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	starts := map[string]shimwire.LauncherStart{}
	for name, tc := range map[string]struct {
		spec  runtime.SpawnSpec
		rules bool
	}{
		"an Oh My Pi worker's":                      {workerSpec(t), true},
		"an Oh My Pi worker's to an older launcher": {workerSpec(t), false},
		"the controller's":                          {controllerSpec(t), true},
		"a Claude Code worker's":                    {claudeWorkerSpec(t), true},
	} {
		l := launchOf(t, r, tc.spec)
		l.ompRules = tc.rules
		starts[name] = launcherCommand(l, r)
	}
	for name, start := range starts {
		if err := launcher.CheckLaunchRules(start, generationDir(start.Generation)); err != nil {
			t.Errorf("the launcher refuses %s start: %v", name, err)
		}
	}
	omp := starts["an Oh My Pi worker's"]
	extension := generationDir(omp.Generation) + "/" + omprules.Dir
	noRule := omp
	noRule.Files = maps.Clone(omp.Files)
	delete(noRule.Files, budgetRule)
	noExtension := omp
	at := slices.Index(omp.Argv, extension)
	if at < 1 || omp.Argv[at-1] != "--extension" {
		t.Fatalf("the Oh My Pi start's argv %q names no --extension %s", omp.Argv, extension)
	}
	noExtension.Argv = slices.Delete(slices.Clone(omp.Argv), at-1, at+1)
	stale := generationDir(omp.Generation+1) + "/" + omprules.Dir
	otherGeneration := noRule
	otherGeneration.Argv = slices.Clone(omp.Argv)
	otherGeneration.Argv[at] = stale
	for name, tc := range map[string]struct {
		start     shimwire.LauncherStart
		extension string
	}{
		"without its rule":                                        {noRule, extension},
		"without its rule extension":                              {noExtension, extension},
		"without its rule, naming another generation's extension": {otherGeneration, stale},
	} {
		err := launcher.CheckLaunchRules(tc.start, generationDir(tc.start.Generation))
		if err == nil || !strings.Contains(err.Error(), budgetRule) || !strings.Contains(err.Error(), tc.extension) {
			t.Errorf("the launcher's check of the Oh My Pi start %s = %v; want a refusal that names %s and %s", name, err, budgetRule, tc.extension)
		}
	}
}

func TestTheLaunchRulesFollowWhatTheLauncherSaidInItsHello(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		nested bool
	}{
		{"a launcher that writes files under directories", true},
		{"an older launcher", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var opts []rigOption
			if tc.nested {
				opts = append(opts, withNestedFiles())
			}
			g := newRig(t, nil, opts...)
			g.spawn(workerSpec(t))
			start := lastStart(t, g, workerToken)
			_, written := start.Files[budgetRule]
			if named := namesLaunchRules(start.Argv); written != tc.nested || named != tc.nested {
				t.Errorf("the start writes %s: %t, and names the launch rules: %t; want %t for both (argv %q)", budgetRule, written, named, tc.nested, start.Argv)
			}
		})
	}
}

func TestOhMyPiLoadsTheLaunchRuleTheAgentArgvNames(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	l := launchOf(t, r, workerSpec(t))
	l.ompRules = true
	start := launcherCommand(l, r)
	rule := start.Files[budgetRule]
	if !strings.HasPrefix(rule, "---\n") {
		t.Fatalf("the start writes %s with no frontmatter: %.80q", budgetRule, rule)
	}
	for _, tc := range []struct {
		name    string
		command string
		edit    func(files map[string]string)
		fires   bool
	}{
		{"the rule the start writes", "gh run watch 12345", func(map[string]string) {}, true},
		{"a gh call the rule does not name", "gh repo view", func(map[string]string) {}, false},
		{"no rule file", "gh run watch 12345", func(files map[string]string) { delete(files, budgetRule) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := testtmp.Without(t, "", "?\\")
			gen, home, work, bin := filepath.Join(dir, "g"), filepath.Join(dir, "home"), filepath.Join(dir, "work"), filepath.Join(dir, "bin")
			files := map[string]string{}
			for _, name := range launchRuleFiles(start.Files) {
				files[name] = start.Files[name]
			}
			tc.edit(files)
			written := map[string]string{filepath.Join(bin, "gh"): "#!/bin/sh\necho \"$@\" >> \"$(dirname \"$0\")/gh-calls\"\n"}
			for name, content := range files {
				written[filepath.Join(gen, filepath.FromSlash(name))] = content
			}
			for path, content := range written {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for _, made := range []string{work, filepath.Join(gen, omprules.Dir), filepath.Join(dir, "envoy"), filepath.Join(dir, "legion")} {
				if err := os.MkdirAll(made, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			argv := l.agentArgv([]string{omp})
			for from, to := range map[string]string{
				generationDir(l.spec.Generation) + "/" + omprules.Dir: filepath.Join(gen, omprules.Dir),
				envoyPlugin:  filepath.Join(dir, "envoy"),
				legionPlugin: filepath.Join(dir, "legion"),
			} {
				at := slices.Index(argv, from)
				if at < 0 {
					t.Fatalf("agentArgv %q names no %s", argv, from)
				}
				argv[at] = to
			}
			argv = withPromptFile(t, argv, "The test's system prompt.")

			fake := modelfake.Start(t, modelfake.Options{})
			fake.Script(
				modelfake.Rule{API: modelfake.Anthropic, Once: true,
					Match: func(request modelfake.Request) bool { return slices.Contains(request.Tools, "bash") },
					Turn:  modelfake.Turn{Calls: []modelfake.Call{{ID: "toolu_budget", Name: "bash", Input: `{"command":"` + tc.command + `"}`}}}},
				modelfake.Rule{API: modelfake.Anthropic, Turn: modelfake.Turn{Text: "done"}},
			)
			testbin.OMPHome(t, omp, home)
			testbin.WriteOMPProfile(t, home,
				"providers:\n  operator:\n    baseUrl: "+fake.BaseURL(modelfake.Anthropic, "")+"\n    auth: apiKey\n    api: anthropic-messages\n"+
					"    apiKey: unused\n    models:\n      - id: configured\n        name: Configured\n",
				"modelRoles:\n  default: operator/configured\n")
			environ := slices.DeleteFunc(testbin.OMPEnviron(home), func(pair string) bool { return strings.HasPrefix(pair, "PATH=") })
			environ = append(environ, "PATH="+bin+":/usr/local/bin:/usr/bin:/bin")

			frames, stderr := promptOnce(t, argv, work, environ, "Check the run.")
			if !slices.ContainsFunc(fake.Requests(), func(request modelfake.Request) bool { return request.Rule == 0 }) {
				t.Fatalf("the model was never asked with the bash tool, so it made no gh call\nstderr: %s", stderr)
			}
			if calls, err := os.ReadFile(filepath.Join(bin, "gh-calls")); err != nil || string(calls) != strings.TrimPrefix(tc.command, "gh ")+"\n" {
				t.Errorf("the stub gh ran %q, %v; want the one call the model made, %q", calls, err, tc.command)
			}
			var fired []string
			for _, frame := range frames {
				if frame.Type != "ttsr_triggered" {
					continue
				}
				for _, triggered := range frame.Rules {
					fired = append(fired, triggered.Name+" "+triggered.Path)
				}
			}
			want := []string{"github-api-budget " + filepath.Join(gen, omprules.Dir, "rules", "github-api-budget.md")}
			if !tc.fires {
				want = nil
			}
			if !slices.Equal(fired, want) {
				t.Errorf("omp %s fired the rules %q, want %q\nstderr: %s", strings.Join(argv[1:], " "), fired, want, stderr)
			}
		})
	}
}
